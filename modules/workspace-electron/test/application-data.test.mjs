import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp,readFile,readdir,rm} from 'node:fs/promises';
import {Readable} from 'node:stream';
import http from 'node:http';
import {tmpdir} from 'node:os';
import path from 'node:path';
import {crc32} from 'node:zlib';
import {FileCache} from '../src/cache.mjs';
import {applicationRoots,archivePage,archiveCacheKey,cachedArchiveMember,memberRevision} from '../src/application-data.mjs';
import {DocumentTabs} from '../renderer/tabs.js';
import {DirectoryTree} from '../renderer/tree-model.js';
import {sessionPage} from '../src/session-state.mjs';
import {downloadFileCopy} from '../src/file-download.mjs';
import {MainFiles} from '../src/transport.mjs';
import {BoxRoots} from '../src/box-roots.mjs';
import {ApplicationCatalogue} from '../src/application-views.mjs';
import {FileTree} from '../renderer/file-tree.js';

test('project Data navigation reveals its grouped source without scanning other allocations',async()=>{
  const requests=[],source={ref:'appdata_selected',parent_ref:'application-data',label:'Selected project'};
  const model=new DirectoryTree(async input=>{requests.push(input.root);return {entries:[],has_more:input.root==='application-data',next_cursor:'next'};});
  await FileTree.prototype.reveal.call({model,roots:()=>[source],render(){}},source.ref,'');
  assert.deepEqual(requests,['application-data','appdata_selected']);
  assert.equal(model.isExpanded('application-data',''),true);
  assert.equal(model.branch('application-data','').page.entries[0].root_ref,source.ref);
  assert.equal(model.branch('application-data','').page.next_cursor,'next');
});

const personal = {ref:'box',box_id:'box_personal',box_key:'personal',available:true};
const company = {ref:'box:box_company',box_id:'box_company',box_key:'company',available:true,read_only:true};
const descriptor = {ref:'appdata_a',source_kind:'application_data',read_only:true,available:true,
  project_id:'project_fixture',box_id:company.box_id,view_revision:'view-a'};

async function applicationServer(t, boxes = new BoxRoots([personal,company]), respond) {
  const dir=await mkdtemp(path.join(tmpdir(),'loom-app-http-')), socket=path.join(dir,'api.sock');
  const requests=[];
  const server=http.createServer((request,response)=>{
    const url=new URL(request.url,'http://fixture.invalid');
    requests.push(url);
    if(respond)return respond(url,response);
    response.end(JSON.stringify({ok:true,data:{}}));
  });
  await new Promise(resolve=>server.listen(socket,resolve));
  t.after(async()=>{
    await new Promise(resolve=>server.close(resolve));
    await rm(dir,{recursive:true,force:true});
  });
  const remote=new MainFiles(dir,{boxes});
  let lanes=0;
  remote.lane=async()=>{lanes++;return {socket,agent:false};};
  return {remote,requests,lanes:()=>lanes,socket,dir};
}

test('selected application reads bind one Box, project and view on every file route',async t=>{
  const {remote,requests}=await applicationServer(t);
  remote.setApplicationViews([descriptor]);
  const query={root:descriptor.ref,path:'a.zip'};
  for (const endpoint of ['entries','stat','content','archive-members','archive-content']) {
    await remote.json(endpoint, endpoint==='archive-content' ? {...query,member:'member_id',revision:'archive-revision'} : query);
    const request=requests.at(-1);
    assert.equal(request.pathname,`/v1/files/${endpoint}`);
    const params=request.searchParams;
    assert.deepEqual(params.getAll('box_id'),[company.box_id]);
    assert.equal(params.get('project_id'),descriptor.project_id);
    assert.equal(params.get('view_revision'),descriptor.view_revision);
    assert.equal(params.has('all_boxes'),false);
  }
  assert.equal(requests.at(-1).searchParams.get('member'),'member_id');
  assert.deepEqual(query,{root:descriptor.ref,path:'a.zip'});
  await remote.json('stat',{root:personal.ref});
  assert.deepEqual([...requests.at(-1).searchParams],[['root',personal.ref],['box_id',personal.box_id]]);
  await remote.json('application-data',{all_boxes:true});
  assert.deepEqual([...requests.at(-1).searchParams],[['all_boxes','true']]);
});

