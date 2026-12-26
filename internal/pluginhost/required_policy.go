package pluginhost

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const requiredPolicyAccessKey = "pluginhost:required-policy"

// requiredPolicyState retains configuration intent even when loading fails.
func (h *Host) requiredPolicyState() (required bool, unavailable bool) {
	if h == nil {
		return false, false
	}
	h.mu.Lock()
	cfg := h.runtimeConfig
	pending := h.requiredPolicyConfigPending
	applyGeneration := h.configApplyGeneration
	ids := make(map[string]bool)
	globallyEnabled := cfg != nil && cfg.Plugins.Enabled
	if cfg != nil {
		for id, item := range cfg.Plugins.Configs {
			if item.Required {
				ids[id] = globallyEnabled && item.Enabled != nil && *item.Enabled
			}
		}
	}
	h.mu.Unlock()
	if len(ids) == 0 {
		return false, false
	}
	if pending {
		return true, true
	}
	records := h.activeRecords()
	for id, enabled := range ids {
		found := false
		for _, record := range records {
			if record.id == id && record.applyGeneration == applyGeneration && record.plugin.SchemaVersion >= pluginabi.SchemaVersionRequiredPolicy && enabled && !h.isPluginFused(id) && h.recordCurrent(record) && record.plugin.Capabilities.RequestInterceptor != nil && record.plugin.Capabilities.FrontendAuthProvider != nil && record.plugin.Capabilities.FrontendAuthProviderExclusive && record.plugin.Capabilities.RequestInterceptorRequired {
				found = true
				break
			}
		}
		if !found {
			return true, true
		}
	}
	return true, false
}

func policyUnavailableResponse() pluginapi.RequestInterceptResponse {
	return pluginapi.RequestInterceptResponse{Terminate: true, StatusCode: http.StatusServiceUnavailable, ResponseBody: []byte(`{"error":{"message":"required request policy unavailable","type":"server_error"}}`)}
}

// requiredPolicyAccess dynamically delegates authentication so reloads cannot leave
// stale frontend provider snapshots that silently drop the required policy.
type requiredPolicyAccess struct{ host *Host }

func (*requiredPolicyAccess) Identifier() string { return requiredPolicyAccessKey }
func (a *requiredPolicyAccess) Authenticate(ctx context.Context, req *http.Request) (*sdkaccess.Result, *sdkaccess.AuthError) {
	required, unavailable := a.host.requiredPolicyState()
	if !required || unavailable {
		return nil, sdkaccess.NewInternalAuthError("required request policy unavailable", nil)
	}
	a.host.mu.Lock()
	homeEnabled := a.host.runtimeConfig != nil && a.host.runtimeConfig.Home.Enabled
	a.host.mu.Unlock()
	path := strings.TrimSuffix(req.URL.Path, "/")
	identity := a.host.identityOnlyPolicy()
	supported := req.Method == http.MethodPost && (path == "/v1/chat/completions" || path == "/v1/completions" || path == "/v1/messages" || path == "/v1/responses" || path == "/chat/completions" || path == "/completions" || path == "/messages" || path == "/responses")
	if identity {
		// Identity mode authenticates tenants without billing hooks, so registered native plugin routes qualify too.
		supported = identityAPIPath(req.Method, path) || a.host.hasNativeRouteMethod(req.Method, path)
	}
	// The masked quota summary is read-only and never executes upstream, so
	// authenticated tenants may read it in every policy mode.
	if req.Method == http.MethodGet && path == "/v1/quota" {
		supported = true
	}
	if homeEnabled || !supported || (!identity && req.Header.Get("Upgrade") != "") {
		return nil, sdkaccess.NewInternalAuthError("endpoint unavailable with required request policy", nil)
	}
	for _, record := range a.host.activeRecords() {
		caps := record.plugin.Capabilities
		if a.host.configuredRequiredPlugin(record.id) && caps.FrontendAuthProvider != nil && caps.FrontendAuthProviderExclusive && caps.RequestInterceptorRequired {
			adapter := &accessAdapter{host: a.host, pluginID: record.id, path: record.path, version: record.version, provider: caps.FrontendAuthProvider, omitBody: frontendAuthOmitsBody(record)}
			result, errAuth := adapter.Authenticate(ctx, req)
			if errAuth == nil && result != nil {
				if !a.host.requiredRecordCurrent(record) {
					return nil, sdkaccess.NewInternalAuthError("required request policy unavailable", nil)
				}
				if stillRequired, unavailable := a.host.requiredPolicyState(); !stillRequired || unavailable {
					return nil, sdkaccess.NewInternalAuthError("required request policy unavailable", nil)
				}
				return result, nil
			}
			return nil, sdkaccess.NewInvalidCredentialError()
		}
	}
	return nil, sdkaccess.NewInternalAuthError("required request policy unavailable", nil)
}

