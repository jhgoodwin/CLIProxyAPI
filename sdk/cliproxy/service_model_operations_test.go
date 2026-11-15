package cliproxy

import (
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

func TestConfiguredModelExplicitOperations(t *testing.T) {
	want := []string{"chat", "image-generation"}
	entries := []modelEntry{
		config.ClaudeModel{Name: "new-claude", Operations: want},
		config.CodexModel{Name: "new-codex", Operations: want},
		config.GeminiModel{Name: "new-gemini", Operations: want},
		config.VertexCompatModel{Name: "new-vertex", Operations: want},
		config.OpenAICompatibilityModel{Name: "new-compatible", Operations: want},
	}
	for _, entry := range entries {
		info := buildConfiguredModelInfo(entry, "provider", "type", 1, "", true)
		if !reflect.DeepEqual(info.Operations, want) {
			t.Fatalf("%T operations=%v", entry, info.Operations)
		}
		info.Operations[0] = "mutated"
		if want[0] != "chat" {
			t.Fatalf("%T shares operations", entry)
		}
	}
	unknown := buildConfiguredModelInfo(config.ClaudeModel{Name: "gpt-image-unknown"}, "openai", "openai", 1, "", true)
	if unknown.Operations != nil {
		t.Fatalf("guessed operations: %v", unknown.Operations)
	}
}

func TestConfiguredModelOperationsInheritAndOverride(t *testing.T) {
	for _, operations := range [][]string{nil, {}, {"chat", "image-generation"}} {
		models := buildXAIConfigModels(&config.XAIKey{Models: []config.XAIModel{{Name: "grok-imagine-image", Alias: "public-image", Operations: operations}}})
		want := operations
		if want == nil {
			want = []string{"image-generation"}
		}
		if len(models) != 1 || !reflect.DeepEqual(models[0].Operations, want) {
			t.Fatalf("config operations %v: %#v", operations, models)
		}
		if len(models[0].Operations) > 0 {
			models[0].Operations[0] = "mutated"
		}
		builtin := registry.GetXAIModels()
		for _, model := range builtin {
			if model.ID == "grok-imagine-image" && !reflect.DeepEqual(model.Operations, []string{"image-generation"}) {
				t.Fatal("config model shares builtin operations")
			}
		}
	}
	models := buildOpenAICompatibilityConfigModels(&config.OpenAICompatibility{Models: []config.OpenAICompatibilityModel{
		{Name: "image", Image: true},
		{Name: "multi", Image: true, Operations: []string{"chat", "image-generation"}},
		{Name: "empty", Image: true, Operations: []string{}},
		{Name: "unknown"},
	}})
	expected := [][]string{{"image-generation"}, {"chat", "image-generation"}, {}, nil}
	for i, model := range models {
		if !reflect.DeepEqual(model.Operations, expected[i]) {
			t.Errorf("%s operations=%v want=%v", model.ID, model.Operations, expected[i])
		}
	}
}

func TestConfiguredModelOperationsSuffixInheritance(t *testing.T) {
	for _, tc := range []struct {
		name       string
		operations []string
		want       []string
	}{
		{"grok-imagine-image(high)", nil, []string{"image-generation"}},
		{"grok-imagine-image(high)", []string{"chat", "image-generation"}, []string{"chat", "image-generation"}},
		{"grok-imagine-image(high)", []string{}, []string{}},
	} {
		models := buildXAIConfigModels(&config.XAIKey{Models: []config.XAIModel{{Name: tc.name, Alias: "public-suffixed-model", Operations: tc.operations}}})
		if len(models) != 1 || !reflect.DeepEqual(models[0].Operations, tc.want) {
			t.Fatalf("%s override %v operations=%#v, want %v", tc.name, tc.operations, models, tc.want)
		}
		if models[0].ID != "public-suffixed-model" || models[0].MetadataModelID != tc.name {
			t.Fatalf("suffix metadata lookup changed routing identity: %#v", models[0])
		}
	}
}

func TestCatalogRouteCloneOperations(t *testing.T) {
	model := &ModelInfo{ID: "original", Operations: []string{"chat", "embedding"}}
	clone := cloneModelInfoForCatalogRoute(model)
	clone.Operations[0] = "mutated"
	if model.Operations[0] != "chat" {
		t.Fatal("route clone shares operations")
	}
	prefixed := applyModelPrefixes([]*ModelInfo{model}, "scope", true)
	if len(prefixed) != 1 || !reflect.DeepEqual(prefixed[0].Operations, model.Operations) {
		t.Fatalf("prefix lost operations: %#v", prefixed)
	}
	prefixed[0].Operations[0] = "mutated-prefix"
	if model.Operations[0] != "chat" {
		t.Fatal("prefix shares operations")
	}
}
