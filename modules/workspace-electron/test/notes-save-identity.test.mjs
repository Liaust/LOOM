import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtemp, readFile, rename, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { BoxRoots } from '../src/box-roots.mjs';
import { digest } from '../src/local-files.mjs';
import { NotesSync } from '../src/notes-sync.mjs';

const company = 'box:company';
const from = 'Notes/one.md';
const target = 'Notes/moved.md';
const generation = 'filesystem:original';
const catalog = [
  { ref: 'box', box_id: 'personal', box_key: 'personal' },
  { ref: company, box_id: 'company', box_key: 'work' },
];
const snapshot = (root, relative, { exists = true, directory = false, ...overrides } = {}) => {
  const text = directory || !exists ? '' : 'original';
  return {
    root, path: relative, exists, text, base_id: 'base_before', generation,
    hash: 'sha256:' + digest(Buffer.from(text)),
    file: { file_id: 'file_exact', collection_id: 'collection', relative_path: relative, ...(directory ? { entry_kind: 'directory' } : {}) },
    ...overrides,
  };
};
function accepted(request, box, { pathVersion = 0, baseId = 'base_after' } = {}) {
  const relative = request.target ?? request.path;
  const note = snapshot(request.root, relative, {
    exists: request.kind !== 'delete', directory: request.directory, base_id: baseId, generation: request.generation,
  });
  note.file.file_id = request.file_id;
  const version = pathVersion + (request.kind !== 'edit' || request.directory ? 1 : 0);
  if (version) note.file.path_version = version;
  if (request.kind === 'edit') note.text = request.text;
  if (request.kind === 'delete') note.file.deleted = true;
  note.hash = 'sha256:' + digest(Buffer.from(note.text));
  return { root: request.root, operation_id: request.operation_id, state: 'accepted', ...(box ? { box_id: box } : {}), note };
}
async function fixture(t) {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'loom-save-receipt-'));
  const boxes = new BoxRoots(catalog), submitted = [];
  const remote = {
    read: (query) => snapshot(query.root, query.path, { directory: query.directory === 'true' }),
    reply: (request, query) => accepted(request, query.box_id),
    async json(route, query, options) {
      if (route === 'entries') return { data: { entries: [] } };
      assert.equal(route, 'note');
      if (options?.method !== 'POST') return { data: await this.read(query) };
      submitted.push(structuredClone(options.body));
      return { data: await this.reply(options.body, query) };
    },
  };
  const notes = new NotesSync(directory, remote, { boxes });
  await notes.init();
  t.after(async () => { await notes.close(); await rm(directory, { recursive: true, force: true }); });
  const operation = id => JSON.parse(notes.db.prepare('SELECT record FROM native_operations WHERE id=?').get(id).record);
  return { notes, remote, submitted, operation, boxes, directory };
}

test('modern Main receipt identifies the Box outside the note and permits exact local placement', async t => {
  const { notes, operation } = await fixture(t);
  const record = await notes.adopt(company, from);
  const move = await notes.mutate({ root: company, path: from, target, operation: 'rename' });
  await notes.running;
  assert.equal(operation(move.operation_id).receipt.box_id, 'company');
  assert.equal(record.source.box_id, undefined);
  assert.equal(record.source.generation, generation);
  assert.equal(notes.get(company, target), record);
  assert.equal(record.pending, false);
  assert.equal(await readFile(path.join(notes.root, record.localPath), 'utf8'), 'original');
});