// HasRequiredRequestPolicy reports whether security interception must run for every attempt.
func (h *Host) HasRequiredRequestPolicy() bool {
	if required, _ := h.requiredPolicyState(); required {
		return true
	}
	if h != nil {
		for _, record := range h.activeRecords() {
			if record.plugin.Capabilities.RequestInterceptorRequired {
				return true
			}
		}
	}
	return false
}

func (h *Host) configuredRequiredPlugin(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runtimeConfig != nil && h.runtimeConfig.Plugins.Configs[id].Required
}

// ReauthorizeDelegatedPrincipal accepts only locally verified issuers in identity
// mode and sends them through the current plugin's frontend authorization hook.
func (a *requiredPolicyAccess) ReauthorizeDelegatedPrincipal(ctx context.Context, req *http.Request, principal, issuerProvider string) (*sdkaccess.Result, *sdkaccess.AuthError) {
	required, unavailable := a.host.requiredPolicyState()
	if !required || unavailable || !a.host.identityOnlyPolicy() {
		return nil, sdkaccess.NewInvalidCredentialError()
	}
	a.host.mu.Lock()
	homeEnabled := a.host.runtimeConfig != nil && a.host.runtimeConfig.Home.Enabled
	a.host.mu.Unlock()
	path := strings.TrimSuffix(req.URL.Path, "/")
	if homeEnabled || !identityAPIPath(req.Method, path) || (path != "/v1/realtime" && !strings.HasPrefix(path, "/v1/realtime/")) {
		return nil, sdkaccess.NewInvalidCredentialError()
	}
	for _, record := range a.host.activeRecords() {
		caps := record.plugin.Capabilities
		if a.host.configuredRequiredPlugin(record.id) && caps.FrontendAuthProvider != nil && caps.FrontendAuthProviderExclusive && caps.RequestInterceptorRequired {
			adapter := &accessAdapter{host: a.host, pluginID: record.id, path: record.path, version: record.version, provider: caps.FrontendAuthProvider, omitBody: frontendAuthOmitsBody(record)}
			if principal == "" || issuerProvider != adapter.Identifier() {
				return nil, sdkaccess.NewInvalidCredentialError()
			}
			result, err := adapter.authenticate(ctx, req, principal)
			if err != nil || result == nil || result.Principal != principal {
				return nil, sdkaccess.NewInvalidCredentialError()
			}
			if !a.host.requiredRecordCurrent(record) {
				return nil, sdkaccess.NewInvalidCredentialError()
			}
			if stillRequired, unavailable := a.host.requiredPolicyState(); !stillRequired || unavailable {
				return nil, sdkaccess.NewInvalidCredentialError()
			}
			return result, nil
		}
	}
	return nil, sdkaccess.NewInvalidCredentialError()
}

// RequireFrontendAuthentication prevents realtime secrets bypassing the policy.
func (*requiredPolicyAccess) RequireFrontendAuthentication() bool { return true }

func (h *Host) configuredRequiredIDs() map[string]bool {
	ids := make(map[string]bool)
	if h == nil {
		return ids
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runtimeConfig != nil {
		for id, item := range h.runtimeConfig.Plugins.Configs {
			if item.Required {
				ids[id] = true
			}
		}
	}
	return ids
}

// The opt-in tenant identity mode permits APIs without mandatory billing hooks.
// Other required plugins retain the strict host barrier; a failed identity plugin
// still fails authentication before reaching this route allowance.
func (h *Host) identityOnlyPolicy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runtimeConfig == nil {
		return false
	}
	found := false
	for id, item := range h.runtimeConfig.Plugins.Configs {
		if !item.Required {
			continue
		}
		var cfg struct {
			Mode string `yaml:"mode"`
		}
		if id != "tenant-policy" || item.Raw.Decode(&cfg) != nil || cfg.Mode != "identity" {
			return false
		}
		found = true
	}
	return found
}

