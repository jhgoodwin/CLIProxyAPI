package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"gopkg.in/yaml.v3"
)

const pluginIdentifier = "chatjimmy"

// hostCall is the host callback transport; main.go wires the C ABI and tests replace it.
var hostCall func(method string, payload any) (json.RawMessage, error)

type pluginConfig struct {
	UpstreamURL string `yaml:"upstream_url"`
	Model       string `yaml:"model"`
	TopK        int    `yaml:"top_k"`
	// ContextLength is the upstream limit on prompt plus output tokens.
	ContextLength int `yaml:"context_length"`
}

var currentConfig atomic.Value

func loadedConfig() pluginConfig {
	if cfg, ok := currentConfig.Load().(pluginConfig); ok {
		return cfg
	}
	return defaultConfig()
}

func defaultConfig() pluginConfig {
	return pluginConfig{UpstreamURL: defaultUpstreamURL, Model: defaultModel, TopK: defaultTopK, ContextLength: defaultContextLength}
}

func configure(raw []byte) error {
	var req struct {
		ConfigYAML []byte `json:"config_yaml"`
	}
	if len(raw) > 0 {
		if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
			return errUnmarshal
		}
	}
	cfg := defaultConfig()
	if len(req.ConfigYAML) > 0 {
		if errUnmarshal := yaml.Unmarshal(req.ConfigYAML, &cfg); errUnmarshal != nil {
			return fmt.Errorf("chatjimmy config: %w", errUnmarshal)
		}
	}
	cfg.UpstreamURL = strings.TrimSpace(cfg.UpstreamURL)
	cfg.Model = strings.TrimSpace(cfg.Model)
	if cfg.UpstreamURL == "" {
		cfg.UpstreamURL = defaultUpstreamURL
	}
	if cfg.Model == "" {
		cfg.Model = defaultModel
	}
	if cfg.TopK < 1 || cfg.TopK > 8 {
		cfg.TopK = defaultTopK
	}
	if cfg.ContextLength <= minimumPromptTokens {
		return fmt.Errorf("chatjimmy config: context_length must be greater than %d, got %d", minimumPromptTokens, cfg.ContextLength)
	}
	currentConfig.Store(cfg)
	return nil
}

