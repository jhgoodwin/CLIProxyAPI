# Model catalog plugin

Optional, read-only capability discovery for clients such as Pi. Registers exactly
`GET /v1/model-capabilities` using the existing authenticated NativeAPI extension
point. Does not replace `/v1/models`, modify requests, execute model probes, or
contact upstream services.

## Build and enable

Requires Linux, CGO, Go 1.26+, and a host containing the additive `host.models.list`
callback introduced with this plugin. ABI/schema version 7 alone does not establish
callback availability; an older schema-7 host returns HTTP 503 from this endpoint.

```bash
mkdir -p /srv/cliproxy-plugins
go build -buildmode=c-shared -o /srv/cliproxy-plugins/model-catalog.so ./plugins/model-catalog
```

Merge this into the server configuration; preserve other installed plugin configs:

```yaml
plugins:
  enabled: true
  dir: /srv/cliproxy-plugins
  configs:
    model-catalog:
      enabled: true
```

Deploy the rebuilt host and plugin through your normal process. This source change
does not install a library, modify the running server, or alter Pi configuration.
Plugin libraries are trusted native code; restrict write access to their directory.
Disable this plugin or remove its library to remove the endpoint, without changing
standard discovery or inference behavior.

```bash
curl --fail-with-body \
  -H "Authorization: Bearer $CPA_API_KEY" \
  http://localhost:8317/v1/model-capabilities
```

The existing frontend authentication/policy chain applies. Required quota policy
currently blocks arbitrary native routes: this plugin does not bypass or broaden
that restriction. Identity policy can permit registered native routes. A deployment
with no configured frontend keys retains the host's existing authentication behavior;
this plugin does not independently require a key.

## Response contract (version 1)

Example values are illustrative:

```json
{
  "schema_version": 1,
  "object": "list",
  "data": [
    {
      "id": "example-reasoner",
      "object": "model",
      "owned_by": "example",
      "display_name": "Example Reasoner",
      "capabilities": {
        "operations": ["chat"],
        "context_window": 262144,
        "max_output_tokens": 32768,
        "input_modalities": ["text", "image"],
        "output_modalities": ["text"],
        "supported_parameters": ["temperature", "reasoning_effort"],
        "reasoning": {
          "supported": true,
          "can_disable": false,
          "effort_levels": ["low", "medium", "high"]
        }
      }
    }
  ]
}
```

For budget-controlled models, `reasoning.token_budget` can instead describe
`min`, `max`, and `dynamic_allowed`. This descriptor requires actual positive
budget bounds; automatic/adaptive reasoning alone does not establish numeric
budget support. Levels and token budgets are not converted into each other. `can_disable` follows the registry's zero-budget support or an
explicit `none` effort level. Missing `reasoning` means unknown, not unsupported.

Semantics:

- Models are sorted by public ID. An empty catalog has `data: []`.
- Each request reads the live available-model registry; no plugin cache or probes.
- This is a **global available-model inventory**, not tenant-specific authorization
  or a guarantee that an inference request will succeed. Capability metadata is
  conservatively intersected across eligible credential routes and configured alias
  pools. Numeric limits use the minimum only when all routes establish a limit;
  unknown route fields do not inherit another route's facts. Known non-chat route
  evidence cannot disappear into unknown and reactivate a client's chat fallback.
- Unknown fields are omitted, never inferred from model names. Known false values
  inside a reasoning descriptor remain explicit. Clients must distinguish missing
  capability information from unsupported capabilities.
- `context_window` prefers an explicit maximum-context override over the catalog
  context length. `input_token_limit`, when known, is a separate input-only limit.
- `max_output_tokens` prefers the registry completion limit, falling back to its
  output-token limit. Nonpositive limits are omitted.
- Modalities are lowercase and deduplicated. Unknown modalities are preserved.
- `operations` is an explicit operation list, not the provider family or a modality.
  Known operation tokens: `chat`, `image-generation`, `embedding`, `speech-generation`,
  `transcription`, `video-generation`, `classification`. Omitted means unknown.
  A model may list multiple operations. No name-based classification is performed.
  Explicit empty lists serialize as `[]`, meaning no universally established
  compatible operation, not unknown. Known-empty input/output modality intersections
  are likewise retained as `[]` so clients cannot substitute incompatible defaults.
- Optional per-model `provenance` maps capability field names to allowlisted source,
  fetched_at, source_revision, and stale facts. `coverage` lists known/unknown fields
  and the number of candidate routes. Maintained catalogs and client templates are
  identified separately from provider-api and administrator evidence. Legacy unknown
  provenance remains unknown; synthetic runtime reasoning defaults are not exposed.
  `reasoning.can_disable` can be absent when disabling support is unknown.
- Source synchronization is opt-in and service-owned, not a plugin poller. See
  [source matrix and configuration](../../docs/model-source-sync-design.md). The
  plugin only projects the resulting registry; sparse inventory stays sparse.
- Pricing, tool-calling support, native search, and client wire compatibility are
  not guessed or advertised by this version.
- No credentials, config, override headers, internal canonical model IDs, auth
  records, or upstream route details are serialized. Responses use `no-store`.
- Query parameters and request bodies are unsupported (HTTP 400). A missing host
  callback, callback failure, or invalid catalog yields HTTP 503 without internal
  error details. Frontend credentials are stripped by the host before dispatch.

## Explicit operation metadata

Not every existing chat model has operation metadata yet; this change does not
bulk-label an entire provider as chat. Unknowns keep the legacy Pi fallback until
the catalog, model configuration, or plugin override supplies a declaration.

