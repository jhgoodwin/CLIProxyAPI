package modelcatalogsync

import (
	"context"
	"gopkg.in/yaml.v3"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestCanaryOfficialOpenRouterSnapshot(t *testing.T) {
	path := os.Getenv("CPA_CANARY_CONFIG")
	if path == "" {
		t.Skip("explicit private canary configuration not supplied")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read private canary config")
	}
	var config struct {
		APIKeys struct {
			Compatible []struct {
				Name    string `yaml:"name"`
				BaseURL string `yaml:"base-url"`
				Keys    []struct {
					APIKey string `yaml:"api-key"`
				} `yaml:"keys"`
			} `yaml:"openai-compatibility"`
		} `yaml:"api-keys"`
	}
	if yaml.Unmarshal(data, &config) != nil {
		t.Fatal("decode private config")
	}
	for _, route := range config.APIKeys.Compatible {
		if route.Name == "openrouter" {
			if len(route.Keys) == 0 || route.Keys[0].APIKey == "" {
				t.Fatal("missing private credential")
			}
			snapshot, _, err := fetch(context.Background(), Route{Kind: "openrouter", BaseURL: route.BaseURL, Headers: http.Header{"Authorization": {"Bearer " + route.Keys[0].APIKey}}}, nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("validated full snapshot with %d models", len(snapshot.Models))
			return
		}
	}
	t.Fatal("source route missing")
}
