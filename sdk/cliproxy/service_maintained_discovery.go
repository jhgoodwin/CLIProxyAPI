package cliproxy

import (
	"strconv"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// enrichMaintainedDiscoveryModels reads raw discovery snapshots to avoid
// normalized defaults. Codex plan routes also supply explicit completion limits.
func enrichMaintainedDiscoveryModels(provider string, models []*ModelInfo, codexPlanCatalog bool) []*ModelInfo {
	var data []byte
	var revision uint64
	switch provider {
	case "devin":
		data, revision = registry.GetDevinModelsSnapshot()
	case "codex":
		data, revision = registry.GetCodexClientModelsSnapshot()
	default:
		return models
	}
	return enrichMaintainedDiscoverySnapshot(provider, models, data, revision, codexPlanCatalog)
}

func enrichMaintainedDiscoverySnapshot(provider string, models []*ModelInfo, data []byte, revision uint64, codexPlanCatalog bool) []*ModelInfo {
	if models == nil {
		return nil
	}
	rows := maintainedDiscoveryRows(provider, data)
	out := make([]*ModelInfo, len(models))
	for i, model := range models {
		if model == nil {
			continue
		}
		// Provider/account facts (including explicitly unknown fields) outrank
		// maintained templates. Do not replace existing source metadata.
		if model.DiscoveryMetadata != nil {
			out[i] = model
			continue
		}
		id := model.MetadataModelID
		if id == "" {
			id = model.ID
		}
		row, exact := rows[id]
		if !exact && provider == "devin" {
			// ResolveDevinChatModelUID explicitly strips this namespace before
			// wire resolution. Nothing else (case, punctuation, effort suffix)
			// is an identity equivalence for discovery.
			if strings.HasPrefix(id, "devin/") {
				row = rows[strings.TrimPrefix(id, "devin/")]
			} else {
				row = rows["devin/"+id]
			}
		}
		clone := *model
		clone.DiscoveryMetadata = maintainedDiscoveryMetadata(provider, row, revision)
		// The selected plan catalog supplies this limit independently of the client template.
		if provider == "codex" && codexPlanCatalog && model.MaxCompletionTokens > 0 {
			clone.DiscoveryMetadata.Capabilities.MaxOutputTokens = model.MaxCompletionTokens
			clone.DiscoveryMetadata.Provenance["max_output_tokens"] = registry.FieldProvenance{Source: "maintained-catalog"}
		}
		applyMaintainedDiscoveryOverrides(&clone, model)
		out[i] = &clone
	}
	return out
}

// Duplicate identities are ambiguous; never select a row by ordering or union.
func maintainedDiscoveryRows(provider string, data []byte) map[string]json.RawMessage {
	var rows []json.RawMessage
	if provider == "devin" {
		var envelope struct {
			Devin  []json.RawMessage `json:"devin"`
			Models []json.RawMessage `json:"models"`
		}
		if json.Unmarshal(data, &envelope) == nil {
			rows = envelope.Devin
			if len(rows) == 0 {
				rows = envelope.Models
			}
		} else {
			_ = json.Unmarshal(data, &rows)
		}
	} else if provider == "codex" {
		var envelope struct {
			Models []json.RawMessage `json:"models"`
		}
		if json.Unmarshal(data, &envelope) == nil {
			rows = envelope.Models
		}
	}
	out := make(map[string]json.RawMessage, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		var identity struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		}
		if json.Unmarshal(row, &identity) != nil {
			continue
		}
		id := identity.ID
		if provider == "codex" {
			id = identity.Slug
		}
		if id == "" {
			continue
		}
		if seen[id] {
			out[id] = nil
			continue
		}
		seen[id] = true
		out[id] = row
	}
	return out
}

