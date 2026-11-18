package registry

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
)

func discoveryBool(v bool) *bool { return &v }

func TestDiscoveryConservativeRoutes(t *testing.T) {
	a := &ModelInfo{ID: "public", ContextLength: 200, MaxCompletionTokens: 40, InputTokenLimit: 180, Operations: []string{"chat", "classification"}, SupportedInputModalities: []string{"text", "image"}, Thinking: &ThinkingSupport{Levels: []string{"low", "high"}}}
	b := cloneModelInfo(a)
	b.ContextLength = 100
	b.MaxCompletionTokens = 20
	b.InputTokenLimit = 0
	b.Operations = []string{"chat"}
	b.SupportedInputModalities = nil
	b.Thinking.Levels = []string{"high"}
	c := ConservativeDiscoveryMetadata([]*ModelInfo{a, b})
	if c.Capabilities.ContextWindow != 100 || c.Capabilities.MaxOutputTokens != 20 || c.Capabilities.InputTokenLimit != 0 || c.Capabilities.InputModalities != nil || !reflect.DeepEqual(c.Capabilities.Operations, []string{"chat"}) || !reflect.DeepEqual(c.Capabilities.Reasoning.EffortLevels, []string{"high"}) {
		t.Fatalf("not conservative: %#v", c.Capabilities)
	}
	if c.Provenance["context_window"].Source != "unknown" {
		t.Fatal("legacy field acquired source provenance")
	}
	b.ContextLength = 0
	b.Operations = nil
	b.Thinking = nil
	c = ConservativeDiscoveryMetadata([]*ModelInfo{a, b})
	if c.Capabilities.ContextWindow != 0 || c.Capabilities.Operations != nil || c.Capabilities.Reasoning != nil {
		t.Fatalf("missing route guessed: %#v", c.Capabilities)
	}
}

func TestDiscoveryOperationsKnownEmptyVersusUnknown(t *testing.T) {
	for _, tc := range []struct {
		name       string
		operations []string
		known      bool
	}{
		{"disjoint", []string{"embedding"}, true}, {"empty", []string{}, true}, {"unknown", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := []*ModelInfo{{Operations: []string{"chat"}}, {DiscoveryMetadata: &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{Operations: tc.operations}}}}
			d := ConservativeDiscoveryMetadata(routes)
			if (d.Capabilities.Operations != nil) != tc.known || len(d.Capabilities.Operations) != 0 {
				t.Fatalf("intersection=%#v known=%v", d.Capabilities.Operations, tc.known)
			}
			_, hasProvenance := d.Provenance["operations"]
			if hasProvenance != tc.known {
				t.Fatalf("known empty provenance lost: %#v", d)
			}
			cloned := cloneModelInfo(&ModelInfo{DiscoveryMetadata: d})
			if (cloned.DiscoveryMetadata.Capabilities.Operations != nil) != tc.known {
				t.Fatal("metadata clone lost known empty operations")
			}
			if (DiscoveryCapabilitiesForModel(&ModelInfo{Operations: tc.operations}).Operations != nil) != tc.known {
				t.Fatal("legacy clone lost known empty operations")
			}
		})
	}
}

func TestDiscoveryOperationsNegativeEvidenceSurvivesUnknown(t *testing.T) {
	for _, operations := range [][]string{{"embedding"}, {}} {
		for _, routes := range [][]*ModelInfo{
			{{Operations: operations}, {}, {Operations: []string{"chat"}}},
			{{}, {Operations: []string{"chat"}}, {Operations: operations}},
			{{Operations: []string{"chat"}}, {Operations: operations}, {}},
		} {
			d := ConservativeDiscoveryMetadata(routes)
			if d.Capabilities.Operations == nil || len(d.Capabilities.Operations) != 0 {
				t.Fatalf("negative evidence lost: %#v", d.Capabilities.Operations)
			}
		}
	}
	if d := ConservativeDiscoveryMetadata([]*ModelInfo{{Operations: []string{"chat"}}, {}}); d.Capabilities.Operations != nil {
		t.Fatal("known chat plus unknown must remain unknown")
	}
}

func TestDiscoveryModalityNegativeEvidenceSurvivesUnknown(t *testing.T) {
	for _, modalities := range [][]string{{"image"}, {}} {
		negative := &ModelInfo{SupportedInputModalities: modalities, SupportedOutputModalities: modalities}
		text := &ModelInfo{SupportedInputModalities: []string{"text"}, SupportedOutputModalities: []string{"text"}}
		for _, routes := range [][]*ModelInfo{{negative, {}}, {{}, negative}, {negative, text, {}}, {{}, text, negative}, {text, negative, {}}} {
			c := ConservativeDiscoveryMetadata(routes).Capabilities
			if c.InputModalities == nil || len(c.InputModalities) != 0 || c.OutputModalities == nil || len(c.OutputModalities) != 0 {
				t.Fatalf("negative modalities lost: %#v", c)
			}
		}
	}
	c := ConservativeDiscoveryMetadata([]*ModelInfo{{SupportedInputModalities: []string{"text"}, SupportedOutputModalities: []string{"text"}}, {}}).Capabilities
	if c.InputModalities != nil || c.OutputModalities != nil {
		t.Fatal("positive text plus unknown must not establish modalities")
	}
}