func identityAPIPath(method, path string) bool {
	if path == "/v1/files" {
		return method == http.MethodGet || method == http.MethodPost
	}
	if strings.HasPrefix(path, "/v1/files/") {
		parts := strings.Split(strings.TrimPrefix(path, "/v1/files/"), "/")
		if parts[0] == "" || parts[0] == "." || parts[0] == ".." {
			return false
		}
		if len(parts) == 1 {
			return method == http.MethodGet || method == http.MethodDelete
		}
		return len(parts) == 2 && parts[1] == "content" && method == http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return false
	}
	if strings.HasPrefix(path, "/v1/realtime/") || strings.HasPrefix(path, "/v1/live/") {
		return true
	}
	switch path {
	case "/v1/realtime", "/v1/live", "/v1/alpha/search", "/backend-api/codex/alpha/search":
		return method == http.MethodPost || (method == http.MethodGet && path == "/v1/realtime")
	case "/v1/models", "/v1beta/models":
		return method == http.MethodGet
	case "/v1/responses", "/backend-api/codex/responses", "/responses":
		return true
	case "/v1/chat/completions", "/v1/completions", "/v1/messages", "/v1/responses/compact", "/backend-api/codex/responses/compact", "/chat/completions", "/completions", "/messages", "/v1/images/generations", "/v1/images/edits", "/v1/audio/speech", "/v1/tts", "/v1/messages/count_tokens", "/v1beta/interactions", "/v1/videos", "/v1/videos/generations", "/v1/videos/edits", "/v1/videos/extensions", "/openai/v1/videos":
		return method == http.MethodPost
	}
	if strings.HasPrefix(path, "/v1/models/") || strings.HasPrefix(path, "/v1/videos/") || strings.HasPrefix(path, "/openai/v1/videos/") {
		return method == http.MethodGet
	}
	return strings.HasPrefix(path, "/v1beta/models/")
}

// InterceptRequiredRequestBeforeAuth runs only mandatory request policy
// plugins (including their raw body patchers) for the before-auth phase. The
// boolean reports whether mandatory policy enforcement is active.
func (h *Host) InterceptRequiredRequestBeforeAuth(ctx context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, bool) {
	return h.interceptRequiredRequest(ctx, req, true)
}

// InterceptRequiredRequestAfterAuth runs only mandatory request policy
// plugins (including their raw body patchers) for the after-auth phase. The
// boolean reports whether mandatory policy enforcement is active.
func (h *Host) InterceptRequiredRequestAfterAuth(ctx context.Context, req pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, bool) {
	return h.interceptRequiredRequest(ctx, req, false)
}

