package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/pluginhost"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// delegatedInterceptorHost forwards PluginInterceptorHost calls to an
// embedder-provided primary host while delegating model routing, plugin
// executor dispatch, request lifecycle, and websocket observer callbacks back
// to the internal plugin host. Installing this host keeps plugin model
// routing, plugin executor routes, lifecycle callbacks, and websocket
// observers functional when a custom interceptor host replaces the plugin
// host on request handlers.

type delegatedInterceptorHost struct {
	primary    handlers.PluginInterceptorHost
	pluginHost *pluginhost.Host
}

func (h *delegatedInterceptorHost) HomeLocalExecutorFence() func() bool {
	return h.pluginHost.HomeLocalExecutorFence()
}

var (
	_ handlers.PluginInterceptorHost = (*delegatedInterceptorHost)(nil)
	_ handlers.PluginExecutorHost    = (*delegatedInterceptorHost)(nil)
)

// InterceptRequestBeforeAuth delegates to the embedder's host, then composes
// mandatory plugin-host request policy independently of optional interception.
func (h *delegatedInterceptorHost) InterceptRequestBeforeAuth(ctx context.Context, req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	return h.InterceptRequestBeforeAuthExcept(ctx, req, "")
}

// InterceptRequestBeforeAuthExcept forwards the plugin-skip identifier to the embedder's host when it
// implements the skip-aware interface, preventing plugin-initiated nested executions
// from re-entering their own interceptor; otherwise it falls back to the base method.
// Mandatory request policy always runs regardless of skipPluginID.
func (h *delegatedInterceptorHost) InterceptRequestBeforeAuthExcept(ctx context.Context, req pluginapi.RequestInterceptRequest, skipPluginID string) pluginapi.RequestInterceptResponse {
	var resp pluginapi.RequestInterceptResponse
	if h.primary != nil {
		primaryReq := cloneDelegatedInterceptRequest(req)
		if skipper, ok := h.primary.(interface {
			InterceptRequestBeforeAuthExcept(context.Context, pluginapi.RequestInterceptRequest, string) pluginapi.RequestInterceptResponse
		}); ok {
			resp = skipper.InterceptRequestBeforeAuthExcept(ctx, primaryReq, skipPluginID)
		} else {
			resp = h.primary.InterceptRequestBeforeAuth(ctx, primaryReq)
		}
	}
	return h.composeRequiredRequestPolicy(ctx, req, true, resp)
}

