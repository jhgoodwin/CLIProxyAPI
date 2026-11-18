package pluginapi

import (
	"time"

	"github.com/MoeForge/moego/json"
)

// ModelCatalogResponse is a read-only, public-safe snapshot of available models.
// Its schema version is independent of the plugin RPC schema version.
type ModelCatalogResponse struct {
	SchemaVersion int            `json:"schema_version"`
	Object        string         `json:"object"`
	Data          []CatalogModel `json:"data"`
}

// CatalogModel deliberately excludes runtime configuration and credential metadata.
type CatalogModel struct {
	ID           string                       `json:"id"`
	Object       string                       `json:"object"`
	OwnedBy      string                       `json:"owned_by,omitempty"`
	DisplayName  string                       `json:"display_name,omitempty"`
	Description  string                       `json:"description,omitempty"`
	Capabilities CatalogCapabilities          `json:"capabilities"`
	Provenance   map[string]CatalogProvenance `json:"provenance,omitempty"`
	Coverage     *CatalogCoverage             `json:"coverage,omitempty"`
}

// CatalogProvenance describes the safe origin of one established capability field.
type CatalogProvenance struct {
	Source         string     `json:"source"`
	FetchedAt      *time.Time `json:"fetched_at,omitempty"`
	SourceRevision string     `json:"source_revision,omitempty"`
	Stale          bool       `json:"stale"`
}

// CatalogCoverage makes incomplete capability knowledge explicit, not entitlement.
type CatalogCoverage struct {
	RouteCount    int      `json:"route_count"`
	KnownFields   []string `json:"known_fields"`
	UnknownFields []string `json:"unknown_fields"`
}

// CatalogCapabilities contains established metadata only; omitted fields are unknown.
// No operation or tool support is inferred from a model name or provider.
type CatalogCapabilities struct {
	Operations          []string          `json:"operations,omitempty"`
	ContextWindow       int               `json:"context_window,omitempty"`
	MaxOutputTokens     int               `json:"max_output_tokens,omitempty"`
	InputTokenLimit     int               `json:"input_token_limit,omitempty"`
	InputModalities     []string          `json:"input_modalities,omitempty"`
	OutputModalities    []string          `json:"output_modalities,omitempty"`
	SupportedParameters []string          `json:"supported_parameters,omitempty"`
	Reasoning           *CatalogReasoning `json:"reasoning,omitempty"`
}

// MarshalJSON preserves established empty operations/modalities as [], while
// unknown nil fields remain omitted, including across plugin re-encoding.
func (c CatalogCapabilities) MarshalJSON() ([]byte, error) {
	type capabilitiesAlias CatalogCapabilities
	var operations *[]string
	if c.Operations != nil {
		operations = &c.Operations
	}
	var input, output *[]string
	if c.InputModalities != nil {
		input = &c.InputModalities
	}
	if c.OutputModalities != nil {
		output = &c.OutputModalities
	}
	return json.Marshal(struct {
		Operations       *[]string `json:"operations,omitempty"`
		InputModalities  *[]string `json:"input_modalities,omitempty"`
		OutputModalities *[]string `json:"output_modalities,omitempty"`
		capabilitiesAlias
	}{Operations: operations, InputModalities: input, OutputModalities: output, capabilitiesAlias: capabilitiesAlias(c)})
}

// CatalogReasoning is present only when reasoning support metadata is available.
// False CanDisable is established metadata, not an unknown value.
type CatalogReasoning struct {
	Supported    bool                `json:"supported"`
	CanDisable   *bool               `json:"can_disable,omitempty"`
	EffortLevels []string            `json:"effort_levels,omitempty"`
	TokenBudget  *CatalogTokenBudget `json:"token_budget,omitempty"`
}

// CatalogTokenBudget describes provider-native reasoning token budget bounds.
// Zero bounds and false DynamicAllowed remain explicit once a budget is known.
type CatalogTokenBudget struct {
	Min            int  `json:"min"`
	Max            int  `json:"max"`
	DynamicAllowed bool `json:"dynamic_allowed"`
}
