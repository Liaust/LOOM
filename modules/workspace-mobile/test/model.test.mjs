import test from 'node:test';
import assert from 'node:assert/strict';
import { Tabs, normalizedPath, resolveLocalLink, moveDestination, folderAncestors, mainConnectionLabel, restoredDrawerRoot } from '../renderer/model.mjs';

test('location reveal expands all parents but never ancestors outside a granted view', () => {
  assert.deepEqual(folderAncestors('Documents/.loom-acceptance/mobile/New folder'),['Documents','Documents/.loom-acceptance','Documents/.loom-acceptance/mobile','Documents/.loom-acceptance/mobile/New folder']);
  assert.deepEqual(folderAncestors('Notes/Company/Research','Notes/Company'),['Notes/Company','Notes/Company/Research']);
  assert.deepEqual(folderAncestors(''),[]);
  assert.throws(()=>folderAncestors('Notes/Personal','Notes/Company'));
  assert.throws(()=>folderAncestors('Notes/../private'));
});

test('move destinations distinguish browsing the current parent from moving into a subfolder', () => {
  const entry = {name:'hard puzzles website.md',path:'Topics/Logic puzzles/hard puzzles website.md'};
  assert.deepEqual(moveDestination(entry,'Topics/Logic puzzles'),{target:entry.path,unchanged:true});
  assert.deepEqual(moveDestination(entry,'Topics/Logic puzzles/hard-logic-website'),{target:'Topics/Logic puzzles/hard-logic-website/hard puzzles website.md',unchanged:false});
  assert.equal(moveDestination({name:'Idea.md',path:'idea.md'},'').unchanged,true);
  assert.throws(()=>moveDestination(entry,'../outside'));
});

test('Main resource paths can include legitimate hidden user folders', () => {
  assert.equal(normalizedPath('Documents/.loom-acceptance/mobile/note.md'), 'Documents/.loom-acceptance/mobile/note.md');
  assert.throws(() => normalizedPath('Documents/../escape'));
});

test('normal navigation replaces the active tab and preserves back/forward', () => {
  const tabs = new Tabs(); tabs.open('Notes/A.md'); tabs.open('Notes/B.md');
  assert.equal(tabs.items.length, 1); assert.equal(tabs.path, 'Notes/B.md');
  tabs.step(-1); assert.equal(tabs.path, 'Notes/A.md'); tabs.step(1); assert.equal(tabs.path, 'Notes/B.md');
  tabs.step(-1); tabs.open('Notes/C.md'); assert.equal(tabs.step(1), false);
});
test('explicit new tabs, rename and restored sessions retain correct paths', () => {
  const tabs = new Tabs(); tabs.open('Notes/Folder/A.md'); tabs.open('Notes/Folder/B.md', true);
  assert.equal(tabs.items.length, 2); tabs.relocate('Notes/Folder', 'Documents/Folder');
  const restored = new Tabs(JSON.parse(JSON.stringify(tabs.snapshot())));
  assert.equal(restored.path, 'Documents/Folder/B.md'); restored.close(restored.active); assert.equal(restored.path, 'Documents/Folder/A.md');
});
test('legacy sessions migrate strings without losing tabs or their history position', () => {
  const saved = { active: 'notes', tabs: [
    { id: 'empty', history: [], position: 0 },
    { id: 'notes', history: ['Notes/A.md', 'Notes/B.md', 'Notes/C.md'], position: 1 },
    { id: 'other', history: ['Documents/D.md'], position: 0 },
  ] };
  const tabs = new Tabs(saved);
  assert.equal(tabs.active, 'notes');
  assert.equal(tabs.current.position, 1);
  assert.deepEqual(tabs.current.history, saved.tabs[1].history.map(path => ({ root: 'device-drafts', path })));
  assert.deepEqual(tabs.currentResource, { root: 'device-drafts', path: 'Notes/B.md' });
  assert.equal(tabs.root, 'device-drafts');
  assert.equal(tabs.step(1), true); assert.equal(tabs.path, 'Notes/C.md');
  tabs.active = 'empty';
  assert.equal(tabs.path, ''); assert.equal(tabs.root, 'device-drafts');
  assert.deepEqual(tabs.current.history, []);
  assert.deepEqual(new Tabs(JSON.parse(JSON.stringify(tabs.snapshot()))).snapshot(), tabs.snapshot());
  assert.deepEqual(saved.tabs[1].history, ['Notes/A.md', 'Notes/B.md', 'Notes/C.md']);
});
test('same paths in different roots reuse one tab and retain root-aware back/forward', () => {
  const tabs = new Tabs();
  const roots = ['device-drafts', 'box', 'storage', 'box:box_123'];
  for (const root of roots) tabs.open('Notes/A.md', false, root);
  assert.equal(tabs.items.length, 1);
  assert.deepEqual(tabs.current.history, roots.map(root => ({ root, path: 'Notes/A.md' })));
  tabs.open('Notes/A.md'); assert.equal(tabs.current.history.length, 4);
  const restored = new Tabs(JSON.parse(JSON.stringify(tabs.snapshot())));
  for (const root of [...roots].reverse()) {
    assert.equal(restored.path, 'Notes/A.md'); assert.equal(restored.root, root);
    if (root !== roots[0]) assert.equal(restored.step(-1), true);
  }
  assert.equal(restored.step(-1), false);
  for (const root of roots.slice(1)) {
    assert.equal(restored.step(1), true); assert.equal(restored.root, root);
  }
  restored.step(-1); restored.open('Notes/B.md');
  assert.deepEqual(restored.currentResource, { root: 'storage', path: 'Notes/B.md' });
  assert.equal(restored.step(1), false);
});

