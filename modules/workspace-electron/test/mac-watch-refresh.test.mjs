import assert from 'node:assert/strict';
import test from 'node:test';
import {DocumentTabs} from '../renderer/tabs.js';
import {MacWatchRefresh} from '../renderer/mac-watch-refresh.js';

const batch = (path, macContentNames) => ({type: 'directory-changed', root: 'mac', path, macContentNames});

function fixture(prepare = () => {}) {
  const tabs = new DocumentTabs();
  const reads = [], changes = [], conflicts = [], attachmentRefreshes = [];
  const watch = new MacWatchRefresh({
    tabs, prepare,
    open(input) { return new Promise((resolve, reject) => reads.push({input, resolve, reject})); },
    changed: (value, contentChanged) => changes.push([value.path, contentChanged]),
    conflict: value => conflicts.push(value.path),
    refreshAttachments: value => attachmentRefreshes.push(value.path),
  });
  function show(path, fields = {}) {
    const value = {root: 'mac', path, kind: 'text', binding_id: `binding:${path}`, text: 'original', base: 'original-base',
      entry: {name: path.split('/').pop(), revision: 'original'}, ...fields};
    tabs.open(value, {newTab: true});
    watch.syncTabs();
    return value;
  }
  function reply(index, value, text, fields = {}) {
    reads[index].resolve({root: value.root, path: value.path, kind: value.kind, binding_id: value.binding_id,
      text, base: `base:${text}`, entry: {...value.entry, revision: `revision:${text}`}, ...fields});
  }
  return {watch, tabs, reads, changes, conflicts, attachmentRefreshes, show, reply};
}

test('one burst updates two open files including a structured file and retains a dirty draft', async () => {
  const {watch, reads, changes, conflicts, show, reply} = fixture();
  const one = show('folder/one.md');
  const two = show('folder/two.canvas');
  const draft = show('folder/draft.md', {text: 'unsaved', dirty: true});
  const other = show('other/one.md');
  const pending = watch.refresh(batch('folder', ['one.md', 'two.canvas', 'draft.md', 'one.md', '../other/one.md', 'unopened.md']));
  assert.deepEqual(reads.map(({input}) => input.path), [one.path, two.path]);
  reply(0, one, 'new note');
  reply(1, two, '{"nodes":[]}');
  await pending;
  assert.deepEqual(changes, [[one.path, true], [two.path, true]]);
  assert.deepEqual([one.text, two.text, draft.text, draft.base, other.text], ['new note', '{"nodes":[]}', 'unsaved', 'original-base', 'original']);
  assert.deepEqual(conflicts, [draft.path]);
});

test('unknown names revalidate open direct children and matching leased attachments only', async () => {
  const {watch, tabs, show, reply, reads, attachmentRefreshes} = fixture();
  const note = show('folder/one.md');
  const closed = show('folder/closed.md');
  tabs.close();
  const nested = show('folder/child/note.md');
  const elsewhere = show('elsewhere/with-asset.md');
  const other = show('elsewhere/other-asset.md');
  show('folder/main.md', {root: 'box'});
  watch.trackAttachment(elsewhere, {lease: 'one', root: 'mac', path: 'folder/image.png'});
  watch.trackAttachment(elsewhere, {lease: 'two', root: 'mac', path: 'folder/map.pdf'});
  watch.trackAttachment(other, {lease: 'three', root: 'mac', path: 'folder/child/image.png'});
  watch.trackAttachment(note, {lease: 'released', root: 'mac', path: 'folder/gone.png'});
  watch.releaseAttachment(note, 'released');

  const pending = watch.refresh(batch('folder', null));
  assert.deepEqual(reads.map(({input}) => input.path), [note.path]);
  assert.deepEqual(attachmentRefreshes, [elsewhere.path]);
  reply(0, note, 'updated');
  await pending;
  await watch.refresh(batch('folder', ['gone.png']));
  await watch.refresh(batch('folder', []));
  await watch.refresh({type: 'directory-changed', root: 'mac', path: 'folder'});
  assert.deepEqual(attachmentRefreshes, [elsewhere.path]);
  assert.equal(reads.length, 1);
  assert.equal(nested.text, 'original');
  assert.equal(tabs.get('mac', closed.path).text, 'original');
});

test('a newer response wins even when it leaves the text unchanged', async () => {
  const {watch, reads, changes, show, reply} = fixture();
  const value = show('folder/note.md');
  const first = watch.refresh(batch('folder', ['note.md']));
  const second = watch.refresh(batch('folder', ['note.md']));
  assert.equal(reads.length, 2);
  reply(1, value, 'original', {base: 'original-base', entry: value.entry});
  await second;
  reply(0, value, 'obsolete');
  await first;
  assert.equal(value.text, 'original');
  assert.deepEqual(changes, [[value.path, false]]);
});

