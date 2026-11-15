# Pi CPA discovery extension

For Pi coding agent 1.5.0 (`@earendil-works` packages). Uses existing Pi streaming
and canonical authentication; no custom inference implementation or server probes.
Requires the companion CPA `model-catalog` plugin for live metadata.

## Install

Copy `index.ts` and `catalog.mjs` into `~/.pi/agent/extensions/cpa-discovery/`.
No dependency installation, settings changes, or rewriting models.json required.
Restart Pi or use `/reload`. `/cpa-refresh` forces discovery and reports counts.
To uninstall, move that extension directory outside Pi's extensions directory.

## Behavior

- Reads the existing `providers.cpa` endpoint/API and configured model definitions
  from Pi's agent-directory models.json (honors `PI_CODING_AGENT_DIR`).
- Restores an endpoint-scoped cache before initial model selection. Refreshes at
  session start, then through Pi's provider refresh lifecycle. Fifteen-minute
  freshness prevents repeated fetches; `/cpa-refresh` bypasses freshness.
- `--offline`/`PI_OFFLINE` prevents startup fetches. Explicit manual refresh is a
  network action. Each catalog fetch has a five-second cancellation deadline,
  a 4 MiB response limit, and redirect rejection.
- Authentication is resolved with `ctx.modelRegistry.getProviderAuth('cpa')`.
  Existing key commands, environment interpolation, and stored keys remain Pi-owned.
  The extension does not directly read/write auth.json; normal Pi-managed OAuth
  refresh may update stored credentials. Secret values are never logged or cached.
  Auth base URL overrides
  must match the configured catalog base URL; unexpected overrides disable live
  discovery and discard cached-derived capabilities in favor of local definitions.
  Before auth resolution (including offline startup), cache scope can only be
  checked against the configured endpoint, not an unresolved auth override.
- Refresh failures retain the last-good cached metadata and local definitions.
  Startup UI displays a sanitized warning if discovery fails. Offline listing
  requires no working server. A cache write failure retains live in-memory metadata.
- Cache is atomically written with mode 0600 to
  `~/.pi/agent/cache/cpa-model-catalog.json`; only allowlisted metadata is saved.

## Refresh reporting and diagnostics

CPA remains the only network catalog; no provider inventory requests are made.
`/cpa-refresh` reports fetched inventory rows, available projected chat models
(explicit CPA chat operation versus legacy exact-definition fallback), classifiers,
added/metadata-changed/unchanged projected publications, retained local-only entries,
and disjoint skip counts: unknown operation, incomplete limits, non-chat operation,
unsupported classifier protocol, and unsupported modality. These are not final Pi
registry counts. A stable count can still include metadata changes. The initial
local/cache publication establishes the comparison baseline; each successful
provider refresh advances it. Failed fetches do not advance it. Pi's final
`modelOverrides` layer is intentionally outside this comparison.

`/cpa-model-info <exact public ID>` displays sanitized structured diagnostics for
available, skipped, or retained entries. IDs are case-sensitive; no suffix stripping,
canonical/private ID lookup or fuzzy matching occurs. Diagnostics expose catalog
source (`live catalog`, `cached catalog`, or local definitions), fetched timestamp,
operation evidence, skip/change status, descriptive field origins, local/built-in
fallbacks, and allowlisted CPA field provenance when provided. Provenance accepts
only known source categories, valid fetch timestamps and stale flags; arbitrary
revision strings/unknown fields are not stored. No URLs, headers, credentials or raw
provider responses are displayed. Retained local-only models explicitly say
`unverified-local-only` and `absentFromInventory: true`; they are not counted as
currently available inventory. Explicit chat operations do not verify fields that
remain unknown: reasoning fallback may be `false` for Pi's runtime schema while
its evidence stays `unknown`, never verified false. Missing disable evidence does
not enable the `off` effort mapping. Pricing is local, a built-in estimate, or
unpriced—not verified CPA billing.

## Metadata and overrides

Existing models are retained even if absent from the live catalog, avoiding loss
of explicitly configured aliases or a selected default model. Known fresh context,
output limits, modalities, and reasoning flags replace those older descriptive
values. A known input-only limit conservatively caps the usable context window.
Unknown metadata falls back to the existing definition.

