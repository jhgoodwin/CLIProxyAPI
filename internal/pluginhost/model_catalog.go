package pluginhost

import (
	"fmt"
	"sort"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// callHostModelsList projects live registry metadata onto an explicit safe DTO.
// It never serializes registry entries, configuration, or credential objects.
func (h *Host) callHostModelsList(request []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if errDecode := json.Unmarshal(request, &fields); errDecode != nil {
		return nil, fmt.Errorf("decode host models list request: %w", errDecode)
	}
	if fields == nil {
		return nil, fmt.Errorf("host models list request must be an object")
	}
	for key, raw := range fields {
		switch key {
		case "host_callback_id":
			var callbackID string
			if string(raw) == "null" || json.Unmarshal(raw, &callbackID) != nil {
				return nil, fmt.Errorf("host models list host_callback_id must be a string")
			}
		case "options":
			var options map[string]json.RawMessage
			if errDecode := json.Unmarshal(raw, &options); errDecode != nil || options == nil || len(options) != 0 {
				return nil, fmt.Errorf("host models list does not support options")
			}
		default:
			return nil, fmt.Errorf("unsupported host models list option %q", key)
		}
	}

	infos := registry.GetGlobalRegistry().GetAvailableDiscoveryModelInfos()
	response := pluginapi.ModelCatalogResponse{
		SchemaVersion: 1,
		Object:        "list",
		Data:          make([]pluginapi.CatalogModel, 0, len(infos)),
	}
	for _, info := range infos {
		if info != nil {
			response.Data = append(response.Data, catalogModelFromInfo(info))
		}
	}
	sort.Slice(response.Data, func(i, j int) bool { return response.Data[i].ID < response.Data[j].ID })
	return marshalRPCResult(response)
}

func catalogModelFromInfo(info *registry.ModelInfo) pluginapi.CatalogModel {
	established := registry.DiscoveryCapabilitiesForModel(info)
	capabilities := pluginapi.CatalogCapabilities{
		Operations:          established.Operations,
		ContextWindow:       positiveCatalogLimit(established.ContextWindow),
		MaxOutputTokens:     positiveCatalogLimit(established.MaxOutputTokens),
		InputTokenLimit:     positiveCatalogLimit(established.InputTokenLimit),
		InputModalities:     catalogModalities(established.InputModalities),
		OutputModalities:    catalogModalities(established.OutputModalities),
		SupportedParameters: append([]string(nil), established.SupportedParameters...),
	}
	if r := established.Reasoning; r != nil {
		capabilities.Reasoning = &pluginapi.CatalogReasoning{Supported: r.Supported, EffortLevels: append([]string(nil), r.EffortLevels...)}
		if r.CanDisable != nil {
			v := *r.CanDisable
			capabilities.Reasoning.CanDisable = &v
		}
		if r.TokenBudget != nil {
			b := r.TokenBudget
			capabilities.Reasoning.TokenBudget = &pluginapi.CatalogTokenBudget{Min: b.Min, Max: b.Max, DynamicAllowed: b.DynamicAllowed}
		}
	}
	var provenance map[string]pluginapi.CatalogProvenance
	var coverage *pluginapi.CatalogCoverage
	if d := info.DiscoveryMetadata; d != nil {
		allowed := map[string]bool{"operations": capabilities.Operations != nil, "context_window": capabilities.ContextWindow > 0, "max_output_tokens": capabilities.MaxOutputTokens > 0, "input_token_limit": capabilities.InputTokenLimit > 0, "input_modalities": capabilities.InputModalities != nil, "output_modalities": capabilities.OutputModalities != nil, "supported_parameters": len(capabilities.SupportedParameters) > 0, "reasoning": capabilities.Reasoning != nil}
		provenance = map[string]pluginapi.CatalogProvenance{}
		for field, p := range d.Provenance {
			if !allowed[field] {
				continue
			}
			p = registry.SafeFieldProvenance(p)
			v := pluginapi.CatalogProvenance{Source: p.Source, SourceRevision: p.SourceRevision, Stale: p.Stale}
			if !p.FetchedAt.IsZero() {
				t := p.FetchedAt
				v.FetchedAt = &t
			}
			provenance[field] = v
		}
		if d.Coverage != nil {
			coverage = &pluginapi.CatalogCoverage{RouteCount: d.Coverage.RouteCount, KnownFields: []string{}, UnknownFields: []string{}}
			for _, field := range []string{"operations", "context_window", "max_output_tokens", "input_token_limit", "input_modalities", "output_modalities", "supported_parameters", "reasoning"} {
				if allowed[field] {
					coverage.KnownFields = append(coverage.KnownFields, field)
				} else {
					coverage.UnknownFields = append(coverage.UnknownFields, field)
				}
			}
		}
	}
	object := info.Object
	if object == "" {
		object = "model"
	}
	return pluginapi.CatalogModel{
		ID: info.ID, Object: object, OwnedBy: info.OwnedBy,
		DisplayName: info.DisplayName, Description: info.Description,
		Capabilities: capabilities, Provenance: provenance, Coverage: coverage,
	}
}

func positiveCatalogLimit(value int) int {
	if value > 0 {
		return value
	}
	return 0
}

func catalogModalities(values []string) []string {
	if values == nil {
		return nil
	}
	normalized := []string{}
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value != "" && !seen[value] {
			seen[value] = true
			normalized = append(normalized, value)
		}
	}
	return normalized
}
