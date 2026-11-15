package modelsource

import "fmt"

func decodeRouterCapabilities(kind string, obj object, c *Capabilities) error {
	var err error
	c.Operations, err = list(kind, obj, "endpoints", "canonical")
	if err != nil {
		return err
	}
	c.SupportedParameters, err = list(kind, obj, "supported_parameters", "canonical")
	if err != nil {
		return err
	}
	c.ContextLength, err = number(kind, obj, "context_length", "canonical")
	if err != nil {
		return err
	}
	a, err := nested(obj, "architecture")
	if err != nil {
		return err
	}
	c.InputModalities, err = list(kind, a, "input_modalities", "canonical")
	if err != nil {
		return err
	}
	c.OutputModalities, err = list(kind, a, "output_modalities", "canonical")
	if err != nil {
		return err
	}
	if c.InputModalities.Known {
		c.InputModalities.Provenance.Field = "architecture.input_modalities"
	}
	if c.OutputModalities.Known {
		c.OutputModalities.Provenance.Field = "architecture.output_modalities"
	}
	if c.InputModalities.Known {
		image := false
		for _, v := range c.InputModalities.Value {
			if v == "image" {
				image = true
			}
		}
		c.ImageInput = evidence(kind, "architecture.input_modalities", "canonical", image)
	}
	// Validate top-provider limits, but never promote them to all-route limits.
	top, err := nested(obj, "top_provider")
	if err != nil {
		return err
	}
	for _, key := range []string{"context_length", "max_completion_tokens"} {
		if _, err = number(kind, top, key, "top-provider"); err != nil {
			return err
		}
	}
	r, err := nested(obj, "reasoning")
	if err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	mandatory, err := scalar[bool](kind, r, "mandatory", "canonical")
	if err != nil {
		return err
	}
	if mandatory.Known {
		c.Reasoning.CanDisable = evidence(kind, "reasoning.mandatory", "canonical", !mandatory.Value)
	}
	c.Reasoning.BudgetSupported, err = scalar[bool](kind, r, "supports_max_tokens", "canonical")
	if err != nil {
		return err
	}
	if c.Reasoning.BudgetSupported.Known {
		c.Reasoning.BudgetSupported.Provenance.Field = "reasoning.supports_max_tokens"
	}
	c.Reasoning.Efforts, err = list(kind, r, "supported_efforts", "canonical")
	if err != nil {
		return err
	}
	if raw, ok := r["supported_efforts"]; ok && isNull(raw) {
		c.Reasoning.Efforts = evidence(kind, "reasoning.supported_efforts", "canonical", []string{"max", "xhigh", "high", "medium", "low", "minimal", "none"})
	}
	if c.Reasoning.Efforts.Known {
		c.Reasoning.Efforts.Provenance.Field = "reasoning.supported_efforts"
		c.Reasoning.EffortSupported = evidence(kind, "reasoning.supported_efforts", "canonical", len(c.Reasoning.Efforts.Value) > 0)
	}
	// Actual descriptor controls prove reasoning, unlike a name, parameter,
	// or empty object alone.
	if mandatory.Known || c.Reasoning.Efforts.Known || c.Reasoning.BudgetSupported.Known {
		c.Reasoning.Supported = evidence(kind, "reasoning", "canonical", true)
	}
	if mandatory.Known && mandatory.Value && c.Reasoning.Efforts.Known {
		for _, effort := range c.Reasoning.Efforts.Value {
			if effort == "none" { // mandatory explicitly excludes disabling, even with a null gateway allowlist.
				values := make([]string, 0, len(c.Reasoning.Efforts.Value))
				for _, v := range c.Reasoning.Efforts.Value {
					if v != "none" {
						values = append(values, v)
					}
				}
				c.Reasoning.Efforts.Value = values
				break
			}
		}
	}
	return nil
}

