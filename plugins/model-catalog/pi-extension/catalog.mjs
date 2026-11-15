import { readFile, mkdir, writeFile, rename, unlink } from 'node:fs/promises';
import { dirname } from 'node:path';
import { randomUUID } from 'node:crypto';

const levels = ['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'];
const positive = value => Number.isSafeInteger(value) && value > 0;
const object = value => value !== null && typeof value === 'object' && !Array.isArray(value);

// Match Pi 1.5 provider/model compatibility layering, including nested transport maps.
export function mergeCompat(base, override) {
  const merged = { ...base, ...override };
  for (const key of ['openRouterRouting', 'vercelGatewayRouting', 'chatTemplateKwargs', 'chatTemplateArgs']) {
    if (object(base?.[key]) || object(override?.[key])) merged[key] = { ...base?.[key], ...override?.[key] };
  }
  return merged;
}

export function validateCatalog(value) {
  if (!object(value) || value.schema_version !== 1 || value.object !== 'list' || !Array.isArray(value.data)) throw new Error('Unsupported CPA catalog');
  const ids = new Set();
  const data = value.data.map(model => {
    if (!object(model) || typeof model.id !== 'string' || !model.id.trim() || ids.has(model.id) || !object(model.capabilities)) throw new Error('Invalid CPA catalog model');
    ids.add(model.id);
    const c = model.capabilities;
    for (const field of ['context_window', 'max_output_tokens', 'input_token_limit']) {
      if (c[field] !== undefined && !positive(c[field])) throw new Error('Invalid CPA catalog limit');
    }
    for (const field of ['input_modalities', 'output_modalities', 'supported_parameters', 'operations']) {
      if (c[field] !== undefined && (!Array.isArray(c[field]) || c[field].some(v => typeof v !== 'string'))) throw new Error('Invalid CPA catalog capabilities');
    }
    if (c.reasoning !== undefined && (!object(c.reasoning) || typeof c.reasoning.supported !== 'boolean' || (c.reasoning.can_disable !== undefined && typeof c.reasoning.can_disable !== 'boolean') || (c.reasoning.effort_levels !== undefined && (!Array.isArray(c.reasoning.effort_levels) || c.reasoning.effort_levels.some(v => typeof v !== 'string'))))) throw new Error('Invalid CPA reasoning metadata');
    // Allowlist cache fields; never persist arbitrary server fields or credentials.
    return { id: model.id, ...(typeof model.display_name === 'string' ? { display_name: model.display_name } : {}), ...(sanitizeProvenance(model.provenance) ? { provenance: sanitizeProvenance(model.provenance) } : {}), capabilities: {
      ...Object.fromEntries(['context_window', 'max_output_tokens', 'input_token_limit', 'input_modalities', 'output_modalities', 'operations'].filter(k => c[k] !== undefined).map(k => [k, c[k]])),
      ...(c.reasoning ? { reasoning: { supported: c.reasoning.supported, can_disable: c.reasoning.can_disable, ...(c.reasoning.effort_levels ? { effort_levels: c.reasoning.effort_levels } : {}) } } : {}),
    } };
  });
  return { schema_version: 1, object: 'list', data };
}

const metadataFields = ['id', 'type', 'name', 'api', 'reasoning', 'input', 'contextWindow', 'maxTokens', 'cost', 'thinkingLevelMap', 'compat'];
const stable = value => JSON.stringify(value, (_key, item) => object(item) ? Object.fromEntries(Object.entries(item).sort(([a], [b]) => a.localeCompare(b))) : item);
const metadata = model => Object.fromEntries(metadataFields.filter(key => model[key] !== undefined).map(key => [key, model[key]]));

