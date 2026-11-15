package registry

import (
	"sort"
	"time"
)

// GetOpenAIModelCapabilities projects only established, public capability facts.
// Every eligible route participates; one route's unknown cannot be filled by another.
func (r *ModelRegistry) GetOpenAIModelCapabilities() map[string]map[string]any {
	r.mutex.RLock()
	defer r.mutex.RUnlock()

	result := make(map[string]map[string]any)
	now := time.Now()
	clients := make([]string, 0, len(r.clientModelInfos))
	for client := range r.clientModelInfos {
		clients = append(clients, client)
	}
	sort.Strings(clients)
	for id, registration := range r.models {
		available, _ := modelRegistrationAvailability(registration, now)
		if !available || registration.Info == nil {
			continue
		}
		var routes []*ModelInfo
		for _, client := range clients {
			info := r.clientModelInfos[client][id]
			if info == nil {
				continue
			}
			if reason, suspended := registration.SuspendedClients[client]; suspended && !isQuotaSuspension(reason) {
				continue
			}
			// The generic discovery view permits OutputTokenLimit as a fallback.
			// This endpoint deliberately uses MaxCompletionTokens only for legacy facts.
			route := cloneModelInfo(info)
			route.OutputTokenLimit = 0
			routes = append(routes, route)
		}
		if len(routes) == 0 {
			continue
		}
		c := ConservativeDiscoveryMetadata(routes).Capabilities
		fields := make(map[string]any)
		for name, values := range map[string][]string{
			"input_modalities":     c.InputModalities,
			"output_modalities":    c.OutputModalities,
			"supported_parameters": c.SupportedParameters,
		} {
			if values != nil {
				fields[name] = values
			}
		}
		if c.ContextWindow > 0 {
			fields["context_window"] = c.ContextWindow
		}
		if c.MaxOutputTokens > 0 {
			fields["max_output_tokens"] = c.MaxOutputTokens
		}
		if c.SupportedReasoningLevels != nil {
			fields["supported_reasoning_levels"] = c.SupportedReasoningLevels
		}
		result[id] = fields
	}
	return result
}
