import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import {mkdtemp, rm} from 'node:fs/promises';
import {PassThrough, Readable} from 'node:stream';
import {setTimeout as delay} from 'node:timers/promises';
import {DirectoryTree} from '../renderer/tree-model.js';
import {applicationGroup, applicationViewRef} from '../src/application-data.mjs';
import {ApplicationCatalogue} from '../src/application-views.mjs';
import {refreshApplicationFolders} from '../src/application-watch-refresh.mjs';
import {applicationWatchBody, applicationWatchEvents} from '../src/application-watch.mjs';
import {DirectoryWatch} from '../src/directory-watch.mjs';
import {MainFiles} from '../src/transport.mjs';

const descriptor = {
  ref: 'appdata_sample', available: true, source_kind: 'application_data', read_only: true,
  box_id: 'box_sample', project_id: 'project_sample', view_revision: 'sha256:example',
  format: 'zotero-webdav',
};
const {ref, box_id, project_id, view_revision} = descriptor;
const binding = {root: ref, box_id, project_id, view_revision};
const desktopRef = applicationViewRef(binding);
const owner = {box_id, available: true};

const wire = (type, paths, echo = binding) => `data: ${JSON.stringify({type, paths, ...echo})}\n\n`;
function scriptedStream(...chunks) {
  return Object.assign(Readable.from(chunks.map(chunk => Buffer.from(chunk))), {
    statusCode: 200, headers: {'content-type': 'text/event-stream'},
  });
}

function localCatalogue() {
  const remote = new MainFiles('');
  remote.boxes.boxes.set('box', owner);
  const catalogue = new ApplicationCatalogue(remote);
  remote.json = async () => ({data: {roots: [descriptor]}});
  return {remote, catalogue};
}

async function until(predicate) {
  for (let attempt = 0; attempt < 100; attempt++) {
    if (predicate()) return;
    await delay(10);
  }
  assert.fail('Application watch did not reach the expected state.');
}

function controlledWatch(t) {
  const {remote} = localCatalogue();
  const streams = [], events = [];
  let visible = true;
  const catalogue = new ApplicationCatalogue(remote, undefined, () => controller.refreshApplications());
  const controller = new DirectoryWatch(remote, {
    applicationView: (root, paths) => catalogue.watchView(root, paths),
    visible: () => visible,
    emit: (type, event) => events.push({type, ...event}),
    retryMs: 1,
  });
  remote.watchApplication = async (view, paths, {signal}) => {
    const stream = Object.assign(new PassThrough(), {
      statusCode: 200, headers: {'content-type': 'text/event-stream'},
    });
    signal.addEventListener('abort', () => stream.destroy(), {once: true});
    streams.push({view, paths, signal, stream});
    return stream;
  };
  remote.request = async () => assert.fail('The ordinary watch route is not an application fallback.');
  t.after(() => controller.close());
  return {catalogue, controller, streams, events, setVisible(value) {
    visible = value;
    controller.refreshApplications();
  }};
}

test('the explorer refreshes its desktop folder through one canonical paths-only Unix watch', async t => {
  const dir = await mkdtemp(path.join(os.tmpdir(), 'loom-app-watch-'));
  const socket = path.join(dir, 'api.sock');
  const agent = new http.Agent();
  const calls = [];
  let stream;
  const server = http.createServer(async (request, response) => {
    let body = '';
    for await (const chunk of request) body += chunk;
    calls.push({method: request.method, url: new URL(request.url, 'http://local'), body});
    response.writeHead(200, {'Content-Type': 'text/event-stream'});
    const ready = Buffer.from(wire('ready', ['.', 'é:"example"']));
    const split = ready.indexOf(195) + 1;
    response.write(ready.subarray(0, split));
    setImmediate(() => response.write(ready.subarray(split)));
    stream = response;
  });
  await new Promise(resolve => server.listen(socket, resolve));
  t.after(async () => {
    agent.destroy();
    server.closeAllConnections();
    await new Promise(resolve => server.close(resolve));
    await rm(dir, {recursive: true, force: true});
  });
  const {remote, catalogue} = localCatalogue();
  const lanes = [];
  remote.lane = async lane => { lanes.push(lane); return {socket, agent}; };
  await catalogue.read();
  const paths = ['', 'é:"example"'];
  const scopes = paths.map(path => ({root: desktopRef, path}));
  const listings = [];
  const model = new DirectoryTree(async input => { listings.push(input); return {entries: []}; });
  const state = {root: desktopRef, path: '', section: 'files', filesView: 'directory', sequence: 0};
  const changed = [], rendered = [], refreshes = [];
  const controller = new DirectoryWatch(remote, {
    applicationView: (root, paths) => catalogue.watchView(root, paths),
    emit(type, event) {
      if (type !== 'explorer-changed') return;
      changed.push(event);
      refreshes.push(refreshApplicationFolders(event, {
        state, scopes: () => scopes, model,
        renderDirectory: page => rendered.push(page), renderTree: () => {},
      }));
    },
  });
  t.after(() => controller.close());
  controller.setScopes(scopes);
  await until(() => rendered.length === 1);
  stream.write(wire('changed', ['.']));
  await until(() => rendered.length === 2);
  await Promise.all(refreshes);
  assert.deepEqual(changed, [{root: desktopRef, paths}, {root: desktopRef, paths: ['']}]);
  assert.deepEqual(listings, [{root: desktopRef, path: ''}, {root: desktopRef, path: ''}]);
  controller.close();
  assert.deepEqual(lanes, ['explorer-watch']);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, 'POST');
  assert.equal(calls[0].url.pathname, '/v1/files/watch');
  assert.deepEqual([...calls[0].url.searchParams], Object.entries(binding));
  assert.deepEqual(JSON.parse(calls[0].body), {paths: ['.', 'é:"example"']});
});

