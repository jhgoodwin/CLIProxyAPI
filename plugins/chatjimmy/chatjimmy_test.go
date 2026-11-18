package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const trailer = `<|stats|>{"done":true,"status":0,"done_reason":"stop","prefill_tokens":7,"decode_tokens":3,"total_tokens":10}<|/stats|>`

func TestTranslateSystemPromptsAndDropsUnsupported(t *testing.T) {
	raw := []byte(`{"model":"x","temperature":0.2,"max_tokens":5,"tools":[{"type":"function"}],"top_k":4,"messages":[
		{"role":"system","content":"Be concise."},
		{"role":"user","content":"One"},
		{"role":"system","content":"Be precise."},
		{"role":"assistant","content":"Two","tool_calls":[]},
		{"role":"tool","content":"42","tool_call_id":"c"},
		{"role":"user","content":[{"type":"text","text":"Three"},{"type":"image_url","image_url":{"url":"x"}}]}]}`)
	payload, _, err := translate(raw, defaultModel, defaultTopK)
	if err != nil {
		t.Fatalf("translate() error = %v", err)
	}
	if payload.ChatOptions.SystemPrompt != "Be concise.\n\nBe precise." || payload.ChatOptions.TopK != 4 || payload.ChatOptions.SelectedModel != defaultModel {
		t.Fatalf("chatOptions = %+v", payload.ChatOptions)
	}
	var roles []string
	for _, message := range payload.Messages {
		roles = append(roles, message.Role+":"+message.Content)
	}
	if got := strings.Join(roles, "|"); got != "user:One|assistant:Two|user:Tool result:\n42|user:Three" {
		t.Fatalf("messages = %q", got)
	}
	body, _ := json.Marshal(payload)
	if !bytes.Contains(body, []byte(`"attachment":null`)) {
		t.Fatalf("payload missing attachment: %s", body)
	}
}

func TestTranslateRejectsEmptyConversation(t *testing.T) {
	for _, raw := range []string{`{`, `{"messages":[]}`, `{"messages":[{"role":"system","content":"x"}]}`} {
		if _, _, err := translate([]byte(raw), defaultModel, defaultTopK); errorStatus(err) != http.StatusBadRequest {
			t.Fatalf("translate(%s) error = %v", raw, err)
		}
	}
}

func TestParserEveryTwoChunkSplit(t *testing.T) {
	text := "Hello 🌎\n" + trailer
	for split := 0; split <= len(text); split++ {
		var parser replyParser
		got := parser.push(text[:split]) + parser.push(text[split:])
		if got != "Hello 🌎\n" {
			t.Fatalf("split %d: content = %q", split, got)
		}
		u, finish, err := parser.finish()
		if err != nil || finish != "stop" || u != (usage{7, 3, 10}) {
			t.Fatalf("split %d: finish = %v %q %v", split, u, finish, err)
		}
	}
}

func TestParserAngleBracketsSurviveSingleChars(t *testing.T) {
	var parser replyParser
	var out strings.Builder
	for _, char := range "a<|statX|>b<" + trailer {
		out.WriteString(parser.push(string(char)))
	}
	if out.String() != "a<|statX|>b<" {
		t.Fatalf("content = %q", out.String())
	}
	if _, _, err := parser.finish(); err != nil {
		t.Fatal(err)
	}
}

func TestParserFailsClosed(t *testing.T) {
	for _, text := range []string{"Hello", "Hello<|stats|>{", "Hello<|stats|>nope<|/stats|>",
		strings.Replace(trailer, `"status":0`, `"status":1`, 1),
		strings.Replace(trailer, `"total_tokens":10`, `"total_tokens":11`, 1)} {
		var parser replyParser
		parser.push(text)
		if _, _, err := parser.finish(); errorStatus(err) != http.StatusBadGateway {
			t.Fatalf("finish(%q) error = %v", text, err)
		}
	}
}

func TestReadReplyWholeBody(t *testing.T) {
	open := func(context.Context, []byte) ([]byte, error) { return []byte("Hi 🌎" + trailer), nil }
	r, err := readReply(context.Background(), open, upstreamPayload{})
	if err != nil || r.content != "Hi 🌎" || r.usage.TotalTokens != 10 || r.finish != "stop" {
		t.Fatalf("readReply = %+v %v", r, err)
	}
	bad := func(context.Context, []byte) ([]byte, error) { return []byte{0xff, 0xfe}, nil }
	if _, err := readReply(context.Background(), bad, upstreamPayload{}); errorStatus(err) != http.StatusBadGateway {
		t.Fatalf("invalid UTF-8 error = %v", err)
	}
}

