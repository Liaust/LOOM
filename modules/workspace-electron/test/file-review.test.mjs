import test from 'node:test';
import assert from 'node:assert/strict';
import {BoxRoots} from '../src/box-roots.mjs';
import {Operations} from '../src/operations.mjs';

const company = {box_id: 'company', box_key: 'company', root_ref: 'box:company', source_path: '/main/company'};
const personal = {box_id: 'personal', box_key: 'personal', root_ref: 'box', source_path: '/main/personal'};
const source = {kind: 'directory', revision: 'W/"20-ab"'};
const move = {action: 'move', root: 'box:company', path: 'Projects/one', to_root: 'box:company', to_path: 'Projects/new'};
const relocate = {
  id: 'project_one', slug: 'one', name: 'One', path: '/main/company/Projects/one', status: 'active',
  revision: 'a'.repeat(32),
};
const ordinary = {...move, decision: 'ordinary', ordinary: true, message: 'Ordinary source-bound file operation.'};
const projectReview = {
  ...move, decision: 'relocate_project', ordinary: false, project: relocate, related: [relocate], message: 'Relocate this project.',
  source_kind: 'directory', source_revision: 'W/"20-ab"',
};

function fixture(reply, boxes = new BoxRoots([personal, company])) {
  const calls = [];
  const remote = {async json(endpoint, input) {
    calls.push({endpoint, input});
    return {data: structuredClone(typeof reply === 'function' ? await reply() : reply)};
  }};
  const operations = new Operations(remote, {boxes});
  return {calls, operations, review: (input = move, evidence = source) => operations.action({kind: 'file-review', input, source: evidence})};
}

test('Operations binds an ordinary review to the explicit source, destination and registered Box', async () => {
  const {calls, review} = fixture(ordinary);
  assert.deepEqual(await review(), ordinary);
  assert.deepEqual(calls, [{endpoint: 'operations', input: {...move, box_id: 'company'}}]);
});

test('Operations rejects mismatched or unavailable metadata without treating it as ordinary', async () => {
  for (const change of [
    {action: 'copy'}, {root: 'box'}, {path: 'Projects/other'}, {to_root: 'box'}, {to_path: 'Projects/other'},
    {ordinary: false}, {decision: 'unknown'}, {decision: 'retained_content'}, {ordinary: undefined},
    {source_kind: 'file'}, {source_kind: ''}, {source_revision: 'W/"20-ac"'}, {source_revision: null},
  ]) await assert.rejects(fixture({...ordinary, ...change}).review(), /exact selection/, JSON.stringify(change));
  await assert.rejects(fixture(undefined).review(), /exact selection/);
  await assert.rejects(fixture(() => { throw Error('Review unavailable'); }).review(), /Review unavailable/);
  assert.equal((await fixture({...ordinary, source_kind: 'directory', source_revision: 'W/"20-ac"'}).
    review(move, {kind: 'directory', revision: 'sha256:example'})).ordinary, true);
});

test('Operations validates the exact project, its revision, and decision context', async () => {
  assert.deepEqual(await fixture(projectReview).review(), projectReview);
  for (const change of [
    {project: undefined}, {project: {...relocate, id: '..'}}, {project: {...relocate, revision: ''}},
    {project: {...relocate, revision: 'b'.repeat(32)}}, {project: {...relocate, path: '/main/personal/Projects/one'}},
    {project: {...relocate, path: '/main/company/Projects/one/subfolder'}}, {decision: 'restore_project'},
    {project: {...relocate, status: 'archived'}, related: [{...relocate, status: 'archived'}]},
  ]) await assert.rejects(fixture({...projectReview, ...change}).review(), /exact selection/, JSON.stringify(change));
});

test('Operations keeps explicit cross-Box denials and refuses legacy ordinary cross-root replies', async () => {
  const cross = {...move, to_root: 'box'};
  const denial = {...cross, ordinary: false, decision: 'cross_box_unsupported', message: 'Cross-Box transfer is unsupported.'};
  assert.deepEqual(await fixture(denial).review(cross), denial);
  await assert.rejects(fixture({...ordinary, ...cross}).review(cross), /exact selection/);
  const storage = {...move, to_root: 'storage', to_path: 'Library/one'};
  await assert.rejects(fixture({...ordinary, ...storage}).review(storage), /exact selection/);
});

test('Operations snapshots a request before queueing and refuses a late Box binding', async () => {
  const boxes = new BoxRoots([personal, company]);
  const response = Promise.withResolvers(), requested = Promise.withResolvers();
  const {calls, review} = fixture(() => { requested.resolve(); return response.promise; }, boxes);
  const input = {...move};
  const pending = review(input);
  input.path = 'Projects/changed';
  await requested.promise;
  assert.deepEqual(calls[0].input, {...move, box_id: 'company'});
  boxes.replace([personal, {...company, box_key: 'new-replica'}]);
  response.resolve(ordinary);
  await assert.rejects(pending, /Box replica key/);
});
