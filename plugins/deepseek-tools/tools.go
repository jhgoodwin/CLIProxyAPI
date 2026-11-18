//go:build linux && cgo

package main

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const (
	defaultUpstream = "https://api.deepseek.com"
	maxBodyBytes    = 32 << 20
	maxABIBytes     = 48 << 20 // Base64 bodies plus RPC framing; bounded before crossing C.GoBytes.
)

type hostCaller func(string, []byte) ([]byte, error)
type configuration struct {
	UpstreamURL string `yaml:"upstream_url"`
	APIKeyEnv   string `yaml:"api_key_env"`
	AuthIndex   string `yaml:"auth_index"`
}

var settings struct {
	sync.RWMutex
	value configuration
}

var routes = []struct{ method, path, upstream string }{
	{http.MethodPost, "/v1/tools/search", "/v1/tools/search"},
	{http.MethodPost, "/v1/tools/fetch", "/v1/tools/fetch"},
	{http.MethodPost, "/v1/tools/ocr", "/v1/tools/ocr"},
	{http.MethodPost, "/v1/tools/asr", "/v1/tools/asr"},
	{http.MethodPost, "/v1/tools/tts", "/v1/tools/tts"},
	{http.MethodGet, "/v1/user/balance", "/user/balance"},
}

func configure(raw []byte) error {
	// Fail closed even when a reconfiguration fails; never retain an old account.
	settings.Lock()
	defer settings.Unlock()
	settings.value = configuration{}
	var cfg configuration
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return errors.New("invalid deepseek-tools configuration")
	}
	if cfg.UpstreamURL == "" {
		cfg.UpstreamURL = defaultUpstream
	}
	u, err := url.Parse(cfg.UpstreamURL)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("upstream_url must be an origin without credentials, query, or path")
	}
	// Restrict overrides to the official HTTPS origin or local fake servers. No generic proxy.
	local := u.Hostname() == "localhost"
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		local = ip.IsLoopback()
	}
	if cfg.UpstreamURL != defaultUpstream && !(local && (u.Scheme == "http" || u.Scheme == "https")) {
		return errors.New("upstream_url must be official DeepSeek origin or loopback test origin")
	}
	if (cfg.APIKeyEnv != "" && cfg.AuthIndex != "") || strings.TrimSpace(cfg.AuthIndex) != cfg.AuthIndex {
		return errors.New("configure exactly one api_key_env or auth_index")
	}
	if cfg.APIKeyEnv != "" {
		for i, c := range cfg.APIKeyEnv {
			if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9') {
				return errors.New("api_key_env must be an environment variable name")
			}
		}
	}
	cfg.UpstreamURL = strings.TrimSuffix(cfg.UpstreamURL, "/")
	settings.value = cfg
	return nil
}

func handleMethod(method string, raw []byte, host hostCaller) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req struct {
			SchemaVersion uint32 `json:"schema_version"`
			ConfigYAML    []byte `json:"config_yaml"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, errors.New("invalid registration")
		}
		if req.SchemaVersion < pluginabi.SchemaVersionNativeAPI {
			return nil, errors.New("deepseek-tools requires host schema 7 NativeAPI")
		}
		if err := configure(req.ConfigYAML); err != nil {
			return nil, err
		}
		return okEnvelope(map[string]any{"schema_version": pluginabi.SchemaVersion, "metadata": pluginapi.Metadata{Name: "deepseek-tools", Version: "0.1.0", Author: "jhgoodwin", GitHubRepository: "https://github.com/jhgoodwin/CLIProxyAPI"}, "capabilities": map[string]bool{"native_api": true}})
	case pluginabi.MethodNativeRegister:
		declared := make([]map[string]string, 0, len(routes))
		for _, r := range routes {
			declared = append(declared, map[string]string{"method": r.method, "path": r.path})
		}
		return okEnvelope(map[string]any{"routes": declared})
	case pluginabi.MethodNativeHandle:
		var req struct {
			pluginapi.NativeRequest
			HostCallbackID string `json:"host_callback_id,omitempty"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, errors.New("invalid native request")
		}
		return handleNative(req.NativeRequest, req.HostCallbackID, host)
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		return okEnvelope(struct{}{})
	default:
		return nil, errors.New("unsupported plugin method")
	}
}