export function projectModels(catalog, localModels, builtinModels, builtinClassifiers = [], options = {}) {
  const local = new Map(localModels.map(m => [m.id, m]));
  const known = new Map();
  // Conflicting exact-ID catalogs are ambiguous, not permission to pick arbitrarily.
  for (const model of builtinModels) {
    if (known.has(model.id)) { known.set(model.id, null); continue; }
    known.set(model.id, model);
  }
  const models = new Map(local);
  let skipped = 0;
  const diagnostics = new Map();
  const stats = { fetched: catalog.data.length, availableVerifiedChat: 0, availableLegacyChat: 0, availableClassifiers: 0,
    added: 0, metadataChanged: 0, unchanged: 0, retainedLocalOnly: 0,
    skips: { unknownOperation: 0, incompleteLimits: 0, nonChat: 0, unsupportedClassifier: 0, modality: 0 } };
  const previous = new Map((options.previousModels ?? []).map(model => [model.id, model]));
  const localFieldsFor = id => options.localFields && Object.hasOwn(options.localFields, id) ? options.localFields[id] : undefined;
  const diagnostic = (id, fields) => {
    const value = { id, source: options.source ?? 'catalog', fetchedAt: Number.isFinite(options.fetchedAt) ? options.fetchedAt : null, ...fields };
    diagnostics.set(id, value); return value;
  };
  const reject = (entry, reason, retain = false) => {
    skipped++; stats.skips[reason]++; if (!retain) models.delete(entry.id);
    diagnostic(entry.id, { availability: 'inventory', status: retain ? 'retained-local-fallback' : 'skipped', skipReason: reason, capabilities: entry.capabilities, ...(entry.provenance ? { provenance: entry.provenance } : {}) });
  };
  for (const entry of catalog.data) {
    const pinned = local.get(entry.id);
    const c = entry.capabilities;
    // Classifiers use a distinct Pi operation/API, never the chat adapter.
    if (c.operations?.includes('classification')) {
      const candidates = builtinClassifiers.filter(m => m.id === entry.id && m.api === 'typesafe-system-one');
      const classifier = pinned?.type === 'classifier' ? pinned : (candidates.length === 1 ? candidates[0] : undefined);
      models.delete(entry.id);
      if (!classifier) { reject(entry, 'unsupportedClassifier'); continue; }
      const model = { ...classifier, type: 'classifier', name: pinned?.name ?? entry.display_name ?? classifier.name };
      delete model.provider; delete model.baseUrl; delete model.headers;
      if (pinned?.baseUrl) model.baseUrl = pinned.baseUrl;
      if (pinned?.headers) model.headers = pinned.headers;
      if (positive(c.context_window)) model.contextWindow = c.context_window;
      if (positive(c.input_token_limit)) model.contextWindow = Math.min(model.contextWindow ?? c.input_token_limit, c.input_token_limit);
      if (c.input_modalities) model.input = c.input_modalities.filter(v => v === 'text' || v === 'image');
      if (!model.input?.includes('text')) { reject(entry, 'modality'); continue; }
      if (!positive(model.contextWindow)) { reject(entry, 'incompleteLimits'); continue; }
      // The native TypeSafe adapter owns assets and mandatory image opt-in formatting.
      model.compat = { imageInput: 'assets', sendImageOptInHeader: true, ...pinned?.compat };
      models.set(entry.id, model);
      stats.availableClassifiers++;
      diagnostic(entry.id, { availability: 'inventory', status: 'available', operation: 'classifier', operationEvidence: 'cpa', capabilities: c, ...(entry.provenance ? { provenance: entry.provenance } : {}), fields: fieldOrigins(entry, pinned, classifier, model, localFieldsFor(entry.id)) });
      continue;
    }
    // Explicit operations override legacy chat assumptions, including pinned entries.
    if (c.operations !== undefined && !c.operations.includes('chat')) {
      reject(entry, 'nonChat');
      continue;
    }
    const discoveredSeed = c.operations?.includes('chat') ? {
      id: entry.id, name: entry.display_name ?? entry.id,
      reasoning: false, input: ['text'],
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    } : undefined;
    const seed = pinned ?? known.get(entry.id) ?? discoveredSeed;
    if (!seed || (seed.type && seed.type !== 'chat')) { reject(entry, c.operations === undefined ? 'unknownOperation' : 'nonChat'); continue; }
    if (c.output_modalities !== undefined && !c.output_modalities.includes('text')) { reject(entry, 'modality'); continue; }
    const model = { ...seed, id: entry.id, name: pinned?.name ?? entry.display_name ?? seed.name };
    delete model.provider;
    delete model.baseUrl; // Never inherit a built-in upstream endpoint.
    delete model.headers; // Never inherit built-in upstream auth/routing headers.
    if (pinned?.baseUrl) model.baseUrl = pinned.baseUrl;
    if (pinned?.headers) model.headers = pinned.headers;
    // Only local compatibility/API settings are verified for CPA transport.
    model.api = pinned?.api;
    model.compat = pinned?.compat;
    if (!pinned) { delete model.samplingParams; delete model.samplingParamsByThinkingLevel; delete model.promptCache; }
    if (positive(c.context_window)) model.contextWindow = c.context_window;
    if (positive(c.input_token_limit)) model.contextWindow = Math.min(model.contextWindow ?? c.input_token_limit, c.input_token_limit);
    if (positive(c.max_output_tokens)) model.maxTokens = c.max_output_tokens;
    if (c.input_modalities) model.input = c.input_modalities.filter(v => v === 'text' || v === 'image');
    if (!model.input?.includes('text')) { reject(entry, 'modality', !!pinned && c.input_modalities === undefined); continue; }
    if (!positive(model.contextWindow) || !positive(model.maxTokens)) { reject(entry, 'incompleteLimits', !!pinned); continue; }
    if (c.reasoning) model.reasoning = c.reasoning.supported;
    const efforts = c.reasoning?.effort_levels;
    if (!pinned?.thinkingLevelMap && efforts?.length) {
      model.thinkingLevelMap = Object.fromEntries(levels.map(level => [level, level === 'off' ? (c.reasoning.can_disable ? 'none' : null) : (efforts.includes(level) ? level : null)]));
    } else if (!pinned) {
      // Built-in provider effort mappings are not verified for CPA's protocol.
      delete model.thinkingLevelMap;
    }
    models.set(entry.id, model);
    const verified = c.operations?.includes('chat') === true;
    stats[verified ? 'availableVerifiedChat' : 'availableLegacyChat']++;
    diagnostic(entry.id, { availability: 'inventory', status: 'available', operation: 'chat', operationEvidence: verified ? 'cpa' : 'legacy-exact-definition', capabilities: c, ...(entry.provenance ? { provenance: entry.provenance } : {}), fields: fieldOrigins(entry, pinned, seed === discoveredSeed ? undefined : seed, model, localFieldsFor(entry.id)) });
  }
  for (const [id, model] of models) {
    let info = diagnostics.get(id);
    if (!info) {
      stats.retainedLocalOnly++;
      info = diagnostic(id, { availability: 'unverified-local-only', absentFromInventory: true, status: 'retained', operation: model.type === 'classifier' ? 'classifier' : 'chat', fields: fieldOrigins({ capabilities: {} }, model, model, model, localFieldsFor(id)) });
    }
    const old = previous.get(id);
    info.change = !old ? 'added' : stable(metadata(old)) === stable(metadata(model)) ? 'unchanged' : 'metadataChanged';
    stats[info.change]++;
  }
  return { models: [...models.values()], skipped, stats, diagnostics: Object.fromEntries(diagnostics) };
}

