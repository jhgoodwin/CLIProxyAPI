# Source-aware model inventory and capability synchronization

Status: implementation, independent review, tests, final-image canary and user-approved supervised production deployment completed. Source research began 2026-11-07; deployment evidence is recorded below. Capabilities unavailable from authoritative sources remain unknown.

## Accuracy contract

Availability, canonical capabilities, executable CPA operations, and administrator overrides are separate facts. IDs and provider families do not prove chat, vision, context size, output limits, or reasoning effort. Unknown remains absent. A client must not mistake retained local configuration for verified current availability.

Precedence: explicit administrator field override > verified route/account metadata > verified canonical metadata for an exact source identity > explicitly identified maintained catalog > unknown. Runtime compatibility defaults are not source evidence and must not be advertised as verified.

## Existing boundaries inspected

- `internal/registry/catalog_sources.go` already owns general, Devin, and Codex template polling, lifetime cancellation and generation-fenced publication. Default cadence is three hours. Its remote URLs are maintained CPA catalogs, not provider account inventory. It has size limits but no disk last-good cache, conditional requests, or exponential failure backoff.
- `internal/registry/devin_models.go` normalizes variants: lowercases IDs, recognizes effort suffixes, maximizes limits, unions modalities, and inserts defaults. This is existing request behavior, not sufficient evidence for conservative discovery. Preserve transport behavior while retaining separate raw evidence for discovery.
- `internal/registry/codex_client_models.go` stores rich client templates separately from registered inventory. Template catalog membership is not account entitlement or universal OpenAI API support.
- `sdk/cliproxy/service_models.go` builds OpenAI-compatible registrations solely from configured models, inserting synthetic low/medium/high reasoning. Generic configured models inherit thinking/native metadata/operations but lose static limits and modalities. Aliases/prefixes must retain source identity internally, never expose private canonical routing IDs.
- `internal/registry/model_registry.go` retains individual client model records, but discovery currently returns a selected record. Use those individual records for conservative projection; selected-record metadata must not silently promise a union across routes.
- `internal/pluginhost/model_catalog.go` explicitly projects allowlisted discovery DTOs. Keep standard `/v1/models` unchanged.
- Pi discovery already consumes CPA, retains local-only entries and uses final Pi modelOverrides. Its notification counts final models, not metadata changes; skipped reasons and field origins are absent.

## Official source evidence collected so far

### OpenRouter

Official schema: https://openrouter.ai/docs/api/api-reference/models/list-all-models-and-their-properties.md

- `/api/v1/models?output_modalities=all` avoids the default text-output-only filter.
- Exact `id`, `endpoints`, architecture input/output modalities, context length, supported parameters and pricing are structured facts.
- `endpoints` explicitly identifies served request paths; do not classify text output or an ID as chat.
- Optional `reasoning.mandatory` establishes disable behavior; `supported_efforts` provides actual efforts. Missing descriptor is unknown, not false. `supports_max_tokens` alone does not establish numeric bounds.
- `top_provider.max_completion_tokens` and context are facts about the top provider, not a guaranteed lower bound for all possible routes. Account availability and endpoint constraints require separate treatment.
- Pricing is USD per token and may have conditional overrides. Do not replace local CPA billing with a claim of free or universal pricing.

### Anthropic

Official schema: https://platform.claude.com/docs/en/api/models/list.md

- Authenticated `/v1/models` is paginated (`has_more`, `last_id`); request all pages before publication.
- Current schema includes `max_input_tokens`, `max_tokens`, `capabilities.image_input`, `thinking.supported`, individual supported thinking types, and individually supported effort levels.
- Disabled thinking support and adaptive/enabled thinking types are separate facts. Enabled budget support is not numeric budget bounds. Effort is independent of whether extended thinking is on.
- `lifecycle` is authoritative for retirement. A past scheduled retirement timestamp does not itself mean retired. Default list excludes retired and includes deprecated; deprecated may be closed to new adopters.
- Facts apply to this Anthropic API account/route, not a similarly named model served by Devin or another gateway.

### OpenAI API

