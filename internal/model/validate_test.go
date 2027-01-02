package model

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func exampleExperiment(t *testing.T) *Experiment {
	t.Helper()
	body, err := os.ReadFile("../../spec/examples/pod-delete/res-code-definition.json")
	if err != nil {
		t.Fatalf("read example: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var experiment Experiment
	if err := decoder.Decode(&experiment); err != nil {
		t.Fatalf("decode example: %v", err)
	}
	experiment.ApplyDefaults()
	return &experiment
}

func cloneExperiment(t *testing.T, experiment *Experiment) *Experiment {
	t.Helper()
	encoded, err := json.Marshal(experiment)
	if err != nil {
		t.Fatalf("marshal experiment: %v", err)
	}
	var clone Experiment
	if err := json.Unmarshal(encoded, &clone); err != nil {
		t.Fatalf("unmarshal experiment: %v", err)
	}
	return &clone
}

func podDeleteAllowlist() map[string]struct{} {
	return map[string]struct{}{"pod-delete": {}}
}

func TestReconcileDelayLabelAccepted(t *testing.T) {
	experiment := cloneExperiment(t, exampleExperiment(t))
	experiment.Labels[ReconcileDelayLabel] = "8s"
	if err := experiment.Validate(podDeleteAllowlist()); err != nil {
		t.Fatalf("validate: %v", err)
	}
	delay, ok, err := ReconcileDelay(experiment.Labels)
	if err != nil || !ok || delay.String() != "8s" {
		t.Fatalf("delay = %s, ok = %v, err = %v", delay, ok, err)
	}
}

func TestExampleIsValid(t *testing.T) {
	experiment := exampleExperiment(t)
	if err := experiment.Validate(podDeleteAllowlist()); err != nil {
		t.Fatalf("example should be valid: %v", err)
	}
	if experiment.Target.Kind != "Deployment" {
		t.Errorf("kind = %q, want Deployment", experiment.Target.Kind)
	}
}

func TestApplyDefaults(t *testing.T) {
	var experiment Experiment
	body := []byte(`{
		"name": "minimal",
		"target": {"namespace": "default", "labelSelector": [{"name": "app", "value": "x"}]},
		"chaos": {"experiment": "pod-delete", "duration": "10s"}
	}`)
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&experiment); err != nil {
		t.Fatalf("decode: %v", err)
	}
	experiment.ApplyDefaults()

	if experiment.Target.Kind != "Deployment" {
		t.Errorf("kind = %q", experiment.Target.Kind)
	}
	if experiment.Chaos.Parameters == nil || experiment.Labels == nil {
		t.Error("maps should be non-nil")
	}
	if err := experiment.Validate(podDeleteAllowlist()); err != nil {
		t.Errorf("minimal experiment should be valid: %v", err)
	}
}

func TestValidationErrors(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Experiment)
		field  string
	}{
		{
			name:   "invalid name",
			mutate: func(e *Experiment) { e.Name = "Bad_Name" },
			field:  "name",
		},
		{
			name:   "invalid namespace",
			mutate: func(e *Experiment) { e.Target.Namespace = "Busybox" },
			field:  "target.namespace",
		},
		{
			name:   "unknown kind",
			mutate: func(e *Experiment) { e.Target.Kind = "Job" },
			field:  "target.kind",
		},
		{
			name:   "missing selector",
			mutate: func(e *Experiment) { e.Target.LabelSelector = nil },
			field:  "target.labelSelector",
		},
		{
			name: "multiple selectors",
			mutate: func(e *Experiment) {
				e.Target.LabelSelector = append(e.Target.LabelSelector,
					LabelSelectorEntry{Name: "tier", Value: "frontend"})
			},
			field: "target.labelSelector",
		},
		{
			name:   "missing selector name",
			mutate: func(e *Experiment) { e.Target.LabelSelector[0].Name = "" },
			field:  "target.labelSelector[0].name",
		},
		{
			name:   "invalid selector name",
			mutate: func(e *Experiment) { e.Target.LabelSelector[0].Name = "app in ()" },
			field:  "target.labelSelector[0].name",
		},
		{
			name:   "missing selector value",
			mutate: func(e *Experiment) { e.Target.LabelSelector[0].Value = "" },
			field:  "target.labelSelector[0].value",
		},
		{
			name:   "invalid selector value",
			mutate: func(e *Experiment) { e.Target.LabelSelector[0].Value = "busy box" },
			field:  "target.labelSelector[0].value",
		},
		{
			name:   "experiment not allowed",
			mutate: func(e *Experiment) { e.Chaos.Experiment = "pod-kill" },
			field:  "chaos.experiment",
		},
		{
			name:   "duration below minimum",
			mutate: func(e *Experiment) { e.Chaos.Duration = "500ms" },
			field:  "chaos.duration",
		},
		{
			name:   "duration not whole seconds",
			mutate: func(e *Experiment) { e.Chaos.Duration = "1500ms" },
			field:  "chaos.duration",
		},
		{
			name:   "duration parameter mismatch",
			mutate: func(e *Experiment) { e.Chaos.Parameters["TOTAL_CHAOS_DURATION"] = "30" },
			field:  "chaos.parameters.TOTAL_CHAOS_DURATION",
		},
		{
			name:   "invalid parameter key",
			mutate: func(e *Experiment) { e.Chaos.Parameters["lower"] = "x" },
			field:  "chaos.parameters",
		},
		{
			name:   "duplicate probe name",
			mutate: func(e *Experiment) { e.Chaos.Probe = append(e.Chaos.Probe, e.Chaos.Probe[0]) },
			field:  "chaos.probe[1].name",
		},
		{
			name:   "invalid probe mode",
			mutate: func(e *Experiment) { e.Chaos.Probe[0].Mode = "BEFORE" },
			field:  "chaos.probe[0].mode",
		},
		{
			name:   "invalid probe inputs key",
			mutate: func(e *Experiment) { e.Chaos.Probe[0].InputsKey = "httpProbe/inputs" },
			field:  "chaos.probe[0]",
		},
		{
			name:   "cmd probe without command",
			mutate: func(e *Experiment) { delete(e.Chaos.Probe[0].Inputs, "command") },
			field:  "chaos.probe[0].cmdProbe/inputs.command",
		},
		{
			name:   "missing probe timeout",
			mutate: func(e *Experiment) { e.Chaos.Probe[0].RunProperties.ProbeTimeout = "" },
			field:  "chaos.probe[0].runProperties.probeTimeout",
		},
		{
			name:   "negative retry",
			mutate: func(e *Experiment) { retry := -1; e.Chaos.Probe[0].RunProperties.Retry = &retry },
			field:  "chaos.probe[0].runProperties.retry",
		},
		{
			name:   "reserved label prefix",
			mutate: func(e *Experiment) { e.Labels["res-code.io/team"] = "payments" },
			field:  "labels.res-code.io/team",
		},
		{
			name:   "reconcile delay too long",
			mutate: func(e *Experiment) { e.Labels[ReconcileDelayLabel] = "11s" },
			field:  "labels." + ReconcileDelayLabel,
		},
		{
			name:   "reconcile delay not a duration",
			mutate: func(e *Experiment) { e.Labels[ReconcileDelayLabel] = "soon" },
			field:  "labels." + ReconcileDelayLabel,
		},
		{
			name:   "invalid label value",
			mutate: func(e *Experiment) { e.Labels["team"] = "pay ments" },
			field:  "labels.team",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			experiment := cloneExperiment(t, exampleExperiment(t))
			test.mutate(experiment)
			err := experiment.Validate(podDeleteAllowlist())
			if err == nil {
				t.Fatal("expected a validation error")
			}
			validationErr, ok := err.(*ValidationError)
			if !ok {
				t.Fatalf("error type = %T, want *ValidationError", err)
			}
			if validationErr.Field != test.field {
				t.Errorf("field = %q, want %q", validationErr.Field, test.field)
			}
		})
	}
}

