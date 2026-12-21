import test from 'node:test';
import assert from 'node:assert/strict';
import {PassThrough} from 'node:stream';
import {EventEmitter} from 'node:events';
import {lstat,mkdtemp,mkdir,rename,writeFile,rm,realpath} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import {DirectoryWatch} from '../src/directory-watch.mjs';
import {BoxRoots} from '../src/box-roots.mjs';

const until=async predicate=>{for(let n=0;n<150;n++){if(predicate())return;await new Promise(r=>setTimeout(r,20));}assert.fail('Notification did not arrive.');};
const frame=(stream,type,paths,root)=>stream.write(`data: ${JSON.stringify({type,paths,...(root?{root}:{})})}\n\n`);

test('a silent Mac event stream reconciles only changed directories and releases old watches',async t=>{
  const root=await realpath(await mkdtemp(path.join(os.tmpdir(),'loom-quiet-watch-')));
  const dir=path.join(root,'Notes'),other=path.join(root,'Archive');
  t.after(()=>rm(root,{recursive:true,force:true}));
  await mkdir(dir);await mkdir(other);
  const events=[],handles=[];
  let visible=false,checks=0,probes=0;
  const controller=new DirectoryWatch(null,{
    localRoot:async(_root,relative)=>{checks++;return path.join(root,relative);},
    localWatch:(target,_options,notify)=>{
      const handle=Object.assign(new EventEmitter(),{target,notify,closed:false,close(){this.closed=true;}});
      handles.push(handle);return handle;
    },
    emit:(type,event)=>events.push({type,...event}),probeMs:35,
    visible:()=>{probes++;return visible;}
  });
  t.after(()=>controller.close());
  controller.setScopes([{root:'mac',path:'Notes'},{root:'mac',path:'Archive'}]);
  await until(()=>events.length===1&&probes>=2);
  assert.equal(checks,2);events.length=0;
  const old=handles.find(w=>w.target===dir),stable=handles.find(w=>w.target===other);
  await mkdir(path.join(dir,'taxonomy'));visible=true;
  await until(()=>events.length===1);
  assert.deepEqual(events.pop(),{type:'explorer-changed',root:'mac',paths:['Notes']});
  assert.equal(old.closed,false);
  await rename(dir,path.join(root,'retained'));await mkdir(dir);
  await until(()=>old.closed&&events.length>0);
  assert.equal(stable.closed,false);
  assert.equal(handles.filter(w=>!w.closed&&w.target===dir).length,1);
  assert.ok(events.every(e=>e.paths?.length===1&&e.paths[0]==='Notes'));
  events.length=0;old.notify('rename','unrelated');
  const before=probes;await until(()=>probes>=before+4);
  assert.deepEqual(events,[]);
  controller.setScopes([]);
  assert.ok(handles.every(w=>w.closed));
  const stopped=checks;await new Promise(r=>setTimeout(r,110));
  assert.equal(checks,stopped);assert.deepEqual(events,[]);
});

test('local reconciliation rotates a fixed budget and cannot report after cancellation',async t=>{
  const root=await realpath(await mkdtemp(path.join(os.tmpdir(),'loom-watch-budget-')));
  t.after(()=>rm(root,{recursive:true,force:true}));
  const names=Array.from({length:12},(_,i)=>'dir'+String(i).padStart(2,'0'));
  for(const name of names)await mkdir(path.join(root,name));
  const batches=[],events=[];
  let release;
  const pending=new Promise(resolve=>{release=resolve;});
  const controller=new DirectoryWatch(null,{
    localWatch:()=>Object.assign(new EventEmitter(),{close(){}}),
    localRoot:async(_root,relative)=>{
      if(batches.length)batches.at(-1).push(relative);
      if(batches.length===2&&relative===names[10])await pending;
      return path.join(root,relative);
    },
    emit:(type,event)=>events.push({type,...event}),probeMs:80,
    visible:()=>{batches.push([]);return true;}
  });
  t.after(()=>{release();controller.close();});
  controller.setScopes(names.map(path=>({root:'local',path})));
  await until(()=>batches[1]?.includes(names[10]));
  assert.deepEqual(batches[0],names.slice(0,8));
  assert.deepEqual(batches[1],names.slice(8,11));
  controller.setScopes([]);events.length=0;
  await mkdir(path.join(root,names[10],'late'));release();
  await new Promise(r=>setTimeout(r,160));
  assert.equal(batches.length,2);assert.deepEqual(events,[]);
});