test('conflicting, missing and revoked application views fail before opening a transport lane',async t=>{
  const {remote,lanes}=await applicationServer(t);
  const stat=fields=>remote.api('/v1/files/stat',{root:descriptor.ref,...fields});
  remote.setApplicationViews([descriptor]);
  for (const query of [{box_id:personal.box_id},{project_id:'project_other'},{view_revision:'old'},
    {all_boxes:true},{box_key:personal.box_key},{box_id:[company.box_id]}]) {
    await assert.rejects(stat(query),/conflicts/);
  }
  await assert.rejects(remote.request('content',{root:descriptor.ref},{headers:{'X-Loom-Box':personal.box_id}}),/conflicts/);
  await assert.rejects(remote.request('content',{root:descriptor.ref},{method:'POST'}),/read-only/);
  remote.setApplicationViews([descriptor,{...descriptor,box_id:personal.box_id}]);
  await assert.rejects(stat(),/conflicting catalogue/);
  remote.setApplicationViews([]);
  await assert.rejects(stat(),/unavailable/);
  remote.setApplicationViews([{...descriptor,box_id:undefined}]);
  await assert.rejects(stat(),/registered Box owner/);
  remote.setApplicationViews([descriptor]);
  remote.boxes.replace([personal,{...company,available:false}]);
  await assert.rejects(stat(),/registered Box owner/);
  assert.equal(lanes(),0);
});

test('a verified legacy application in the legacy workspace carries its view without picking Personal',async t=>{
  const {remote,requests}=await applicationServer(t,new BoxRoots());
  remote.setApplicationViews([{...descriptor,box_id:undefined}]);
  await remote.json('stat',{root:descriptor.ref});
  assert.equal(requests[0].searchParams.get('view_revision'),descriptor.view_revision);
  assert.equal(requests[0].searchParams.has('box_id'),false);
  remote.boxes.replace([personal,company]);
  await assert.rejects(remote.json('stat',{root:descriptor.ref}),/registered Box owner/);
});

test('a queued application request never switches to a refreshed owner or revision',async t=>{
  const {remote,requests,socket}=await applicationServer(t);
  for (const change of [{box_id:personal.box_id},{view_revision:'view-b'}]) {
    let openLane;
    remote.lane=()=>new Promise(resolve=>{openLane=resolve;});
    remote.setApplicationViews([descriptor]);
    const pending=remote.json('stat',{root:descriptor.ref,path:'a.pdf'});
    assert.equal(typeof openLane,'function');
    remote.setApplicationViews([{...descriptor,...change}]);
    openLane({socket,agent:false});
    await assert.rejects(pending,/view changed/);
  }
  assert.equal(requests.length,0);
});

const bytes=Buffer.from('%PDF synthetic fixture');
const sameRevision='W/"file-revision"';
const fileInfo={kind:'file',name:'a.pdf',size:bytes.length,revision:sameRevision};
const zipSelection={id:'zip_0_fixture',name:'paper.pdf',archiveRevision:'W/"fixture-archive"'};

async function attachmentFixture(t,boxRoots) {
  const state={catalogue:{roots:[descriptor]},denied:false,interrupted:false};
  const f=await applicationServer(t,boxRoots,(url,response)=>{
    const json=data=>response.end(JSON.stringify({ok:true,data}));
    if(url.pathname.endsWith('/application-data'))return json(state.catalogue);
    if(state.denied) {
      response.statusCode=404;
      return response.end(JSON.stringify({ok:false,error:{code:'files.root_not_found',summary:'Application root unavailable'}}));
    }
    if(url.pathname.endsWith('/stat'))return json(fileInfo);
    if(url.pathname.endsWith('/archive-members'))return json({
      archive:{revision:zipSelection.archiveRevision},
      members:[{id:zipSelection.id,name:zipSelection.name,size:bytes.length,crc32:crc32(bytes)}],
    });
    response.setHeader('ETag',url.pathname.endsWith('/archive-content') ?
      memberRevision(zipSelection.archiveRevision,zipSelection.id) : sameRevision);
    response.setHeader('Content-Length',bytes.length);
    if (state.interrupted) {
      response.write(bytes.subarray(0,5),()=>response.destroy());
    } else {
      response.end(bytes);
    }
  });
  const cacheDirectory=path.join(f.dir,'cache'),cache=new FileCache(cacheDirectory);
  await cache.init();
  const catalogue=new ApplicationCatalogue(f.remote);
  return {...f,cacheDirectory,cache,catalogue,state};
}

