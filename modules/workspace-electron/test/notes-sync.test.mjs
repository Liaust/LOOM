import test from 'node:test';
import assert from 'node:assert/strict';
import { PassThrough } from 'node:stream';
import { mkdtemp, rm, readFile, writeFile, lstat, mkdir, rename } from 'node:fs/promises';
import path from 'node:path';
import os from 'node:os';
import { NotesSync,watchDirectories } from '../src/notes-sync.mjs';
import { digest,LocalFiles,assertMovePaths } from '../src/local-files.mjs';
import { placeAcceptedPath } from '../src/local-placement.mjs';
import {BoxRoots} from '../src/box-roots.mjs';

function owner(root = 'box') {
  const files=new Map([['Notes/one.md',{text:'original',id:'file_one',version:1}]]),receipts=new Map();
  let offline=false,lost=false,submitted=[];
  const snapshot=(p,f)=>({root,path:p,file:{file_id:f.id,relative_path:p,collection_id:'notes',...(f.pathVersion?{path_version:f.pathVersion}:{}),
    ...(f.directory?{entry_kind:'directory'}:{})},base_id:`base_${f.version}`,generation:'generation',hash:`sha256:${digest(Buffer.from(f.text))}`,exists:!f.deleted,text:f.text});
  return {
    files,receipts,submitted,
    set offline(value){offline=value},set lost(value){lost=value},
    async json(endpoint,query,options={}) {
      if(offline)throw Error('Network unavailable');
      if(endpoint==='entries')return {data:{entries:[...files].filter(([p,f])=>!f.deleted&&p.startsWith(query.path+'/')).slice(0,1).map(([p])=>({relative_path:p})),has_more:false}};
      assert.equal(endpoint,'note');
      if(options.method!=='POST'){
        const f=files.get(query.path)||{text:'',id:'new_file',version:0,deleted:true,directory:query.directory==='true'};return {data:snapshot(query.path,f)};
      }
      const r=options.body;submitted.push(structuredClone(r));
      if(receipts.has(r.operation_id))return {data:receipts.get(r.operation_id)};
      const f=files.get(r.path)||{text:'',id:'new_file',version:0,deleted:true};
      const identity={root:r.root,operation_id:r.operation_id,...(query.box_id?{box_id:query.box_id}:{})};
      if(r.file_id!==f.id||r.base_id!==`base_${f.version}`)return {data:{...identity,state:'conflict',reason:'Source changed'}};
      const destination=r.target||r.path;
      if(r.kind==='rename'&&files.has(destination))return {data:{...identity,state:'conflict',reason:'Destination exists'}};
      const next={...f,text:r.kind==='edit'?r.text:r.kind==='delete'?'':f.text,version:f.version+1,
        pathVersion:(f.pathVersion??0)+(r.kind!=='edit'||r.directory?1:0),directory:r.directory,deleted:r.kind==='delete'};
      if(r.kind==='rename')files.delete(r.path);files.set(destination,next);
      const note=snapshot(destination,next);if(next.deleted)note.file.deleted=true;
      const result={...identity,state:'accepted',note};receipts.set(r.operation_id,result);
      if(lost){lost=false;throw Error('Connection lost after commit')};return {data:result};
    },
  };
}
test('root watch events use the same parent identity as root-level working files',()=>{
  assert.deepEqual(watchDirectories(['','Notes']),['.','Notes']);
});
test('no-change, case and Unicode aliases and overlapping folders are refused before journal insertion',async t=>{
  const {client,remote}=await fixture(t);
  for(const [from,to,directory] of [['Notes/one.md','notes/ONE.md',false],['Notes/Caf\u00e9','Notes/Cafe\u0301',true],['Notes/folder','notes/FOLDER/child',true],['Notes/parent/child','notes/parent',true]]) {
    assert.throws(()=>assertMovePaths(from,to,directory),/different.*destination/);
    await assert.rejects(()=>client.mutate({root:'box',path:from,target:to,operation:'rename',directory}),/different.*destination/);
  }
  assert.equal(client.activity().length,0);assert.equal(remote.submitted.length,0);
});
test('permanent source rejection holds the immutable request without repeated submissions or data loss',async t=>{
  const {client,remote,directory}=await fixture(t),r=await client.adopt('box','Notes/one.md');
  const json=remote.json.bind(remote);let attempts=0,request;
  remote.json=async(endpoint,query,options)=>{
    if(options?.method==='POST'){attempts++;request=structuredClone(options.body);throw Object.assign(Error('Choose a distinct destination'),{status:422});}
    return json(endpoint,query,options);
  };
  await client.mutate({root:'box',path:r.path,target:'Notes/two.md',operation:'rename'});await client.running;
  assert.equal(r.held,true);assert.equal(client.activity()[0].status,'held');assert.equal(client.retryTimer,undefined);
  await client.pump();assert.equal(attempts,1);assert.equal(await readFile(path.join(client.root,r.localPath),'utf8'),'original');
  assert.equal(remote.files.get(r.path).text,'original');await client.close();
  const restored=new NotesSync(directory,remote);await restored.init();t.after(()=>restored.close());await restored.pump();
  assert.equal(attempts,1);const op=JSON.parse(restored.db.prepare('SELECT record FROM native_operations WHERE id=?').get(request.operation_id).record);
  assert.deepEqual(op.request,request);assert.equal(op.state,'held');
});
test('old directory holds stay visible after newer accepted activity',async t=>{
  const {client}=await fixture(t);
  client.insertOp({id:'old-folder-hold',fileKey:'folder',root:'box',path:'Notes/folder',target:'Notes/FOLDER',directory:true,kind:'rename',state:'held',reason:'Choose a distinct destination'});
  for(let i=0;i<60;i++)client.insertOp({id:`accepted-${i}`,fileKey:'note',root:'box',path:'Notes/one.md',kind:'edit',state:'accepted'});
  const items=client.activity('box');assert.equal(items.length,50);
  assert.equal(items[0].id,'old-folder-hold');assert.equal(items[0].directory,true);
  assert.equal(client.inspect(items[0].id).summary.includes('State: held'),true);
});

