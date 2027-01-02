// Package litmus renders Litmus/Argo manifests and calls the Litmus GraphQL
// API (spec §6.2–§6.4).
package litmus

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"text/template"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/rogeriofbrito/res-code/internal/model"
)

//go:embed templates/*
var templateFS embed.FS

type envVar struct {
	Name  string
	Value string
}

type label struct {
	Key   string
	Value string
}

type renderData struct {
	ResourceName    string
	NamePrefix      string
	WorkflowID      string
	InfraID         string
	AdminNamespace  string
	ServiceAccount  string
	Namespace       string
	Kind            string
	LabelSelector   string
	Experiment      string
	Env             []envVar
	Probes          []model.Probe
	Labels          []label
	HasInstall      bool
	ChaosExperiment string
	ChaosEngine     string
}

// Renderer produces the Litmus Argo Workflow for an experiment using the
// version-pinned templates embedded in the binary.
type Renderer struct {
	infraID          string
	adminNamespace   string
	serviceAccount   string
	tmpl             *template.Template
	chaosExperiments map[string]string
}

// NewRenderer loads the embedded templates and ChaosExperiment definitions.
func NewRenderer(infraID, adminNamespace, serviceAccount string) (*Renderer, error) {
	funcs := template.FuncMap{
		"quote": quote,
		"toYAML": func(v any) (string, error) {
			var buf bytes.Buffer
			encoder := yaml.NewEncoder(&buf)
			encoder.SetIndent(2)
			if err := encoder.Encode(v); err != nil {
				return "", err
			}
			if err := encoder.Close(); err != nil {
				return "", err
			}
			return buf.String(), nil
		},
		"indent":     indent,
		"indentTail": indentTail,
	}
	tmpl, err := template.New("litmus").Delims("[[", "]]").Funcs(funcs).ParseFS(templateFS, "templates/*.tmpl")
	if err != nil {
		return nil, fmt.Errorf("parse manifest templates: %w", err)
	}

	definitions, err := loadChaosExperiments()
	if err != nil {
		return nil, err
	}
	return &Renderer{
		infraID:          infraID,
		adminNamespace:   adminNamespace,
		serviceAccount:   serviceAccount,
		tmpl:             tmpl,
		chaosExperiments: definitions,
	}, nil
}

// Render returns the Litmus Argo Workflow serialized as JSON. That JSON string
// is what the GraphQL API expects in request.manifest (spec §6.3).
func (r *Renderer) Render(exp *model.Experiment, experimentID string) (string, error) {
	data, err := r.renderData(exp, experimentID)
	if err != nil {
		return "", err
	}

	var engine bytes.Buffer
	if err := r.tmpl.ExecuteTemplate(&engine, "chaosengine.yaml.tmpl", data); err != nil {
		return "", fmt.Errorf("render ChaosEngine: %w", err)
	}
	if _, err := yamlDocument(engine.Bytes()); err != nil {
		return "", fmt.Errorf("rendered ChaosEngine is invalid YAML: %w", err)
	}
	data.ChaosEngine = strings.TrimRight(engine.String(), "\n")

	if definition, ok := r.chaosExperiments[exp.Chaos.Experiment]; ok {
		data.HasInstall = true
		data.ChaosExperiment = strings.TrimRight(definition, "\n")
	}

	var workflow bytes.Buffer
	if err := r.tmpl.ExecuteTemplate(&workflow, "workflow.yaml.tmpl", data); err != nil {
		return "", fmt.Errorf("render Workflow: %w", err)
	}
	document, err := yamlDocument(workflow.Bytes())
	if err != nil {
		return "", fmt.Errorf("rendered Workflow is invalid YAML: %w", err)
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		return "", fmt.Errorf("encode Workflow as JSON: %w", err)
	}
	return string(encoded), nil
}

// ResourceName derives the deterministic resource name from the request name
// and experiment UUID (spec §6.2).
func ResourceName(name, id string) string {
	base := sanitizeDNS1123(name)
	const maxBase = 63 - 1 - 8
	if len(base) > maxBase {
		base = strings.Trim(base[:maxBase], "-.")
	}
	if base == "" {
		base = "experiment"
	}
	suffix := strings.ReplaceAll(id, "-", "")
	if len(suffix) > 8 {
		suffix = suffix[:8]
	}
	if suffix == "" {
		suffix = "00000000"
	}
	return base + "-" + suffix
}

