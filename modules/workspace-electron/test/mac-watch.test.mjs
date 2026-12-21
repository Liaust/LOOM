import assert from 'node:assert/strict';
import {EventEmitter, once} from 'node:events';
import {mkdir, mkdtemp, rename, rm} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import {MacDirectoryWatches} from '../src/mac-watch.mjs';

async function fixture(t, resolve) {
  const root = await mkdtemp(path.join(os.tmpdir(), 'loom-watch-batch-'));
  const deliveries = new EventEmitter();
  const events = [];
  const watches = new MacDirectoryWatches({
    resolve: relative => resolve ? resolve(root, relative) : path.join(root, relative),
    openWatch(_file, _options, change) {
      const watcher = new EventEmitter();
      watcher.change = name => change('change', name);
      watcher.close = () => { watcher.closed = true; };
      return watcher;
    },
    emit(type, data) { events.push({type, ...data}); deliveries.emit('batch'); },
  });
  t.after(async () => { watches.close(); await rm(root, {recursive: true, force: true}); });
  const observe = async relative => {
    await watches.observe(relative);
    return watches.entries.get(relative).watcher;
  };
  const advance = async milliseconds => {
    const batch = once(deliveries, 'batch');
    t.mock.timers.tick(milliseconds);
    await batch;
  };
  t.mock.timers.enable({apis: ['setTimeout']});
  return {root, events, watches, observe, advance};
}

test('continuous changes flush on the first timer with unique visible filenames', async t => {
  const {events, observe, advance} = await fixture(t);
  const watcher = await observe('');
  watcher.change(Buffer.from('one.md'));
  t.mock.timers.tick(100);
  for (const name of ['two.md', '.tmp', 'credentials', 'one.md']) watcher.change(name);
  await advance(50);
  assert.deepEqual(events, [{type: 'directory-changed', root: 'mac', path: '', macContentNames: ['one.md', 'two.md']}]);
  watcher.change('.hidden');
  await advance(150);
  assert.deepEqual(events[1].macContentNames, []);
});

test('missing, untrusted or overflowing names request one bounded folder revalidation', async t => {
  const {events, observe, advance} = await fixture(t);
  const watcher = await observe('');
  for (const unreliable of [null, '', '../x', '/file', 'other\\file', Buffer.from([255])]) {
    watcher.change('one.md');
    watcher.change(unreliable);
    watcher.change('two.md');
    await advance(150);
  }
  for (let index = 0; index < 65; index++) watcher.change(`${index}.md`);
  await advance(150);
  assert.equal(events.length, 7);
  assert.ok(events.every(event => event.path === '' && event.macContentNames === null));
});

test('closed, failed, forgotten and evicted watchers cannot deliver pending or late changes', async t => {
  const {events, watches, observe} = await fixture(t, root => root);
  const flush = t.mock.method(watches, 'flush');

  const failed = await observe('failed');
  failed.change('one.md');
  failed.emit('error', Error('watch failed'));
  const restarted = await observe('failed');
  failed.emit('close');
  failed.change('late.md');
  assert.equal(watches.entries.get('failed').watcher, restarted);

  const moved = await observe('parent/child');
  moved.change('two.md');
  watches.forgetSubtree('parent');
  moved.change('late.md');

  restarted.change('three.md');
  for (let index = 0; index < 64; index++) await observe(`folder-${index}`);
  assert.equal(watches.entries.size, 64);
  assert.equal(restarted.closed, true);
  restarted.change('late.md');

  const closing = watches.entries.get('folder-0').watcher;
  closing.change('four.md');
  watches.close();
  closing.change('late.md');
  await watches.observe('after-close');
  t.mock.timers.tick(150);
  assert.equal(watches.entries.size, 0);
  assert.equal(flush.mock.callCount(), 0);
  assert.deepEqual(events, []);
});

test('moving and replacing a real directory drops the old watcher and batch', async t => {
  const {root, events, watches, observe} = await fixture(t);
  await mkdir(path.join(root, 'notes'));
  const watcher = await observe('notes');
  watcher.change('one.md');
  await rename(path.join(root, 'notes'), path.join(root, 'moved'));
  await mkdir(path.join(root, 'notes'));
  await watches.flush('notes', watches.entries.get('notes'));
  assert.equal(watcher.closed, true);
  assert.deepEqual(events, []);
  assert.notEqual(await observe('notes'), watcher);
});

test('closing during watch setup or directory revalidation discards the old work', async t => {
  let release;
  let blocked = true;
  const {events, watches, observe} = await fixture(t, (root, relative) => {
    if (blocked) return new Promise(resolve => { release = () => resolve(path.join(root, relative)); });
    return path.join(root, relative);
  });
  const pending = watches.observe('');
  watches.remove('');
  release();
  await pending;
  assert.equal(watches.entries.size, 0);

  blocked = false;
  const watcher = await observe('');
  watcher.change('one.md');
  blocked = true;
  const flushing = watches.flush('', watches.entries.get(''));
  watches.close();
  release();
  await flushing;
  assert.deepEqual(events, []);
});
