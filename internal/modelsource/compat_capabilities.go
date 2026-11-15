package modelsource

// These adapters describe explicit wire schemas, never provider-name or URL
// detection. Generic OpenAI and NVIDIA sources remain inventory-only.
func decodeDeepSeek(obj object, c *Capabilities) error {
	const kind = "deepseek"
	var err error
	c.ContextLength, err = number(kind, obj, "context_window", "account")
	if err != nil {
		return err
	}
	c.MaxOutputTokens, err = number(kind, obj, "max_output_tokens", "account")
	if err != nil {
		return err
	}
	c.InputModalities, err = list(kind, obj, "input_modalities", "account")
	if err != nil {
		return err
	}
	c.OutputModalities, err = list(kind, obj, "output_modalities", "account")
	if err != nil {
		return err
	}
	c.SupportedParameters, err = list(kind, obj, "supported_parameters", "account")
	if err != nil {
		return err
	}
	effort, err := nested(obj, "effort")
	if err != nil {
		return err
	}
	c.Reasoning.Efforts, err = list(kind, effort, "supported_levels", "account")
	if c.Reasoning.Efforts.Known {
		c.Reasoning.Efforts.Provenance.Field = "effort.supported_levels"
	}
	// An effort allowlist does not establish thinking controls or disable support.
	// default_level and api_capabilities are deliberately not consumed.
	return err
}

func decodeLocalStrata(obj object, c *Capabilities) error {
	const kind = "local-strata"
	architecture, err := nested(obj, "architecture")
	if err != nil {
		return err
	}
	c.InputModalities, err = list(kind, architecture, "input_modalities", "account")
	if err != nil {
		return err
	}
	if c.InputModalities.Known {
		c.InputModalities.Provenance.Field = "architecture.input_modalities"
	}
	c.OutputModalities, err = list(kind, architecture, "output_modalities", "account")
	if err != nil {
		return err
	}
	if c.OutputModalities.Known {
		c.OutputModalities.Provenance.Field = "architecture.output_modalities"
	}
	meta, err := nested(obj, "meta")
	if err != nil {
		return err
	}
	c.ContextLength, err = number(kind, meta, "n_ctx", "account")
	if c.ContextLength.Known {
		c.ContextLength.Provenance.Field = "meta.n_ctx"
	}
	return err
}
