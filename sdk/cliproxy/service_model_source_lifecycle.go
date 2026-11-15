package cliproxy

import (
	"net/http"
	"path/filepath"
	"strings"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelcatalogsync"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/watcher/synthesizer"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

type modelSourceOwner struct {
	auth     *coreauth.Auth
	provider string
}

// modelSourceRoute is pure: config commits can reconcile workers without taking
// any auth locks while holding the configuration publication lock.
func modelSourceRoute(cfg *internalconfig.Config, a *coreauth.Auth, provider string) (modelcatalogsync.Route, internalconfig.ModelSource, bool) {
	var selected internalconfig.ModelSource
	if cfg == nil || a == nil || cfg.Home.Enabled || a.Disabled || a.Status == coreauth.StatusDisabled || a.AuthKind() != "apikey" {
		return modelcatalogsync.Route{}, selected, false
	}
	found := false
	for _, source := range cfg.ModelSourceSync.Sources {
		if source.Provider == provider {
			selected, found = source, true
			break
		}
	}
	if !found {
		return modelcatalogsync.Route{}, selected, false
	}
	if coreauth.IsConfigAPIKeyAuth(a) {
		// Runtime auth reconciliation follows config commit. Never start a request
		// with credentials from the previous config during that interval.
		auths, err := synthesizer.NewConfigSynthesizer().Synthesize(&synthesizer.SynthesisContext{
			Config: cfg, Now: time.Now(), IDGenerator: synthesizer.NewStableIDGenerator(),
		})
		if err != nil {
			return modelcatalogsync.Route{}, selected, false
		}
		current := false
		for _, candidate := range auths {
			if candidate.ID == a.ID && candidate.ProxyURL == a.ProxyURL &&
				candidate.Attributes["api_key"] == a.Attributes["api_key"] &&
				candidate.Attributes["base_url"] == a.Attributes["base_url"] {
				current = true
				break
			}
		}
		if !current {
			return modelcatalogsync.Route{}, selected, false
		}
	}
	base := strings.TrimRight(a.Attributes["base_url"], "/")
	headers := make(http.Header)
	proxy := cfg.ProxyURL
	if a.ProxyURL != "" {
		proxy = a.ProxyURL
	}
	if selected.Kind == "anthropic" && provider == "claude" {
		entry := resolveConfigClaudeKeyForConfig(cfg, a)
		if entry == nil {
			return modelcatalogsync.Route{}, selected, false
		}
		if base == "" {
			base = strings.TrimRight(entry.BaseURL, "/")
		}
		if base == "" {
			base = "https://api.anthropic.com"
		}
		if !strings.HasSuffix(base, "/v1") {
			base += "/v1"
		}
		for k, v := range entry.Headers {
			headers.Set(k, v)
		}
		headers.Set("anthropic-version", "2026-10-21")
	} else {
		matched := false
		for _, compat := range cfg.OpenAICompatibility {
			if compat.Name != provider {
				continue
			}
			if compat.Disabled {
				return modelcatalogsync.Route{}, selected, false
			}
			matched = true
			if base == "" {
				base = strings.TrimRight(compat.BaseURL, "/")
			}
			for k, v := range compat.Headers {
				headers.Set(k, v)
			}
			break
		}
		if !matched {
			return modelcatalogsync.Route{}, selected, false
		}
	}
	key := a.Attributes["api_key"]
	if key == "" || base == "" {
		return modelcatalogsync.Route{}, selected, false
	}
	if selected.Kind == "anthropic" {
		headers.Set("x-api-key", key)
	} else {
		headers.Set("Authorization", "Bearer "+key)
	}
	return modelcatalogsync.Route{ID: a.ID, Kind: selected.Kind, BaseURL: base, Headers: headers,
		CacheDir: filepath.Join(cfg.AuthDir, "model-source-cache"), TransportIdentity: proxy,
		Owner: modelSourceOwner{auth: a.Clone(), provider: provider}}, selected, true
}
