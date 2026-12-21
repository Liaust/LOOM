import test from 'node:test';
import assert from 'node:assert/strict';
import { desktopWork, workFileLocation, workRequest } from '../src/work-request.mjs';
import { WorkView } from '../renderer/work-view.js';

const request = '8a323816-4cc7-469e-962e-426fe7d64a53';

test('file results stay with the exact owning machine, Box and permitted folder', () => {
  const roots = [{ref:'box',source_path:'/main/box',path:'Notes'}, {ref:'mac',source_path:'/main/mac'}];
  assert.deepEqual(workFileLocation({host:'main',path:'/main/box/Notes/result.md'},roots), {root:'box',path:'Notes/result.md'});
  assert.deepEqual(workFileLocation({root:'box',path:'Notes/result.md'},roots), {root:'box',path:'Notes/result.md'});
  assert.throws(() => workFileLocation({host:'mac',path:'/main/box/Notes/result.md'},roots));
  assert.throws(() => workFileLocation({host:'main',path:'/main/mac/Notes/result.md'},roots));
  assert.throws(() => workFileLocation({host:'main',path:'/main/box/Other/result.md'},roots));
  assert.throws(() => workFileLocation({root:'box',path:'Notes/../Other/result.md'},roots));
});

test('work uses a single home, includes referenced tasks and keeps questions after completion', () => {
  assert.deepEqual(workRequest({action:'tasks',board:'B9',filter:'needs',cursor:'next'}), {
    path:'tasks', method:'GET', query:{board_id:'B9',include_refs:'true',limit:'40',needs:'operator',cursor:'next'}
  });
  assert.equal(workRequest({action:'links',board:'B9',backlinks:true}).query.backlinks,'true');
  assert.throws(() => workRequest({action:'task',task:'T3/../../admin'}));
  assert.throws(() => workRequest({action:'tasks',board:'T1',filter:'mine'}));
  assert.throws(() => workRequest({action:'tasks',filter:'open',text:'\u00e9'.repeat(151)}));
});

test('both clients target the exact question or task revision, never an arbitrary route', async () => {
  const change = {action:'answer',task:'T3',question:'Q5',text:'Tuesday',request};
  const command = workRequest(change);
  assert.deepEqual(command, {method:'POST',path:'tasks/T3/notes',body:{
    request_id:request,kind:'answer',question_id:'Q5',text:'Tuesday'
  }});
  const result = await desktopWork({api:async (route,query,options) => {
    assert.equal(route, '/v1/tasks/T3/notes');
    assert.equal(query, undefined);
    assert.deepEqual(options, {method:command.method,body:command.body});
    return {data:{id:'N6',question_id:'Q5'}};
  }}, {...change,root:'storage',body:{},path:'anything',method:'DELETE'});
  assert.equal(result.data.id,'N6');
  assert.throws(() => workRequest({...change,question:'T3'}));
  assert.throws(() => workRequest({...change,request:null}));
  const status = {action:'status',task:'T3',status:'done',request};
  assert.throws(() => workRequest(status));
  assert.deepEqual(workRequest({...status,version:4}).body, {if_version:4,request_id:request,status:'done'});
  await assert.rejects(desktopWork({api:async () => { throw Object.assign(Error(), {status:404}); }},
    {action:'tasks',filter:'mine'}),/available/);
});

test('a removed grant is distinct from a network failure so the client can clear old tasks', async () => {
  const request = {action:'tasks', filter:'open'};
  const rejected = status => ({api:async () => { throw Object.assign(Error('request failed'), {status}); }});
  for (const status of [401,403]) {
    assert.deepEqual(await desktopWork(rejected(status), request), {accessDenied:true});
  }
  await assert.rejects(desktopWork(rejected(503), request), /request failed/);
});
test('reply drafts survive reopening and ambiguous retries keep their submitted identity', async () => {
  const saved = new Map(), submitted = [];
  const storage = {
    getItem:key => saved.get(key),
    setItem:(key, value) => saved.set(key, value),
    removeItem:key => saved.delete(key),
  };
  const start = () => {
    const work = new WorkView({storage, request:async change => {
      submitted.push(change);
      if (submitted.length === 1) throw Error('Connection interrupted after submit');
      return {data:{id:'N6'}};
    }});
    work.renderDetail = () => {};
    work.bindScope('first pairing');
    return work;
  };
  let work = start();
  work.setDraft('T7/Q5', 'My saved answer');
  work = start();
  assert.equal(work.drafts.get('T7/Q5'), 'My saved answer');
  assert.equal(work.drafts.get('T7/Q6'), undefined);
  assert.equal(submitted.length, 0);
  const answer = {action:'answer', task:'T7', question:'Q5', text:'My saved answer'};
  await work.save(answer);
  work = start();
  work.bindScope('other pairing');
  assert.equal(work.drafts.size, 0);
  work.bindScope('first pairing');
  await work.save(answer);
  assert.deepEqual(submitted, [submitted[0],submitted[0]]);
  assert.equal(start().drafts.size, 0);
});

test('filed boards use the existing history query', () => {
  assert.equal(workRequest({action:'boards'}).query.filed, undefined);
  assert.equal(workRequest({action:'boards', filed:true}).query.filed, 'filed');
  assert.equal(workRequest({action:'tasks', filter:'needs', limit:1}).query.limit, '1');
});