func TestStructuredFormats(t *testing.T) {
	format, err := compileFormat(json.RawMessage(`{"type":"json_schema","json_schema":{"name":"c","strict":true,"schema":{"type":"object","properties":{"name":{"type":"string"},"tags":{"type":"array","items":{"$ref":"#/$defs/tag"}}},"required":["name"],"additionalProperties":false,"$defs":{"tag":{"type":"string","enum":["a","b"]}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, problem := format.check("```json\n{\"name\": \"Sam\"}\n```"); problem != "" || got != `{"name":"Sam"}` {
		t.Fatalf("fenced = %q %q", got, problem)
	}
	if _, problem := format.check(`{"name":"Sam","tags":["a","b"]}`); problem != "" {
		t.Fatalf("valid tags rejected: %s", problem)
	}
	for _, bad := range []string{`prefix {"name":"Sam"}`, `{"name":"Sam"} suffix`, `{"name":7}`, `{"name":"Sam","extra":1}`, `{}`, `null`, `{"name":"Sam","tags":["c"]}`} {
		if _, problem := format.check(bad); problem == "" {
			t.Fatalf("check(%s) accepted", bad)
		}
	}
	object, _ := compileFormat(json.RawMessage(`{"type":"json_object"}`))
	if _, problem := object.check(`[]`); problem == "" {
		t.Fatal("json_object accepted array")
	}
	if text, _ := compileFormat(json.RawMessage(`{"type":"text"}`)); text != nil {
		t.Fatal("text format should be nil")
	}
	if _, errBad := compileFormat(json.RawMessage(`{"type":"bad"}`)); errorStatus(errBad) != http.StatusBadRequest {
		t.Fatalf("bad type error = %v", errBad)
	}
}

func TestStructuredFormatsBoundReferenceCycles(t *testing.T) {
	for _, schema := range []string{
		`{"$ref":"#"}`,
		`{"$ref":"#/$defs/a","$defs":{"a":{"$ref":"#/$defs/b"},"b":{"$ref":"#/$defs/a"}}}`,
		`{"anyOf":[{"$ref":"#"},{"type":"object"}]}`,
		`{"oneOf":[{"$ref":"#"},{"type":"object"}]}`,
		`{"allOf":[{"$ref":"#"}]}`,
	} {
		t.Run(schema, func(t *testing.T) {
			format, err := compileFormat(json.RawMessage(`{"type":"json_schema","json_schema":{"schema":` + schema + `}}`))
			if err != nil {
				t.Fatal(err)
			}
			if _, problem := format.check(`{}`); problem != "JSON Schema validation exceeds complexity limit" {
				t.Fatalf("cyclic schema problem = %q", problem)
			}
		})
	}
}

func TestStructuredFormatsPreserveProductiveRecursiveReferences(t *testing.T) {
	format, err := compileFormat(json.RawMessage(`{"type":"json_schema","json_schema":{"schema":{"type":"object","properties":{"name":{"type":"string"},"children":{"type":"array","items":{"$ref":"#"}}},"required":["name"],"additionalProperties":false}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, problem := format.check(`{"name":"root","children":[{"name":"leaf"}]}`); problem != "" {
		t.Fatalf("productive recursion rejected: %s", problem)
	}
	if _, problem := format.check(`{"name":"root","children":[{"name":7}]}`); problem == "" {
		t.Fatal("invalid recursive child accepted")
	}
}

func TestGenerateStructuredRetriesAndSumsUsage(t *testing.T) {
	format, _ := compileFormat(json.RawMessage(`{"type":"json_schema","json_schema":{"name":"c","schema":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}}}`))
	answers := []string{"not json", `{"name":7}`, `{"name":"Sam"}`}
	var seen []upstreamPayload
	open := func(_ context.Context, body []byte) ([]byte, error) {
		var payload upstreamPayload
		_ = json.Unmarshal(body, &payload)
		seen = append(seen, payload)
		return []byte(answers[len(seen)-1] + trailer), nil
	}
	original := upstreamPayload{Messages: []upstreamMessage{{Role: "user", Content: "x"}}, ChatOptions: chatOptions{SystemPrompt: "Original"}}
	r, err := generateStructured(context.Background(), open, original, format)
	if err != nil || r.content != `{"name":"Sam"}` || r.usage != (usage{21, 9, 30}) {
		t.Fatalf("generateStructured = %+v %v", r, err)
	}
	if len(seen) != 3 || len(seen[2].Messages) != 5 || !strings.Contains(seen[2].Messages[4].Content, "/name must be string") {
		t.Fatalf("retry history = %+v", seen)
	}
	if !strings.Contains(seen[0].ChatOptions.SystemPrompt, "Original\n\nReturn only a JSON data instance") {
		t.Fatalf("system prompt = %q", seen[0].ChatOptions.SystemPrompt)
	}
	if len(original.Messages) != 1 {
		t.Fatal("input payload was mutated")
	}

	calls := 0
	_, err = generateStructured(context.Background(), func(context.Context, []byte) ([]byte, error) {
		calls++
		return []byte("{}" + trailer), nil
	}, original, format)
	if calls != 3 || errorCode(err) != "structured_output_validation_failed" || errorStatus(err) != http.StatusBadGateway {
		t.Fatalf("exhausted: calls=%d err=%v", calls, err)
	}
}

// installFakeHost serves host.http.do against real local HTTP servers.
func installFakeHost(t *testing.T) {
	previous := hostCall
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method != pluginabi.MethodHostHTTPDo {
			return nil, fmt.Errorf("unexpected host call %s", method)
		}
		raw, _ := json.Marshal(payload)
		var req struct {
			Method string `json:"method"`
			URL    string `json:"url"`
			Body   []byte `json:"body"`
		}
		_ = json.Unmarshal(raw, &req)
		httpReq, _ := http.NewRequest(req.Method, req.URL, bytes.NewReader(req.Body))
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return json.Marshal(pluginapi.HTTPResponse{StatusCode: resp.StatusCode, Body: body})
	}
	t.Cleanup(func() { hostCall = previous })
}

func upstream(t *testing.T, handler http.HandlerFunc) {
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	cfg := map[string]any{"config_yaml": []byte("upstream_url: " + server.URL + "/api/chat\n")}
	raw, _ := json.Marshal(cfg)
	if err := configure(raw); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { currentConfig.Store(defaultConfig()) })
}

func call(t *testing.T, method string, body string, path string) pluginabi.Envelope {
	raw, _ := json.Marshal(executorRequest{
		ExecutorRequest: pluginapi.ExecutorRequest{Payload: []byte(body), Metadata: map[string]any{"request_path": path}},
	})
	out, err := handleMethod(method, raw)
	if err != nil {
		t.Fatal(err)
	}
	var env pluginabi.Envelope
	_ = json.Unmarshal(out, &env)
	return env
}

const chatBody = `{"model":"llama3.1-8B","messages":[{"role":"user","content":"Hi"}],"temperature":1}`

func TestExecuteNonStream(t *testing.T) {
	installFakeHost(t)
	var received upstreamPayload
	upstream(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&received)
		_, _ = io.WriteString(w, "Hello 🌎"+trailer)
	})
	env := call(t, pluginabi.MethodExecutorExecute, chatBody, "/v1/chat/completions")
	var resp pluginapi.ExecutorResponse
	_ = json.Unmarshal(env.Result, &resp)
	var completion struct {
		Choices []struct {
			Message      struct{ Content string } `json:"message"`
			FinishReason string                   `json:"finish_reason"`
		} `json:"choices"`
		Usage usage `json:"usage"`
	}
	_ = json.Unmarshal(resp.Payload, &completion)
	if !env.OK || completion.Choices[0].Message.Content != "Hello 🌎" || completion.Usage.TotalTokens != 10 || completion.Choices[0].FinishReason != "stop" {
		t.Fatalf("env=%+v payload=%s", env, resp.Payload)
	}
	if received.ChatOptions.SelectedModel != defaultModel || received.Messages[0].Content != "Hi" {
		t.Fatalf("upstream payload = %+v", received)
	}
}

func TestExecuteUpstreamErrors(t *testing.T) {
	installFakeHost(t)
	upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	env := call(t, pluginabi.MethodExecutorExecute, chatBody, "/v1/chat/completions")
	if env.OK || env.Error.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("429 env = %+v", env.Error)
	}
	env = call(t, pluginabi.MethodExecutorExecuteStream, chatBody, "/v1/chat/completions")
	if env.OK || env.Error.HTTPStatus != http.StatusTooManyRequests {
		t.Fatalf("429 stream env = %+v", env.Error)
	}
}

func streamFrames(t *testing.T, env pluginabi.Envelope) [][]byte {
	t.Helper()
	if !env.OK {
		t.Fatalf("env error = %+v", env.Error)
	}
	var resp streamResponse
	_ = json.Unmarshal(env.Result, &resp)
	var frames [][]byte
	for _, chunk := range resp.Chunks {
		frames = append(frames, chunk.Payload)
	}
	return frames
}

func TestExecuteStreamReturnsBufferedReply(t *testing.T) {
	for _, tc := range []struct {
		path string
		bare bool
	}{{"/v1/chat/completions", true}, {"/v1/messages", false}} {
		installFakeHost(t)
		upstream(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "Hi 🌎 there"+trailer)
		})
		frames := streamFrames(t, call(t, pluginabi.MethodExecutorExecuteStream, chatBody, tc.path))
		var text strings.Builder
		var sawFinish, sawUsage bool
		for _, frame := range frames {
			if bytes.HasPrefix(frame, []byte("data: ")) == tc.bare {
				t.Fatalf("%s: frame framing wrong: %s", tc.path, frame)
			}
			var chunk struct {
				Choices []struct {
					Delta        struct{ Content string } `json:"delta"`
					FinishReason *string                  `json:"finish_reason"`
				} `json:"choices"`
				Usage *usage `json:"usage"`
			}
			if err := json.Unmarshal(bytes.TrimPrefix(frame, []byte("data: ")), &chunk); err != nil {
				t.Fatalf("%s: bad frame %s", tc.path, frame)
			}
			for _, choice := range chunk.Choices {
				text.WriteString(choice.Delta.Content)
				sawFinish = sawFinish || (choice.FinishReason != nil && *choice.FinishReason == "stop")
			}
			sawUsage = sawUsage || (chunk.Usage != nil && chunk.Usage.TotalTokens == 10)
		}
		if text.String() != "Hi 🌎 there" || !sawFinish || sawUsage == tc.bare {
			t.Fatalf("%s: text=%q finish=%v usage=%v", tc.path, text.String(), sawFinish, sawUsage)
		}
	}
}

func TestExecuteStreamTruncatedIsHTTPError(t *testing.T) {
	installFakeHost(t)
	upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "Partial answer")
	})
	env := call(t, pluginabi.MethodExecutorExecuteStream, chatBody, "/v1/chat/completions")
	if env.OK || env.Error.HTTPStatus != http.StatusBadGateway || !strings.Contains(env.Error.Message, "statistics trailer") {
		t.Fatalf("env = %+v", env.Error)
	}
}

func TestStructuredStreamBuffersValidResult(t *testing.T) {
	installFakeHost(t)
	calls := 0
	upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			_, _ = io.WriteString(w, "banana"+trailer)
			return
		}
		_, _ = io.WriteString(w, `{"name":"Sam"}`+trailer)
	})
	body := `{"model":"llama3.1-8B","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"x"}],"response_format":{"type":"json_schema","json_schema":{"name":"c","schema":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}}}}`
	joined := string(bytes.Join(streamFrames(t, call(t, pluginabi.MethodExecutorExecuteStream, body, "/v1/chat/completions")), []byte("\n")))
	if strings.Contains(joined, "banana") || !strings.Contains(joined, `{\"name\":\"Sam\"}`) || !strings.Contains(joined, `"total_tokens":20`) {
		t.Fatalf("chunks=%s", joined)
	}
}

func TestModelRegistration(t *testing.T) {
	out, _ := handleMethod(pluginabi.MethodModelForAuth, []byte(`{}`))
	if !bytes.Contains(out, []byte(`"Provider":"chatjimmy"`)) || !bytes.Contains(out, []byte(`llama3.1-8B`)) {
		t.Fatalf("auth models = %s", out)
	}
	static, _ := handleMethod(pluginabi.MethodModelStatic, []byte(`{}`))
	if bytes.Contains(static, []byte(`llama3.1-8B`)) {
		t.Fatalf("static models must be empty so auth prefixes apply: %s", static)
	}
	reg, _ := handleMethod(pluginabi.MethodPluginRegister, nil)
	for _, want := range []string{`"model_provider":true`, `"executor_model_scope":"oauth"`} {
		if !bytes.Contains(reg, []byte(want)) {
			t.Fatalf("registration missing %s: %s", want, reg)
		}
	}
	if bytes.Contains(reg, []byte(`"model_router"`)) || bytes.Contains(reg, []byte(`"model_registrar"`)) {
		t.Fatalf("unexpected global routing capability: %s", reg)
	}
}

func TestResponseEchoesRequestedModel(t *testing.T) {
	installFakeHost(t)
	upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "Hi"+trailer)
	})
	raw, _ := json.Marshal(executorRequest{ExecutorRequest: pluginapi.ExecutorRequest{
		Payload:  []byte(chatBody),
		Metadata: map[string]any{"request_path": "/v1/chat/completions", "requested_model": "chatjimmy/llama3.1-8B"},
	}})
	out, _ := handleMethod(pluginabi.MethodExecutorExecute, raw)
	var env pluginabi.Envelope
	_ = json.Unmarshal(out, &env)
	var resp pluginapi.ExecutorResponse
	_ = json.Unmarshal(env.Result, &resp)
	if !bytes.Contains(resp.Payload, []byte(`"model":"chatjimmy/llama3.1-8B"`)) {
		t.Fatalf("payload = %s", resp.Payload)
	}
}

func TestModelInfoPublishesSharedTokenBudget(t *testing.T) {
	info := modelInfo()
	if info.ContextLength != 6144 || info.InputTokenLimit != 6143 || info.MaxCompletionTokens != 6133 || info.OutputTokenLimit != 6133 {
		t.Fatalf("limits = context %d input %d completion %d output %d", info.ContextLength, info.InputTokenLimit, info.MaxCompletionTokens, info.OutputTokenLimit)
	}
	raw, _ := json.Marshal(map[string]any{"config_yaml": []byte("context_length: 8192\n")})
	if err := configure(raw); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { currentConfig.Store(defaultConfig()) })
	if info = modelInfo(); info.ContextLength != 8192 || info.InputTokenLimit != 8191 || info.MaxCompletionTokens != 8181 {
		t.Fatalf("configured limits = %+v", info)
	}
}

