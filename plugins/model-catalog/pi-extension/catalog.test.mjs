import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, rm, readFile, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { validateCatalog, projectModels, catalogEndpoint, fetchCatalog, loadCache, saveCache, mergeCompat } from './catalog.mjs';
const seed = { id: 'chat', name: 'Local', input: ['text'], contextWindow: 100, maxTokens: 20, reasoning: false, cost: { input: 1, output: 2, cacheRead: 0, cacheWrite: 0 }, compat: { thinkingFormat: 'deepseek' }, thinkingLevelMap: { high: 'max' } };
const catalog = data => validateCatalog({ schema_version: 1, object: 'list', data });

test('fresh limits with local compatibility, pricing, effort override retained', () => {
 const c = catalog([{ id: 'chat', capabilities: { context_window: 200, max_output_tokens: 40, input_modalities: ['text', 'image'], reasoning: { supported: true, can_disable: true, effort_levels: ['low','high'] } } }]);
 const model = projectModels(c, [seed], []).models[0];
 assert.equal(model.contextWindow, 200); assert.equal(model.maxTokens, 40); assert.equal(model.reasoning, true);
 assert.deepEqual(model.input, ['text','image']); assert.deepEqual(model.compat, seed.compat); assert.deepEqual(model.cost, seed.cost); assert.deepEqual(model.thinkingLevelMap, seed.thinkingLevelMap);
 assert.equal(seed.contextWindow, 100);
});
test('retain configured models missing from live listing and unknown fields', () => {
 const model = projectModels(catalog([]), [seed], []).models[0]; assert.deepEqual(model, seed);
 assert.equal(projectModels(catalog([{id:'chat',capabilities:{}}]), [seed], []).models[0].maxTokens, 20);
});
test('new IDs require unambiguous known chat identity and safe CPA endpoint settings', () => {
 const c = catalog([{id:'chat',capabilities:{context_window:300,input_modalities:['text'],reasoning:{supported:true,can_disable:false,effort_levels:['high']}}},{id:'unknown-image',capabilities:{input_modalities:['text'],output_modalities:['image']}}]);
 const built = {...seed, provider:'other',baseUrl:'https://upstream.invalid',headers:{Authorization:'secret'}, thinkingLevelMap:undefined};
 const result = projectModels(c, [], [built]); assert.equal(result.skipped,1); assert.equal(result.models.length,1);
 const m = result.models[0]; assert.equal(m.baseUrl,undefined); assert.equal(m.headers,undefined); assert.equal(m.compat,undefined); assert.equal(m.api,undefined);
 assert.equal(m.thinkingLevelMap.off,null); assert.equal(m.thinkingLevelMap.low,null); assert.equal(m.thinkingLevelMap.high,'high');
 assert.equal(projectModels(c, [], [built,built]).models.length,0);
});
test('explicit chat discovers arbitrary IDs without built-in or local definitions', () => {
 const c = catalog([{id:'brand-new/private-chat',display_name:'New Chat',capabilities:{operations:['chat'],context_window:256000,max_output_tokens:16000,input_modalities:['text','image'],reasoning:{supported:true,can_disable:true,effort_levels:['high']}}}]);
 const result=projectModels(c,[],[]); assert.equal(result.skipped,0); assert.equal(result.models.length,1);
 const m=result.models[0];assert.equal(m.id,'brand-new/private-chat');assert.equal(m.name,'New Chat');assert.equal(m.contextWindow,256000);assert.equal(m.maxTokens,16000);assert.deepEqual(m.input,['text','image']);
 assert.equal(projectModels(catalog([{id:'incomplete',capabilities:{operations:['chat']}}]),[],[]).models.length,0);
});
test('explicit non-chat operations override all chat fallbacks, including pinned entries', () => {
 for(const operations of [['image-generation'],['embedding'],['classification'],[],['future-operation']]) {
  const result=projectModels(catalog([{id:'chat',capabilities:{operations}}]),[seed],[seed]);assert.equal(result.models.length,0);assert.equal(result.skipped,1);
 }
 const mixed=projectModels(catalog([{id:'chat',capabilities:{operations:['chat','image-generation']}}]),[seed],[]);assert.equal(mixed.models.length,1);
});
test('Jev is discovered as an image classifier, never a chat model', () => {
 const c=catalog([{id:'jev-latest',capabilities:{operations:['classification'],context_window:64000,input_modalities:['text','image']}}]);
 const classifier={id:'jev-latest',type:'classifier',api:'typesafe-system-one',name:'Jev',contextWindow:64000,input:['text','image'],cost:{input:0,output:0,cacheRead:0,cacheWrite:0},baseUrl:'https://api.typesafe.ai/v1'};
 const result=projectModels(c,[],[],[classifier]);assert.equal(result.models.length,1);assert.equal(result.models[0].type,'classifier');assert.equal(result.models[0].api,'typesafe-system-one');assert.deepEqual(result.models[0].input,['text','image']);assert.equal(result.models[0].baseUrl,undefined);assert.equal(result.models[0].compat.sendImageOptInHeader,true);
 assert.equal(projectModels(c,[],[],[]).models.length,0);
});
test('operations survive validation and cache projection; malformed lists fail', () => {
 assert.deepEqual(catalog([{id:'x',capabilities:{operations:['chat','embedding']}}]).data[0].capabilities.operations,['chat','embedding']);
 for(const operations of ['chat',null,[1]])assert.throws(()=>catalog([{id:'x',capabilities:{operations}}]));
});
test('reject malformed and unsupported catalogs; allowlist cache fields', () => {
 for (const value of [null,{}, {schema_version:2,object:'list',data:[]}, {schema_version:1,object:'list',data:[{id:'x',capabilities:{context_window:-1}}]}, {schema_version:1,object:'list',data:[{id:'x',capabilities:{}},{id:'x',capabilities:{}}]}]) assert.throws(()=>validateCatalog(value));
 assert.equal(JSON.stringify(catalog([{id:'x',capabilities:{},config:{Authorization:'SECRET'}}])).includes('SECRET'),false);
});
test('fetch uses canonical auth, rejects redirect and HTTP errors', async () => {
 let options;
 const result = await fetchCatalog('http://localhost:8317/v1/model-capabilities', {apiKey:'token',headers:{'X-Custom':'value'}}, undefined, async (_url,opts)=>{options=opts;return new Response(JSON.stringify(catalog([])));});
 assert.equal(result.data.length,0); assert.equal(options.headers.get('Authorization'),'Bearer token'); assert.equal(options.headers.get('X-Custom'),'value'); assert.equal(options.redirect,'error');
 await assert.rejects(fetchCatalog('http://localhost',{},undefined,async()=>new Response('SECRET',{status:401})),/HTTP 401/);
 await assert.rejects(fetchCatalog('http://localhost',{},undefined,async()=>new Response('x'.repeat(4*1024*1024+1))),/size limit/);
});
test('cache is endpoint-scoped, private, sanitized, and tolerant of missing files', async () => {
 const dir=await mkdtemp(join(tmpdir(),'pi-cpa-test-'));
 try {
  const path=join(dir,'cache','catalog.json'); assert.equal(await loadCache(path,'one'),undefined);
  await saveCache(path,'one',catalog([])); assert.equal((await stat(path)).mode & 0o777,0o600);
  assert.deepEqual((await loadCache(path,'one')).catalog.data,[]); assert.equal(await loadCache(path,'two'),undefined);
  assert.equal((await readFile(path,'utf8')).includes('apiKey'),false);
 } finally { await rm(dir,{recursive:true,force:true}); }
});
test('nested compatibility merges preserve provider flags', () => {
 assert.deepEqual(mergeCompat({chatTemplateKwargs:{enable_thinking:true,provider_flag:true}}, {chatTemplateKwargs:{enable_thinking:false}}).chatTemplateKwargs, {enable_thinking:false,provider_flag:true});
});

