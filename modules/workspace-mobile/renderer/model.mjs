export function normalizedPath(value, { empty = true } = {}) {
  if (typeof value !== 'string' || value.startsWith('/') || /[\\\0\r\n]/.test(value)) throw Error('Choose a relative file path.');
  if (!value && empty) return '';
  const parts = value.split('/');
  if (parts.length > 64 || parts.some(part => !part || part === '.' || part === '..')) throw Error('Invalid workspace path.');
  return value;
}
export const parentPath = path => path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : '';
export const filename = path => path.split('/').pop();
export const joinPath = (parent, name) => normalizedPath(parent ? `${parent}/${name}` : name, { empty: false });
export const isWithin = (path, folder) => path === folder || path.startsWith(`${folder}/`);

export function mainConnectionLabel(state) {
  if (!state?.connectedConfigured) return 'Setup required';
  if (state.offline) return 'Working offline';
  if (state.connection === 'connected') return 'Connected';
  if (state.connection === 'unavailable') return 'Main unavailable';
  return 'Connection unverified';
}

export function moveDestination(entry, folder) {
  const target = joinPath(folder, entry.name);
  return {target, unchanged: target.normalize('NFC').toLowerCase() === entry.path.normalize('NFC').toLowerCase()};
}

export function folderAncestors(path, scope = '') {
  normalizedPath(path); normalizedPath(scope);
  if (scope && !isWithin(path, scope)) throw Error('The folder is outside this workspace view.');
  const paths = [], parts = path.split('/').filter(Boolean);
  for (let length = scope ? scope.split('/').length : 1; length <= parts.length; length++) paths.push(parts.slice(0, length).join('/'));
  return paths;
}

const defaultRoot = 'device-drafts';
function normalizedRoot(value) {
  if (typeof value !== 'string' || !/^[A-Za-z0-9][A-Za-z0-9._:-]{0,159}$/.test(value)) throw Error('Choose a valid workspace root.');
  return value;
}

export function restoredDrawerRoot(session, tabRoot) {
  try { return normalizedRoot(session?.viewRoot); } catch { return tabRoot; }
}

function fileResource(path,root,boxID) {
  const resource={root:normalizedRoot(root),path:normalizedPath(path)};
  if(typeof boxID==='string'&&/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(boxID))resource.box_id=boxID;
  return resource;
}

