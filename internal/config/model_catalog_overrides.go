package config

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogconfig"
	"gopkg.in/yaml.v3"
)

// ModelCatalogOverrideSnapshot reuses the native catalog's exact-ID administrator
// data only when both plugin gates are enabled. No executable plugin is required.
func (cfg *Config) ModelCatalogOverrideSnapshot() (*modelcatalogconfig.Config, error) {
	if cfg == nil || !cfg.Client.ModelListCapabilities || !cfg.Plugins.Enabled {
		return nil, nil
	}
	instance, ok := cfg.Plugins.Configs["model-catalog"]
	if !ok || instance.Enabled == nil || !*instance.Enabled {
		return nil, nil
	}
	raw, err := yaml.Marshal(instance.Raw)
	if err != nil {
		return nil, err
	}
	parsed, err := modelcatalogconfig.Parse(raw)
	if err != nil {
		return nil, err
	}
	// Operations and plugin lifecycle settings are not exposed to the SDK handler.
	return &modelcatalogconfig.Config{Capabilities: parsed.Capabilities}, nil
}
