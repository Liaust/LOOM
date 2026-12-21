import test from 'node:test';
import assert from 'node:assert/strict';
import {BoxRoots} from '../src/box-roots.mjs';
import {Operations} from '../src/operations.mjs';
import {confirmReviewedFolderMove, fileReviews} from '../renderer/file-review.js';

const company = {ref: 'box:company', box_id: 'company', box_key: 'company', source_path: '/main/company'};
const personal = {ref: 'box', box_id: 'personal', box_key: 'personal', source_path: '/main/personal'};
const storage = {ref: 'storage', source_path: '/main/storage'};
const entry = {kind: 'directory', revision: 'W/"20-ab"'};
const sourcePath = 'Projects/one';
const destination = {root: company.ref, path: 'Projects/two'};
const registered = {id: 'project_one', path: '/main/company/Projects/one', status: 'active', revision: 'a'.repeat(32)};
const archived = {...registered, path: '/main/storage/Library/one', status: 'archived'};
const exactReply = ({box_id, ...input}, extra = {}) => ({...input, ordinary: true, decision: 'ordinary',
  message: 'Main review result.', ...extra});

function fixture(reply = input => exactReply(input)) {
  const roots = new Map([company, personal, storage].map(root => [root.ref, root]));
  const requests = [];
  let view = 'one', observed = entry;
  const remote = {async json(endpoint, input) {
    requests.push({endpoint, input});
    return {data: await reply(input)};
  }};
  const ops = new Operations(remote, {boxes: new BoxRoots({boxes:[company, personal]})});
  const begin = fileReviews({action: input => ops.action(input), context: () => view, describeRoot: ref => roots.get(ref),
    observe: () => observed, activeBox: () => personal.ref});
  return {requests, roots, begin, select: value => { view = value; }, observe: value => { observed = value; }};
}

test('a late review cannot dispatch to the previous selection and a fresh review can proceed', async () => {
  const response = Promise.withResolvers(), requested = Promise.withResolvers();
  const writes = [];
  const f = fixture(async input => {
    if (input.path === sourcePath) { requested.resolve(); await response.promise; }
    return exactReply(input);
  });
  const old = f.begin(company.ref, sourcePath, entry);
  const pending = old.read('move', destination);
  await requested.promise;
  f.select('replacement');
  response.resolve();
  await assert.rejects(async () => (await pending).dispatch({ordinary: proof => writes.push(proof.input)}), /changed/);
  assert.equal(old.current(), false);
  assert.deepEqual(writes, []);
  const fresh = await f.begin(company.ref, 'Projects/replacement', entry).read('move', destination);
  fresh.dispatch({ordinary: proof => writes.push(proof.input)});
  assert.deepEqual(writes, [{action: 'move', root: company.ref, path: 'Projects/replacement', to_root: company.ref, to_path: destination.path}]);
});

test('folder confirmation rechecks the selection and exact preview before calling the existing writer', async () => {
  const f = fixture(input => exactReply(input, {source_kind: entry.kind, source_revision: entry.revision}));
  const preview = {from: sourcePath, to: destination.path, operation_id: 'tree_move_one'};
  const mutations = [], mutate = input => { mutations.push(input); return {status: 'pending_main'}; };
  const proof = await f.begin(company.ref, sourcePath, entry).read('move', destination);
  await assert.rejects(confirmReviewedFolderMove(proof, {...preview, to: 'Projects/other'}, assert.fail, mutate), /changed/);
  const confirmation = Promise.withResolvers();
  const pending = confirmReviewedFolderMove(proof, preview, () => confirmation.promise, mutate);
  f.observe({...entry, revision: 'W/"20-ac"'});
  confirmation.resolve(true);
  await assert.rejects(pending, /changed/);
  assert.deepEqual(mutations, []);
  f.observe(entry);
  const fresh = await f.begin(company.ref, sourcePath, entry).read('move', destination);
  await confirmReviewedFolderMove(fresh, preview, () => false, mutate);
  await confirmReviewedFolderMove(fresh, preview, () => true, mutate);
  assert.deepEqual(mutations, ['dismiss_folder_move', 'confirm_folder_move'].map(operation =>
    ({root: company.ref, path: sourcePath, box_id: company.box_id, operation, operation_id: preview.operation_id})));
});