test('opening caches an exact view, preserves its disconnected copy and rejects a withdrawn view',async t=>{
  const {catalogue,remote,cache,cacheDirectory,requests,state}=await attachmentFixture(t);
  const {roots:[root]}=await catalogue.read({project:descriptor.project_id});
  assert.equal(requests[0].searchParams.get('all_boxes'),'true');
  assert.equal(requests[0].searchParams.get('project_id'),descriptor.project_id);
  const source=catalogue.file(cache,root.ref,'a.pdf');
  const opened=await source.open(false);
  const stored=await source.fetch(opened.metadata);
  assert.deepEqual(await readFile(stored.diskPath),bytes);
  assert.equal(cache.get(descriptor.ref,'a.pdf'),null);
  const archive=catalogue.file(cache,root.ref,'a.zip');
  const page=await archive.archivePage();
  const member=await archive.member(page.entries[0].member,false);
  assert.deepEqual(await readFile(member.cached.diskPath),bytes);
  assert.equal(requests.at(-1).searchParams.get('box_id'),descriptor.box_id);

  const restoredCache=new FileCache(cacheDirectory);
  await restoredCache.init();
  const restored=new ApplicationCatalogue(remote), saved=catalogue.savedRoots();
  restored.restore(saved);
  const restoredFile=restored.file(restoredCache,root.ref,'a.pdf');
  const retained=await restoredFile.open(true);
  assert.equal(retained.offline,true);
  assert.deepEqual(await readFile(retained.cached.diskPath),bytes);
  assert.equal((await restored.file(restoredCache,root.ref,'a.zip').member(zipSelection,true)).offline,true);

  const lane=remote.lane;
  remote.lane=async()=>{throw Error('Main connection unavailable.');};
  assert.equal((await restoredFile.open(false)).offline,true);
  remote.lane=lane;
  state.denied=true;
  await assert.rejects(restoredFile.open(false),/root unavailable/);
  await assert.rejects(restoredFile.open(true),/view changed/);
  assert.throws(()=>restored.file(restoredCache,root.ref,'a.pdf'),/unavailable/);
  assert.deepEqual(await readFile(stored.diskPath),bytes);
  assert.deepEqual(await readFile(member.cached.diskPath),bytes);
});

test('both directions of a Box transfer keep the same provider ref and ETag in separate selections',async t=>{
  const {catalogue,cache,state}=await attachmentFixture(t);
  const {roots:[first]}=await catalogue.read();
  const companyFile=catalogue.file(cache,first.ref,'a.pdf');
  const original=await companyFile.fetch((await companyFile.open(false)).metadata);
  state.catalogue={roots:[{...descriptor,box_id:personal.box_id}]};
  const {roots:[second]}=await catalogue.read();
  assert.notEqual(first.ref,second.ref);
  assert.throws(()=>catalogue.file(cache,first.ref,'a.pdf'),/no longer available/);
  assert.throws(()=>companyFile.cached(sameRevision),/view changed/);
  assert.throws(()=>catalogue.file(cache,second.ref,'a.pdf',{view_revision:'old'}),/conflicts/);
  const personalFile=catalogue.file(cache,second.ref,'a.pdf');
  assert.equal((await personalFile.open(false)).cached,null);
  const other=await personalFile.fetch(fileInfo);
  assert.notEqual(other.diskPath,original.diskPath);
  state.catalogue={roots:[descriptor]};
  assert.equal((await catalogue.read()).roots[0].ref,first.ref);
  assert.throws(()=>personalFile.cached(sameRevision),/view changed/);
  assert.equal((await catalogue.file(cache,first.ref,'a.pdf').open(true)).cached.diskPath,original.diskPath);
});

test('a partial catalogue requires positive confirmation and a complete omission withdraws the selection',async t=>{
  const {catalogue,cache,state}=await attachmentFixture(t);
  const {roots:[root]}=await catalogue.read();
  const source=catalogue.file(cache,root.ref,'a.pdf');
  await source.fetch((await source.open(false)).metadata);
  state.catalogue={roots:[{...descriptor,ref:'appdata_other'}],next_cursor:100};
  await catalogue.read();
  await assert.rejects(source.open(true),/Confirm this application view/);
  assert.equal((await source.open(false)).metadata.revision,sameRevision);
  assert.equal((await source.open(true)).offline,true);
  state.catalogue={roots:[]};
  await catalogue.read({project:descriptor.project_id});
  await assert.rejects(source.open(true),/view changed/);
  assert.throws(()=>catalogue.file(cache,root.ref,'a.pdf'),/no longer available/);
});

test('conflicting paged owners cannot rebind a selected attachment',async t=>{
  const {catalogue,cache,state}=await attachmentFixture(t);
  state.catalogue.next_cursor=100;
  const {roots:[root]}=await catalogue.read();
  const source=catalogue.file(cache,root.ref,'a.pdf');
  state.catalogue={roots:[{...descriptor,box_id:personal.box_id}]};
  const {roots:[second]}=await catalogue.read({cursor:100});
  assert.equal(second.available,false);
  await assert.rejects(source.open(true),/view changed/);
  assert.throws(()=>catalogue.file(cache,second.ref,'a.pdf'),/unavailable/);
  assert.equal((await catalogue.read({cursor:200})).roots[0].available,false);
  const {roots:[updated]}=await catalogue.read();
  assert.equal(updated.ref,second.ref);
  assert.equal((await catalogue.file(cache,updated.ref,'a.pdf').open(false)).metadata.revision,sameRevision);
});