export class Tabs {
  constructor(saved) {
    this.items = [];
    for (const tab of Array.isArray(saved?.tabs) ? saved.tabs : []) {
      if (!tab || typeof tab.id !== 'string' || !tab.id || !Array.isArray(tab.history) || this.items.some(item => item.id === tab.id)) continue;
      let root = defaultRoot;
      try { root = normalizedRoot(tab.root ?? defaultRoot); } catch { /* Retain the tab even if its empty-tab root is invalid. */ }
      const savedPosition = Number.isInteger(tab.position) ? Math.max(0, Math.min(tab.position, tab.history.length - 1)) : 0;
      const history = [];
      let position = 0;
      tab.history.forEach((entry, index) => {
        try {
          const resource = typeof entry === 'string' ? { root: defaultRoot, path: entry } : entry;
          history.push(fileResource(resource.path,resource.root,resource.box_id));
          if (index <= savedPosition) position = history.length - 1;
        } catch { /* Ignore invalid resources without moving a valid current entry. */ }
      });
      // Keep the selected resource when trimming an oversized restored history.
      const start = Math.min(position, Math.max(0, history.length - 100));
      this.items.push({ id: tab.id, root, history: history.slice(start, start + 100), position: position - start });
      if (this.items.length >= 40) break;
    }
    this.active = saved?.active;
    if (!this.items.length) this.new();
    if (!this.items.some(tab => tab.id === this.active)) this.active = this.items[0].id;
  }
  get current() { return this.items.find(tab => tab.id === this.active); }
  get currentResource() { return this.current.history[this.current.position] || { root: this.current.root, path: '' }; }
  get path() { return this.currentResource.path; }
  get root() { return this.currentResource.root; }
  new(path = '', root = defaultRoot, boxID) {
    if (this.items.length >= 40) throw Error('Close a tab before opening another.');
    normalizedPath(path); normalizedRoot(root);
    const tab = { id: crypto.randomUUID(), root, history: path ? [fileResource(path,root,boxID)] : [], position: 0 };
    this.items.push(tab); this.active = tab.id; return tab;
  }
  open(path, newTab = false, root = this.root, boxID) {
    normalizedPath(path, { empty: false }); normalizedRoot(root);
    if (newTab) return this.new(path, root,boxID);
    const tab = this.current;
    const resource=fileResource(path,root,boxID),current=this.currentResource;
    if (this.path === path && this.root === root && (!resource.box_id || !current.box_id || resource.box_id === current.box_id)) {
      if(resource.box_id&&!current.box_id)tab.history[tab.position]=resource;
      return tab;
    }
    tab.history = tab.history.slice(0, tab.position + 1);
    tab.history.push(resource);
    if (tab.history.length > 100) tab.history.shift();
    tab.position = tab.history.length - 1; return tab;
  }
  step(delta) { const tab = this.current, position = tab.position + delta; if (!Number.isInteger(delta) || position < 0 || position >= tab.history.length) return false; tab.position = position; return true; }
  close(id) { this.items = this.items.filter(tab => tab.id !== id); if (!this.items.length) this.new(); if (!this.items.some(tab => tab.id === this.active)) this.active = this.items[this.items.length - 1].id; }
  relocate(from, to, root = this.root, boxID) {
    normalizedPath(from, { empty: false }); normalizedPath(to, { empty: false }); normalizedRoot(root);
    const histories = this.items.map(tab => tab.history.map(resource => resource.root === root && (!resource.box_id || resource.box_id === boxID) && isWithin(resource.path, from)
      ? { ...resource, path: normalizedPath(to + resource.path.slice(from.length), { empty: false }) } : resource));
    this.items.forEach((tab, index) => { tab.history = histories[index]; });
  }
  snapshot() { return { tabs: this.items.map(tab => ({ ...tab, history: tab.history.map(resource => ({ ...resource })) })), active: this.active }; }
}

export function resolveLocalLink(reference, from, entries) {
  let value = reference.trim().replace(/^!?\[\[|\]\]$/g, '').split('|')[0];
  let decoded; try { decoded = decodeURIComponent(value); } catch { throw Error('Invalid link encoding.'); }
  const [target, heading = ''] = decoded.split('#');
  if (!target) return { path: from, heading };
  if (/^[a-z][a-z\d+.-]*:/i.test(target)) throw Error('External links must be opened explicitly.');
  const relative = referencePath(target, parentPath(from));
  let atRoot; try { atRoot = referencePath(target, ''); } catch { atRoot = relative; }
  const candidates = [relative, relative + '.md', atRoot, atRoot + '.md'];
  const exact = candidates.find(path => entries.some(entry => entry.path === path));
  if (exact) return { path: exact, heading };
  const matches = entries.filter(entry => entry.kind === 'file' && [target, target + '.md'].includes(filename(entry.path)));
  if (matches.length === 1) return { path: matches[0].path, heading };
  throw Error(matches.length ? 'Several notes have that name. Search for the exact file.' : 'That note is not downloaded on this device.');
}

export function referencePath(target, parent) {
  const parts = target.startsWith('/') ? [] : parent.split('/').filter(Boolean);
  for (const part of target.split('/')) {
    if (!part || part === '.') continue;
    if (part === '..') { if (!parts.length) throw Error('Link leaves the workspace root.'); parts.pop(); }
    else parts.push(part);
  }
  return normalizedPath(parts.join('/'), { empty: false });
}