const invalidMoves = {
  'outer root': r => { r.root = 'box'; },
  'missing outer root': r => { delete r.root; },
  'outer Box': r => { r.box_id = 'personal'; },
  'missing Company Box': r => { delete r.box_id; },
  'inner Box': r => { r.note.box_id = 'personal'; },
  'inner Box replica': r => { r.note.box_key = 'personal'; },
  'outer Box replica': r => { r.box_key = 'personal'; },
  'inner root': r => { r.note.root = 'box'; },
  'operation': r => { r.operation_id = 'desktop_unrelated'; },
  'file': r => { r.note.file.file_id = 'file_unrelated'; },
  'generation': r => { r.note.generation = 'filesystem:other'; },
  'entry kind': r => { r.note.file.entry_kind = 'directory'; },
  'target': r => { r.note.path = 'Notes/other.md'; },
  'collection-relative target': r => { r.note.file.relative_path = 'Notes/other.md'; },
  'collection': r => { r.note.file.collection_id = 'another'; },
  'path version': r => { r.note.file.path_version = 2; },
  'absent rename result': r => { r.note.exists = false; },
  'deleted rename result': r => { r.note.file.deleted = true; },
  'missing result base': r => { delete r.note.base_id; },
};
for (const [label, change] of Object.entries(invalidMoves)) {
  test(`an unrelated ${label} holds the exact move without moving the working note`, async t => {
    const { notes, remote, operation, submitted } = await fixture(t);
    const record = await notes.adopt(company, from);
    const before = record.source;
    remote.reply = request => {
      const result = accepted(request, 'company');
      change(result);
      return result;
    };
    const move = await notes.mutate({ root: company, path: from, target, operation: 'rename' });
    await notes.running;
    const saved = operation(move.operation_id);
    assert.equal(saved.state, 'held');
    assert.equal(saved.receipt, undefined);
    assert.deepEqual(saved.request, submitted[0]);
    assert.equal(record.source, before);
    assert.equal(record.pending, true);
    assert.equal(notes.get(company, target), undefined);
    assert.equal(await readFile(path.join(notes.root, record.localPath), 'utf8'), 'original');
    await notes.pump();
    assert.equal(submitted.length, 1);
  });
}

test('an original Personal request can replay with its historical generation and no outer Box echo', async t => {
  const { notes, remote, operation, submitted } = await fixture(t);
  remote.read = query => snapshot(query.root, query.path, { generation: 'historical-generation' });
  remote.reply = request => accepted(request);
  const record = await notes.adopt('box', from);
  await notes.save('box', from, 'historical draft', (await notes.read(record)).base);
  await notes.running;
  const saved = operation(record.lastOperation);
  assert.equal(saved.state, 'accepted');
  assert.equal(saved.receipt.box_id, undefined);
  assert.equal(record.source.generation, 'historical-generation');
  assert.deepEqual(saved.request, submitted[0]);
  assert.equal(saved.request.box_id, undefined);
});

test('an unrelated offline absent base can never seal a request', async t => {
  const { notes, remote, operation, submitted } = await fixture(t);
  remote.read = query => snapshot(query.root, query.path, { exists: false, box_id: 'personal' });
  const record = await notes.stageLocal('new.md', { root: company, text: 'unsubmitted local draft' });
  await notes.pump();
  assert.equal(operation(record.lastOperation).state, 'held');
  assert.equal(operation(record.lastOperation).request, undefined);
  assert.equal(record.source.base_id, undefined);
  assert.equal(submitted.length, 0);
  assert.equal(await readFile(path.join(notes.root, record.localPath), 'utf8'), 'unsubmitted local draft');
});

test('a delete receipt must describe absence and deletion before retaining local bytes', async t => {
  const { notes, remote, operation } = await fixture(t);
  const record = await notes.adopt(company, from);
  remote.reply = request => {
    const result = accepted(request, 'company');
    result.note.exists = true;
    return result;
  };
  const removal = await notes.mutate({ root: company, path: from, operation: 'trash' });
  await notes.running;
  assert.equal(operation(removal.operation_id).state, 'held');
  assert.equal(notes.get(company, from), record);
  assert.equal(await readFile(path.join(notes.root, record.localPath), 'utf8'), 'original');
});

test('a server-shaped offline empty-folder creation and deletion preserve entry kind and existence', async t => {
  const { notes, remote, operation } = await fixture(t);
  remote.read = query => snapshot(query.root, query.path, { exists: false, directory: query.directory === 'true' });
  const record = await notes.stageLocal('empty', { root: company, directory: true });
  await notes.pump();
  assert.equal(operation(record.lastOperation).state, 'accepted');
  assert.equal(record.source.file.entry_kind, 'directory');
  assert.equal(record.source.exists, true);
  assert.equal(record.source.file.path_version, 1);
  remote.reply = request => accepted(request, 'company', { pathVersion: 1, baseId: 'base_removed' });
  const removal = await notes.mutate({ root: company, path: 'empty', operation: 'trash', directory: true });
  await notes.running;
  assert.equal(operation(removal.operation_id).state, 'accepted');
  assert.equal(notes.get(company, 'empty'), undefined);
});

