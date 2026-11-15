package modelcatalogapply

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type Config = modelcatalogconfig.Config
type ReasoningOverride = modelcatalogconfig.ReasoningOverride

func Apply(models []pluginapi.CatalogModel, config Config) {
	operations := config.Operations
	capabilities := config.Capabilities
	for i := range models {
		model := &models[i]
		if values, ok := operations[model.ID]; ok {
			model.Capabilities.Operations = append([]string(nil), values...)
			MarkOverride(model, "operations")
		}
		override, ok := capabilities[model.ID]
		if !ok {
			continue
		}
		capabilities := &model.Capabilities
		if override.ContextWindow != nil {
			capabilities.ContextWindow = *override.ContextWindow
			MarkOverride(model, "context_window")
		}
		if override.MaxOutputTokens != nil {
			capabilities.MaxOutputTokens = *override.MaxOutputTokens
			MarkOverride(model, "max_output_tokens")
		}
		if override.InputTokenLimit != nil {
			capabilities.InputTokenLimit = *override.InputTokenLimit
			MarkOverride(model, "input_token_limit")
		}
		if override.InputModalities != nil {
			capabilities.InputModalities = append([]string{}, override.InputModalities...)
			MarkOverride(model, "input_modalities")
		}
		if override.OutputModalities != nil {
			capabilities.OutputModalities = append([]string{}, override.OutputModalities...)
			MarkOverride(model, "output_modalities")
		}
		if override.SupportedParameters != nil {
			capabilities.SupportedParameters = append([]string{}, override.SupportedParameters...)
			MarkOverride(model, "supported_parameters")
		}
		if override.Reasoning != nil {
			ApplyReasoningOverride(capabilities, *override.Reasoning)
			MarkOverride(model, "reasoning")
		}
	}
}

func ApplyReasoningOverride(capabilities *pluginapi.CatalogCapabilities, override ReasoningOverride) {
	if !*override.Supported {
		capabilities.Reasoning = &pluginapi.CatalogReasoning{Supported: false}
		return
	}
	reasoning := CloneReasoning(capabilities.Reasoning)
	if reasoning == nil {
		reasoning = &pluginapi.CatalogReasoning{}
	}
	reasoning.Supported = true
	if override.CanDisable != nil {
		value := *override.CanDisable
		reasoning.CanDisable = &value
	}
	if override.EffortLevels != nil {
		reasoning.EffortLevels = append([]string{}, override.EffortLevels...)
	}
	if override.TokenBudget != nil {
		reasoning.TokenBudget = &pluginapi.CatalogTokenBudget{
			Min: override.TokenBudget.Min, Max: override.TokenBudget.Max, DynamicAllowed: override.TokenBudget.DynamicAllowed,
		}
	}
	capabilities.Reasoning = reasoning
}

func CloneReasoning(source *pluginapi.CatalogReasoning) *pluginapi.CatalogReasoning {
	if source == nil {
		return nil
	}
	clone := *source
	if source.CanDisable != nil {
		value := *source.CanDisable
		clone.CanDisable = &value
	}
	clone.EffortLevels = append([]string(nil), source.EffortLevels...)
	if source.TokenBudget != nil {
		budget := *source.TokenBudget
		clone.TokenBudget = &budget
	}
	return &clone
}

func MarkOverride(model *pluginapi.CatalogModel, field string) {
	if model.Provenance == nil {
		model.Provenance = make(map[string]pluginapi.CatalogProvenance)
	}
	model.Provenance[field] = pluginapi.CatalogProvenance{Source: "admin"}
	if coverage := model.Coverage; coverage != nil {
		known := false
		for _, existing := range coverage.KnownFields {
			known = known || existing == field
		}
		if !known {
			coverage.KnownFields = append(coverage.KnownFields, field)
		}
		unknown := make([]string, 0, len(coverage.UnknownFields))
		for _, existing := range coverage.UnknownFields {
			if existing != field {
				unknown = append(unknown, existing)
			}
		}
		coverage.UnknownFields = unknown
	}
}