func support(obj object, key, path string) (Field[bool], error) {
	child, err := nested(obj, key)
	if err != nil {
		return Field[bool]{}, err
	}
	f, err := scalar[bool]("anthropic", child, "supported", "account")
	if f.Known {
		f.Provenance.Field = path + ".supported"
	}
	return f, err
}

func decodeAnthropic(obj object, c *Capabilities) error {
	// The Messages model parameter explicitly directs callers to Models API
	// availability: https://platform.claude.com/docs/en/api/messages/create.md .
	// This is an API contract, not a model-family or ID heuristic.
	c.Operations = evidence("anthropic", "messages.model", "account", []string{"/v1/messages"})
	c.OutputModalities = evidence("anthropic", "messages", "account", []string{"text"})
	var err error
	c.MaxInputTokens, err = number("anthropic", obj, "max_input_tokens", "account")
	if err != nil {
		return err
	}
	c.MaxOutputTokens, err = number("anthropic", obj, "max_tokens", "account")
	if err != nil {
		return err
	}
	caps, err := nested(obj, "capabilities")
	if err != nil {
		return err
	}
	c.ImageInput, err = support(caps, "image_input", "capabilities.image_input")
	if err != nil {
		return err
	}
	// Text is established by the Messages contract; image presence is explicit.
	// Without image metadata do not publish an exhaustive input modality list.
	if c.ImageInput.Known {
		inputs := []string{"text"}
		if c.ImageInput.Value {
			inputs = append(inputs, "image")
		}
		c.InputModalities = evidence("anthropic", "capabilities.image_input", "account", inputs)
	}
	thinking, err := nested(caps, "thinking")
	if err != nil {
		return err
	}
	c.Reasoning.Supported, err = support(caps, "thinking", "capabilities.thinking")
	if err != nil {
		return err
	}
	types, err := nested(thinking, "types")
	if err != nil {
		return err
	}
	c.Reasoning.ThinkingTypes = map[string]Field[bool]{}
	for _, key := range []string{"adaptive", "enabled", "disabled", "between_tools"} {
		f, e := support(types, key, "capabilities.thinking.types."+key)
		if e != nil {
			return e
		}
		if f.Known {
			c.Reasoning.ThinkingTypes[key] = f
		}
	}
	c.Reasoning.Adaptive = c.Reasoning.ThinkingTypes["adaptive"]
	c.Reasoning.CanDisable = c.Reasoning.ThinkingTypes["disabled"]
	c.Reasoning.BudgetSupported = c.Reasoning.ThinkingTypes["enabled"]
	c.Reasoning.EffortSupported, err = support(caps, "effort", "capabilities.effort")
	if err != nil {
		return err
	}
	efforts, err := nested(caps, "effort")
	if err != nil {
		return err
	}
	c.Reasoning.EffortLevels = map[string]Field[bool]{}
	allKnown := efforts != nil
	allowed := []string{}
	for _, key := range []string{"low", "medium", "high", "xhigh", "max"} {
		f, e := support(efforts, key, "capabilities.effort."+key)
		if e != nil {
			return e
		}
		if f.Known {
			c.Reasoning.EffortLevels[key] = f
			if f.Value {
				allowed = append(allowed, key)
			}
		} else {
			allKnown = false
		}
	}
	if allKnown {
		c.Reasoning.Efforts = evidence("anthropic", "capabilities.effort", "account", allowed)
	}
	// max_input_tokens is an input bound, not a combined context window. Effort
	// support is independent of thinking; enabled budget support has no numeric bounds.
	return nil
}

