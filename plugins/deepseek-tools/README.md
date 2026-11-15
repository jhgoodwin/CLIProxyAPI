# DeepSeek tools plugin

Optional Linux + CGO shared library. Uses exported `sdk/pluginapi` and
`sdk/pluginabi` only; source can move to an external module with a matching SDK
version. No core edits, model registration, UI, generic router, Files/FIM/Models,
chat endpoint changes, or WebSocket registration.

## Routes and account limitation

| Authenticated client route | Official upstream path |
| --- | --- |
| POST /v1/tools/search | /v1/tools/search |
| POST /v1/tools/fetch | /v1/tools/fetch |
| POST /v1/tools/ocr | /v1/tools/ocr |
| POST /v1/tools/asr | /v1/tools/asr |
| POST /v1/tools/tts | /v1/tools/tts |
| GET /v1/user/balance | /user/balance |

Intended client: local DSH user whose DeepSeek chat route already targets
CLIProxyAPI at `http://localhost:8317`. Search now has an authenticated native
route rather than falling through to 404. Configure DSH's existing proxy API key
as usual, not the upstream key. This plugin does not change DSH.

**Known limitation:** all model-less operations use **one explicitly configured
DeepSeek upstream key/account**. No chat-selected multi-key/account affinity or
load balancing. Balance belongs to that configured upstream account, not
necessarily the account selected for any chat request. Every frontend client
allowed to use these routes shares that upstream account and its costs.

TTS is **buffered HTTP audio only**. NativeAPI returns a complete buffer; no
incremental TTS streaming, SSE conversion, or WebSocket support. Request bytes
(including JSON `stream` fields) pass unchanged; clients must request non-streaming
HTTP TTS. No claim that official upstream accepts every payload: upstream errors
are passed through, not simulated successes.

Request body and Content-Type (including multipart boundary) pass unchanged.
Upstream status, body, content type/encoding, request IDs, Retry-After and other
end-to-end headers pass through. Hop-by-hop headers (including Connection-named
headers), Content-Length (recomputed), client/upstream credential headers and
cookies are removed. Client auth query keys are removed. Redirects are never
followed and return a local 502 without Location. Transport failures return generic
502 without private host errors. No post-connect timeout is installed. Host HTTP
callback binds upstream work to inbound context, including client cancellation.
Upstream request/response host logging is suppressed to keep credentials private.

## Build, install, configure

Requires Go 1.26+, Linux, CGO/C compiler, and a host supporting schema-7 NativeAPI
and bounded `host.http.do` (`disable_redirects`, `max_response_bytes`,
`suppress_logging`, request-scoped `host_callback_id`). Build host and plugin
against matching SDK. Native plugins are trusted code: restrict directory writes.

From repository root:

```bash
# External artifacts: no generated library or header in source tree.
BUILD_DIR=$(mktemp -d /tmp/deepseek-tools-build.XXXXXX)
CGO_ENABLED=1 go build -buildmode=c-shared -o "$BUILD_DIR/deepseek-tools.so" ./plugins/deepseek-tools
go build -o "$BUILD_DIR/server" ./cmd/server
printf 'Build artifacts: %s\n' "$BUILD_DIR"
```

After independent review, install library through normal deployment process:

```bash
install -d -m 700 "$HOME/.local/lib/cliproxy-plugins"
install -m 700 "$BUILD_DIR/deepseek-tools.so" "$HOME/.local/lib/cliproxy-plugins/deepseek-tools.so"
```

Merge below into an **operator-controlled copy** of server config, preserving
existing settings and other plugins. Replace plugin directory with its absolute
path. Do not substitute a client proxy key for the DeepSeek upstream key.

```yaml
plugins:
  enabled: true
  dir: /absolute/path/to/cliproxy-plugins
  configs:
    deepseek-tools:
      enabled: true
      api_key_env: DEEPSEEK_TOOLS_API_KEY
      # Default official origin: https://api.deepseek.com
      # upstream_url: http://127.0.0.1:18080  # local fake upstream only
server:
  host: 127.0.0.1
  port: 8317
  max-request-body-bytes: 33554432
```

