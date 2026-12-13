package model

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxDescription = 1024
	maxContainer   = 253
	maxParameters  = 50
	maxProbes      = 10
	maxLabels      = 20
	maxProbeInputs = 8 * 1024

	maxDuration = 24 * time.Hour
	maxProbeDur = time.Hour
)

var (
	dns1123LabelRe     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	dns1123SubdomainRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	labelNameRe        = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`)
	parameterKeyRe     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	selectorSetRe      = regexp.MustCompile(`^(\S+)\s+(in|notin)\s*\(([^)]*)\)$`)

	probeTypes = map[string]struct{}{
		"cmdProbe":  {},
		"httpProbe": {},
		"k8sProbe":  {},
		"promProbe": {},
	}
	probeModes = map[string]struct{}{
		"SOT":        {},
		"EOT":        {},
		"Edge":       {},
		"Continuous": {},
		"OnChaos":    {},
	}
	targetKinds = map[string]string{
		"deployment":  "Deployment",
		"statefulset": "StatefulSet",
		"daemonset":   "DaemonSet",
		"pod":         "Pod",
	}
)

// Validate applies the rules from spec §4.2/§4.2.1. It normalizes target.kind
// and returns a *ValidationError on the first failure.
func (e *Experiment) Validate(allowlist map[string]struct{}) error {
	if err := validateDNS1123Label("name", e.Name); err != nil {
		return err
	}
	if utf8.RuneCountInString(e.Description) > maxDescription {
		return fieldError("description", "must be at most %d characters", maxDescription)
	}
	if err := validateDNS1123Label("target.namespace", e.Target.Namespace); err != nil {
		return err
	}

	kind, ok := targetKinds[strings.ToLower(e.Target.Kind)]
	if !ok {
		return fieldError("target.kind", "must be one of Deployment, StatefulSet, DaemonSet, Pod")
	}
	e.Target.Kind = kind

	if e.Target.LabelSelector == "" {
		return fieldError("target.label_selector", "is required")
	}
	if err := validateLabelSelector(e.Target.LabelSelector); err != nil {
		return fieldError("target.label_selector", "%s", err)
	}
	if utf8.RuneCountInString(e.Target.Container) > maxContainer {
		return fieldError("target.container", "must be at most %d characters", maxContainer)
	}

	if e.Chaos.Experiment == "" {
		return fieldError("chaos.experiment", "is required")
	}
	if _, ok := allowlist[e.Chaos.Experiment]; !ok {
		return fieldError("chaos.experiment", "%q is not in the configured allowlist", e.Chaos.Experiment)
	}

	_, seconds, err := parseChaosDuration(e.Chaos.Duration)
	if err != nil {
		return fieldError("chaos.duration", "%s", err)
	}
	if value, present := e.Chaos.Parameters["TOTAL_CHAOS_DURATION"]; present {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n != seconds {
			return fieldError("chaos.parameters.TOTAL_CHAOS_DURATION",
				"must equal the number of seconds in chaos.duration (%d)", seconds)
		}
	}
	if err := e.validateParameters(); err != nil {
		return err
	}
	if err := e.validateProbes(); err != nil {
		return err
	}
	return e.validateLabels()
}

func (e *Experiment) validateParameters() error {
	if len(e.Chaos.Parameters) > maxParameters {
		return fieldError("chaos.parameters", "must contain at most %d entries", maxParameters)
	}
	for key, value := range e.Chaos.Parameters {
		if !parameterKeyRe.MatchString(key) {
			return fieldError("chaos.parameters", "invalid parameter name %q", key)
		}
		if utf8.RuneCountInString(value) > 1024 {
			return fieldError("chaos.parameters."+key, "must be at most 1024 characters")
		}
	}
	return nil
}

func (e *Experiment) validateProbes() error {
	if len(e.Chaos.Probe) > maxProbes {
		return fieldError("chaos.probe", "must contain at most %d probes", maxProbes)
	}
	names := make(map[string]struct{}, len(e.Chaos.Probe))
	for i := range e.Chaos.Probe {
		probe := &e.Chaos.Probe[i]
		prefix := fmt.Sprintf("chaos.probe[%d]", i)

		if err := validateDNS1123Label(prefix+".name", probe.Name); err != nil {
			return err
		}
		if _, exists := names[probe.Name]; exists {
			return fieldError(prefix+".name", "duplicate probe name %q", probe.Name)
		}
		names[probe.Name] = struct{}{}

		if _, ok := probeTypes[probe.Type]; !ok {
			return fieldError(prefix+".type", "must be one of cmdProbe, httpProbe, k8sProbe, promProbe")
		}
		if _, ok := probeModes[probe.Mode]; !ok {
			return fieldError(prefix+".mode", "must be one of SOT, EOT, Edge, Continuous, OnChaos")
		}

		wantInputs := probe.Type + "/inputs"
		if probe.InputsKey != wantInputs {
			return fieldError(prefix, "inputs key must be %q, got %q", wantInputs, probe.InputsKey)
		}
		encoded, err := json.Marshal(probe.Inputs)
		if err != nil {
			return fieldError(prefix+"."+probe.InputsKey, "must be a JSON object")
		}
		if len(encoded) > maxProbeInputs {
			return fieldError(prefix+"."+probe.InputsKey, "must be at most 8 KiB")
		}

		if probe.Type == "cmdProbe" {
			if err := validateCmdProbeInputs(prefix+"."+probe.InputsKey, probe.Inputs); err != nil {
				return err
			}
		}

		if probe.RunProperties.ProbeTimeout == "" {
			return fieldError(prefix+".runProperties.probeTimeout", "is required")
		}
		for name, value := range map[string]string{
			"probeTimeout": probe.RunProperties.ProbeTimeout,
			"interval":     probe.RunProperties.Interval,
			"initialDelay": probe.RunProperties.InitialDelay,
		} {
			if value == "" {
				continue
			}
			d, err := time.ParseDuration(value)
			if err != nil {
				return fieldError(prefix+".runProperties."+name, "must be a Go duration")
			}
			if d <= 0 || d > maxProbeDur {
				return fieldError(prefix+".runProperties."+name, "must be greater than zero and at most 1h")
			}
		}
		if probe.RunProperties.Retry != nil && *probe.RunProperties.Retry < 0 {
			return fieldError(prefix+".runProperties.retry", "must not be negative")
		}
	}
	return nil
}

func validateCmdProbeInputs(prefix string, inputs map[string]any) error {
	command, ok := inputs["command"].(string)
	if !ok || command == "" {
		return fieldError(prefix+".command", "is required and must be a non-empty string")
	}
	comparator, ok := inputs["comparator"].(map[string]any)
	if !ok {
		return fieldError(prefix+".comparator", "is required and must be an object")
	}
	for _, key := range []string{"criteria", "type", "value"} {
		value, ok := comparator[key].(string)
		if !ok || value == "" {
			return fieldError(prefix+".comparator."+key, "is required and must be a non-empty string")
		}
	}
	return nil
}

func (e *Experiment) validateLabels() error {
	if len(e.Labels) > maxLabels {
		return fieldError("labels", "must contain at most %d entries", maxLabels)
	}
	for key, value := range e.Labels {
		if !validLabelKey(key) {
			return fieldError("labels", "invalid label key %q", key)
		}
		if strings.HasPrefix(key, "res-code.io/") {
			return fieldError("labels."+key, "the res-code.io/ prefix is reserved")
		}
		if !validLabelValue(value) {
			return fieldError("labels."+key, "invalid label value")
		}
	}
	return nil
}

// parseChaosDuration validates chaos.duration and returns both the duration
// and the TOTAL_CHAOS_DURATION seconds value.
func parseChaosDuration(value string) (time.Duration, int64, error) {
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, 0, fmt.Errorf("must be a Go duration")
	}
	if d < time.Second || d > maxDuration {
		return 0, 0, fmt.Errorf("must be between 1s and 24h")
	}
	if d%time.Second != 0 {
		return 0, 0, fmt.Errorf("must be a whole number of seconds")
	}
	return d, int64(d / time.Second), nil
}

func validateDNS1123Label(field, value string) error {
	if value == "" {
		return fieldError(field, "is required")
	}
	if len(value) > 63 || !dns1123LabelRe.MatchString(value) {
		return fieldError(field, "must be a valid DNS-1123 label")
	}
	return nil
}

func validateLabelSelector(selector string) error {
	terms, err := splitSelector(selector)
	if err != nil {
		return err
	}
	for _, term := range terms {
		term = strings.TrimSpace(term)
		if term == "" {
			return fmt.Errorf("contains an empty term")
		}
		if strings.HasPrefix(term, "!") {
			if !validLabelKey(strings.TrimSpace(term[1:])) {
				return fmt.Errorf("invalid key in %q", term)
			}
			continue
		}
		if m := selectorSetRe.FindStringSubmatch(term); m != nil {
			if !validLabelKey(m[1]) || strings.TrimSpace(m[3]) == "" {
				return fmt.Errorf("invalid requirement %q", term)
			}
			for _, v := range strings.Split(m[3], ",") {
				if !validLabelValue(strings.TrimSpace(v)) {
					return fmt.Errorf("invalid value in %q", term)
				}
			}
			continue
		}
		matched := false
		for _, op := range []string{"!=", "==", "="} {
			if idx := strings.Index(term, op); idx >= 0 {
				key, value := term[:idx], term[idx+len(op):]
				if !validLabelKey(key) || !validLabelValue(value) {
					return fmt.Errorf("invalid requirement %q", term)
				}
				matched = true
				break
			}
		}
		if !matched && !validLabelKey(term) {
			return fmt.Errorf("invalid requirement %q", term)
		}
	}
	return nil
}

func splitSelector(selector string) ([]string, error) {
	var terms []string
	depth, start := 0, 0
	for i, r := range selector {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("unbalanced parentheses")
			}
		case ',':
			if depth == 0 {
				terms = append(terms, selector[start:i])
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("unbalanced parentheses")
	}
	return append(terms, selector[start:]), nil
}

func validLabelKey(key string) bool {
	if key == "" {
		return false
	}
	name := key
	if slash := strings.Index(key, "/"); slash >= 0 {
		prefix := key[:slash]
		name = key[slash+1:]
		if prefix == "" || len(prefix) > 253 || !dns1123SubdomainRe.MatchString(prefix) {
			return false
		}
	}
	if name == "" || len(name) > 63 || !labelNameRe.MatchString(name) {
		return false
	}
	return true
}

func validLabelValue(value string) bool {
	if value == "" {
		return true
	}
	return len(value) <= 63 && labelNameRe.MatchString(value)
}

func fieldError(field, format string, args ...any) *ValidationError {
	return &ValidationError{Field: field, Message: fmt.Sprintf(format, args...)}
}
