package modelcatalogconfig

// OpenAIFields projects the same administrator override as the native catalog,
// allowing only the six ecosystem fields. It never creates model inventory.
func (config Config) OpenAIFields(id string, existing map[string]any) map[string]any {
	result := make(map[string]any, len(existing))
	for k, v := range existing {
		result[k] = v
	}
	override, ok := config.Capabilities[id]
	if !ok {
		return result
	}
	if override.ContextWindow != nil {
		result["context_window"] = *override.ContextWindow
	}
	if override.MaxOutputTokens != nil {
		result["max_output_tokens"] = *override.MaxOutputTokens
	}
	if override.InputModalities != nil {
		result["input_modalities"] = append([]string{}, override.InputModalities...)
	}
	if override.OutputModalities != nil {
		result["output_modalities"] = append([]string{}, override.OutputModalities...)
	}
	if override.SupportedParameters != nil {
		result["supported_parameters"] = append([]string{}, override.SupportedParameters...)
	}
	if reasoning := override.Reasoning; reasoning != nil {
		if !*reasoning.Supported {
			result["supported_reasoning_levels"] = []string{}
		} else if reasoning.EffortLevels != nil {
			result["supported_reasoning_levels"] = append([]string{}, reasoning.EffortLevels...)
		}
	}
	return result
}