function pause() {
  let entered, resume;
  const started = new Promise(resolve => { entered = resolve; });
  const wait = new Promise(resolve => { resume = resolve; });
  return { started, resume, async atReply() { entered(); await wait; } };
}

test('a late rename reply cannot place files after the registered replica changes', async t => {
  const { notes, remote, operation, submitted, boxes } = await fixture(t);
  const record = await notes.adopt(company, from);
  const gate = pause();
  remote.reply = async request => { await gate.atReply(); return accepted(request, 'company'); };
  const move = await notes.mutate({ root: company, path: from, target, operation: 'rename' });
  await gate.started;
  try {
    boxes.replace([catalog[0], { ...catalog[1], box_key: 'changed-replica' }]);
  } finally { gate.resume(); }
  await notes.running;
  const saved = operation(move.operation_id);
  assert.equal(saved.state, 'queued');
  assert.equal(saved.receipt, undefined);
  assert.equal(record.pending, true);
  assert.equal(record.path, from);
  assert.deepEqual(saved.request, submitted[0]);
  assert.equal(await readFile(path.join(notes.root, record.localPath), 'utf8'), 'original');
  assert.equal(notes.get(company, target), undefined);

  boxes.replace(catalog);
  await notes.pump();
  assert.deepEqual(submitted[1], submitted[0]);
  assert.equal(notes.get(company, target), record);
  assert.equal(record.pending, false);
});

test('a delayed offline lookup cannot seal the request after a rebind', async t => {
  const { notes, remote, operation, submitted, boxes } = await fixture(t);
  const gate = pause();
  remote.read = async query => { await gate.atReply(); return snapshot(query.root, query.path, { exists: false }); };
  const record = await notes.stageLocal('offline.md', { root: company, text: 'still local' });
  const running = notes.pump();
  await gate.started;
  try {
    boxes.replace([catalog[0], { ...catalog[1], box_key: 'changed-replica' }]);
  } finally { gate.resume(); }
  await running;
  const saved = operation(record.lastOperation);
  assert.equal(saved.state, 'queued');
  assert.equal(saved.base.base_id, undefined);
  assert.equal(saved.request, undefined);
  assert.equal(record.source.base_id, undefined);
  assert.equal(submitted.length, 0);
});

for (const rejection of [false, true]) {
  test(`a delayed ${rejection ? 'rejection' : 'receipt'} preserves cancellation evidence and independent progress`, async t => {
    const { notes, remote, operation, submitted } = await fixture(t);
    const record = await notes.adopt(company, from);
    const unrelated = await notes.adopt('box', from);
    const gate = pause();
    remote.reply = async (request, query) => {
      if (request.kind === 'rename') {
        await gate.atReply();
        if (rejection) throw Object.assign(Error('Rejected earlier move'), { status: 422 });
      }
      return accepted(request, query.box_id);
    };
    const move = await notes.mutate({ root: company, path: from, target, operation: 'rename' });
    await gate.started;
    const evidence = { mode: 'keep_original_folder', previousState: 'held' };
    try {
      // Model the durable journal change left by a cancellation while the old
      // request is in flight. Its exact sealed request remains in the journal.
      await notes.change(() => {
        notes.transaction(() => {
          notes.saveOp({ ...operation(move.operation_id), state: 'cancelled', cancellation: evidence });
          delete record.pathOperation;
          record.pending = false;
          notes.persist(record);
        });
      });
      await notes.save('box', from, 'independent draft', (await notes.read(unrelated)).base);
    } finally { gate.resume(); }
    await notes.running;
    const saved = operation(move.operation_id);
    assert.deepEqual(saved.cancellation, evidence);
    assert.equal(saved.state, 'cancelled');
    assert.equal(saved.receipt, undefined);
    assert.deepEqual(saved.request, submitted[0]);
    assert.equal(notes.get(company, from), record);
    assert.equal(notes.get(company, target), undefined);
    assert.equal(operation(unrelated.lastOperation).state, 'accepted');
    assert.equal(unrelated.source.text, 'independent draft');
  });
}