Official schema: https://developers.openai.com/api/reference/resources/models/methods/list.md

- Authenticated `/v1/models` establishes currently available IDs plus owner/creation/shutdown metadata only. It does not establish operations, limits, modalities, or reasoning controls.
- Model documentation or another exact-identity authoritative catalog is needed for capabilities. Codex templates cannot silently fill OpenAI API facts.

### NVIDIA NIM

- Live official `https://integrate.api.nvidia.com/v1/models` returns only id/object/created/owned_by. It proves inventory, not chat, limits, vision or reasoning.
- Exact endpoint reference cards can prove additional fields: https://docs.api.nvidia.com/nim/reference/openai-gpt-oss-20b-infer.md documents chat, max_tokens <=4096, effort low/medium/high; https://docs.api.nvidia.com/nim/reference/nvidia-nemotron-3-super-120b-a12b-infer.md documents chat, max_tokens <=32768, effort none/low/high and reasoning_budget -1..32768. Model-card maximum context is not necessarily a hosted-endpoint limit. Do not bulk scrape guessed URLs or derive capabilities from slugs. A versioned exact-ID evidence supplement can fill documented fields; fields without hosted-route evidence remain unknown.

### Devin and Codex

Existing updaters read maintained CPA mirror catalogs. Reuse their raw snapshots and revisions rather than duplicate polling. Devin normalization is not authoritative evidence: preserve an exact raw-evidence projection separately from normalized runtime metadata. Codex template JSON is already retained in full; consume that snapshot for exact matching within the Codex channel only, never as OpenAI API entitlement. Existing defaulting of unknown Codex plans to Pro is a legacy routing assumption, not verified account availability. Official hosted Devin docs establish its picker/team allowlists, but no stable public machine-readable hosted capability/entitlement API was verified: https://docs.devin.ai/cli/models.md and https://docs.devin.ai/cli/enterprise/team-settings.md . The federal airgap administrator-authored model file is a different product/scope: https://docs.devin.ai/federal/air-gapped/models-file.md . Do not misapply it as hosted inventory. Codex's official native catalog contract and client fetch implementation are https://raw.githubusercontent.com/openai/codex/main/codex-rs/protocol/src/openai_models.rs and https://raw.githubusercontent.com/openai/codex/main/codex-rs/codex-api/src/endpoint/models.rs . The native authenticated endpoint supports client-version and ETag semantics distinct from the public OpenAI API; wiring actual OAuth account entitlement is not implemented by consuming the maintained template snapshot. Moving source references should be pinned to versions/revisions before treating them as reproducible documentation evidence.

### OpenRouter account and endpoint scope

- Authenticated `/api/v1/models/user?output_modalities=all` filters by provider preferences, privacy, guardrails and region: https://openrouter.ai/docs/api/api-reference/models/list-models-filtered-by-user-provider-preferences-privacy-settings-and-guardrails.md . It is not an execution/credit guarantee.
- `/models/{author}/{slug}/endpoints` exposes provider-specific context_length, max_prompt_tokens, max_completion_tokens, pricing, status and parameters: https://openrouter.ai/docs/api/api-reference/endpoints/list-all-endpoints-for-a-model.md . These endpoint objects differ from the model row's endpoint-path strings. Route maxima must not become universal guarantees. Conservative limits require all eligible endpoint records or explicit administrator constraints.
- `supported_efforts: null` explicitly permits all gateway efforts; omission is unknown. No universal polling rate, ETag or 304 support was established; send validators opportunistically and respect actual response headers.

## Concrete adapter decisions

Implement an isolated `internal/modelsource` package with provider-specific decoding and shared safe polling/cache machinery. Initial wire adapters: OpenRouter rich catalog, Anthropic rich paginated inventory, OpenAI ID-only inventory and NVIDIA ID-only inventory. Devin/Codex reuse maintained raw snapshots; label them maintained-catalog/client-template rather than provider-api. Compatible-route synchronization is explicit opt-in, scoped per credential/configuration, with exact canonical identity before public aliasing. No inference endpoint is added. NVIDIA sparse metadata intentionally will not automatically create chat-picker entries without exact evidence and sufficient verified limits. OpenAI IDs likewise remain unknown without evidence supplements. Coverage must make these limitations visible rather than claim full automation of unknowable fields.