test('a same-ref conflict in one catalogue stays unavailable until a fresh observation',async t=>{
  const {catalogue,cache,state}=await attachmentFixture(t);
  state.catalogue={roots:[descriptor,{...descriptor,box_id:personal.box_id},descriptor]};
  const {roots:[root]}=await catalogue.read();
  assert.equal(root.available,false);
  assert.throws(()=>catalogue.file(cache,root.ref,'a.pdf'),/conflicting catalogue/);
  state.catalogue={roots:[descriptor]};
  assert.equal((await catalogue.read()).roots[0].available,true);
});

test('an old unqualified legacy copy is readable only with its original verified view',async t=>{
  const {catalogue,cache,remote}=await attachmentFixture(t,new BoxRoots());
  const hash='1'.repeat(64),legacy={...descriptor,view_revision:'sha256:'+hash,box_id:undefined};
  const revision=`W/"${hash}-15-a"`;
  catalogue.restore([legacy]);
  const old=await cache.fetch(legacy.ref,'a.pdf',{...fileInfo,revision},()=>Readable.from([bytes]));
  const original=catalogue.file(cache,legacy.ref,'a.pdf');
  assert.equal((await original.open(true)).cached.diskPath,old.diskPath);
  remote.boxes.replace([personal,company]);
  catalogue.workspaceChanged();
  catalogue.merge([{...legacy,box_id:company.box_id}],{});
  const [registered]=catalogue.roots();
  await assert.rejects(catalogue.file(cache,registered.ref,'a.pdf').open(true),/not cached/);
  assert.throws(()=>catalogue.file(cache,legacy.ref,'a.pdf'),/no longer available/);
  remote.boxes.replace(undefined);
  catalogue.workspaceChanged();
  assert.throws(()=>catalogue.file(cache,registered.ref,'a.pdf'),/unavailable/);
  catalogue.merge([{...legacy,view_revision:'sha256:'+'2'.repeat(64)}],{});
  await assert.rejects(catalogue.file(cache,catalogue.roots()[0].ref,'a.pdf').open(true),/not cached/);
  assert.deepEqual(await readFile(old.diskPath),bytes);
});

test('exports recheck a selected attachment after user delay; interrupted downloads publish no copy',async t=>{
  const {catalogue,cache,dir,state}=await attachmentFixture(t);
  const {roots:[root]}=await catalogue.read();
  const source=catalogue.file(cache,root.ref,'a.pdf');
  const selected=await source.open(false);
  const incomplete=path.join(dir,'incomplete.pdf');
  state.interrupted=true;
  await assert.rejects(source.exportCopy({...selected,output:incomplete,verifyDestination:async()=>{}}));
  assert.equal((await readdir(dir)).some(name=>name.endsWith('.partial')||name==='incomplete.pdf'),false);
  await assert.rejects(source.fetch(selected.metadata));
  assert.equal(source.cached(sameRevision),null);
  state.interrupted=false;

  const archive=catalogue.file(cache,root.ref,'a.zip'), member=await archive.member(zipSelection,false);
  const output=path.join(dir,'saved.pdf');
  await archive.exportCopy({...member,output,verifyDestination:async()=>{}});
  assert.deepEqual(await readFile(output),bytes);
  const offline=await archive.member(zipSelection,true), cancelled=path.join(dir,'withdrawn.pdf');
  let destinationChecks=0;
  await assert.rejects(archive.exportCopy({...offline,output:cancelled,verifyDestination:async()=>{
    if(++destinationChecks===2) {
      state.catalogue={roots:[{...descriptor,view_revision:'view-b'}]};
      await catalogue.read();
    }
  }}),/view changed/);
  assert.equal((await readdir(dir)).some(name=>name.endsWith('.partial')||name==='withdrawn.pdf'),false);
  assert.deepEqual(await readFile(member.cached.diskPath),bytes);
});

