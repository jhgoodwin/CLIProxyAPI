package pluginhost

import (
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestModelCatalogEstablishedProjectionAndAllowlist(t *testing.T) {
	info := &registry.ModelInfo{ID: "public-safe", MetadataModelID: "private-canonical", ContextLength: 999, Config: &registry.ModelConfig{OverrideHeader: map[string]string{"Authorization": "secret-token"}}, DiscoveryMetadata: &registry.DiscoveryMetadata{Capabilities: &registry.DiscoveryCapabilities{Operations: []string{"chat"}, Reasoning: &registry.DiscoveryReasoning{Supported: true}}, Provenance: map[string]registry.FieldProvenance{"operations": {Source: "provider-api", SourceRevision: "https://private.upstream/credential"}, "Authorization": {Source: "secret-token"}}, Coverage: &registry.DiscoveryCoverage{KnownFields: []string{"Authorization"}, UnknownFields: []string{"private-canonical"}, RouteCount: 2}}}
	got := catalogModelFromInfo(info)
	if got.Capabilities.ContextWindow != 0 || got.Capabilities.Reasoning == nil || got.Capabilities.Reasoning.CanDisable != nil {
		t.Fatalf("runtime default or false disable leaked: %#v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-canonical", "private.upstream", "credential", "Authorization", "secret-token", "can_disable", "999"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("exposed %s: %s", secret, raw)
		}
	}
	if got.Provenance["operations"].Source != "provider-api" || len(got.Provenance) != 1 || got.Coverage.RouteCount != 2 {
		t.Fatalf("safe provenance lost: %s", raw)
	}
}

func TestModelCatalogOperationsKnownEmptyRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name       string
		operations []string
		known      bool
	}{
		{"disjoint", []string{"embedding"}, true}, {"empty", []string{}, true}, {"unknown", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := registry.ConservativeDiscoveryMetadata([]*registry.ModelInfo{{Operations: []string{"chat"}}, {DiscoveryMetadata: &registry.DiscoveryMetadata{Capabilities: &registry.DiscoveryCapabilities{Operations: tc.operations}}}})
			projected := catalogModelFromInfo(&registry.ModelInfo{ID: "public", DiscoveryMetadata: d})
			raw, err := json.Marshal(projected)
			if err != nil {
				t.Fatal(err)
			}
			var fields struct {
				Capabilities map[string]json.RawMessage `json:"capabilities"`
			}
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			operations, exists := fields.Capabilities["operations"]
			if exists != tc.known || (exists && string(operations) != "[]") {
				t.Fatalf("wire operations=%s present=%v known=%v: %s", operations, exists, tc.known, raw)
			}
			var decoded pluginapi.CatalogModel
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			again, err := json.Marshal(decoded)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != string(again) {
				t.Fatalf("plugin round trip lost established operations: %s -> %s", raw, again)
			}
		})
	}
}

func TestModelCatalogNegativeEvidenceAndEmptyModalitiesRoundTrip(t *testing.T) {
	routes := []*registry.ModelInfo{
		{Operations: []string{"embedding"}, SupportedInputModalities: []string{"text"}, SupportedOutputModalities: []string{"text"}},
		{SupportedInputModalities: []string{"image"}, SupportedOutputModalities: []string{"image"}},
	}
	d := registry.ConservativeDiscoveryMetadata(routes)
	projected := catalogModelFromInfo(&registry.ModelInfo{ID: "public", DiscoveryMetadata: d})
	raw, err := json.Marshal(projected)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"operations", "input_modalities", "output_modalities"} {
		if !strings.Contains(string(raw), `"`+field+`":[]`) {
			t.Fatalf("empty negative evidence omitted: %s", raw)
		}
		if _, ok := projected.Provenance[field]; !ok {
			t.Fatalf("known-empty provenance missing for %s", field)
		}
	}
	var decoded pluginapi.CatalogModel
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(decoded)
	if err != nil || string(raw) != string(again) {
		t.Fatalf("round trip changed negative evidence: %s -> %s (%v)", raw, again, err)
	}
	unknown, err := json.Marshal(catalogModelFromInfo(&registry.ModelInfo{ID: "unknown"}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unknown), "modalities") {
		t.Fatalf("unknown modalities advertised: %s", unknown)
	}
}

func TestModelCatalogModalityNegativeEvidenceWithUnknownRoundTrip(t *testing.T) {
	for _, modalities := range [][]string{{"image"}, {}} {
		negative := &registry.ModelInfo{SupportedInputModalities: modalities, SupportedOutputModalities: modalities}
		text := &registry.ModelInfo{SupportedInputModalities: []string{"text"}, SupportedOutputModalities: []string{"text"}}
		for _, routes := range [][]*registry.ModelInfo{{negative, {}}, {{}, negative}, {negative, text, {}}, {{}, text, negative}, {text, negative, {}}} {
			model := catalogModelFromInfo(&registry.ModelInfo{ID: "public", DiscoveryMetadata: registry.ConservativeDiscoveryMetadata(routes)})
			raw, err := json.Marshal(model)
			if err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"input_modalities", "output_modalities"} {
				if !strings.Contains(string(raw), `"`+field+`":[]`) {
					t.Fatalf("negative modality lost: %s", raw)
				}
			}
			var decoded pluginapi.CatalogModel
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			again, err := json.Marshal(decoded)
			if err != nil || string(raw) != string(again) {
				t.Fatalf("negative modalities changed on roundtrip: %s -> %s (%v)", raw, again, err)
			}
		}
	}
}

func TestModelCatalogSyntheticReasoningSuppression(t *testing.T) {
	m := &registry.ModelInfo{ID: "synthetic", SyntheticThinking: true, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "high"}}}
	if got := catalogModelFromInfo(m); got.Capabilities.Reasoning != nil {
		t.Fatal("synthetic reasoning advertised")
	}
	if m.Thinking == nil {
		t.Fatal("runtime reasoning modified")
	}
	m.DiscoveryMetadata = &registry.DiscoveryMetadata{Capabilities: &registry.DiscoveryCapabilities{Reasoning: &registry.DiscoveryReasoning{Supported: false, CanDisable: catalogBoolPointer(false)}}}
	raw, err := json.Marshal(catalogModelFromInfo(m))
	if err != nil || !strings.Contains(string(raw), `"supported":false,"can_disable":false`) {
		t.Fatalf("known false lost: %s (%v)", raw, err)
	}
}