Registry catalogs may set `"operations": ["chat"]` on a model record; dynamic
provider plugins may supply `ModelInfo.Operations`. Configured models can declare
`operations: [chat]` alongside their `name`/`alias` in provider model lists. Explicit
configured operations take precedence over static catalog metadata. Existing
OpenAI-compatible `image: true` models default to `image-generation` when no
operation list is supplied. Known hardcoded media models
are annotated at their definition sites. A provider family such as `claude` or
`gemini` is not an operation. Missing information stays unknown.

Deployment-specific classification can also be configured entirely within this
optional plugin, keyed by exact **public** model ID:

```yaml
plugins:
  configs:
    model-catalog:
      enabled: true
      operations:
        private/new-chat: [chat]
        private/painter: [image-generation]
        private/multifunction: [chat, image-generation]
```

Plugin operation overrides take precedence over registry metadata, do not create
new models, and do not change execution routing. Lists must be nonempty and contain
unique known tokens. Only declare operations verified for that model/deployment.
They describe advertised model capabilities, not an authorization check or a promise
that every upstream route supports a requested endpoint. Operations do not add
embedding/classification endpoints or implementations where none exist.

## Capability overrides

Deployment-specific facts can be supplied for exact **public** model IDs when the
host registry and its opt-in source adapters do not establish them. This keeps
provider-specific data out of the host while preserving the catalog contract:
overrides never create models, never become authorization, and never guess from
model names.

```yaml
plugins:
  configs:
    model-catalog:
      enabled: true
      capabilities:
        deepseek/deepseek-flash:
          context_window: 1048576
          max_output_tokens: 393216
          input_modalities: [text, image]
          output_modalities: [text]
          reasoning:
            supported: true
            effort_levels: [low, high, max]
        deepseek/deepseek-v4-pro:
          context_window: 1048576
          max_output_tokens: 393216
          input_modalities: [text]
          output_modalities: [text]
          reasoning:
            supported: true
            effort_levels: [low, high, max]
```

`operations` remains the separate top-level exact-ID map. The `capabilities`
map accepts `context_window`, `max_output_tokens`, `input_token_limit`,
`input_modalities`, `output_modalities`, `supported_parameters`, and `reasoning`
with `supported`, `can_disable`, `effort_levels`, and `token_budget`
(`min`, `max`, `dynamic_allowed`). Numeric limits must be positive; list entries
must be unique and nonempty. An explicit empty `input_modalities` or
`output_modalities` declares a known-empty set; `supported_parameters` must be
nonempty because the response cannot represent a known-empty list, so omit it
to leave the host value. `reasoning.supported` is required, and effort lists
cannot be empty when set.

Reasoning is merged field by field: `supported` is always applied, while omitted
`can_disable`, `effort_levels`, or `token_budget` retain the host values.
`supported: false` clears the reasoning descriptor.

Overrides are keyed by exact public ID and applied after the host catalog is
read, so they win over host evidence. Each overridden field gains
`provenance.source: admin` and moves from `coverage.unknown_fields` to
`coverage.known_fields`. Omitted fields keep the host value, or remain unknown
when the host does not establish them. Reject malformed or unknown fields;
invalid replacement configuration leaves the last good override snapshot active.

Prefer the host's opt-in source synchronization when a provider exposes
authoritative metadata. Use these overrides for verified deployment facts that
the host does not source, and record where the values came from outside the
plugin when that provenance matters.

## Pi consumer

The companion [Pi discovery extension](pi-extension/README.md) fetches this endpoint
at startup/manual refresh, caches successful responses for offline use, and
translates known fields:

| Catalog field | Pi field |
| --- | --- |
| `display_name` | `name` |
| `capabilities.context_window` | `contextWindow` |
| `capabilities.max_output_tokens` | `maxTokens` |
| `capabilities.input_modalities` | `input` (only Pi-supported modalities) |
| `capabilities.reasoning.supported` | `reasoning` |
| `capabilities.reasoning.effort_levels` | supported entries in `thinkingLevelMap` |

Only advertise levels the transport supports. Budget ranges are not Pi effort
levels. Preserve local model overrides for request formatting (DeepSeek thinking,
chat-template arguments, and similar), pricing, and unknown limits. Absence of an
operation type means the consumer still needs explicit classification to avoid
presenting image-generation or embedding models as chat models. The companion
extension accepts explicit `chat` operations without a built-in catalog match,
provided usable limits are known. Older responses without operations still require
exact, unambiguous built-in chat IDs or explicit local definitions. An explicit
non-chat list excludes the model from Pi's chat picker, even if previously pinned.
Installing the server plugin alone does not install the Pi extension.

## Merge isolation

All HTTP behavior and C ABI transport live in this optional plugin directory. The
host addition is a narrow, read-only SDK DTO and catalog projection, an ABI method
constant, and one dispatcher case. No changes to server routes, built-in model list
handlers, translators, executors, or policy gates are required. The host callback
returns allowlisted JSON metadata and can also be reused by other trusted plugins.

## Validation

```bash
go test ./plugins/model-catalog
go test ./internal/pluginhost -run TestModelCatalog -count=1
go test ./sdk/pluginapi ./sdk/pluginabi
go build -buildmode=c-shared -o /tmp/model-catalog.so ./plugins/model-catalog
go build -o /tmp/cli-proxy-api ./cmd/server
```

The host integration test builds and loads the real shared library, registers its
native route, obtains metadata through the host callback, and checks response
framing and header secrecy. Existing host NativeAPI tests cover route collisions,
credential stripping, method dispatch, and plugin lifecycle isolation.
