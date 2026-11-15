package cliproxy

import (
	"os"
	"reflect"
	"testing"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogsync"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelsource"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

func TestExplicitCompatIngestionThroughProjection(t *testing.T) {
	for _, kind := range []string{"deepseek", "local-strata", "openai", "nvidia"} {
		t.Run(kind, func(t *testing.T) {
			fixture := kind
			if kind == "openai" || kind == "nvidia" {
				fixture = "deepseek"
			}
			raw, err := os.ReadFile("../../internal/modelsource/testdata/" + fixture + ".json")
			if err != nil {
				t.Fatal(err)
			}
			page, err := modelsource.Decode(kind, raw)
			if err != nil {
				t.Fatal(err)
			}
			var configured []*ModelInfo
			for _, fact := range page.Models {
				configured = append(configured, &ModelInfo{ID: fact.ID, MetadataModelID: fact.ID, SyntheticThinking: true, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}})
			}
			result := mergeSourceSnapshot(configured, &modelcatalogsync.Snapshot{Models: page.Models}, internalconfig.ModelSource{Provider: "explicit", Kind: kind, Inventory: false})
			r := registry.GetGlobalRegistry()
			r.RegisterClient("route", "openai-compatibility", result)
			defer r.UnregisterClient("route")
			fields := r.GetOpenAIModelCapabilities()
			for i, m := range result {
				got := fields[m.ID]
				want := map[string]any{}
				if kind == "deepseek" {
					inputs := []string{"text", "image"}
					if i == 1 {
						inputs = []string{"text"}
					}
					want = map[string]any{"context_window": 1048576, "max_output_tokens": 393216, "input_modalities": inputs, "output_modalities": []string{"text"}, "supported_reasoning_levels": []string{"low", "high", "max"}}
				}
				if kind == "local-strata" {
					want = map[string]any{"context_window": 262144, "input_modalities": []string{"text", "image"}, "output_modalities": []string{"text"}}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s got %#v want %#v", m.ID, got, want)
				}
				if m.DiscoveryMetadata.Capabilities.Reasoning != nil {
					t.Fatal("invented thinking support")
				}
			}
			if len(mergeSourceSnapshot(configured[:1], &modelcatalogsync.Snapshot{Models: page.Models}, internalconfig.ModelSource{Kind: kind, Inventory: false})) != 1 {
				t.Fatal("inventory false added undeclared IDs")
			}
		})
	}
}

func TestExplicitCompatEffortUnknownEmptyAndOverrides(t *testing.T) {
	t.Cleanup(func() {
		registry.GetGlobalRegistry().UnregisterClient("direct")
		registry.GetGlobalRegistry().UnregisterClient("route")
	})
	for _, raw := range []string{`{"data":[{"id":"model","effort":{"supported_levels":[]}}]}`, `{"data":[{"id":"model","effort":{"supported_levels":null}}]}`} {
		page, err := modelsource.Decode("deepseek", []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		models := mergeSourceSnapshot([]*ModelInfo{{ID: "model"}}, &modelcatalogsync.Snapshot{Models: page.Models}, internalconfig.ModelSource{})
		r := registry.GetGlobalRegistry()
		r.RegisterClient("direct", "compat", models)
		_, known := r.GetOpenAIModelCapabilities()["model"]["supported_reasoning_levels"]
		if known != page.Models[0].Capabilities.Reasoning.Efforts.Known {
			t.Fatal("empty/unknown lost")
		}
		if models[0].DiscoveryMetadata.Capabilities.Reasoning != nil {
			t.Fatal("empty inferred support")
		}
	}
	page, err := modelsource.Decode("deepseek", []byte(`{"data":[{"id":"canonical","context_window":1000,"effort":{"supported_levels":["low","high"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	model := &ModelInfo{ID: "alias", MetadataModelID: "canonical", MaxContextLength: 900, ExplicitThinking: true, Thinking: &registry.ThinkingSupport{Levels: []string{"medium"}}}
	result := applyModelPrefixes(mergeSourceSnapshot([]*ModelInfo{model}, &modelcatalogsync.Snapshot{Models: page.Models}, internalconfig.ModelSource{}), "team", true)
	r := registry.GetGlobalRegistry()
	r.RegisterClient("route", "compat", result)
	got := r.GetOpenAIModelCapabilities()["team/alias"]
	if got["context_window"] != 900 || !reflect.DeepEqual(got["supported_reasoning_levels"], []string{"medium"}) {
		t.Fatalf("overrides lost %#v", got)
	}
}
