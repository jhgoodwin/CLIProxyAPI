# chatjimmy plugin

Exposes [ChatJimmy](https://chatjimmy.ai/) (`llama3.1-8B`) as a CLIProxyAPI model. It is a
shared-library plugin (Linux + cgo), ported from the Node.js
`chatjimmy-structured-adapter` proof of concept.

ChatJimmy's web endpoint is undocumented and may change. Prompts are sent to chatjimmy.ai.

## How it works

- **Ordinary provider**: the plugin registers provider `chatjimmy` with its model and an
  executor. Requests use normal credential selection, so policy, scheduler and usage
  plugins see an ordinary provider. ChatJimmy needs no secret, but the proxy routes only to
  providers with a credential, so add a placeholder auth file (see below).
- **Executor** (chat-completions in/out): the host translates Claude (`/v1/messages`),
  Responses (`/v1/responses`) and Gemini requests, so all client protocols work.
- Upstream calls go through `host.http` so proxy settings and request logging apply.
- No incremental streaming: ChatJimmy is fast, so the plugin always reads the complete
  reply. `stream: true` requests still get a valid SSE response containing the whole
  text in one chunk, followed by the finish and usage chunks. Any failure is returned as
  a normal HTTP error, never as a mid-stream error.
- Usage comes from ChatJimmy's `<|stats|>` trailer. A missing or invalid trailer fails
  the request.

## Token limits

ChatJimmy publishes one limit: 6144 tokens shared by the prompt and the output. The model
entry reports it as `context_length` (`ContextLength`), with these derived limits:

- `InputTokenLimit` = 6143. A prompt may use every token but one; the remaining token is the
  first output token. ChatJimmy accepts a 6143-token prompt and rejects 6144.
- `MaxCompletionTokens` and `OutputTokenLimit` = 6133. That is 6144 minus the smallest
  possible prompt (11 tokens of Llama 3 chat template around a one-token message).

The real output limit for a request is 6144 minus its prompt; no static field can express
that, so clients must subtract the prompt themselves.

At the limit ChatJimmy behaves as follows:

- Generation that reaches 6144 total tokens ends with stats `status: 2`,
  `finish_reason: "length"` and `done_reason: "stop"`. The plugin returns the partial reply
  with `finish_reason: "length"`. Any other nonzero status still fails the request.
- A prompt of 6144 or more tokens returns HTTP 200 with an empty body. The plugin returns
  HTTP 502 naming the likely context-limit cause. It stays a 502, not a 400, because
  ChatJimmy also returns empty bodies transiently, and without a Llama 3 tokenizer the
  plugin cannot tell the cases apart.


- Unsupported OpenAI fields (`temperature`, `max_tokens`, `tools`, `stop`, ...) are dropped silently.
- `system`/`developer` messages from anywhere in the conversation are combined into the
  system prompt. Text content parts are kept; images and other parts are dropped. Tool
  results are passed through as user text.
- `top_k` (1–8) is honored; invalid values fall back to the configured default.
- `response_format` `json_object` / `json_schema`: the model is told to return JSON, the
  reply is validated, and up to two correction retries are made (three attempts in total).
  Usage is summed across attempts.
  Schema validation is a practical subset: `type`, `properties`, `required`,
  `additionalProperties`, `items`, `enum`, `const`, `anyOf`/`oneOf`/`allOf`, local
  `$ref`, string/array length, `pattern`, `minimum`/`maximum`. Other keywords are ignored.
  Validation is limited to 128 recursive frames and 4096 schema visits per reply;
  cyclic references or more complex inputs fail validation rather than exhausting the process stack.
- There is no request timeout. Cancellation follows the client connection.

## Build and install

```bash
CGO_ENABLED=1 go build -buildmode=c-shared -o plugins/chatjimmy.so ./plugins/chatjimmy
```

```yaml
plugins:
  enabled: true
  dir: "plugins"
  configs:
    chatjimmy:
      enabled: true
      priority: 10
      # upstream_url: "https://chatjimmy.ai/api/chat"
      # model: "llama3.1-8B"
      # top_k: 8
      # context_length: 6144  # prompt + output token limit
```

Add a placeholder credential in the auth directory, for example `auths/chatjimmy.json`:

```json
{"type":"chatjimmy","label":"ChatJimmy (no credential)","prefix":"chatjimmy"}
```

Models are registered per credential, so the auth file's `prefix` applies like other
providers. With the prefix above, use model `chatjimmy/llama3.1-8B` (with
`force-model-prefix: true` only the prefixed name is listed). Without a prefix, use
`llama3.1-8B`.

## Test

```bash
go test ./plugins/chatjimmy/
```

The tests use a fake host transport backed by a local HTTP server and need no network access.
