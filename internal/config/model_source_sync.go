package config

import "fmt"

// ModelSourceSync is explicitly enabled per configured route; provider names never
// select adapters implicitly. Source polling does not enable inference endpoints.
type ModelSourceSync struct {
	Sources []ModelSource `yaml:"sources" json:"sources,omitempty"`
}

// ModelSource associates a configured provider with an authoritative wire schema.
// Compatibility names select exact openai-compatibility entries. The native
// anthropic adapter can select provider "claude" for configured API-key auths.
type ModelSource struct {
	Provider string `yaml:"provider" json:"provider"`
	Kind     string `yaml:"kind" json:"kind"`
	// Inventory explicitly permits newly discovered IDs to be registered. Otherwise
	// synchronization only enriches existing configured model identities.
	Inventory bool `yaml:"inventory" json:"inventory"`
}

func (m ModelSourceSync) Validate() error {
	seen := make(map[string]bool)
	for _, source := range m.Sources {
		if source.Provider == "" || seen[source.Provider] {
			return fmt.Errorf("model-source-sync requires unique nonempty provider names")
		}
		seen[source.Provider] = true
		if (source.Kind == "anthropic") != (source.Provider == "claude") {
			return fmt.Errorf("anthropic source requires the native claude provider; compatible providers require a compatible inventory adapter")
		}
		switch source.Kind {
		case "openrouter", "anthropic", "openai", "nvidia", "deepseek", "local-strata":
		default:
			return fmt.Errorf("unsupported model-source-sync adapter %q", source.Kind)
		}
	}
	return nil
}
