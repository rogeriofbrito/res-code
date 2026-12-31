// Package model defines the experiment request model accepted by the HTTP API
// and consumed by the renderer (see spec §4.2).
package model

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Experiment is the validated request model.
type Experiment struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Target      Target            `json:"target"`
	Chaos       Chaos             `json:"chaos"`
	Labels      map[string]string `json:"labels"`
}

// Target identifies the Kubernetes workload under test.
type Target struct {
	Namespace     string               `json:"namespace"`
	Kind          string               `json:"kind"`
	LabelSelector []LabelSelectorEntry `json:"labelSelector"`
	Container     string               `json:"container"`
}

// LabelSelectorEntry is a Kubernetes label name/value pair used to select the
// target workload. Only a single entry is accepted for now.
type LabelSelectorEntry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Chaos describes the Litmus experiment to run.
type Chaos struct {
	Experiment string            `json:"experiment"`
	Duration   string            `json:"duration"`
	Parameters map[string]string `json:"parameters"`
	Probe      []Probe           `json:"probe"`
}

// RunProperties mirrors the Litmus probe runProperties block.
type RunProperties struct {
	ProbeTimeout string `json:"probeTimeout" yaml:"probeTimeout"`
	Interval     string `json:"interval,omitempty" yaml:"interval,omitempty"`
	InitialDelay string `json:"initialDelay,omitempty" yaml:"initialDelay,omitempty"`
	Retry        *int   `json:"retry,omitempty" yaml:"retry,omitempty"`
}

// Probe mirrors a Litmus probe definition. The "<type>/inputs" key is stored
// separately because its name depends on the probe type.
type Probe struct {
	Name          string
	Type          string
	Mode          string
	InputsKey     string
	Inputs        map[string]any
	RunProperties RunProperties
}

// UnmarshalJSON implements the dynamic "<type>/inputs" key and rejects unknown
// probe fields. It is the probe-level equivalent of DisallowUnknownFields.
func (p *Probe) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return &ValidationError{Field: "chaos.probe", Message: "must be an object"}
	}

	var inputKeys []string
	for key := range raw {
		switch key {
		case "name", "type", "mode", "runProperties":
		default:
			if strings.HasSuffix(key, "/inputs") {
				inputKeys = append(inputKeys, key)
				continue
			}
			return &ValidationError{
				Field:   "chaos.probe",
				Message: fmt.Sprintf("unknown field %q", key),
			}
		}
	}
	if len(inputKeys) != 1 {
		return &ValidationError{
			Field:   "chaos.probe",
			Message: "exactly one <type>/inputs key is required",
		}
	}

	for _, field := range []struct {
		name string
		dst  *string
	}{
		{"name", &p.Name},
		{"type", &p.Type},
		{"mode", &p.Mode},
	} {
		if value, ok := raw[field.name]; ok {
			if err := json.Unmarshal(value, field.dst); err != nil {
				return &ValidationError{
					Field:   "chaos.probe." + field.name,
					Message: "must be a string",
				}
			}
		}
	}

	if value, ok := raw["runProperties"]; ok {
		dec := json.NewDecoder(bytes.NewReader(value))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p.RunProperties); err != nil {
			return &ValidationError{
				Field:   "chaos.probe.runProperties",
				Message: err.Error(),
			}
		}
	}

	var inputs map[string]any
	if err := json.Unmarshal(raw[inputKeys[0]], &inputs); err != nil {
		return &ValidationError{
			Field:   fmt.Sprintf("chaos.probe.%s", inputKeys[0]),
			Message: "must be a JSON object",
		}
	}
	p.InputsKey = inputKeys[0]
	p.Inputs = inputs
	return nil
}

// MarshalJSON renders the probe back to its Litmus shape, including the
// dynamic inputs key, so stored specs are canonical.
func (p Probe) MarshalJSON() ([]byte, error) {
	return json.Marshal(p.litmusShape())
}

// MarshalYAML renders the probe in the same shape as MarshalJSON so the
// ChaosEngine manifest embeds a real YAML probe block rather than a JSON
// flow-style object.
func (p Probe) MarshalYAML() (any, error) {
	return p.litmusShape(), nil
}

// litmusShape is the wire representation shared by JSON and YAML.
func (p Probe) litmusShape() map[string]any {
	out := map[string]any{
		"name":          p.Name,
		"type":          p.Type,
		"mode":          p.Mode,
		"runProperties": p.RunProperties,
	}
	if p.InputsKey != "" {
		out[p.InputsKey] = p.Inputs
	}
	return out
}

// ValidationError is a request validation failure attributable to a field.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

// ApplyDefaults normalizes optional collections and values. It runs after
// decoding and before Validate so the stored canonical JSON is stable.
func (e *Experiment) ApplyDefaults() {
	if e.Target.Kind == "" {
		e.Target.Kind = "Deployment"
	}
	if e.Target.LabelSelector == nil {
		e.Target.LabelSelector = []LabelSelectorEntry{}
	}
	if e.Chaos.Parameters == nil {
		e.Chaos.Parameters = map[string]string{}
	}
	if e.Chaos.Probe == nil {
		e.Chaos.Probe = []Probe{}
	}
	if e.Labels == nil {
		e.Labels = map[string]string{}
	}
}

// CanonicalJSON returns the normalized, deterministic JSON encoding used for
// storage and idempotency comparison.
func (e *Experiment) CanonicalJSON() ([]byte, error) {
	return json.Marshal(e)
}
