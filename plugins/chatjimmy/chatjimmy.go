package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/regexp"
)

const (
	defaultModel       = "llama3.1-8B"
	defaultUpstreamURL = "https://chatjimmy.ai/api/chat"
	defaultTopK        = 8
	// defaultContextLength is ChatJimmy's published limit on prompt plus output tokens.
	defaultContextLength = 6144
	// minimumPromptTokens is the smallest prompt the Llama 3 chat template produces: one
	// user message with one content token (begin_of_text, two 3-token headers, a 1-token
	// separator after each, eot_id). ChatJimmy reports 11 prefill tokens for "Hi".
	minimumPromptTokens = 11
	statsStart          = "<|stats|>"
	statsEnd            = "<|/stats|>"
	responseLimit       = 1 << 20
	requestLimit        = 4 << 20
	maxAttempts         = 3
)

// apiError carries an HTTP status that the host surfaces to the client.
type apiError struct {
	status  int
	code    string
	message string
}

func (e *apiError) Error() string { return e.message }

func newAPIError(status int, code, format string, args ...any) *apiError {
	return &apiError{status: status, code: code, message: fmt.Sprintf(format, args...)}
}

func errorStatus(err error) int {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return apiErr.status
	}
	return http.StatusBadGateway
}

func errorCode(err error) string {
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.code != "" {
		return apiErr.code
	}
	return "upstream_error"
}

type upstreamMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatOptions struct {
	SelectedModel string `json:"selectedModel"`
	SystemPrompt  string `json:"systemPrompt"`
	TopK          int    `json:"topK"`
}

// upstreamPayload is the ChatJimmy web API request body.
type upstreamPayload struct {
	Messages    []upstreamMessage `json:"messages"`
	ChatOptions chatOptions       `json:"chatOptions"`
	Attachment  any               `json:"attachment"`
}

type chatRequest struct {
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	TopK           *int            `json:"top_k"`
	ResponseFormat json.RawMessage `json:"response_format"`
	StreamOptions  *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

// translate converts an OpenAI chat-completions body into a ChatJimmy payload.
// Unsupported OpenAI fields are dropped silently.
func translate(raw []byte, model string, defaultK int) (upstreamPayload, chatRequest, error) {
	var req chatRequest
	if errUnmarshal := json.Unmarshal(raw, &req); errUnmarshal != nil {
		return upstreamPayload{}, req, newAPIError(http.StatusBadRequest, "invalid_request_error", "invalid JSON request: %v", errUnmarshal)
	}
	var system []string
	messages := make([]upstreamMessage, 0, len(req.Messages))
	for _, message := range req.Messages {
		text := contentText(message.Content)
		switch message.Role {
		case "system", "developer":
			if text != "" {
				system = append(system, text)
			}
		case "user", "assistant":
			if text != "" {
				messages = append(messages, upstreamMessage{Role: message.Role, Content: text})
			}
		case "tool", "function":
			if text != "" {
				messages = append(messages, upstreamMessage{Role: "user", Content: "Tool result:\n" + text})
			}
		}
	}
	if len(messages) == 0 {
		return upstreamPayload{}, req, newAPIError(http.StatusBadRequest, "invalid_request_error", "request contains no user or assistant text")
	}
	topK := defaultK
	if req.TopK != nil && *req.TopK >= 1 && *req.TopK <= 8 {
		topK = *req.TopK
	}
	return upstreamPayload{
		Messages:    messages,
		ChatOptions: chatOptions{SelectedModel: model, SystemPrompt: strings.Join(system, "\n\n"), TopK: topK},
	}, req, nil
}

// contentText flattens string content or an array of text parts; other part types are dropped.
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var out []string
	for _, part := range parts {
		if (part.Type == "text" || part.Type == "input_text") && part.Text != "" {
			out = append(out, part.Text)
		}
	}
	return strings.Join(out, "\n")
}

type usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// replyParser separates answer text from the <|stats|> trailer across arbitrary chunk boundaries.
type replyParser struct {
	pending  string
	metadata string
	inStats  bool
}

func (p *replyParser) push(text string) string {
	if p.inStats {
		p.metadata += text
		return ""
	}
	p.pending += text
	if index := strings.Index(p.pending, statsStart); index >= 0 {
		out := p.pending[:index]
		p.metadata = p.pending[index+len(statsStart):]
		p.pending = ""
		p.inStats = true
		return out
	}
	retained := min(len(statsStart)-1, len(p.pending))
	for retained > 0 && !strings.HasPrefix(statsStart, p.pending[len(p.pending)-retained:]) {
		retained--
	}
	out := p.pending[:len(p.pending)-retained]
	p.pending = p.pending[len(p.pending)-retained:]
	return out
}

// Upstream stats status values. A reply cut off at the context limit reports
// statusLengthStop together with finish_reason "length" and done_reason "stop".
const (
	statusComplete   = 0
	statusLengthStop = 2
)

