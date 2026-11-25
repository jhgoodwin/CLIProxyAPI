# Upstream merge: extension boundary plan

Assessment from merging upstream `a5e8f69e` (2026-11-18) into fork `fdc9fd70`, with common ancestor `911f49cb`. Upstream contributes 564 commits; 56 paths required conflict resolution. This is a refactor plan, not a claim that extraction has been implemented.

## Goal

Run stock CLIProxyAPI unchanged when tenant-policy is absent. Add tenant behavior when the extension is enabled. Reject covered traffic when an operator explicitly requires the extension and it cannot enforce policy. The host should not know the tenant-policy plugin name or own its permission, pricing, or ledger rules.

Offer upstream small, generic host contracts first. Upstream can accept those contracts without bundling tenant-policy. Keep fork-specific behavior behind them and remove fork host edits only once equivalent coverage passes. Judge merge cost by the remaining changes to shared upstream paths, not by the number of features moved.

## First deliverables: tenant-policy

1. **Mode acceptance.** Verify that a stock request reaches its provider without tenant-policy, an authorized request reaches its provider when tenant-policy is active, and a request cannot reach its provider when the configured required policy is unavailable. Use synthetic configuration and a recording executor. In the unavailable case, reuse the stock key that worked in the first case. Assert zero upstream dispatch to prove there was no fallback; a rejection status alone is not enough.
2. **Required-policy contract.** Compare the fork and pinned upstream source. Propose the smallest missing generic guarantee that the mode acceptance demonstrates. Keep ordinary behavior unchanged unless an operator opts in. Include regression coverage that optional request rewrites and raw patchers cannot bypass an explicitly required policy. Keep activation and request enforcement distinct from the accounting proposal.
3. **Identity and accounting contract.** Pin what must survive credential selection, retries, stream completion, and error cloning: trusted principal, provider and pool attribution, and attempt correlation. Verify the required synchronous accounting path separately from optional queued usage delivery. Propose only guarantees that upstream does not already supply.

Run the [HTTP mode acceptance prototype](../internal/api/server_tenant_policy_acceptance_test.go) with `go test -count=1 -v -run '^TestTenantPolicyHTTPAcceptancePrototype$' ./internal/api`. It substitutes the plugin callbacks and upstream executor, not the HTTP or plugin host. It does not exercise native loading or accounting.

The first gap at upstream `a5e8f69e` is required frontend authentication that survives plugin unavailability. Upstream can select an exclusive frontend authenticator from active plugins, but has no per-instance `required` setting to retain that intent when the plugin is absent. Start with config-owned activation and denial without fallback. Request interception, accounting, and route-specific coverage remain separate gates; this first change alone is not sufficient to run tenant-policy on stock upstream.

See the [required frontend authentication proposal](upstream-required-frontend-auth.md) for the configuration, reload contract, and route boundaries. Acceptance for that first upstream change:

- With no configured requirement, leave stock authentication and existing optional plugin selection unchanged.
- With a configured requirement and a healthy frontend authenticator, use that authenticator for covered requests.
- If the required authenticator is unavailable at startup or becomes unavailable after reload, deny covered requests without consulting stock or optional fallback authenticators. Assert zero upstream dispatch with a stock key known to work in the first case. The prototype covers startup; add the reload case to the upstream change.

The fork is not yet at the target boundary: `identityOnlyPolicy` checks the literal plugin ID `tenant-policy` and decodes its `mode`. Keep that branch out of the first upstream proposal. Treat endpoint eligibility and delegated identity as later contract questions, not as reasons to move tenant configuration rules into the host.

## Optional extraction candidates

These are outside the tenant-policy critical path unless deployment needs them or a recurring merge conflict justifies the move.

| Candidate | Supported upstream mechanism | Gate before removing fork code |
| --- | --- | --- |
| `/v1/quota` | `WithRouterConfigurator` and `WithMiddleware` for embedded services | Supply a host-authenticated route group without replacing caller callbacks. Preserve masked responses and avoid duplicate registration. |
| Files executor attachment | `Builder.WithExecutorWrapper` for registration; `WithPluginInterceptorHost` for caller-owned interception | Prove caller wrapper and built-in decoration coexist through API-key scoping and plugin refresh adaptation. Keep selected-auth dispatch, validate credential replacement/reload/fallback, and preserve count, compact, HTTP streaming, and WebSocket behavior. |
| Files routes | Router composition for an embedded service; `NativeAPI` is fork-only and exact-path | Keep parameterized routes separate from native plugin routes. Preserve shared-store startup/reload/stop, trusted auth, request limits, logging suppression, and native 404 behavior. |
| Provider model fetch and enrichment | `StaticModels`, static multi-provider `Registrations`, and per-auth `ModelsForAuth` with host HTTP callbacks | Move one provider's fetch/parse first. `ModelsForAuth` is a complete per-auth catalog, not an enrichment patch. Keep publication fences, credential exclusions, alias-pool intersections, and public capability/provenance projection host-side; distinguish unknown from authoritative empty. |
| Codex fast aliases | Request interceptors and model registration provide partial seams | Normalize alias and tier defaults before final user payload rules. Preserve requested alias matching. Steering runs its own rules but must not inherit create-time `model` or `service_tier`; verify count before tokenization. |
| Files translator override | Request translators and normalizers provide partial seams | Require an around-converter hook for registry dispatch and direct compatibility calls. Preserve context, errors, tool-result correlation, and PDF/image relay. Keep final ownership validation; never leak markers or sentinels. |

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

## Merge baseline and rollout

- Merge landed at `483b93f7`. Tests and server build passed on `5e4bd5f7`. Focused race tests did not run: the installed Go 1.26.10 toolchain lacked `runtime/race`.
- Review each host proposal independently. Require both stock and explicitly required configurations to pass before removing a fork equivalent. Keep separate changes for optional extractions; do not bundle them with policy enforcement.