Set `DEEPSEEK_TOOLS_API_KEY` securely in **server process** environment (not DSH
client environment), using your secret manager. Example interactive local launch
without credential literal in shell history:

```bash
read -rsp 'DeepSeek upstream key: ' DEEPSEEK_TOOLS_API_KEY; printf '\n'
export DEEPSEEK_TOOLS_API_KEY
"$BUILD_DIR/server" --config /absolute/path/to/reviewed-config.yaml --local-model
```

Alternative: omit `api_key_env` and configure `auth_index: <selected-auth-index>`.
Plugin calls exported `host.auth.get` using this exact reference per operation,
reading `json.api_key` from the selected physical auth JSON. This supports only
physical auth records containing `api_key`; runtime-only/static config records,
OAuth/access-token records and chat selection are not inferred. Keep environment
reference option when existing auth material has another shape. Never put key
literals in plugin configuration. Both references together are invalid. Missing
reference, missing environment value or unavailable/empty physical credential
returns 503 without contacting upstream. Invalid reconfigure clears old account
state before returning an error.

Only official origin or loopback test origins are accepted; no arbitrary remote
upstream, URL credentials, base paths, query or fragment. Loopback overrides may
receive the configured key: use test credentials only. Request/response buffers
are capped at 32 MiB; ABI JSON input/host response at 48 MiB. Set host request cap
as above because host buffers NativeAPI input before plugin can check it. Oversize
requests return 413; oversize upstream responses fail 502 without partial output.

**Authentication safety:** configure nonempty `access.api-keys` through existing
host configuration. NativeAPI uses existing frontend auth/policy middleware; it
does not independently require a key when host auth is disabled. Required quota
policy can deny arbitrary native routes; this plugin does not bypass that policy.
Do not publish these paid shared-account routes with host authentication disabled.

**Container deployment:** existing live proxy may run inside a container. Build
shared library with runtime-compatible libc/toolchain, bind library directory
into container, set `plugins.dir` to container path and inject upstream environment
there (or reference mounted auth record). A host-built glibc `.so` is not assumed
compatible with a musl image. Changing host config alone does not mount/install
library or update running binary. No live config changes or restart performed by
this implementation; deployment/restart remains operator decision after review.

## Smoke and tests

Authenticated local search, using existing `CPA_API_KEY` environment variable:

```bash
curl --fail-with-body -sS http://localhost:8317/v1/tools/search \
  -H "Authorization: Bearer $CPA_API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"query":"DeepSeek API documentation"}'
```

Response is official upstream body/status, not rewritten. This spends configured
upstream account resources if official API accepts payload. For offline validation,
use isolated smoke below; no upstream credential or running proxy required:

```bash
gofmt -w plugins/deepseek-tools/*.go
go test -v ./plugins/deepseek-tools
go vet ./plugins/deepseek-tools
CGO_ENABLED=1 go build -buildmode=c-shared -o "$BUILD_DIR/deepseek-tools.so" ./plugins/deepseek-tools
go build -o "$BUILD_DIR/server" ./cmd/server
python3 plugins/deepseek-tools/smoke.py \
  --server "$BUILD_DIR/server" --plugin "$BUILD_DIR/deepseek-tools.so"
```

Go tests exercise six allowlisted routes with fake HTTP upstream, exact JSON and
binary multipart, buffered audio, credential replacement, hop-header filtering,
upstream error status/body, redirect denial, configuration failures, fixed route
registration and request bounds. Python smoke boots newly built host on an
unoccupied loopback port with temporary config/private random test keys and real
shared-library loading. Child uses private HOME, XDG directories, working directory,
and explicitly created `oauth.auth-dir`; minimal child environment does not inherit
parent store backend credentials, proxy settings, or application config paths.
Checks unauthorized 401 on all six routes, authenticated six-route exact
request/response forwarding, case-insensitive `X-Dsh-Auth-Token` removal in both
directions, and client-disconnect cancellation while upstream body is incomplete.
Child host is terminated; temporary files are removed. Shared
running proxy and its config are never touched. No visual check applies (no UI).
