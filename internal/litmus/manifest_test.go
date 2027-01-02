package litmus

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/rogeriofbrito/res-code/internal/model"
)

const (
	testExperimentID = "0f1e2d3c-aaaa-bbbb-cccc-0123456789ab"
	testResourceName = "busybox-pod-delete"
)

func example(t *testing.T) *model.Experiment {
	t.Helper()
	body, err := os.ReadFile("../../spec/examples/pod-delete/res-code-definition.json")
	if err != nil {
		t.Fatalf("read example: %v", err)
	}
	var experiment model.Experiment
	if err := json.Unmarshal(body, &experiment); err != nil {
		t.Fatalf("decode example: %v", err)
	}
	experiment.ApplyDefaults()
	if err := experiment.Validate(map[string]struct{}{"pod-delete": {}}); err != nil {
		t.Fatalf("example validation: %v", err)
	}
	return &experiment
}

func renderExample(t *testing.T) map[string]any {
	t.Helper()
	renderer, err := NewRenderer("1399ae0a-3643-48f0-8474-1da569c8ad7d", "litmus", "litmus-admin")
	if err != nil {
		t.Fatalf("new renderer: %v", err)
	}
	manifest, err := renderer.Render(example(t), testExperimentID)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return decodeJSON(t, []byte(manifest))
}

func TestRenderPodDeleteGolden(t *testing.T) {
	renderer, err := NewRenderer("1399ae0a-3643-48f0-8474-1da569c8ad7d", "litmus", "litmus-admin")
	if err != nil {
		t.Fatalf("new renderer: %v", err)
	}
	manifest, err := renderer.Render(example(t), testExperimentID)
	if err != nil {
		t.Fatalf("render: %v", err)
	}

	path := filepath.Join("testdata", "pod-delete.manifest.json")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, []byte(manifest), "", "  "); err != nil {
			t.Fatalf("indent manifest: %v", err)
		}
		pretty.WriteByte('\n')
		if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
	}

	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with UPDATE_GOLDEN=1 to create it): %v", err)
	}
	got := decodeJSON(t, []byte(manifest))
	want := decodeJSON(t, golden)
	if !reflect.DeepEqual(got, want) {
		t.Fatal("rendered manifest differs from testdata/pod-delete.manifest.json; run UPDATE_GOLDEN=1 go test ./internal/litmus")
	}
}