test('diagnostics count disjoint skips, inventory availability and retained local-only separately', () => {
 const entries = [
  {id:'verified',capabilities:{operations:['chat'],context_window:100,max_output_tokens:20}},
  {id:'chat',capabilities:{}},
  {id:'unknown',capabilities:{}},
  {id:'incomplete',capabilities:{operations:['chat']}},
  {id:'nonchat',capabilities:{operations:['embedding']}},
  {id:'classifier',capabilities:{operations:['classification']}},
  {id:'image',capabilities:{operations:['chat'],output_modalities:['image']}}
 ];
 const localOnly={...seed,id:'local-only'};
 const result=projectModels(catalog(entries),[seed,localOnly],[],[],{source:'live catalog',fetchedAt:123});
 assert.equal(result.skipped,5);
 assert.deepEqual(result.stats.skips,{unknownOperation:1,incompleteLimits:1,nonChat:1,unsupportedClassifier:1,modality:1});
 assert.equal(result.stats.fetched,7);assert.equal(result.stats.availableVerifiedChat,1);assert.equal(result.stats.availableLegacyChat,1);assert.equal(result.stats.retainedLocalOnly,1);
 assert.equal(result.diagnostics['local-only'].availability,'unverified-local-only');assert.equal(result.diagnostics['local-only'].absentFromInventory,true);
 assert.equal(result.diagnostics.verified.source,'live catalog');assert.equal(result.diagnostics.verified.fetchedAt,123);
 assert.equal(result.diagnostics.verified.fields.reasoning.evidence,'unknown');assert.equal(result.diagnostics.verified.fields.reasoning.origin,'runtime-default');
 assert.equal(result.diagnostics.chat.fields.reasoning.origin,'local-fallback');
});