func TestDiscoverySyntheticAndEstablishedSeparation(t *testing.T) {
	m := &ModelInfo{ID: "public", ContextLength: 999, Thinking: &ThinkingSupport{Levels: []string{"low", "medium", "high"}}, SyntheticThinking: true}
	if DiscoveryCapabilitiesForModel(m).Reasoning != nil || m.Thinking == nil {
		t.Fatal("synthetic metadata advertised or runtime changed")
	}
	m.DiscoveryMetadata = &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{Reasoning: &DiscoveryReasoning{Supported: false}}}
	c := DiscoveryCapabilitiesForModel(m)
	if c.ContextWindow != 0 || c.Reasoning == nil || c.Reasoning.Supported || c.Reasoning.CanDisable != nil {
		t.Fatalf("runtime defaults leaked into established capabilities: %#v", c)
	}
	raw, err := json.Marshal(m)
	if err != nil || strings.Contains(string(raw), "Discovery") || strings.Contains(string(raw), "Synthetic") {
		t.Fatalf("internal metadata serialized: %s %v", raw, err)
	}
}

func TestDiscoveryMetadataCloneIsolation(t *testing.T) {
	m := &ModelInfo{ID: "public", DiscoveryMetadata: &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{Operations: []string{"chat"}, InputModalities: []string{"text"}, OutputModalities: []string{"text"}, SupportedParameters: []string{"temperature"}, Reasoning: &DiscoveryReasoning{Supported: true, CanDisable: discoveryBool(false), EffortLevels: []string{"high"}, TokenBudget: &DiscoveryTokenBudget{Max: 100}}}, Provenance: map[string]FieldProvenance{"operations": {Source: "admin"}}, Coverage: &DiscoveryCoverage{KnownFields: []string{"operations"}, UnknownFields: []string{"context_window"}}}}
	c := cloneModelInfo(m)
	c.DiscoveryMetadata.Capabilities.Operations[0] = "bad"
	c.DiscoveryMetadata.Capabilities.InputModalities[0] = "bad"
	c.DiscoveryMetadata.Capabilities.OutputModalities[0] = "bad"
	c.DiscoveryMetadata.Capabilities.SupportedParameters[0] = "bad"
	*c.DiscoveryMetadata.Capabilities.Reasoning.CanDisable = true
	c.DiscoveryMetadata.Capabilities.Reasoning.EffortLevels[0] = "bad"
	c.DiscoveryMetadata.Capabilities.Reasoning.TokenBudget.Max = 1
	c.DiscoveryMetadata.Provenance["operations"] = FieldProvenance{Source: "default"}
	c.DiscoveryMetadata.Coverage.KnownFields[0] = "bad"
	c.DiscoveryMetadata.Coverage.UnknownFields[0] = "bad"
	d := m.DiscoveryMetadata
	if d.Capabilities.Operations[0] != "chat" || d.Capabilities.InputModalities[0] != "text" || d.Capabilities.OutputModalities[0] != "text" || d.Capabilities.SupportedParameters[0] != "temperature" || *d.Capabilities.Reasoning.CanDisable || d.Capabilities.Reasoning.EffortLevels[0] != "high" || d.Capabilities.Reasoning.TokenBudget.Max != 100 || d.Provenance["operations"].Source != "admin" || d.Coverage.KnownFields[0] != "operations" || d.Coverage.UnknownFields[0] != "context_window" {
		t.Fatal("clone shares metadata")
	}
}

func TestDiscoveryRegistryUsesEachClientAndInventorySemantics(t *testing.T) {
	r := GetGlobalRegistry()
	const id = "discovery-all-routes-test"
	const a = "discovery-client-a"
	const b = "discovery-client-b"
	t.Cleanup(func() { r.UnregisterClient(a); r.UnregisterClient(b) })
	r.RegisterClient(a, "test", []*ModelInfo{{ID: id, ContextLength: 200, Operations: []string{"chat"}}})
	r.RegisterClient(b, "test", []*ModelInfo{{ID: id, ContextLength: 100}})
	lookup := func() *ModelInfo {
		for _, m := range r.GetAvailableDiscoveryModelInfos() {
			if m.ID == id {
				return m
			}
		}
		return nil
	}
	m := lookup()
	if m == nil || m.DiscoveryMetadata.Capabilities.ContextWindow != 100 || m.DiscoveryMetadata.Capabilities.Operations != nil || m.DiscoveryMetadata.Coverage.RouteCount != 2 {
		t.Fatalf("selected-route metadata advertised: %#v", m)
	}
	r.SetModelQuotaExceeded(b, id)
	m = lookup()
	if m == nil || m.DiscoveryMetadata.Coverage.RouteCount != 2 {
		t.Fatal("quota route lost from conservative inventory")
	}
	r.SuspendClientModel(b, id, "manual")
	m = lookup()
	if m == nil || m.DiscoveryMetadata.Coverage.RouteCount != 1 || len(m.DiscoveryMetadata.Capabilities.Operations) != 1 {
		t.Fatal("manually excluded route retained")
	}
}

func TestDiscoveryProvenanceAggregation(t *testing.T) {
	stamp := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	mk := func(source string, stale bool) *ModelInfo {
		return &ModelInfo{DiscoveryMetadata: &DiscoveryMetadata{Capabilities: &DiscoveryCapabilities{ContextWindow: 100}, Provenance: map[string]FieldProvenance{"context_window": {Source: source, FetchedAt: stamp, SourceRevision: "abc123", Stale: stale}}}}
	}
	c := ConservativeDiscoveryMetadata([]*ModelInfo{mk("provider-api", false), mk("admin", true)})
	p := c.Provenance["context_window"]
	if p.Source != "mixed" || !p.Stale || !p.FetchedAt.Equal(stamp) {
		t.Fatalf("bad provenance: %#v", p)
	}
	if p := SafeFieldProvenance(FieldProvenance{Source: "https://secret.example/token", SourceRevision: "https://secret.example/token"}); p.Source != "unknown" || p.SourceRevision != "" {
		t.Fatal("unsafe provenance retained")
	}
}