async function invalidFolderFixture(t,{duplicate=false}={}){
  const f=await fixture(t),{client,remote}=f;
  await client.mutate({root:'box',path:'Notes',name:'folder',operation:'create_folder'});await client.running;
  const r=client.get('box','Notes/folder'),json=remote.json.bind(remote);
  remote.json=async(endpoint,query,options)=>{
    if(options?.body?.kind==='rename'&&options.body.directory&&options.body.target.startsWith(options.body.path+'/'))throw Object.assign(Error('Invalid overlapping directory move'),{status:422,code:'files.note_invalid_operation'});
    const result=await json(endpoint,query,options);
    if(endpoint==='note'&&query?.directory)result.data.file.entry_kind='directory';return result;
  };
  const op=client.queue(r,'rename','',`${r.path}/folder`,{mainFirst:true});
  const copy=duplicate?client.queue(r,'rename','',`${r.path}/folder`,{mainFirst:true}):null;
  await client.pump();assert.equal(r.held,true);
  const saved=JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(op.id).record);
  return {...f,r,op:saved,copy};
}
test('keep-in-place review cancels duplicate invalid moves but preserves child content and pending edits across restart',async t=>{
  const {client,remote,r,op,copy,directory}=await invalidFolderFixture(t,{duplicate:true});
  remote.files.set('Notes/folder/child.md',{id:'child',text:'original child',version:1});
  const child=await client.adopt('box','Notes/folder/child.md'),json=remote.json.bind(remote);let childOffline=true;
  remote.json=async(endpoint,query,options)=>{if(childOffline&&options?.body?.file_id==='child')throw Error('Network unavailable');return json(endpoint,query,options);};
  await client.save('box',child.path,'unsent child edit',(await client.read(child)).base);await client.running;
  const inode=r.diskIdentity,original=structuredClone(op.request);
  const review=await client.keepFolderHere({id:op.id});assert.equal(review.can_cancel,true);assert.match(review.summary,/requests to cancel: 2/);assert.equal(client.activitySummary().counts.held,1);
  const result=await client.keepFolderHere({id:op.id,confirm:true});await client.running;
  assert.deepEqual(result.cancelled,[op.id,copy.id]);assert.equal(r.diskIdentity,inode);assert.equal(r.path,'Notes/folder');assert.equal(r.pathOperation,undefined);assert.equal(r.pending,false);assert.equal(r.held,false);
  assert.equal(remote.files.get('Notes/folder').deleted,false);assert.equal(remote.files.has('Notes/folder/folder'),false);
  assert.equal((await client.read(child)).text,'unsent child edit');assert.equal(child.pending,true);assert.equal(remote.files.get(child.path).text,'original child');
  const saved=JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(op.id).record);assert.equal(saved.state,'cancelled');assert.deepEqual(saved.request,original);assert.equal(saved.cancellation.previousState,'held');
  assert.equal(client.pendingHistory({root:'box'}).some(v=>v.id===op.id||v.id===copy.id),false);
  await client.close();const restored=new NotesSync(directory,remote);await restored.init();t.after(()=>restored.close());
  assert.equal((await restored.keepFolderHere({id:op.id,confirm:true})).status,'already_cancelled');assert.equal(restored.get('box',r.path).held,false);
  childOffline=false;await restored.pump();assert.equal(remote.files.get(child.path).text,'unsent child edit');assert.equal(restored.get('box',child.path).pending,false);
});
test('keep-in-place cancellation releases an unsealed same-folder edit without rewriting the rejected request',async t=>{
  const {client,remote,r,op}=await invalidFolderFixture(t);
  r.held=false;const edit=client.queue(r,'edit','');r.held=true;client.persist(r);
  assert.equal(edit.predecessor,op.id);assert.equal(edit.request,undefined);
  await client.keepFolderHere({id:op.id,confirm:true});await client.running;
  assert.equal(r.pending,false);assert.equal(r.held,false);assert.equal(remote.receipts.get(edit.id).state,'accepted');
  assert.equal(JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(op.id).record).state,'cancelled');
});
test('keep-in-place refuses ambiguous placement, source replacement and missing permanent rejection',async t=>{
  for(const cause of ['placement','source','rejection'])await t.test(cause,async t=>{
    const {client,remote,r,op}=await invalidFolderFixture(t),json=remote.json.bind(remote);
    if(cause==='placement'){op.placement.stage='linked';client.saveOp(op);}
    if(cause==='source')remote.files.get(r.path).id='replacement';
    if(cause==='rejection')remote.json=async(e,q,o)=>{if(o?.method==='POST')throw Object.assign(Error('Main unavailable'),{status:503});return json(e,q,o);};
    await assert.rejects(()=>client.keepFolderHere({id:op.id,confirm:true}));assert.equal(r.held,true);assert.equal(r.pathOperation.id,op.id);
    assert.equal(JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(op.id).record).state,'held');assert.equal(remote.files.get(r.path).deleted,false);
  });
});
test('failed cancellation journal commit preserves both the saved move and live folder hold',async t=>{
  const {client,r,op}=await invalidFolderFixture(t),before=structuredClone(r),persist=client.persist.bind(client);
  client.persist=()=>{throw Error('Journal unavailable');};
  await assert.rejects(()=>client.keepFolderHere({id:op.id,confirm:true}),/Journal unavailable/);client.persist=persist;
  assert.deepEqual(r,before);assert.equal(JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(op.id).record).state,'held');
});
test('missing source parents retire unchanged copies only after an independent Files absence',async t=>{
 const {client,remote}=await fixture(t);const record=await client.adopt('box','Notes/one.md'),json=remote.json.bind(remote);let sourceExists=false;
 remote.json=async(endpoint,query,options)=>{if(endpoint==='stat'){if(sourceExists)return {data:{kind:'file'}};throw Object.assign(Error('not found'),{status:404,code:'files.not_found'});}if(endpoint==='note'&&options?.method!=='POST')throw Object.assign(Error('parent missing'),{status:404,code:'files.note_not_found'});return json(endpoint,query,options);};
 sourceExists=true;await assert.rejects(()=>client.refresh(record.path),/parent missing/);assert.equal(record.deleted,undefined);
 sourceExists=false;await client.refresh(record.path);assert.equal(record.deleted,true);assert.equal(client.byID.get(record.id).text,'original');assert.equal(remote.submitted.length,0);
});
test('a concurrent local edit never resurrects a deleted Main file',async t=>{
 const {client,remote}=await fixture(t);const record=await client.adopt('box','Notes/one.md');for(const w of client.watchers.values())w.close();client.watchers.clear();await writeFile(path.join(client.root,record.localPath),'unsent local edit');remote.files.get(record.path).deleted=true;
 await client.refresh(record.path);assert.equal(record.held,true);assert.match(record.refreshReview.reason,/local copy has changed/);assert.equal(await readFile(path.join(client.root,record.localPath),'utf8'),'unsent local edit');assert.equal(remote.submitted.length,0);
});
async function fixture(t, options = {}) {
  const directory=await mkdtemp(path.join(os.tmpdir(),'loom-native-'));const remote=owner();const client=new NotesSync(directory,remote,options);
  await client.init();t.after(async()=>{await client.close();await rm(directory,{recursive:true,force:true})});return {directory,remote,client};
}
test('a capture-aborted active watch restarts even when its path signature is unchanged',async t=>{
  const {client,remote}=await fixture(t);await client.adopt('box','Notes/one.md');
  remote.request=async()=>{};client.watchActive=true;client.watchSignature='["Notes"]';client.watchActiveAbort=new AbortController();client.watchActiveAbort.abort();
  let restarted=false;client.openWatch=async()=>{restarted=true;};client.startWatch();await new Promise(r=>setTimeout(r,130));assert.equal(restarted,true);
});
test('explicit source extensions create, rename and save without an appended md suffix', async t => {
  const { client, remote } = await fixture(t);
  const created = await client.mutate({root:'box',path:'Notes',name:'script.py',operation:'create_note',text:'print(1)'}); await client.running;
  assert.equal(created.path, 'Notes/script.py');
  await client.mutate({root:'box',path:created.path,name:'script.ts',operation:'rename'}); await client.running;
  const r=client.get('box','Notes/script.ts'); await client.save('box',r.path,'console.log(2)',(await client.read(r)).base); await client.running;
  assert.equal(remote.files.get(r.path).text,'console.log(2)');
  assert.equal(remote.files.has('Notes/script.py.md'),false);
  assert.equal((await client.mutate({root:'box',path:'Notes',name:'Meeting',operation:'create_note'})).path,'Notes/Meeting.md'); await client.running;
});

async function treeFixture(t) {
  const moveDirectory=async(local,p)=>{const from=path.join(local.root,p.from),to=path.join(local.root,p.to);const source=await lstat(from).catch(()=>null);if(source){await mkdir(path.dirname(to),{recursive:true});await rename(from,to);}const result=await lstat(to);assert.equal(`${result.dev}:${result.ino}`,p.identity);};
  const value=await fixture(t,{moveDirectory}),{client,remote}=value;
  remote.files.set('Notes/folder/a.py',{text:'print(1)',id:'code',version:1});
  remote.files.set('Notes/folder/asset.pdf',{text:'opaque asset',id:'asset',version:1});
  const json=remote.json.bind(remote); const requests=[]; let lose=false, pause;
  remote.json=async(endpoint,query,options)=>{
    if(endpoint!=='tree-move')return json(endpoint,query,options);
    const body=options.body; requests.push(structuredClone(body));
    const receipt={operation_id:body.operation_id,from:body.from,to:body.to,plan_hash:'exact-plan',entries:3,bytes:21,state:body.confirm?'accepted':'preview'};
    if(body.confirm){
      if(pause)await pause;
      if(!remote.receipts.has(body.operation_id))for(const [name,file] of [...remote.files])if(name===body.from||name.startsWith(body.from+'/')){remote.files.delete(name);remote.files.set(body.to+name.slice(body.from.length),{...file,version:file.version+1});}
      remote.receipts.set(body.operation_id,receipt);if(lose){lose=false;throw Error('Lost tree receipt');}
    }
    return {data:receipt};
  };
  return {...value,requests,setLost:()=>{lose=true;},setPause:promise=>{pause=promise;},moveDirectory};
}

test('populated folder preview moves Main first and follows existing local files without downloading remote assets', async t=>{
  const {client,remote,requests}=await treeFixture(t);const r=await client.adopt('box','Notes/folder/a.py');
  const preview=await client.mutate({root:'box',path:'Notes/folder',operation:'rename',target:'Notes/moved',directory:true});
  assert.equal(preview.status,'preview');assert.equal(remote.files.has('Notes/folder/a.py'),true);
  await client.trees.confirm(preview.operation_id);await client.running;
  assert.equal(client.get('box','Notes/moved/a.py').id,r.id);assert.equal((await client.read(r)).text,'print(1)');
  assert.equal(remote.files.has('Notes/moved/asset.pdf'),true);await assert.rejects(()=>lstat(path.join(client.root,'box/Notes/moved/asset.pdf')),/ENOENT/);
  assert.equal(client.inspect(preview.operation_id).summary.includes('Local handover: complete'),true);
  assert.equal(requests.length,2);await client.save('box',r.path,'print(2)',(await client.read(r)).base);await client.running;
  assert.equal(remote.files.get(r.path).text,'print(2)');
});