test('visible folders subscribe separately from Notes and cancel obsolete Box scopes',async t=>{
  const calls=[],events=[];
  const controller=new DirectoryWatch({request:async(...args)=>{const stream=new PassThrough();calls.push({args,stream});args[2].signal.addEventListener('abort',()=>stream.destroy());return stream;}},{emit:(type,event)=>events.push({type,...event}),retryMs:10});
  t.after(()=>controller.close());
  controller.setScopes([{root:'box',path:'Projects'},{root:'box:company',path:'Projects'},{root:'box',path:'Projects'}]);
  await until(()=>calls.length===2);
  assert.equal(calls[0].args[2].lane,'explorer-watch');assert.deepEqual(calls[0].args[2].body.paths,['Projects']);
  frame(calls[0].stream,'ready',['Projects']);frame(calls[1].stream,'changed',['Projects']);
  await until(()=>events.filter(e=>e.type==='explorer-changed').length===2);
  controller.setScopes([{root:'box:company',path:'Projects'}]);
  assert.equal(calls[0].args[2].signal.aborted,true);assert.equal(calls[1].args[2].signal.aborted,false);
  controller.setScopes([{root:'box:company',path:'Projects'}]);assert.equal(calls.length,2);
  controller.reconnect();await until(()=>calls.length===3);frame(calls[2].stream,'ready',['Projects']);
  await until(()=>events.filter(e=>e.type==='explorer-changed').length===3);
  controller.setScopes([]);assert.equal(calls[2].args[2].signal.aborted,true);
});

test('notifications outside the bound root are refused and reconnect restores coverage',async t=>{
  const calls=[],events=[];
  const controller=new DirectoryWatch({request:async(...args)=>{const stream=new PassThrough();calls.push(stream);args[2].signal.addEventListener('abort',()=>stream.destroy());return stream;}},{emit:(type,event)=>events.push({type,...event}),retryMs:10});t.after(()=>controller.close());
  controller.setScopes([{root:'box:company',path:'Notes'}]);await until(()=>calls.length===1);
  frame(calls[0],'changed',['Notes'],'box');await until(()=>calls.length===2);
  assert.match(events[0].error,/changed root/);assert.equal(events.some(e=>e.type==='explorer-changed'),false);
  frame(calls[1],'ready',['Notes']);await until(()=>events.some(e=>e.type==='explorer-changed'));
  assert.throws(()=>controller.setScopes([{root:'box',path:'../escape'}]),/Invalid/);
});