test('generic application watch and provider write routes cannot send a request', async () => {
  const {remote, catalogue} = localCatalogue();
  remote.lane = async () => assert.fail('Invalid request opened a lane.');
  await catalogue.read();
  const view = catalogue.watchView(desktopRef);
  await assert.rejects(remote.request('watch', {root: ref}, {method: 'POST', body: {paths: ['.']}}), /bound directory/);
  await assert.rejects(remote.request('watch', {}, {method: 'POST', body: {root: ref, paths: ['.']}}), /bound directory/);
  await assert.rejects(remote.request('watch', {root: [ref], paths: '["."]'}), /bound directory/);
  await assert.rejects(remote.request('entries', {root: ref}, {method: 'POST', body: {paths: ['.']}}), /read-only/);
  await assert.rejects(remote.request('content', {root: ref}, {method: 'GET', body: {}, view}), /read-only/);
  await assert.rejects(remote.watchApplication({...view}, ['']), /view changed/);
  await assert.rejects(remote.watchApplication({...view, box_id: undefined}, ['']), /registered view/);
  await assert.rejects(remote.watchApplication(view, ['../other']), /watch directory/);
});

test('only an observed, currently available registered view can bind its immutable desktop selection', async () => {
  const {remote, catalogue} = localCatalogue();
  catalogue.restore([descriptor]);
  assert.equal(catalogue.watchView(desktopRef), null);
  await catalogue.read({project: 'unrelated'}).catch(() => {});
  assert.equal(catalogue.watchView(desktopRef), null);
  await catalogue.read();
  const initial = catalogue.watchView(desktopRef);
  assert.ok(initial && Object.isFrozen(initial));
  assert.equal(catalogue.watchView(ref), null);
  assert.equal(catalogue.watchView(applicationGroup.ref), null);
  catalogue.merge([], {more: true});
  assert.equal(catalogue.watchView(desktopRef), null);
  await catalogue.read();
  remote.boxes.boxes.set('box', {...owner, available: false});
  assert.equal(catalogue.watchView(desktopRef), null);
  remote.boxes.boxes.set('box', owner);
  catalogue.online = false;
  assert.equal(catalogue.watchView(desktopRef), null);
  await catalogue.read();
  const replacement = {...descriptor, view_revision: 'sha256:new'};
  catalogue.merge([replacement], {});
  assert.equal(catalogue.watchView(desktopRef), null);
  assert.ok(catalogue.watchView(applicationViewRef({...binding, view_revision: replacement.view_revision})));
});

test('a scoped discovery does not confirm a restored selection from another project', async () => {
  const {remote, catalogue} = localCatalogue();
  catalogue.restore([descriptor]);
  remote.json = async () => ({data: {roots: []}});
  await catalogue.read({project: 'unrelated'});
  assert.equal(catalogue.online, true);
  assert.equal(catalogue.watchView(desktopRef), null);
});

