import test from 'node:test';
import assert from 'node:assert/strict';
import {EventEmitter} from 'node:events';
import {createHash} from 'node:crypto';
import {mkdtemp,readFile,readdir,rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import path from 'node:path';
import {Readable} from 'node:stream';
import {AppUpdates,newerVersion,validateUpdateFeed,selectRelease,stageRelease} from '../src/app-updates.mjs';
const feed={component:'loom-workspace',channel:'stable',platform:'darwin',arch:'arm64',version:'0.2.0',source:'a'.repeat(40),sha256:'b'.repeat(64),size:200,notes:'Changes',url:'https://api.github.com/repos/example/loom-updates/releases/assets/123'};
test('update discovery validates identity, immutable asset, architecture and monotonic version',()=>{
 assert.ok(newerVersion('0.10.0','0.9.0'));assert.ok(!newerVersion('0.1.0','0.2.0'));
 assert.equal(validateUpdateFeed(feed,{version:'0.1.0',arch:'arm64'}).version,'0.2.0');
 for(const changed of [{channel:'server'},{arch:'x64'},{version:'0.0.1'},{url:'https://evil.example/app.zip'},{sha256:'wrong'},{size:Infinity}])assert.throws(()=>validateUpdateFeed({...feed,...changed},{version:'0.1.0',arch:'arm64'}));
});
test('development checks do not request a feed or native download',async()=>{
 let reads=0;const native=new EventEmitter();native.checkForUpdates=()=>{throw Error('not permitted');};
 const updater=new AppUpdates({native,build:{kind:'local-development'},version:'0.1.0',platform:'darwin',load:async()=>{reads++;}});
 assert.equal((await updater.check()).state,'setup');assert.equal(reads,0);await assert.rejects(updater.download());
});
test('manual discovery never downloads; install waits for durable preparation',async()=>{
 let downloads=0,installed=0,prepared=false;const native=new EventEmitter();native.setFeedURL=()=>{};native.checkForUpdates=()=>downloads++;native.quitAndInstall=()=>{assert.ok(prepared);installed++;};
 const updater=new AppUpdates({native,build:{kind:'signed-notarized'},version:'0.1.0',arch:'arm64',platform:'darwin',load:async()=>feed,stage:async()=>({url:'file:///feed',cleanup:async()=>{}}),prepareInstall:async()=>{prepared=true;}});
 assert.equal((await updater.check()).state,'available');assert.equal(downloads,0);await updater.download();assert.equal(downloads,1);await assert.rejects(updater.download());native.emit('update-downloaded');await updater.install();assert.equal(installed,1);
});
test('failed local preparation keeps the downloaded update staged without restarting',async()=>{
 let installed=0;const native=new EventEmitter();native.quitAndInstall=()=>installed++;
 const updater=new AppUpdates({native,build:{kind:'signed-notarized'},version:'0.1.0',prepareInstall:async()=>{throw Error('draft persistence failed');}});
 native.emit('update-downloaded');await assert.rejects(updater.install(),/Restart held/);assert.equal(installed,0);assert.equal(updater.status().state,'ready');
});
test('private release selects the newest matching published Mac asset, not drafts or other products',()=>{
 const release=v=>({tag_name:'workspace-v'+v,target_commitish:feed.source,body:feed.notes,draft:false,prerelease:false,
   assets:[{name:'LOOM-Workspace-'+v+'-darwin-arm64.zip',state:'uploaded',url:feed.url,id:123,size:feed.size,digest:'sha256:'+feed.sha256}]});
 const list=[release(feed.version),release('0.1.0'),{...release('0.3.0'),draft:true},{...release('0.4.0'),prerelease:true},{...release('1.0.0'),tag_name:'server-v1.0.0'}];
 assert.deepEqual(selectRelease(list,'arm64'),feed);
 assert.equal(selectRelease(list,'x64'),null);
 const wrong=release('9.9.9');wrong.assets[0].url='https://example.org/zip';
 assert.throws(()=>selectRelease([wrong],'arm64'));
});
test('automatic checks stage exactly one verified local zip, without a bearer token or a forced restart',async t=>{
 const folder=await mkdtemp(path.join(tmpdir(),'loom-updates-'));
 t.after(()=>rm(folder,{recursive:true,force:true}));
 const zip=Buffer.from('bounded archive'),stream=()=>Readable.from([zip]);
 const candidate={...feed,size:zip.length,sha256:createHash('sha256').update(zip).digest('hex')};
 for(const bad of [{sha256:'f'.repeat(64)},{size:1},{size:zip.length+1}])await assert.rejects(stageRelease({...candidate,...bad},stream(),folder));
 assert.deepEqual(await readdir(folder),[]);
 let requested=0,staged,install=false,access;
 const native=new EventEmitter();
 native.setFeedURL=options=>{access=options;};
 native.checkForUpdates=()=>{requested++;};
 native.quitAndInstall=()=>{install=true;};
 const updater=new AppUpdates({native,build:{kind:'signed-notarized'},version:'0.1.0',arch:'arm64',platform:'darwin',
   load:async()=>candidate,stage:async selected=>staged=await stageRelease(selected,stream(),folder)});
 await Promise.all([updater.automaticCheck(),updater.automaticCheck()]);
 assert.equal(requested,1);
 assert.deepEqual(access,{url:staged.url});assert.equal(new URL(access.url).protocol,'file:');
 const local=JSON.parse(await readFile(new URL(access.url),'utf8'));
 assert.equal(local.sha256,candidate.sha256);assert.deepEqual(await readFile(new URL(local.url)),zip);
 native.emit('update-downloaded');await updater.automaticCheck();
 assert.equal(updater.status().state,'ready');assert.equal(requested,1);assert.equal(install,false);
});
test('an offline check retries without waiting six hours and does not erase the last success',async()=>{
 let calls=0,online=false;
 const updater=new AppUpdates({native:new EventEmitter(),build:{kind:'signed-notarized'},version:'2.1.1',platform:'darwin',
   load:async()=>{calls++;if(!online)throw Error('offline');return null;}});
 assert.equal((await updater.checkIfDue()).state,'failed');
 assert.equal(updater.status().lastChecked,null);
 online=true;
 const {lastChecked}=await updater.checkIfDue();
 assert.ok(lastChecked);
 await updater.checkIfDue();assert.equal(calls,2);
 online=false;await updater.check();
 assert.equal(updater.status().lastChecked,lastChecked);
 online=true;assert.equal((await updater.checkIfDue()).state,'current');assert.equal(calls,4);
});