func (h *Host) interceptRequiredRequest(ctx context.Context, req pluginapi.RequestInterceptRequest, beforeAuth bool) (pluginapi.RequestInterceptResponse, bool) {
	if h == nil {
		return pluginapi.RequestInterceptResponse{}, false
	}
	if _, unavailable := h.requiredPolicyState(); unavailable {
		return policyUnavailableResponse(), true
	}
	configuredRequired := h.configuredRequiredIDs()
	records := h.activeRecords()
	requiredRecords := make([]capabilityRecord, 0, len(records))
	for _, record := range records {
		if record.plugin.Capabilities.RequestInterceptorRequired || configuredRequired[record.id] {
			requiredRecords = append(requiredRecords, record)
		}
	}
	if len(configuredRequired) == 0 && len(requiredRecords) == 0 {
		return pluginapi.RequestInterceptResponse{}, false
	}
	req.Principal = sdkaccess.AuthenticatedPrincipal(ctx)
	current := pluginapi.RequestInterceptResponse{
		Headers: cloneHeader(req.Headers),
	}
	currentBase := req.Body
	bodyModified := false
	patchMethod := "RequestBodyPatcher.PatchRequestBodyAfterAuth"
	method := "RequestInterceptor.InterceptRequestAfterAuth"
	if beforeAuth {
		patchMethod = "RequestBodyPatcher.PatchRequestBodyBeforeAuth"
		method = "RequestInterceptor.InterceptRequestBeforeAuth"
	}
	appliedRequired := make(map[string]bool)
	for _, record := range requiredRecords {
		if !record.plugin.Capabilities.RequestInterceptorRequired ||
			record.plugin.SchemaVersion < pluginabi.SchemaVersionRequiredPolicy ||
			record.plugin.Capabilities.RequestInterceptor == nil ||
			h.isPluginFused(record.id) || !h.requiredRecordCurrent(record) {
			return policyUnavailableResponse(), true
		}
		patcher := requestRecordBodyPatcher(record, beforeAuth)
		interceptor := record.plugin.Capabilities.RequestInterceptor
		if patcher != nil && len(currentBase) > 0 {
			patchInput := requestPatcherInputBody(patcher, currentBase)
			patchResp, okPatch := h.callRequestBodyPatcher(ctx, record, patchMethod, patcher, patchInput)
			if !okPatch {
				return policyUnavailableResponse(), true
			}
			if len(patchResp.Edits) > 0 {
				patched, modified, errPatch := applyRequestBodyEdits(currentBase, patchResp.Edits)
				if errPatch != nil {
					return policyUnavailableResponse(), true
				}
				if modified {
					currentBase = patched
					bodyModified = true
				}
			}
		}
		nextReq := req
		nextReq.ProviderPoolAuthIDs = append([]string(nil), req.ProviderPoolAuthIDs...)
		nextReq.ProviderPoolQuota = append([]pluginapi.ProviderQuotaObservation(nil), req.ProviderPoolQuota...)
		for i := range nextReq.ProviderPoolQuota {
			nextReq.ProviderPoolQuota[i].Signals = cloneStringMap(nextReq.ProviderPoolQuota[i].Signals)
		}
		nextReq.Headers = cloneHeader(current.Headers)
		if requestInterceptorOmitsBody(record, beforeAuth) {
			nextReq.Body = nil
		} else if len(currentBase) > 0 {
			nextReq.Body = requestInterceptorInputBody(interceptor, currentBase)
		} else {
			nextReq.Body = nil
		}
		nextReq.Metadata = cloneInterceptorMetadata(req.Metadata)
		if nextReq.CallerScope == "" {
			if scope, ok := nextReq.Metadata[coreexecutor.CallerScopeMetadataKey].(string); ok {
				nextReq.CallerScope = strings.TrimSpace(scope)
			}
		} else if _, ok := nextReq.Metadata[coreexecutor.CallerScopeMetadataKey]; !ok {
			if nextReq.Metadata == nil {
				nextReq.Metadata = make(map[string]any, 1)
			}
			nextReq.Metadata[coreexecutor.CallerScopeMetadataKey] = strings.TrimSpace(nextReq.CallerScope)
		}
		if current.Path != "" {
			if nextReq.Metadata == nil {
				nextReq.Metadata = make(map[string]any, 1)
			}
			nextReq.Metadata[coreexecutor.RequestPathMetadataKey] = current.Path
		}
		var resp pluginapi.RequestInterceptResponse
		var ok bool
		if beforeAuth {
			resp, ok = h.callRequestInterceptor(ctx, record, method, func(callCtx context.Context, callReq pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
				return interceptor.InterceptRequestBeforeAuth(callCtx, callReq)
			}, nextReq)
		} else {
			resp, ok = h.callRequestInterceptor(ctx, record, method, func(callCtx context.Context, callReq pluginapi.RequestInterceptRequest) (pluginapi.RequestInterceptResponse, error) {
				return interceptor.InterceptRequestAfterAuth(callCtx, callReq)
			}, nextReq)
		}
		if !ok || !h.requiredRecordCurrent(record) || h.isPluginFused(record.id) {
			return policyUnavailableResponse(), true
		}
		appliedRequired[record.id] = true
		current.Headers = mergeHeaders(current.Headers, resp.Headers, resp.ClearHeaders)
		if len(resp.ClearHeaders) > 0 {
			current.ClearHeaders = append(current.ClearHeaders, resp.ClearHeaders...)
		}
		if len(resp.Body) > 0 {
			currentBase = requestInterceptorOutputBody(interceptor, resp.Body)
			bodyModified = true
		} else if edits := requestInterceptResponseEdits(resp); len(edits) > 0 && len(currentBase) > 0 {
			patched, modified, errPatch := applyRequestBodyEdits(currentBase, edits)
			if errPatch != nil {
				return policyUnavailableResponse(), true
			}
			if modified {
				currentBase = patched
				bodyModified = true
			}
		}
		if strings.TrimSpace(resp.Path) != "" {
			current.Path = strings.TrimSpace(resp.Path)
		}
		if resp.Terminate {
			current.Terminate = true
			if !beforeAuth {
				current.TerminateScope = resp.TerminateScope
			}
			current.StatusCode = resp.StatusCode
			current.ResponseHeaders = cloneHeader(resp.ResponseHeaders)
			current.ResponseBody = adapterBody(resp.ResponseBody, interceptor)
			break
		}
	}
	for id := range configuredRequired {
		if !appliedRequired[id] {
			return policyUnavailableResponse(), true
		}
	}
	for _, record := range requiredRecords {
		if !appliedRequired[record.id] {
			return policyUnavailableResponse(), true
		}
	}
	if len(current.ClearHeaders) > 0 && len(current.Headers) > 0 {
		filtered := current.ClearHeaders[:0]
		for _, key := range current.ClearHeaders {
			if current.Headers.Values(key) == nil {
				filtered = append(filtered, key)
			}
		}
		if len(filtered) == 0 {
			current.ClearHeaders = nil
		} else {
			current.ClearHeaders = filtered
		}
	}
	if bodyModified {
		current.Body = bytes.Clone(currentBase)
	}
	return current, true
}
