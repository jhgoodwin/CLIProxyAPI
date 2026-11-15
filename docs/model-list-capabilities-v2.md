# Opt-in OpenAI model capability ingestion (prototype iteration 2)

## User path and boundaries

An administrator explicitly selects a wire schema for a configured compatible provider and enables `client.model-list-capabilities`. A normal authenticated `GET /v1/models` then adds only known `context_window`, `max_output_tokens`, `input_modalities`, `output_modalities`, `supported_parameters`, and `supported_reasoning_levels`. No nested capability envelope, null values, invented thinking, provider-name detection, or inference payload changes. Codex compact listing remains unchanged.

Source polling remains off unless `model-source-sync.sources` explicitly selects that provider. Existing worker, cache, transport, polling and lifecycle handle both new adapters. Generic `openai` and `nvidia` adapters remain inventory-only. `inventory: false` prevents adding undeclared IDs. Actual IDs, aliases/prefixes, administrator overrides, and conservative all-route intersections remain in force.

```yaml
client:
  model-list-capabilities: true
model-source-sync:
  sources:
    - provider: deepseek-official
      kind: deepseek
      inventory: false
    - provider: local-strata
      kind: local-strata
      inventory: false
openai-compatibility:
  - name: deepseek-official
    base-url: https://api.deepseek.com/v1
    api-key-entries:
      - api-key: REPLACE_WITH_YOUR_OWN_KEY
    models:
      - name: deepseek-flash
      - name: deepseek-v4-pro
  - name: local-strata
    base-url: http://YOUR_STRATA_HOST/v1
    api-key-entries:
      - api-key: REPLACE_WITH_YOUR_OWN_KEY
    models:
      - name: local-strata/qwen3.8-flash-next
```

`deepseek` reads exactly `context_window`, `max_output_tokens`, `input_modalities`, `output_modalities`, explicit `supported_parameters`, and `effort.supported_levels`. Neither `effort.default_level` nor `api_capabilities` establishes extra public facts. `local-strata` reads only `architecture.input_modalities`, `architecture.output_modalities`, and `meta.n_ctx`. Missing/null means unknown; explicit arrays preserve known-empty. Malformed known fields reject the entire snapshot. Effort allowlists use a discovery-only field because the existing reasoning structure requires a supported boolean; an empty allowlist must not assert thinking unsupported.

## Reuse existing administrator catalog data

No new supplemental database or configuration root. Existing `plugins.configs.model-catalog.capabilities` exact **public** ID overrides also enrich the six flat listing keys when all three gates are on:

```yaml
client:
  model-list-capabilities: true
plugins:
  enabled: true
  configs:
    model-catalog:
      enabled: true
      capabilities:
        cerebras/gpt-oss-120b:
          context_window: 65536
          max_output_tokens: 32768
          input_modalities: [text]
          output_modalities: [text]
```

Native plugin binary and `/v1/model-capabilities` roundtrip are not required for this projection. Shared strict parser and validators preserve plugin behavior; SDK gets only validated capability metadata, never raw plugin config/secrets. Overrides retain **administrator precedence**, including smaller hosted-route caps, after conservative route reduction. They do not create model inventory, establish account availability, or change request routing. Config removal/disable replaces the snapshot on reload. Invalid enabled catalog config applies no partial overrides and emits a generic safe warning per config publication. Global or instance plugin disable means no override projection. Listing flag off preserves legacy bytes regardless of enabled sources/overrides.

Existing Cerebras 65536/32768 values in the safe demo are administrator route caps, not claims of universal provider limits. Groq upstream `/models` HTTP403 does not block configured exact-ID administrator backfill. NVIDIA audio/video modality declarations do not assert this proxy executes every modality.

## Recommended administrator corrections (not applied to running config)

Merge these fields into existing exact-ID entries; do not replace unrelated fields. Groq [Qwen model docs](https://console.groq.com/docs/model/qwen/qwen3.8-27b.md) establish image input; [reasoning docs](https://console.groq.com/docs/reasoning.md) list `none,default,low,medium,high`. NVIDIA [omni API schema](https://docs.api.nvidia.com/nim/reference/nvidia-nemotron-3-nano-omni-30b-a3b-reasoning-infer.md) establishes text/image/video/audio inputs. Existing NVIDIA context 256000 remains an administrator claim, not a newly verified hosted limit. No numeric effort levels inferred for NVIDIA.

```yaml
plugins:
  configs:
    model-catalog:
      capabilities:
        groq/qwen/qwen3.8-27b:
          input_modalities: [text, image]
          reasoning:
            supported: true
            can_disable: true
            effort_levels: [none, default, low, medium, high]
        nvidia/nvidia/nemotron-3-nano-omni-30b-a3b-reasoning:
          input_modalities: [text, image, video, audio]
```

## Repeatable local smoke

Safe captured upstream fixtures live under `internal/modelsource/testdata/`. Corrected representative existing administrator overrides live under `internal/modelcatalogconfig/testdata/`. Isolated smoke uses local fake GET `/models` fixture server, temporary auth directories, ports 18327–18330, and public dummy auth only. Production localhost8317 server and its config remain untouched. No external credential copies required.

Developer startup (temporary smoke config defines loopback host, API key, providers and explicit sources):

```bash
HOME_JWT=' ' home_jwt=' ' PGSTORE_DSN=' ' pgstore_dsn=' ' \
GITSTORE_GIT_URL=' ' gitstore_git_url=' ' OBJECTSTORE_ENDPOINT=' ' \
objectstore_endpoint=' ' DEPLOY=' ' \
go run ./cmd/server --config /tmp/pf-capability-v2/on.yaml --no-browser --local-model
curl -H 'Authorization: Bearer pf-local-only-key' http://127.0.0.1:18328/v1/models
```

Expected captured source rows: Flash input text/image, Pro text only; both context1048576, output393216, efforts low/high/max, no supported_parameters. Strata text/image→text, context262144, no output limit/reasoning. Existing override rows demonstrate Cerebras65536 versus Groq131072 context, NVIDIA vision, and corrected Groq/NVIDIA fields above. Source-disabled control omits rich facts on the three source rows; listing-disabled control returns only legacy four keys for all ten rows.