func TestRenderedWorkflowShape(t *testing.T) {
	doc := renderExample(t)

	metadata := childMap(t, doc, "metadata")
	if got := metadata["name"]; got != testResourceName {
		t.Errorf("metadata.name = %v, want %s", got, testResourceName)
	}
	if got := metadata["namespace"]; got != "litmus" {
		t.Errorf("metadata.namespace = %v", got)
	}
	labels := childMap(t, metadata, "labels")
	if labels["workflow_id"] != testExperimentID {
		t.Errorf("workflow_id label = %v", labels["workflow_id"])
	}
	if labels["infra_id"] != "1399ae0a-3643-48f0-8474-1da569c8ad7d" {
		t.Errorf("infra_id label = %v", labels["infra_id"])
	}

	spec := childMap(t, doc, "spec")
	if spec["entrypoint"] != "pod-delete" {
		t.Errorf("entrypoint = %v", spec["entrypoint"])
	}

	templates := childSlice(t, spec, "templates")
	names := make(map[string]bool)
	for _, item := range templates {
		names[item.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{"pod-delete", "install-chaos-faults", "cleanup-chaos-resources", testResourceName} {
		if !names[want] {
			t.Errorf("missing template %q; have %v", want, names)
		}
	}

	engine := embeddedChaosEngine(t, doc)
	engineMetadata := childMap(t, engine, "metadata")
	if engineMetadata["generateName"] != testResourceName+"-" {
		t.Errorf("ChaosEngine generateName = %v", engineMetadata["generateName"])
	}
	engineSpec := childMap(t, engine, "spec")
	appinfo := childMap(t, engineSpec, "appinfo")
	if appinfo["appns"] != "busybox" || appinfo["applabel"] != "app=busybox" || appinfo["appkind"] != "deployment" {
		t.Errorf("unexpected appinfo: %v", appinfo)
	}
	if engineSpec["chaosServiceAccount"] != "litmus-admin" {
		t.Errorf("chaosServiceAccount = %v", engineSpec["chaosServiceAccount"])
	}

	experiments := childSlice(t, engineSpec, "experiments")
	experiment := experiments[0].(map[string]any)
	if experiment["name"] != "pod-delete" {
		t.Errorf("experiment name = %v", experiment["name"])
	}
	experimentSpec := childMap(t, experiment, "spec")
	env := envMap(childSlice(t, childMap(t, experimentSpec, "components"), "env"))
	for name, want := range map[string]string{
		"TOTAL_CHAOS_DURATION": "60",
		"PODS_AFFECTED_PERC":   "100",
		"FORCE":                "false",
		"TARGET_CONTAINER":     "busybox",
	} {
		if env[name] != want {
			t.Errorf("env %s = %q, want %q", name, env[name], want)
		}
	}

	probes := childSlice(t, experimentSpec, "probe")
	probe := probes[0].(map[string]any)
	if probe["name"] != "fake2" || probe["type"] != "cmdProbe" || probe["mode"] != "SOT" {
		t.Errorf("unexpected probe: %v", probe)
	}
	if _, ok := probe["cmdProbe/inputs"]; !ok {
		t.Error("probe is missing cmdProbe/inputs")
	}

	rawEngine := chaosEngineData(t, doc)
	if !strings.Contains(rawEngine, "- cmdProbe/inputs:\n") {
		t.Errorf("probe is not rendered as a YAML block:\n%s", rawEngine)
	}
	if strings.Contains(rawEngine, `{"cmdProbe/inputs"`) {
		t.Errorf("probe is rendered as an inline JSON object:\n%s", rawEngine)
	}
}

func TestRenderWithoutProbesOrDefinition(t *testing.T) {
	experiment := &model.Experiment{
		Name: "cpu-hog",
		Target: model.Target{
			Namespace:     "payments",
			Kind:          "StatefulSet",
			LabelSelector: []model.LabelSelectorEntry{{Name: "app", Value: "payments"}},
		},
		Chaos: model.Chaos{
			Experiment: "pod-cpu-hog",
			Duration:   "30s",
			Parameters: map[string]string{"PODS_AFFECTED_PERC": "50"},
		},
	}
	experiment.ApplyDefaults()
	if err := experiment.Validate(map[string]struct{}{"pod-cpu-hog": {}}); err != nil {
		t.Fatalf("validate: %v", err)
	}

	renderer, err := NewRenderer("infra", "litmus", "litmus-admin")
	if err != nil {
		t.Fatalf("new renderer: %v", err)
	}
	manifest, err := renderer.Render(experiment, "11111111-2222-3333-4444-555555555555")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	doc := decodeJSON(t, []byte(manifest))

	spec := childMap(t, doc, "spec")
	for _, item := range childSlice(t, spec, "templates") {
		if item.(map[string]any)["name"] == "install-chaos-faults" {
			t.Error("install-chaos-faults should be omitted without an embedded definition")
		}
	}

	engine := embeddedChaosEngine(t, doc)
	engineSpec := childMap(t, engine, "spec")
	appinfo := childMap(t, engineSpec, "appinfo")
	if appinfo["appkind"] != "statefulset" {
		t.Errorf("appkind = %v", appinfo["appkind"])
	}
	experiments := childSlice(t, engineSpec, "experiments")
	experimentSpec := childMap(t, experiments[0].(map[string]any), "spec")
	if _, ok := experimentSpec["probe"]; ok {
		t.Error("probe should be omitted when the request has none")
	}
	env := envMap(childSlice(t, childMap(t, experimentSpec, "components"), "env"))
	if len(env) != 2 || env["TOTAL_CHAOS_DURATION"] != "30" || env["PODS_AFFECTED_PERC"] != "50" {
		t.Errorf("unexpected env: %v", env)
	}
}

func TestResourceName(t *testing.T) {
	long := strings.Repeat("a", 80)
	name := ResourceName(long)
	if len(name) != 63 {
		t.Errorf("len = %d, want 63 (%q)", len(name), name)
	}
	if strings.Contains(name, "-") {
		t.Errorf("name = %q, want no id suffix", name)
	}
	if got := ResourceName("Hello_World"); got != "hello-world" {
		t.Errorf("sanitize = %q", got)
	}
	if got := ResourceName("karate-abcd1234"); got != "karate-abcd1234" {
		t.Errorf("valid name = %q", got)
	}
}

func embeddedChaosEngine(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	data := chaosEngineData(t, doc)
	var engine map[string]any
	if err := yaml.Unmarshal([]byte(data), &engine); err != nil {
		t.Fatalf("parse embedded ChaosEngine: %v", err)
	}
	return engine
}

// chaosEngineData returns the raw ChaosEngine YAML embedded in the workflow,
// before any JSON/YAML parsing, so tests can assert on its textual shape.
func chaosEngineData(t *testing.T, doc map[string]any) string {
	t.Helper()
	templates := childSlice(t, childMap(t, doc, "spec"), "templates")
	for _, item := range templates {
		template := item.(map[string]any)
		inputs, ok := template["inputs"].(map[string]any)
		if !ok {
			continue
		}
		artifacts, ok := inputs["artifacts"].([]any)
		if !ok || len(artifacts) == 0 {
			continue
		}
		raw, ok := artifacts[0].(map[string]any)["raw"].(map[string]any)
		if !ok {
			continue
		}
		data, ok := raw["data"].(string)
		if !ok {
			continue
		}
		var engine map[string]any
		if err := yaml.Unmarshal([]byte(data), &engine); err != nil {
			continue
		}
		if engine["kind"] == "ChaosEngine" {
			return data
		}
	}
	t.Fatal("embedded ChaosEngine not found")
	return ""
}

func decodeJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	return value
}

func childMap(t *testing.T, parent map[string]any, key string) map[string]any {
	t.Helper()
	child, ok := parent[key].(map[string]any)
	if !ok {
		t.Fatalf("%q is %T, want object", key, parent[key])
	}
	return child
}

func childSlice(t *testing.T, parent map[string]any, key string) []any {
	t.Helper()
	child, ok := parent[key].([]any)
	if !ok {
		t.Fatalf("%q is %T, want array", key, parent[key])
	}
	return child
}

func envMap(entries []any) map[string]string {
	result := make(map[string]string, len(entries))
	for _, item := range entries {
		entry := item.(map[string]any)
		result[entry["name"].(string)] = entry["value"].(string)
	}
	return result
}