// DecodeOpenRouterEndpoints decodes per-model route constraints, not the model
// catalog's endpoint-path strings. No route is selected or discarded implicitly.
func DecodeOpenRouterEndpoints(raw []byte) (EndpointPage, error) {
	if err := validateJSON(raw); err != nil {
		return EndpointPage{}, err
	}
	root, err := asObject(raw)
	if err != nil {
		return EndpointPage{}, err
	}
	obj, err := nested(root, "data")
	if err != nil {
		return EndpointPage{}, err
	}
	if obj == nil {
		return EndpointPage{}, fmt.Errorf("data object required")
	}
	id, err := scalar[string]("openrouter", obj, "id", "canonical")
	if err != nil || !id.Known || id.Value == "" {
		return EndpointPage{}, fmt.Errorf("exact model id required")
	}
	data, ok := obj["endpoints"]
	if !ok || isNull(data) {
		return EndpointPage{}, fmt.Errorf("endpoints array required")
	}
	rows, err := rawArray(data)
	if err != nil {
		return EndpointPage{}, err
	}
	p := EndpointPage{ID: id.Value, Endpoints: make([]Endpoint, 0, len(rows))}
	for _, raw := range rows {
		row, e := asObject(raw)
		if e != nil {
			return EndpointPage{}, e
		}
		ep := Endpoint{}
		provider, e := scalar[string]("openrouter", row, "provider_name", "endpoint")
		if e != nil {
			return EndpointPage{}, e
		}
		ep.Provider = provider.Value
		tag, e := scalar[string]("openrouter", row, "tag", "endpoint")
		if e != nil {
			return EndpointPage{}, e
		}
		ep.Tag = tag.Value
		ep.Status, e = scalar[int64]("openrouter", row, "status", "endpoint")
		if e != nil {
			return EndpointPage{}, e
		}
		ep.Constraints.ContextLength, e = number("openrouter", row, "context_length", "endpoint")
		if e != nil {
			return EndpointPage{}, e
		}
		ep.Constraints.MaxInputTokens, e = number("openrouter", row, "max_prompt_tokens", "endpoint")
		if e != nil {
			return EndpointPage{}, e
		}
		ep.Constraints.MaxOutputTokens, e = number("openrouter", row, "max_completion_tokens", "endpoint")
		if e != nil {
			return EndpointPage{}, e
		}
		ep.Constraints.SupportedParameters, e = list("openrouter", row, "supported_parameters", "endpoint")
		if e != nil {
			return EndpointPage{}, e
		}
		p.Endpoints = append(p.Endpoints, ep)
	}
	return p, nil
}

// ConservativeEndpointConstraints reduces the complete explicitly eligible route
// set. Unknown on any route blocks a universal bound; no routes proves nothing.
func ConservativeEndpointConstraints(eligible []Endpoint) Capabilities {
	var c Capabilities
	if len(eligible) == 0 {
		return c
	}
	c.ContextLength = minimum(eligible, func(c Capabilities) Field[int64] { return c.ContextLength })
	c.MaxInputTokens = minimum(eligible, func(c Capabilities) Field[int64] { return c.MaxInputTokens })
	c.MaxOutputTokens = minimum(eligible, func(c Capabilities) Field[int64] { return c.MaxOutputTokens })
	c.SupportedParameters = intersect(eligible)
	return c
}
func minimum(routes []Endpoint, get func(Capabilities) Field[int64]) Field[int64] {
	result := get(routes[0].Constraints)
	for _, r := range routes {
		v := get(r.Constraints)
		if !v.Known {
			return Field[int64]{}
		}
		if v.Value < result.Value {
			result = v
		}
	}
	result.Provenance.Scope = "eligible-routes"
	return result
}
func intersect(routes []Endpoint) Field[[]string] {
	first := routes[0].Constraints.SupportedParameters
	if !first.Known {
		return Field[[]string]{}
	}
	values := append([]string{}, first.Value...)
	for _, route := range routes[1:] {
		f := route.Constraints.SupportedParameters
		if !f.Known {
			return Field[[]string]{}
		}
		set := map[string]bool{}
		for _, v := range f.Value {
			set[v] = true
		}
		next := []string{}
		for _, v := range values {
			if set[v] {
				next = append(next, v)
			}
		}
		values = next
	}
	return evidence("openrouter", "supported_parameters", "eligible-routes", values)
}