test('application catalogue is explicitly read-only',async()=>{
  await assert.rejects(()=>applicationRoots({json:async()=>({data:{roots:[{ref:'box',read_only:false}]}})}));
  const page=await applicationRoots({json:async()=>({data:{roots:[{ref:'appdata_test',read_only:true,source_kind:'application_data'}]}})});
  assert.equal(page.roots[0].parent_ref,'application-data');
  const fixture={json:async()=>({data:{roots:[descriptor]}})};
  await assert.rejects(applicationRoots(fixture,{project:'project_other'}),/Invalid application data source/);
  await assert.rejects(applicationRoots(fixture,{selection:{box_id:personal.box_id}}),/Invalid application data source/);
});
test('allocation and archive-member tree rows retain distinct identities',()=>{
  const tree=new DirectoryTree(()=>{});
  const group=tree.remember('application-data','',{entries:[{name:'A',root_ref:'appdata_a',relative_path:''},{name:'B',root_ref:'appdata_b',relative_path:''}]});assert.equal(group.entries.length,2);
  const zip=tree.remember('appdata_a','a.zip',{entries:[{name:'One',relative_path:'a.zip',member:{id:'one'}},{name:'Two',relative_path:'a.zip',member:{id:'two'}}]});assert.equal(zip.entries.length,2);
});
test('selected ZIP member is verified before cache publication; corruption is rejected',async()=>{
  const dir=await mkdtemp(path.join(tmpdir(),'loom-app-data-'));
  try{
    const cache=new FileCache(dir),bytes=Buffer.from('%PDF-1.7\nattachment'),revision='W/"archive-a"',selected={id:'zip_0_abc',name:'paper.pdf',archiveRevision:revision};await cache.init();
    let downloads=0;
    const remote={json:async()=>({data:{archive:{revision},members:[{...selected,size:bytes.length,crc32:crc32(bytes)}]}}),request:async()=>{downloads++;const stream=Readable.from([bytes]);stream.headers={etag:memberRevision(revision,selected.id)};return stream;}};
    const result=await cachedArchiveMember(remote,cache,'appdata_a','a.zip',selected);assert.deepEqual(await readFile(result.cached.diskPath),bytes);
    await cachedArchiveMember(remote,cache,'appdata_a','a.zip',selected);assert.equal(downloads,1);
    assert.notEqual(archiveCacheKey('a.zip',selected),archiveCacheKey('b.zip',selected));
    const offline=await cachedArchiveMember(null,cache,'appdata_a','a.zip',selected,{offline:true});assert.equal(offline.offline,true);
    await assert.rejects(()=>cachedArchiveMember(remote,cache,'appdata_a','a.zip',{...selected,archiveRevision:'old'}),/changed/);
    remote.request=async()=>{const stream=Readable.from([Buffer.alloc(bytes.length)]);stream.headers={etag:memberRevision(revision,selected.id)};return stream;};
    await assert.rejects(()=>cachedArchiveMember(remote,cache,'appdata_b','a.zip',selected),/checksum/);assert.equal(cache.get('appdata_b',archiveCacheKey('a.zip',selected)),null);
    const page=await archivePage(remote,'appdata_a','a.zip');assert.equal(page.entries[0].relative_path,'a.zip');assert.equal(page.entries[0].member.name,'paper.pdf');
  }finally{await rm(dir,{recursive:true,force:true});}
});
test('tabs and restored sessions distinguish two members of the same real archive path',()=>{
  const tabs=new DocumentTabs(),a={root:'appdata_a',path:'a.zip',member:{id:'first',name:'one.pdf',archiveRevision:'W/"a"'}},b={...a,member:{...a.member,id:'second',name:'two.pdf'}};
  tabs.open(a);tabs.open(b);assert.equal(tabs.items.size,2);assert.equal(tabs.target(-1).member.id,'first');assert.equal(tabs.get(a.root,a.path,a.member),a);
  assert.deepEqual(sessionPage({kind:'file',...b}).member,b.member);assert.equal(sessionPage({kind:'file',...b,member:{...b.member,id:'../bad'}}),null);
});
test('explicit single-file download preserves existing destinations and rejects partial bytes',async()=>{
  const dir=await mkdtemp(path.join(tmpdir(),'loom-download-'));try{
    const output=path.join(dir,'one.pdf'),metadata={size:4,revision:'test'};
    await downloadFileCopy({output,metadata,load:async()=>Readable.from([Buffer.from('file')])});assert.equal(await readFile(output,'utf8'),'file');
    await assert.rejects(()=>downloadFileCopy({output,metadata,load:async()=>Readable.from([Buffer.from('oops')])}),/already exists/);
    await assert.rejects(()=>downloadFileCopy({output:path.join(dir,'partial'),metadata,load:async()=>Readable.from([Buffer.from('x')])}),/incomplete/);
  }finally{await rm(dir,{recursive:true,force:true});}
});
