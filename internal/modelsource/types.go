// Package modelsource decodes exact provider inventory evidence without ID heuristics.
// It performs no I/O and does not turn catalog membership into executable operations.
package modelsource

// Provenance contains safe schema coordinates, never credentials or upstream URLs.
type Provenance struct {
	Kind  string `json:"kind"`
	Field string `json:"field"`
	Scope string `json:"scope"`
}

// Field distinguishes unknown evidence from an explicit false, zero, or empty list.
type Field[T any] struct {
	Known      bool       `json:"known"`
	Value      T          `json:"value"`
	Provenance Provenance `json:"provenance"`
}

type Catalog struct {
	Kind   string  `json:"kind"`
	Models []Model `json:"models"`
}

type Page struct {
	Models     []Model `json:"models"`
	HasMore    bool    `json:"has_more"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

type Model struct {
	ID           string        `json:"id"`
	Name         Field[string] `json:"name"`
	Lifecycle    Field[string] `json:"lifecycle"`
	Available    Field[bool]   `json:"available"`
	Capabilities Capabilities  `json:"capabilities"`
}

type Capabilities struct {
	// Operations are exact served API paths, not inferred protocol categories.
	Operations          Field[[]string] `json:"operations"`
	InputModalities     Field[[]string] `json:"input_modalities"`
	OutputModalities    Field[[]string] `json:"output_modalities"`
	SupportedParameters Field[[]string] `json:"supported_parameters"`
	ContextLength       Field[int64]    `json:"context_length"`
	MaxInputTokens      Field[int64]    `json:"max_input_tokens"`
	MaxOutputTokens     Field[int64]    `json:"max_output_tokens"`
	ImageInput          Field[bool]     `json:"image_input"`
	Reasoning           Reasoning       `json:"reasoning"`
}

type Reasoning struct {
	Supported       Field[bool] `json:"supported"`
	CanDisable      Field[bool] `json:"can_disable"`
	Adaptive        Field[bool] `json:"adaptive"`
	BudgetSupported Field[bool] `json:"budget_supported"`
	EffortSupported Field[bool] `json:"effort_supported"`
	// Efforts is the explicit allowlist; null OpenRouter allowlists expand only
	// to documented gateway values, never guessed provider-specific efforts.
	Efforts       Field[[]string]        `json:"efforts"`
	ThinkingTypes map[string]Field[bool] `json:"thinking_types,omitempty"`
	EffortLevels  map[string]Field[bool] `json:"effort_levels,omitempty"`
}

// Endpoint records are private route evidence. Do not project provider names or
// tags into public discovery. Select eligible routes explicitly before reducing.
type Endpoint struct {
	Provider    string
	Tag         string
	Status      Field[int64]
	Constraints Capabilities
}

type EndpointPage struct {
	ID        string
	Endpoints []Endpoint
}

func evidence[T any](kind, path, scope string, value T) Field[T] {
	return Field[T]{Known: true, Value: value, Provenance: Provenance{Kind: kind, Field: path, Scope: scope}}
}