func (r *Renderer) renderData(exp *model.Experiment, experimentID string) (*renderData, error) {
	duration, err := time.ParseDuration(exp.Chaos.Duration)
	if err != nil {
		return nil, fmt.Errorf("parse chaos duration: %w", err)
	}
	seconds := fmt.Sprintf("%d", int64(duration/time.Second))

	env := []envVar{{Name: "TOTAL_CHAOS_DURATION", Value: seconds}}
	parameterNames := make([]string, 0, len(exp.Chaos.Parameters))
	for name := range exp.Chaos.Parameters {
		if name == "TOTAL_CHAOS_DURATION" {
			continue
		}
		parameterNames = append(parameterNames, name)
	}
	sort.Strings(parameterNames)
	for _, name := range parameterNames {
		env = append(env, envVar{Name: name, Value: exp.Chaos.Parameters[name]})
	}
	if exp.Target.Container != "" {
		if _, present := exp.Chaos.Parameters["TARGET_CONTAINER"]; !present {
			env = append(env, envVar{Name: "TARGET_CONTAINER", Value: exp.Target.Container})
		}
	}

	labels := make([]label, 0, len(exp.Labels))
	for key, value := range exp.Labels {
		if key == model.ReconcileDelayLabel {
			continue
		}
		labels = append(labels, label{Key: key, Value: value})
	}
	sort.Slice(labels, func(i, j int) bool { return labels[i].Key < labels[j].Key })

	name := ResourceName(exp.Name, experimentID)
	labelSelector := ""
	if len(exp.Target.LabelSelector) > 0 {
		entry := exp.Target.LabelSelector[0]
		labelSelector = entry.Name + "=" + entry.Value
	}
	return &renderData{
		ResourceName:   name,
		NamePrefix:     name + "-",
		WorkflowID:     experimentID,
		InfraID:        r.infraID,
		AdminNamespace: r.adminNamespace,
		ServiceAccount: r.serviceAccount,
		Namespace:      exp.Target.Namespace,
		Kind:           strings.ToLower(exp.Target.Kind),
		LabelSelector:  labelSelector,
		Experiment:     exp.Chaos.Experiment,
		Env:            env,
		Probes:         exp.Chaos.Probe,
		Labels:         labels,
	}, nil
}

func loadChaosExperiments() (map[string]string, error) {
	const suffix = ".chaosexperiment.yaml"
	entries, err := templateFS.ReadDir("templates")
	if err != nil {
		return nil, fmt.Errorf("read embedded templates: %w", err)
	}
	definitions := make(map[string]string)
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), suffix) {
			continue
		}
		body, err := templateFS.ReadFile("templates/" + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read ChaosExperiment definition %s: %w", entry.Name(), err)
		}
		definitions[strings.TrimSuffix(entry.Name(), suffix)] = string(body)
	}
	return definitions, nil
}

// yamlDocument parses YAML into JSON-compatible values, validating it.
func yamlDocument(body []byte) (any, error) {
	var document any
	if err := yaml.Unmarshal(body, &document); err != nil {
		return nil, err
	}
	return document, nil
}

func quote(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func indent(value string, spaces int) string {
	pad := strings.Repeat(" ", spaces)
	lines := strings.Split(strings.TrimRight(value, "\n"), "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = pad + line
		}
	}
	return strings.Join(lines, "\n")
}

// indentTail indents every line after the first. It is used for blocks that
// follow a YAML "- " sequence indicator: the first line starts after the
// indicator, while the remaining lines must align with it.
func indentTail(value string, spaces int) string {
	pad := strings.Repeat(" ", spaces)
	lines := strings.Split(strings.TrimRight(value, "\n"), "\n")
	for i := 1; i < len(lines); i++ {
		if lines[i] != "" {
			lines[i] = pad + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

func sanitizeDNS1123(value string) string {
	value = strings.ToLower(value)
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			builder.WriteRune(r)
		default:
			builder.WriteByte('-')
		}
	}
	return strings.Trim(builder.String(), "-")
}