test('Desktop replays both paths of a filesystem rename and keeps scoped fallback after a gap', async t => {
  const rootPath = await mkdtemp(path.join(os.tmpdir(), 'loom-desktop-replay-'));
  await Promise.all(['Notes','Notes/From','Notes/To','Other'].map(async name => mkdir(path.join(rootPath,name),{recursive:true})));
  const before = 'Notes/From/one.md', after = 'Notes/To/two.md';
  await writeFile(path.join(rootPath,before), 'original');
  const streams = [], cursors = [], events = [], accepted = [];
  const ready = (next,changes=[],more=false) => ({collection:'registered_notes',scope_folder:'Notes',status:'ready',next_cursor:next,changes,more});
  let version = 'initial', failPlacement = false;
  const boxes = new BoxRoots([{ref:'box',box_id:'test_box',box_key:'test_key',root_path:rootPath,node:'test_node',writable:true}]);
  const remote = {
    boxes,
    async api(route,query){
      assert.equal(route,'/v1/knowledge/notes/roots');
      assert.equal(query.box_id,'test_box');
      assert.equal(query.omit_counts,true);
      const source = (id,source_path) => ({notes_source_root_id:id,source_path,node_key:'test_node',status:'active'});
      return {data:[source('registered_notes',path.join(rootPath,'Notes')),source('other_box',rootPath+'-elsewhere')]};
    },
    async request(_endpoint,_query,{signal}){
      const stream = new PassThrough();
      streams.push(stream);
      signal.addEventListener('abort',()=>stream.destroy(),{once:true});
      return stream;
    },
    async watchChanges(binding,collection,cursor){
      assert.equal(binding.box_id,'test_box');
      assert.equal(collection,'registered_notes');
      cursors.push(cursor);
      if(version==='older')throw Object.assign(Error('Previous endpoint'),{status:400});
      if(version==='foreign')return ready('untrusted',[{path:'Other/foreign.md',kind:'text',revision:4,present:true}]);
      if(version==='pending')return {collection,status:'pending',changes:[],more:false};
      if(version==='reset'&&cursor!=='start')return {collection,status:'reset',changes:[],more:false};
      if(version==='narrow')return {...ready(cursor),scope_folder:'Notes/From'};
      if(cursor==='start')return ready(version==='reset'?'new-baseline':'baseline');
      const from={path:before,kind:'text',revision:2,present:false};
      const to={path:after,kind:'text',revision:3,present:true};
      return cursor==='baseline'?ready('first', [from], true):ready('second', cursor==='first'?[to]:[]);
    },
  };
  const controller = new DirectoryWatch(remote,{
    emit:(type,event)=>events.push({type,...event}),
    applyVerified:async(_binding,changes)=>{
      if(failPlacement&&changes.some(change=>change.present))throw Error('Local refresh interrupted');
      for (const change of changes) {
        const present = await lstat(path.join(rootPath,change.path)).then(()=>true,error=>{
          if(error.code==='ENOENT')return false;
          throw error;
        });
        assert.equal(present,change.present);
        accepted.push(change.path);
      }
    },
  });
  t.after(async()=>{controller.close();await rm(rootPath,{recursive:true,force:true});});
  const paths = ['Notes/From','Notes/To','Other'];
  controller.setScopes(paths.map(path=>({root:'box',path})));
  const reconnect = async () => {
    events.length=0;
    const opening=streams.length;
    controller.reconnect();
    await until(()=>streams.length===opening+1);
    frame(streams.at(-1),'ready',paths);
    await until(()=>events.some(event=>event.paths?.includes('Other')));
  };
  await until(()=>streams.length===1);
  frame(streams[0],'ready',paths);
  await until(()=>events.some(event=>event.paths?.includes('Other')));
  assert.deepEqual(cursors,['start']);
  // Use the ordinary filesystem rename while the stream is disconnected.
  controller.stop(controller.groups.get('box'));
  await rename(path.join(rootPath,before),path.join(rootPath,after));
  version='renamed';failPlacement=true;
  await reconnect();
  assert.deepEqual(cursors,['start','baseline','first']);
  assert.deepEqual(accepted,[before]);
  assert.deepEqual(events.map(event=>event.paths),[['Notes/From'],['Notes/To','Other']]);
  failPlacement=false;
  await reconnect();
  assert.deepEqual(cursors,['start','baseline','first','first']);
  assert.deepEqual(accepted,[before,after]);
  assert.deepEqual(events.map(event=>event.paths),[['Notes/To'],['Other']]);
  await reconnect();
  assert.deepEqual(events.map(event=>event.paths),[['Other']]);
  version='narrow';
  await reconnect();
  assert.deepEqual(events.map(event=>event.paths),[['Notes/To','Other']]);
  version='pending';
  await reconnect();
  assert.equal(cursors.at(-1),'second');
  assert.deepEqual(events.map(event=>event.paths),[paths]);
  version='reset';
  await reconnect();
  assert.deepEqual(cursors.slice(-2),['second','start']);
  assert.deepEqual(events.map(event=>event.paths),[paths]);
  version='older';
  await reconnect();
  assert.equal(cursors.at(-1),'new-baseline');
  assert.deepEqual(events.map(event=>event.paths),[paths]);
  version='foreign';
  await reconnect();
  await reconnect();
  assert.deepEqual(cursors.slice(-2),['new-baseline','new-baseline']);
  assert.deepEqual(accepted,[before,after]);
  const stopped = cursors.length;
  await new Promise(resolve=>setTimeout(resolve,130));
  assert.equal(cursors.length,stopped);
});

