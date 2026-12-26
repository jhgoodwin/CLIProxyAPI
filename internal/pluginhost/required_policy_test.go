package pluginhost

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

func requiredPolicyRecord(id string, interceptor pluginapi.RequestInterceptor) capabilityRecord {
	return capabilityRecord{id: id, plugin: pluginapi.Plugin{SchemaVersion: pluginabi.SchemaVersionRequiredPolicy, Capabilities: pluginapi.Capabilities{
		FrontendAuthProvider: frontendAuthProviderFunc{identifier: "tenant", authenticate: func(context.Context, pluginapi.FrontendAuthRequest) (pluginapi.FrontendAuthResponse, error) {
			return pluginapi.FrontendAuthResponse{Authenticated: true, Principal: id}, nil
		}},
		FrontendAuthProviderExclusive: true, RequestInterceptor: interceptor, RequestInterceptorRequired: true,
	}}}
}
func requirePolicyConfig(h *Host, id string) {
	enabled := true
	h.runtimeConfig = &config.Config{Plugins: config.PluginsConfig{Enabled: true, Configs: map[string]config.PluginInstanceConfig{id: {Enabled: &enabled, Required: true}}}}
}
func passingPolicy() pluginapi.RequestInterceptor {
	return requestInterceptorFunc(func(context.Context, pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
		return pluginapi.RequestInterceptResponse{}, nil
	})
}

func TestRequiredPolicyMissingOrDisabledNeverAllowsExecution(t *testing.T) {
	for _, state := range []string{"missing", "disabled", "global-disabled", "missing-auth", "missing-interceptor", "not-exclusive", "fused", "old-schema"} {
		t.Run(state, func(t *testing.T) {
			record := requiredPolicyRecord("tenant", passingPolicy())
			switch state {
			case "old-schema":
				record.plugin.SchemaVersion = pluginabi.SchemaVersionRequiredPolicy - 1
			case "missing-auth":
				record.plugin.Capabilities.FrontendAuthProvider = nil
			case "missing-interceptor":
				record.plugin.Capabilities.RequestInterceptor = nil
			case "not-exclusive":
				record.plugin.Capabilities.FrontendAuthProviderExclusive = false
			}
			h := newHostWithRecords(record)
			requirePolicyConfig(h, "tenant")
			switch state {
			case "missing":
				setHostSnapshotForTest(h, true)
			case "disabled":
				item := h.runtimeConfig.Plugins.Configs["tenant"]
				disabled := false
				item.Enabled = &disabled
				h.runtimeConfig.Plugins.Configs["tenant"] = item
			case "global-disabled":
				h.runtimeConfig.Plugins.Enabled = false
			case "fused":
				h.fusePlugin("tenant", "test", "panic")
			}
			if !h.HasRequestInterceptors() {
				t.Fatal("required policy disappeared from handler detection")
			}
			response := h.InterceptRequestBeforeAuth(context.Background(), pluginapi.RequestInterceptRequest{})
			if !response.Terminate || response.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("response = %#v", response)
			}
			_, errAuth := (&requiredPolicyAccess{host: h}).Authenticate(context.Background(), httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
			if errAuth == nil {
				t.Fatal("unavailable policy authenticated request")
			}
		})
	}
}

func TestRequiredPolicyInterceptorErrorsAndPanicsReject(t *testing.T) {
	for _, panicCall := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "panic"}[panicCall], func(t *testing.T) {
			h := newHostWithRecords(requiredPolicyRecord("tenant", requestInterceptorFunc(func(context.Context, pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
				if panicCall {
					panic("failure")
				}
				return pluginapi.RequestInterceptResponse{}, errors.New("failure")
			})))
			requirePolicyConfig(h, "tenant")
			response := h.InterceptRequestAfterAuth(context.Background(), pluginapi.RequestInterceptRequest{})
			if !response.Terminate || response.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("response = %#v", response)
			}
		})
	}
}

func TestRequiredPolicyRunsAfterRewritersAndCannotBeSkipped(t *testing.T) {
	checked := false
	policy := requiredPolicyRecord("tenant", requestInterceptorFunc(func(_ context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
		checked = true
		if string(req.Body) != "rewritten" {
			t.Fatalf("checked body = %q", req.Body)
		}
		return pluginapi.RequestInterceptResponse{}, nil
	}))
	policy.priority = 100
	rewriter := capabilityRecord{id: "rewrite", priority: 0, plugin: pluginapi.Plugin{Capabilities: pluginapi.Capabilities{RequestInterceptor: requestInterceptorFunc(func(context.Context, pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
		return pluginapi.RequestInterceptResponse{Body: []byte("rewritten")}, nil
	})}}}
	h := newHostWithRecords(policy, rewriter)
	requirePolicyConfig(h, "tenant")
	response := h.InterceptRequestAfterAuthExcept(context.Background(), pluginapi.RequestInterceptRequest{Body: []byte("original")}, "tenant")
	if response.Terminate || !checked {
		t.Fatalf("policy skipped: checked=%v, response=%#v", checked, response)
	}
}