func (p *replyParser) finish() (usage, string, error) {
	if !p.inStats || !strings.HasSuffix(p.metadata, statsEnd) {
		return usage{}, "", newAPIError(http.StatusBadGateway, "upstream_error", "upstream response is missing its statistics trailer")
	}
	var stats struct {
		Done          bool   `json:"done"`
		Status        *int   `json:"status"`
		DoneReason    string `json:"done_reason"`
		FinishReason  string `json:"finish_reason"`
		PrefillTokens *int   `json:"prefill_tokens"`
		DecodeTokens  *int   `json:"decode_tokens"`
		TotalTokens   *int   `json:"total_tokens"`
	}
	if json.Unmarshal([]byte(strings.TrimSuffix(p.metadata, statsEnd)), &stats) != nil {
		return usage{}, "", newAPIError(http.StatusBadGateway, "upstream_error", "invalid upstream statistics")
	}
	truncated := stats.Status != nil && *stats.Status == statusLengthStop && stats.FinishReason == "length"
	if !stats.Done || stats.Status == nil || (*stats.Status != statusComplete && !truncated) ||
		stats.PrefillTokens == nil || stats.DecodeTokens == nil || stats.TotalTokens == nil ||
		*stats.PrefillTokens < 0 || *stats.DecodeTokens < 0 ||
		*stats.TotalTokens != *stats.PrefillTokens+*stats.DecodeTokens {
		return usage{}, "", newAPIError(http.StatusBadGateway, "upstream_error", "upstream did not report a successful completion")
	}
	finish := "stop"
	if truncated || regexp.MustCompile(`(?i)length|max.*token`).MatchString(stats.DoneReason) {
		finish = "length"
	}
	return usage{PromptTokens: *stats.PrefillTokens, CompletionTokens: *stats.DecodeTokens, TotalTokens: *stats.TotalTokens}, finish, nil
}

// opener sends a payload upstream and returns the complete response body.
// Implementations return an *apiError for non-2xx statuses.
type opener func(ctx context.Context, body []byte) ([]byte, error)

type reply struct {
	content string
	usage   usage
	finish  string
}

// readReply sends one request upstream and parses the complete reply.
func readReply(ctx context.Context, open opener, payload upstreamPayload) (reply, error) {
	body, errMarshal := json.Marshal(payload)
	if errMarshal != nil {
		return reply{}, errMarshal
	}
	if len(body) > requestLimit {
		return reply{}, newAPIError(http.StatusRequestEntityTooLarge, "invalid_request_error", "upstream request exceeds 4 MiB")
	}
	raw, errOpen := open(ctx, body)
	if errOpen != nil {
		return reply{}, errOpen
	}
	if len(raw) == 0 {
		return reply{}, newAPIError(http.StatusBadGateway, "upstream_error", "upstream returned an empty response; ChatJimmy does this when the prompt reaches its context limit, and sometimes transiently")
	}
	if !utf8.Valid(raw) {
		return reply{}, newAPIError(http.StatusBadGateway, "upstream_error", "upstream response is not valid UTF-8")
	}
	var parser replyParser
	content := parser.push(string(raw))
	u, finish, errFinish := parser.finish()
	if errFinish != nil {
		return reply{}, errFinish
	}
	return reply{content: content, usage: u, finish: finish}, nil
}

// generateStructured validates JSON output and retries with corrections up to maxAttempts total.
func generateStructured(ctx context.Context, open opener, payload upstreamPayload, format *responseFormat) (reply, error) {
	instructions := "Return only a JSON data instance matching this schema. Return the data, not the schema. No prose or Markdown.\nSchema: " + string(format.schemaJSON)
	working := payload
	working.Messages = append([]upstreamMessage(nil), payload.Messages...)
	if working.ChatOptions.SystemPrompt != "" {
		working.ChatOptions.SystemPrompt += "\n\n" + instructions
	} else {
		working.ChatOptions.SystemPrompt = instructions
	}
	var total usage
	for attempt := 0; attempt < maxAttempts; attempt++ {
		r, errRead := readReply(ctx, open, working)
		if errRead != nil {
			return reply{}, errRead
		}
		total.PromptTokens += r.usage.PromptTokens
		total.CompletionTokens += r.usage.CompletionTokens
		total.TotalTokens += r.usage.TotalTokens
		normalized, problem := format.check(r.content)
		if problem == "" {
			r.content = normalized
			r.usage = total
			return r, nil
		}
		working.Messages = append(working.Messages,
			upstreamMessage{Role: "assistant", Content: r.content},
			upstreamMessage{Role: "user", Content: "Correct the previous response: " + problem + ". Return the complete corrected JSON data instance matching the original schema."})
	}
	return reply{}, newAPIError(http.StatusBadGateway, "structured_output_validation_failed", "structured output failed validation after %d attempts", maxAttempts)
}

// completion builds OpenAI chat-completion payloads that share one id.
type completion struct {
	id      string
	created int64
	model   string
}

func newCompletion(model string) completion {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return completion{id: "chatcmpl-" + hex.EncodeToString(b[:]), created: time.Now().Unix(), model: model}
}

func (c completion) full(r reply) []byte {
	out, _ := json.Marshal(map[string]any{
		"id": c.id, "object": "chat.completion", "created": c.created, "model": c.model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": r.content},
			"finish_reason": r.finish,
		}},
		"usage": r.usage,
	})
	return out
}

func (c completion) chunk(delta map[string]any, finish *string, u *usage) []byte {
	value := map[string]any{
		"id": c.id, "object": "chat.completion.chunk", "created": c.created, "model": c.model,
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	}
	if u != nil {
		value["usage"] = u
	}
	out, _ := json.Marshal(value)
	return out
}

// sseFrame formats a chunk for the host. OpenAI chat clients get bare JSON because the
// handler adds SSE framing; translated clients need the "data:" prefix.
func sseFrame(payload []byte, bare bool) []byte {
	if bare {
		return payload
	}
	return append([]byte("data: "), bytes.Clone(payload)...)
}
