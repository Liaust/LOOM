import test from 'node:test';
import assert from 'node:assert/strict';
import {DirectoryCache, reconcileTreeRows, workspaceChoice, visibleResource, visibleCreationFolder} from '../renderer/tree-view.mjs';

const page = (names, options = {}) => ({entries: names.map(path => ({path})), ...options});
const paths = value => value.entries.map(entry => entry.path);

test('a reconnect refreshes the affected folder and keeps cached rows when Main is unreachable', async () => {
  const calls = [];
  let answer = page(['before.md']);
  const cache = new DirectoryCache(async input => { calls.push(input); return answer; });
  await cache.read('box', 'Notes');
  await cache.read('box', 'Independent');
  answer = page([], {stale:true});
  cache.invalidate('box', ['Notes']);
  assert.deepEqual(paths(await cache.read('box', 'Notes')), ['before.md']);
  answer = page(['after.md']);
  cache.invalidate('box', ['Notes']);
  assert.deepEqual(paths(await cache.read('box', 'Notes')), ['after.md']);
  assert.deepEqual(paths(await cache.read('box', 'Independent')), ['before.md']);
  assert.deepEqual(calls.map(({path, refresh}) => [path, refresh]),
    [['Notes', false], ['Independent', false], ['Notes', true], ['Notes', true]]);
});

test('a delayed response after reconnect cannot replace new rows or cross into another Box', async () => {
  let older;
  const cache = new DirectoryCache(({root, refresh}) => {
    if (root === 'box:box_other') return Promise.resolve(page(['different.md']));
    if (refresh) return Promise.resolve(page(['new.md']));
    return new Promise(resolve => { older = resolve; });
  });
  const waiting = cache.read('box', 'Notes');
  cache.invalidate('box', ['Notes']);
  assert.deepEqual(paths(await cache.read('box', 'Notes')), ['new.md']);
  assert.deepEqual(paths(await cache.read('box:box_other', 'Notes')), ['different.md']);
  older(page(['old.md']));
  assert.deepEqual(paths(await waiting), ['new.md']);
  assert.deepEqual(paths(await cache.read('box', 'Notes')), ['new.md']);
});

test('a partial refresh keeps later rows until Main supplies the complete listing', async () => {
  let answer = page(['old.md', 'retained.md']);
  const cache = new DirectoryCache(async () => answer);
  await cache.read('box', 'Notes');
  answer = page(['new.md'], {next_cursor:'second'});
  const refreshed = await cache.read('box', 'Notes', {refresh:true});
  assert.deepEqual(paths(refreshed), ['old.md', 'retained.md', 'new.md']);
  answer = page(['retained.md']);
  assert.deepEqual(paths(await cache.read('box', 'Notes', {cursor:'second'})), ['new.md', 'retained.md']);
});

test('an expired continuation restarts just that directory', async () => {
  const calls = [];
  const cache = new DirectoryCache(async input => {
    calls.push(input);
    if (input.cursor) return {restart:true};
    return input.refresh ? page(['fresh.md']) : page(['first.md'], {next_cursor:'expired'});
  });
  await cache.read('box', 'Notes');
  assert.deepEqual(paths(await cache.read('box', 'Notes', {cursor:'expired'})), ['fresh.md']);
  assert.deepEqual(calls.map(({path,cursor,refresh}) => [path,cursor,refresh]),
    [['Notes','',false], ['Notes','expired',true], ['Notes','',true]]);
});

test('ordinary browsing hides internal and acceptance paths at every depth', () => {
  for (const path of ['.loom','.loom-acceptance','.loom-acceptance-archive','Documents/.loom-acceptance/check.md','Projects/A/.git/config','Topics/.hidden.md']) assert.equal(visibleResource(path),false,path);
  for (const path of ['', 'Notes','Topics/version.2/note.md','Notes/Acceptance criteria.md','Projects/A/README.md']) assert.equal(visibleResource(path),true,path);
});

test('a restored hidden creation folder falls back to its visible ancestor', () => {
  assert.equal(visibleCreationFolder('Documents/.loom-acceptance/phone/Destination'),'Documents');
  assert.equal(visibleCreationFolder('.loom/state'),'');
  assert.equal(visibleCreationFolder('Topics/Logic puzzles'),'Topics/Logic puzzles');
  assert.equal(visibleCreationFolder(''),'');
});