test('lost folder receipt and restart preserve the same move request without recreating the old local path', async t=>{
  const {client,remote,directory,setLost,requests,moveDirectory}=await treeFixture(t);await client.adopt('box','Notes/folder/a.py');
  const preview=await client.mutate({root:'box',path:'Notes/folder',operation:'rename',target:'Notes/moved',directory:true});setLost();
  await client.trees.confirm(preview.operation_id);await client.running;await client.close();
  const restored=new NotesSync(directory,remote,{moveDirectory});await restored.init();t.after(()=>restored.close());await restored.pump();
  assert.deepEqual(requests[1],requests[2]);assert.equal(restored.get('box','Notes/moved/a.py').pending,false);
  await assert.rejects(()=>lstat(path.join(restored.root,'box/Notes/folder')),/ENOENT/);
});

test('folder moves refuse pending edits and keep a local destination collision after Main acceptance', async t=>{
  const {client,remote,setPause}=await treeFixture(t);const r=await client.adopt('box','Notes/folder/a.py');
  remote.offline=true;await client.save('box',r.path,'pending',(await client.read(r)).base);await client.running;
  await assert.rejects(()=>client.trees.preview('Notes/folder','Notes/moved'),/pending edits/);remote.offline=false;await client.pump();
  const preview=await client.trees.preview('Notes/folder','Notes/moved');let release;setPause(new Promise(resolve=>release=resolve));
  await client.trees.confirm(preview.operation_id);await mkdir(path.join(client.root,'box/Notes/moved'));await writeFile(path.join(client.root,'box/Notes/moved/unrelated.txt'),'preserve');
  release();await client.running;
  assert.equal(remote.files.has('Notes/moved/a.py'),true);
  // The production helper refuses this race; this fixture uses an occupied
  // destination to exercise the same OS-level refusal without deleting bytes.
  assert.equal(await readFile(path.join(client.root,'box/Notes/moved/unrelated.txt'),'utf8'),'preserve');
  assert.equal(client.activity()[0].status,'local_recovery');assert.equal(client.get('box','Notes/folder/a.py'),r);
});
test('dismissed previews keep their plans and files, survive restart, and cannot later be confirmed',async t=>{
 const {client,remote,directory,requests,moveDirectory}=await treeFixture(t);await client.adopt('box','Notes/folder/a.py');
 const preview=await client.trees.preview('Notes/folder','Notes/wrong'),request=structuredClone(client.trees.get(preview.operation_id).request);
 assert.match(client.inspect(preview.operation_id).summary,/Local handover: not requested/);
 await client.trees.dismiss(preview.operation_id,{root:'box'});await client.trees.dismiss(preview.operation_id,{root:'box'});
 assert.equal(requests.length,1);assert.deepEqual(client.trees.get(preview.operation_id).request,request);
 assert.equal((await client.read(client.get('box','Notes/folder/a.py'))).text,'print(1)');assert.ok(remote.files.has('Notes/folder/a.py'));
 await assert.rejects(()=>client.trees.confirm(preview.operation_id),/dismissed/);
 await client.close();const restored=new NotesSync(directory,remote,{moveDirectory});await restored.init();t.after(()=>restored.close());await restored.pump();
 assert.equal(restored.trees.get(preview.operation_id).state,'cancelled');assert.equal(requests.length,1);
});
test('confirming a replacement folder preview supersedes only unconfirmed moves for the same source and Box',async t=>{
 const {client}=await treeFixture(t);await client.adopt('box','Notes/folder/a.py');
 const old=await client.trees.preview('Notes/folder','Notes/typo');
 const foreign={...client.trees.get(old.operation_id),id:'foreign-preview',root:'box:company'};client.insertOp(foreign);
 const other={...client.trees.get(old.operation_id),id:'other-preview',path:'Other'};client.insertOp(other);
 const next=await client.trees.preview('Notes/folder','Notes/correct');await client.trees.confirm(next.operation_id);await client.running;
 assert.equal(client.trees.get(old.operation_id).cancellation.supersededBy,next.operation_id);
 assert.equal(client.trees.get(foreign.id).state,'preview');assert.equal(client.trees.get(other.id).state,'preview');
 await assert.rejects(()=>client.trees.dismiss(next.operation_id),/unconfirmed/);
});
test('failed previews are retained as cancelled rather than a false pending request',async t=>{
 const {client,remote}=await treeFixture(t);remote.json=async()=>{throw Error('Connection lost during preview');};
 await assert.rejects(()=>client.trees.preview('Notes/folder','Notes/moved'),/Connection lost/);
 assert.equal(client.activitySummary().counts.cancelled,1);assert.equal(client.activitySummary().counts.queued,undefined);
});
test('old queued operations and previews remain visible before the recent accepted window',async t=>{
 const {client}=await fixture(t);
 client.insertOp({id:'old-queued',fileKey:'one',root:'box',path:'Notes/one.md',kind:'edit',state:'queued'});
 client.insertOp({id:'old-preview',fileKey:'tree',root:'box',path:'Notes/folder',kind:'tree_move',state:'preview',placement:{stage:'waiting'}});
 for(let i=0;i<60;i++)client.insertOp({id:`new-accepted-${i}`,fileKey:'one',root:'box',path:'Notes/one.md',kind:'edit',state:'accepted'});
 assert.deepEqual(client.activity('box').slice(0,2).map(v=>v.id),['old-queued','old-preview']);
});