test('notification validation rejects absent, mixed, duplicate and excessive echoes', async t => {
  const invalid = {
    'legacy frame': wire('ready', ['.'], {}),
    'wrong canonical root': wire('ready', ['.'], {...binding, root: 'appdata_other'}),
    'wrong owner': wire('ready', ['.'], {...binding, box_id: 'box_other'}),
    'wrong project': wire('ready', ['.'], {...binding, project_id: 'project_other'}),
    'wrong revision': wire('ready', ['.'], {...binding, view_revision: 'sha256:other'}),
    'duplicate root': wire('ready', ['.']).replace('"root":', '"root":"appdata_other","root":'),
    'changed before ready': wire('changed', ['.']),
    'ready repeats': wire('ready', ['.']) + wire('ready', ['.']),
    'empty root alias': wire('ready', ['']),
    'mixed paths': wire('ready', ['.']) + wire('changed', ['.', 'another']),
    'duplicate paths': wire('ready', ['.']) + wire('changed', ['.', '.']),
    'extra content': wire('ready', ['.'], {...binding, payload: 'example'}),
    'truncated frame': wire('ready', ['.']).slice(0, -1),
    'oversized frame': wire('ready', ['.']).replace('example', 'x'.repeat(1024 * 1024)),
    'invalid UTF-8': Buffer.from([255]),
  };
  for (const [name, data] of Object.entries(invalid)) await t.test(name, async () => {
    await assert.rejects(Array.fromAsync(applicationWatchEvents(scriptedStream(data), binding, [''])));
  });
  await assert.rejects(Array.fromAsync(applicationWatchEvents(scriptedStream(wire('ready', ['.'])), binding, ['', 'missing'])));
});

test('application watch requests enforce distinct paths, the path limit and the byte limit', () => {
  assert.throws(() => applicationWatchBody(['', '']), /watch directory/);
  assert.throws(() => applicationWatchBody(['folder//child']), /watch directory/);
  assert.throws(() => applicationWatchBody(['é'.repeat(2049)]), /watch directory/);
  assert.throws(() => applicationWatchBody(Array.from({length: 4097}, (_, i) => String(i))), /watch scope/);
  assert.throws(() => applicationWatchBody(Array.from({length: 300}, (_, i) => 'x'.repeat(3900) + i)), /too large/);
});

test('only live visible provider directories open streams, even across a window hide', async t => {
  const {catalogue, controller, streams, setVisible} = controlledWatch(t);
  catalogue.restore([descriptor]);
  controller.setScopes([{root: desktopRef, path: 'Folder'}]);
  assert.equal(streams.length, 0);
  await catalogue.read();
  assert.equal(streams.length, 1);
  assert.deepEqual(streams[0].paths, ['Folder']);
  setVisible(false);
  assert.equal(streams[0].signal.aborted, true);
  setVisible(true);
  assert.equal(streams.length, 2);
  controller.setScopes([{root: desktopRef, path: 'Library/Attachments.ZIP'}]);
  assert.equal(streams[1].signal.aborted, true);
  assert.equal(streams.length, 2);
  assert.equal(catalogue.watchDirectory(desktopRef, 'Library/Attachments.ZIP/member'), false);
  assert.equal(catalogue.watchDirectory(applicationGroup.ref, ''), false);
  assert.equal(catalogue.watchView(ref, ['Folder']), null);
});

test('watch hints keep the desktop selection and discard queued changes after withdrawal or a Box switch', async t => {
  const {catalogue, controller, streams, events} = controlledWatch(t);
  await catalogue.read();
  controller.setScopes([{root: desktopRef, path: 'Folder'}, {root: desktopRef, path: 'Other'}]);
  const first = streams[0];
  assert.deepEqual(first.view, binding);
  first.stream.write(wire('ready', ['Folder', 'Other']));
  await until(() => events.length === 1);
  assert.deepEqual(events.pop(), {type: 'explorer-changed', root: desktopRef, paths: ['Folder', 'Other']});
  first.stream.write(wire('changed', ['Other']));
  await until(() => controller.groups.get(desktopRef)?.dirty?.has('Other'));

  const moved = {...descriptor, box_id: 'box_second'};
  const secondBinding = {...binding, box_id: moved.box_id};
  const secondRef = applicationViewRef(secondBinding);
  catalogue.remote.boxes.boxes.set('box:second', {box_id: moved.box_id, available: true});
  catalogue.merge([moved], {});
  assert.equal(first.signal.aborted, true);
  assert.equal(streams.length, 1);
  controller.setScopes([{root: secondRef, path: 'Folder'}]);
  const second = streams[1];
  second.stream.write(wire('ready', ['Folder'], secondBinding));
  await until(() => events.length === 1);
  assert.deepEqual(events.pop(), {type: 'explorer-changed', root: secondRef, paths: ['Folder']});

  second.stream.write(wire('changed', ['Folder'], secondBinding));
  await until(() => controller.groups.get(secondRef)?.dirty?.has('Folder'));
  await catalogue.withdraw(second.view, Error('Withdrawn.'));
  assert.equal(second.signal.aborted, true);
  await delay(65);
  assert.deepEqual(events, []);
});

