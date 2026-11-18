# Upstream merge: extension boundary plan

Assessment from merging upstream `a5e8f69e` (2026-11-18) into fork `fdc9fd70`, with common ancestor `911f49cb`. Upstream contributes 564 commits; 56 paths required conflict resolution. This is a refactor plan, not a claim that extraction has been implemented.

## Recommendation

Move provider-specific behavior and route composition out of shared code first. Keep fail-closed enforcement, trusted identity, selected-credential ownership, privacy, and final request validation inside small, explicit host contracts until upstream offers equivalent guarantees. Do not replace those contracts with optional request interceptors merely to reduce a diff.

## Priority targets

| Priority | Fork responsibility / merge hotspot | Supported upstream mechanism | Remaining contract / acceptance test |
| --- | --- | --- | --- |
| 1 | Files methods attached to built-in executors and shared selected-auth dispatch | `Builder.WithExecutorWrapper`, retained across runtime config apply; `WithPluginInterceptorHost` for caller-owned interception | Move provider attachment to wrapper composition rather than adding methods to built-in executor types. Existing fork decorators already isolate much of the behavior; wrapper installation alone cannot replace selected-auth dispatch. Keep that contract until upstream supports it. Test initial registration, credential replacement, config reload, fallback, count, compact, HTTP streaming, and WebSocket duplex. |
| 2 | Provider model fetch/enrich logic in service config/auth/model registration | `ModelProvider.StaticModels`, `ModelsForAuth`, multi-provider `Registrations`, host HTTP callbacks, credential-bound model registration | Move provider fetchers into model plugins. Preserve generation/cancellation fencing, credential exclusions, conservative alias-pool intersections, and distinction between unknown and explicit empty metadata. Public capability/provenance projection is fork-specific, not supplied by these hooks. |
| 3 | `/v1/quota` and Files route registration in central API routes | `WithRouterConfigurator` and `WithMiddleware` for an embedded service | Move route wiring to a composition layer. `NativeAPI` is currently a **fork extension**, not an upstream hook. Files additionally needs shared-store startup/reload/stop ownership and authenticated handler injection. Test authentication, native 404 behavior, body limits, logging suppression, and shutdown cleanup. |
| 4 | `-fast` model aliases and tier injection across Codex request paths | Request interceptors and model registration provide partial seams | Introduce one pre-payload-finalization normalizer covering HTTP, stream, compact, count, WebSocket create, and steering. Preserve requested alias for payload rule matching; user rules must retain final authority. Ordinary HTTP-only interception is insufficient. |
| 5 | Files translator override wrapping built-in converters | Request translators/normalizers and protocol extensions | Need composable chaining that also covers direct compatibility converter calls. Test tool-result correlation, PDF/image relay, selected-auth ownership, and no marker/sentinel leakage. Avoid copying entire built-in translators. |

## Contracts that should stay explicit

- **Required policy:** upstream optional interceptors, raw body patchers, scheduler hooks, lifecycle notifications, and queued usage handlers are useful extension points. They do not replace fork-required activation guards or synchronous fail-closed accounting. Required policy must still execute after optional patchers.
- **Identity and accounting correlation:** trusted principal snapshots, provider/pool snapshots, and fork attempt IDs must survive new upstream attempt creation and error clone paths. Upstream selection IDs help correlate usage but are not automatically equivalent to these trust contracts.
- **Files security:** ordinary interceptors lack selected credential secret/upload capability, a trusted post-payload read-only validation phase, and transport wrapping with preserved WebSocket semantics. Keep these narrow contracts until equivalent upstream hooks exist.
- **Privacy:** route eligibility, authentication, late body capture suppression, upstream diagnostics, and usage sinks must share a supported per-request privacy signal. A logger factory alone cannot suppress content discovered only after file resolution.

## Integration examples that motivated this plan

1. Upstream moved logging ahead of embedder middleware to capture panics; native authentication must still follow embedder-derived credentials. The merge separates route eligibility from authenticated body capture and adds `TestNativeLoggingWaitsForAuthenticationAfterLoggingSetup`.
2. Upstream added zstd request compression. Final Files validation now decodes a replay copy while leaving transmitted body and headers unchanged; `TestFileInferenceTransportValidatesCompressedFinalPayload` checks owned/unowned references and transport framing.
3. Upstream error cloning would lose fork-private diagnostics keyed to error identity; clone paths must rebind private diagnostic state.
4. Upstream raw byte-range patchers introduce an optimization path; required policy still runs rather than being skipped when optional patchers succeed.
5. Built-in catalog refresh conflicts were data churn, not fork behavior. Latest upstream catalogs supersede the fork refresh; neither catalog had a fork-only model ID. Keep custom metadata in overlays/model plugins instead of snapshot edits.

## Execution order

1. Complete and validate this semantic merge without a broad architectural rewrite.
2. Extract wrapper installation and route composition in separate commits, using existing upstream hooks and equivalent regression coverage.
3. Extract provider model fetchers into plugins while retaining host publication fences.
4. Propose small upstream contracts for selected-auth decorators, final read-only validation, composable translators, and per-request privacy.
5. Only then remove redundant fork host edits. Measure success by reduced changes to shared upstream paths without weakening the above tests.