// InterceptRequestAfterAuth delegates to the embedder's host, then composes
// mandatory plugin-host request policy independently of optional interception.
func (h *delegatedInterceptorHost) InterceptRequestAfterAuth(ctx context.Context, req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptResponse {
	return h.InterceptRequestAfterAuthExcept(ctx, req, "")
}

// InterceptRequestAfterAuthExcept forwards the plugin-skip identifier to the embedder's host when it
// implements the skip-aware interface, preventing plugin-initiated nested executions
// from re-entering their own interceptor; otherwise it falls back to the base method.
// Mandatory request policy always runs regardless of skipPluginID.
func (h *delegatedInterceptorHost) InterceptRequestAfterAuthExcept(ctx context.Context, req pluginapi.RequestInterceptRequest, skipPluginID string) pluginapi.RequestInterceptResponse {
	var resp pluginapi.RequestInterceptResponse
	if h.primary != nil {
		primaryReq := cloneDelegatedInterceptRequest(req)
		if skipper, ok := h.primary.(interface {
			InterceptRequestAfterAuthExcept(context.Context, pluginapi.RequestInterceptRequest, string) pluginapi.RequestInterceptResponse
		}); ok {
			resp = skipper.InterceptRequestAfterAuthExcept(ctx, primaryReq, skipPluginID)
		} else {
			resp = h.primary.InterceptRequestAfterAuth(ctx, primaryReq)
		}
	}
	return h.composeRequiredRequestPolicy(ctx, req, false, resp)
}

func (h *delegatedInterceptorHost) pluginHostRequiresPolicy() bool {
	return h.pluginHost != nil && h.pluginHost.HasRequiredRequestPolicy()
}

// HasRequiredRequestPolicy reports mandatory policy from either the internal
// plugin host or the embedder-supplied primary host.
func (h *delegatedInterceptorHost) HasRequiredRequestPolicy() bool {
	if h.pluginHostRequiresPolicy() {
		return true
	}
	if primary, ok := h.primary.(interface{ HasRequiredRequestPolicy() bool }); ok && primary.HasRequiredRequestPolicy() {
		return true
	}
	return false
}

func (h *delegatedInterceptorHost) composeRequiredRequestPolicy(ctx context.Context, req pluginapi.RequestInterceptRequest, beforeAuth bool, primaryResp pluginapi.RequestInterceptResponse) pluginapi.RequestInterceptResponse {
	if !h.pluginHostRequiresPolicy() {
		return primaryResp
	}
	policyReq := applyRequestInterceptResponse(req, primaryResp)
	var policyResp pluginapi.RequestInterceptResponse
	var enforced bool
	if beforeAuth {
		policyResp, enforced = h.pluginHost.InterceptRequiredRequestBeforeAuth(ctx, policyReq)
	} else {
		policyResp, enforced = h.pluginHost.InterceptRequiredRequestAfterAuth(ctx, policyReq)
	}
	if !enforced {
		return pluginapi.RequestInterceptResponse{
			Terminate:    true,
			StatusCode:   http.StatusServiceUnavailable,
			ResponseBody: []byte(`{"error":{"message":"required request policy unavailable"}}`),
		}
	}
	if policyResp.Terminate {
		if primaryResp.Terminate && terminateScopeRequestWide(primaryResp.TerminateScope) && !terminateScopeRequestWide(policyResp.TerminateScope) {
			return primaryResp
		}
		return policyResp
	}
	final := primaryResp
	final.Headers = policyResp.Headers
	final.ClearHeaders = mergeClearRequestHeaders(primaryResp.ClearHeaders, policyResp.ClearHeaders)
	if len(policyResp.Body) > 0 {
		final.Body = policyResp.Body
	}
	if strings.TrimSpace(policyResp.Path) != "" {
		final.Path = policyResp.Path
	}
	return final
}

func applyRequestInterceptResponse(req pluginapi.RequestInterceptRequest, resp pluginapi.RequestInterceptResponse) pluginapi.RequestInterceptRequest {
	out := req
	if resp.Headers != nil || len(resp.ClearHeaders) > 0 {
		out.Headers = mergeInterceptResponseHeaders(req.Headers, resp.Headers, resp.ClearHeaders)
	}
	if len(resp.Body) > 0 {
		out.Body = resp.Body
	}
	if path := strings.TrimSpace(resp.Path); path != "" {
		if out.Metadata == nil {
			out.Metadata = make(map[string]any, 1)
		} else {
			cloned := make(map[string]any, len(out.Metadata)+1)
			for k, v := range out.Metadata {
				cloned[k] = v
			}
			out.Metadata = cloned
		}
		out.Metadata[coreexecutor.RequestPathMetadataKey] = path
	}
	return out
}

func cloneDelegatedHeader(in http.Header) http.Header {
	if in == nil {
		return nil
	}
	out := make(http.Header, len(in))
	for key, values := range in {
		out[key] = append([]string(nil), values...)
	}
	return out
}

func cloneDelegatedInterceptRequest(req pluginapi.RequestInterceptRequest) pluginapi.RequestInterceptRequest {
	out := req
	out.Headers = cloneDelegatedHeader(req.Headers)
	if req.Body != nil {
		out.Body = append([]byte(nil), req.Body...)
	}
	if req.ProviderPoolAuthIDs != nil {
		out.ProviderPoolAuthIDs = append([]string(nil), req.ProviderPoolAuthIDs...)
	}
	if req.ProviderPoolQuota != nil {
		out.ProviderPoolQuota = make([]pluginapi.ProviderQuotaObservation, len(req.ProviderPoolQuota))
		for i, obs := range req.ProviderPoolQuota {
			out.ProviderPoolQuota[i] = obs
			if obs.Signals != nil {
				out.ProviderPoolQuota[i].Signals = make(map[string]string, len(obs.Signals))
				for key, value := range obs.Signals {
					out.ProviderPoolQuota[i].Signals[key] = value
				}
			}
		}
	}
	out.Metadata = cloneDelegatedMetadata(req.Metadata)
	return out
}

func cloneDelegatedMetadata(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = cloneDelegatedMetadataValue(value)
	}
	return out
}

func cloneDelegatedMetadataValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		return cloneDelegatedMetadata(v)
	case map[string]string:
		out := make(map[string]string, len(v))
		for key, item := range v {
			out[key] = item
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = cloneDelegatedMetadataValue(item)
		}
		return out
	case []string:
		return append([]string(nil), v...)
	case []byte:
		return append([]byte(nil), v...)
	default:
		return value
	}
}

func terminateScopeRequestWide(scope string) bool {
	scope = strings.ToLower(strings.TrimSpace(scope))
	return scope == "" || scope == "request"
}

func mergeInterceptResponseHeaders(current, updates http.Header, clear []string) http.Header {
	var out http.Header
	if current != nil {
		out = make(http.Header, len(current))
		for key, values := range current {
			out[key] = append([]string(nil), values...)
		}
	}
	if out == nil && (len(updates) > 0 || len(clear) > 0) {
		out = make(http.Header)
	}
	for _, key := range clear {
		out.Del(key)
	}
	for key, values := range updates {
		out.Del(key)
		for _, value := range values {
			out.Add(key, value)
		}
	}
	return out
}

func mergeClearRequestHeaders(primary, policy []string) []string {
	if len(primary) == 0 && len(policy) == 0 {
		return nil
	}
	out := make([]string, 0, len(primary)+len(policy))
	seen := make(map[string]struct{}, len(primary)+len(policy))
	for _, key := range append(append([]string(nil), primary...), policy...) {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

// InterceptResponse delegates to the embedder's host.
func (h *delegatedInterceptorHost) InterceptResponse(ctx context.Context, req pluginapi.ResponseInterceptRequest) pluginapi.ResponseInterceptResponse {
	return h.primary.InterceptResponse(ctx, req)
}

// InterceptResponseExcept forwards the plugin-skip identifier to the embedder's host when it
// implements the skip-aware interface, preventing plugin-initiated nested executions
// from re-entering their own interceptor; otherwise it falls back to the base method.
func (h *delegatedInterceptorHost) InterceptResponseExcept(ctx context.Context, req pluginapi.ResponseInterceptRequest, skipPluginID string) pluginapi.ResponseInterceptResponse {
	if skipper, ok := h.primary.(interface {
		InterceptResponseExcept(context.Context, pluginapi.ResponseInterceptRequest, string) pluginapi.ResponseInterceptResponse
	}); ok {
		return skipper.InterceptResponseExcept(ctx, req, skipPluginID)
	}
	return h.primary.InterceptResponse(ctx, req)
}

// InterceptStreamChunk delegates to the embedder's host.
func (h *delegatedInterceptorHost) InterceptStreamChunk(ctx context.Context, req pluginapi.StreamChunkInterceptRequest) pluginapi.StreamChunkInterceptResponse {
	return h.primary.InterceptStreamChunk(ctx, req)
}

// InterceptStreamChunkExcept forwards the plugin-skip identifier to the embedder's host when it
// implements the skip-aware interface, preventing plugin-initiated nested executions
// from re-entering their own interceptor; otherwise it falls back to the base method.
func (h *delegatedInterceptorHost) InterceptStreamChunkExcept(ctx context.Context, req pluginapi.StreamChunkInterceptRequest, skipPluginID string) pluginapi.StreamChunkInterceptResponse {
	if skipper, ok := h.primary.(interface {
		InterceptStreamChunkExcept(context.Context, pluginapi.StreamChunkInterceptRequest, string) pluginapi.StreamChunkInterceptResponse
	}); ok {
		return skipper.InterceptStreamChunkExcept(ctx, req, skipPluginID)
	}
	return h.primary.InterceptStreamChunk(ctx, req)
}

// RouteModel delegates to the internal plugin host so model routing stays
// functional when the interceptor host is replaced. This mirrors the
// PluginHost-as-router fallback in handlers.modelRouterHost.
func (h *delegatedInterceptorHost) RouteModel(ctx context.Context, req pluginapi.ModelRouteRequest) (pluginapi.ModelRouteResponse, bool) {
	if h.pluginHost == nil {
		return pluginapi.ModelRouteResponse{}, false
	}
	return h.pluginHost.RouteModel(ctx, req)
}

// RouteModelExcept delegates skip-aware routing to the internal plugin host.
func (h *delegatedInterceptorHost) RouteModelExcept(ctx context.Context, req pluginapi.ModelRouteRequest, skipPluginID string) (pluginapi.ModelRouteResponse, bool) {
	if h.pluginHost == nil {
		return pluginapi.ModelRouteResponse{}, false
	}
	return h.pluginHost.RouteModelExcept(ctx, req, skipPluginID)
}

// HasModelRouters delegates to the internal plugin host.
func (h *delegatedInterceptorHost) HasModelRouters() bool {
	return h.pluginHost != nil && h.pluginHost.HasModelRouters()
}

// HasModelRoutersExcept delegates skip-aware detection to the internal plugin host.
func (h *delegatedInterceptorHost) HasModelRoutersExcept(skipPluginID string) bool {
	return h.pluginHost != nil && h.pluginHost.HasModelRoutersExcept(skipPluginID)
}

// HasRequestInterceptors reports whether the embedder's host actually has
// request interceptors. The primary host is queried first through the optional
// detector interface; when it does not implement detection, the handler's
// default true semantics apply so the interceptor is invoked.
func (h *delegatedInterceptorHost) HasRequestInterceptors() bool {
	if h.HasRequiredRequestPolicy() {
		return true
	}
	if h.primary == nil {
		return false
	}
	if detector, ok := h.primary.(interface{ HasRequestInterceptors() bool }); ok {
		return detector.HasRequestInterceptors()
	}
	return true
}

// IsolatesInterceptorRequestBodies reports whether the embedder's primary host
// guarantees read-only treatment and single-snapshot isolation of request-body
// slices passed into response and stream-chunk interceptors. Unknown primary
// hosts conservatively default to false.
func (h *delegatedInterceptorHost) IsolatesInterceptorRequestBodies() bool {
	if h.primary == nil {
		return false
	}
	if isolator, ok := h.primary.(interface{ IsolatesInterceptorRequestBodies() bool }); ok {
		return isolator.IsolatesInterceptorRequestBodies()
	}
	return false
}

// HasResponseInterceptors reports whether the embedder's host has response
// interceptors, with the same optional-detector default-true semantics.
func (h *delegatedInterceptorHost) HasResponseInterceptors() bool {
	return h.HasResponseInterceptorsExcept("")
}

func (h *delegatedInterceptorHost) primarySupportsResponseSkip() bool {
	if h.primary == nil {
		return false
	}
	_, ok := h.primary.(interface {
		InterceptResponseExcept(context.Context, pluginapi.ResponseInterceptRequest, string) pluginapi.ResponseInterceptResponse
	})
	return ok
}

func (h *delegatedInterceptorHost) primarySupportsStreamSkip() bool {
	if h.primary == nil {
		return false
	}
	_, ok := h.primary.(interface {
		InterceptStreamChunkExcept(context.Context, pluginapi.StreamChunkInterceptRequest, string) pluginapi.StreamChunkInterceptResponse
	})
	return ok
}

// HasResponseInterceptorsExcept delegates skip-aware response-interceptor
// detection to the embedder's host when it also supports InterceptResponseExcept;
// otherwise it evaluates without excluding skipPluginID.
func (h *delegatedInterceptorHost) HasResponseInterceptorsExcept(skipPluginID string) bool {
	if h.primary == nil {
		return false
	}
	if skipID := strings.TrimSpace(skipPluginID); skipID != "" && h.primarySupportsResponseSkip() {
		if detector, ok := h.primary.(interface{ HasResponseInterceptorsExcept(string) bool }); ok {
			return detector.HasResponseInterceptorsExcept(skipID)
		}
	}
	if detector, ok := h.primary.(interface{ HasResponseInterceptors() bool }); ok {
		return detector.HasResponseInterceptors()
	}
	if detector, ok := h.primary.(interface{ HasResponseInterceptorsExcept(string) bool }); ok {
		return detector.HasResponseInterceptorsExcept("")
	}
	return true
}

// ResponseInterceptorIncludesRequestBody delegates response request-body policy
// to the embedder's host, preserving default-true semantics when unimplemented.
func (h *delegatedInterceptorHost) ResponseInterceptorIncludesRequestBody() bool {
	return h.ResponseInterceptorIncludesRequestBodyExcept("")
}

// ResponseInterceptorIncludesRequestBodyExcept delegates skip-aware response
// request-body policy when the primary host supports InterceptResponseExcept;
// otherwise it evaluates without excluding skipPluginID.
func (h *delegatedInterceptorHost) ResponseInterceptorIncludesRequestBodyExcept(skipPluginID string) bool {
	if h.primary == nil {
		return false
	}
	if skipID := strings.TrimSpace(skipPluginID); skipID != "" && h.primarySupportsResponseSkip() {
		if policy, ok := h.primary.(interface{ ResponseInterceptorIncludesRequestBodyExcept(string) bool }); ok {
			return policy.ResponseInterceptorIncludesRequestBodyExcept(skipID)
		}
	}
	if policy, ok := h.primary.(interface{ ResponseInterceptorIncludesRequestBody() bool }); ok {
		return policy.ResponseInterceptorIncludesRequestBody()
	}
	if policy, ok := h.primary.(interface{ ResponseInterceptorIncludesRequestBodyExcept(string) bool }); ok {
		return policy.ResponseInterceptorIncludesRequestBodyExcept("")
	}
	return true
}

// HasStreamInterceptors reports whether the embedder's host has stream
// interceptors, with the same optional-detector default-true semantics.
func (h *delegatedInterceptorHost) HasStreamInterceptors() bool {
	return h.HasStreamInterceptorsExcept("")
}

// HasStreamInterceptorsExcept delegates skip-aware stream-interceptor detection
// when the primary host supports InterceptStreamChunkExcept; otherwise it evaluates
// without excluding skipPluginID.
func (h *delegatedInterceptorHost) HasStreamInterceptorsExcept(skipPluginID string) bool {
	if h.primary == nil {
		return false
	}
	if skipID := strings.TrimSpace(skipPluginID); skipID != "" && h.primarySupportsStreamSkip() {
		if detector, ok := h.primary.(interface{ HasStreamInterceptorsExcept(string) bool }); ok {
			return detector.HasStreamInterceptorsExcept(skipID)
		}
	}
	if detector, ok := h.primary.(interface{ HasStreamInterceptors() bool }); ok {
		return detector.HasStreamInterceptors()
	}
	if detector, ok := h.primary.(interface{ HasStreamInterceptorsExcept(string) bool }); ok {
		return detector.HasStreamInterceptorsExcept("")
	}
	return true
}

// StreamChunkHeaderInitIncludesRequestBody delegates header-init request-body
// policy to the embedder's host, preserving default-true semantics when unimplemented.
func (h *delegatedInterceptorHost) StreamChunkHeaderInitIncludesRequestBody() bool {
	return h.StreamChunkHeaderInitIncludesRequestBodyExcept("")
}

// StreamChunkHeaderInitIncludesRequestBodyExcept delegates skip-aware header-init
// request-body policy when the primary host supports InterceptStreamChunkExcept;
// otherwise it evaluates without excluding skipPluginID.
func (h *delegatedInterceptorHost) StreamChunkHeaderInitIncludesRequestBodyExcept(skipPluginID string) bool {
	if h.primary == nil {
		return false
	}
	if skipID := strings.TrimSpace(skipPluginID); skipID != "" && h.primarySupportsStreamSkip() {
		if policy, ok := h.primary.(interface{ StreamChunkHeaderInitIncludesRequestBodyExcept(string) bool }); ok {
			return policy.StreamChunkHeaderInitIncludesRequestBodyExcept(skipID)
		}
	}
	if policy, ok := h.primary.(interface{ StreamChunkHeaderInitIncludesRequestBody() bool }); ok {
		return policy.StreamChunkHeaderInitIncludesRequestBody()
	}
	if policy, ok := h.primary.(interface{ StreamChunkHeaderInitIncludesRequestBodyExcept(string) bool }); ok {
		return policy.StreamChunkHeaderInitIncludesRequestBodyExcept("")
	}
	return true
}

// StreamChunkPayloadIncludesRequestBody delegates payload policy to the
// embedder's host, preserving the handler's default-true semantics when the
// primary host does not implement the policy interface.
func (h *delegatedInterceptorHost) StreamChunkPayloadIncludesRequestBody() bool {
	return h.StreamChunkPayloadIncludesRequestBodyExcept("")
}

// StreamChunkPayloadIncludesRequestBodyExcept delegates skip-aware payload
// request-body policy when the primary host supports InterceptStreamChunkExcept;
// otherwise it evaluates without excluding skipPluginID.
func (h *delegatedInterceptorHost) StreamChunkPayloadIncludesRequestBodyExcept(skipPluginID string) bool {
	if h.primary == nil {
		return false
	}
	if skipID := strings.TrimSpace(skipPluginID); skipID != "" && h.primarySupportsStreamSkip() {
		if policy, ok := h.primary.(interface{ StreamChunkPayloadIncludesRequestBodyExcept(string) bool }); ok {
			return policy.StreamChunkPayloadIncludesRequestBodyExcept(skipID)
		}
	}
	if policy, ok := h.primary.(interface{ StreamChunkPayloadIncludesRequestBody() bool }); ok {
		return policy.StreamChunkPayloadIncludesRequestBody()
	}
	if policy, ok := h.primary.(interface{ StreamChunkPayloadIncludesRequestBodyExcept(string) bool }); ok {
		return policy.StreamChunkPayloadIncludesRequestBodyExcept("")
	}
	return true
}

// StreamChunkPayloadIncludesHistory delegates payload policy to the embedder's
// host with the same default-true semantics.
func (h *delegatedInterceptorHost) StreamChunkPayloadIncludesHistory() bool {
	if h.primary == nil {
		return false
	}
	if policy, ok := h.primary.(interface{ StreamChunkPayloadIncludesHistory() bool }); ok {
		return policy.StreamChunkPayloadIncludesHistory()
	}
	return true
}

// CompleteRequest delegates request lifecycle completion to the internal
// plugin host, which owns plugin usage accounting and completion callbacks.
func (h *delegatedInterceptorHost) CompleteRequest(ctx context.Context, completion pluginapi.RequestCompletion) {
	if h.pluginHost == nil {
		return
	}
	h.pluginHost.CompleteRequest(ctx, completion)
}

// CompleteRequestExcept forwards the plugin-skip identifier so a plugin that
// initiated nested execution does not receive its own completion callback,
// preventing recursive dispatch.
func (h *delegatedInterceptorHost) CompleteRequestExcept(ctx context.Context, completion pluginapi.RequestCompletion, skipPluginID string) {
	if h.pluginHost == nil {
		return
	}
	h.pluginHost.CompleteRequestExcept(ctx, completion, skipPluginID)
}

// HasWebSocketResponseObservers delegates detection to the plugin host.
func (h *delegatedInterceptorHost) HasWebSocketResponseObservers() bool {
	return h.pluginHost != nil && h.pluginHost.HasWebSocketResponseObservers()
}

// ObserveWebSocketResponseEvent delegates observer dispatch to the plugin host.
func (h *delegatedInterceptorHost) ObserveWebSocketResponseEvent(ctx context.Context, event pluginapi.WebSocketResponseEvent) {
	if h.pluginHost == nil {
		return
	}
	h.pluginHost.ObserveWebSocketResponseEvent(ctx, event)
}

// ObserveWebSocketResponseEventExcept forwards the plugin-skip identifier so a
// plugin that initiated nested execution does not observe its own events.
func (h *delegatedInterceptorHost) ObserveWebSocketResponseEventExcept(ctx context.Context, event pluginapi.WebSocketResponseEvent, skipPluginID string) {
	if h.pluginHost == nil {
		return
	}
	h.pluginHost.ObserveWebSocketResponseEventExcept(ctx, event, skipPluginID)
}

// HasCompactionProviders delegates detection to the internal plugin host.
func (h *delegatedInterceptorHost) HasCompactionProviders() bool {
	return h.pluginHost != nil && h.pluginHost.HasCompactionProviders()
}

// HasCompactionProvidersExcept delegates skip-aware detection to the internal plugin host.
func (h *delegatedInterceptorHost) HasCompactionProvidersExcept(skipPluginID string) bool {
	return h.pluginHost != nil && h.pluginHost.HasCompactionProvidersExcept(skipPluginID)
}

// Compact delegates compaction summary takeover to the internal plugin host.
func (h *delegatedInterceptorHost) Compact(ctx context.Context, req pluginapi.CompactionRequest) (pluginapi.CompactionResponse, bool) {
	if h.pluginHost == nil {
		return pluginapi.CompactionResponse{}, false
	}
	return h.pluginHost.Compact(ctx, req)
}

// CompactExcept delegates skip-aware compaction takeover to the internal plugin host.
func (h *delegatedInterceptorHost) CompactExcept(ctx context.Context, req pluginapi.CompactionRequest, skipPluginID string) (pluginapi.CompactionResponse, bool) {
	if h.pluginHost == nil {
		return pluginapi.CompactionResponse{}, false
	}
	return h.pluginHost.CompactExcept(ctx, req, skipPluginID)
}

// SealCompaction delegates compaction sealing to the internal plugin host.
func (h *delegatedInterceptorHost) SealCompaction(ctx context.Context, req pluginapi.CompactionSealRequest) (pluginapi.CompactionSealResponse, bool) {
	if h.pluginHost == nil {
		return pluginapi.CompactionSealResponse{}, false
	}
	return h.pluginHost.SealCompaction(ctx, req)
}

// SealCompactionExcept delegates skip-aware compaction sealing to the internal plugin host.
func (h *delegatedInterceptorHost) SealCompactionExcept(ctx context.Context, req pluginapi.CompactionSealRequest, skipPluginID string) (pluginapi.CompactionSealResponse, bool) {
	if h.pluginHost == nil {
		return pluginapi.CompactionSealResponse{}, false
	}
	return h.pluginHost.SealCompactionExcept(ctx, req, skipPluginID)
}

// ExpandCompaction delegates compaction replay expansion to the internal plugin host.
func (h *delegatedInterceptorHost) ExpandCompaction(ctx context.Context, req pluginapi.CompactionExpandRequest) (pluginapi.CompactionExpandResponse, bool) {
	if h.pluginHost == nil {
		return pluginapi.CompactionExpandResponse{}, false
	}
	return h.pluginHost.ExpandCompaction(ctx, req)
}

// ExpandCompactionExcept delegates skip-aware compaction replay expansion to the internal plugin host.
func (h *delegatedInterceptorHost) ExpandCompactionExcept(ctx context.Context, req pluginapi.CompactionExpandRequest, skipPluginID string) (pluginapi.CompactionExpandResponse, bool) {
	if h.pluginHost == nil {
		return pluginapi.CompactionExpandResponse{}, false
	}
	return h.pluginHost.ExpandCompactionExcept(ctx, req, skipPluginID)
}

// ExecutePluginExecutor delegates direct plugin-executor dispatch to the
// internal plugin host so a model route targeting a plugin executor still
// works when the interceptor host is replaced. Without this, pluginExecutorHost
// returns nil and the handler responds 502 plugin executor host is unavailable.
func (h *delegatedInterceptorHost) ExecutePluginExecutor(ctx context.Context, pluginID string, req coreexecutor.Request, opts coreexecutor.Options) (coreexecutor.Response, error) {
	if h.pluginHost == nil {
		return coreexecutor.Response{}, fmt.Errorf("plugin executor host is unavailable")
	}
	return h.pluginHost.ExecutePluginExecutor(ctx, pluginID, req, opts)
}

// ExecutePluginExecutorWithAttribution delegates direct plugin-executor
// dispatch and returns optional plugin usage attribution.
func (h *delegatedInterceptorHost) ExecutePluginExecutorWithAttribution(ctx context.Context, pluginID string, req coreexecutor.Request, opts coreexecutor.Options) (coreexecutor.Response, *pluginapi.UsageAttribution, error) {
	if h.pluginHost == nil {
		return coreexecutor.Response{}, nil, fmt.Errorf("plugin executor host is unavailable")
	}
	return h.pluginHost.ExecutePluginExecutorWithAttribution(ctx, pluginID, req, opts)
}

// ExecutePluginExecutorStream delegates streaming plugin-executor dispatch.
func (h *delegatedInterceptorHost) ExecutePluginExecutorStream(ctx context.Context, pluginID string, req coreexecutor.Request, opts coreexecutor.Options) (*coreexecutor.StreamResult, error) {
	if h.pluginHost == nil {
		return nil, fmt.Errorf("plugin executor host is unavailable")
	}
	return h.pluginHost.ExecutePluginExecutorStream(ctx, pluginID, req, opts)
}

// ExecutePluginExecutorStreamWithAttribution delegates streaming plugin-executor
// dispatch and returns optional plugin usage attribution.
func (h *delegatedInterceptorHost) ExecutePluginExecutorStreamWithAttribution(ctx context.Context, pluginID string, req coreexecutor.Request, opts coreexecutor.Options) (*coreexecutor.StreamResult, *pluginapi.UsageAttribution, error) {
	if h.pluginHost == nil {
		return nil, nil, fmt.Errorf("plugin executor host is unavailable")
	}
	return h.pluginHost.ExecutePluginExecutorStreamWithAttribution(ctx, pluginID, req, opts)
}

// CountPluginExecutor delegates token counting to the internal plugin host.
func (h *delegatedInterceptorHost) CountPluginExecutor(ctx context.Context, pluginID string, req coreexecutor.Request, opts coreexecutor.Options) (coreexecutor.Response, error) {
	if h.pluginHost == nil {
		return coreexecutor.Response{}, fmt.Errorf("plugin executor host is unavailable")
	}
	return h.pluginHost.CountPluginExecutor(ctx, pluginID, req, opts)
}

// PluginExecutorRequestToFormat delegates executor input-format resolution to
// the internal plugin host.
func (h *delegatedInterceptorHost) PluginExecutorRequestToFormat(pluginID string, req coreexecutor.Request, opts coreexecutor.Options) sdktranslator.Format {
	if h.pluginHost == nil {
		return ""
	}
	return h.pluginHost.PluginExecutorRequestToFormat(pluginID, req, opts)
}

// normalizeInterceptorHost unwraps typed-nil PluginInterceptorHost values so
// the server can treat them as unset and avoid wrapping a nil primary.
func normalizeInterceptorHost(host handlers.PluginInterceptorHost) handlers.PluginInterceptorHost {
	if host == nil {
		return nil
	}
	v := reflect.ValueOf(host)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if v.IsNil() {
			return nil
		}
	}
	return host
}
