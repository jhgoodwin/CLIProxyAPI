import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { getAgentDir, type ExtensionAPI, type ExtensionContext, type ProviderModelConfig } from '@earendil-works/pi-coding-agent';
import { getBuiltinProviders, getBuiltinModels, getAllBuiltinModels, builtinProviders } from '@earendil-works/pi-ai/providers/all';
import { catalogEndpoint, fetchCatalog, loadCache, projectModels, saveCache, mergeCompat } from './catalog.mjs';

// No custom streaming: all inference stays on Pi's configured API implementation.
export default async function cpaDiscovery(pi: ExtensionAPI) {
  const agentDir = getAgentDir();
  const modelsPath = join(agentDir, 'models.json');
  const cachePath = join(agentDir, 'cache', 'cpa-model-catalog.json');
  const builtinModels = getBuiltinProviders().flatMap(id => getBuiltinModels(id));
  const typesafe = builtinProviders().find(provider => provider.id === 'typesafe');
  if (!typesafe?.classify) throw new Error('Pi requires native TypeSafe classifier support');
  const builtinClassifiers = getAllBuiltinModels('typesafe').filter(model => model.type === 'classifier');
  let registry: ExtensionContext['modelRegistry'] | undefined;
  let snapshot: Awaited<ReturnType<typeof loadCache>>;
  let source = 'local definitions';
  let report: ReturnType<typeof projectModels> | undefined;
  let previousModels: ProviderModelConfig[] = [];
  let localFields: Record<string, string[]> = {};
  let cacheWarning = false;
  let inFlight: Promise<ProviderModelConfig[]> | undefined;

  async function configuration() {
    const parsed = JSON.parse(await readFile(modelsPath, 'utf8'));
    const provider = parsed.providers?.cpa;
    if (!provider || typeof provider.baseUrl !== 'string' || !provider.api) throw new Error('CPA provider requires baseUrl and api in models.json');
    localFields = Object.fromEntries((provider.models ?? []).map((model: ProviderModelConfig) => [model.id, Object.keys(model)]));
    const models = (provider.models ?? []).map((model: ProviderModelConfig) => ({
      name: model.id, reasoning: false, input: ['text'], contextWindow: 128000, maxTokens: 16384,
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 }, ...model,
      compat: mergeCompat(provider.compat, model.compat),
    }));
    return { provider, models, endpoint: catalogEndpoint(provider.baseUrl) };
  }

  const initial = await configuration();
  snapshot = await loadCache(cachePath, initial.endpoint);
  let snapshotEndpoint = initial.endpoint;
  function projected(catalog: any, local: ProviderModelConfig[], provider: any) {
    const result = projectModels(catalog ?? { data: [] }, local, builtinModels, builtinClassifiers, { previousModels, source, fetchedAt: snapshot?.fetchedAt, localFields });
    report = result;
    return result.models.map((model: ProviderModelConfig) => ({ ...model, api: model.api ?? provider.api, baseUrl: model.baseUrl ?? provider.baseUrl, compat: mergeCompat(provider.compat, model.compat) })) as ProviderModelConfig[];
  }
  if (snapshot) source = 'cached catalog';
  const initialModels = projected(snapshot?.catalog, initial.models, initial.provider);
  previousModels = report!.models;

  async function refresh(context: any): Promise<ProviderModelConfig[]> {
    const config = await configuration();
    if (snapshotEndpoint !== config.endpoint) {
      snapshot = await loadCache(cachePath, config.endpoint);
      snapshotEndpoint = config.endpoint;
      source = snapshot ? 'cached catalog' : 'local definitions';
    }
    const fallback = () => projected(snapshot?.catalog, config.models, config.provider);
    if (!context.allowNetwork || !registry) return fallback();
    // Resolve auth through Pi; do not read auth.json or execute config key commands ourselves.
    const resolved = await registry.getProviderAuth('cpa');
    const effectiveBase = resolved?.auth.baseUrl ?? context.baseUrl ?? config.provider.baseUrl;
    const endpoint = catalogEndpoint(effectiveBase);
    // An auth endpoint override must not reuse metadata from another endpoint.
    if (endpoint !== config.endpoint) {
      snapshot = undefined;
      source = 'local definitions (authenticated endpoint differs)';
      return projected(undefined, config.models, config.provider);
    }
    if (!context.force && snapshot && Date.now() - snapshot.fetchedAt < 15 * 60 * 1000) return fallback();
    const signal = AbortSignal.any([context.signal, AbortSignal.timeout(5000)]);
    const catalog = await fetchCatalog(endpoint, resolved?.auth, signal);
    if (context.signal.aborted) return fallback();
    snapshot = { catalog, fetchedAt: Date.now() };
    snapshotEndpoint = endpoint;
    source = 'live catalog';
    cacheWarning = false;
    try { await saveCache(cachePath, endpoint, catalog); }
    catch { cacheWarning = true; } // Successful discovery must survive a read-only cache directory.
    return projected(catalog, config.models, config.provider);
  }

  pi.registerProvider('cpa', {
    // models.json remains the authority for baseUrl, API, auth, and provider compatibility.
    models: initialModels,
    classifiers: { 'typesafe-system-one': { classify: (model, context, options) => typesafe.classify!(model, context, options) } },
    async refreshModels(context) {
      // Serialize offline/online refreshes: never let an offline refresh suppress a network phase.
      const task = (inFlight ?? Promise.resolve([])).catch(() => []).then(() => refresh(context));
      inFlight = task;
      try {
        const models = await task;
        // Track projected publication, never Pi's final override-expanded registry count.
        previousModels = report!.models;
        return models;
      }
      finally { if (inFlight === task) inFlight = undefined; }
    },
  });

  async function update(ctx: ExtensionContext, force: boolean) {
    registry = ctx.modelRegistry;
    const result = await registry.refresh({ providers: ['cpa'], allowNetwork: true, force });
    const error = result.errors.get('cpa');
    if (error) {
      // Never display provider bodies, URLs, or credential resolution errors.
      if (ctx.hasUI) ctx.ui.notify(`CPA discovery unavailable; retained ${source}. Enable the CPA model-catalog plugin, then run /cpa-refresh.`, 'warning');
      return;
    }
    if (force && ctx.hasUI && report) {
      const s = report.stats;
      ctx.ui.notify(`CPA: fetched ${s.fetched}; available chat ${s.availableVerifiedChat} verified-operation + ${s.availableLegacyChat} legacy, classifiers ${s.availableClassifiers}; added ${s.added}, metadata changed ${s.metadataChanged}, unchanged ${s.unchanged}; retained local-only ${s.retainedLocalOnly} (not verified available); skipped ${report.skipped} (${Object.entries(s.skips).map(([key, value]) => `${key} ${value}`).join(', ')}). ${source}; fetched ${snapshot ? new Date(snapshot.fetchedAt).toISOString() : 'unknown'}. Inspect /cpa-model-info <exact public ID>.${cacheWarning ? ' Cache write failed.' : ''}`, cacheWarning ? 'warning' : 'info');
    }
  }
  pi.on('session_start', async (_event, ctx) => {
    registry = ctx.modelRegistry;
    if (process.argv.includes('--offline') || /^(1|true|yes)$/i.test(process.env.PI_OFFLINE ?? '')) return;
    await update(ctx, false);
  });
  pi.registerCommand('cpa-model-info', {
    description: 'Inspect sanitized CPA evidence for an exact public model ID',
    handler: async (args, ctx) => {
      const id = args.trim();
      const info = report && Object.hasOwn(report.diagnostics, id) ? report.diagnostics[id] : undefined;
      // Diagnostic DTO contains no endpoints, headers, raw responses or credential data.
      if (ctx.hasUI) ctx.ui.notify(info ? JSON.stringify(info, null, 2) : 'No diagnostic for that exact public ID. Use /cpa-refresh to update inventory.', info ? 'info' : 'warning');
    },
  });
  pi.registerCommand('cpa-refresh', { description: 'Refresh CPA model capabilities (preserves local overrides)', handler: async (_args, ctx) => { await update(ctx, true); } });
}