test('a newer hint invalidates an older read even if the newer read fails or preserves a draft', async () => {
  const {watch, reads, conflicts, show, reply} = fixture();
  const value = show('folder/note.md');
  const older = watch.refresh(batch('folder', ['note.md']));
  const newer = watch.refresh(batch('folder', ['note.md']));
  reads[1].reject(Error('temporarily unavailable'));
  await newer;
  reply(0, value, 'obsolete');
  await older;
  assert.equal(value.text, 'original');

  const beforeDraft = watch.refresh(batch('folder', ['note.md']));
  value.dirty = true;
  await watch.refresh(batch('folder', ['note.md']));
  value.dirty = false;
  reply(2, value, 'also obsolete');
  await beforeDraft;
  assert.equal(value.text, 'original');
  assert.deepEqual(conflicts, [value.path]);
  assert.equal(reads.length, 3);
});

test('in-flight refresh cannot replace a draft entered before the reply or a retained disk draft', async () => {
  let edited = false;
  const {watch, conflicts, show, reply} = fixture(value => {
    if (edited) { value.text = 'pending property'; value.dirty = true; }
  });
  const value = show('folder/note.md');
  const pending = watch.refresh(batch('folder', ['note.md']));
  edited = true;
  reply(0, value, 'on disk');
  await pending;
  assert.equal(value.text, 'pending property');
  assert.deepEqual(conflicts, [value.path]);

  edited = false;
  value.dirty = false;
  const retained = watch.refresh(batch('folder', ['note.md']));
  reply(1, value, 'on disk', {draft: {text: 'recovery'}});
  await retained;
  assert.equal(value.text, 'pending property');
  assert.deepEqual(conflicts, [value.path, value.path]);
});

test('a pending property input blocks the reply without replacing the editor contents', async () => {
  let propertyFocused = false;
  const {watch, conflicts, show, reply} = fixture(() => !propertyFocused);
  const value = show('folder/note.md');
  const pending = watch.refresh(batch('folder', ['note.md']));
  propertyFocused = true;
  reply(0, value, 'on disk');
  await pending;
  assert.equal(value.text, 'original');
  assert.deepEqual(conflicts, [value.path]);
});

test('rename, changed binding and a reply for a replacement binding preserve the current view', async () => {
  const {watch, tabs, changes, show, reply} = fixture();
  const value = show('folder/note.md');
  const renamed = watch.refresh(batch('folder', ['note.md']));
  assert.ok(tabs.move('mac', value.path, 'folder/renamed.md'));
  reply(0, value, 'obsolete', {path: 'folder/note.md'});
  await renamed;

  const rebound = watch.refresh(batch('folder', ['renamed.md']));
  const oldBinding = value.binding_id;
  value.binding_id = 'new binding';
  reply(1, value, 'obsolete', {binding_id: oldBinding});
  await rebound;

  const replacement = watch.refresh(batch('folder', ['renamed.md']));
  reply(2, value, 'different file', {binding_id: 'different binding'});
  await replacement;
  assert.equal(value.text, 'original');
  assert.deepEqual(changes, []);
});

test('closed and retargeted tabs reject late replies even when the same object becomes visible again', async () => {
  const {watch, tabs, changes, show, reply} = fixture();
  const value = show('folder/note.md');
  const tab = tabs.activeTab;
  const closed = watch.refresh(batch('folder', ['note.md']));
  tabs.close();
  watch.syncTabs();
  assert.equal(tabs.reopenClosed(), tab);
  watch.syncTabs();
  reply(0, value, 'old before close');
  await closed;

  const retargeted = watch.refresh(batch('folder', ['note.md']));
  tabs.visit({kind: 'directory', root: 'mac', path: 'folder'});
  watch.syncTabs();
  tabs.open(value);
  watch.syncTabs();
  reply(1, value, 'old before retarget');
  await retargeted;
  assert.equal(value.text, 'original');
  assert.deepEqual(changes, []);
});

test('manual refresh supersedes a pending watch reply and a later watch supersedes manual application', async () => {
  const {watch, changes, show, reply} = fixture();
  const value = show('folder/note.md');
  const watched = watch.refresh(batch('folder', ['note.md']));
  const manual = watch.begin(value);
  reply(0, value, 'old watch reply');
  await watched;
  assert.equal(value.text, 'original');
  assert.equal(watch.isLatest(value, manual), true);

  const laterWatch = watch.refresh(batch('folder', ['note.md']));
  assert.equal(watch.isLatest(value, manual), false);
  reply(1, value, 'later watch reply');
  await laterWatch;
  assert.deepEqual(changes, [[value.path, true]]);
  assert.equal(value.text, 'later watch reply');
});

test('binary preview refresh replaces only revision and URL and leaves oversized text unopened', async () => {
  const {watch, reads, changes, show, reply} = fixture();
  const image = show('folder/photo.png', {kind: 'image', binding_id: undefined, url: 'loom-file://preview/old', text: undefined, base: undefined});
  const oversized = show('folder/large.md', {kind: 'binary', binding_id: undefined, text: undefined});
  const pending = watch.refresh(batch('folder', ['photo.png', 'large.md']));
  assert.deepEqual(reads.map(({input}) => input.path), [image.path]);
  reply(0, image, 'irrelevant text', {url: 'loom-file://preview/new'});
  await pending;
  assert.equal(image.text, undefined);
  assert.equal(image.base, undefined);
  assert.equal(image.url, 'loom-file://preview/new');
  assert.equal(oversized.text, undefined);
  assert.deepEqual(changes, [[image.path, true]]);
});