func TestRequiredPolicyRawPatcherStillRunsPolicy(t *testing.T) {
	for _, beforeAuth := range []bool{true, false} {
		checked := false
		policy := requiredPolicyRecord("tenant", requestInterceptorFunc(func(_ context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
			checked = true
			if string(req.Body) != `{"value":"patched"}` {
				t.Fatalf("policy body = %s", req.Body)
			}
			return pluginapi.RequestInterceptResponse{Terminate: true, StatusCode: http.StatusForbidden}, nil
		}))
		policy.plugin.SchemaVersion = pluginabi.SchemaVersionRequestInterceptorBodyPatch
		patcher := funcRequestBodyPatcher(func(context.Context, []byte) (pluginapi.RequestBodyPatchResponse, error) {
			return pluginapi.RequestBodyPatchResponse{Edits: []pluginapi.RequestBodyEdit{{Start: 10, End: 18, Replacement: "patched"}}}, nil
		})
		policy.plugin.Capabilities.RequestBodyPatcherBefore = patcher
		policy.plugin.Capabilities.RequestBodyPatcherAfter = patcher
		h := newHostWithRecords(policy)
		requirePolicyConfig(h, "tenant")
		req := pluginapi.RequestInterceptRequest{Body: []byte(`{"value":"original"}`)}
		var response pluginapi.RequestInterceptResponse
		if beforeAuth {
			response = h.InterceptRequestBeforeAuthExcept(context.Background(), req, "tenant")
		} else {
			response = h.InterceptRequestAfterAuthExcept(context.Background(), req, "tenant")
		}
		if !checked || !response.Terminate || response.StatusCode != http.StatusForbidden {
			t.Fatalf("policy skipped: checked=%v response=%#v", checked, response)
		}
	}
}

func TestRequiredPolicyReloadDuringInterceptionRejects(t *testing.T) {
	var h *Host
	policy := requiredPolicyRecord("tenant", passingPolicy())
	rewriter := capabilityRecord{id: "rewrite", plugin: pluginapi.Plugin{Capabilities: pluginapi.Capabilities{RequestInterceptor: requestInterceptorFunc(func(context.Context, pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
		setHostSnapshotForTest(h, true)
		return pluginapi.RequestInterceptResponse{}, nil
	})}}}
	h = newHostWithRecords(policy, rewriter)
	requirePolicyConfig(h, "tenant")
	response := h.InterceptRequestAfterAuth(context.Background(), pluginapi.RequestInterceptRequest{})
	if !response.Terminate {
		t.Fatal("plugin unload allowed unchecked execution")
	}
}

