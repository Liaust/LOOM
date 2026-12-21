import { Capacitor, registerPlugin } from '@capacitor/core';
import { Keyboard } from '@capacitor/keyboard';
import { icons } from 'lucide';
import { marked } from 'marked';
import DOMPurify from 'dompurify';
import { undo, redo } from '@codemirror/commands';
import { LiveEditor, isEditableText, isMarkdown, defaultFileName, frontmatter } from '../../workspace-shared/editor.js';
import { openExactFile } from '../../workspace-electron/src/exact-file-location.mjs';
import { isFilingRoot } from '../../workspace-electron/src/box-roots.mjs';
import { fileReadIssue, verifyFileBox } from '../../workspace-electron/src/file-read-status.mjs';
import { PdfViewer } from '../../workspace-electron/renderer/pdf-viewer.js';
import { WorkView } from '../../workspace-electron/renderer/work-view.js';
import { resolveTaskAttachment } from '../../workspace-electron/renderer/inbox-links.js';
import { InboxView } from '../../workspace-electron/renderer/inbox-view.js';
import { workFileLocation, workRequest } from '../../workspace-electron/src/work-request.mjs';
import { Tabs, filename, parentPath, joinPath, isWithin, resolveLocalLink, referencePath, moveDestination, folderAncestors, mainConnectionLabel, normalizedPath, restoredDrawerRoot } from './model.mjs';
import {mobileThemes, mobileAppearance, applyMobileAppearance, privateAssetURL} from './appearance.mjs';
import {ViraAppearance, viraKey, preferences as viraPreferences, accents} from '../../workspace-electron/renderer/vira-appearance.js';
import {explorerVisibilityModes, explorerVisibilityMode, nextExplorerVisibility, visibleExplorerEntries} from '../../workspace-electron/renderer/explorer-visibility.js';
import {DirectoryCache, reconcileTreeRows, workspaceChoice, visibleResource, visibleCreationFolder} from './tree-view.mjs';
import {bindSearchInput} from './search.mjs';

globalThis.marked = marked;
globalThis.DOMPurify = DOMPurify;
const Native = registerPlugin('LoomWorkspace');
const $ = id => document.getElementById(id);
const element = (tag, className = '', text) => { const node = document.createElement(tag); node.className = className; if (text !== undefined) node.textContent = text; return node; };
const localRoot = 'device-drafts';
let viewRoot = localRoot;
const request = (action, options = {}) => Native.request({ root: viewRoot, ...options, action });
const operation = () => crypto.randomUUID();
const directoryCache = new DirectoryCache(input => request('list', input));
const rootViews = new Map();
const watchingRoots = new Set();
const pathRequests = new Map();
let roots = [{ ref: localRoot, label: 'On this iPhone', writable: true }], treeGeneration = 0, treeRefreshTimer, noteRefreshTimer;
let watchUpdate = Promise.resolve();
const cacheKey = (root, path) => JSON.stringify([root, path]);
const rootInfo = root => roots.find(item => item.ref === root);
const rootLabel = root => rootInfo(root)?.label || (root === localRoot ? 'On this iPhone' : root);
const canWrite = (root, path = '') => {
  if(root===localRoot)return true;
  const workspace=rootInfo(root);
  return workspace?.available !== false && workspace?.writable === true && workspace?.read_only !== true
    && !directoryCache.readOnly(root, path);
};
let tabs = new Tabs(), expanded = new Set(['Notes']), folder = 'Notes', editor, active, sourceMode = false, readMode = false;
let session = {}, saveTimer, noticeTimer, renderGeneration = 0, navigationIntent = 0, newEntry, nativeViewportHeight = window.innerHeight;
let restoringSession = true, needsPairing = false;
let mainDraftScope = '';
let sheetRelease, sheetOpener, treeReveal, sessionWrite = Promise.resolve();
let appearance = mobileAppearance();
let vira, privatePack, iconRefreshQueued = false;