func TestProbeUnknownFieldRejected(t *testing.T) {
	var probe Probe
	err := json.Unmarshal([]byte(`{
		"name": "p",
		"type": "cmdProbe",
		"mode": "SOT",
		"unknown": true,
		"cmdProbe/inputs": {}
	}`), &probe)
	if err == nil {
		t.Fatal("expected an error for an unknown probe field")
	}
}

func TestProbeRequiresExactlyOneInputsKey(t *testing.T) {
	var probe Probe
	if err := json.Unmarshal([]byte(`{
		"name": "p", "type": "cmdProbe", "mode": "SOT", "runProperties": {"probeTimeout": "1s"}
	}`), &probe); err == nil {
		t.Fatal("expected an error when no inputs key is present")
	}
}

func TestProbeCanonicalRoundTrip(t *testing.T) {
	experiment := exampleExperiment(t)
	encoded, err := json.Marshal(experiment)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Experiment
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Chaos.Probe[0].InputsKey != "cmdProbe/inputs" {
		t.Errorf("inputs key = %q", decoded.Chaos.Probe[0].InputsKey)
	}
	again, err := json.Marshal(&decoded)
	if err != nil {
		t.Fatalf("marshal again: %v", err)
	}
	if !bytes.Equal(encoded, again) {
		t.Error("canonical encoding is not stable")
	}
}