test('EOF, absent echoes, and unsupported watch responses fall back without retrying', async t => {
  const {catalogue, controller, streams, events, setVisible} = controlledWatch(t);
  await catalogue.read();
  controller.setScopes([{root: desktopRef, path: 'Folder'}]);
  streams[0].stream.end(wire('ready', ['Folder']));
  await until(() => events.length === 1);
  assert.equal(events.pop().type, 'explorer-watch-status');
  controller.reconnect();
  setVisible(false);
  setVisible(true);
  controller.setScopes([{root: desktopRef, path: 'Folder'}]);
  await delay(65);
  assert.equal(streams.length, 1);
  assert.deepEqual(events, []);

  catalogue.disconnect();
  await catalogue.read();
  assert.equal(streams.length, 2);
  streams[1].stream.write(wire('ready', ['Folder'], {}));
  await until(() => events.length === 1);
  assert.equal(events.pop().type, 'explorer-watch-status');
  assert.equal(streams[1].signal.aborted, true);

  catalogue.disconnect();
  let unsupportedCalls = 0;
  catalogue.remote.watchApplication = async () => {
    unsupportedCalls++;
    throw Object.assign(Error('Missing route'), {status: 404});
  };
  await catalogue.read();
  await until(() => events.length === 1);
  assert.equal(events[0].root, desktopRef);
  assert.equal(events[0].type, 'explorer-watch-status');
  await delay(65);
  assert.equal(unsupportedCalls, 1);
});

test('an application hint refreshes only the visible tree branch and retains the open document and draft', async () => {
  const requests = [];
  const oldPage = {entries: [{name: 'Old', relative_path: 'Folder/Old', kind: 'file'}]};
  const newPage = {entries: [{name: 'New', relative_path: 'Folder/New', kind: 'file'}]};
  const model = new DirectoryTree(async input => { requests.push(input); return newPage; });
  for (const [root, path] of [[desktopRef, 'Folder'], [desktopRef, 'Unrelated'], ['box', 'Folder']]) {
    model.remember(root, path, oldPage);
    await model.expand(root, path);
  }
  const document = {root: 'box', path: 'draft.md', text: 'Unsaved', dirty: true};
  const state = {section: 'files', filesView: 'document', sequence: 0, root: 'box', path: '', document, dirty: true};
  let treeRenders = 0;
  await refreshApplicationFolders({root: desktopRef, paths: ['Folder', 'Unrelated']}, {
    state, model, scopes: () => [{root: desktopRef, path: 'Folder'}],
    renderDirectory: () => assert.fail('A tree hint must not replace the open document.'),
    renderTree: () => treeRenders++,
  });
  assert.deepEqual(requests, [{root: desktopRef, path: 'Folder'}]);
  assert.deepEqual(model.branch(desktopRef, 'Folder').page, newPage);
  assert.deepEqual(model.branch(desktopRef, 'Unrelated').page, oldPage);
  assert.deepEqual(model.branch('box', 'Folder').page, oldPage);
  assert.equal(state.document, document);
  assert.deepEqual(document, {root: 'box', path: 'draft.md', text: 'Unsaved', dirty: true});
  assert.equal(treeRenders, 1);
});

test('the open folder reuses its tree read and ignores a listing that arrives after navigation', async () => {
  const oldPage = {entries: [{name: 'Old', relative_path: 'Folder/Old', kind: 'file'}]};
  const newPage = {entries: [{name: 'New', relative_path: 'Folder/New', kind: 'file'}]};
  const state = {section: 'files', filesView: 'directory', sequence: 0, activeBox: 'box', root: desktopRef, path: 'Folder'};
  const renders = [];
  let count = 0, release;
  const model = new DirectoryTree(async () => {
    count++;
    if (count === 1) return newPage;
    return new Promise(resolve => { release = resolve; });
  });
  model.remember(desktopRef, 'Folder', oldPage);
  await model.expand(desktopRef, 'Folder');
  const options = {state, model, scopes: () => [{root: desktopRef, path: 'Folder'}],
    renderDirectory: page => renders.push(page), renderTree: () => {}};
  const event = {root: desktopRef, paths: ['Folder']};
  await refreshApplicationFolders(event, options);
  assert.equal(count, 1);
  assert.deepEqual(renders, [newPage]);
  const late = refreshApplicationFolders(event, options);
  await until(() => release);
  state.sequence++;
  state.activeBox = 'box:second';
  state.root = 'box:second';
  release(oldPage);
  await late;
  assert.equal(count, 2);
  assert.deepEqual(renders, [newPage]);
});