## Intended implementation structure

1. Isolated provider catalog package with explicit adapters, typed validated snapshots and exact source identity mapping. Generic ID-only adapters populate availability only. Provider-specific structured fields populate capabilities only when present.
2. Service-owned opt-in account/route synchronization, using existing auth/config resolution and execution transport rather than exporting secrets into plugin discovery. No provider-name heuristics. Explicit adapter selection/configuration for compatible routes; keep custom mirrors distinct from official sources.
3. Bounded workers and response/page sizes, service-lifetime cancellation, conditional GET when supported, Retry-After/backoff, atomic private last-good cache and publication. Successful empty lists are valid snapshots; failed/malformed/partial fetches retain last-good. Do not introduce inference deadlines contrary to repository policy.
4. Enrich registrations before aliases and prefixes. Preserve explicit overrides field-by-field and ensure dynamic registrations are actually executable without adding new inference endpoints. Reuse existing maintained catalog updater rather than starting another Devin/Codex template poller.
5. Discovery-only conservative all-route projection: limits use the minimum known value only if every candidate route establishes the field; operations/modalities/efforts use intersections, unknown on any route prevents an unconditional claim. Reasoning descriptor supports known false separately from unknown. Expose safe field provenance and coverage, no credential identity, private headers, canonical route IDs or upstream URLs.
6. Pi uses discovery only. Report fetched count, available chat/classifier counts, added/changed/unchanged relative to last successful publication, retained-local-only count, disjoint skipped reasons, live/cache timestamp, and inspectable exact-public-ID diagnostics. Preserve compatibility, local pricing, explicit thinking maps and final modelOverrides.

## Opt-in configuration

The proposed configuration is disabled unless a source is explicitly selected. Examples use existing configured provider names, not inferred URL/name detection:

```yaml
model-source-sync:
  sources:
    - provider: OpenRouter  # exact existing openai-compatibility name
      kind: openrouter
      inventory: true
    - provider: NVIDIA
      kind: nvidia
      inventory: true
    - provider: OpenAI
      kind: openai
      inventory: true
    - provider: claude     # native Claude API-key route only
      kind: anthropic
      inventory: true
```

`inventory: false` enriches configured exact identities while validating presence against the source. `true` additionally registers discovered IDs through the existing executor; it does not add upstream operation support. Sparse NIM/OpenAI IDs remain unclassified and do not automatically enter Pi. Anthropic applies only to native API-key routes; Codex/Devin mirror evidence reuses existing updaters and requires no new opt-in poller.

Snapshots are private under the configured auth directory's `model-source-cache`, scoped by a hash of adapter/endpoint/headers/proxy identity, not a raw credential filename. Failure preserves last-good and marks stale; startup disk snapshots are explicitly stale until revalidated. Successful empty inventory removes disappeared registrations. Missing members of still-configured alias pools remain unknown evidence because execution can still select those targets; this is conservative metadata, not a claim of successful inference. Retired Anthropic models are not advertised. No time-based guessing of retirement.

OpenRouter endpoint enrichment uses a conservative superset of all returned endpoint records. Requests are serial per source, globally limited to two source refreshes; inventory has a 32-page/8 MiB bound and endpoint evidence a separate 1,000-model/8 MiB bound. Conditional inventory revalidation does not skip endpoint metadata refresh. HTTP failures retain the entire prior snapshot, never publish a partially enriched inventory. No catalog-specific hard network deadline is introduced, consistent with the current repository timeout policy; a stalled connection can occupy one bounded worker until lifecycle cancellation. This is an explicit operational limitation.

## Validation and deployment gates

Baseline before new changes:

- Registry, service, model-catalog plugin, plugin SDK and modelconfig package tests passed.
- Pluginhost suite failed at existing `TestTenantPolicyNativeIdentityRegistrationAndAttribution`: fixture writes a legacy JSON ledger, current tenant-policy plugin rejects it and requires SQLite. Do not migrate or replace the live policy binary to fix a test fixture.
- Pi: 12 unit tests passed; 2 installed-Pi integration tests skipped without PI_BIN.
- Running container image re-inspected: `sha256:fcc277fafc3a885f6d2aa20829edb1e47d748ae52f96a18c65121bd40577841b`, running. No restart performed.

Current validation:

- Focused Go packages passed: source decoders, catalog synchronization, registry, config (including startup/v8/save/migration/builder), service, auth manager, plugin SDK, model-catalog plugin, and host discovery/native shared-library tests.
- Race tests passed for source decoders, synchronization, registry, service source lifecycle and auth source ownership. Server build succeeded to a temporary output.
- Pi: 20 tests passed including both installed-Pi isolated integrations (startup/cache/failure/final overrides and Jev typed/image adapter).
- Fresh independent Astra high review completed after iterative fixes; final scoped review found no additional blocker. Findings resolved included stale credential worker replacement, config/backoff preservation, startup validation, transport endpoint intersection, same-client alias pooling, negative operation/modality evidence, and incompatible pinned fallback.
- Full repository `go test ./...` now passes after test-only baseline fixture repairs. The native-policy test migrates its disposable seed to SQLite and retains real native/CLI/attribution/security assertions; the interruption test awaits observed cancellation and passed 100 reruns. Astra independently reviewed both repairs without waived assertions.
- Final candidate image built as `cliproxyapi-personal:source-sync-canary-20261108`, final corrected image ID `sha256:d2a5da0e0882ce41812c8e3d8094f3b78a8158dbfce5179d6ede9c4cc3306171`. Isolated canary on localhost 18317 uses copied auth, separate media/cache/logs and consistent private 0600 SQLite backup. Tenant-policy and TypeSafe binary hashes match the live image exactly.
- Canary passed authenticated discovery, unauthorized discovery rejection, normal/streaming gpt-6.1-sol inference ending in DONE, and actual Jev PNG inference (0.99 red judgment). SQLite integrity check passed, schema version 2 unchanged. NVIDIA account inventory snapshots persisted 0600. After the exact-alias correction, OpenRouter full endpoint enrichment published 670 entries; NVIDIA inventory published 84 entries with unknown capability fields as expected. Final canary discovery: 814 total, 671 known operation fields, 378 explicit chat entries, 591 contexts, 381 output limits, 710 input-modality fields, 356 reasoning descriptors. Source/provider-api provenance appears on 670 entries. Policy ledger has zero unsettled attempts; integrity/schema remain valid.
- User-approved supervised production deployment succeeded. Final production image: `sha256:d2a5da0e0882ce41812c8e3d8094f3b78a8158dbfce5179d6ede9c4cc3306171`; tag `cliproxyapi-personal:source-sync-20261109`. OpenRouter/NVIDIA sync enabled, Pi extension installed. Independent supervisor verified production normal/streaming inference, auth rejection, Jev PNG, and source publication (814 entries / 670 provider-api / 378 explicit chat). Production SQLite integrity/schema 2/zero unsettled checks passed.
- Deployment backups, supervisor logs, success status and the previous image are retained in operator-controlled storage. Rollback recovery steps are independently attempted and fault-tested; status or credential-resolution failures cannot prevent old-image recreation.

Before a subsequent deployment, rebuild and revalidate any source corrections, verify source coverage and ledger settlement, and reinspect the current deployment and configuration. Any cutover requires a detached automatic rollback supervisor.

Canary integration finding: the OpenRouter endpoint API can return a different `data.id` for an inventory alias, e.g. a preview alias resolving to a different model row. This is not a verified canonical identity relationship. The adapter must not attach that returned target's limits to the alias. Such rows retain inventory and model-level explicit facts, but route-bound context/input/output/parameter fields stay unknown. An identity mismatch is not a network failure and must not prevent all other exact rows from synchronizing. HTTP failures or malformed endpoint payloads still retain the whole last-good snapshot.