function sanitizeProvenance(value) {
  if (!object(value)) return undefined;
  const result = {};
  for (const field of ['operations', 'context_window', 'max_output_tokens', 'input_token_limit', 'input_modalities', 'output_modalities', 'supported_parameters', 'reasoning']) {
    const item = value[field];
    if (!object(item) || !['provider-api', 'maintained-catalog', 'client-template', 'administrator'].includes(item.source)) continue;
    result[field] = { source: item.source,
      ...(typeof item.fetched_at === 'string' && /^\d{4}-\d{2}-\d{2}T[\d:.]+(?:Z|[+-]\d{2}:\d{2})$/.test(item.fetched_at) && Number.isFinite(Date.parse(item.fetched_at)) ? { fetched_at: item.fetched_at } : {}),
      ...(typeof item.stale === 'boolean' ? { stale: item.stale } : {}) };
    // Revision is intentionally omitted: arbitrary upstream strings can contain secrets.
  }
  return Object.keys(result).length ? result : undefined;
}

function fieldOrigins(entry, pinned, seed, model, localFields) {
  const c = entry.capabilities;
  if (pinned && localFields) {
    pinned = Object.fromEntries(Object.entries(pinned).filter(([key]) => localFields.includes(key)));
    seed = undefined; // Omitted local fields were filled by Pi compatibility defaults.
  }
  const fields = {};
  for (const [field, cpa] of Object.entries({ contextWindow: 'context_window', maxTokens: 'max_output_tokens', input: 'input_modalities', reasoning: 'reasoning' })) {
    let origin = c[cpa] !== undefined ? 'cpa' : pinned?.[field] !== undefined ? 'local-fallback' : seed?.[field] !== undefined ? 'builtin-fallback' : 'runtime-default';
    if (field === 'contextWindow' && c.input_token_limit !== undefined) origin = 'cpa-input-cap';
    fields[field] = { origin, ...(field === 'reasoning' && c.reasoning === undefined ? { evidence: 'unknown' } : {}), ...(model[field] !== undefined ? { value: model[field] } : {}) };
    if (entry.provenance?.[cpa]) fields[field].provenance = entry.provenance[cpa];
  }
  fields.pricing = { origin: pinned?.cost ? 'local' : seed?.cost ? 'builtin-estimate' : 'unpriced' };
  fields.thinkingLevelMap = { origin: pinned?.thinkingLevelMap ? 'local-explicit' : c.reasoning?.effort_levels?.length ? 'cpa' : 'unknown' };
  return fields;
}