func upstreamKey(cfg configuration, host hostCaller) (string, error) {
	// Known limitation: all model-less routes use ONE explicit upstream key/account.
	// No chat-selected multi-key/account affinity or load balancing; balance is for
	// this configured upstream account, not the account selected for a chat request.
	key := ""
	if cfg.APIKeyEnv != "" {
		key = os.Getenv(cfg.APIKeyEnv)
	}
	if cfg.AuthIndex != "" {
		rawReq, _ := json.Marshal(pluginapi.HostAuthGetRequest{AuthIndex: cfg.AuthIndex})
		raw, err := host(pluginabi.MethodHostAuthGet, rawReq)
		if err != nil {
			return "", errors.New("upstream credential unavailable")
		}
		var result struct {
			JSON struct {
				APIKey string `json:"api_key"`
			} `json:"json"`
		}
		if json.Unmarshal(raw, &result) != nil {
			return "", errors.New("upstream credential unavailable")
		}
		key = result.JSON.APIKey
	}
	if key == "" || strings.TrimSpace(key) != key || strings.ContainsAny(key, "\r\n\x00") {
		return "", errors.New("upstream credential unavailable")
	}
	return key, nil
}

func handleNative(req pluginapi.NativeRequest, callbackID string, host hostCaller) ([]byte, error) {
	upstreamPath := ""
	for _, r := range routes {
		if r.path == req.Path {
			if r.method != req.Method {
				return okEnvelope(pluginapi.NativeResponse{StatusCode: 405, Headers: http.Header{"Allow": {r.method}}})
			}
			upstreamPath = r.upstream
			break
		}
	}
	if upstreamPath == "" {
		return nativeError(404, "Unknown DeepSeek route")
	}
	if len(req.Body) > maxBodyBytes {
		return nativeError(413, "DeepSeek request body too large")
	}
	settings.RLock()
	cfg := settings.value
	settings.RUnlock()
	if host == nil || callbackID == "" || cfg.UpstreamURL == "" {
		return nativeError(503, "DeepSeek tools unavailable")
	}
	key, err := upstreamKey(cfg, host)
	if err != nil {
		return nativeError(503, "DeepSeek upstream credential unavailable")
	}
	headers := cleanHeaders(req.Headers)
	headers.Set("Authorization", "Bearer "+key)
	// Preserve the multipart Content-Type boundary and body bytes. Do not parse,
	// normalize, or apply model/executor payload rules to native tool payloads.
	query := make(url.Values)
	for k, v := range req.Query {
		if !credentialQuery(k) {
			query[k] = v
		}
	}
	target := cfg.UpstreamURL + upstreamPath
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	payload, _ := json.Marshal(struct {
		HostCallbackID   string      `json:"host_callback_id"`
		Method           string      `json:"method"`
		URL              string      `json:"url"`
		Headers          http.Header `json:"headers"`
		Body             []byte      `json:"body"`
		DisableRedirects bool        `json:"disable_redirects"`
		MaxResponseBytes int64       `json:"max_response_bytes"`
		SuppressLogging  bool        `json:"suppress_logging"`
	}{callbackID, req.Method, target, headers, req.Body, true, maxBodyBytes, true})
	// Host binds callback ID to inbound request context, propagating cancellation
	// across the synchronous C ABI without plugin-owned goroutines or timeouts.
	raw, err := host(pluginabi.MethodHostHTTPDo, payload)
	if err != nil {
		return nativeError(502, "DeepSeek upstream request failed")
	}
	var resp pluginapi.HTTPResponse
	if json.Unmarshal(raw, &resp) != nil || resp.StatusCode < 200 || resp.StatusCode > 599 || len(resp.Body) > maxBodyBytes {
		return nativeError(502, "Invalid DeepSeek upstream response")
	}
	// Redirects are not followed by host; reject rather than expose Location.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nativeError(502, "DeepSeek upstream redirect denied")
	}
	return okEnvelope(pluginapi.NativeResponse{StatusCode: resp.StatusCode, Headers: cleanHeaders(resp.Headers), Body: resp.Body})
}

func credentialQuery(key string) bool {
	switch strings.ToLower(key) {
	case "key", "api_key", "api-key", "auth_token", "access_token":
		return true
	}
	return false
}
func cleanHeaders(input http.Header) http.Header {
	out := make(http.Header)
	blocked := map[string]bool{}
	for k, values := range input {
		if strings.EqualFold(k, "Connection") {
			for _, v := range values {
				for _, token := range strings.Split(v, ",") {
					blocked[strings.ToLower(strings.TrimSpace(token))] = true
				}
			}
		}
	}
	for _, k := range []string{"connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade", "authorization", "x-api-key", "x-goog-api-key", "x-dsh-auth-token", "api-key", "cookie", "set-cookie", "host", "content-length"} {
		blocked[k] = true
	}
	for k, values := range input {
		if !blocked[strings.ToLower(k)] {
			out[http.CanonicalHeaderKey(k)] = append([]string(nil), values...)
		}
	}
	return out
}
func nativeError(status int, message string) ([]byte, error) {
	body, _ := json.Marshal(map[string]any{"error": map[string]string{"message": message, "type": "deepseek_tools_error"}})
	return okEnvelope(pluginapi.NativeResponse{StatusCode: status, Headers: http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}, Body: body})
}