Local names, pricing, API/baseUrl/header overrides, compatibility settings, and
explicit thinkingLevelMap values are retained. Provider compatibility settings
also apply to every extension model. `providers.cpa.modelOverrides` remains Pi's
final override layer: use it to deliberately pin contextWindow/maxTokens or other
metadata above discovery. The extension never rewrites your model file.

Models advertising `capabilities.operations: ["chat"]` are accepted without a
built-in Pi catalog match, including new/private IDs. Multiple operations may be
listed; `chat` must be among them. New IDs still need known positive context/output
limits from CPA (or an existing definition); this extension does not invent limits.
Unknown pricing is represented as zero/unpriced, not a claim of free service.

An explicit operation list without `chat` excludes the model even if locally pinned
or present in Pi's chat catalog. Empty/future-only lists also exclude it. Non-text
output-only models stay out of the chat picker. Images as input do not imply image
generation. Operation metadata survives caching and offline startup.

For older server responses that omit operations, exact unambiguous built-in chat
matches or explicit local definitions remain accepted. Unknown/ambiguous IDs are
skipped rather than guessed from names. Prefix aliases with no operation metadata
and no Pi match still need a local definition.
New models inherit the configured CPA API/compatibility, not built-in upstream
URLs, auth headers, sampling parameters, or provider-specific thinking formats.
Built-in pricing is only an estimate, not CPA billing.

When known effort levels are available, supported Pi levels map directly, others
are disabled (`null`); `off` maps to `none` only when disabling is supported.
Local explicit maps win, including DeepSeek/Strata-specific settings. Numeric
reasoning budgets are never converted into effort levels. Transport formatting
remains controlled by local compatibility settings, not inferred from names.

## Jev classifiers and images

Jev is a typed System One classifier, **not a chat model**. When CPA advertises
`operations: [classification]` for `jev-latest`, the extension registers it as a Pi
`classifier` using Pi's native `typesafe-system-one` adapter. It does not appear in
`/model` or become the coding/conversation model. Other classifier IDs need an
explicit compatible classifier definition; the operation alone does not identify
the wire protocol. No classification protocol is guessed from arbitrary names.

Pi's native adapter sends PNG/JPEG images as referenced `assets` and adds the
required `TypeSafe-Danger-Zone-Images: true` header. Current TypeSafe docs label
image support experimental. The server TypeSafe plugin must preserve this header
and JSON assets; server binary/plugin updates are separate deployment steps.

Extensions call `ctx.modelRegistry.classify()`; Pi codemode uses:

```javascript
const jev = await models.getModelOfType('classifier', 'cpa', 'jev-latest');
const result = await models.classify(jev, {
  state: 'Assess the attached picture.',
  images: [{ type: 'image', mimeType: 'image/png', data: pngBase64 }],
  questions: { is_red: { type: 'bool', instructions: 'Is the object red?' } }
});
```

Pi calls the yes/no primitive `bool` and maps it to TypeSafe's wire-level `noul`.
Choice and score are also available. This adapter does not establish support for
Box questions or multipart uploads; use the native CPA System One JSON endpoint
for TypeSafe-specific primitives not exposed by Pi. Pi's classifier result is typed
answers, not generated assistant text. Codemode must be enabled to expose this
capability to the coding model; this extension does not change your tool settings.

References: https://docs.typesafe.ai/models.md and https://docs.typesafe.ai/images.md.

The server exposes a global catalog, not tenant-scoped authorization. The extension
is a discovery convenience, not a permission boundary. Required quota policy may
block the server endpoint. Without the server plugin, local models remain usable
and `/cpa-refresh` reports discovery unavailable.

## Tests

```bash
node --test plugins/model-catalog/pi-extension/catalog.test.mjs
PI_BIN=/path/to/pi node --test plugins/model-catalog/pi-extension/*.test.mjs
```

The optional integration test launches real Pi against a temporary local catalog
server and private agent directory. It verifies auth, startup metadata, preserved
compatibility/pricing, final modelOverrides, offline cache, and HTTP failure
fallback, plus exact-public-ID diagnostic command output with credentials/endpoints
excluded and pre-modelOverrides metadata preserved. The Jev integration exercises
Pi's actual TypeSafe classifier/image adapter against a fake local endpoint. No
real upstream inference calls or user configuration writes occur.