function fixture() {
  const document = {activeElement: null};
  const container = {children: [], scrollTop: 140, ownerDocument: document,
    get firstChild() { return this.children[0] || null; },
    insertBefore(node, before) {
      const previous = this.children.indexOf(node);
      if (previous >= 0) this.children.splice(previous, 1);
      const index = before ? this.children.indexOf(before) : this.children.length;
      assert.ok(index >= 0);
      this.children.splice(index, 0, node);
    },
  };
  let created = 0;
  const row = (key, version = '1') => ({key, version, create() {
    created++;
    const node = {dataset: {}, ownerDocument: document,
      get nextSibling() { return container.children[container.children.indexOf(this) + 1] || null; },
      remove() { container.children.splice(container.children.indexOf(this), 1); if (document.activeElement === this) document.activeElement = null; },
      focus(options) { assert.equal(options.preventScroll, true); document.activeElement = this; },
    };
    return node;
  }});
  return {container, document, row, created: () => created};
}

test('expansion preserves unrelated row identity, focus and scroll position', () => {
  const {container, document, row, created} = fixture();
  reconcileTreeRows(container, [row('folder'), row('other-folder')]);
  const [folder, other] = container.children;
  document.activeElement = other;
  // A remote listing has not completed: the existing tree remains intact.
  const next = [row('folder', 'expanded'), row('folder/child'), row('other-folder')];
  assert.deepEqual(container.children, [folder, other]);
  reconcileTreeRows(container, next);
  assert.equal(container.children[2], other);
  assert.equal(document.activeElement, other);
  assert.equal(container.scrollTop, 140);
  assert.equal(created(), 4);
  reconcileTreeRows(container, next);
  assert.equal(created(), 4);
});

test('collapse, reorder, deletion and changed focused row update only affected nodes', () => {
  const {container, document, row} = fixture();
  reconcileTreeRows(container, [row('a'), row('a/child'), row('b')]);
  const a = container.children[0], b = container.children[2];
  document.activeElement = a;
  reconcileTreeRows(container, [row('b'), row('a', 'collapsed')]);
  assert.equal(container.children[0], b);
  assert.notEqual(container.children[1], a);
  assert.equal(document.activeElement, container.children[1]);
  reconcileTreeRows(container, []);
  assert.equal(container.children.length, 0);
});

test('identical paths in distinct workspaces do not share rows', () => {
  const {container, row} = fixture();
  reconcileTreeRows(container, [row(JSON.stringify(['personal', 'Notes']))]);
  const personal = container.children[0];
  reconcileTreeRows(container, [row(JSON.stringify(['company', 'Notes']))]);
  assert.notEqual(container.children[0], personal);
  assert.equal(container.children.length, 1);
});

test('Storage writes follow the current device grant and per-folder protections', async () => {
  const cache = new DirectoryCache(async () => ({entries: [
    {path:'Backups', read_only:true, writable:false}, {path:'Library', writable:true}
  ]}));
  await cache.read('storage','');
  assert.equal(cache.readOnly('storage','Backups'),true);
  assert.equal(cache.readOnly('storage','Library'),false);
  assert.equal(cache.readOnly('box','Backups'),false);
  assert.equal(workspaceChoice({ref:'storage', writable:true, read_only:false}).detail,'Main');
});

test('workspace switcher distinguishes local drafts, writable Boxes and readonly Storage', () => {
  assert.deepEqual(workspaceChoice({ref: 'device-drafts', label: 'On this iPhone', writable: true}), {label: 'On this iPhone', detail: 'Local only', icon: 'smartphone'});
  assert.deepEqual(workspaceChoice({ref: 'box:company', source_kind: 'box', label: 'Company', writable: true}), {label: 'Company', detail: 'Main', icon: 'box'});
  assert.deepEqual(workspaceChoice({ref: 'storage', label: 'Storage', writable: false}), {label: 'Storage', detail: 'Main · Read-only', icon: 'archive'});
  assert.equal(workspaceChoice({ref: 'unknown'}).detail, 'Main · Read-only');
});