func TestRequiredPolicyAuthenticatesConfiguredIdentityAndDeniesUnsupportedPaths(t *testing.T) {
	optional := requiredPolicyRecord("optional", passingPolicy())
	optional.priority = 100
	h := newHostWithRecords(optional, requiredPolicyRecord("tenant", passingPolicy()))
	requirePolicyConfig(h, "tenant")
	adapter := &requiredPolicyAccess{host: h}
	result, errAuth := adapter.Authenticate(context.Background(), httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	if errAuth != nil || result.Principal != "tenant" {
		t.Fatalf("result=%#v, error=%v", result, errAuth)
	}
	for _, path := range []string{"/v1/responses/compact", "/v1/images/generations", "/v1/messages/count_tokens", "/v1/realtime", "/v1/realtime/client_secrets", "/v1/models"} {
		if _, errAuth = adapter.Authenticate(context.Background(), httptest.NewRequest(http.MethodPost, path, nil)); errAuth == nil {
			t.Fatalf("allowed unsupported path %s", path)
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	request.Header.Set("Upgrade", "websocket")
	if _, errAuth = adapter.Authenticate(context.Background(), request); errAuth == nil {
		t.Fatal("allowed inbound websocket")
	}
	h.runtimeConfig.Home.Enabled = true
	if _, errAuth = adapter.Authenticate(context.Background(), httptest.NewRequest(http.MethodPost, "/v1/responses", nil)); errAuth == nil {
		t.Fatal("allowed Home execution")
	}
}

func TestRequiredPolicyAllowsAuthenticatedQuotaSummaryInEveryMode(t *testing.T) {
	calls := 0
	record := requiredPolicyRecord("tenant-policy", passingPolicy())
	record.plugin.Capabilities.FrontendAuthProvider = frontendAuthProviderFunc{identifier: "tenant", authenticate: func(_ context.Context, req pluginapi.FrontendAuthRequest) (pluginapi.FrontendAuthResponse, error) {
		calls++
		return pluginapi.FrontendAuthResponse{Authenticated: req.Headers.Get("Authorization") == "Bearer tenant-key", Principal: "tenant"}, nil
	}}
	h := newHostWithRecords(record)
	requirePolicyConfig(h, "tenant-policy")
	a := &requiredPolicyAccess{host: h}
	for _, mode := range []string{"quota", "identity"} {
		item := h.runtimeConfig.Plugins.Configs["tenant-policy"]
		if err := yaml.Unmarshal([]byte("mode: "+mode+"\n"), &item.Raw); err != nil {
			t.Fatal(err)
		}
		h.runtimeConfig.Plugins.Configs["tenant-policy"] = item
		req := httptest.NewRequest(http.MethodGet, "/v1/quota", nil)
		req.Header.Set("Authorization", "Bearer tenant-key")
		if result, err := a.Authenticate(context.Background(), req); err != nil || result == nil || result.Principal != "tenant" {
			t.Fatalf("%s: result=%#v err=%v", mode, result, err)
		}
		req.Header.Set("Authorization", "Bearer wrong")
		if _, err := a.Authenticate(context.Background(), req); err == nil {
			t.Fatalf("%s: invalid key accepted", mode)
		}
		before := calls
		if _, err := a.Authenticate(context.Background(), httptest.NewRequest(http.MethodPost, "/v1/quota", nil)); err == nil || calls != before {
			t.Fatalf("%s: POST /v1/quota reached authentication", mode)
		}
	}
}

func TestRequiredPolicyFrontendAuthHonorsOmitBody(t *testing.T) {
	seen := false
	record := requiredPolicyRecord("tenant", passingPolicy())
	record.plugin.SchemaVersion = pluginabi.SchemaVersionFrontendAuthOmitBody
	record.plugin.Capabilities.FrontendAuthProviderOmitBody = true
	record.plugin.Capabilities.FrontendAuthProvider = frontendAuthProviderFunc{identifier: "tenant", authenticate: func(_ context.Context, req pluginapi.FrontendAuthRequest) (pluginapi.FrontendAuthResponse, error) {
		seen = true
		if len(req.Body) != 0 || len(req.DecodedBody) != 0 {
			t.Fatal("required auth ignored omit-body capability")
		}
		return pluginapi.FrontendAuthResponse{Authenticated: true, Principal: "tenant"}, nil
	}}
	h := newHostWithRecords(record)
	requirePolicyConfig(h, "tenant")
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"private"}`))
	if _, err := (&requiredPolicyAccess{host: h}).Authenticate(context.Background(), req); err != nil || !seen {
		t.Fatalf("seen=%v auth error=%v", seen, err)
	}
}

func TestRequiredPolicyStaleFrontendManagerFailsClosedOnUnload(t *testing.T) {
	h := newHostWithRecords(requiredPolicyRecord("tenant", passingPolicy()))
	requirePolicyConfig(h, "tenant")
	manager := sdkaccess.NewManager()
	manager.SetProviders([]sdkaccess.Provider{&requiredPolicyAccess{host: h}})
	setHostSnapshotForTest(h, true)
	if _, errAuth := manager.Authenticate(context.Background(), httptest.NewRequest(http.MethodPost, "/v1/responses", nil)); errAuth == nil {
		t.Fatal("stale manager authenticated after required plugin unload")
	}
	if !manager.RequiresFrontendAuthentication() {
		t.Fatal("realtime credential shortcut remains enabled")
	}
}

func TestIdentityRequiredPolicyFilesBoundary(t *testing.T) {
	calls := 0
	record := requiredPolicyRecord("tenant-policy", passingPolicy())
	record.plugin.Capabilities.FrontendAuthProvider = frontendAuthProviderFunc{identifier: "tenant", authenticate: func(_ context.Context, req pluginapi.FrontendAuthRequest) (pluginapi.FrontendAuthResponse, error) {
		calls++
		return pluginapi.FrontendAuthResponse{Authenticated: req.Headers.Get("Authorization") == "Bearer tenant-key", Principal: "tenant"}, nil
	}}
	h := newHostWithRecords(record)
	requirePolicyConfig(h, "tenant-policy")
	item := h.runtimeConfig.Plugins.Configs["tenant-policy"]
	var node yaml.Node
	if err := yaml.Unmarshal([]byte("mode: identity\n"), &node); err != nil {
		t.Fatal(err)
	}
	item.Raw = *node.Content[0]
	h.runtimeConfig.Plugins.Configs["tenant-policy"] = item
	a := &requiredPolicyAccess{host: h}
	paths := map[string]map[string]bool{
		"/v1/files":                    {http.MethodGet: true, http.MethodPost: true},
		"/v1/files/file-123":           {http.MethodGet: true, http.MethodDelete: true},
		"/v1/files/file-123/content":   {http.MethodGet: true},
		"/v1/files/":                   {},
		"/v1/files//content":           {},
		"/v1/files/.":                  {},
		"/v1/files/..":                 {},
		"/v1/files/file-123/unknown":   {},
		"/v1/files/file-123/content/x": {},
		"/v1/files/file-123/other/x":   {},
		"/v1/files-other":              {},
	}
	for path, allowed := range paths {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodPut, http.MethodPatch, http.MethodHead, http.MethodOptions} {
			t.Run(method+" "+path, func(t *testing.T) {
				if got := identityAPIPath(method, path); got != allowed[method] {
					t.Fatalf("identityAPIPath = %v, want %v", got, allowed[method])
				}
				// Authenticate normalizes a single trailing slash for all routes.
				if path == "/v1/files/" {
					return
				}
				req := httptest.NewRequest(method, path, nil)
				req.Header.Set("Authorization", "Bearer tenant-key")
				before := calls
				result, err := a.Authenticate(context.Background(), req)
				if allowed[method] {
					if err != nil || result == nil || result.Principal != "tenant" || calls != before+1 {
						t.Fatalf("required authentication: result=%#v error=%v calls=%d", result, err, calls-before)
					}
					req.Header.Del("Authorization")
					if _, err := a.Authenticate(context.Background(), req); err == nil {
						t.Fatal("file route bypassed frontend authentication")
					}
				} else if err == nil || calls != before {
					t.Fatalf("unsupported route reached authentication: error=%v calls=%d", err, calls-before)
				}
			})
		}
	}
	for _, state := range []string{"quota", "home", "unavailable"} {
		t.Run(state, func(t *testing.T) {
			if state == "quota" {
				if err := yaml.Unmarshal([]byte("mode: quota\n"), &item.Raw); err != nil {
					t.Fatal(err)
				}
				h.runtimeConfig.Plugins.Configs["tenant-policy"] = item
			} else {
				item.Raw = *node.Content[0]
				h.runtimeConfig.Plugins.Configs["tenant-policy"] = item
			}
			h.runtimeConfig.Home.Enabled = state == "home"
			if state == "unavailable" {
				setHostSnapshotForTest(h, true)
			}
			for path, methods := range paths {
				for method := range methods {
					req := httptest.NewRequest(method, path, nil)
					req.Header.Set("Authorization", "Bearer tenant-key")
					before := calls
					if _, err := a.Authenticate(context.Background(), req); err == nil || calls != before {
						t.Fatalf("%s allowed %s %s", state, method, path)
					}
				}
			}
		})
	}
}

func TestIdentityRequiredPolicyFullAPIAndUnauditedPathBoundary(t *testing.T) {
	h := newHostWithRecords(requiredPolicyRecord("tenant-policy", passingPolicy()))
	requirePolicyConfig(h, "tenant-policy")
	item := h.runtimeConfig.Plugins.Configs["tenant-policy"]
	var node yaml.Node
	if err := yaml.Unmarshal([]byte("mode: identity\n"), &node); err != nil {
		t.Fatal(err)
	}
	item.Raw = *node.Content[0]
	h.runtimeConfig.Plugins.Configs["tenant-policy"] = item
	a := &requiredPolicyAccess{host: h}
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/v1/images/generations"}, {http.MethodPost, "/v1/images/edits"}, {http.MethodPost, "/v1/audio/speech"}, {http.MethodPost, "/v1/tts"}, {http.MethodPost, "/v1/messages/count_tokens"},
		{http.MethodGet, "/v1/responses"}, {http.MethodGet, "/backend-api/codex/responses"}, {http.MethodGet, "/v1/realtime"}, {http.MethodPost, "/v1/realtime/client_secrets"}, {http.MethodGet, "/v1/live/call"}, {http.MethodGet, "/v1/models"}, {http.MethodGet, "/v1/models/model"}, {http.MethodPost, "/v1beta/models/model:countTokens"}, {http.MethodPost, "/v1/responses/compact"}, {http.MethodPost, "/v1/videos/generations"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.method == http.MethodGet && (tc.path == "/v1/responses" || tc.path == "/v1/realtime") {
			req.Header.Set("Upgrade", "websocket")
		}
		if _, err := a.Authenticate(context.Background(), req); err != nil {
			t.Errorf("%s %s: %v", tc.method, tc.path, err)
		}
	}
	for _, tc := range []struct{ method, path string }{{http.MethodPost, "/v0/management/api-call"}, {http.MethodGet, "/amp/proxy"}, {http.MethodDelete, "/v1/responses"}, {http.MethodPost, "/v1/unknown"}} {
		if _, err := a.Authenticate(context.Background(), httptest.NewRequest(tc.method, tc.path, nil)); err == nil {
			t.Errorf("allowed %s %s", tc.method, tc.path)
		}
	}
	h.runtimeConfig.Home.Enabled = true
	if _, err := a.Authenticate(context.Background(), httptest.NewRequest(http.MethodGet, "/v1/responses", nil)); err == nil {
		t.Fatal("Home bypass")
	}
	h.runtimeConfig.Home.Enabled = false
	setHostSnapshotForTest(h, true)
	if _, err := a.Authenticate(context.Background(), httptest.NewRequest(http.MethodGet, "/v1/responses", nil)); err == nil {
		t.Fatal("missing required identity plugin allowed")
	}
}

func TestRequiredPolicyStaysUnavailableWhenReloadDirectoryFails(t *testing.T) {
	cfg := &config.Config{}
	if err := yaml.Unmarshal([]byte("plugins:\n  enabled: true\n  configs:\n    tenant:\n      enabled: true\n      required: true\n"), cfg); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg.Plugins.Dir = dir
	ctx := context.Background()
	h := New()
	t.Cleanup(func() {
		h.ApplyConfig(ctx, &config.Config{})
		h.ShutdownAll()
	})
	h.ApplyConfig(ctx, cfg)
	h.RegisterPluginForTest("tenant", requiredPolicyRecord("tenant", passingPolicy()).plugin)
	if required, unavailable := h.requiredPolicyState(); !required || unavailable {
		t.Fatalf("healthy required policy state = (%v, %v), want (true, false)", required, unavailable)
	}

	notDir := filepath.Join(dir, "unreadable-root")
	if err := os.WriteFile(notDir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Plugins.Dir = notDir
	h.ApplyConfig(ctx, cfg)
	if required, unavailable := h.requiredPolicyState(); !required || !unavailable {
		t.Fatalf("failed reload state = (%v, %v), want (true, true)", required, unavailable)
	}
	if resp := h.InterceptRequestBeforeAuth(ctx, pluginapi.RequestInterceptRequest{}); !resp.Terminate || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("failed reload response = %#v, want fail-closed 503", resp)
	}
}

func TestRequiredPolicyPatcherErrorsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		patcher func(context.Context, []byte) (pluginapi.RequestBodyPatchResponse, error)
	}{
		{
			name: "error",
			patcher: func(context.Context, []byte) (pluginapi.RequestBodyPatchResponse, error) {
				return pluginapi.RequestBodyPatchResponse{}, errors.New("patcher failed")
			},
		},
		{
			name: "invalid edits",
			patcher: func(context.Context, []byte) (pluginapi.RequestBodyPatchResponse, error) {
				return pluginapi.RequestBodyPatchResponse{Edits: []pluginapi.RequestBodyEdit{{Start: 5, End: 2}}}, nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := requiredPolicyRecord("tenant", passingPolicy())
			policy.plugin.SchemaVersion = pluginabi.SchemaVersionRequestInterceptorBodyPatch
			patcher := funcRequestBodyPatcher(tc.patcher)
			policy.plugin.Capabilities.RequestBodyPatcherBefore = patcher
			policy.plugin.Capabilities.RequestBodyPatcherAfter = patcher
			h := newHostWithRecords(policy)
			requirePolicyConfig(h, "tenant")
			req := pluginapi.RequestInterceptRequest{Body: []byte(`{"value":"original"}`)}
			if resp := h.InterceptRequestAfterAuthExcept(context.Background(), req, "tenant"); !resp.Terminate || resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("intercept response = %#v, want fail-closed 503", resp)
			}
			if resp, enforced := h.InterceptRequiredRequestAfterAuth(context.Background(), req); !enforced || !resp.Terminate || resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("required-only response = %#v enforced=%v, want fail-closed 503", resp, enforced)
			}
		})
	}
}