test('legacy hints can be absent, while current kind, generation, presence and scope changes stop removal', async () => {
  for (const later of [null, {kind: 'file'}, {...entry, revision: 'W/"20-ac"'}]) {
    const f = fixture();
    const proof = await f.begin(company.ref, sourcePath, entry).read('delete');
    f.observe(later);
    assert.throws(() => proof.dispatch({ordinary: assert.fail}), /changed/);
  }
  const f = fixture();
  const first = await f.begin(company.ref, sourcePath, entry).read('delete');
  f.begin(company.ref, sourcePath, entry);
  assert.throws(() => first.dispatch({ordinary: assert.fail}), /changed/);
  const next = await f.begin(company.ref, sourcePath, entry).read('move', destination);
  f.roots.set(company.ref, {...company, source_path: '/main/rebound'});
  assert.throws(() => next.dispatch({ordinary: assert.fail}), /changed/);
});

test('menu reinspection rejects a changed project revision and an unavailable or impossible reply', async () => {
  let revision = registered.revision, unavailable = false;
  const f = fixture(input => {
    if (unavailable) throw Error('Review unavailable.');
    return exactReply(input, {ordinary: false, decision: 'project', project: {...registered, revision}});
  });
  const inspected = await f.begin(company.ref, sourcePath, entry).read('inspect');
  revision = 'b'.repeat(32);
  await assert.rejects(f.begin(company.ref, sourcePath, entry).read('inspect', undefined, inspected.review.project), /exact selection/);
  unavailable = true;
  await assert.rejects(f.begin(company.ref, sourcePath, entry).read('inspect'), /unavailable/);
});

test('Storage uses the existing move review and retained originals cannot dispatch a writer', async () => {
  const ordinary = fixture();
  const destination = {root:storage.ref,path:'Library/two'};
  const proof = await ordinary.begin(storage.ref,'Library/one',entry).read('move',destination);
  assert.equal(ordinary.requests[0].input.box_id, personal.box_id);
  const moved = [];
  const preview={root:'storage',box_id:personal.box_id,from:'Library/one',to:'Library/two',operation_id:'tree_storage'};
  await assert.rejects(confirmReviewedFolderMove(proof,{...preview,root:'box'},assert.fail,assert.fail),/changed/);
  await assert.rejects(confirmReviewedFolderMove(proof,{...preview,box_id:company.box_id},assert.fail,assert.fail),/changed/);
  await confirmReviewedFolderMove(proof,preview,()=>true,input=>moved.push(input));
  assert.deepEqual(moved,[{root:'storage',path:'Library/one',box_id:personal.box_id,operation:'confirm_folder_move',operation_id:'tree_storage'}]);
  ordinary.roots.set(storage.ref,{...storage,writable:false});
  await assert.rejects(confirmReviewedFolderMove(proof,preview,assert.fail,assert.fail),/changed/);
  const retained = fixture(input => exactReply(input, {ordinary: false, decision: 'archived_project', project:archived}));
  const retainedProof = await retained.begin(storage.ref,'Library/one',entry).read('move',destination);
  assert.throws(()=>retainedProof.dispatch({ordinary:assert.fail,retained:assert.fail,lifecycle:assert.fail}),/Main review result/);
});

test('registered project relocation and blocked transfers have distinct dispatch paths', async () => {
  const relocate = fixture(input => exactReply(input, {ordinary: false, decision: 'relocate_project', project: registered}));
  const relocation = await relocate.begin(company.ref, sourcePath, entry).read('move', destination);
  assert.equal(relocation.dispatch({ordinary: assert.fail, workspace: bound => bound.review.project.id}), registered.id);
  const blocked = fixture(input => exactReply(input, {ordinary: false, decision: 'cross_box_unsupported', message: 'Cross-Box unsupported.'}));
  const denial = await blocked.begin(company.ref, sourcePath, entry).read('move', {root: personal.ref, path: 'Projects/two'});
  assert.throws(() => denial.dispatch({ordinary: assert.fail, lifecycle: assert.fail}), /Cross-Box unsupported/);
});
