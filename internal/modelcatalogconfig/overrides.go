// Package modelcatalogconfig shares exact-ID administrator metadata between listings.
package modelcatalogconfig

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Catalog overrides are exact public IDs, never patterns or provider-family guesses.
type CapabilityOverride struct {
	ContextWindow       *int               `yaml:"context_window"`
	MaxOutputTokens     *int               `yaml:"max_output_tokens"`
	InputTokenLimit     *int               `yaml:"input_token_limit"`
	InputModalities     []string           `yaml:"input_modalities"`
	OutputModalities    []string           `yaml:"output_modalities"`
	SupportedParameters []string           `yaml:"supported_parameters"`
	Reasoning           *ReasoningOverride `yaml:"reasoning"`
}

type ReasoningOverride struct {
	Supported    *bool                `yaml:"supported"`
	CanDisable   *bool                `yaml:"can_disable"`
	EffortLevels []string             `yaml:"effort_levels"`
	TokenBudget  *TokenBudgetOverride `yaml:"token_budget"`
}

type TokenBudgetOverride struct {
	Min            int  `yaml:"min"`
	Max            int  `yaml:"max"`
	DynamicAllowed bool `yaml:"dynamic_allowed"`
}

type Config struct {
	Enabled      bool                          `yaml:"enabled"`
	Priority     int                           `yaml:"priority"`
	Required     bool                          `yaml:"required"`
	Operations   map[string][]string           `yaml:"operations"`
	Capabilities map[string]CapabilityOverride `yaml:"capabilities"`
}

func Parse(raw []byte) (Config, error) {
	var config Config
	if len(raw) != 0 {
		decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
		decoder.KnownFields(true)
		if err := decoder.Decode(&config); err != nil {
			return Config{}, fmt.Errorf("decode model-catalog config: %w", err)
		}
	}
	if err := ValidateOperations(config.Operations); err != nil {
		return Config{}, err
	}
	for id, override := range config.Capabilities {
		if err := ValidateCapabilityOverride(id, override); err != nil {
			return Config{}, err
		}
	}
	return config, nil
}

func ValidateOperations(operations map[string][]string) error {
	allowed := map[string]bool{"chat": true, "image-generation": true, "embedding": true, "speech-generation": true, "transcription": true, "video-generation": true, "classification": true}
	for id, values := range operations {
		if strings.TrimSpace(id) == "" || len(values) == 0 {
			return fmt.Errorf("operations require a model ID and nonempty list")
		}
		seen := make(map[string]bool)
		for _, operation := range values {
			if !allowed[operation] || seen[operation] {
				return fmt.Errorf("invalid or duplicate operation for model %q", id)
			}
			seen[operation] = true
		}
	}
	return nil
}

func ValidateCapabilityOverride(id string, override CapabilityOverride) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("capability overrides require a model ID")
	}
	fields := 0
	positive := func(name string, value *int) error {
		if value == nil {
			return nil
		}
		fields++
		if *value <= 0 {
			return fmt.Errorf("capability override for model %q %s must be positive", id, name)
		}
		return nil
	}
	if err := positive("context_window", override.ContextWindow); err != nil {
		return err
	}
	if err := positive("max_output_tokens", override.MaxOutputTokens); err != nil {
		return err
	}
	if err := positive("input_token_limit", override.InputTokenLimit); err != nil {
		return err
	}
	for _, list := range []struct {
		name   string
		values []string
	}{
		{"input_modalities", override.InputModalities},
		{"output_modalities", override.OutputModalities},
		{"supported_parameters", override.SupportedParameters},
	} {
		if list.values == nil {
			continue
		}
		if list.name == "supported_parameters" && len(list.values) == 0 {
			return fmt.Errorf("capability override for model %q supported_parameters must be nonempty when set; omit it to leave the host value", id)
		}
		fields++
		if err := ValidateStringList(list.name, list.values); err != nil {
			return fmt.Errorf("capability override for model %q %w", id, err)
		}
	}
	if override.Reasoning != nil {
		fields++
		if err := ValidateReasoningOverride(id, *override.Reasoning); err != nil {
			return err
		}
	}
	if fields == 0 {
		return fmt.Errorf("capability override for model %q has no fields", id)
	}
	return nil
}

func ValidateStringList(name string, values []string) error {
	seen := make(map[string]bool)
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s entries must be nonempty", name)
		}
		if seen[value] {
			return fmt.Errorf("%s has duplicate %q", name, value)
		}
		seen[value] = true
	}
	return nil
}

func ValidateReasoningOverride(id string, reasoning ReasoningOverride) error {
	if reasoning.Supported == nil {
		return fmt.Errorf("capability override for model %q reasoning.supported is required", id)
	}
	if !*reasoning.Supported {
		if reasoning.CanDisable != nil || reasoning.EffortLevels != nil || reasoning.TokenBudget != nil {
			return fmt.Errorf("capability override for model %q reasoning fields require supported: true", id)
		}
		return nil
	}
	if reasoning.EffortLevels != nil {
		if len(reasoning.EffortLevels) == 0 {
			return fmt.Errorf("capability override for model %q reasoning.effort_levels must be nonempty when set", id)
		}
		if err := ValidateStringList("reasoning.effort_levels", reasoning.EffortLevels); err != nil {
			return fmt.Errorf("capability override for model %q %w", id, err)
		}
	}
	if reasoning.TokenBudget != nil {
		budget := *reasoning.TokenBudget
		if budget.Min < 0 || budget.Max <= 0 || budget.Max < budget.Min {
			return fmt.Errorf("capability override for model %q reasoning.token_budget requires 0 <= min <= max and max > 0", id)
		}
	}
	return nil
}
