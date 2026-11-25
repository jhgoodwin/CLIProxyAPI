package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	proxyconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/pluginhost"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const (
	prototypeTenantKey = "prototype-tenant-key"
	prototypeUpstream  = "prototype-policy-upstream"
	prototypeModel     = "prototype-policy-model"
)

func TestTenantPolicyHTTPAcceptancePrototype(t *testing.T) {
	const stockKey = "prototype-stock-key"
	const requestBody = `{"model":"` + prototypeModel + `","input":"hello","stream":false}`
	t.Setenv("MANAGEMENT_PASSWORD", "")
	// The server helper uses the process-wide registry; keep these cases serial.
	var previousConfigProvider sdkaccess.Provider
	for _, provider := range sdkaccess.RegisteredProviders() {
		if provider.Identifier() == sdkaccess.DefaultAccessProviderName {
			previousConfigProvider = provider
			break
		}
	}
	t.Cleanup(func() {
		if previousConfigProvider != nil {
			sdkaccess.RegisterProvider(sdkaccess.AccessProviderTypeConfigAPIKey, previousConfigProvider)
		} else {
			sdkaccess.UnregisterProvider(sdkaccess.AccessProviderTypeConfigAPIKey)
		}
	})

	for _, tc := range []struct {
		name               string
		required, healthy  bool
		key                string
		status, dispatches int
		response           string
	}{
		{"stock-unconfigured", false, false, stockKey, http.StatusOK, 1, `"id":"resp-1"`},
		{"required-healthy", true, true, prototypeTenantKey, http.StatusOK, 1, `"id":"resp-1"`},
		// Keep the valid stock key to catch fallback when required policy is missing.
		{"required-unavailable", true, false, stockKey, http.StatusInternalServerError, 0, "required request policy unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const policyYAML = `
plugins:
  enabled: true
  configs:
    tenant-policy:
      enabled: true
      required: true
      mode: identity
`
			configYAML := "api-keys: [" + stockKey + "]\n"
			if tc.required {
				configYAML += policyYAML
			}
			var cfg proxyconfig.Config
			if err := yaml.Unmarshal([]byte(configYAML), &cfg); err != nil {
				t.Fatal(err)
			}
			cfg.Plugins.Dir = t.TempDir() // Empty: do not load the operator's plugins.
			ctx := context.Background()
			host := pluginhost.New()
			t.Cleanup(func() {
				host.ApplyConfig(ctx, &proxyconfig.Config{}) // Clear required intent and unregister the exclusive guard on shutdown.
				host.ShutdownAll()
			})
			host.ApplyConfig(ctx, &cfg)
			policy := &prototypeTenantPolicy{}
			if tc.healthy {
				// Substitute only plugin callbacks; keep real host registration and enforcement.
				host.RegisterPluginForTest("tenant-policy", pluginapi.Plugin{
					SchemaVersion: pluginabi.SchemaVersionRequiredPolicy,
					Capabilities: pluginapi.Capabilities{
						FrontendAuthProvider: policy, FrontendAuthProviderExclusive: true,
						RequestInterceptor: policy, RequestInterceptorRequired: true,
					},
				})
			}
			host.RegisterFrontendAuthProviders()
			server := newTestServerWithConfig(t, &cfg, WithPluginHost(host))
			upstream := &prototypePolicyDispatch{}
			manager := server.handlers.AuthManager
			manager.RegisterExecutor(upstream)
			credential := &auth.Auth{ID: prototypeUpstream, Provider: upstream.Identifier(), Status: auth.StatusActive}
			if _, err := manager.Register(ctx, credential); err != nil {
				t.Fatal(err)
			}
			models := registry.GetGlobalRegistry()
			models.RegisterClient(credential.ID, credential.Provider, []*registry.ModelInfo{{ID: prototypeModel}})
			t.Cleanup(func() { models.UnregisterClient(credential.ID) })

			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(requestBody))
			req.Header.Set("Authorization", "Bearer "+tc.key)
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.server.Handler.ServeHTTP(response, req)
			calls := upstream.executionCalls
			t.Logf("HTTP %d; upstream dispatches=%d; tenant auth calls=%d; tenant attempt checks=%d", response.Code, calls, policy.authCalls, policy.attemptChecks)
			if response.Code != tc.status || calls != tc.dispatches || !strings.Contains(response.Body.String(), tc.response) {
				t.Fatalf("HTTP %d, dispatches=%d, body=%s; want HTTP %d, dispatches=%d, body containing %q", response.Code, calls, response.Body, tc.status, tc.dispatches, tc.response)
			}
			if tc.healthy && (policy.authCalls != 1 || policy.attemptChecks != 1) {
				t.Fatal("healthy request did not run tenant auth and selected-attempt policy exactly once")
			}
		})
	}
}

type prototypePolicyDispatch struct {
	mockServerStreamingCaptureExecutor
}

func (e *prototypePolicyDispatch) Execute(ctx context.Context, credential *auth.Auth, req coreexecutor.Request, opts coreexecutor.Options) (coreexecutor.Response, error) {
	e.executionCalls++
	return e.mockServerStreamingCaptureExecutor.Execute(ctx, credential, req, opts)
}

type prototypeTenantPolicy struct{ authCalls, attemptChecks int }

func (*prototypeTenantPolicy) Identifier() string { return "prototype-tenant-auth" }

func (p *prototypeTenantPolicy) Authenticate(_ context.Context, req pluginapi.FrontendAuthRequest) (pluginapi.FrontendAuthResponse, error) {
	p.authCalls++
	return pluginapi.FrontendAuthResponse{Authenticated: req.Headers.Get("Authorization") == "Bearer "+prototypeTenantKey, Principal: "prototype-tenant"}, nil
}

func (*prototypeTenantPolicy) InterceptRequestBeforeAuth(context.Context, pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
	return pluginapi.RequestInterceptResponse{}, nil
}

func (p *prototypeTenantPolicy) InterceptRequestAfterAuth(_ context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
	p.attemptChecks++
	if req.Principal != "prototype-tenant" || req.AuthID != prototypeUpstream {
		return pluginapi.RequestInterceptResponse{Terminate: true, StatusCode: http.StatusForbidden}, nil
	}
	return pluginapi.RequestInterceptResponse{}, nil
}