function lucideIcon(name) {
  const definition = icons[name.split('-').map(part => part[0].toUpperCase() + part.slice(1)).join('')] || icons.File;
  function node([tag, attributes, children = []]) {
    const dom = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [key, value] of Object.entries(attributes || {})) dom.setAttribute(key, value);
    for (const child of children) dom.append(node(child));
    return dom;
  }
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  for (const [key, value] of Object.entries({ viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', 'stroke-width': 1.7, 'stroke-linecap': 'round', 'stroke-linejoin': 'round', 'aria-hidden': 'true' })) svg.setAttribute(key, value);
  for (const part of definition) svg.append(node(part));
  svg.dataset.lucide = name;
  return svg;
}
function refreshAppearance() {
  editor?.setTheme?.('one-dark');
  refreshIcons();
}
function refreshIcons() {
  if (iconRefreshQueued) return;
  iconRefreshQueued = true;
  queueMicrotask(() => {
    iconRefreshQueued = false;
    vira?.refreshIcons(document.body, root => {
      for (const placeholder of root.querySelectorAll('i[data-lucide]')) {
        const replacement = lucideIcon(placeholder.dataset.lucide);
        for (const attribute of placeholder.attributes) if (attribute.name.startsWith('data-') || attribute.name === 'class') replacement.setAttribute(attribute.name, attribute.value);
        placeholder.replaceWith(replacement);
      }
    });
  });
}
function icon(name) { const value = lucideIcon(name); refreshIcons(); return value; }
function labelButton(id, symbol, text) { $(id).replaceChildren(icon(symbol), ...(text ? [element('span', '', text)] : [])); }
function notice(message) {
  const node = $('notice'), owner = $('sheet').open ? $('sheet') : $('drawer').open ? $('drawer') : document.body;
  owner.append(node); node.textContent = message; node.hidden = false;
  clearTimeout(noticeTimer); noticeTimer = setTimeout(() => { node.hidden = true; document.body.append(node); }, 6500);
}
function run(action) { return (...args) => { try { return Promise.resolve(action(...args)).catch(error => notice(error.message)); } catch(error) { notice(error.message); } }; }
function showSave(message, error = false) { $('save-state').textContent = message; $('save-state').classList.toggle('error', error); }
function recordStatus(record = active) {
  if (!record) return;
  const states = { local_only: 'Saved on device · Local only', accepted: 'Saved on device · Main accepted', queued: 'Saved on device · Pending Main', pending: 'Saved on device · Awaiting Main', conflict: 'Saved on device · Conflict needs review', held: 'Saved on device · Needs attention', read_only: 'Cached · Read-only original' };
  showSave(record.dirty ? 'Saving on device…' : states[record.source_state] || 'Saved on device · Pending Main', ['held', 'conflict'].includes(record.source_state));
}
function selectViewRoot(root, {remember = true} = {}) {
  if(remember)rootViews.set(viewRoot, { folder, expanded: [...expanded] });
  viewRoot = root;
  const saved = rootViews.get(root);
  const base=rootInfo(root)?.path||'',defaultFolder=root===localRoot?'Notes':base;
  const visibleInScope=value=>{
    try { return visibleResource(normalizedPath(value))&&(!base||isWithin(value,base)); } catch { return false; }
  };
  const savedFolder=typeof saved?.folder==='string'?visibleCreationFolder(saved.folder):defaultFolder;
  folder=visibleInScope(savedFolder)?savedFolder:defaultFolder;
  expanded=new Set((Array.isArray(saved?.expanded)?saved.expanded:root===localRoot?['Notes']:[]).filter(visibleInScope));
  stopCreate();
  treeReveal = null;
  renderWorkspaceChoice();
  if ($('file-tree').dataset.root !== root) {
    $('file-tree').dataset.root = root;
    $('file-tree').replaceChildren(element('p', 'menu-caption', 'Opening workspace…'));
  }
  $('file-tree').setAttribute('aria-label', `${rootLabel(root)} files`);
  updateCreateButtons();
  if(!tabs.path)renderEmpty();
  treeGeneration++;
}

function updateCreateButtons() {
  $('drawer-new').disabled = $('drawer-folder').disabled = !canWrite(viewRoot, folder);
}

function persistSession() {
  if(restoringSession)return Promise.resolve();
  rootViews.set(viewRoot, { folder, expanded: [...expanded] });
  session = { ...session, ...tabs.snapshot(), expanded: [...expanded], folder, viewRoot, rootViews: [...rootViews], theme: appearance.theme, appearance: {...appearance} };
  const value = structuredClone(session);
  sessionWrite = sessionWrite.catch(() => {}).then(() => request('saveSession', { root: localRoot, value })).catch(error => notice(`Session could not be saved: ${error.message}`));
  return sessionWrite;
}

const editDraftPrefix = 'loom-mobile-edit-v1:';
function editDraftKey(root,path,boxID) {
  const scope = root === localRoot ? localRoot : mainDraftScope;
  return scope ? editDraftPrefix + JSON.stringify([scope,root,path,boxID || '']) : null;
}

function retainEarlierDraft(key,text,version = operation()) {
  const identity = JSON.parse(key.slice(editDraftPrefix.length));
  localStorage.setItem(editDraftPrefix + JSON.stringify([...identity,version]), JSON.stringify({text}));
}

function persistEditDraft(record) {
  if (!record.draftKey) return;
  try {
    if (record.earlierDraft) {
      retainEarlierDraft(record.draftKey,record.earlierDraft);
      delete record.earlierDraft;
    }
    if (!record.dirty) { localStorage.removeItem(record.draftKey); return; }
    const pending = record.pendingWrite;
    localStorage.setItem(record.draftKey, JSON.stringify({
      text:record.text, revision:record.revision, generation:record.generation,
      ...(record.refusedText === record.text ? {refused:true} : {}),
      pending:pending && {id:pending.operation_id,generation:pending.generation,
        ...(pending.text !== record.text ? {text:pending.text} : {})},
    }));
  } catch {
    if (active === record) showSave('Draft is open · Device draft storage unavailable', true);
  }
}

function restoreEditDraft(record) {
  if (!record.draftKey) return;
  let draft;
  try { draft = JSON.parse(localStorage.getItem(record.draftKey) || 'null'); }
  catch { return; }
  if (typeof draft?.text !== 'string' || !Number.isSafeInteger(draft.generation)) return;
  const pendingText = draft.pending?.text ?? draft.text;
  if (record.writable === false || draft.revision !== record.revision && pendingText !== record.text) {
    record.earlierDraft = draft.text;
    notice('A saved draft uses an earlier revision. View the draft in Local recovery.');
    return;
  }
  if (draft.revision === record.revision && draft.pending?.id) {
    record.pendingWrite = {text:pendingText,generation:draft.pending.generation,
      operation_id:draft.pending.id,expected_revision:draft.revision};
  }
  record.dirty = Boolean(record.pendingWrite) || draft.text !== record.text;
  record.text = draft.text;
  record.generation = draft.generation;
  if (draft.refused) record.refusedText = draft.text;
  if (!record.dirty) persistEditDraft(record);
}

async function flush() {
  clearTimeout(saveTimer);
  const record = active;
  if (record?.refreshing) await record.refreshing;
  if (!record?.dirty) { if (record?.saving) await record.saving; return; }
  verifyFileBox(record.root,record.box_id,rootInfo(record.root));
  if (record.saving) { await record.saving; if (record.dirty) return flush(); return; }
  record.saving = (async () => {
    while (record.dirty) {
      const write = record.pendingWrite ||= { text: record.text, generation: record.generation, expected_revision: record.revision, operation_id: operation() };
      persistEditDraft(record);
      let result;
      try {
        result = await request('save', { root: record.root, path: record.path, text: write.text, expected_revision: write.expected_revision, operation_id: write.operation_id });
      } catch (error) {
        if (error.code !== 'workspace.edit_refused') throw error;
        delete record.pendingWrite;
        if (record.generation === write.generation) record.refusedText = write.text;
        else record.earlierDraft = write.text;
        persistEditDraft(record);
        if (record.generation === write.generation) throw error;
        continue;
      }
      if (result.text !== write.text || result.operation_id !== write.operation_id) throw Error('The save returned an unrelated receipt. Your draft remains open.');
      record.revision = result.revision;
      record.source_state = result.source_state;
      record.dirty = write.generation !== record.generation;
      delete record.pendingWrite;
      persistEditDraft(record);
      if (active === record) recordStatus(record);
    }
  })();
  try { await record.saving; }
  catch (error) { if (active === record) showSave('Save needs attention · Draft still open', true); throw error; }
  finally { record.saving = null; }
}

function changed(text) {
  if (!active) return;
  if (active.refusedText !== undefined && active.refusedText !== text) {
    active.earlierDraft = active.refusedText;
    delete active.refusedText;
  }
  active.text = text; active.generation++; active.dirty = true;
  showSave('Saving on device…');
  persistEditDraft(active);
  clearTimeout(saveTimer);
  saveTimer = setTimeout(() => { flush().catch(error => notice(error.message)); }, 200);
}

function updateNavigation() {
  $('back').disabled = tabs.current.position <= 0;
  $('forward').disabled = tabs.current.position >= tabs.current.history.length - 1;
  $('tabs').replaceChildren(element('span', '', String(tabs.items.length)));
  $('tabs').setAttribute('aria-label', `Open tabs (${tabs.items.length})`);
  $('current-name').textContent = tabs.path ? filename(tabs.path).replace(/\.md$/i, '') : 'New tab';
  $('file-menu').disabled = !tabs.path;
  document.querySelector('[data-edit="attachment"]').hidden = tabs.root === 'storage';
  $('read-mode').hidden = !active || active.writable === false || !isEditableText(active.path);
  labelButton('read-mode', readMode ? 'square-pen' : 'book-open');
  $('read-mode').setAttribute('aria-label', readMode ? 'Edit note' : 'Reading view');
}

function stopEditor() { editor?.destroy(); editor = null; active = null; }

function updateWatches() {
  watchUpdate = watchUpdate.catch(() => {}).then(async () => {
    const desired = new Map();
    if (tabs.path && tabs.root !== localRoot) desired.set(tabs.root, [parentPath(tabs.path)]);
    if ($('drawer').open && viewRoot !== localRoot) desired.set(viewRoot, [...(desired.get(viewRoot) || []), ...visibleFolders()]);
    for (const root of watchingRoots) if (!desired.has(root)) {
      await request('watch', { root, paths: [] });
      watchingRoots.delete(root);
    }
    for (const [root, paths] of desired) {
      await request('watch', { root, paths: [...new Set(paths)].slice(0, 16) });
      watchingRoots.add(root);
    }
  });
  return watchUpdate;
}

function visibleFolders() {
  const base = rootInfo(viewRoot)?.path || '';
  return [base, ...[...expanded].filter(path => path !== base && (!base || isWithin(path, base)) &&
    folderAncestors(path, base).slice(0, -1).every(ancestor => ancestor === base || expanded.has(ancestor)))].slice(0, 16);
}

async function openFile(path, { newTab = false, history = true, heading, root = viewRoot, inboxRevision } = {}) {
  const boxID=rootInfo(root)?.box_id, intent=++navigationIntent;
  await flush();
  if(intent!==navigationIntent)return;
  if (history) tabs.open(path, newTab, root,boxID);
  if ($('drawer').open) $('drawer').close();
  closeSheet();
  await displayFile(path, heading,{inboxRevision});
}

async function displayFile(path, heading, { keepView = false, inboxRevision } = {}) {
  const {root,box_id:boxID}=tabs.currentResource;
  const expectedBox=boxID||rootInfo(root)?.box_id;
  const tab=tabs.active;
  if (!keepView && viewRoot !== root) selectViewRoot(root);
  const generation = ++renderGeneration;
  const current=()=>generation===renderGeneration&&tab===tabs.active&&tabs.root===root&&tabs.path===path;
  stopEditor(); updateNavigation(); showSave('');
  const sessionSaved=persistSession();
  if (!path) { renderEmpty(); return sessionSaved; }
  const content = $('document'); content.replaceChildren(element('div', 'unavailable', 'Opening…'));
  try {
    verifyFileBox(root,expectedBox,rootInfo(root));
    if (isEditableText(path)) {
      const note = await request('read', { root, path, inbox_revision:inboxRevision });
      if (!current()) return;
      verifyFileBox(root,expectedBox,rootInfo(root));
      if(note.root!==root||note.path!==path)throw Error('The saved note belongs to a different location.');
      active = { ...note, root, path, box_id:expectedBox, generation: 0, dirty: false,
        draftKey:editDraftKey(root,path,expectedBox) };
      restoreEditDraft(active);
      const host = element('div', 'editor-host'); content.replaceChildren(host);
      editor = new LiveEditor({ text: active.text, path, editable: note.writable !== false && !readMode, sourceMode, onChange: changed, onSave: () => run(flush)(), icon, notice,
        rename: note.writable === false ? undefined : renameCurrent, follow: run(follow), suggest: query => suggest(query, root), openTag: tag => openSearch('contents', '#' + tag, root), asset: reference => asset(reference, root, path),
        assetURLAllowed: url => typeof url === 'string' && url.startsWith('capacitor://localhost/_capacitor_file_'),
        attach: async () => importAttachments(), external: () => notice('Open external links through Share for now.'),
        form: async (title, fields) => formSheet(title, fields.map(field => ({ ...field, key: field.name || field.key }))),
      });
      host.append(editor.dom); if (heading) editor.heading(heading);
      recordStatus();
      if (note.refresh_on_open) scheduleNoteRefresh();
    } else {
      const file = await request('asset', { root, path, inbox_revision:inboxRevision }); if (!current()) return;
      const stat = file.entry || await request('stat', { root, path });
      if (!current()) return;
      verifyFileBox(root,expectedBox,rootInfo(root));
      const url = Capacitor.convertFileSrc(file.url);
      if (/\.(png|jpe?g|gif|webp|heic|avif)$/i.test(path)) {
        const view = element('div', 'image-view'), image = element('img'); image.alt = filename(path); image.src = url; view.append(image); content.replaceChildren(view);
      } else if (/\.pdf$/i.test(path)) {
        const viewer = new PdfViewer({ url, size: stat.size, name: filename(path), icon, notice, compact: true, external: () => notice('Use Share to open this link elsewhere.'), form: formSheet });
        editor = viewer; content.replaceChildren(viewer.dom); await viewer.mount();
      } else content.replaceChildren(element('div', 'unavailable', 'Preview is not available for this file type. The original can be shared from the file menu.'));
      showSave(root === localRoot ? 'Available on device · Local only' : 'Cached on demand · Main original');
    }
    if (!current()) return;
    if(!boxID&&expectedBox){tabs.open(path,false,root,expectedBox);void persistSession();}
    updateNavigation();
    void updateWatches().catch(error => notice(error.message));
  } catch (error) {
    if (current())showFileIssue(error,async()=>{
      if(isFilingRoot(root)&&(!rootInfo(root)||rootInfo(root).available===false))await loadRoots();
      if(current())return displayFile(path,heading,{keepView,inboxRevision});
    });
  } finally { await sessionSaved; }
}

function showFileIssue(error,retry){
  const issue=fileReadIssue(error),panel=element('div','unavailable');
  const retryFile=element('button','menu-row','Retry file'),files=element('button','menu-row','Choose workspace');
  const message=element('p','',`${issue.title}. ${issue.detail}`);message.setAttribute('role','status');
  panel.append(message,retryFile,files);
  retryFile.onclick=run(retry);files.onclick=run(chooseRoot);
  $('document').replaceChildren(panel);showSave(issue.title,true);
}

function renderEmpty() {
  const view = element('div', 'empty-screen');
  const actions = [['square-pen', 'New note', () => beginCreate(false)], ['search', 'Go to file', () => openSearch('files')]];
  if (needsPairing) actions.unshift(['link', 'Connect to Main', connectMain]);
  for (const [symbol, text, action] of actions) {
    if(symbol==='square-pen'&&!canWrite(viewRoot,folder))continue;
    const button = element('button',symbol === 'square-pen' ? 'create-note' : '');
    button.append(icon(symbol), element('span', '', text)); button.onclick = run(action); view.append(button);
  }
  $('document').replaceChildren(view); updateNavigation();
}

async function children(path, refresh = false, root = viewRoot) {
  return (await directoryCache.read(root, path, { refresh }))?.entries || [];
}

async function showDrawer() {
  await flush(); closeSheet();
  if (!$('drawer').open) $('drawer').showModal();
  if (viewRoot !== localRoot) directoryCache.invalidate(viewRoot, visibleFolders());
  $('file-tree').focus({preventScroll:true});
  await renderTree();
}

function expandFolder(path) {
  for (const ancestor of folderAncestors(path, rootInfo(viewRoot)?.path || '')) expanded.add(ancestor);
}
async function revealLocation(path, root = viewRoot, directory = false) {
  if (viewRoot !== root) selectViewRoot(root);
  folder = visibleCreationFolder(directory ? path : parentPath(path));
  expandFolder(folder); treeReveal = {root, path:visibleResource(path) ? path : folder};
  await showDrawer(); await persistSession();
  if (!visibleResource(path)) notice('Hidden files stay out of the explorer. The open file and any pending edits are preserved.');
}

async function renderTree() {
  const ownRoot = viewRoot, generation = ++treeGeneration;
  const tree = $('file-tree'), rows = [], openPaths = new Set(expanded);
  tree.setAttribute('aria-busy', 'true');
  async function render(path, depth) {
    if (generation !== treeGeneration || ownRoot !== viewRoot) return;
    let page;
    try { page = await directoryCache.read(ownRoot, path); }
    catch (error) {
      if (depth === 0) throw error;
      rows.push({key: JSON.stringify([ownRoot, path, 'error']), version: error.message, create: () => {
        const message = element('p', 'menu-caption tree-error', error.message);
        message.setAttribute('role', 'status');
        return message;
      }});
      return;
    }
    if (generation !== treeGeneration || ownRoot !== viewRoot) return;
    const entries = page?.entries || [];
    for (const entry of [...visibleExplorerEntries(entries.filter(entry => visibleResource(entry.path)), appearance.visibility)].sort((a, b) => (a.kind === 'directory' ? 0 : 1) - (b.kind === 'directory' ? 0 : 1) || a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' }))) {
      const selected = entry.path === tabs.path && ownRoot === tabs.root;
      const opened = openPaths.has(entry.path);
      rows.push({key: cacheKey(ownRoot, entry.path), version: JSON.stringify([entry.name, entry.kind, depth, selected, opened]), create: () => {
      const ownedEntry = {...entry, root: ownRoot};
      const row = element('button', `tree-row${entry.kind === 'directory' ? ' folder' : ''}${entry.path === tabs.path && ownRoot === tabs.root ? ' selected' : ''}`);
      row.style.setProperty('--depth', depth); row.setAttribute('role', 'treeitem'); row.setAttribute('aria-label', entry.name);
      const fileIcon = icon(entry.kind === 'directory' ? 'folder' : /\.(png|jpe?g|gif|webp)$/i.test(entry.name) ? 'image' : 'file-text');
      fileIcon.dataset.fileIcon = 'true'; fileIcon.dataset.fileName = entry.name; fileIcon.dataset.fileDirectory = String(entry.kind === 'directory'); fileIcon.dataset.fileExpanded = String(opened);
      if (entry.kind === 'directory') { const chevron = icon(opened ? 'chevron-down' : 'chevron-right'); chevron.classList.add('chevron'); row.append(chevron, fileIcon); row.setAttribute('aria-expanded', String(opened)); }
      else { const spacer = element('span', 'chevron'); row.append(spacer, fileIcon); }
      row.append(element('span', 'tree-name', entry.name));
      row.onclick = run(async () => {
        if (ownRoot !== viewRoot) return;
        if (row._longPress) { row._longPress = false; return; }
        if (entry.kind !== 'directory') { await openFile(entry.path, { root: ownRoot }); return; }
        folder = entry.path;
        updateCreateButtons();
        if (expanded.has(entry.path)) expanded.delete(entry.path);
        else {
          expanded.add(entry.path);
          if (ownRoot !== localRoot) directoryCache.invalidate(ownRoot, [entry.path]);
        }
        row.setAttribute('aria-busy', 'true');
        try { await renderTree(); await persistSession(); }
        finally { row.removeAttribute('aria-busy'); }
      });
      let timer, origin;
      row.onpointerdown = event => { origin = [event.clientX, event.clientY]; timer = setTimeout(() => { if (!row.isConnected || ownRoot !== viewRoot) return; row._longPress = true; void fileActions(ownedEntry); }, 550); };
      row.onpointermove = event => { if (origin && Math.hypot(event.clientX - origin[0], event.clientY - origin[1]) > 8) clearTimeout(timer); };
      row.onpointerup = row.onpointercancel = () => clearTimeout(timer);
      row.oncontextmenu = event => { event.preventDefault(); clearTimeout(timer); void fileActions(ownedEntry); };
      return row;
      }});
      if (entry.kind === 'directory' && opened) await render(entry.path, depth + 1);
    }
    if (page?.next_cursor) {
      rows.push({key: JSON.stringify([ownRoot, path, 'more']), version: JSON.stringify([page.next_cursor, depth, entries.length]), create: () => {
        const more = element('button', 'menu-row', 'Load more'); more.style.paddingLeft = `${24 + depth * 16}px`;
        more.onclick = run(async () => {
          if (ownRoot !== viewRoot) return;
          await directoryCache.read(ownRoot, path, { cursor: page.next_cursor });
          if (ownRoot === viewRoot) await renderTree();
        });
        return more;
      }});
    }
  }
  try {
    await render(rootInfo(ownRoot)?.path || '', 0);
    if (generation !== treeGeneration || ownRoot !== viewRoot) return;
    if(!rows.length)rows.push({key:JSON.stringify([ownRoot,'empty']),version:'empty',create:()=>element('p','menu-caption','No visible files in this workspace.')});
    reconcileTreeRows(tree, rows); updateCreateButtons(); refreshIcons();
    if (treeReveal?.root === ownRoot) {
      const key = cacheKey(ownRoot, treeReveal.path);
      const row = [...tree.children].find(node => node.dataset.treeKey === key);
      if (row) { row.scrollIntoView({block: 'nearest'}); treeReveal = null; }
    }
    $('selected-folder').textContent = folder || rootLabel(ownRoot);
    void updateWatches().catch(error => notice(error.message));
  }
  catch (error) {
    if (generation !== treeGeneration || ownRoot !== viewRoot) return;
    tree.querySelector('.tree-error')?.remove();
    const message=element('div','menu-caption tree-error'),retry=element('button','menu-row','Retry files');
    message.append(element('p','',error.message),retry);
    retry.onclick=run(renderTree);
    tree.append(message);
  } finally { if (generation === treeGeneration) tree.removeAttribute('aria-busy'); }
}

function stopCreate() { newEntry = null; const host=$('drawer-create'); host.hidden=true;host.replaceChildren(); }

function beginCreate(directory, parent = folder, root = viewRoot) {
  if (!canWrite(root, parent)) throw Error('This folder is read-only. Choose a writable location.');
  if (!visibleResource(parent)) throw Error('Choose a visible folder before creating a file or folder.');
  closeSheet(); if (root !== viewRoot) selectViewRoot(root); else stopCreate();
  if (parent) expandFolder(parent);
  const current = newEntry = { directory,parent,root },host=$('drawer-create');
  const line=element('form','tree-create'),input=element('input');
  input.placeholder=directory?'Folder name':'Note name';input.setAttribute('aria-label',directory?'New folder name':'New note name');input.autocapitalize='off';input.autocomplete='off';input.setAttribute('autocorrect','off');input.enterKeyHint='done';
  line.append(icon(directory?'folder-plus':'file'),input);
  const confirm=element('button','icon');confirm.type='submit';confirm.setAttribute('aria-label','Create');confirm.append(icon('check'));line.append(confirm);
  host.replaceChildren(element('div','create-location',`${rootLabel(root)} / ${parent || ''}`),line);host.hidden=false;
  let committing=false;
  const commit=async()=>{
    if(committing||newEntry!==current)return;
    if(!input.value.trim()){stopCreate();return;}
    committing=true;confirm.disabled=true;
    try {
      const name=directory?input.value.trim():defaultFileName(input.value);
      if(name.includes('/'))throw Error('Use a filename, not a path.');
      await flush();
      const path=joinPath(parent,name);
      if (current.attempt?.path !== path) current.attempt = { path, id: operation() };
      const created=await request('create',{root,path,directory,text:'',operation_id:current.attempt.id});
      if(newEntry!==current||viewRoot!==root){notice(`${rootLabel(root)} / ${created.path}: ${created.pending?'saved, pending Main':'created'}`);return;}
      stopCreate();directoryCache.invalidate(root, [parent]);
      if(directory){if(!created.pending){folder=visibleCreationFolder(created.path);expandFolder(folder);treeReveal={root,path:folder};if(!visibleResource(created.path))notice('Created a hidden folder; it will not appear in the explorer.');}else notice(created.error||'Folder creation is pending Main acceptance.');await renderTree();}
      else await openFile(created.path,{root});
    }catch(error){notice(error.message);committing=false;confirm.disabled=false;input.focus();}
  };
  line.onsubmit=event=>{event.preventDefault();void commit();};
  input.onkeydown=event=>{if(event.key==='Enter'){event.preventDefault();void commit();}if(event.key==='Escape')stopCreate();};
  input.onblur=()=>{if(!input.value.trim()&&!committing&&newEntry===current)stopCreate();};
  // iOS keyboard activation must stay in the tap, not after native I/O or a frame.
  if(!$('drawer').open)$('drawer').showModal();
  input.focus({preventScroll:true});
  void flush().catch(error=>notice(error.message));
  void renderTree().catch(error=>notice(error.message));
}

function closeSheet(value = null) {
  if (!$('sheet').open) return;
  work.hide();
  $('sheet').close(); const release = sheetRelease; sheetRelease = null; release?.(value);
  if (taskReturn?.editor === editor && editor?.view) {
    const snapshot = taskReturn;
    taskReturn = null;
    if (editor.view.state.doc === snapshot.document) editor.view.dispatch({selection:snapshot.selection});
    if (snapshot.focused) editor.focus();
    else if (sheetOpener?.isConnected) sheetOpener.focus({preventScroll:true});
    editor.view.scrollDOM.scrollTop = snapshot.top;
    editor.view.scrollDOM.scrollLeft = snapshot.left;
  } else {
    taskReturn = null;
    if (sheetOpener?.isConnected) sheetOpener.focus({ preventScroll: true });
  }
}

function sheet(title) {
  closeSheet(); sheetOpener = document.activeElement;
  if ($('drawer').open) $('drawer').close();
  document.activeElement?.blur(); $('sheet-title').textContent = title; $('sheet-content').replaceChildren(); $('sheet').style.transform = '';
  $('sheet').showModal();
  $('sheet-title').focus({preventScroll:true});
  return $('sheet-content');
}

function menu(title, groups, caption) {
  const body = sheet(title);
  if (caption) body.append(element('p', 'menu-caption', caption));
  for (const items of groups.filter(group => group.length)) {
    const group = element('div', 'menu-group');
    for (const item of items) {
      const button = element('button', `menu-row${item.danger ? ' danger' : ''}`);
      button.disabled = item.disabled === true;
      button.append(icon(item.icon || 'chevron-right'), element('span', 'label', item.label));
      if (item.detail) button.append(element('small', '', item.detail));
      if (item.selected) { button.setAttribute('aria-current', 'true'); button.append(icon('check')); }
      button.onclick = run(async () => { closeSheet(); await item.run(); }); group.append(button);
    }
    body.append(group);
  }
  return body;
}

function formSheet(title, fields, { submit = 'Done', description } = {}) {
  const body = sheet(title), form = element('form');
  if (description) form.append(element('p', 'menu-caption', description));
  for (const field of fields) {
    const label = element('label', 'form-field'), input = element('input');
    input.name = field.key || field.name; input.value = field.value || ''; input.placeholder = field.placeholder || ''; input.required = field.required !== false; input.autocomplete = 'off'; input.autocapitalize = 'none'; input.setAttribute('autocorrect','off'); input.spellcheck=false; input.enterKeyHint='done'; input.setAttribute('aria-label', field.label || field.key || field.name);
    label.append(element('span', '', field.label || field.key || field.name), input); form.append(label);
  }
  const actions = element('div', 'form-actions'), cancel = element('button', '', 'Cancel'), accept = element('button', 'primary', submit);
  cancel.type = 'button'; cancel.onclick = () => closeSheet(); accept.type = 'submit'; actions.append(cancel, accept); form.append(actions); body.append(form);
  const promise = new Promise(resolve => { sheetRelease = resolve; });
  form.onsubmit = event => { event.preventDefault(); closeSheet(Object.fromEntries(new FormData(form))); };
  form.querySelector('input')?.focus(); return promise;
}

async function renameCurrent(name) {
  if (!active || active.writable === false) throw Error('This file is read-only.');
  await flush(); const from = active.path, target = joinPath(parentPath(from), name);
  const root = active.root;
  const stat = await request('stat', { root, path: from });
  await relocate(from, target, stat.revision, root);
}

async function submitPathChange(action, {root, path, target = '', expected_revision}) {
  const key = JSON.stringify([action, root, path, target, expected_revision]);
  if (!pathRequests.has(key)) {
    if (pathRequests.size >= 32) pathRequests.delete(pathRequests.keys().next().value);
    pathRequests.set(key, operation());
  }
  const operation_id = pathRequests.get(key);
  const result = await request(action, {root, path, target, expected_revision, operation_id});
  if (root !== localRoot && result.operation_id !== operation_id) throw Error('Main returned an unrelated path operation.');
  pathRequests.delete(key);
  return result;
}

async function relocate(from, target, revision, root = viewRoot) {
  if (from === target) { notice('The file is already at this path.'); return; }
  const record = active?.root === root && isWithin(active.path, from) ? active : null;
  if (record) { record.mutating = true; editor?.configure?.(record.path, false, sourceMode); }
  try {
    await flush(); const result = await submitPathChange('move', { root, path: from, target, expected_revision: revision });
    if (root !== localRoot && result.state !== 'accepted') {
      if (record) record.pathPending = true;
      if (result.state === 'placement_held') await pendingItem({...result, id:result.operation_id, kind:'rename'});
      else notice(result.error || 'The move is saved and waiting for Main’s receipt.');
      return;
    }
    const selected = tabs.root === root && isWithin(tabs.path, from);
    applyRelocation(from, target, root);
    if (selected && !record) await displayFile(tabs.path, undefined, { keepView: true });
    else if (active === record && root !== localRoot) scheduleNoteRefresh();
    await persistSession();
  } finally { if (record) record.mutating = false; if (active === record && !record.pathPending) editor?.configure?.(record.path, record.writable !== false && !readMode, sourceMode); }
}
function applyRelocation(from, target, root) {
  const boxID=rootInfo(root)?.box_id;
  tabs.relocate(from, target, root, boxID);
  if (active?.root === root && active.box_id === boxID && isWithin(active.path, from)) {
    active.path = target + active.path.slice(from.length);
    active.pathPending = false;
    editor?.configure?.(active.path, active.writable !== false && !readMode && !active.mutating, sourceMode);
    if (editor) { const record = active; editor.assetLoader = reference => asset(reference, root, record.path); }
  }
  if (viewRoot === root && isWithin(folder, from)) folder = target + folder.slice(from.length);
  if (viewRoot === root) expanded = new Set([...expanded].map(path => isWithin(path, from) ? target + path.slice(from.length) : path));
  directoryCache.invalidate(root, [parentPath(from), parentPath(target), from, target]);
  updateNavigation();
  void updateWatches().catch(error => notice(error.message));
}

async function refreshOpenMain() {
  const record = active;
  if (!record || record.root === localRoot || record.dirty || record.saving || record.mutating || record.pathPending || !editor?.replaceText) return;
  if (record.readingMain) { record.refreshAgain = true; return; }
  const { root, path, generation } = record;
  const current = () => active === record && record.path === path && !record.dirty && !record.saving && !record.mutating && record.generation === generation;
  record.readingMain = true;
  try {
    let value = await request('read', { root, path, refresh: true });
    if (!current()) return;
    if (value.candidate_id) {
      editor.configure(path, false, sourceMode);
      record.refreshing = request('applyRefresh', { root, path, candidate_id: value.candidate_id, expected_revision: value.candidate_revision });
      try { value = await record.refreshing; }
      finally {
        record.refreshing = null;
        if (current()) editor?.configure?.(path, value.writable !== false && !readMode && !record.pathPending, sourceMode);
      }
    }
    if (!current()) return;
    if (value.exists === false) {
      stopEditor();
      showFileIssue({code:'files.not_found',message:'The downloaded version remains in recovery.'},()=>{
        if(tabs.root===root&&tabs.path===path)return displayFile(path,undefined,{keepView:true});
      });
      return;
    }
    if (value.text !== record.text) { editor.replaceText(value.text); record.text = value.text; }
    record.revision = value.revision; record.source_state = value.source_state;
    if (record.writable !== (value.writable !== false)) {
      record.writable = value.writable !== false;
      editor.configure(path, record.writable && !readMode && !record.pathPending, sourceMode);
      updateNavigation();
    }
    recordStatus(record);
  } finally {
    record.readingMain = false;
    if (record.refreshAgain && active === record) {
      record.refreshAgain = false;
      scheduleNoteRefresh();
    }
  }
}

function scheduleNoteRefresh() {
  clearTimeout(noteRefreshTimer);
  noteRefreshTimer = setTimeout(() => { void refreshOpenMain().catch(error => notice(error.message)); }, 220);
}

function refreshVisibleMain() {
  if (active && active.root !== localRoot) scheduleNoteRefresh();
  if ($('drawer').open && viewRoot !== localRoot) {
    directoryCache.invalidate(viewRoot, visibleFolders());
    if (!newEntry) void renderTree().catch(error => notice(error.message));
  }
}

async function mainEvent(event) {
  if (inbox.dialog.open&&(event.type==='inbox'||event.type==='connection'&&event.state==='connected')) {
    const active=inbox.sheet?.dialog.open?inbox.sheet:inbox;
    void active.run(()=>active.refresh());
  }
  if (event.type==='inbox') return;
  if (event.type === 'tasks') { await work.refresh(false, true); return; }
  if (event.type === 'roots') {
    directoryCache.reset(); pathRequests.clear(); treeGeneration++;
    await loadRoots(); refreshVisibleMain();
    if (!tabs.path) renderEmpty();
    return;
  }
  if (event.type === 'connection') {
    if (event.reconnected) { refreshVisibleMain(); void work.refresh(false, true); }
    return;
  }
  if (event.type === 'operation' && event.state === 'accepted') {
    if (event.kind === 'rename' && event.target) {
      const selected = tabs.root === event.root && isWithin(tabs.path, event.path);
      applyRelocation(event.path, event.target, event.root);
      if (selected && !active) await displayFile(tabs.path, undefined, { keepView: true });
      await persistSession();
      if (active?.dirty) { clearTimeout(saveTimer); saveTimer = setTimeout(() => { void flush().catch(error => notice(error.message)); }, 200); }
    }
    if (event.kind === 'delete') {
      markRemovedLocation(event.root, event.path);
      await persistSession();
    }
    directoryCache.invalidate(event.root, [parentPath(event.path), event.path]);
  }
  if (event.type === 'directory') {
    const paths = event.reconnected && viewRoot === event.root && $('drawer').open ? visibleFolders() : [];
    directoryCache.invalidate(event.root, [...paths, ...(event.paths || [])]);
  }
  if (['directory','operation'].includes(event.type) && event.root === viewRoot) {
    clearTimeout(treeRefreshTimer);
    const root = viewRoot;
    treeRefreshTimer = setTimeout(() => {
      if (root === viewRoot && $('drawer').open && !newEntry) void renderTree().catch(error => notice(error.message));
    }, 220);
  }
  if (active && active.root !== localRoot) {
    const affected = event.root === active.root && (event.reconnected || event.paths?.includes(parentPath(active.path)) ||
      (event.path && isWithin(active.path, event.path)) || (event.target && isWithin(active.path, event.target)));
    if (affected || (event.type === 'sync' && ['queued','pending','held','conflict'].includes(active.source_state))) scheduleNoteRefresh();
  }
}

async function fileActions(input) {
  await flush(); const root = input?.root || tabs.root;
  const entry = await request('stat', { root, path: input?.path || tabs.path }); entry.root = root;
  const directory = entry.kind === 'directory';
  const writable = canWrite(root) && entry.writable !== false && entry.read_only !== true;
  const groups = [];
  if (directory && writable) groups.push([
    { label: 'New note', icon: 'square-pen', run: () => beginCreate(false, entry.path, root) },
    { label: 'New folder', icon: 'folder-plus', run: () => beginCreate(true, entry.path, root) }
  ]);
  if (!directory) groups.push([
    { label: 'Open in new tab', icon: 'copy-plus', run: () => openFile(entry.path, { newTab: true, root }) },
    ...(isMarkdown(entry.path) && writable ? [{ label: 'Properties', icon: 'list', run: async () => { await openFile(entry.path, { root }); if (active?.writable) editor.addProperty(); } }] : []),
    ...(isMarkdown(entry.path) ? [{ label: 'Links and backlinks', icon: 'link-2', run: () => showLinks(entry.path, root) }] : [])
  ]);
  if (writable) groups.push([
    { label: 'Rename', icon: 'pencil', run: async () => { const result = await formSheet('Rename', [{ key: 'name', label: 'Name', value: entry.name }]); if (result) await relocate(entry.path, joinPath(parentPath(entry.path), result.name), entry.revision, root); } },
    { label: 'Move to folder', icon: 'folder-input', run: () => chooseDestination(entry) },
  ]);
  const paths = [{ label: root === localRoot ? 'Copy local path' : 'Copy Main path', icon: 'copy', run: () => request('copyPath', { root, path: entry.path }) }];
  if (root !== localRoot && entry.availability === 'local') paths.push({ label: 'Copy downloaded path', icon: 'hard-drive', run: () => request('copyPath', { root, path: entry.path, local: true }) });
  if (!directory) paths.push({ label: 'Share a copy', icon: 'share', run: async () => { await flush(); await Native.share({ root, path: entry.path }); } });
  groups.push(paths);
  if (writable && root !== 'storage') groups.push([{ label: 'Remove', icon: 'trash-2', danger: true, run: () => confirmRemove(entry) }]);
  menu(entry.name, groups, `${rootLabel(root)}${writable ? '' : ' · Read-only'}`);
}

async function chooseDestination(entry, path = parentPath(entry.path)) {
  const root = entry.root || viewRoot;
  const entries = await children(path, true, root);
  const destination = moveDestination(entry, path);
  const actions = entries.filter(item => visibleResource(item.path) && item.kind === 'directory' && item.writable !== false && !item.read_only && !isWithin(item.path, entry.path)).map(item => ({ label: item.name, icon: 'folder', run: () => chooseDestination(entry, item.path) }));
  menu('Move to folder', [...(path ? [[{label: 'Parent folder', icon: 'arrow-up', run: () => chooseDestination(entry, parentPath(path))}]] : []), actions, [{label: destination.unchanged ? 'Already in this folder' : 'Move here', icon: 'folder-check', disabled: destination.unchanged, run: async () => { await flush(); await relocate(entry.path, destination.target, entry.revision, root); }}]], `${rootLabel(root)}\nFrom: ${entry.path}\nTo: ${path || '/'}`);
}

async function confirmRemove(entry) {
  menu('Remove ' + entry.name + '?', [[{ label: 'Move to recovery', icon: 'trash-2', danger: true, run: async () => {
    const root = entry.root || viewRoot;
    const record = active?.root === root && isWithin(active.path, entry.path) ? active : null;
    if (record) { record.mutating = true; editor?.configure?.(record.path, false, sourceMode); }
    try {
      await flush();
      const result = await submitPathChange('remove', { root, path: entry.path, expected_revision: entry.revision });
      if (root !== localRoot && result.state !== 'accepted') { if (record) record.pathPending = true; notice('Removal is pending Main acceptance. Editing this path waits for its receipt.'); return; }
      markRemovedLocation(root,entry.path);
      await persistSession(); notice(root === localRoot ? 'Moved to local recovery.' : 'Main accepted removal; source recovery history is retained.');
    } finally { if (record) record.mutating = false; if (active === record && !record.pathPending) editor?.configure?.(record.path, record.writable !== false && !readMode, sourceMode); }
  } }], [{ label: 'Cancel', icon: 'x', run: () => {} }]], (entry.root || viewRoot) === localRoot ? 'The file and its contents stay recoverable on this device.' : 'Main applies the source-bound removal and retains its recovery history. No permanent purge.');
}
function markRemovedLocation(root, path) {
  directoryCache.invalidate(root, [parentPath(path), path]);
  if (viewRoot === root && isWithin(folder, path)) folder = parentPath(path);
  const saved=tabs.currentResource, boxID=rootInfo(root)?.box_id;
  if(saved.root!==root||saved.box_id&&saved.box_id!==boxID||!isWithin(saved.path,path))return;
  if(active?.dirty){showSave('File removed · Local draft remains open',true);return;}
  const generation=++renderGeneration;
  stopEditor();
  showFileIssue({code:'files.not_found',message:'The removed file is retained in recovery.'},()=>{
    if(generation===renderGeneration)return displayFile(saved.path,undefined,{keepView:true});
  });
}

const openFileByPath=()=>openExactFile({currentWorkspace:()=>rootInfo(viewRoot),
  prompt:label=>formSheet('Open file by path',[{key:'path',label:'File path'}],{
    submit:'Open file',description:`${label} · Paste an exact path within this workspace.`,
  }),open:(root,path)=>openFile(path,{root})});

const work = new WorkView({
  icon:lucideIcon, icons:refreshIcons,
  openAttachment:async ref=>{
    const file=await resolveTaskAttachment(roots,operation=>request('inbox',{root:localRoot,operation}),ref);
    closeSheet();
    await openFile(file.path,{root:file.root,newTab:true,inboxRevision:file.revision});
  },
  scope:async () => {
    const {endpoint, client_id} = await request('mainStatus', {root:localRoot});
    return endpoint && client_id ? JSON.stringify([endpoint, client_id]) : '';
  },
  request:(input, scope) => request('work', {root:localRoot, scope, operation:workRequest(input)}),
  pending:async (discard, retry) => (await request('workPending', {root:localRoot, discard, retry})).items,
  openFile:async file => {
    const {root,path} = workFileLocation(file, roots);
    closeSheet();
    await openFile(path, {root, newTab:true});
  }
});

let taskReturn;
function showTasks() {
  const view = editor?.view;
  const focus = view?.hasFocus;
  const body = sheet('Tasks');
  if (view) taskReturn = {editor, focused:focus, document:view.state.doc, selection:view.state.selection,
    top:view.scrollDOM.scrollTop, left:view.scrollDOM.scrollLeft};
  void flush().catch(error => notice(error.message));
  return work.mount(body);
}
const inbox = new InboxView({
  mobile:true,icon,
  request:operation=>request('inbox', {root:localRoot, operation}),
  roots:()=>roots.filter(root=>root.box_id&&root.available!==false&&
    (root.ref==='box'||root.ref.startsWith('box:'))&&
    (!root.path||root.path==='Documents/Inbox'||'Documents/Inbox'.startsWith(root.path+'/'))),
  selected:()=>viewRoot,
  pick:(kind,taskSheet)=>Native.pick({inbox:true,root:'inbox',kind,taskSheet}),
  external:url=>request('openInboxLink',{root:localRoot,url}),
  openFile:file=>openFile(file.path,{root:file.root,newTab:true,inboxRevision:file.revision}),
  openTask:async id=>{await showTasks(); if (work.view?.isConnected) await work.showTask(id);},
  preview:async file=>{
    const value = await request('asset',{root:file.root,path:file.path,inbox_revision:file.revision});
    return Capacitor.convertFileSrc(value.url);
  }
});
$('inbox').onclick = () => inbox.open();
window.addEventListener('online',()=>{ void request('sync',{root:localRoot}).catch(()=>{}); });

function generalMenu() {
  menu('Menu', [
    [{ label: 'Switch workspace', icon: 'boxes', detail: rootLabel(viewRoot), run: chooseRoot }],
    [{ label: 'Search files', icon: 'search', run: () => openSearch('files') }, { label: 'Search contents', icon: 'text-search', run: () => openSearch('contents') }, { label: 'Commands', icon: 'command', run: () => openSearch('commands') }],
    rootInfo(viewRoot)&&rootInfo(viewRoot).available!==false?[{label:'Open file by path',icon:'file',run:openFileByPath}]:[],
    [{ label: 'New note', icon: 'plus', run: () => beginCreate(false) }, { label: 'Settings', icon: 'settings', run: showSettings }]
  ]);
}

function showTabs() {
  const body = sheet('Tabs'), group = element('div', 'menu-group');
  for (const tab of tabs.items) {
    const row = element('div', 'tabs-row' + (tab.id === tabs.active ? ' active' : ''));
    const ref = tab.history[tab.position];
    const open = element('button', 'menu-row'), label = element('span', 'label', filename(ref?.path || '') || 'New tab'); label.append(element('span', 'result-path', rootLabel(ref?.root || tab.root))); open.append(icon('file-text'), label);
    open.onclick = run(async () => { const intent=++navigationIntent;await flush();if(intent!==navigationIntent)return;tabs.active = tab.id; closeSheet(); await displayFile(tabs.path); });
    const close = element('button', 'icon'); close.setAttribute('aria-label', 'Close ' + (filename(ref?.path || '') || 'new tab')); close.append(icon('x'));
    close.onclick = run(async () => { const intent=++navigationIntent;await flush();if(intent!==navigationIntent)return;const wasActive = tabs.active === tab.id; tabs.close(tab.id); if (wasActive) await displayFile(tabs.path); else await persistSession(); showTabs(); });
    row.append(open, close); group.append(row);
  }
  body.append(group); const add = element('button', 'menu-row'); add.append(icon('plus'), element('span', '', 'New tab')); add.onclick = run(async () => { const intent=++navigationIntent;await flush();if(intent!==navigationIntent)return;tabs.new('', viewRoot); closeSheet(); await displayFile(''); }); body.append(add);
}

async function showStatus() {
  const state = await request('status', { root: localRoot }), main = await request('mainStatus', { root: localRoot });
  const pending=(main.pending||[]).map(item=>({label:`${rootLabel(item.root)} / ${item.path}`,detail:item.state.replaceAll('_',' '),icon:['held','conflict','placement_held'].includes(item.state)?'triangle-alert':'clock',run:()=>pendingItem(item)}));
  const held=state.held.map(item=>({label:item.path,icon:'triangle-alert',run:()=>notice('A saved local operation needs review. Its payload remains in the journal.')}));
  menu('Workspace status', [[
    {label:'Main connection',icon:'server',detail:mainConnectionLabel(main),run:connectionInfo},
    ...(main.task_pending ? [{label:'Pending task changes',detail:String(main.task_pending),icon:'list-checks',run:showTasks}] : []),
    ...(main.connectedConfigured&&!main.offline&&(pending.length||main.task_pending)?[{label:'Sync saved changes',icon:'refresh-cw',run:async()=>{await flush();await request('sync',{root:localRoot});await showStatus();}}]:[]),
    {label:'Local recovery',icon:'archive-restore',detail:String(state.recoveries.length),run:showRecovery},
  ],pending,held],main.last_error||(!pending.length&&!held.length&&!main.task_pending?'No saved changes awaiting review or sync.':main.offline?'Work offline is on. Saved changes stay on this iPhone.':undefined));
}

async function connectMain() {
  await flush();
  const result = await Native.connect();
  if (result?.cancelled) return;
  if (!result?.client?.client_id) throw Error('Could not confirm the Main connection.');
  needsPairing = false;
  if (!tabs.path) renderEmpty();
  try { await loadRoots(); }
  catch { throw Error('Connection saved. Check WireGuard and reopen Loom to refresh your workspaces.'); }
  await chooseRoot();
}

async function connectionInfo() {
  const state = await request('mainStatus', { root: localRoot });
  const actions = state.connectedConfigured ? [
    ...(!state.offline&&(state.pending?.length||state.task_pending)?[{ label: 'Sync now', icon: 'refresh-cw', run: async () => { await flush(); await request('sync', { root: localRoot }); await connectionInfo(); } }]:[]),
    { label: state.offline ? 'Reconnect to Main' : 'Work offline', icon: state.offline ? 'cloud' : 'cloud-off', run: async () => { await flush(); await request('workOffline', { root: localRoot, offline: !state.offline }); await connectionInfo(); } },
    { label: 'Pending edits and imports', icon: 'clock', detail: String(state.pending?.length || 0), run: showStatus },
  ] : [{ label: 'Connect using a Main invitation', icon: 'link', run: connectMain }];
  const status=[state.endpoint,mainConnectionLabel(state)].filter(Boolean).join(' · ');
  menu('Main connection',[actions],state.connectedConfigured?`${status}${state.last_error?'\n'+state.last_error:''}`:'Choose an operator-issued connection file.');
}

async function loadRoots() {
  const result = await request('roots', { root: localRoot });
  mainDraftScope = result.draft_scope || '';
  const previousBase=rootInfo(viewRoot)?.path;
  roots = [{ ref: localRoot, label: 'On this iPhone', writable: true }, ...(result.roots || [])];
  const unpaired = result.connectedConfigured === false;
  if (needsPairing !== unpaired) {
    needsPairing = unpaired;
    if (!tabs.path) renderEmpty();
  }
  if(previousBase!==rootInfo(viewRoot)?.path) {
    selectViewRoot(viewRoot);
    if($('drawer').open)await renderTree();
  }
  renderWorkspaceChoice();
  updateCreateButtons();
}

async function chooseRoot() {
  await flush();
  menu('Workspaces', [roots.map(root => ({ ...workspaceChoice(root), disabled:root.available===false, selected: root.ref === viewRoot, run: async () => { selectViewRoot(root.ref); await showDrawer(); await persistSession(); } })), [{ label: 'Main connection', icon: 'server', run: connectionInfo }]]);
}

function renderWorkspaceChoice() {
  const choice = workspaceChoice(rootInfo(viewRoot) || {ref:viewRoot,label:rootLabel(viewRoot),available:false});
  const labels = element('span', 'workspace-label');
  labels.append(element('span', '', choice.label), element('small', '', choice.detail));
  $('root-menu').replaceChildren(icon(choice.icon), labels, icon('chevrons-up-down'));
  $('root-menu').setAttribute('aria-label', `Switch workspace: ${choice.label}, ${choice.detail}`);
}

async function pendingItem(item) {
  if (item.state === 'placement_held') {
    menu(item.target || item.path, [[
      {label:'Share retained copy', icon:'share', run:() => Native.share({root:item.root,pending_id:item.id})},
      ...(item.target ? [{label:'Show destination folder', icon:'folder', run:() => revealLocation(parentPath(item.target),item.root,true)}] : []),
    ]], item.error || 'Main accepted the change. Local placement needs review.');
    return;
  }
  const actions = item.directory === '1' ? [{ label: 'Show parent folder', icon: 'folder', run: () => revealLocation(parentPath(item.path),item.root,true) }] : item.kind === 'upload' ? [] : [{ label: 'Open saved note', icon: 'file-text', run: () => openFile(item.path, { root: item.root }) }];
  if (['held', 'conflict'].includes(item.state) && isEditableText(item.path) && ['edit', 'create'].includes(item.kind)) actions.push({ label: 'Review both versions', icon: 'git-compare', run: () => reviewConflict(item) });
  if (item.kind === 'upload') actions.push({label:'Share staged copy',icon:'share',run:()=>Native.share({root:item.root,pending_id:item.id})});
  if (item.can_retry === '1') actions.push({ label: 'Retry saved request', icon: 'refresh-cw', run: async () => { await request('retry', { root: item.root, id: item.id }); await showStatus(); } });
  menu(item.path, [actions], `${rootLabel(item.root)} / ${item.path}${item.target ? '\nTo: ' + item.target : ''}\n\n${item.error || `Saved on device · ${item.state}. Its original request and payload remain retained.`}`);
}

async function reviewConflict(item) {
  await flush();
  const value = await request('review', { root: item.root, path: item.path });
  const body = menu('Review saved edit', [[
    { label: 'Keep the device version on Main', icon: 'upload', run: async () => { await request('resolve', { root: item.root, path: item.path, base_id: value.base_id, local_revision: value.local_revision, keep_local: true }); await openFile(item.path, { root: item.root }); } },
    { label: 'Use Main’s version', icon: 'download', run: async () => { await request('resolve', { root: item.root, path: item.path, base_id: value.base_id, local_revision: value.local_revision, keep_local: false }); await openFile(item.path, { root: item.root }); } },
  ]], 'Both originals and the saved-operation history remain retained. A changed Main base requires a new review.');
  for (const [label, text] of [['On this iPhone', value.local_text], ['On Main', value.remote_text]]) { const section = element('section', 'version-preview'); section.append(element('h3', '', label), element('pre', '', text)); body.append(section); }
}

async function showRecovery() {
  const state = await request('status', { root: localRoot });
  const main = await request('mainStatus', {root:localRoot});
  const rejected = (main.refused_edits || []).map(item => ({label:item.path, icon:'file-text', detail:'Earlier refused edit', run:async () => {
    const saved = await request('refusedEdit', {root:item.root, id:item.id});
    sheet(item.path).append(element('pre', 'version-preview', saved.text));
  }}));
  const drafts = [];
  try {
    for (const key of Object.keys(localStorage)) {
      if (!key.startsWith(editDraftPrefix)) continue;
      const [scope,root,path,boxID] = JSON.parse(key.slice(editDraftPrefix.length));
      const owner = editDraftKey(root,path,boxID);
      if (!owner || !scope || JSON.parse(owner.slice(editDraftPrefix.length))[0] !== scope ||
          root !== localRoot && boxID !== (rootInfo(root)?.box_id || '')) continue;
      drafts.push({label:path, icon:'file-text', detail:'Saved draft', run:() => {
        const draft = JSON.parse(localStorage.getItem(key) || '{}');
        sheet(path).append(element('pre', 'version-preview', draft.text || ''));
      }});
    }
  } catch { /* Native recovery stays available if renderer draft storage is unavailable. */ }
  menu('Local recovery', [state.recoveries.map(item => ({ label: item.path, icon: 'archive-restore', run: async () => { await request('restore', { root: localRoot, recovery_id: item.id }); directoryCache.invalidate(localRoot, [parentPath(item.path)]); notice('Restored to ' + item.path); selectViewRoot(localRoot); await showDrawer(); } })), drafts, rejected], state.recoveries.length || drafts.length || rejected.length ? undefined : 'No saved versions to recover from this device.');
}

function showSettings() {
  menu('Settings', [[
    {label:'Appearance', icon:'palette', detail:mobileThemes.find(theme => theme.id === appearance.theme).name, run:showAppearance},
    {label:'Editor', icon:'text-cursor-input', detail:`${appearance.fontSize} pt`, run:showEditorSettings},
    {label:'Files', icon:'folder', run:showFileSettings},
  ], [{label:'Main connection', icon:'server', run:connectionInfo}]]);
}
function settingsPanel(title) {
  const body = sheet(title), back = element('button','settings-back');
  back.append(icon('chevron-left'),element('span','','Settings')); back.onclick = showSettings;
  body.append(back); return body;
}
async function updateAppearance(patch) {
  appearance = applyMobileAppearance({...appearance,...patch}, document);
  editor?.setPreferences?.(appearance);
  updateFilterButton();
  if ($('drawer').open) await renderTree();
  await persistSession();
}
function updateFilterButton() {
  const mode = explorerVisibilityMode(appearance.visibility), button = $('drawer-filter');
  button.replaceChildren(icon(mode.icon)); button.dataset.active = String(mode.id !== 'off');
  button.setAttribute('aria-label', `Files filter: ${mode.name}. Next: ${nextExplorerVisibility(mode.id).name}`);
}
function showAppearance() {
  const body = settingsPanel('Appearance'), choices = element('div','theme-options');
  choices.setAttribute('role','radiogroup'); choices.setAttribute('aria-label','Theme');
  for (const theme of mobileThemes) {
    if (theme.id === 'vira' && !vira?.pack) continue;
    const button = element('button','theme-option'); button.setAttribute('role','radio'); button.setAttribute('aria-checked', String(theme.id === appearance.theme));
    const swatch = element('span','theme-swatch'); swatch.dataset.previewTheme = theme.id;
    for (const part of ['page','chrome','accent']) swatch.append(element('span',part));
    const label = element('span','label',theme.name);
    if (theme.id === 'vira') {
      const {family,highContrast,customAccent,accent} = vira.prefs;
      label.append(element('span','theme-detail',[family,highContrast && 'High contrast',customAccent || accent].filter(Boolean).join(' · ')));
    }
    button.append(swatch,label);
    if (theme.id === appearance.theme) button.append(icon('check'));
    button.onclick = run(async () => { await updateAppearance({theme:theme.id}); showAppearance(); }); choices.append(button);
  }
  body.append(choices);
  if (!vira?.pack) {
    const button = element('button','theme-option theme-import');
    const label = element('span','label','VIRA');
    label.append(element('span','theme-detail','Import private VIRA pack'));
    button.append(icon('palette'),label,icon('download'));
    button.onclick = run(importAppearance); body.append(button);
  } else {
    const actions = element('div','menu-group');
    for (const [label,symbol,action] of [['Customise VIRA','palette',showViraSettings],['Replace private pack','download',importAppearance]]) {
      const button = element('button','menu-row'); button.append(icon(symbol),element('span','label',label)); button.onclick = run(action); actions.append(button);
    }
    body.append(actions);
  }
  if (vira?.error) body.append(element('p','menu-caption',vira.error));
}
async function importAppearance() {
  await flush(); closeSheet();
  const result = await Native.appearance({action:'import'});
  if (!result.cancelled) { acceptPrivatePack(result); await updateAppearance({theme:'vira'}); }
  showAppearance();
}
function acceptPrivatePack(result) {
  privatePack = result;
  if (result.preferences) { appearance.vira = viraPreferences(result.preferences); vira.prefs = appearance.vira; }
  vira.accept(result);
}
function showViraSettings() {
  if (!vira?.pack) { showAppearance(); return; }
  const body = settingsPanel('VIRA'), p = vira.prefs;
  body.querySelector('.settings-back').onclick = showAppearance; body.querySelector('.settings-back span').textContent = 'Appearance';
  const update = patch => { vira.update(patch); if (vira.saveFailed) notice('Appearance changed for this session only.'); };
  const group = title => { body.append(element('h3','settings-group-title',title)); const node = element('div','menu-group'); body.append(node); return node; };
  const choose = (parent,key,label,items,disabled=false) => {
    const button = element('button','menu-row'); button.disabled=disabled;
    const values=items.map(item => typeof item === 'string' ? {id:item,label:item} : item);
    const shown = disabled && key === 'iconFamily' ? p.family : disabled && key === 'uiStyle' ? (p.outlinedFolders ? 'outline' : 'solid') : p[key];
    button.append(element('span','label',label),element('small','',values.find(item=>item.id===shown)?.label || shown),icon('chevron-right'));
    button.onclick = () => {
      const content=settingsPanel(label); content.querySelector('.settings-back').onclick=showViraSettings; content.querySelector('.settings-back span').textContent='VIRA';
      const choices=element('div','menu-group'); choices.setAttribute('role','radiogroup'); choices.setAttribute('aria-label',label);
      for (const item of values) { const row=element('button','menu-row'); row.setAttribute('role','radio'); row.setAttribute('aria-checked',String(item.id===p[key])); row.append(element('span','label',item.label)); if(item.id===p[key]) row.append(icon('check')); row.onclick=()=>{update({[key]:item.id});showViraSettings();}; choices.append(row); }
      content.append(choices);
    }; parent.append(button);
  };
  const toggle = (parent,key,label,redraw=false) => {
    const row=element('label','setting-row'), input=element('input','setting-switch'); input.type='checkbox'; input.checked=p[key];
    input.onchange=()=>{update({[key]:input.checked});if(redraw)showViraSettings();}; row.append(element('span','',label),input); parent.append(row);
  };
  const families=[...new Set(vira.pack.variants.map(variant=>variant.family))], colours=group('Colours');
  choose(colours,'family','Colour family',families); toggle(colours,'highContrast','High contrast');
  const swatches=element('div','mobile-swatches'); swatches.setAttribute('role','group');swatches.setAttribute('aria-label','Accent colour');
  let custom;
  for(const [name,color] of Object.entries(accents)) { const button=element('button','accent-swatch');button.style.setProperty('--swatch',color);button.setAttribute('aria-label',name);button.setAttribute('aria-pressed',String(p.accent===name&&!p.customAccent));button.onclick=()=>{update({accent:name,customAccent:''});custom.value='';for(const candidate of swatches.children)candidate.setAttribute('aria-pressed',String(candidate===button));};swatches.append(button); }
  colours.append(swatches);
  const customRow=element('label','setting-row');custom=element('input','custom-accent');custom.type='text';custom.inputMode='text';custom.maxLength=7;custom.placeholder='#RRGGBB';custom.value=p.customAccent;custom.autocomplete='off';custom.spellcheck=false;
  custom.onchange=()=>{const value=custom.value.trim();if(value&&!/^#[\da-f]{6}$/i.test(value)){custom.setAttribute('aria-invalid','true');notice('Use a six-digit hex colour.');return;}custom.removeAttribute('aria-invalid');update({customAccent:value});for(const button of swatches.children)button.setAttribute('aria-pressed',String(!value&&button.getAttribute('aria-label')===vira.prefs.accent));};
  custom.onkeydown=event=>{if(event.key==='Enter'){event.preventDefault();custom.blur();}};customRow.append(element('span','','Custom accent'),custom);colours.append(customRow);
  choose(colours,'intensity','Accent intensity',[{id:'soft',label:'Soft'},{id:'normal',label:'Normal'},{id:'vivid',label:'Vivid'}]);
  const icons=group('Icons');toggle(icons,'followFamily','File icons follow theme',true);choose(icons,'iconFamily','File icon family',families,p.followFamily);
  toggle(icons,'outlinedFolders','Outlined folders',true);toggle(icons,'folderAccent','Tint expanded folders');toggle(icons,'followStyle','UI icons follow folder style',true);choose(icons,'uiStyle','UI icon style',[{id:'solid',label:'Solid'},{id:'outline',label:'Outline'}],p.followStyle);
  const chrome=group('Interface');toggle(chrome,'borders','Panel borders');toggle(chrome,'shadows','Popup shadows');toggle(chrome,'hideArrows','Hide explorer arrows');
  toggle(chrome,'contrastedTabs','Contrasted active tab');toggle(chrome,'topTabIndicator','Active tab indicator');
  const code=group('Editor');toggle(code,'syntax','Use VIRA code colours');toggle(code,'disableItalics','Disable syntax italics');toggle(code,'solidLine','Solid active line');
  const reset=element('button','menu-row');reset.append(icon('rotate-ccw'),element('span','label','Reset VIRA customisation'));reset.onclick=()=>{vira.reset();showViraSettings();};body.append(reset);
}
function settingStepper(body, label, value, min, max, step, update, format = String) {
  const row = element('div','setting-row'), controls = element('div','setting-stepper'), output = element('output','',format(value));
  const down = element('button','icon'), up = element('button','icon');
  for (const [button, symbol, delta] of [[down,'minus',-step],[up,'plus',step]]) {
    button.setAttribute('aria-label', `${delta < 0 ? 'Decrease' : 'Increase'} ${label.toLowerCase()}`); button.append(icon(symbol));
    button.disabled = delta < 0 ? value <= min : value >= max;
    button.onclick = run(async () => { await update(Math.round((value + delta)*100)/100); showEditorSettings(); });
  }
  controls.append(down,output,up); row.append(element('span','',label),controls); body.append(row);
}
function showEditorSettings() {
  const body = settingsPanel('Editor');
  settingStepper(body,'Text size',appearance.fontSize,14,24,1,value => updateAppearance({fontSize:value}),value => `${value} pt`);
  settingStepper(body,'Line spacing',appearance.lineHeight,1.4,2,.1,value => updateAppearance({lineHeight:value}),value => value.toFixed(1));
  const row = element('label','setting-row'), input = element('input','setting-switch'); input.type = 'checkbox'; input.checked = appearance.propertiesCollapsed;
  input.onchange = run(() => updateAppearance({propertiesCollapsed:input.checked}));
  row.append(element('span','','Collapse properties'),input); body.append(row);
}
function showFileSettings() {
  const body = settingsPanel('Files'), group = element('div','menu-group'); group.setAttribute('role','radiogroup'); group.setAttribute('aria-label','Files filter');
  for (const mode of explorerVisibilityModes) {
    const button = element('button','menu-row'); button.setAttribute('role','radio'); button.setAttribute('aria-checked',String(mode.id === appearance.visibility));
    button.append(icon(mode.icon),element('span','label',mode.id === 'off' ? 'All files' : mode.name));
    if (mode.id === appearance.visibility) button.append(icon('check'));
    button.onclick = run(async () => { await updateAppearance({visibility:mode.id}); showFileSettings(); }); group.append(button);
  }
  body.append(group);
}

function openSearch(mode = 'files', initial = '', root = viewRoot, scope) {
  const body = sheet(mode === 'commands' ? 'Commands' : 'Search');
  const modes = element('div', 'search-modes'), input = element('input', 'search-input'), results = element('div');
  const contentLabel = root === localRoot ? 'Local draft text' : 'Downloaded text only';
  input.placeholder = mode === 'contents' ? 'Search contents' : mode === 'commands' ? 'Run a command' : 'Find a file';
  input.setAttribute('aria-label', input.placeholder);
  input.autocomplete='off'; input.autocapitalize='none'; input.setAttribute('autocorrect','off'); input.spellcheck=false; input.value=initial;
  for (const [key,label] of [['files','Files'],['contents','Contents'],['commands','Commands']]) {
    const button = element('button', key===mode ? 'selected' : '', label);
    button.setAttribute('aria-pressed',String(key===mode));
    button.onclick = () => openSearch(key,input.value,root,scope);
    modes.append(button);
  }
  if (mode!=='commands' && root===viewRoot && folder && folder!==rootInfo(root)?.path) {
    const button=element('button',scope?'selected':'',scope?'Search whole workspace':'Search this folder');
    button.onclick=()=>openSearch(mode,input.value,root,scope?undefined:folder);
    modes.append(button);
  }
  const caption=[rootLabel(root),scope,mode==='contents'?contentLabel:''].filter(Boolean).join(' · ');
  const footer=element('div');
  body.append(modes,input,element('p','menu-caption',caption),results,footer);
  const binding=()=>{
    const owner=rootInfo(root);
    return JSON.stringify([viewRoot,owner?.available,owner?.box_id,owner?.box_key,owner?.source_path,owner?.path]);
  };
  const openedBinding=binding();
  let pending, more, selected=0;
  const rows=[];
  const seen=new Set();
  const active=()=>$('sheet').open&&input.isConnected&&binding()===openedBinding;
  const reset=()=>{
    if(pending&&root!==localRoot)request('cancelSearch',{root,search_id:pending}).catch(()=>{});
    pending=null;more=null;selected=0;rows.length=0;seen.clear();results.replaceChildren();footer.replaceChildren();
  };
  const select=index=>{
    const options=more?[...rows,more]:rows;
    if(!options[index]||options[index].disabled)return;
    options[selected]?.removeAttribute('aria-current');
    selected=index;
    options[index].setAttribute('aria-current','true');
    options[index].scrollIntoView({block:'nearest'});
  };
  async function load(query,current,cursor='') {
    if (!current() || pending) return;
    if (mode==='commands') {
      const commands = [
        ...(canWrite(root)?[{name:'New note',icon:'square-pen',run:()=>beginCreate(false,undefined,root)},{name:'New folder',icon:'folder-plus',run:()=>beginCreate(true,undefined,root)}]:[]),
        ...(root===viewRoot&&rootInfo(root)&&rootInfo(root).available!==false?[{name:'Open file by path',icon:'file',run:openFileByPath}]:[]),
        {name:'Open files',icon:'folder',run:showDrawer}, {name:'Search files',icon:'search',run:()=>openSearch('files')}, {name:'Search contents',icon:'text-search',run:()=>openSearch('contents')},
        {name:'Files and pending changes',icon:'hard-drive',run:showStatus},
        {name:'Settings',icon:'settings',run:showSettings}, {name:'Local recovery',icon:'archive-restore',run:showRecovery}
      ];
      for(const command of commands.filter(item=>item.name.toLowerCase().includes(query.toLowerCase()))){
        const row=element('button','menu-row');row.append(icon(command.icon),element('span','',command.name));
        row.onclick=run(async()=>{if(current()){closeSheet();await command.run();}});rows.push(row);results.append(row);
      }
      return;
    }
    if(!query)return;
    if(root!==localRoot&&query.length<2){footer.append(element('p','menu-caption','Type at least two characters.'));return;}
    const searchID=operation();
    pending=searchID;
    const retry=more;
    if(retry)retry.disabled=true;
    const status=element('p','menu-caption','Searching…');footer.replaceChildren(status);
    more=null;
    const addAction=(label,action)=>{
      more=element('button','menu-row',label);more.onclick=()=>{if(current()&&!pending)void action();};footer.append(more);
    };
    try {
      const value=await request('search',{root,path:scope,query,cursor,contents:mode==='contents',search_id:searchID});
      if(!current())return;
      status.remove();
      for(const entry of value.items){
        if(!visibleResource(entry.path)||seen.has(entry.path))continue;
        seen.add(entry.path);
        const row=element('button','menu-row'),label=element('span','label',entry.name);
        label.append(element('span','result-path',entry.path));row.append(icon('file-text'),label);
        row.onclick=run(()=>{if(current())return openFile(entry.path,{root});});rows.push(row);results.append(row);
      }
      if(value.next_cursor){
        if(!rows.length)footer.append(element('p','menu-caption','No matches so far. More folders remain.'));
        addAction('Continue filename search',()=>load(query,current,value.next_cursor));
      }else if(!value.complete){
        const partial=value.notice||(mode==='contents'?`${contentLabel}.`:'Limited coverage. Try a narrower query or folder.');
        footer.append(element('p','menu-caption',`${rows.length?'':'No matches in this coverage. '}${partial}`));
      }else if(!rows.length){
        footer.append(element('p','menu-caption','No matches in this workspace scope.'));
      }
    }catch(error){
      if(!current())return;
      status.remove();
      if(cursor&&error.code==='files.cursor_invalid'){
        footer.append(element('p','menu-caption','Folders changed during search. Restart to search the current files.'));
        addAction('Restart filename search',()=>{reset();return load(query,current);});
      }else{
        footer.append(element('p','form-error',error.message));
        if(cursor)addAction('Retry this page',()=>load(query,current,cursor));
      }
    }finally{if(pending===searchID)pending=null;}
  }
  const controls=bindSearchInput(input,{
    delay:root===localRoot?180:350,active,reset,load,
    pick:()=>{const row=rows[selected]||(selected===rows.length?more:null);row?.click();},
    move:step=>select(Math.max(0,selected+step))
  });
  const dismiss=event=>{event.preventDefault();closeSheet();};
  $('sheet').addEventListener('cancel',dismiss);
  sheetRelease=()=>{
    $('sheet').removeEventListener('cancel',dismiss);
    controls.stop();
  };
  input.focus({preventScroll:true});controls.start();
}

async function localNotes(root = viewRoot, {includeHidden = false} = {}) {
  if (root !== localRoot) return (await request('cachedFiles', { root })).entries.filter(entry => includeHidden || visibleResource(entry.path));
  const output = [], pending = [''];
  while (pending.length && output.length < 1000) {
    const path = pending.shift();
    for (const entry of await children(path, false, root)) { if (!includeHidden && !visibleResource(entry.path)) continue; if (entry.kind === 'directory') pending.push(entry.path); else output.push(entry); }
    if (pending.length > 256) break;
  }
  return output;
}

async function follow(reference, intent = {}) {
  const root = active?.root || tabs.root, from = active?.path || tabs.path;
  let resolved;
  try { resolved = resolveLocalLink(reference, from, await localNotes(root, {includeHidden:true})); }
  catch (error) {
    if (root === localRoot) throw error;
    resolved = await remoteLink(reference, root, from);
  }
  await openFile(resolved.path, { root, newTab: intent.newTab === true, heading: resolved.heading });
}

async function remoteLink(reference, root, from) {
  const clean = decodeURIComponent(reference.trim().replace(/^!?\[\[|\]\]$/g, '').split('|')[0]);
  const [target, heading] = clean.split('#');
  if (!target) return { path: from, heading };
  if (/^[a-z][a-z\d+.-]*:/i.test(target)) throw Error('External links must be opened explicitly.');
  const candidates = new Set();
  for (const parent of [parentPath(from), '']) {
    try { const path = referencePath(target, parent); candidates.add(path); if (!filename(path).includes('.')) candidates.add(path + '.md'); } catch { /* An invalid root-relative alternative does not invalidate the safe relative link. */ }
  }
  for (const path of candidates) {
    try { const value = await request('stat', { root, path }); if (value.kind === 'file') return { path, heading }; } catch { /* Try the next exact path before filename discovery. */ }
  }
  const found = await request('search', { root, query: filename(target).replace(/\.md$/i, ''), contents: false });
  return resolveLocalLink(reference, from, found.items);
}

async function suggest({ kind, query, attachment }, root = active?.root || viewRoot) {
  let entries = await localNotes(root); const needle = query.toLowerCase();
  if (kind === 'property') return { origin: 'device', items: ['tags', 'aliases', 'title', 'type', 'status', 'related'].filter(name => name.includes(needle)).map(name => ({ name })) };
  if (kind === 'tag') {
    const tags = new Set();
    for (const entry of entries.filter(item => isMarkdown(item.path)).slice(0, 100)) { const text = entry.path === active?.path && active?.root === root ? active.text : entry.text ?? (await request('read', { root, path: entry.path })).text; for (const match of text.matchAll(/(?:^|\s)#([\p{L}\p{N}_/-]+)/gu)) tags.add(match[1]); const metadata = frontmatter(text); for (const field of metadata.fields || []) if (field.key === 'tags') for (const tag of Array.isArray(field.value) ? field.value : [field.value]) tags.add(String(tag)); }
    return { origin: 'device', items: [...tags].filter(name => name.toLowerCase().includes(needle)).slice(0, 30).map(name => ({ name })) };
  }
  if (root !== localRoot && query.length >= 2) entries = (await request('search', { root, query, contents: false })).items;
  return { origin: 'device', items: entries.filter(entry => visibleResource(entry.path) && (attachment || isMarkdown(entry.path)) && entry.path.toLowerCase().includes(needle)).slice(0, 30).map(entry => ({ name: entry.name.replace(/\.md$/i, ''), path: entry.path })) };
}

async function asset(reference, root = active?.root || tabs.root, from = active?.path || tabs.path) {
  const clean = reference.replace(/^!?\[\[|\]\]$/g, '').split('|')[0].split('#')[0];
  let resolved;
  try { resolved = resolveLocalLink(clean, from, await localNotes(root, {includeHidden:true})); }
  catch (error) { if (root === localRoot) throw error; resolved = await remoteLink(clean, root, from); }
  const value = await request('asset', { root, path: resolved.path });
  return { ...value, url: Capacitor.convertFileSrc(value.url), kind: /\.pdf$/i.test(resolved.path) ? 'pdf' : /\.(png|jpe?g|gif|webp|heic|avif)$/i.test(resolved.path) ? 'image' : 'file' };
}

async function importAttachments() {
  if (active?.root === 'storage') { notice('Choose a Box to import an attachment.'); return []; }
  if (!active) return [];
  const owner = active.path, root = active.root, folder = parentPath(owner), body = sheet('Attach a file'), group = element('div', 'menu-group');
  for (const [kind, symbol, label] of [['photos', 'image', 'Photo library'], ['files', 'folder-open', 'Files']]) {
    const button = element('button', 'menu-row'); button.append(icon(symbol), element('span', '', label)); button.onclick = () => closeSheet(kind); group.append(button);
  }
  body.append(group);
  const kind = await new Promise(resolve => { sheetRelease = resolve; });
  if (!kind) return [];
  const result = await Native.pick({ root, folder, kind });
  directoryCache.invalidate(root, [folder]);
  if (result.errors?.length) notice(result.errors.join('\n'));
  return result.items.map(entry => ({ insert: `![[${entry.name}]]` }));
}

async function showLinks(path, root = tabs.root) {
  const files = (await localNotes(root)).filter(entry => isMarkdown(entry.path));
  const backlinks = [], links = [];
  for (const entry of files.slice(0, 250)) {
    const text = entry.path === active?.path && active?.root === root ? active.text : entry.text ?? (await request('read', { root, path: entry.path })).text;
    for (const match of text.matchAll(/(?<!!)\[\[([^\]\n]+)\]\]/g)) {
      try { const target = resolveLocalLink(match[1], entry.path, files); if (entry.path === path) links.push(target.path); if (target.path === path && entry.path !== path) backlinks.push(entry.path); } catch { /* Unresolved links are not proof of an absent Main note. */ }
    }
  }
  const actions = values => [...new Set(values)].map(target => ({ label: filename(target), icon: 'file-text', run: () => openFile(target, { root }) }));
  menu('Links and backlinks', [actions(links), actions(backlinks)], `${new Set(links).size} outgoing · ${new Set(backlinks).size} backlinks · Downloaded notes${files.length > 250 ? ' · Partial local view' : ''}`);
}

function insert(text) { if (!editor?.view || readMode) return; const selection = editor.view.state.selection.main; editor.view.dispatch({ changes: { from: selection.from, to: selection.to, insert: text }, selection: { anchor: selection.from + text.length }, userEvent: 'input' }); editor.focus(); }

function keyboard(height, available) {
  document.documentElement.style.setProperty('--keyboard-height', `${height}px`);
  document.body.classList.toggle('keyboard-open', height > 0);
  $('editing-tools').hidden = height <= 0 || !$('document').contains(document.activeElement);
  $('navigation').hidden = height > 0;
  if (available) document.documentElement.style.setProperty('--viewport-height', `${available}px`);
  editor?.view?.requestMeasure();
  requestAnimationFrame(() => { if (document.activeElement?.closest('.tree-create, .form-field')) document.activeElement.scrollIntoView({ block: 'nearest' }); });
}

for (const [id, symbol] of [['inbox','inbox'], ['files', 'panel-left'], ['file-menu', 'ellipsis'], ['back', 'chevron-left'], ['forward', 'chevron-right'], ['search', 'search'], ['tasks', 'list-checks'], ['workspace-status','circle-dot'], ['general-menu', 'menu'], ['drawer-close', 'x'], ['drawer-new', 'square-pen'], ['drawer-folder', 'folder-plus'], ['collapse', 'fold-vertical'], ['drawer-settings', 'settings'], ['sheet-close', 'x']]) labelButton(id, symbol);
updateFilterButton();
$('drawer-filter').onclick = run(() => updateAppearance({visibility:nextExplorerVisibility(appearance.visibility).id}));
for (const [action, symbol] of [['undo', 'undo-2'], ['redo', 'redo-2'], ['link', 'link'], ['attachment', 'paperclip'], ['list', 'list'], ['task', 'list-todo'], ['dismiss', 'keyboard-off']]) document.querySelector(`[data-edit="${action}"]`).append(icon(symbol));
$('files').onclick = run(showDrawer); $('drawer-close').onclick = () => $('drawer').close();
$('drawer').addEventListener('close', () => { void updateWatches().catch(error => notice(error.message)); });
$('root-menu').onclick = run(chooseRoot);
$('drawer-new').onclick = run(() => beginCreate(false)); $('drawer-folder').onclick = run(() => beginCreate(true));
$('tasks').onclick = run(showTasks); $('workspace-status').onclick = run(showStatus);
$('collapse').onclick = run(async () => { expanded.clear(); await renderTree(); await persistSession(); });
$('general-menu').onclick = generalMenu; $('file-menu').onclick = run(() => fileActions()); $('drawer-settings').onclick = showSettings;
$('tabs').onclick = showTabs; $('search').onclick = () => openSearch('files'); $('current-name').onclick = run(async () => { if (tabs.path) await revealLocation(tabs.path,tabs.root); });
$('sheet-close').onclick = () => closeSheet();
$('sheet').onclose = () => { if (!$('sheet').open && sheetRelease) { const release = sheetRelease; sheetRelease = null; release(null); } };
$('sheet').oncancel = event => { event.preventDefault(); closeSheet(); };
for (const dialog of [$('sheet'), $('drawer')]) dialog.addEventListener('click', event => { const bounds = dialog.getBoundingClientRect(); if (event.target === dialog && (event.clientX < bounds.left || event.clientX > bounds.right || event.clientY < bounds.top || event.clientY > bounds.bottom)) { if (dialog === $('sheet')) closeSheet(); else dialog.close(); } });
let handleY;
const handle = document.querySelector('.sheet-handle'); handle.onpointerdown = event => { handleY = event.clientY; handle.setPointerCapture(event.pointerId); };
handle.onpointermove = event => { if (handleY !== undefined) $('sheet').style.translate = `0 ${Math.max(0, event.clientY - handleY)}px`; };
handle.onpointerup = event => { if (handleY !== undefined && event.clientY - handleY > 90) closeSheet(); handleY = undefined; $('sheet').style.translate = ''; };
handle.onpointercancel = () => { handleY = undefined; $('sheet').style.translate = ''; };
for (const [id, delta] of [['back', -1], ['forward', 1]]) $(id).onclick = run(async () => { const intent=++navigationIntent;await flush();if(intent===navigationIntent&&tabs.step(delta))await displayFile(tabs.path); });
$('read-mode').onclick = run(async () => { await flush(); readMode = !readMode; await displayFile(tabs.path); });
for (const button of document.querySelectorAll('[data-edit]')) {
  button.onpointerdown = event => event.preventDefault();
  button.onclick = run(async () => {
    const action = button.dataset.edit;
    if (action === 'dismiss') {
      document.activeElement?.blur();
      await request('dismissKeyboard'); keyboard(0, nativeViewportHeight); await flush();
    } else if (action === 'undo') undo(editor.view);
    else if (action === 'redo') redo(editor.view);
    else if (action === 'link') insert('[[]]');
    else if (action === 'attachment') await editor.importAttachment();
    else if (action === 'list') insert('\n- ');
    else if (action === 'task') insert('\n- [ ] ');
  });
}
document.addEventListener('keydown', event => { if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'p') { event.preventDefault(); openSearch('commands'); } if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'o') { event.preventDefault(); openSearch('files'); } });
document.addEventListener('visibilitychange', () => { if (document.hidden) { void flush().catch(error => notice(error.message)); void persistSession(); } });

async function start() {
  if (!Capacitor.isNativePlatform()) { $('document').replaceChildren(element('div', 'unavailable', 'Open the iPhone simulator app to use native local files.')); return; }
  try {
    session = await request('session', { root: localRoot }); tabs = new Tabs(session);
    for (const pair of Array.isArray(session.rootViews)?session.rootViews:[]) if(Array.isArray(pair))rootViews.set(...pair);
    const drawerRoot=restoredDrawerRoot(session,tabs.root);
    if (!rootViews.has(drawerRoot)) rootViews.set(drawerRoot,{expanded:session.expanded,folder:session.folder});
    const rootsReady=loadRoots().catch(error=>notice(error.message));
    selectViewRoot(drawerRoot,{remember:false});
    await Keyboard.setAccessoryBarVisible({ isVisible: false });
    appearance = mobileAppearance(session.appearance, session.theme);
    vira = new ViraAppearance({document,device:'this iPhone',assetURL:url=>privateAssetURL(privatePack,url,Capacitor.convertFileSrc),
      storage:{getItem:key=>key===viraKey?JSON.stringify(appearance.vira):null,setItem:(key,value)=>{if(key===viraKey){appearance.vira=viraPreferences(JSON.parse(value));void persistSession();}}},
      api:{appearance:async()=>{const result=await Native.appearance({action:'status'});privatePack=result;if(result.preferences){appearance.vira=viraPreferences(result.preferences);vira.prefs=appearance.vira;appearance.theme='vira';}return result;}},changed:refreshAppearance});
    await vira.load();
    appearance = applyMobileAppearance(appearance, document); updateFilterButton();
    const layout = await request('layout');
    nativeViewportHeight = layout.viewport_height;
    document.documentElement.style.setProperty('--safe-top', `${layout.safe_top}px`);
    document.documentElement.style.setProperty('--safe-bottom', `${layout.safe_bottom}px`);
    await Native.addListener('keyboard', event => {
      const nativeHeight = Number(event.height) || 0;
      nativeViewportHeight = event.viewport_height;
      keyboard(nativeHeight, nativeViewportHeight - nativeHeight);
    });
    await Native.addListener('lifecycle', event => {
      if (!event.active) { void flush().catch(error => notice(error.message)); void persistSession(); }
      else { void updateWatches().catch(error => notice(error.message)); void work.refresh(); }
    });
    await Native.addListener('main', event => { void mainEvent(event).catch(error => notice(error.message)); });
    void request('bootstrap', {root:localRoot}).catch(error => notice(error.message));
    if(tabs.root!==localRoot)await rootsReady;
    if(viewRoot===drawerRoot)selectViewRoot(drawerRoot,{remember:false});
    restoringSession=false;
    await displayFile(tabs.path,undefined,{keepView:true});
  } catch (error) { $('document').replaceChildren(element('div', 'unavailable', error.message)); showSave('Local workspace unavailable', true); }
}
void start();
