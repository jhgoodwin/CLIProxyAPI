package cliproxy

import (
	"reflect"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

func TestMaintainedDiscoveryDevinExactRawIdentity(t *testing.T) {
	data := []byte(`{"devin":[
		{"id":"exact","context_length":100,"max_completion_tokens":20,"inputTokenLimit":90,"supportedInputModalities":["text"],"supportedOutputModalities":["text"],"operations":["chat"]},
		{"id":"variant-high","context_length":900,"supportedInputModalities":["text","image"]},
		{"id":"Case.ID","outputTokenLimit":17},
		{"id":"explicit","thinking":{"levels":["low","high"],"zero_allowed":false}}
	]}`)
	models := []*ModelInfo{
		{ID: "devin/exact", ContextLength: 999, Thinking: &registry.ThinkingSupport{Levels: []string{"low", "medium", "high"}}, SyntheticThinking: true},
		{ID: "devin/variant", ContextLength: 900, SupportedInputModalities: []string{"text", "image"}, Thinking: &registry.ThinkingSupport{Levels: []string{"high"}}, Operations: []string{"chat"}},
		{ID: "devin/variant-high"},
		{ID: "devin/case-id"},
		{ID: "Case.ID"},
		{ID: "public-alias", MetadataModelID: "devin/exact"},
		{ID: "exact", MetadataModelID: "missing"},
		{ID: "explicit"}, nil,
	}
	before := make([]ModelInfo, len(models))
	for i, m := range models {
		if m != nil {
			before[i] = *m
		}
	}
	out := enrichMaintainedDiscoverySnapshot("devin", models, data, 42, false)
	for i, m := range models {
		if m == nil {
			if out[i] != nil {
				t.Fatal("nil model changed")
			}
			continue
		}
		if !reflect.DeepEqual(*m, before[i]) {
			t.Fatalf("input model %d mutated", i)
		}
		actual := *out[i]
		actual.DiscoveryMetadata = nil
		if !reflect.DeepEqual(actual, before[i]) {
			t.Fatalf("runtime/request behavior changed for model %d", i)
		}
	}
	c := out[0].DiscoveryMetadata.Capabilities
	if c.ContextWindow != 100 || c.MaxOutputTokens != 20 || c.InputTokenLimit != 90 || !reflect.DeepEqual(c.Operations, []string{"chat"}) || c.Reasoning != nil {
		t.Fatalf("raw exact row not preserved: %+v", c)
	}
	for _, i := range []int{1, 3, 6} {
		if !reflect.DeepEqual(out[i].DiscoveryMetadata.Capabilities, &registry.DiscoveryCapabilities{}) {
			t.Fatalf("inferred capabilities for normalized/unknown model %d: %+v", i, out[i].DiscoveryMetadata.Capabilities)
		}
	}
	if out[2].DiscoveryMetadata.Capabilities.ContextWindow != 900 || out[2].DiscoveryMetadata.Capabilities.Reasoning != nil {
		t.Fatal("exact variant lost or suffix invented reasoning")
	}
	if out[4].DiscoveryMetadata.Capabilities.MaxOutputTokens != 17 {
		t.Fatal("explicit outputTokenLimit lost")
	}
	if !reflect.DeepEqual(c, out[5].DiscoveryMetadata.Capabilities) {
		t.Fatal("canonical metadata identity not honored for alias")
	}
	r := out[7].DiscoveryMetadata.Capabilities.Reasoning
	if r == nil || !reflect.DeepEqual(r.EffortLevels, []string{"low", "high"}) || r.CanDisable == nil || *r.CanDisable || r.TokenBudget != nil {
		t.Fatalf("explicit reasoning not preserved: %+v", r)
	}
	for _, p := range out[0].DiscoveryMetadata.Provenance {
		if p.Source != "maintained-catalog" || p.SourceRevision != "42" || !p.FetchedAt.IsZero() {
			t.Fatalf("invented provenance: %+v", p)
		}
	}
}

func TestMaintainedDiscoveryCodexTemplateFieldsOnly(t *testing.T) {
	data := []byte(`{"models":[{"slug":"exact","context_window":100,"max_context_window":900,"input_modalities":["text","image"],"supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]}]}`)
	models := []*ModelInfo{
		{ID: "public", MetadataModelID: "exact", ContextLength: 900, MaxCompletionTokens: 500, Operations: []string{"chat"}},
		{ID: "exact-fast"}, {ID: "Exact"}, {ID: "exact", MetadataModelID: "missing"},
	}
	out := enrichMaintainedDiscoverySnapshot("codex", models, data, 8, false)
	c := out[0].DiscoveryMetadata.Capabilities
	if c.ContextWindow != 100 || !reflect.DeepEqual(c.InputModalities, []string{"text", "image"}) || c.MaxOutputTokens != 0 || c.Operations != nil || c.OutputModalities != nil {
		t.Fatalf("template overclaimed or lost fields: %+v", c)
	}
	if c.Reasoning == nil || !reflect.DeepEqual(c.Reasoning.EffortLevels, []string{"low", "high"}) || c.Reasoning.CanDisable != nil || c.Reasoning.TokenBudget != nil {
		t.Fatalf("invented reasoning controls: %+v", c.Reasoning)
	}
	for _, p := range out[0].DiscoveryMetadata.Provenance {
		if p.Source != "client-template" || p.SourceRevision != "8" || !p.FetchedAt.IsZero() {
			t.Fatalf("bad template provenance: %+v", p)
		}
	}
	for _, m := range out[1:] {
		if !reflect.DeepEqual(m.DiscoveryMetadata.Capabilities, &registry.DiscoveryCapabilities{}) {
			t.Fatalf("nonexact slug acquired capabilities: %+v", m.DiscoveryMetadata.Capabilities)
		}
	}
}

func TestMaintainedDiscoveryPreservesSourceAndAdministrator(t *testing.T) {
	source := &registry.DiscoveryMetadata{Capabilities: &registry.DiscoveryCapabilities{ContextWindow: 77}, Provenance: map[string]registry.FieldProvenance{"context_window": {Source: "provider-api"}}}
	models := []*ModelInfo{
		{ID: "exact", DiscoveryMetadata: source},
		{ID: "exact", MaxContextLength: 333, ExplicitThinking: true, Thinking: &registry.ThinkingSupport{Levels: []string{"custom"}}, ExplicitInputModalities: true, SupportedInputModalities: []string{"audio"}},
	}
	out := enrichMaintainedDiscoverySnapshot("devin", models, []byte(`[{"id":"exact","context_length":100}]`), 5, false)
	if out[0] != models[0] || out[0].DiscoveryMetadata != source {
		t.Fatal("provider-api metadata overwritten")
	}
	c := out[1].DiscoveryMetadata.Capabilities
	if c.ContextWindow != 333 || !reflect.DeepEqual(c.InputModalities, []string{"audio"}) || c.Reasoning == nil || !reflect.DeepEqual(c.Reasoning.EffortLevels, []string{"custom"}) {
		t.Fatalf("administrator overrides lost: %+v", c)
	}
	for _, field := range []string{"context_window", "input_modalities", "reasoning"} {
		if out[1].DiscoveryMetadata.Provenance[field].Source != "administrator" {
			t.Fatalf("override %s lacks provenance", field)
		}
	}
}

func TestMaintainedDiscoveryExplicitOperationsAndOutputModalities(t *testing.T) {
	for _, provider := range []string{"devin", "codex"} {
		models := []*ModelInfo{
			{ID: "unknown", Operations: []string{"chat"}, SupportedOutputModalities: []string{"image"}},
			{ID: "unknown", ExplicitOperations: true, Operations: []string{"chat"}, ExplicitOutputModalities: true, SupportedOutputModalities: []string{"image"}},
			{ID: "unknown", ExplicitOperations: true, Operations: []string{}, ExplicitOutputModalities: true, SupportedOutputModalities: []string{}},
		}
		out := enrichMaintainedDiscoverySnapshot(provider, models, nil, 1, false)
		inherited := out[0].DiscoveryMetadata.Capabilities
		if inherited.Operations != nil || inherited.OutputModalities != nil {
			t.Fatalf("%s promoted inherited metadata to administrator evidence: %+v", provider, inherited)
		}
		explicit := out[1].DiscoveryMetadata.Capabilities
		if !reflect.DeepEqual(explicit.Operations, []string{"chat"}) || !reflect.DeepEqual(explicit.OutputModalities, []string{"image"}) {
			t.Fatalf("%s lost explicit overrides: %+v", provider, explicit)
		}
		empty := out[2].DiscoveryMetadata.Capabilities
		if empty.Operations == nil || len(empty.Operations) != 0 || empty.OutputModalities == nil || len(empty.OutputModalities) != 0 {
			t.Fatalf("%s lost intentionally empty overrides: %+v", provider, empty)
		}
		for _, model := range out[1:] {
			for _, field := range []string{"operations", "output_modalities"} {
				if model.DiscoveryMetadata.Provenance[field].Source != "administrator" {
					t.Fatalf("%s override %s lacks administrator provenance", provider, field)
				}
			}
		}
		explicit.Operations[0] = "changed"
		explicit.OutputModalities[0] = "changed"
		if models[1].Operations[0] != "chat" || models[1].SupportedOutputModalities[0] != "image" {
			t.Fatalf("%s discovery overrides share mutable runtime slices", provider)
		}
	}
}

func TestMaintainedDiscoveryCurrentRegistrySnapshots(t *testing.T) {
	for _, provider := range []string{"devin", "codex"} {
		var data []byte
		if provider == "devin" {
			data, _ = registry.GetDevinModelsSnapshot()
		} else {
			data, _ = registry.GetCodexClientModelsSnapshot()
		}
		rows := maintainedDiscoveryRows(provider, data)
		for id, row := range rows {
			if row == nil {
				continue
			}
			model := &ModelInfo{ID: "public-alias", MetadataModelID: id}
			out := enrichMaintainedDiscoveryModels(provider, []*ModelInfo{model}, false)
			if out[0].DiscoveryMetadata == nil || out[0].DiscoveryMetadata.Capabilities == nil {
				t.Fatalf("%s snapshot not used", provider)
			}
			break
		}
	}
	m := &ModelInfo{ID: "unknown", ContextLength: 1000}
	if out := enrichMaintainedDiscoveryModels("openai", []*ModelInfo{m}, false); out[0] != m || out[0].DiscoveryMetadata != nil {
		t.Fatal("Codex templates leaked into OpenAI API discovery")
	}
}

func TestMaintainedDiscoveryDuplicateIdentityUnknown(t *testing.T) {
	for _, data := range []string{`[{"id":"exact","context_length":100},{"id":"exact","context_length":999}]`, `invalid`} {
		out := enrichMaintainedDiscoverySnapshot("devin", []*ModelInfo{{ID: "exact", ContextLength: 999}}, []byte(data), 1, false)
		if !reflect.DeepEqual(out[0].DiscoveryMetadata.Capabilities, &registry.DiscoveryCapabilities{}) {
			t.Fatal("ambiguous/invalid snapshot became discovery evidence")
		}
	}
}
