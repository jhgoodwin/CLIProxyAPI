package cliproxy

import (
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogsync"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelsource"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

func TestSourceSnapshotCanonicalAliasAndOverrides(t *testing.T) {
	fact := modelsource.Model{ID: "canonical", Capabilities: modelsource.Capabilities{
		Operations:    modelsource.Field[[]string]{Known: true, Value: []string{"/api/v1/chat/completions"}},
		ContextLength: modelsource.Field[int64]{Known: true, Value: 100000}, MaxOutputTokens: modelsource.Field[int64]{Known: true, Value: 1000},
		Reasoning: modelsource.Reasoning{Supported: modelsource.Field[bool]{Known: true, Value: false}},
	}}
	snapshot := &modelcatalogsync.Snapshot{Models: []modelsource.Model{fact}, FetchedAt: time.Now(), Revision: "revision"}
	configured := &ModelInfo{ID: "public", MetadataModelID: "canonical", MaxContextLength: 90000, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}, SyntheticThinking: true}
	result := mergeSourceSnapshot([]*ModelInfo{configured}, snapshot, internalconfig.ModelSource{Provider: "route", Kind: "openrouter", Inventory: true})
	if len(result) != 1 || result[0].ID != "public" {
		t.Fatalf("alias duplicated: %+v", result)
	}
	c := result[0].DiscoveryMetadata.Capabilities
	if c.ContextWindow != 90000 || c.MaxOutputTokens != 1000 || c.Reasoning == nil || c.Reasoning.Supported || len(c.Reasoning.EffortLevels) != 0 {
		t.Fatalf("source facts %+v", c)
	}
	if result[0].DiscoveryMetadata.Provenance["context_window"].Source != "administrator" {
		t.Fatal("override provenance")
	}
	if configured.DiscoveryMetadata != nil || configured.Thinking.Levels[0] != "low" {
		t.Fatal("runtime mutated")
	}
	prefixed := applyModelPrefixes(result, "team", true)
	if len(prefixed) != 1 || prefixed[0].ID != "team/public" || prefixed[0].DiscoveryMetadata.Capabilities.ContextWindow != 90000 {
		t.Fatal("prefix lost metadata")
	}
}

func TestSourceSnapshotSuccessfulEmptyVersusSparseUnknown(t *testing.T) {
	configured := []*ModelInfo{{ID: "old"}}
	if result := mergeSourceSnapshot(configured, &modelcatalogsync.Snapshot{Models: []modelsource.Model{}}, internalconfig.ModelSource{Inventory: true}); len(result) != 0 {
		t.Fatal("successful empty inventory ignored")
	}
	result := mergeSourceSnapshot(nil, &modelcatalogsync.Snapshot{Models: []modelsource.Model{{ID: "new-vision-reasoner-name"}}}, internalconfig.ModelSource{Inventory: true, Kind: "nvidia"})
	if len(result) != 1 {
		t.Fatal("new inventory absent")
	}
	c := result[0].DiscoveryMetadata.Capabilities
	if len(c.Operations) != 0 || c.ContextWindow != 0 || c.Reasoning != nil || len(c.InputModalities) != 0 {
		t.Fatalf("sparse source fabricated %+v", c)
	}
}

func TestSourceAliasPoolMissingMemberRemainsUnknown(t *testing.T) {
	models := []*ModelInfo{{ID: "public", MetadataModelID: "missing"}, {ID: "public", MetadataModelID: "available"}}
	snapshot := &modelcatalogsync.Snapshot{Models: []modelsource.Model{{ID: "available", Capabilities: modelsource.Capabilities{Operations: modelsource.Field[[]string]{Known: true, Value: []string{"/api/v1/chat/completions"}}, ContextLength: modelsource.Field[int64]{Known: true, Value: 1000}}}}}
	result := mergeSourceSnapshot(models, snapshot, internalconfig.ModelSource{Kind: "openrouter"})
	if len(result) != 2 {
		t.Fatal("runtime alias target lost from discovery evidence")
	}
	c := registry.ConservativeDiscoveryMetadata(result).Capabilities
	if c.Operations != nil || c.ContextWindow != 0 {
		t.Fatal("surviving alias target overpromised capability")
	}
}

func TestSourceOperationTransportIntersection(t *testing.T) {
	for _, endpoint := range []string{"/api/v1/responses", "/api/v1/messages", "/api/v1/embeddings"} {
		d := sourceDiscovery(modelsource.Model{Capabilities: modelsource.Capabilities{Operations: modelsource.Field[[]string]{Known: true, Value: []string{endpoint}}}}, &modelcatalogsync.Snapshot{})
		if d.Capabilities.Operations == nil || len(d.Capabilities.Operations) != 0 {
			t.Fatalf("unexecutable operation %s advertised", endpoint)
		}
	}
}

func TestCompatibilitySyntheticReasoningNotEvidence(t *testing.T) {
	result := buildOpenAICompatibilityConfigModels(&internalconfig.OpenAICompatibility{Name: "route", Models: []internalconfig.OpenAICompatibilityModel{{Name: "unknown", Alias: "public"}}})
	if len(result) != 1 || result[0].Thinking == nil || !result[0].SyntheticThinking {
		t.Fatal("legacy runtime behavior changed")
	}
	if registry.DiscoveryCapabilitiesForModel(result[0]).Reasoning != nil {
		t.Fatal("synthetic reasoning advertised")
	}
}