type registrationCapability struct {
	ModelProvider         bool     `json:"model_provider"`
	Executor              bool     `json:"executor"`
	ExecutorModelScope    string   `json:"executor_model_scope"`
	ExecutorInputFormats  []string `json:"executor_input_formats"`
	ExecutorOutputFormats []string `json:"executor_output_formats"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             pluginIdentifier,
			Version:          "0.2.0",
			Author:           "jhgoodwin",
			GitHubRepository: "https://github.com/jhgoodwin/CLIProxyAPI",
			ConfigFields: []pluginapi.ConfigField{
				{Name: "upstream_url", Type: pluginapi.ConfigFieldTypeString, Description: "ChatJimmy chat endpoint (default https://chatjimmy.ai/api/chat)."},
				{Name: "model", Type: pluginapi.ConfigFieldTypeString, Description: "Model id to expose and send upstream (default llama3.1-8B)."},
				{Name: "top_k", Type: pluginapi.ConfigFieldTypeInteger, Description: "Default topK sampling value, 1-8 (default 8)."},
				{Name: "context_length", Type: pluginapi.ConfigFieldTypeInteger, Description: "Upstream limit on prompt plus output tokens (default 6144, ChatJimmy's published limit)."},
			},
		},
		Capabilities: registrationCapability{
			ModelProvider:         true,
			Executor:              true,
			ExecutorModelScope:    string(pluginapi.ExecutorModelScopeOAuth),
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
		},
	}
}

func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		if errConfigure := configure(request); errConfigure != nil {
			return nil, errConfigure
		}
		return okEnvelope(pluginRegistration())
	case pluginabi.MethodModelForAuth:
		// Models attach to each chatjimmy credential so auth prefixes apply.
		return okEnvelope(pluginapi.ModelResponse{Provider: pluginIdentifier, Models: []pluginapi.ModelInfo{modelInfo()}})
	case pluginabi.MethodModelStatic:
		// No credential-free global models: routing always selects a chatjimmy credential.
		return okEnvelope(pluginapi.ModelResponse{Provider: pluginIdentifier})
	case pluginabi.MethodExecutorIdentifier:
		return okEnvelope(map[string]string{"identifier": pluginIdentifier})
	case pluginabi.MethodExecutorExecute:
		return execute(request)
	case pluginabi.MethodExecutorExecuteStream:
		return executeStream(request)
	case pluginabi.MethodExecutorCountTokens:
		return okEnvelope(pluginapi.ExecutorResponse{Payload: []byte(`{"total_tokens":0}`)})
	default:
		return errorEnvelope("unknown_method", "unknown method: "+method, 0), nil
	}
}

// modelInfo publishes ChatJimmy's single shared token budget. A prompt may use all but one
// token of context_length, and output may use all but the smallest possible prompt.
func modelInfo() pluginapi.ModelInfo {
	cfg := loadedConfig()
	maxOutput := int64(cfg.ContextLength - minimumPromptTokens)
	return pluginapi.ModelInfo{
		ID:                         cfg.Model,
		Object:                     "model",
		Created:                    1690000000,
		OwnedBy:                    "chatjimmy",
		DisplayName:                "ChatJimmy " + cfg.Model,
		SupportedGenerationMethods: []string{"chat"},
		ContextLength:              int64(cfg.ContextLength),
		InputTokenLimit:            int64(cfg.ContextLength - 1),
		MaxCompletionTokens:        maxOutput,
		OutputTokenLimit:           maxOutput,
		UserDefined:                true,
	}
}

type executorRequest struct {
	pluginapi.ExecutorRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

// prepared holds a validated request ready to send upstream.
type prepared struct {
	payload      upstreamPayload
	format       *responseFormat
	includeUsage bool
	bare         bool
	completion   completion
	open         opener
}

func prepare(raw []byte) (executorRequest, prepared, error) {
	var req executorRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return req, prepared{}, errUnmarshal
	}
	cfg := loadedConfig()
	payload, parsed, errTranslate := translate(req.Payload, cfg.Model, cfg.TopK)
	if errTranslate != nil {
		return req, prepared{}, errTranslate
	}
	format, errFormat := compileFormat(parsed.ResponseFormat)
	if errFormat != nil {
		return req, prepared{}, errFormat
	}
	return req, prepared{
		payload:      payload,
		format:       format,
		includeUsage: parsed.StreamOptions != nil && parsed.StreamOptions.IncludeUsage,
		bare:         isChatCompletionsPath(req.Metadata),
		completion:   newCompletion(responseModel(req.Metadata, cfg.Model)),
		open:         hostOpener(cfg.UpstreamURL, req.HostCallbackID),
	}, nil
}

// responseModel echoes the client-requested model (e.g. "chatjimmy/llama3.1-8B") like other providers.
func responseModel(metadata map[string]any, fallback string) string {
	if requested, _ := metadata["requested_model"].(string); strings.TrimSpace(requested) != "" {
		return strings.TrimSpace(requested)
	}
	return fallback
}

// isChatCompletionsPath reports whether the client speaks OpenAI chat completions, in which
// case the host forwards stream chunks untranslated and adds its own SSE framing.
func isChatCompletionsPath(metadata map[string]any) bool {
	path, _ := metadata["request_path"].(string)
	return strings.HasSuffix(path, "/chat/completions") || strings.HasSuffix(path, "/v1/completions")
}

// run executes the request against ChatJimmy and returns the complete reply.
func (p prepared) run() (reply, error) {
	if p.format != nil {
		return generateStructured(context.Background(), p.open, p.payload, p.format)
	}
	return readReply(context.Background(), p.open, p.payload)
}

func execute(raw []byte) ([]byte, error) {
	_, p, errPrepare := prepare(raw)
	if errPrepare != nil {
		return failure(errPrepare), nil
	}
	r, errRun := p.run()
	if errRun != nil {
		return failure(errRun), nil
	}
	return okEnvelope(pluginapi.ExecutorResponse{
		Payload: p.completion.full(r),
		Headers: http.Header{"Content-Type": []string{"application/json"}},
	})
}

type streamResponse struct {
	Headers http.Header                     `json:"headers,omitempty"`
	Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

// executeStream waits for the complete reply, then returns it as a few stream chunks.
// Failures therefore stay plain HTTP errors instead of mid-stream errors.
func executeStream(raw []byte) ([]byte, error) {
	_, p, errPrepare := prepare(raw)
	if errPrepare != nil {
		return failure(errPrepare), nil
	}
	r, errRun := p.run()
	if errRun != nil {
		return failure(errRun), nil
	}
	finish := r.finish
	frames := [][]byte{
		p.completion.chunk(map[string]any{"role": "assistant", "content": r.content}, nil, nil),
		p.completion.chunk(map[string]any{}, &finish, nil),
	}
	// Translated clients (Claude, Responses) need usage; chat clients opt in.
	if p.includeUsage || !p.bare {
		out, _ := json.Marshal(map[string]any{
			"id": p.completion.id, "object": "chat.completion.chunk", "created": p.completion.created,
			"model": p.completion.model, "choices": []any{}, "usage": r.usage,
		})
		frames = append(frames, out)
	}
	chunks := make([]pluginapi.ExecutorStreamChunk, 0, len(frames))
	for _, frame := range frames {
		chunks = append(chunks, pluginapi.ExecutorStreamChunk{Payload: sseFrame(frame, p.bare)})
	}
	return okEnvelope(streamResponse{Headers: http.Header{"Content-Type": []string{"text/event-stream"}}, Chunks: chunks})
}

// hostOpener sends requests through host.http so proxy settings and request logging apply.
func hostOpener(url, callbackID string) opener {
	return func(_ context.Context, body []byte) ([]byte, error) {
		raw, errCall := hostCall(pluginabi.MethodHostHTTPDo, map[string]any{
			"host_callback_id":   callbackID,
			"method":             http.MethodPost,
			"url":                url,
			"headers":            map[string][]string{"Content-Type": {"application/json"}},
			"body":               body,
			"disable_redirects":  true,
			"max_response_bytes": responseLimit,
		})
		if errCall != nil {
			return nil, newAPIError(http.StatusBadGateway, "upstream_error", "upstream request failed: %v", errCall)
		}
		var resp pluginapi.HTTPResponse
		if errUnmarshal := json.Unmarshal(raw, &resp); errUnmarshal != nil {
			return nil, newAPIError(http.StatusBadGateway, "upstream_error", "decode host response: %v", errUnmarshal)
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			status := http.StatusBadGateway
			if resp.StatusCode == http.StatusTooManyRequests {
				status = http.StatusTooManyRequests
			}
			return nil, newAPIError(status, "upstream_error", "upstream returned HTTP %d", resp.StatusCode)
		}
		return resp.Body, nil
	}
}

func okEnvelope(v any) ([]byte, error) {
	raw, errMarshal := json.Marshal(v)
	if errMarshal != nil {
		return nil, errMarshal
	}
	return json.Marshal(pluginabi.Envelope{OK: true, Result: raw})
}

func errorEnvelope(code, message string, status int) []byte {
	raw, _ := pluginabi.NewErrorEnvelope(code, message, status)
	return raw
}

func failure(err error) []byte {
	return errorEnvelope(errorCode(err), err.Error(), errorStatus(err))
}