async function archivedFixture(t){
 const boxes=new BoxRoots([{box_id:'personal',box_key:'personal',root_ref:'box',root_path:'/main/box',primary:true}]);
 const f=await fixture(t,{boxes}),{client,remote}=f,relative='Projects/old/notes/one.md';
 remote.files.set(relative,{id:'old-file',version:1,text:'original'});const r=await client.adopt('box',relative);
 remote.offline=true;for(const text of ['first edit','second edit','final local text']){await client.save('box',relative,text,(await client.read(r)).base);await client.running;}
 remote.offline=false;const json=remote.json.bind(remote);
 remote.json=async(endpoint,query,options)=>{
   if(endpoint==='stat'){if(query.root==='storage')return {data:{kind:'file',revision:'archive-revision'}};if(remote.files.has(query.path))return {data:{kind:'file'}};throw Object.assign(Error('Missing original'),{status:404,code:'files.not_found'});}
   if(options?.body?.path===relative)throw Object.assign(Error('replacement writer lacks source write access'),{status:422});
   return json(endpoint,query,options);
 };
 await client.pump();remote.files.delete(relative);
 const physical={project_id:'old-project',archive_operation_id:'archive-one',status:'archived',evidence_status:'verified',current_payload:{root:'storage',relative_path:'Projects/old'}};
 remote.api=async route=>({data:route.endsWith('/archive/inspect')?{physical}:{project:{project_id:'old-project',status:'archived',metadata:{home_box_id:'personal'},archive_state:{phase:'complete',status:'archived',project_id:'old-project',active_path:'/main/box/Projects/old',operation_id:'archive-one'}}}});
 const input={root:'box',path:relative,project:'old',target:'Notes/recovered.md'};
 return {...f,r,input,physical};
}
test('archived edits recover to a verified working note without changing the archive, old local file or frozen requests',async t=>{
 const {client,remote,r,input,directory}=await archivedFixture(t),originals=client.db.prepare("SELECT record FROM native_operations WHERE state IN ('held','queued') ORDER BY seq").all().map(x=>JSON.parse(x.record));
 const review=await client.recoverArchivedNote(input);assert.equal(review.edits,3);
 const result=await client.recoverArchivedNote({...input,token:review.token});assert.equal(result.status,'resolved');
 assert.equal(remote.files.get(input.target).text,'final local text');assert.equal(remote.files.has(input.path),false);
 assert.equal((await client.read(r)).text,'final local text');assert.equal((await client.read(r)).editable,false);assert.equal(r.pending,false);assert.equal(r.held,false);
 for(const original of originals){const op=JSON.parse(client.db.prepare('SELECT record FROM native_operations WHERE id=?').get(original.id).record);assert.equal(op.state,'resolved');assert.equal(op.resolvedBy,result.operation_id);assert.deepEqual(op.request,original.request);assert.equal(op.text,original.text);}
 assert.equal(client.activitySummary('box').counts.resolved,3);assert.equal((await client.recoverArchivedNote(input)).operation_id,result.operation_id);
 await client.close();const restored=new NotesSync(directory,remote,{boxes:client.boxes});await restored.init();t.after(()=>restored.close());await restored.pump();
 assert.equal((await restored.read(restored.get('box',input.path))).text,'final local text');assert.equal(restored.activitySummary('box').counts.queued,undefined);
});
test('archive recovery refuses changed local bytes, occupied destinations and unverifiable archive evidence',async t=>{
 const {client,remote,r,input,physical}=await archivedFixture(t);physical.evidence_status='unknown';
 await assert.rejects(()=>client.recoverArchivedNote(input),/unverified/);physical.evidence_status='verified';
 const review=await client.recoverArchivedNote(input);await writeFile(path.join(client.root,r.localPath),'new external edit');
 await assert.rejects(()=>client.recoverArchivedNote({...input,token:review.token}),/separate local versions/);assert.equal(remote.files.has(input.target),false);
 await writeFile(path.join(client.root,r.localPath),r.text);remote.files.set(input.target,{id:'unrelated',text:'different',version:1});
 await assert.rejects(()=>client.recoverArchivedNote({...input,token:review.token}),/already exists/);assert.equal(r.held,true);assert.equal(remote.files.get(input.target).text,'different');
});
test('lost recovery receipts keep the original chain held until exact replay is accepted',async t=>{
 const {client,remote,r,input}=await archivedFixture(t),review=await client.recoverArchivedNote(input),json=remote.json.bind(remote);remote.lost=true;
 remote.json=async(endpoint,query,options)=>{try{return await json(endpoint,query,options);}catch(error){if(options?.body?.path===input.target)remote.offline=true;throw error;}};
 const waiting=await client.recoverArchivedNote({...input,token:review.token});assert.equal(waiting.status,'awaiting_recovery_acceptance');assert.equal(r.held,true);assert.equal(client.activitySummary().counts.resolved,undefined);
 remote.offline=false;
 const done=await client.recoverArchivedNote({...input,token:review.token});assert.equal(done.status,'resolved');assert.equal(remote.receipts.size,1);assert.equal(r.held,false);
});
test('a failed recovery reconciliation transaction preserves the old held chain and its live flags',async t=>{
 const {client,r,input}=await archivedFixture(t),review=await client.recoverArchivedNote(input),persist=client.persist.bind(client);
 client.persist=value=>{if(value===r&&value.recoveredCopy)throw Error('Injected reconciliation failure');return persist(value);};
 await assert.rejects(()=>client.recoverArchivedNote({...input,token:review.token}),/Injected reconciliation failure/);
 assert.equal(r.held,true);assert.equal(r.pending,true);assert.equal(r.recoveredCopy,undefined);assert.equal(client.activitySummary().counts.resolved,undefined);
 client.persist=persist;assert.equal((await client.recoverArchivedNote({...input,token:review.token})).status,'resolved');
});
test('native notes save with no Obsidian process or plugin and retain exact receipts',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  const before=await client.read(r);await client.save('box',r.path,'native edit',before.base);await client.running;
  assert.equal(remote.files.get(r.path).text,'native edit');assert.equal(r.pending,false);assert.equal(client.activity()[0].status,'accepted');
  assert.equal(await readFile(path.join(client.root,'box/Notes/one.md'),'utf8'),'native edit');
});
test('offline saves survive application restart and reconnect without rebase',async t=>{
  const {directory,remote,client}=await fixture(t);const r=await client.adopt('box','Notes/one.md');remote.offline=true;
  await client.save('box',r.path,'offline edit',(await client.read(r)).base);await client.running;await client.close();
  const restored=new NotesSync(directory,remote);await restored.init();t.after(()=>restored.close());
  assert.equal((await restored.read(restored.get('box',r.path))).text,'offline edit');assert.equal(restored.get('box',r.path).pending,true);
  remote.offline=false;await restored.pump();assert.equal(remote.files.get(r.path).text,'offline edit');assert.equal(restored.get('box',r.path).pending,false);
});
test('lost response replays immutable operation, not a second save',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');remote.lost=true;
  await client.save('box',r.path,'once',(await client.read(r)).base);await client.running;await client.pump();
  assert.equal(remote.receipts.size,1);assert.deepEqual(remote.submitted[0],remote.submitted[1]);assert.equal(r.pending,false);
});
test('verified withdrawal never moves a pending note and only refreshes affected saved records', async t => {
  const {client,remote} = await fixture(t);
  const pending = await client.adopt('box','Notes/one.md');
  remote.files.set('Notes/two.md',{text:'unchanged neighbour',id:'file_two',version:1});
  remote.files.set('Notes/affected.md',{text:'original third note',id:'file_third',version:1});
  await client.adopt('box','Notes/two.md');
  await client.adopt('box','Notes/affected.md');
  remote.offline=true;
  await client.save('box',pending.path,'unsent edit',(await client.read(pending)).base);
  await client.running;
  remote.offline=false;
  remote.files.set('Notes/moved.md',remote.files.get(pending.path));
  remote.files.delete(pending.path);
  remote.files.set('Notes/affected.md',{text:'edited on Main',id:'file_third',version:2});
  const reads = [], json = remote.json.bind(remote);
  remote.json=async(endpoint,query,options)=>{
    reads.push(query.path);
    return json(endpoint,query,options);
  };
  const change = (path,revision,present) => ({path,revision,present,kind:'text'});
  await client.refreshVerifiedChanges({root:'box'},[
    change(pending.path,1,false),change('Notes/moved.md',2,true),change('Notes/affected.md',3,true),
  ],()=>true);
  assert.deepEqual(reads,['Notes/affected.md']);
  assert.equal((await client.read(pending)).text,'unsent edit');
  assert.equal(pending.pending,true);
  assert.equal(pending.path,'Notes/one.md');
  assert.equal(client.get('box','Notes/moved.md'),undefined);
  assert.equal((await client.read(client.get('box','Notes/affected.md'))).text,'edited on Main');
});
test('source conflict preserves both source and native pending edit',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');remote.files.set(r.path,{text:'agent edit',id:'file_one',version:2});
  await client.save('box',r.path,'Mac edit',(await client.read(r)).base);await client.running;
  assert.equal(r.held,true);assert.equal(remote.files.get(r.path).text,'agent edit');assert.equal((await client.read(r)).text,'Mac edit');
  assert.equal(client.activity()[0].status,'conflict');const base=(await client.read(r)).base;await assert.rejects(()=>client.save('box',r.path,'overwrite',base),/conflict/);
});
test('ordered offline successors use accepted parent bases and preserve every edit',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');remote.offline=true;
  await client.save('box',r.path,'one',(await client.read(r)).base);await client.running;
  await client.save('box',r.path,'two',(await client.read(r)).base);await client.running;
  remote.offline=false;await client.pump();
  assert.equal(remote.files.get(r.path).text,'two');assert.equal(remote.submitted.length,2);
  assert.equal(remote.submitted[0].base_id,'base_1');assert.equal(remote.submitted[1].base_id,'base_2');assert.equal(r.pending,false);
});
test('external source refresh cannot be silently replaced using an older accepted base',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  await client.save('box',r.path,'first',(await client.read(r)).base);await client.running;
  remote.files.set(r.path,{text:'agent edit',id:'file_one',version:9});await client.refresh(r.path);
  await client.save('box',r.path,'after agent',(await client.read(r)).base);await client.running;
  assert.equal(remote.submitted.at(-1).base_id,'base_9');assert.equal(remote.files.get(r.path).text,'after agent');
});
test('create, rename and recoverable source delete retain local history',async t=>{
  const {client,remote}=await fixture(t);
  const created=await client.mutate({root:'box',path:'Notes',name:'new.md',operation:'create_note',text:'new'});await client.running;
  assert.equal(created.operation_id,client.activity()[0].id);
  await client.mutate({root:'box',path:created.path,name:'renamed.md',operation:'rename'});await client.running;
  assert.equal(remote.files.get('Notes/renamed.md').text,'new');assert.equal(client.get('box','Notes/new.md'),undefined);
  await client.mutate({root:'box',path:'Notes/renamed.md',operation:'trash'});await client.running;
  assert.equal(remote.files.get('Notes/renamed.md').deleted,true);assert.equal(client.get('box','Notes/renamed.md'),undefined);assert.equal(client.activity().length,3);
});
test('a fresh reverse move after conflict preserves the old receipt and clean destination history',async t=>{
  const {client,remote}=await fixture(t);
  const target='Notes/one.md',source='Notes/Filed/one.md';
  const previous=await client.adopt('box',target);
  remote.files.set(source,{id:'file_moved',text:'original',version:1});
  const first=await client.mutate({root:'box',path:source,target,operation:'rename'}).catch(error=>error);
  assert.match(first.message,/destination is already in the local working set/);
  assert.equal(remote.submitted.length,0);

  // The target vanishes, then a different original races the first request.
  remote.files.get(target).deleted=true;
  const json=remote.json.bind(remote);
  let race=true;
  remote.json=async(endpoint,query,options)=>{
    if(options?.body?.kind==='rename'&&race){
      race=false;remote.files.set(target,{id:'replacement',text:'replacement',version:1});
    }
    return json(endpoint,query,options);
  };
  const rejected=await client.mutate({root:'box',path:source,target,operation:'rename'});await client.running;
  const saved=client.noteOperation(rejected.operation_id);
  assert.equal(saved.state,'conflict');assert.equal(previous.deleted,true);
  assert.equal(client.byID.get(previous.id).text,'original');
  assert.equal(remote.files.get(target).text,'replacement');

  remote.files.delete(target);
  const retried=await client.mutate({root:'box',path:source,target,operation:'rename'});await client.running;
  assert.notEqual(retried.operation_id,rejected.operation_id);
  assert.deepEqual(client.noteOperation(rejected.operation_id),saved);
  assert.equal(client.noteOperation(retried.operation_id).state,'accepted');
  assert.equal(client.get('box',target).source.file.file_id,'file_moved');
  assert.equal(client.get('box',source),undefined);
  assert.equal(await readFile(path.join(client.root,client.get('box',target).localPath),'utf8'),'original');
});
test('a stale destination with local edits still blocks a move',async t=>{
  const {client,remote}=await fixture(t);
  const target='Notes/one.md',source='Notes/Filed/one.md',record=await client.adopt('box',target);
  remote.files.set(source,{id:'file_moved',text:'original',version:1});
  remote.files.get(target).deleted=true;
  await writeFile(path.join(client.root,record.localPath),'unsent destination edit');
  await assert.rejects(()=>client.mutate({root:'box',path:source,target,operation:'rename'}),/destination is already in the local working set/);
  assert.equal(await readFile(path.join(client.root,record.localPath),'utf8'),'unsent destination edit');
  assert.equal(remote.submitted.some(op=>op.kind==='rename'),false);
});
test('client detects externally edited working files without reading an Obsidian journal',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  await writeFile(path.join(client.root,r.localPath),'external local edit');
  await client.refresh(r.path);await client.serial;await client.running;
  assert.equal(remote.files.get(r.path).text,'external local edit');
});