test('Main acceptance cannot place a replacement inode saved at the old path during flight', async t => {
  const { notes, remote, operation, directory } = await fixture(t);
  const record = await notes.adopt(company, from);
  const gate = pause();
  remote.reply = async request => { await gate.atReply(); return accepted(request, 'company'); };
  const move = await notes.mutate({ root: company, path: from, target, operation: 'rename' });
  await gate.started;
  const oldPath = path.join(notes.root, record.localPath);
  const original = path.join(directory, 'external-original.md');
  try {
    await rename(oldPath, original);
    await writeFile(oldPath, 'separate external file');
  } finally { gate.resume(); }
  await notes.running;
  const saved = operation(move.operation_id);
  assert.equal(saved.state, 'accepted');
  assert.match(saved.placement.error, /different local file/);
  assert.equal(record.pending, true);
  assert.equal(notes.get(company, target), undefined);
  assert.equal(await readFile(oldPath, 'utf8'), 'separate external file');
  assert.equal(await readFile(original, 'utf8'), 'original');
});

test('a delayed rename advances exactly its queued edit at the accepted path and base', async t => {
  const { notes, remote, operation, submitted } = await fixture(t);
  const record = await notes.adopt(company, from);
  const gate = pause();
  remote.reply = async request => {
    if (request.kind === 'rename') {
      await gate.atReply();
      return accepted(request, 'company', { baseId: 'base_moved' });
    }
    return accepted(request, 'company', { pathVersion: 1, baseId: 'base_edited' });
  };
  const move = await notes.mutate({ root: company, path: from, target, operation: 'rename' });
  await gate.started;
  let editID;
  try {
    await notes.save(company, from, 'edit during move', (await notes.read(record)).base);
    editID = record.lastOperation;
    assert.equal(operation(editID).request, undefined);
  } finally { gate.resume(); }
  await notes.running;
  assert.equal(operation(move.operation_id).state, 'accepted');
  assert.equal(operation(editID).state, 'accepted');
  assert.deepEqual(submitted.map(request => [request.operation_id, request.path, request.base_id]), [
    [move.operation_id, from, 'base_before'], [editID, target, 'base_moved'],
  ]);
  assert.equal(notes.get(company, target), record);
  assert.equal(record.pending, false);
  assert.equal(await readFile(path.join(notes.root, record.localPath), 'utf8'), 'edit during move');
});

test('an unrelated persisted predecessor cannot seal the next draft', async t => {
  const { notes, remote, operation, submitted } = await fixture(t);
  const record = await notes.adopt(company, from);
  const gate = pause();
  remote.reply = async request => { await gate.atReply(); return accepted(request, 'company'); };
  await notes.save(company, from, 'first draft', (await notes.read(record)).base);
  await gate.started;
  const first = record.lastOperation;
  let second;
  try {
    await notes.save(company, from, 'next draft', (await notes.read(record)).base);
    second = record.lastOperation;
    notes.emit = () => {
      const row = operation(first);
      if (row.state !== 'accepted') return;
      row.receipt.note.generation = 'filesystem:unrelated';
      notes.saveOp(row);
    };
  } finally { gate.resume(); }
  await notes.running;
  assert.equal(operation(second).state, 'held');
  assert.equal(operation(second).request, undefined);
  assert.equal(operation(second).predecessor, first);
  assert.equal(submitted.length, 1);
  assert.equal(await readFile(path.join(notes.root, record.localPath), 'utf8'), 'next draft');
});

test('offline folder children seal only after their exact parent succeeds', async t => {
  const { notes, remote, operation, submitted } = await fixture(t);
  const gate = pause();
  remote.read = query => snapshot(query.root, query.path, { exists: false, directory: query.directory === 'true' });
  remote.reply = async request => {
    if (request.directory) await gate.atReply();
    return accepted(request, 'company');
  };
  const parent = await notes.stageLocal('folder', { root: company, directory: true });
  notes.pump();
  await gate.started;
  let child;
  try {
    child = await notes.stageLocal('folder/child.md', { root: company, text: 'child draft' });
    notes.pump();
    assert.equal(operation(child.lastOperation).request, undefined);
  } finally { gate.resume(); }
  await notes.running;
  assert.equal(operation(parent.lastOperation).state, 'accepted');
  assert.equal(operation(child.lastOperation).state, 'accepted');
  assert.deepEqual(submitted.map(request => request.path), ['folder', 'folder/child.md']);
  assert.equal(child.pending, false);
});