export function catalogEndpoint(baseUrl) {
  const url = new URL(baseUrl);
  if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password || url.search || url.hash) throw new Error('Invalid CPA base URL');
  url.pathname = `${url.pathname.replace(/\/$/, '')}/model-capabilities`;
  return url.href;
}

export async function fetchCatalog(endpoint, auth, signal, fetcher = fetch) {
  const headers = new Headers(auth?.headers);
  headers.set('Accept', 'application/json');
  if (auth?.apiKey && !headers.has('Authorization')) headers.set('Authorization', `Bearer ${auth.apiKey}`);
  const response = await fetcher(endpoint, { headers, signal, redirect: 'error' });
  if (!response.ok) throw new Error(`CPA catalog HTTP ${response.status}`);
  if (!response.body) throw new Error('Empty CPA catalog response');
  const reader = response.body.getReader();
  const chunks = [];
  let size = 0;
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > 4 * 1024 * 1024) throw new Error('CPA catalog exceeds size limit');
      chunks.push(value);
    }
  } finally { await reader.cancel().catch(() => {}); }
  return validateCatalog(JSON.parse(Buffer.concat(chunks).toString('utf8')));
}

export async function loadCache(path, endpoint) {
  try {
    const stat = await import('node:fs/promises').then(fs => fs.stat(path));
    if (stat.size > 4 * 1024 * 1024) return undefined;
    const value = JSON.parse(await readFile(path, 'utf8'));
    if (value.endpoint !== endpoint) return undefined;
    if (!Number.isFinite(value.fetchedAt) || value.fetchedAt < 0 || value.fetchedAt > 8640000000000000) return undefined;
    return { catalog: validateCatalog(value.catalog), fetchedAt: value.fetchedAt };
  } catch { return undefined; }
}

export async function saveCache(path, endpoint, catalog) {
  await mkdir(dirname(path), { recursive: true, mode: 0o700 });
  const temporary = `${path}.${randomUUID()}.tmp`;
  try {
    await writeFile(temporary, JSON.stringify({ endpoint, fetchedAt: Date.now(), catalog }), { mode: 0o600, flag: 'wx' });
    await rename(temporary, path);
  } finally { await unlink(temporary).catch(() => {}); }
}