test('Mac watches creation and directory replacement without recursively scanning content',async t=>{
  const root=await realpath(await mkdtemp(path.join(os.tmpdir(),'loom-explorer-'))),events=[];
  t.after(()=>rm(root,{recursive:true,force:true}));await mkdir(path.join(root,'Notes'));
  const controller=new DirectoryWatch(null,{localRoot:async(_root,relative)=>path.join(root,relative),emit:(type,event)=>events.push({type,...event}),retryMs:10});t.after(()=>controller.close());
  controller.setScopes([{root:'mac',path:'Notes'}]);await until(()=>events.some(e=>e.type==='explorer-changed'));events.length=0;
  await mkdir(path.join(root,'Notes','taxonomy'));await until(()=>events.some(e=>e.paths?.includes('Notes')));
  await rename(path.join(root,'Notes'),path.join(root,'old'));await mkdir(path.join(root,'Notes'));
  await new Promise(r=>setTimeout(r,300));events.length=0;
  await writeFile(path.join(root,'Notes','new.md'),'current');await until(()=>events.some(e=>e.paths?.includes('Notes')));
  controller.setScopes([]);await new Promise(r=>setTimeout(r,80));events.length=0;
  await writeFile(path.join(root,'Notes','quiet.md'),'quiet');await new Promise(r=>setTimeout(r,200));assert.equal(events.length,0);
});

test('native observations repair changed branches and keep an idle reconnect free of Notes reads', async t => {
  const calls = [], events = [];
  const remote = {
    async request(_route, query, options) {
      const stream = new PassThrough();
      calls.push({query, options, stream});
      options.signal.addEventListener('abort', () => stream.destroy(), {once:true});
      return stream;
    },
  };
  const controller = new DirectoryWatch(remote, {emit:(type,event)=>events.push({type,...event})});
  let legacyReads = 0;
  controller.replay = async () => { legacyReads++; throw Error('Paused Notes was consulted'); };
  t.after(()=>controller.close());
  const paths = ['Team/From','Team/Quiet','Team/To'];
  controller.setScopes(paths.map(path=>({root:'box',path})));
  const original = {'Team/From':'a'.repeat(64), 'Team/Quiet':'b'.repeat(64), 'Team/To':'c'.repeat(64)};
  const write = (type, paths, observations) => calls.at(-1).stream.write(`data: ${JSON.stringify({type,paths,observations})}\n\n`);
  async function reconnect(observations) {
    const count = calls.length;
    controller.reconnect();
    await until(()=>calls.length===count+1);
    write('ready', paths, observations);
    await until(()=>controller.groups.get('box').observations?.get('Team/From')===observations['Team/From']);
  }
  await until(()=>calls.length===1);
  assert.equal(calls[0].options.headers['X-Loom-Watch-Observation'],'shallow-v1');
  write('ready', paths, original);
  await until(()=>events.length===1);
  assert.deepEqual(events.pop().paths, paths);
  const moved = {...original, 'Team/From':'d'.repeat(64), 'Team/To':'e'.repeat(64)};
  await reconnect(moved);
  assert.deepEqual(events.pop().paths, ['Team/From','Team/To']);
  await reconnect(moved);
  assert.deepEqual(events, []);
  write('changed', ['Team/To']);
  await until(()=>events.length===1);
  assert.deepEqual(events.pop().paths, ['Team/To']);
  const missing = {...moved}; delete missing['Team/From'];
  await reconnect(missing);
  assert.deepEqual(events.pop().paths, ['Team/From','Team/To']);
  assert.equal(legacyReads, 0);
});