test('cold launch keeps the Files drawer independent of the file tab and preserves legacy history', () => {
  const saved={active:'old',tabs:[{id:'old',position:1,history:['Notes/Local.md',{root:'box',path:'Projects/Result.md'}]}],viewRoot:'box:other'};
  const tabs=new Tabs(saved);
  assert.equal(restoredDrawerRoot(saved,tabs.root),'box:other');
  assert.equal(restoredDrawerRoot({...saved,viewRoot:'../unknown'},tabs.root),'box');
  tabs.open(tabs.path,false,tabs.root,'original');
  assert.equal(tabs.current.history.length,2);
  tabs.open(tabs.path,false,tabs.root,'replacement');
  tabs.relocate('Projects','Moved','box','replacement');
  const reopened=new Tabs(JSON.parse(JSON.stringify(tabs.snapshot())));
  assert.deepEqual(reopened.currentResource,{root:'box',path:'Moved/Result.md',box_id:'replacement'});
  assert.ok(reopened.step(-1));
  assert.deepEqual(reopened.currentResource,{root:'box',path:'Projects/Result.md',box_id:'original'});
  assert.ok(reopened.step(-1));
  assert.deepEqual(reopened.currentResource,{root:'device-drafts',path:'Notes/Local.md'});
});
test('explicit new tabs inherit the open root and empty tabs persist their own root', () => {
  const tabs = new Tabs(); tabs.open('Notes/A.md', false, 'box');
  const first = tabs.current;
  const second = tabs.open('Notes/A.md', true);
  assert.notEqual(first.id, second.id); assert.equal(tabs.items.length, 2);
  assert.equal(tabs.root, 'box');
  tabs.open('Notes/A.md', true, 'storage'); assert.equal(tabs.root, 'storage');
  const empty = tabs.new('', 'box:box_123');
  assert.deepEqual(tabs.currentResource, { root: 'box:box_123', path: '' });
  const restored = new Tabs(JSON.parse(JSON.stringify(tabs.snapshot())));
  assert.equal(restored.active, empty.id); assert.equal(restored.current.position, 0);
  assert.deepEqual(restored.current.history, []);
  assert.equal(restored.root, 'box:box_123'); assert.equal(restored.path, '');
  restored.open('Notes/First.md'); assert.equal(restored.root, 'box:box_123');
  restored.new(); assert.equal(restored.root, 'device-drafts');
});
test('rename changes only the requested root across every tab and history entry', () => {
  const tabs = new Tabs();
  tabs.open('Notes/Folder/A.md');
  tabs.open('Notes/Folder/A.md', false, 'box');
  tabs.open('Notes/Folder/B.md', false, 'box');
  const mixed = tabs.current;
  tabs.open('Notes/Folder/A.md', true, 'storage');
  const storage = tabs.current;
  tabs.open('Notes/Folder/A.md', true, 'box:box_123');
  const otherBox = tabs.current;
  tabs.open('Notes/FolderExtra/A.md', true, 'box');
  const sibling = tabs.current;
  tabs.open('Notes/Folder/C.md', true, 'box');
  const saved = tabs.snapshot();
  tabs.relocate('Notes/Folder', 'Documents/Folder');
  assert.deepEqual(mixed.history, [
    { root: 'device-drafts', path: 'Notes/Folder/A.md' },
    { root: 'box', path: 'Documents/Folder/A.md' },
    { root: 'box', path: 'Documents/Folder/B.md' },
  ]);
  assert.equal(mixed.position, 2); assert.equal(tabs.path, 'Documents/Folder/C.md');
  assert.equal(storage.history[0].path, 'Notes/Folder/A.md');
  assert.equal(otherBox.history[0].path, 'Notes/Folder/A.md');
  assert.equal(sibling.history[0].path, 'Notes/FolderExtra/A.md');
  tabs.relocate('Notes/Folder/A.md', 'Notes/Renamed.md', 'storage');
  assert.equal(storage.history[0].path, 'Notes/Renamed.md');
  assert.equal(otherBox.history[0].path, 'Notes/Folder/A.md');
  assert.equal(saved.tabs[0].history[1].path, 'Notes/Folder/A.md');
  assert.deepEqual(new Tabs(tabs.snapshot()).snapshot(), tabs.snapshot());
});
test('bad session entries do not shift a valid selected resource', () => {
  const history = [null, 'Notes/Before.md', { root: 'box', path: '../escape' },
    { root: 'box', path: 'Notes/Current.md' }, { root: '../box', path: 'Notes/Invalid.md' },
    'Notes/After.md', { root: 'storage', path: 'Notes/Last.md' },
    { path: 'Notes/MissingRoot.md' }, { root: 'box', path: 42 }, '/absolute.md'];
  const saved = { active: 'valid', tabs: [null, {}, { id: 'bad', history: null },
    { id: 'valid', history, position: 3 }, { id: 'valid', history: [], position: 0 },
    { id: 'empty', root: 'storage', history: [], position: 80 },
    { id: 'invalid-root', root: '/box', history: [], position: 0 }] };
  const tabs = new Tabs(saved);
  assert.deepEqual(tabs.items.map(tab => tab.id), ['valid', 'empty', 'invalid-root']);
  assert.deepEqual(tabs.currentResource, { root: 'box', path: 'Notes/Current.md' });
  assert.equal(tabs.current.position, 1); assert.equal(tabs.current.history.length, 4);
  assert.equal(tabs.step(1), true); assert.equal(tabs.path, 'Notes/After.md');
  assert.equal(tabs.root, 'device-drafts');
  const onInvalid = new Tabs({ tabs: [{ id: 'valid', history, position: 4 }] });
  assert.deepEqual(onInvalid.currentResource, { root: 'box', path: 'Notes/Current.md' });
  tabs.active = 'empty'; assert.equal(tabs.root, 'storage'); assert.equal(tabs.current.position, 0);
  tabs.active = 'invalid-root'; assert.equal(tabs.root, 'device-drafts');
});
test('restored tab/history limits retain the selected resource and bound positions', () => {
  const history = Array.from({ length: 205 }, (_, index) => `Notes/${index}.md`);
  for (const [position, path] of [[2, 'Notes/2.md'], [150, 'Notes/150.md'], [999, 'Notes/204.md'], [-1, 'Notes/0.md'], [1.5, 'Notes/0.md'], [NaN, 'Notes/0.md'], [Infinity, 'Notes/0.md'], ['2', 'Notes/0.md']]) {
    const tabs = new Tabs({ tabs: [{ id: 'notes', history, position }] });
    assert.equal(tabs.path, path); assert.equal(tabs.current.history.length, 100);
    assert.ok(tabs.current.position >= 0 && tabs.current.position < 100);
    assert.equal(tabs.step(0.5), false); assert.equal(tabs.step(NaN), false);
  }
  const tabs = new Tabs({ active: 'missing', tabs: Array.from({ length: 45 }, (_, index) => ({ id: String(index), history: [], position: 0 })) });
  assert.equal(tabs.items.length, 40); assert.equal(tabs.active, '0');
  assert.throws(() => tabs.new(), /Close a tab/);
  const growing = new Tabs();
  for (let index = 0; index < 105; index++) growing.open(`Notes/${index}.md`, false, 'box');
  assert.equal(growing.current.history.length, 100); assert.equal(growing.current.position, 99);
  assert.equal(growing.current.history[0].path, 'Notes/5.md');
});
test('invalid roots and paths are rejected without changing the session', () => {
  const tabs = new Tabs(); tabs.open('Notes/A.md', false, 'box');
  const saved = tabs.snapshot();
  for (const root of ['', '/box', '../box', 'box/name', 'box\\name', 'box name', 'box\n', 'box\0', 'x'.repeat(161), null, 42, {}]) {
    assert.throws(() => tabs.new('', root));
    assert.throws(() => tabs.open('Notes/B.md', false, root));
    assert.throws(() => tabs.relocate('Notes', 'Documents', root));
  }
  for (const path of ['../x', '/x', 'a/../x', 'a//x', 'a\\x', 'a\0x', null]) {
    assert.throws(() => tabs.new(path));
    assert.throws(() => tabs.open(path));
    assert.throws(() => tabs.relocate(path, 'Documents'));
    assert.throws(() => tabs.relocate('Notes', path));
  }
  assert.deepEqual(tabs.snapshot(), saved);
});
test('local paths cannot escape the app working tree', () => {
  for (const path of ['../x', '/x', 'a/../x', 'a//x', 'a\\x', 'a\0x']) assert.throws(() => normalizedPath(path));
  assert.equal(normalizedPath('Notes/Ideias.md'), 'Notes/Ideias.md');
});
test('wiki links resolve relative, root, alias and heading without assuming remote absence', () => {
  const entries = ['Notes/A.md', 'Notes/B.md', 'Documents/C.md', 'Notes/picture.png'].map(path => ({ path, kind: 'file' }));
  assert.deepEqual(resolveLocalLink('[[B#Introduction|Alias]]', 'Notes/A.md', entries), { path: 'Notes/B.md', heading: 'Introduction' });
  assert.equal(resolveLocalLink('../Documents/C', 'Notes/A.md', entries).path, 'Documents/C.md');
  assert.equal(resolveLocalLink('![[picture.png]]', 'Notes/A.md', entries).path, 'Notes/picture.png');
  assert.throws(() => resolveLocalLink('../../escape', 'Notes/A.md', entries), /leaves/);
  assert.throws(() => resolveLocalLink('file:///etc/x', 'Notes/A.md', entries), /External/);
  assert.throws(() => resolveLocalLink('Missing', 'Notes/A.md', entries), /not downloaded/);
});
test('Main connection distinguishes an intentional pause, lack of setup and unavailable evidence', () => {
  assert.equal(mainConnectionLabel({connection:'not_verified'}),'Setup required');
  const configured={connectedConfigured:true};
  for(const [state,label] of [['connected','Connected'],['unavailable','Main unavailable'],['not_verified','Connection unverified']]){
    assert.equal(mainConnectionLabel({...configured,connection:state}),label);
  }
  assert.equal(mainConnectionLabel({...configured,connection:'connected',offline:true}),'Working offline');
});