test('restart materializes a durable edit after interruption without replacing it with older disk bytes',async t=>{
  const {directory,remote,client}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  client.queue(r,'edit','saved before interruption');await client.close();
  const restored=new NotesSync(directory,remote);await restored.init();
  assert.equal((await restored.read(restored.get('box',r.path))).text,'saved before interruption');
  await restored.pump();assert.equal(remote.files.get(r.path).text,'saved before interruption');await restored.close();
});

test('reviewed conflict resolution retains original receipts and checks the reviewed Main base',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  remote.files.set(r.path,{text:'agent edit',id:'file_one',version:2});
  await client.save('box',r.path,'local edit',(await client.read(r)).base);await client.running;
  const original=r.lastOperation,review=await client.review('box',r.path);
  assert.equal(review.source,'agent edit');assert.equal(review.local,'local edit');
  await client.resolve(review.token,'reviewed combination');await client.running;
  assert.equal(remote.files.get(r.path).text,'reviewed combination');assert.equal(r.held,false);
  const retained=JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(original).record);
  assert.equal(retained.state,'resolved');assert.equal(retained.receipt.state,'conflict');assert.equal(retained.text,'local edit');
  assert.equal(remote.submitted.at(-1).base_id,'base_2');
});

test('a stale source response cannot overwrite a newer accepted local save',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  const json=remote.json.bind(remote);let release,started;
  const start=new Promise(resolve=>started=resolve),wait=new Promise(resolve=>release=resolve);
  remote.json=async(endpoint,query,options)=>{
    const result=await json(endpoint,query,options);
    if(options?.method!=='POST'){started();await wait;}
    return result;
  };
  const refresh=client.refresh(r.path);await start;
  await client.save('box',r.path,'newer save',(await client.read(r)).base);await client.running;
  release();await refresh;
  assert.equal((await client.read(r)).text,'newer save');assert.equal(r.source.text,'newer save');
});

// Match the fields emitted by Main's Notes GET, including optional File fields.
function mainSnapshot(relative, overrides = {}) {
  return {
    root:'box',path:relative,exists:true,text:'original',
    base_id:'base_1',generation:'filesystem:working-root',hash:`sha256:${digest(Buffer.from('original'))}`,
    file:{file_id:'file_one',collection_id:'filesystem_box_working',relative_path:relative,path_key:relative.toLowerCase()},
    ...overrides,
  };
}

test('refresh holds ambiguous Main snapshots without changing the saved note binding',async t=>{
  const cases={
    'other file':source=>{source.file.file_id='replacement';},
    'other file at an absent path':source=>{source.exists=false;source.file.file_id='new_absent_binding';},
    'new generation':source=>{source.generation='filesystem:replacement-root';},
    'other collection':source=>{source.file.collection_id='filesystem_box_other';},
    'moved away and back':source=>{source.file.path_version=2;},
    'other Box root':source=>{source.root='box:elsewhere';},
    'other Box ID':source=>{source.box_id='elsewhere';},
    'unqualified absence':source=>{delete source.exists;},
  };
  for(const [name,alter] of Object.entries(cases))await t.test(name,async t=>{
    const boxes=new BoxRoots([{ref:'box',box_id:'current',box_key:'current'}]);
    const {client,remote}=await fixture(t,{boxes});
    const relative='Notes/one.md',accepted=mainSnapshot(relative);
    let response=accepted;
    remote.json=async()=>({data:structuredClone(response)});
    const record=await client.adopt('box',relative);
    response=mainSnapshot(relative,{base_id:'base_2',text:'unrelated',hash:'sha256:unrelated'});
    alter(response);
    if(name==='other Box root')await assert.rejects(()=>client.refresh(relative),/unrelated refresh source/);
    else await client.refresh(relative);
    assert.equal(client.get('box',relative),record);
    assert.equal(record.held,true);
    assert.deepEqual(record.source,accepted);
    assert.equal((await client.read(record)).text,'original');
    assert.equal(client.activity().length,0);
  });
});

test('a late refresh cannot write where its retired record was replaced',async t=>{
  const {client,remote}=await fixture(t);
  const relative='Notes/one.md';
  const old=await client.adopt('box',relative);
  let release,started;
  const start=new Promise(resolve=>started=resolve),wait=new Promise(resolve=>release=resolve);
  remote.json=async()=>{
    started();await wait;
    return {data:mainSnapshot(relative,{base_id:'base_stale',text:'stale source'})};
  };
  const delayed=client.refresh(relative);await start;
  remote.json=async(endpoint)=>{
    const code=endpoint==='note'?'files.note_not_found':'files.not_found';
    throw Object.assign(Error('Missing path'),{status:404,code});
  };
  await client.refresh(relative);
  remote.json=async()=>({data:mainSnapshot(relative,{text:'replacement',file:{file_id:'replacement'}})});
  const replacement=await client.adopt('box',relative);
  release();await delayed;
  assert.notEqual(replacement.id,old.id);
  assert.equal(old.text,'original');
  assert.equal(old.source.base_id,'base_1');
  assert.equal(client.get('box',relative),replacement);
  assert.equal((await client.read(replacement)).text,'replacement');
});

test('a missing Box is never treated as a missing Notes path',async t=>{
  const {client,remote}=await fixture(t);
  const record=await client.adopt('box','Notes/one.md');
  const called=[];
  remote.json=async(endpoint)=>{
    called.push(endpoint);
    throw Object.assign(Error('Box unavailable'),{status:404,code:endpoint==='note'?'files.box_not_found':'files.root_not_found'});
  };
  await assert.rejects(()=>client.refresh(record.path),/Box unavailable/);
  assert.deepEqual(called,['note']);
  assert.equal((await client.read(record)).text,'original');
  assert.equal(client.get('box',record.path),record);
});

test('a late refresh cannot change a newly registered Box binding',async t=>{
  const {client,remote}=await fixture(t);
  const record=await client.adopt('box','Notes/one.md'),accepted=record.source;
  let release,started;
  const start=new Promise(resolve=>started=resolve),wait=new Promise(resolve=>release=resolve);
  remote.json=async()=>{
    started();await wait;
    return {data:{...accepted,base_id:'base_delayed',hash:'sha256:delayed',text:'old Box reply'}};
  };
  const delayed=client.refresh(record.path);await start;
  client.boxes.replace([{ref:'box',box_id:'registered',box_key:'registered'}]);
  release();await delayed;
  assert.equal(record.source,accepted);
  assert.equal((await client.read(record)).text,'original');
  assert.equal(record.held,false);
});