test('local compatibility defaults remain unverified and old fallback retention is preserved', () => {
 const result=projectModels(catalog([{id:'chat',capabilities:{}}]),[seed],[],[],{localFields:{chat:['id']}});
 assert.equal(result.diagnostics.chat.fields.contextWindow.origin,'runtime-default');
 assert.equal(result.diagnostics.chat.fields.reasoning.evidence,'unknown');
 assert.equal(result.diagnostics.chat.fields.pricing.origin,'unpriced');
 const nonTextLocal={...seed,input:['audio']};
 const fallback=projectModels(catalog([{id:'chat',capabilities:{}}]),[nonTextLocal],[]);
 assert.deepEqual(fallback.models,[nonTextLocal]);assert.equal(fallback.diagnostics.chat.status,'retained-local-fallback');assert.equal(fallback.stats.skips.modality,1);
});

test('explicit empty modalities exclude pinned and built-in chat models; omission preserves fallbacks', () => {
 for (const [local, builtin] of [[[seed], []], [[], [seed]]]) {
  const omitted = projectModels(catalog([{id:'chat',capabilities:{}}]),local,builtin);
  assert.equal(omitted.models.length,1);
  assert.equal(omitted.skipped,0);
  for (const capabilities of [{input_modalities:[]}, {output_modalities:[]}, {input_modalities:[],output_modalities:[]}, {operations:[]}]) {
   const result = projectModels(catalog([{id:'chat',capabilities}]),local,builtin);
   assert.deepEqual(result.models,[]);
   assert.equal(result.skipped,1);
   assert.equal(result.diagnostics.chat.status,'skipped');
   assert.equal(result.diagnostics.chat.skipReason,capabilities.operations ? 'nonChat' : 'modality');
  }
 }
 const classifier={...seed,id:'jev-latest',type:'classifier',api:'typesafe-system-one'};
 const result=projectModels(catalog([{id:'jev-latest',capabilities:{operations:['classification'],input_modalities:[]}}]),[classifier],[],[classifier]);
 assert.deepEqual(result.models,[]);assert.equal(result.stats.skips.modality,1);
});

test('explicit non-text input excludes pinned and built-in chat without local fallback', () => {
 for (const [local, builtin] of [[[seed], []], [[], [seed]]]) {
  for (const input_modalities of [['image'], ['audio'], ['future-input'], ['image','audio','future-input']]) {
   const result=projectModels(catalog([{id:'chat',capabilities:{input_modalities}}]),local,builtin);
   assert.deepEqual(result.models,[]);
   assert.equal(result.skipped,1);
   assert.equal(result.stats.skips.modality,1);
   assert.equal(result.diagnostics.chat.status,'skipped');
   assert.equal(result.diagnostics.chat.skipReason,'modality');
   assert.equal(result.stats.availableLegacyChat,0);
   assert.equal(result.stats.retainedLocalOnly,0);
  }
  const omitted=projectModels(catalog([{id:'chat',capabilities:{}}]),local,builtin);
  assert.equal(omitted.models.length,1);assert.equal(omitted.skipped,0);
 }
});

test('publication changes compare projected metadata rather than final count', () => {
 const c=catalog([{id:'chat',capabilities:{context_window:200}}]);
 const first=projectModels(c,[seed],[]);
 assert.equal(first.stats.added,1);
 const same=projectModels(c,[seed],[],[],{previousModels:first.models});
 assert.equal(same.stats.unchanged,1);assert.equal(same.stats.metadataChanged,0);
 const changed=projectModels(catalog([{id:'chat',capabilities:{context_window:300}}]),[seed],[],[],{previousModels:first.models});
 assert.equal(changed.models.length,first.models.length);assert.equal(changed.stats.metadataChanged,1);assert.equal(changed.stats.added,0);
 assert.deepEqual(projectModels(c,[seed],[]).models,first.models);
});

test('provenance is allowlisted; missing reasoning disable evidence stays unknown', () => {
 const c=catalog([{id:'chat',capabilities:{reasoning:{supported:true,effort_levels:['high']}},provenance:{reasoning:{source:'provider-api',fetched_at:'2026-11-07T00:00:00Z',stale:false,headers:'SECRET',source_revision:'SECRET'},context_window:{source:'SECRET'},secret:{source:'provider-api'}}}]);
 assert.equal(JSON.stringify(c).includes('SECRET'),false);
 assert.deepEqual(c.data[0].provenance.reasoning,{source:'provider-api',fetched_at:'2026-11-07T00:00:00Z',stale:false});
 const projected=projectModels(c,[],[{...seed,thinkingLevelMap:undefined}]);
 assert.equal(projected.models[0].thinkingLevelMap.off,null);
 assert.equal(projected.diagnostics.chat.fields.reasoning.provenance.source,'provider-api');
 assert.equal(projectModels(catalog([{id:'chat',capabilities:{}}]),[],[seed]).diagnostics.chat.fields.reasoning.evidence,'unknown');
});

test('endpoint derivation does not leak credentials via URLs', () => {
 assert.equal(catalogEndpoint('http://localhost:8317/v1/'),'http://localhost:8317/v1/model-capabilities');
 for (const url of ['file:///tmp/x','http://user:secret@localhost/v1','http://localhost/v1?key=secret']) assert.throws(()=>catalogEndpoint(url));
});
