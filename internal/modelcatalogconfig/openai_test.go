package modelcatalogconfig_test

import (
	"os"
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogapply"
	. "github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestSharedCatalogAndOpenAIExactOverrideParity(t *testing.T) {
	raw, err := os.ReadFile("testdata/catalog-overrides.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for id := range cfg.Capabilities {
		models := []pluginapi.CatalogModel{{ID: id}}
		modelcatalogapply.Apply(models, cfg)
		c := models[0].Capabilities
		expected := map[string]any{}
		if c.ContextWindow > 0 {
			expected["context_window"] = c.ContextWindow
		}
		if c.MaxOutputTokens > 0 {
			expected["max_output_tokens"] = c.MaxOutputTokens
		}
		if c.InputModalities != nil {
			expected["input_modalities"] = c.InputModalities
		}
		if c.OutputModalities != nil {
			expected["output_modalities"] = c.OutputModalities
		}
		if c.SupportedParameters != nil {
			expected["supported_parameters"] = c.SupportedParameters
		}
		if c.Reasoning != nil {
			if !c.Reasoning.Supported {
				expected["supported_reasoning_levels"] = []string{}
			} else if c.Reasoning.EffortLevels != nil {
				expected["supported_reasoning_levels"] = c.Reasoning.EffortLevels
			}
		}
		got := cfg.OpenAIFields(id, map[string]any{})
		if !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s got %#v want %#v", id, got, expected)
		}
	}
	if got := cfg.OpenAIFields("qwen-3.8-27b", map[string]any{}); len(got) != 0 {
		t.Fatal("matched unscoped ID")
	}
	got := cfg.OpenAIFields("cerebras/gpt-oss-120b", map[string]any{"context_window": 131072})
	if got["context_window"] != 65536 {
		t.Fatal("admin smaller route cap lost")
	}
}

func TestSharedPartialReasoningAndEmptyParity(t *testing.T) {
	for _, raw := range []string{
		"capabilities:\n  exact:\n    reasoning:\n      supported: false\n",
		"capabilities:\n  exact:\n    reasoning:\n      supported: true\n      can_disable: true\n",
		"capabilities:\n  exact:\n    input_modalities: []\n    output_modalities: []\n",
	} {
		cfg, err := Parse([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		models := []pluginapi.CatalogModel{{ID: "exact", Capabilities: pluginapi.CatalogCapabilities{InputModalities: []string{"text"}, OutputModalities: []string{"text"}, Reasoning: &pluginapi.CatalogReasoning{Supported: true, EffortLevels: []string{"high"}}}}}
		modelcatalogapply.Apply(models, cfg)
		existing := map[string]any{"input_modalities": []string{"text"}, "output_modalities": []string{"text"}, "supported_reasoning_levels": []string{"high"}}
		got := cfg.OpenAIFields("exact", existing)
		c := models[0].Capabilities
		levels := c.Reasoning.EffortLevels
		if !c.Reasoning.Supported {
			levels = []string{}
		}
		want := map[string]any{"input_modalities": c.InputModalities, "output_modalities": c.OutputModalities, "supported_reasoning_levels": levels}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %#v want %#v", got, want)
		}
	}
}

func TestSharedOverridesInvalidAtomic(t *testing.T) {
	cfg, err := Parse([]byte("capabilities:\n  valid:\n    context_window: 10\n  invalid:\n    context_window: -1\n"))
	if err == nil || cfg.Capabilities != nil {
		t.Fatal("partial invalid overrides")
	}
}
