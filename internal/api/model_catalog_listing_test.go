package api

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"gopkg.in/yaml.v3"
)

func TestEffectiveSDKCatalogGatesReloadAndInvalid(t *testing.T) {
	var cfg config.Config
	if err := yaml.Unmarshal([]byte("client:\n  model-list-capabilities: true\nplugins:\n  enabled: true\n  configs:\n    model-catalog:\n      enabled: true\n      capabilities:\n        groq/exact:\n          context_window: 131072\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	got := effectiveSDKConfig(&cfg)
	if got.ModelCatalogOverrides == nil || got.ModelCatalogOverrides.OpenAIFields("groq/exact", nil)["context_window"] != 131072 {
		t.Fatal("backfill missing")
	}
	for _, gate := range []string{"listing", "global", "instance", "removed", "invalid"} {
		t.Run(gate, func(t *testing.T) {
			copy := cfg
			copy.Plugins.Configs = map[string]config.PluginInstanceConfig{}
			for k, v := range cfg.Plugins.Configs {
				copy.Plugins.Configs[k] = v
			}
			copy.SDKConfig.ModelCatalogOverrides = got.ModelCatalogOverrides
			switch gate {
			case "listing":
				copy.Client.ModelListCapabilities = false
			case "global":
				copy.Plugins.Enabled = false
			case "instance":
				v := copy.Plugins.Configs["model-catalog"]
				disabled := false
				v.Enabled = &disabled
				copy.Plugins.Configs["model-catalog"] = v
			case "removed":
				delete(copy.Plugins.Configs, "model-catalog")
			case "invalid":
				var v config.PluginInstanceConfig
				if err := yaml.Unmarshal([]byte("enabled: true\ncapabilities:\n  valid:\n    context_window: 10\n  bad:\n    context_window: -1\n"), &v); err != nil {
					t.Fatal(err)
				}
				copy.Plugins.Configs["model-catalog"] = v
			}
			if effectiveSDKConfig(&copy).ModelCatalogOverrides != nil {
				t.Fatal("stale/partial override survived")
			}
		})
	}
}
