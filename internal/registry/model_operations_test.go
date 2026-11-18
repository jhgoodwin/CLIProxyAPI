package registry

import (
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
)

func TestModelOperationsJSONAndCloning(t *testing.T) {
	var model ModelInfo
	if err := json.Unmarshal([]byte(`{"id":"new-model-with-no-known-family","operations":["chat","image-generation"],"native_capabilities":{"web_search":true}}`), &model); err != nil {
		t.Fatal(err)
	}
	want := []string{"chat", "image-generation"}
	if !reflect.DeepEqual(model.Operations, want) || model.NativeCapabilities == nil {
		t.Fatalf("explicit operations not decoded with internal metadata: %#v", model)
	}
	for name, cloned := range map[string]*ModelInfo{
		"model":          cloneModelInfo(&model),
		"static catalog": cloneModelInfos([]*ModelInfo{&model})[0],
	} {
		if !reflect.DeepEqual(cloned.Operations, want) {
			t.Fatalf("%s lost operations: %#v", name, cloned.Operations)
		}
		cloned.Operations[0] = "mutated"
		if !reflect.DeepEqual(model.Operations, want) {
			t.Fatalf("%s clone shares operations", name)
		}
	}
	raw, err := json.Marshal(model)
	if err != nil || !strings.Contains(string(raw), `"operations":["chat","image-generation"]`) {
		t.Fatalf("operations not serialized: %s (%v)", raw, err)
	}
	if strings.Contains(string(raw), "native_capabilities") {
		t.Fatalf("internal metadata exposed: %s", raw)
	}
	for _, operations := range [][]string{nil, {}} {
		raw, err = json.Marshal(ModelInfo{ID: "unknown", Operations: operations})
		if err != nil || strings.Contains(string(raw), "operations") {
			t.Fatalf("unknown operations not omitted: %s (%v)", raw, err)
		}
	}
}

func TestBuiltinModelOperationsAndExplicitPrecedence(t *testing.T) {
	for _, tc := range []struct {
		model *ModelInfo
		want  string
	}{
		{codexBuiltinImage15ModelInfo(), "image-generation"},
		{codexBuiltinImageModelInfo(), "image-generation"},
		{codexBuiltinImage25FlareModelInfo(), "image-generation"},
		{codexBuiltinImage25SunburstModelInfo(), "image-generation"},
		{codexBuiltinImage25ModelInfo(), "image-generation"},
		{xaiBuiltinImageModelInfo(), "image-generation"},
		{xaiBuiltinImageQualityModelInfo(), "image-generation"},
		{xaiBuiltinImage20ModelInfo(), "image-generation"},
		{xaiBuiltinVideoModelInfo(), "video-generation"},
		{xaiBuiltinVideo15ModelInfo(), "video-generation"},
		{xaiBuiltinVideo15PreviewModelInfo(), "video-generation"},
		{xaiBuiltinSpeechModelInfo(), "speech-generation"},
		{xaiBuiltinSpeechVoiceModelInfo(), "speech-generation"},
	} {
		if !reflect.DeepEqual(tc.model.Operations, []string{tc.want}) {
			t.Errorf("%s operations = %v", tc.model.ID, tc.model.Operations)
		}
	}
	for _, operations := range [][]string{nil, {}, {"chat", "image-generation"}} {
		input := &ModelInfo{ID: codexBuiltinImageModelID, Operations: operations}
		got := WithCodexBuiltins([]*ModelInfo{input})
		for _, model := range got {
			if model.ID != input.ID {
				continue
			}
			want := operations
			if want == nil {
				want = []string{"image-generation"}
			}
			if !reflect.DeepEqual(model.Operations, want) {
				t.Fatalf("override %v produced %v, want %v", operations, model.Operations, want)
			}
			if len(operations) > 0 {
				model.Operations[0] = "mutated"
				if operations[0] != "chat" {
					t.Fatal("builtin override shares operations")
				}
			}
		}
	}
}

func TestModelOperationsRegistryIsolation(t *testing.T) {
	r := GetGlobalRegistry()
	const clientID = "explicit-model-operations-test"
	model := &ModelInfo{ID: clientID, Operations: []string{"chat", "image-generation"}}
	r.RegisterClient(clientID, "unknown-provider", []*ModelInfo{model})
	t.Cleanup(func() { r.UnregisterClient(clientID) })
	model.Operations[0] = "mutated-input"
	readOperations := func() []string {
		t.Helper()
		for _, info := range r.GetAvailableModelInfos() {
			if info.ID == clientID {
				return info.Operations
			}
		}
		t.Fatal("registered model missing")
		return nil
	}
	operations := readOperations()
	want := []string{"chat", "image-generation"}
	if !reflect.DeepEqual(operations, want) {
		t.Fatalf("registration shares operations: %v", operations)
	}
	operations[0] = "mutated-output"
	if got := readOperations(); !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot shares operations: %v", got)
	}
}