func TestConfigureRejectsUnusableContextLength(t *testing.T) {
	for _, value := range []string{"-1", "11"} {
		raw, _ := json.Marshal(map[string]any{"config_yaml": []byte("context_length: " + value + "\n")})
		if err := configure(raw); err == nil || !strings.Contains(err.Error(), "context_length") {
			t.Fatalf("context_length %s error = %v", value, err)
		}
	}
	if loadedConfig().ContextLength != defaultContextLength {
		t.Fatalf("rejected config was stored: %+v", loadedConfig())
	}
}

func TestContextLimitStopIsLengthFinish(t *testing.T) {
	var parser replyParser
	// Stats fields as ChatJimmy sends them when a reply reaches the context limit.
	parser.push(`OK<|stats|>{"done":true,"status":2,"done_reason":"stop","finish_reason":"length","reason":"max context limit 6144 reached.","prefill_tokens":6142,"decode_tokens":2,"total_tokens":6144}<|/stats|>`)
	if u, finish, err := parser.finish(); err != nil || finish != "length" || u.TotalTokens != 6144 {
		t.Fatalf("finish = %q %+v %v", finish, u, err)
	}
	var unknown replyParser
	unknown.push(`OK<|stats|>{"done":true,"status":2,"done_reason":"stop","prefill_tokens":7,"decode_tokens":3,"total_tokens":10}<|/stats|>`)
	if _, _, err := unknown.finish(); errorStatus(err) != http.StatusBadGateway {
		t.Fatalf("status 2 without finish_reason length error = %v", err)
	}
}

func TestEmptyUpstreamBodyNamesContextLimit(t *testing.T) {
	open := func(context.Context, []byte) ([]byte, error) { return nil, nil }
	_, err := readReply(context.Background(), open, upstreamPayload{})
	if errorStatus(err) != http.StatusBadGateway || !strings.Contains(err.Error(), "empty response") || !strings.Contains(err.Error(), "context limit") {
		t.Fatalf("empty body error = %v", err)
	}
}