test('unreadable receipt data holds an exact request without publishing response content', async t => {
  const { notes, remote, operation, submitted } = await fixture(t);
  const record = await notes.adopt(company, from);
  remote.reply = () => { throw new SyntaxError('unrelated response body'); };
  await notes.save(company, from, 'preserved draft', (await notes.read(record)).base);
  await notes.running;
  const saved = operation(record.lastOperation);
  assert.equal(saved.state, 'held');
  assert.match(saved.reason, /unreadable save data/);
  assert.doesNotMatch(JSON.stringify(saved), /unrelated response body/);
  assert.deepEqual(saved.request, submitted[0]);
  assert.equal(notes.retryTimer, undefined);
  assert.equal(await readFile(path.join(notes.root, record.localPath), 'utf8'), 'preserved draft');
});

for (const replacement of [false, true]) {
  test(`restart completes an interrupted deletion handover with ${replacement ? 'a new file at the old path' : 'the same accepted receipt'}`, async t => {
    const { notes, operation, remote, directory, submitted, boxes } = await fixture(t);
    const record = await notes.adopt(company, from);
    notes.emit = async (_type, event) => { if (event.previousPath) throw Error('Interrupted acknowledgement'); };
    const remove = await notes.mutate({ root: company, path: from, operation: 'trash' });
    await notes.running;
    const saved = operation(remove.operation_id);
    assert.equal(saved.state, 'accepted');
    assert.equal(saved.placement.stage, 'done');
    assert.equal(record.pending, true);
    assert.equal(await readFile(saved.placement.retained, 'utf8'), 'original');
    let newRecord;
    if (replacement) newRecord = await notes.stageLocal(from, { root: company, text: 'new file at reused path' });
    await notes.close();
    const events = [];
    const restored = new NotesSync(directory, remote, { boxes, emit: (_type, event) => events.push(event) });
    try {
      await restored.init();
      assert.equal(restored.get(company, from)?.id, newRecord?.id);
      assert.equal(restored.byID.get(record.id).pending, false);
      assert.equal(events.filter(event => event.previousPath === from && event.operation_id === remove.operation_id).length, replacement ? 0 : 1);
      assert.equal(submitted.length, 1);
      assert.equal(await readFile(saved.placement.retained, 'utf8'), 'original');
      if (newRecord) assert.equal(await readFile(path.join(restored.root, newRecord.localPath), 'utf8'), 'new file at reused path');
    } finally { await restored.close(); }
  });
}

test('a failed final acknowledgement commit preserves the accepted placement for restart', async t => {
  const { notes, operation, remote, directory, submitted, boxes } = await fixture(t);
  const record = await notes.adopt(company, from);
  const persist = notes.persist.bind(notes);
  let interrupted = false;
  notes.persist = updated => {
    if (!interrupted && updated.path === target && !updated.pathOperation) {
      interrupted = true;
      throw Error('Final placement checkpoint interrupted');
    }
    persist(updated);
  };
  const move = await notes.mutate({ root: company, path: from, target, operation: 'rename' });
  await notes.running;
  const saved = operation(move.operation_id);
  assert.equal(saved.state, 'accepted');
  assert.equal(saved.placement.stage, 'done');
  assert.match(saved.placement.error, /checkpoint interrupted/);
  assert.equal(record.pathOperation.id, move.operation_id);
  assert.equal(record.pending, true);
  await notes.close();
  const restored = new NotesSync(directory, remote, { boxes });
  try {
    await restored.init();
    assert.equal(restored.get(company, target).pending, false);
    assert.equal(restored.get(company, target).pathOperation, undefined);
    assert.equal(submitted.length, 1);
  } finally { await restored.close(); }
});
