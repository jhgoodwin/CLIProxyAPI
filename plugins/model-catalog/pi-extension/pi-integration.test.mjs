import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, writeFile, readFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { createServer } from 'node:http';
import { spawn } from 'node:child_process';

const pi = process.env.PI_BIN;
test('real Pi startup: live metadata, auth, cached offline, failure fallback, final overrides', {skip:!pi}, async () => {
 const dir = await mkdtemp(join(tmpdir(),'pi-cpa-integration-'));
 let hits=0, fail=false, catalogID='known-chat', operations;
 const server=createServer((req,res)=>{
  hits++;
  assert.equal(req.url,'/v1/model-capabilities'); assert.equal(req.headers.authorization,'Bearer fake-test-key');
  if(fail){res.writeHead(503);res.end('PRIVATE ERROR');return;}
  res.setHeader('Content-Type','application/json');res.end(JSON.stringify({schema_version:1,object:'list',data:[{id:catalogID,capabilities:{operations,context_window:987654,max_output_tokens:23456,input_modalities:['text','image'],reasoning:{supported:true,can_disable:true,effort_levels:['low','high']}}}]}));
 });
 await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
 const base=`http://127.0.0.1:${server.address().port}/v1`;
 const output=join(dir,'result.json');
 const probe=join(dir,'probe.ts');
 await writeFile(probe,`import {writeFile} from 'node:fs/promises';export default function(pi){pi.on('session_start',async(_,ctx)=>{await writeFile(${JSON.stringify(output)},JSON.stringify(ctx.modelRegistry.getAll().filter(m=>m.provider==='cpa')));process.exit(0);});}`);
 const config={providers:{cpa:{baseUrl:base,api:'openai-completions',apiKey:'fake-test-key',compat:{supportsDeveloperRole:false},models:[{id:'known-chat',name:'Local Name',contextWindow:1000,maxTokens:200,reasoning:false,input:['text'],cost:{input:3,output:4,cacheRead:0,cacheWrite:0},compat:{thinkingFormat:'deepseek'},thinkingLevelMap:{high:'max'}}],modelOverrides:{'known-chat':{maxTokens:12345}}}}};
 await writeFile(join(dir,'models.json'),JSON.stringify(config));
 const implementation=fileURLToPath(new URL('./index.ts',import.meta.url));
 const extension=join(dir,'wrapped-extension.ts');
 await writeFile(extension,`import discovery from ${JSON.stringify(implementation)};import {writeFile} from 'node:fs/promises';export default async function(pi){const commands=new Map();await discovery(new Proxy(pi,{get(target,key){if(key==='registerCommand')return(name,command)=>{commands.set(name,command);return target.registerCommand(name,command);};return target[key];}}));pi.on('session_start',async(_,ctx)=>{const notices=[];const inspect={...ctx,hasUI:true,ui:{...ctx.ui,notify:(text)=>notices.push(text)}};await commands.get('cpa-model-info').handler('known-chat',inspect);await commands.get('cpa-model-info').handler('__proto__',inspect);await writeFile(${JSON.stringify(join(dir,'diagnostics.json'))},JSON.stringify(notices));});}`);
 async function run(offline=false){
  const args=['--mode','rpc','--no-session','--no-extensions','--no-mcp','--no-skills','--no-prompt-templates','--no-themes','--no-context-files','-e',extension,'-e',probe];
  if(offline)args.push('--offline');
  const child=spawn(pi,args,{env:{...process.env,PI_CODING_AGENT_DIR:dir,PI_TELEMETRY:'0'},stdio:['pipe','pipe','pipe']});
  let text='';child.stdout.on('data',v=>text+=v);child.stderr.on('data',v=>text+=v);
  const timer=setTimeout(()=>child.kill('SIGKILL'),20000);
  const code=await new Promise(resolve=>child.on('exit',resolve));clearTimeout(timer);
  assert.equal(code,0,text);return JSON.parse(await readFile(output,'utf8'));
 }
 try{
  const [live]=await run();assert.equal(live.contextWindow,987654);assert.equal(live.maxTokens,12345);assert.equal(live.name,'Local Name');assert.equal(live.cost.input,3);assert.equal(live.compat.thinkingFormat,'deepseek');assert.equal(live.compat.supportsDeveloperRole,false);assert.equal(live.thinkingLevelMap.high,'max');assert.equal(live.reasoning,true);assert.deepEqual(live.input,['text','image']);assert.ok(hits>0);
  const notices=JSON.parse(await readFile(join(dir,'diagnostics.json'),'utf8'));
  const info=JSON.parse(notices[0]);assert.equal(info.id,'known-chat');assert.equal(info.source,'live catalog');assert.equal(info.fields.contextWindow.value,987654);assert.equal(info.fields.maxTokens.value,23456);assert.equal(info.operationEvidence,'legacy-exact-definition');
  assert.equal(JSON.stringify(notices).includes('fake-test-key'),false);assert.equal(JSON.stringify(notices).includes(base),false);assert.match(notices[1],/No diagnostic/);
  const count=hits;const [offline]=await run(true);assert.equal(hits,count);assert.equal(offline.contextWindow,987654);
  // Expire only timestamp; preserve last-good catalog.
  const cachePath=join(dir,'cache','cpa-model-catalog.json');const cache=JSON.parse(await readFile(cachePath,'utf8'));cache.fetchedAt=0;await writeFile(cachePath,JSON.stringify(cache));
  fail=true;const [fallback]=await run();assert.ok(hits>count);assert.equal(fallback.contextWindow,987654);
  // New built-in model must never inherit a different local model's endpoint.
  fail=false;catalogID='amazon.nova-lite-v1:0';
  config.providers.cpa.models[0].baseUrl='https://special-upstream.invalid/v1';
  config.providers.cpa.compat.chatTemplateKwargs={enable_thinking:true,provider_flag:true};
  config.providers.cpa.models[0].compat.chatTemplateKwargs={enable_thinking:false};
  await writeFile(join(dir,'models.json'),JSON.stringify(config));
  cache.fetchedAt=0;await writeFile(cachePath,JSON.stringify(cache));
  const updated=await run();const discovered=updated.find(m=>m.id===catalogID);assert.ok(discovered);assert.equal(discovered.baseUrl,base);
  const pinned=updated.find(m=>m.id==='known-chat');assert.equal(pinned.baseUrl,'https://special-upstream.invalid/v1');assert.deepEqual(pinned.compat.chatTemplateKwargs,{enable_thinking:false,provider_flag:true});
  // Discovery also works without any static local model definitions.
  config.providers.cpa.models=[];await writeFile(join(dir,'models.json'),JSON.stringify(config));
  const emptySeeds=await run();assert.equal(emptySeeds.find(m=>m.id===catalogID).baseUrl,base);
  // Explicit operations support new private chat IDs without any Pi catalog match.
  catalogID='private/never-in-pi-chat';operations=['chat'];cache.fetchedAt=0;await writeFile(cachePath,JSON.stringify(cache));
  const arbitrary=await run();assert.equal(arbitrary.find(m=>m.id===catalogID).baseUrl,base);
  assert.equal(arbitrary.find(m=>m.id===catalogID).contextWindow,987654);
  const operationOffline=await run(true);assert.ok(operationOffline.find(m=>m.id===catalogID));
  // A later explicit non-chat classification removes it, even if locally pinned.
  config.providers.cpa.models=[{id:catalogID,name:'Old chat assumption',contextWindow:100,maxTokens:20}];
  await writeFile(join(dir,'models.json'),JSON.stringify(config));
  operations=['image-generation'];cache.fetchedAt=0;await writeFile(cachePath,JSON.stringify(cache));
  assert.equal((await run()).some(m=>m.id===catalogID),false);
 }finally{server.closeAllConnections();await new Promise(resolve=>server.close(resolve));await rm(dir,{recursive:true,force:true});}
});
