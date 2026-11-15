import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp,writeFile,readFile,rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {fileURLToPath} from 'node:url';
import {createServer} from 'node:http';
import {spawn} from 'node:child_process';

test('real Pi Jev classifier emits typed image assets and opt-in header, never chat', {skip:!process.env.PI_BIN},async()=>{
 const dir=await mkdtemp(join(tmpdir(),'pi-jev-'));
 let judged=false;
 const server=createServer(async(req,res)=>{
  assert.equal(req.headers.authorization,'Bearer fake-key');res.setHeader('Content-Type','application/json');
  if(req.url==='/v1/model-capabilities'){
   res.end(JSON.stringify({schema_version:1,object:'list',data:[{id:'jev-latest',capabilities:{operations:['classification'],context_window:64000,input_modalities:['text','image']}}]}));return;
  }
  assert.equal(req.url,'/v1/systemone');assert.equal(req.headers['typesafe-danger-zone-images'],'true');
  let raw='';for await(const chunk of req)raw+=chunk;
  const payload=JSON.parse(raw);assert.equal(payload.model,'jev-latest');assert.equal(payload.questions.is_red.type,'noul');
  assert.ok(Object.values(payload.assets).some(asset=>asset.format==='png'&&asset.data_base64==='FAKEPNG'));
  for(const reference of Object.keys(payload.assets)) assert.ok(JSON.stringify([payload.state,payload.questions]).includes(reference),'unreferenced image asset');
  judged=true;res.end(JSON.stringify({model:'jev-1.14.0',answers:{is_red:{type:'noul',noul:0.99}},usage:{input_tokens:100,output_tokens:1}}));
 });
 await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
 try{
  await writeFile(join(dir,'models.json'),JSON.stringify({providers:{cpa:{baseUrl:`http://127.0.0.1:${server.address().port}/v1`,api:'openai-completions',apiKey:'fake-key',models:[]}}}));
  const output=join(dir,'result.json'),probe=join(dir,'probe.ts');
  await writeFile(probe,`import {writeFile} from 'node:fs/promises';export default function(pi){pi.on('session_start',async(_,ctx)=>{const model=ctx.modelRegistry.findOfType('classifier','cpa','jev-latest');const result=model?await ctx.modelRegistry.classify(model,{state:'Judge image',images:[{type:'image',mimeType:'image/png',data:'FAKEPNG'}],questions:{is_red:{type:'bool',instructions:'Is image red?'}}}):null;await writeFile(${JSON.stringify(output)},JSON.stringify({model,result,chat:ctx.modelRegistry.find('cpa','jev-latest')}));process.exit(0);});}`);
  const child=spawn(process.env.PI_BIN,['--mode','rpc','--no-session','--no-extensions','--no-mcp','--no-skills','--no-prompt-templates','--no-themes','--no-context-files','-e',fileURLToPath(new URL('./index.ts',import.meta.url)),'-e',probe],{env:{...process.env,PI_CODING_AGENT_DIR:dir,PI_TELEMETRY:'0'},stdio:['pipe','pipe','pipe']});
  let text='';child.stdout.on('data',v=>text+=v);child.stderr.on('data',v=>text+=v);
  const timer=setTimeout(()=>child.kill('SIGKILL'),20000);const code=await new Promise(resolve=>child.on('exit',resolve));clearTimeout(timer);assert.equal(code,0,text);
  const result=JSON.parse(await readFile(output,'utf8'));assert.ok(result.model,'classifier missing');assert.equal(result.model.type,'classifier');assert.equal(result.model.api,'typesafe-system-one');assert.equal(result.chat,undefined);assert.ok(judged,JSON.stringify(result));assert.equal(result.result.stopReason,'stop');assert.equal(result.result.answers.is_red.type,'bool');
 }finally{server.closeAllConnections();await new Promise(resolve=>server.close(resolve));await rm(dir,{recursive:true,force:true});}
});