func maintainedDiscoveryMetadata(provider string, row json.RawMessage, revision uint64) *registry.DiscoveryMetadata {
	d := &registry.DiscoveryMetadata{Capabilities: &registry.DiscoveryCapabilities{}, Provenance: make(map[string]registry.FieldProvenance)}
	c := d.Capabilities
	source := "maintained-catalog"
	if provider == "codex" {
		source = "client-template"
	}
	mark := func(field string) {
		d.Provenance[field] = registry.FieldProvenance{Source: source, SourceRevision: strconv.FormatUint(revision, 10)}
	}
	if provider == "devin" {
		var raw ModelInfo
		if json.Unmarshal(row, &raw) != nil {
			return d
		}
		if raw.ContextLength > 0 {
			c.ContextWindow = raw.ContextLength
			mark("context_window")
		}
		if raw.InputTokenLimit > 0 {
			c.InputTokenLimit = raw.InputTokenLimit
			mark("input_token_limit")
		}
		if raw.MaxCompletionTokens > 0 {
			c.MaxOutputTokens = raw.MaxCompletionTokens
		} else if raw.OutputTokenLimit > 0 {
			c.MaxOutputTokens = raw.OutputTokenLimit
		}
		if c.MaxOutputTokens > 0 {
			mark("max_output_tokens")
		}
		if raw.Operations != nil {
			c.Operations = raw.Operations
			mark("operations")
		}
		if raw.SupportedInputModalities != nil {
			c.InputModalities = raw.SupportedInputModalities
			mark("input_modalities")
		}
		if raw.SupportedOutputModalities != nil {
			c.OutputModalities = raw.SupportedOutputModalities
			mark("output_modalities")
		}
		if t := raw.Thinking; t != nil && (len(t.Levels) > 0 || t.Min > 0 || t.Max > 0 || t.ZeroAllowed || t.DynamicAllowed) {
			c.Reasoning = &registry.DiscoveryReasoning{Supported: true, EffortLevels: t.Levels}
			if t.Min > 0 || t.Max > 0 {
				c.Reasoning.TokenBudget = &registry.DiscoveryTokenBudget{Min: t.Min, Max: t.Max, DynamicAllowed: t.DynamicAllowed}
			}
			var flags struct {
				Thinking struct {
					ZeroAllowed *bool `json:"zero_allowed"`
				} `json:"thinking"`
			}
			_ = json.Unmarshal(row, &flags)
			c.Reasoning.CanDisable = flags.Thinking.ZeroAllowed
			for _, effort := range t.Levels {
				if effort == "none" {
					canDisable := true
					c.Reasoning.CanDisable = &canDisable
				}
			}
			mark("reasoning")
		}
	} else if provider == "codex" {
		var raw struct {
			ContextWindow int      `json:"context_window"`
			Inputs        []string `json:"input_modalities"`
			Levels        []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		}
		if json.Unmarshal(row, &raw) != nil {
			return d
		}
		if raw.ContextWindow > 0 {
			c.ContextWindow = raw.ContextWindow
			mark("context_window")
		}
		if raw.Inputs != nil {
			c.InputModalities = raw.Inputs
			mark("input_modalities")
		}
		for _, level := range raw.Levels {
			if level.Effort == "" {
				continue
			}
			if c.Reasoning == nil {
				c.Reasoning = &registry.DiscoveryReasoning{Supported: true}
			}
			c.Reasoning.EffortLevels = append(c.Reasoning.EffortLevels, level.Effort)
			if level.Effort == "none" {
				canDisable := true
				c.Reasoning.CanDisable = &canDisable
			}
			mark("reasoning")
		}
		// Client templates do not prove plan entitlement, maximum output,
		// output modalities or CPA operations. Leave those fields unknown.
	}
	return d
}

func applyMaintainedDiscoveryOverrides(target, configured *ModelInfo) {
	d := target.DiscoveryMetadata
	c := d.Capabilities
	mark := func(field string) { d.Provenance[field] = registry.FieldProvenance{Source: "administrator"} }
	if configured.MaxContextLength > 0 {
		c.ContextWindow = configured.MaxContextLength
		mark("context_window")
	}
	if configured.ExplicitOperations {
		c.Operations = append([]string{}, configured.Operations...)
		mark("operations")
	}
	if configured.ExplicitOutputModalities {
		c.OutputModalities = append([]string{}, configured.SupportedOutputModalities...)
		mark("output_modalities")
	}
	if configured.ExplicitInputModalities {
		c.InputModalities = append([]string{}, configured.SupportedInputModalities...)
		mark("input_modalities")
	}
	if configured.ExplicitThinking {
		c.Reasoning = registry.DiscoveryCapabilitiesForModel(&ModelInfo{Thinking: configured.Thinking}).Reasoning
		mark("reasoning")
	}
}
