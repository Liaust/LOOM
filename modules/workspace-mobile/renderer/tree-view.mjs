// Match the desktop explorer's hidden-path rule without changing source access.
export function visibleResource(path) {
  return path.split('/').every(part => !part.startsWith('.'));
}

export function visibleCreationFolder(path) {
  const parts = path.split('/'), hidden = parts.findIndex(part => part.startsWith('.'));
  return (hidden < 0 ? parts : parts.slice(0, hidden)).join('/');
}

export class DirectoryCache {
  #pages = new Map();

  constructor(list) { this.list = list; }

  invalidate(root, paths) {
    for (const path of paths) {
      const key = JSON.stringify([root, path]);
      this.#remember(key, { value: this.#pages.get(key)?.value, refresh: true });
    }
  }

  reset() { this.#pages.clear(); }

  readOnly(root, path) {
    if (!path) return false;
    const parent = path.substring(0, Math.max(0, path.lastIndexOf('/')));
    const page = this.#pages.get(JSON.stringify([root, parent]))?.value;
    const entry = page?.entries.find(item => item.path === path);
    return entry?.read_only === true || entry?.writable === false;
  }

  #remember(key, slot) {
    this.#pages.delete(key);
    this.#pages.set(key, slot);
    if (this.#pages.size > 100) this.#pages.delete(this.#pages.keys().next().value);
  }

  read(root, path, { refresh = false, cursor = '' } = {}) {
    const key = JSON.stringify([root, path]);
    const previous = this.#pages.get(key);
    if (previous?.pending && previous.cursor === cursor && (!refresh || previous.refresh)) return previous.pending;
    if (cursor && (previous?.refresh || previous?.value?.next_cursor !== cursor)) return Promise.resolve(previous?.value);
    if (!cursor && !refresh && !previous?.refresh && previous?.value) return Promise.resolve(previous.value);
    const slot = { value: previous?.value, cursor, refresh: refresh || previous?.refresh || false };
    this.#remember(key, slot);
    slot.pending = this.#load(key, root, path, slot);
    return slot.pending;
  }

  async #load(key, root, path, slot) {
    try {
      const page = await this.list({ root, path, cursor: slot.cursor, refresh: slot.refresh || Boolean(slot.cursor) });
      if (this.#pages.get(key) !== slot) return this.#pages.get(key)?.pending || this.#pages.get(key)?.value;
      if (page.restart) return this.read(root, path, { refresh: true });
      if (page.stale && slot.value && !slot.cursor) return slot.value;
      const loaded = slot.cursor ? [...slot.value.loaded, ...page.entries] : page.entries;
      // Only a complete traversal can remove names outside an earlier page.
      const retained = page.next_cursor || page.stale ? slot.value?.entries || [] : [];
      const entries = [...new Map([...retained, ...loaded].map(entry => [entry.path, entry])).values()];
      slot.value = { ...page, entries, loaded };
      return slot.value;
    } catch (error) {
      if (this.#pages.get(key) !== slot) return this.#pages.get(key)?.pending || this.#pages.get(key)?.value;
      if (slot.value && !slot.cursor) return slot.value;
      throw error;
    } finally {
      slot.pending = null;
      slot.refresh = false;
    }
  }
}

// Reuse unchanged rows so a remote expansion does not blank or reset the drawer.
export function reconcileTreeRows(container, rows) {
  const previous = new Map([...container.children].map(node => [node.dataset.treeKey, node]));
  const focusedKey = container.ownerDocument.activeElement?.dataset.treeKey;
  const scrollTop = container.scrollTop;
  const keep = new Set();
  let cursor = container.firstChild;
  for (const row of rows) {
    let node = previous.get(row.key);
    if (!node || node.dataset.treeVersion !== row.version) {
      node = row.create();
      node.dataset.treeKey = row.key;
      node.dataset.treeVersion = row.version;
    }
    if (node !== cursor) container.insertBefore(node, cursor);
    keep.add(node);
    cursor = node.nextSibling;
  }
  for (const node of [...container.children]) if (!keep.has(node)) node.remove();
  container.scrollTop = scrollTop;
  if (focusedKey && container.ownerDocument.activeElement?.dataset.treeKey !== focusedKey) {
    [...keep].find(node => node.dataset.treeKey === focusedKey)?.focus({preventScroll: true});
  }
}

export function workspaceChoice(root, localRoot = 'device-drafts') {
  const local = root.ref === localRoot;
  const box = root.source_kind === 'box' || root.ref === 'box';
  return {
    label: root.label || root.ref,
    detail: local ? 'Local only' : root.available === false ? 'Unavailable' : root.writable === true && root.read_only !== true ? 'Main' : 'Main · Read-only',
    icon: local ? 'smartphone' : box ? 'box' : 'archive',
  };
}