test('dirty bytes stay in review after the source goes missing or is replaced and the client reopens',async t=>{
  for(const replacement of [false,true])await t.test(replacement?'replacement':'absence',async t=>{
    const {client,remote,directory}=await fixture(t);
    const record=await client.adopt('box','Notes/one.md'),accepted=structuredClone(record.source);
    for(const watcher of client.watchers.values())watcher.close();client.watchers.clear();
    await writeFile(path.join(client.root,record.localPath),'dirty working copy');
    remote.files.set(record.path,replacement?{id:'replacement',text:'unrelated Main note',version:2}:{id:'file_one',text:'',deleted:true,version:2});
    await client.refresh(record.path);
    await client.close();

    const reopened=new NotesSync(directory,remote);await reopened.init();t.after(()=>reopened.close());
    const saved=reopened.get('box',record.path);
    assert.equal(saved.held,true);
    assert.deepEqual(saved.source,accepted);
    assert.equal(saved.text,'original');
    assert.equal((await reopened.read(saved)).text,'dirty working copy');
    await assert.rejects(()=>reopened.review('box',saved.path),/review|preserved/i);
    await reopened.pump();
    assert.equal(remote.submitted.length,0);
    if(replacement){
      remote.files.set(saved.path,{id:'file_one',text:'original source is available',version:3});
      const review=await reopened.review('box',saved.path);
      assert.equal(review.external,'dirty working copy');
      await reopened.resolve(review.token,review.external);await reopened.running;
      assert.equal(saved.refreshReview,undefined);
      assert.equal(remote.submitted[0].file_id,'file_one');
      assert.equal(remote.files.get(saved.path).text,'dirty working copy');
    }
  });
});

test('a refresh preserves a working copy moved after its disk check, including after reopen',async t=>{
  const {client,remote,directory}=await fixture(t);
  const record=await client.adopt('box','Notes/one.md'),accepted=structuredClone(record.source);
  for(const watcher of client.watchers.values())watcher.close();client.watchers.clear();
  const original=path.join(client.root,record.localPath),moved=path.join(client.root,'box/Notes/local-move.md');
  const read=client.local.read.bind(client.local);
  client.local.read=async relative=>{
    const snapshot=await read(relative);
    client.local.read=read;
    await rename(original,moved);
    return snapshot;
  };
  remote.files.set(record.path,{id:'file_one',text:'new Main revision',version:2});
  await client.refresh(record.path);
  await client.close();

  const reopened=new NotesSync(directory,remote);await reopened.init();t.after(()=>reopened.close());
  assert.deepEqual(reopened.get('box',record.path).source,accepted);
  assert.equal(reopened.get('box',record.path).held,true);
  await assert.rejects(()=>lstat(original),error=>error.code==='ENOENT');
  assert.equal(await readFile(moved,'utf8'),'original');
  assert.equal(remote.submitted.length,0);
});

test('reopen preserves the previous base after interruption at the refresh placement checkpoint',async t=>{
  const {client,remote,directory}=await fixture(t);
  const record=await client.adopt('box','Notes/one.md'),accepted=structuredClone(record.source);
  for(const watcher of client.watchers.values())watcher.close();client.watchers.clear();
  const original=path.join(client.root,record.localPath),moved=path.join(client.root,'box/Notes/interrupted-move.md');
  let checkpoint;
  client.materialize=async()=>{
    checkpoint=JSON.parse(client.db.prepare('SELECT record FROM files WHERE id=?').get(record.id).record);
    await rename(original,moved);
    throw Error('Interrupted before local placement');
  };
  remote.files.set(record.path,{id:'file_one',text:'incoming revision',version:2});
  await client.refresh(record.path);
  client.persist(checkpoint); // Restore the durable state an interruption would leave behind.
  await client.close();

  const reopened=new NotesSync(directory,remote);await reopened.init();t.after(()=>reopened.close());
  const saved=reopened.get('box',record.path);
  assert.equal(saved.held,true);
  assert.deepEqual(saved.source,accepted);
  await assert.rejects(()=>lstat(original),error=>error.code==='ENOENT');
  assert.equal(await readFile(moved,'utf8'),'original');
  assert.equal(remote.submitted.length,0);
});

test('an edit during source-absence retirement is retained for review across reopen',async t=>{
  const {client,remote,directory}=await fixture(t);
  const record=await client.adopt('box','Notes/one.md'),accepted=structuredClone(record.source);
  for(const watcher of client.watchers.values())watcher.close();client.watchers.clear();
  const read=client.local.read.bind(client.local);
  client.local.read=async relative=>{
    const snapshot=await read(relative);
    client.local.read=read;
    await writeFile(path.join(client.root,relative),'write racing retirement');
    return snapshot;
  };
  remote.files.get(record.path).deleted=true;
  await client.refresh(record.path);await client.close();
  const reopened=new NotesSync(directory,remote);await reopened.init();t.after(()=>reopened.close());
  const saved=reopened.get('box',record.path);
  assert.equal(saved.held,true);
  assert.deepEqual(saved.source,accepted);
  assert.match(saved.refreshReview.reason,/local recovery/);
  assert.equal(await readFile(saved.observation.placement.retained,'utf8'),'write racing retirement');
  await assert.rejects(()=>lstat(path.join(reopened.root,saved.localPath)),error=>error.code==='ENOENT');
  assert.equal(remote.submitted.length,0);
});

test('a delayed replacement snapshot and reopen preserve sealed edits and outbox order',async t=>{
  const {client,remote,directory}=await fixture(t);
  const record=await client.adopt('box','Notes/one.md'),accepted=structuredClone(record.source);
  const moved='Notes/main-move.md',relative=record.path;
  remote.files.set(moved,remote.files.get(relative));
  remote.files.set(relative,{id:'replacement',text:'independent Main note',version:1});
  let release,started;
  const start=new Promise(resolve=>started=resolve),wait=new Promise(resolve=>release=resolve);
  const json=remote.json.bind(remote);
  remote.json=async(endpoint,query,options)=>{
    const response=await json(endpoint,query,options);
    if(endpoint==='note'&&options?.method!=='POST'){started();await wait;}
    return response;
  };
  const delayed=client.refresh(relative);await start;
  remote.offline=true;
  for(const text of ['first saved intent','latest saved draft']){
    await client.save('box',relative,text,(await client.read(record)).base);await client.running;
  }
  const savedOps=notes=>notes.db.prepare('SELECT record FROM native_operations ORDER BY seq').all().map(row=>JSON.parse(row.record));
  const [first,second]=savedOps(client);
  assert.equal(first.request.file_id,'file_one');
  assert.equal(second.predecessor,first.id);
  assert.equal(second.request,undefined);
  release();await delayed;await client.close();

  const reopened=new NotesSync(directory,remote);await reopened.init();t.after(()=>reopened.close());
  const saved=reopened.get('box',relative);
  assert.deepEqual(saved.source,accepted);
  assert.equal((await reopened.read(saved)).text,'latest saved draft');
  assert.deepEqual(savedOps(reopened),[first,second]);
  remote.offline=false;await reopened.pump();
  assert.deepEqual(remote.submitted,[first.request]);
  const [conflict,waiting]=savedOps(reopened);
  assert.equal(conflict.state,'conflict');
  assert.deepEqual(conflict.request,first.request);
  assert.deepEqual(waiting,second);
  assert.equal(saved.held,true);
  assert.equal((await reopened.read(saved)).text,'latest saved draft');
  assert.equal(remote.files.get(relative).text,'independent Main note');
  assert.equal(remote.files.get(moved).text,'original');
});

test('save during an upload is drained without another wake',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  const json=remote.json.bind(remote);let release,started;
  const start=new Promise(resolve=>started=resolve),wait=new Promise(resolve=>release=resolve);
  remote.json=async(endpoint,query,options)=>{
    if(options?.method==='POST'&&options.body.text==='first'){started();await wait;}
    return json(endpoint,query,options);
  };
  await client.save('box',r.path,'first',(await client.read(r)).base);await start;
  await client.save('box',r.path,'second',(await client.read(r)).base);
  release();await client.running;
  assert.equal(remote.files.get(r.path).text,'second');assert.equal(r.pending,false);
});

test('a reconnect drains more than one page without spinning on held work',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  await client.change(async()=>{for(let i=0;i<102;i++)client.queue(r,'edit',`edit ${i}`);await client.materialize(r);});
  await client.pump();
  assert.equal(remote.submitted.length,102);assert.equal(r.pending,false);
  assert.equal(remote.files.get(r.path).text,'edit 101');
});

test('resolution preserves the exact external local version reviewed',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  remote.files.set(r.path,{text:'agent edit',id:'file_one',version:2});
  await client.save('box',r.path,'local edit',(await client.read(r)).base);await client.running;
  await writeFile(path.join(client.root,r.localPath),'external after conflict');
  const review=await client.review('box',r.path);assert.equal(review.external,'external after conflict');
  await client.resolve(review.token,'reviewed merge');await client.running;
  const op=JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(r.lastOperation).record);
  assert.equal(op.resolution.externalLocal,'external after conflict');
  assert.equal(remote.files.get(r.path).text,'reviewed merge');
});

