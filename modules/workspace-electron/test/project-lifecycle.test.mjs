import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp,rm,readFile} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import {NotesSync} from '../src/notes-sync.mjs';

async function fixture(t){
  const directory=await mkdtemp(path.join(os.tmpdir(),'loom-project-'));
  const calls=[];let lose=false;
  const remote={async api(route,q,options){
    calls.push({route,body:options.body});
    assert.match(route,/\/recover$/);const kind=route.includes('/restore/')?'restore':'archive';
    if(lose){lose=false;throw Object.assign(Error('Lost response'),{receipt:{operation_id:'workspace-operation',phase:'payload_moved'}});}
    return {data:{project_id:'one',operation_id:'workspace-operation',plan_digest:'project-digest',phase:'complete',mutation_blocked:kind==='restore',activation_state:'inactive'}};
  },async json(_endpoint,q){return {data:{root:'box',path:q.path,exists:true,text:'kept',file:{file_id:'file'},hash:'sha256:x',base_id:'base',generation:'g'}};}};
  const notes=new NotesSync(directory,remote);await notes.init();t.after(async()=>{await notes.close();await rm(directory,{recursive:true,force:true});});
  const saved=(kind='archive',state='submitted')=>{
    const op={id:'saved-project',root:'box',project:'one',kind,boxPath:'Projects/one',state,
      plan:{plan_digest:'project-digest',workspace:{operation_id:'workspace-operation'}}};
    notes.lifecycle.save(op);return op;
  };
  return {notes,remote,directory,calls,saved,lose:()=>{lose=true;}};
}
test('inspectable prior reviews cannot submit an archive and completed recovery replays locally',async t=>{
  const {notes,calls,saved}=await fixture(t),l=notes.lifecycle;
  const preview=saved('archive','preview');
  await assert.rejects(l.recover(preview.id),/previously submitted/);
  assert.deepEqual(l.get(preview.id),preview);assert.equal(calls.length,0);
  const op=saved();const result=await l.recover(op.id);
  assert.equal(result.state,'complete');assert.deepEqual(calls[0].body,{operation_id:op.plan.workspace.operation_id,plan_digest:op.plan.plan_digest,confirm:true});
  await l.recover(op.id);assert.equal(calls.length,1);
});
test('pending edits prevent recovery without discarding local bytes',async t=>{
  const {notes,calls,saved}=await fixture(t);const r=await notes.adopt('box','Projects/one/a.md');r.pending=true;notes.persist(r);
  const op=saved();await assert.rejects(notes.lifecycle.recover(op.id),/pending local changes/);
  assert.equal(calls.length,0);assert.equal((await notes.local.read(r.localPath)).text,'kept');
});
test('lost response fences new writes and uses exact saved recovery rather than a new archive',async t=>{
  const {notes,calls,saved,lose}=await fixture(t);const r=await notes.adopt('box','Projects/one/a.md');
  const op=saved();lose();const held=await notes.lifecycle.recover(op.id);assert.equal(held.state,'needs_review');assert.equal(held.receipt.phase,'payload_moved');
  assert.throws(()=>notes.queue(r,'edit','newer'),/needs review/);
  const result=await notes.lifecycle.recover(op.id);assert.equal(result.state,'complete');assert.equal(r.retainedProject,op.id);assert.throws(()=>notes.queue(r,'edit','overwrite'),/archived project/);
  assert.ok(calls.at(-1).route.endsWith('/recover'));assert.deepEqual(calls.at(-1).body,{operation_id:op.plan.workspace.operation_id,plan_digest:op.plan.plan_digest,confirm:true});
  assert.equal((await notes.local.read(r.localPath)).text,'kept');
});
test('inactive restore is complete despite mutation_blocked and does not reactivate runtime',async t=>{
  const {notes,calls,saved}=await fixture(t);const r=await notes.adopt('box','Projects/one/a.md');r.retainedProject='prior';notes.persist(r);
  const op=saved('restore');assert.equal((await notes.lifecycle.recover(op.id)).state,'complete');
  assert.equal(r.restoreReady,op.id);await notes.refresh(r.path);assert.equal(r.retainedProject,undefined);assert.equal(r.source.base_id,'base');
  assert.equal(calls.some(c=>c.route.endsWith('/reactivate')),false);
});
test('a rejected old request stays readable and cannot be submitted again',async t=>{
  const {notes,calls,saved}=await fixture(t),op=saved('archive','rejected');
  await assert.rejects(notes.lifecycle.recover(op.id),/previously submitted/);
  assert.deepEqual(notes.lifecycle.get(op.id),op);assert.equal(calls.length,0);
});
test('a refresh already in flight cannot retire the local note after an uncertain project operation',async t=>{
  const {notes,remote,saved,lose}=await fixture(t);const r=await notes.adopt('box','Projects/one/a.md');
  let release;remote.json=(_endpoint,q)=>new Promise(resolve=>{release=()=>resolve({data:{root:q.root,path:q.path,exists:false,base_id:'absent'}});});
  const refresh=notes.refresh(r.path);await new Promise(resolve=>setImmediate(resolve));const op=saved();lose();await notes.lifecycle.recover(op.id);release();await refresh;
  assert.equal(r.deleted,undefined);assert.equal((await notes.local.read(r.localPath)).text,'kept');
});
test('an unrelated refresh source cannot retire a local project note',async t=>{
  const {notes,remote}=await fixture(t);const r=await notes.adopt('box','Projects/one/a.md');
  remote.json=async()=>({data:{root:'box',path:'Projects/other/a.md',exists:false,base_id:'absent'}});
  await assert.rejects(notes.refresh(r.path),/unrelated refresh source/);
  assert.equal(r.deleted,undefined);assert.equal((await notes.local.read(r.localPath)).text,'kept');
});
test('exact recovery can finish while preserving a draft created after a lost response',async t=>{
  const {notes,saved,lose}=await fixture(t);const op=saved();lose();await notes.lifecycle.recover(op.id);
  notes.lifecycle.checkDrafts=()=>{throw Error('new draft retained')};assert.equal((await notes.lifecycle.recover(op.id)).state,'complete');
});
