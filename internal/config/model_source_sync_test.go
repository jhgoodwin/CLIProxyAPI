package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy"
	"gopkg.in/yaml.v3"
)

const modelSourceSyncYAML = `model-source-sync:
  sources:
    - provider: compatible
      kind: openrouter
      inventory: true
    - provider: claude
      kind: anthropic
      inventory: false
    - provider: generic
      kind: openai
      inventory: true
    - provider: gpu
      kind: nvidia
      inventory: true
`

func TestModelSourceSyncLoadSaveMigrateRoundTrip(t *testing.T) {
	for _, layout := range []string{"legacy", "v8"} {
		t.Run(layout, func(t *testing.T) {
			raw := "port: 8317\n" + modelSourceSyncYAML
			if layout == "v8" {
				raw = "config-version: 8\nserver:\n  port: 8317\n" + modelSourceSyncYAML
				if err := config.ValidateV8Config([]byte(raw)); err != nil {
					t.Fatalf("validate supported root: %v", err)
				}
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.LoadConfig(path)
			if err != nil {
				t.Fatalf("startup load: %v", err)
			}
			want := cfg.ModelSourceSync
			if len(want.Sources) != 4 || !want.Sources[0].Inventory || want.Sources[1].Inventory {
				t.Fatalf("loaded unexpected sources: %+v", want)
			}
			for _, migrate := range []bool{false, true} {
				if err := config.SaveConfigPreserveComments(path, cfg, migrate); err != nil {
					t.Fatalf("save (migrate=%t): %v", migrate, err)
				}
				saved, errRead := os.ReadFile(path)
				if errRead != nil {
					t.Fatal(errRead)
				}
				if migrate || layout == "v8" {
					if err := config.ValidateV8Config(saved); err != nil {
						t.Fatalf("saved v8 validation: %v", err)
					}
				}
				reloaded, errLoad := config.LoadConfig(path)
				if errLoad != nil {
					t.Fatalf("reload: %v", errLoad)
				}
				if !reflect.DeepEqual(reloaded.ModelSourceSync, want) {
					t.Fatalf("save lost source configuration: got %+v, want %+v", reloaded.ModelSourceSync, want)
				}
			}
			migrated, _, err := config.NormalizeConfigLayout([]byte(raw), true)
			if err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if err := config.ValidateV8Config(migrated); err != nil {
				t.Fatalf("validate migrated root: %v", err)
			}
			parsed, err := config.ParseConfigBytes(migrated)
			if err != nil {
				t.Fatalf("parse migrated root: %v", err)
			}
			if !reflect.DeepEqual(parsed.ModelSourceSync, want) {
				t.Fatalf("migration lost source configuration: got %+v, want %+v", parsed.ModelSourceSync, want)
			}
		})
	}
}

func TestModelSourceSyncRejectsInvalidAdapters(t *testing.T) {
	for _, tc := range []struct {
		name, provider, kind, errorText string
	}{
		{"anthropic-compatible", "compatible", "anthropic", "native claude provider"},
		{"claude-compatible", "claude", "openai", "native claude provider"},
		{"unknown-kind", "compatible", "unknown", "unsupported model-source-sync adapter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(fmt.Sprintf("config-version: 8\nmodel-source-sync:\n  sources:\n    - provider: %s\n      kind: %s\n      inventory: true\n", tc.provider, tc.kind))
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			checks := map[string]func() error{
				"unmarshal": func() error { var cfg config.Config; return yaml.Unmarshal(raw, &cfg) },
				"startup":   func() error { _, err := config.LoadConfig(path); return err },
				"parse":     func() error { _, err := config.ParseConfigBytes(raw); return err },
				"v8":        func() error { return config.ValidateV8Config(raw) },
				"builder": func() error {
					cfg := &config.Config{ModelSourceSync: config.ModelSourceSync{Sources: []config.ModelSource{{Provider: tc.provider, Kind: tc.kind, Inventory: true}}}}
					service, err := cliproxy.NewBuilder().WithConfig(cfg).WithConfigPath(path).Build()
					if service != nil {
						t.Fatal("builder returned a service for invalid source configuration")
					}
					return err
				},
			}
			for name, check := range checks {
				t.Run(name, func(t *testing.T) {
					if err := check(); err == nil || !strings.Contains(err.Error(), tc.errorText) {
						t.Fatalf("got %v, want error containing %q", err, tc.errorText)
					}
				})
			}
		})
	}
}

func TestModelSourceSyncRootDoesNotForceV8Layout(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(modelSourceSyncYAML), &doc); err != nil {
		t.Fatal(err)
	}
	if config.IsV8ConfigLayout(doc.Content[0]) {
		t.Fatal("shared model-source-sync root incorrectly identifies a legacy document as v8")
	}
}