test('empty folders use directory receipts; nonempty folders are not moved',async t=>{
  const {client,remote}=await fixture(t);
  await client.mutate({root:'box',path:'Notes',name:'empty',operation:'create_folder'});await client.running;
  await client.mutate({root:'box',path:'Notes/empty',name:'renamed',operation:'rename',directory:true});await client.running;
  assert.equal(remote.submitted.at(-1).directory,true);assert.equal(remote.files.get('Notes/renamed').deleted,false);
  remote.files.set('Notes/renamed/child.md',{id:'child',version:1,text:'preserve'});
  await assert.rejects(()=>client.mutate({root:'box',path:'Notes/renamed',operation:'trash',directory:true}),/Nonempty folder/);
  assert.equal(remote.files.get('Notes/renamed/child.md').text,'preserve');
  remote.files.delete('Notes/renamed/child.md');
  await client.mutate({root:'box',path:'Notes/renamed',operation:'trash',directory:true});await client.running;
  assert.equal(remote.files.get('Notes/renamed').deleted,true);
});

test('retained deleted child bytes do not prevent removing a now-empty source folder',async t=>{
  const {client}=await fixture(t);
  await client.mutate({root:'box',path:'Notes',name:'owned',operation:'create_folder'});await client.running;
  await client.mutate({root:'box',path:'Notes/owned',name:'child.md',operation:'create_note',text:'preserve'});await client.running;
  await client.mutate({root:'box',path:'Notes/owned/child.md',operation:'trash'});await client.running;
  await client.mutate({root:'box',path:'Notes/owned',operation:'trash',directory:true});await client.running;
  assert.equal(client.activity()[0].status,'accepted');
  const removal=JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(client.activity().find(op=>op.name==='Notes/owned/child.md').id).record);
  assert.equal(await readFile(removal.placement.retained,'utf8'),'preserve');
});

function gateRename(remote,kind='rename') {
  const json=remote.json.bind(remote);let release,started;
  const start=new Promise(resolve=>started=resolve),wait=new Promise(resolve=>release=resolve);
  remote.json=async(endpoint,query,options)=>{
    if(options?.body?.kind===kind){started();await wait;}
    return json(endpoint,query,options);
  };
  return {start,release};
}
test('online move changes Main before local paths, with no duplicate old working file',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  const original=await lstat(path.join(client.root,r.localPath));const gate=gateRename(remote);
  const result=await client.mutate({root:'box',path:r.path,target:'Notes/moved.md',operation:'rename'});await gate.start;
  assert.equal(result.status,'pending_main');assert.equal(result.path,'Notes/one.md');assert.equal(result.target,'Notes/moved.md');
  assert.equal(client.get('box','Notes/moved.md'),undefined);assert.equal(remote.files.has('Notes/one.md'),true);
  assert.equal(await readFile(path.join(client.root,r.localPath),'utf8'),'original');
  await assert.rejects(()=>lstat(path.join(client.root,'box/Notes/moved.md')),error=>error.code==='ENOENT');
  gate.release();await client.running;
  assert.equal(remote.files.has('Notes/one.md'),false);assert.equal(r.path,'Notes/moved.md');assert.equal(r.pending,false);
  await assert.rejects(()=>lstat(path.join(client.root,'box/Notes/one.md')),error=>error.code==='ENOENT');
  assert.equal((await lstat(path.join(client.root,r.localPath))).ino,original.ino);
});
test('edits while awaiting a move use its accepted new path and exact successor base',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');const gate=gateRename(remote);
  await client.mutate({root:'box',path:r.path,target:'Notes/moved.md',operation:'rename'});await gate.start;
  await client.save('box','Notes/one.md','edit during move',(await client.read(r)).base);
  gate.release();await client.running;
  assert.equal(remote.files.get('Notes/moved.md').text,'edit during move');assert.equal(r.pending,false);
  assert.equal(remote.submitted[1].path,'Notes/moved.md');assert.equal(remote.submitted[1].base_id,'base_2');
  assert.equal((await client.read(r)).text,'edit during move');
});
test('offline move and edit survive restart without inventing a successful local or Main move',async t=>{
  const {client,remote,directory}=await fixture(t);const r=await client.adopt('box','Notes/one.md');remote.offline=true;
  await client.mutate({root:'box',path:r.path,target:'Notes/offline.md',operation:'rename'});await client.running;
  await client.save('box',r.path,'offline successor',(await client.read(r)).base);await client.running;await client.close();
  const restored=new NotesSync(directory,remote);await restored.init();t.after(()=>restored.close());
  assert.equal((await restored.read(restored.get('box','Notes/one.md'))).text,'offline successor');
  assert.equal(restored.get('box','Notes/one.md').pathOperation.target,'Notes/offline.md');
  remote.offline=false;await restored.pump();
  assert.equal(remote.files.get('Notes/offline.md').text,'offline successor');assert.equal(restored.get('box','Notes/offline.md').pending,false);
});
test('lost Main move acknowledgement replays the original request and places the file once',async t=>{
  const {client,remote,directory}=await fixture(t);await client.adopt('box','Notes/one.md');remote.lost=true;
  await client.mutate({root:'box',path:'Notes/one.md',target:'Notes/once.md',operation:'rename'});await client.running;
  assert.ok(client.get('box','Notes/one.md'));assert.ok(remote.files.has('Notes/once.md'));await client.close();
  const restored=new NotesSync(directory,remote);await restored.init();t.after(()=>restored.close());await restored.pump();
  assert.deepEqual(remote.submitted[0],remote.submitted[1]);assert.equal(remote.receipts.size,1);
  assert.equal(restored.get('box','Notes/once.md').pending,false);
});
test('Main conflict leaves local path and contents unchanged',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  remote.files.set('Notes/occupied.md',{id:'other',version:1,text:'independent'});
  await client.mutate({root:'box',path:r.path,target:'Notes/occupied.md',operation:'rename'});await client.running;
  assert.equal(r.path,'Notes/one.md');assert.equal(r.held,true);assert.equal((await client.read(r)).text,'original');
  assert.equal(remote.files.get('Notes/occupied.md').text,'independent');assert.equal(client.activity()[0].status,'conflict');
});
test('accepted Main move with a local collision is not misreported as a source failure and recovers without replay',async t=>{
  const {client,remote,directory}=await fixture(t);const r=await client.adopt('box','Notes/one.md');const gate=gateRename(remote);
  await client.mutate({root:'box',path:r.path,target:'Notes/collision.md',operation:'rename'});await gate.start;
  await writeFile(path.join(client.root,'box/Notes/collision.md'),'external destination');gate.release();await client.running;
  assert.equal(r.path,'Notes/one.md');assert.equal(r.held,true);assert.equal(client.activity()[0].status,'local_recovery');
  assert.match(client.inspect(r.lastOperation).summary,/Source receipt: accepted/);
  assert.equal(await readFile(path.join(client.root,'box/Notes/collision.md'),'utf8'),'external destination');
  assert.equal(remote.files.get('Notes/collision.md').text,'original');await client.close();
  // Remove only the test-owned collision, not a user recovery policy.
  await rm(path.join(client.root,'box/Notes/collision.md'));
  const restored=new NotesSync(directory,remote);await restored.init();t.after(()=>restored.close());
  assert.equal(restored.get('box','Notes/collision.md').pending,false);assert.equal(remote.submitted.length,1);
  assert.equal(restored.activity()[0].status,'accepted');
});
test('a second path request is held until the first is accepted',async t=>{
  const {client,remote}=await fixture(t);await client.adopt('box','Notes/one.md');remote.offline=true;
  await client.mutate({root:'box',path:'Notes/one.md',target:'Notes/pending.md',operation:'rename'});await client.running;
  await assert.rejects(()=>client.mutate({root:'box',path:'Notes/one.md',operation:'trash'}),/already awaiting/);
});
test('legacy optimistic queued moves retain their immutable request and placement semantics',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md');
  client.queue(r,'rename',r.text,'Notes/legacy.md');await client.materialize(r);assert.equal(r.path,'Notes/legacy.md');
  await client.pump();assert.equal(r.pending,false);assert.equal(remote.files.get('Notes/legacy.md').text,'original');
  assert.equal(remote.submitted[0].path,'Notes/one.md');
});
test('removal waits for Main and retains local bytes outside the active working tree',async t=>{
  const {client,remote}=await fixture(t);const r=await client.adopt('box','Notes/one.md'),gate=gateRename(remote,'delete');
  await client.mutate({root:'box',path:r.path,operation:'trash'});await gate.start;
  assert.equal(r.deleted,undefined);assert.equal(await readFile(path.join(client.root,r.localPath),'utf8'),'original');
  await assert.rejects(async()=>client.save('box',r.path,'late editor save',(await client.read(r)).base),/awaiting Main/);
  gate.release();await client.running;
  assert.equal(remote.files.get('Notes/one.md').deleted,true);assert.equal(client.get('box','Notes/one.md'),undefined);
  const op=JSON.parse(client.db.prepare('SELECT record FROM operations WHERE id=?').get(r.lastOperation).record);
  assert.equal(await readFile(op.placement.retained,'utf8'),'original');
  await assert.rejects(()=>lstat(path.join(client.root,r.localPath)),error=>error.code==='ENOENT');
});
test('a pending Main response remains replayable rather than stranded outside the send queue',async t=>{
  const {client,remote}=await fixture(t);await client.adopt('box','Notes/one.md');
  const json=remote.json.bind(remote);let pending=true,first;
  remote.json=async(endpoint,query,options)=>{
    if(pending&&options?.body?.kind==='rename'){pending=false;first=structuredClone(options.body);return {data:{root:options.body.root,operation_id:options.body.operation_id,state:'pending'}};}
    return json(endpoint,query,options);
  };
  await client.mutate({root:'box',path:'Notes/one.md',target:'Notes/later.md',operation:'rename'});await client.running;
  assert.equal(client.activity()[0].status,'pending');assert.ok(client.get('box','Notes/one.md'));
  await client.pump();assert.equal(client.get('box','Notes/later.md').pending,false);assert.deepEqual(remote.submitted[0],first);
});
test('an interrupted draft handover is replayed from its original path after local placement',async t=>{
  const {client,remote,directory}=await fixture(t);await client.adopt('box','Notes/one.md');
  client.emit=async(type,event)=>{if(event.previousPath)throw Error('Draft owner interrupted');};
  await client.mutate({root:'box',path:'Notes/one.md',target:'Notes/handed-over.md',operation:'rename'});await client.running;
  assert.equal(client.get('box','Notes/handed-over.md').pathOperation.kind,'rename');
  assert.match(client.inspect(client.activity()[0].id).summary,/Local handover: pending/);
  assert.equal(client.activity()[0].status,'local_recovery');await client.close();
  const events=[],restored=new NotesSync(directory,remote,{emit:(type,event)=>events.push(event)});await restored.init();t.after(()=>restored.close());
  assert.ok(events.some(event=>event.previousPath==='Notes/one.md'&&event.path==='Notes/handed-over.md'));
  assert.equal(restored.get('box','Notes/handed-over.md').pending,false);assert.equal(remote.submitted.length,1);
  assert.match(restored.inspect(restored.activity()[0].id).summary,/Local handover: complete/);
});
test('restart finishes a published local hardlink without another Main move or leaving the old path',async t=>{
  const {client,remote,directory}=await fixture(t);await client.adopt('box','Notes/one.md');const save=client.saveOp.bind(client);let fail=true;
  client.saveOp=op=>{if(fail&&op.placement?.stage==='published'){fail=false;throw Error('Local placement interrupted');}return save(op);};
  await client.mutate({root:'box',path:'Notes/one.md',target:'Notes/recovered.md',operation:'rename'});await client.running;
  assert.equal(client.activity()[0].status,'local_recovery');await client.close();
  const restored=new NotesSync(directory,remote);await restored.init();t.after(()=>restored.close());
  assert.equal(restored.get('box','Notes/recovered.md').pending,false);assert.equal(remote.submitted.length,1);
  await assert.rejects(()=>lstat(path.join(restored.root,'box/Notes/one.md')),error=>error.code==='ENOENT');
});
test('an empty local folder placeholder created before a crash can be reconciled without replacing entries',async t=>{
  const directory=await mkdtemp(path.join(os.tmpdir(),'loom-placement-'));t.after(()=>rm(directory,{recursive:true,force:true}));
  const local=new LocalFiles(path.join(directory,'working'));await mkdir(path.join(local.root,'box/Notes/from'),{recursive:true});
  const op={mainFirst:true,state:'accepted',kind:'rename',directory:true,placement:{from:'box/Notes/from',to:'box/Notes/to',stage:'waiting'}};let saved;
  await assert.rejects(()=>placeAcceptedPath(local,path.join(directory,'recovery'),op,async()=>{
    if(op.placement.destinationIdentity)throw Error('Stopped before identity checkpoint');saved=structuredClone(op);
  }),/Stopped/);
  assert.equal(saved.placement.stage,'creating_directory');assert.equal(saved.placement.destinationIdentity,undefined);
  await placeAcceptedPath(local,path.join(directory,'recovery'),saved,async()=>{});
  assert.equal(saved.placement.stage,'done');assert.equal((await lstat(path.join(local.root,'box/Notes/to'))).isDirectory(),true);
  assert.equal((await lstat(saved.placement.retained)).isDirectory(),true);
});

test('Storage keeps its own draft and source identity across replay and rename', async t=>{
  const directory=await mkdtemp(path.join(os.tmpdir(),'loom-storage-filing-'));
  const box={box_id:'box_personal',box_key:'personal',root_ref:'box'};
  const storage={ref:'storage',box_id:box.box_id,box_key:box.box_key,available:true,writable:true,read_only:false};
  const boxes=new BoxRoots({boxes:[box]});boxes.setStorage(storage);
  const remote=owner('storage');
  let client=new NotesSync(directory,remote,{boxes});
  t.after(async()=>{await client.close();await rm(directory,{recursive:true,force:true});});
  await client.init();
  const note=await client.adopt('storage','Notes/one.md');
  remote.offline=true;
  await client.save('storage',note.path,'Storage draft',(await client.read(note)).base);
  await client.running;await client.close();
  client=new NotesSync(directory,remote,{boxes});await client.init();
  const retained=client.get('storage',note.path);
  assert.equal((await client.read(retained)).text,'Storage draft');
  assert.equal(client.get('box',note.path),undefined);
  remote.offline=false;remote.lost=true;await client.pump();await client.pump();
  assert.equal(remote.files.get(note.path).text,'Storage draft');
  await client.mutate({root:'storage',path:note.path,operation:'rename',target:'Notes/filed.md'});await client.running;
  assert.equal(remote.files.has('Notes/one.md'),false);
  assert.equal(remote.files.get('Notes/filed.md').text,'Storage draft');
  assert.equal(await readFile(path.join(client.root,'storage/Notes/filed.md'),'utf8'),'Storage draft');
  assert.ok(remote.submitted.every(v=>v.root==='storage'&&v.box_id===box.box_id));
});

test('shallow reconnect leaves drafts at their source and holds byte-identical replacements', async t=>{
  const {client,remote}=await fixture(t);
  remote.files.set('Other/held.md',{text:'same bytes',id:'file_retained',version:1});
  const draft=await client.adopt('box','Notes/one.md');
  const held=await client.adopt('box','Other/held.md');
  const streams=[],notices=[];
  client.emit=(type,data)=>notices.push({type,...data});
  client.replayWatch=()=>assert.fail('the unavailable producer was queried');
  remote.request=async (_route,_query,{signal,headers})=>{
    assert.equal(headers['X-Loom-Watch-Observation'],'shallow-v1');
    const stream=new PassThrough();
    signal.addEventListener('abort',()=>stream.destroy(),{once:true});
    streams.push(stream);return stream;
  };
  const expect=async fn=>{
    for(let n=0;n<150;n++){if(fn())return;await new Promise(r=>setTimeout(r,10));}
    assert.fail('worked-set observation not consumed');
  };
  const paths=['Notes','Other'];
  const start=observations=>{
    const stream=client.openRootWatch('box',paths);
    assert.ok(streams.length);
    streams.at(-1).write(`data: ${JSON.stringify({type:'ready',paths,observations})}

`);
    return stream;
  };
  let stream=start({Notes:'a'.repeat(64),Other:'b'.repeat(64)});
  await expect(()=>client.watchObservations.get('box')?.size===2);
  client.stopWatches();await stream;
  remote.offline=true;
  await client.save('box',draft.path,'offline draft',(await client.read(draft)).base);await client.running;
  remote.files.set('Notes/moved.md',remote.files.get(draft.path));
  remote.files.delete(draft.path);
  remote.files.set(held.path,{text:'same bytes',id:'file_replacement',version:2});
  remote.offline=false;
  const current={Notes:'c'.repeat(64),Other:'d'.repeat(64)};
  stream=start(current);
  await expect(()=>client.watchObservations.get('box')?.get('Other')===current.Other);
  await client.running;
  assert.equal((await client.read(draft)).text,'offline draft');
  assert.equal(remote.files.get('Notes/moved.md').text,'original');
  assert.equal(remote.files.has(draft.path),false);
  assert.equal(held.held,true);
  assert.equal(held.source.file.file_id,'file_retained');
  assert.equal(remote.files.get(held.path).id,'file_replacement');
  assert.ok(notices.some(value=>value.type==='source-notification'&&value.paths.length===2));
  client.stopWatches();await stream;
  notices.length=0;
  stream=start(current);
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(notices.some(value=>value.type==='source-notification'),false);
  client.stopWatches();await stream;
});
