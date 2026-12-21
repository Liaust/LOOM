import {isEditableText} from '../src/file-formats.mjs';

export class MacWatchRefresh {
  constructor({tabs, open, prepare, changed, conflict, refreshAttachments}) {
    Object.assign(this, {tabs, open, prepare, changed, conflict, refreshAttachments});
    this.latest = new WeakMap();
    this.visible = new Set();
    this.attachments = new WeakMap();
  }

  openDocuments() {
    return new Set(this.tabs.visible().map(({value}) => value).filter(value => value?.root === 'mac'));
  }

  syncTabs() {
    const visible = this.openDocuments();
    for (const value of this.visible) if (!visible.has(value)) this.invalidate(value);
    this.visible = visible;
  }

  begin(value) {
    const request = {};
    this.latest.set(value, request);
    return request;
  }

  isLatest(value, request) { return this.latest.get(value) === request; }
  invalidate(value) { this.latest.delete(value); }

  trackAttachment(value, asset) {
    if (value.root !== 'mac' || asset.root !== 'mac' || !asset.lease || !asset.path) return;
    let paths = this.attachments.get(value);
    if (!paths) this.attachments.set(value, paths = new Map());
    paths.set(asset.lease, asset.path);
  }

  releaseAttachment(value, lease) { this.attachments.get(value)?.delete(lease); }

  async refresh(event) {
    const {root, path: folder, macContentNames: names} = event;
    if (root !== 'mac' || typeof folder !== 'string' || (names !== null && !Array.isArray(names))) return;
    const filenames = names && new Set(names);
    // Hints select already-open resources. No path from a notification is opened.
    const matches = path => {
      const lastSlash = path.lastIndexOf('/');
      return (lastSlash < 0 ? '' : path.slice(0, lastSlash)) === folder &&
        (!filenames || filenames.has(path.slice(lastSlash + 1)));
    };
    this.syncTabs();
    const pending = [];
    for (const value of this.visible) {
      if (value.deleted) continue;
      const paths = this.attachments.get(value);
      if (paths && [...paths.values()].some(matches)) this.refreshAttachments(value);
      if (matches(value.path)) pending.push(this.refreshDocument(value));
    }
    await Promise.all(pending);
  }

  async refreshDocument(value) {
    const request = this.begin(value);
    const {root, path, kind, binding_id: binding} = value;
    // An oversized source file may currently be shown as binary. Explicitly
    // reopening it is the user's choice if it has since become readable text.
    if (kind !== 'text' && isEditableText(path)) return;
    const ready = () => {
      const pendingInput = !value.dirty && kind === 'text' && this.prepare(value) === false;
      if (!value.dirty && !pendingInput) return true;
      this.conflict(value);
      return false;
    };
    try {
      if (!ready()) return;
      const {base, entry, text} = value;
      const result = await this.open({root, path});
      if (!this.isLatest(value, request) || !this.openDocuments().has(value) ||
          value.deleted || value.path !== path || value.root !== root || value.kind !== kind || value.binding_id !== binding) return;
      if (!ready() || value.entry !== entry || value.base !== base || value.text !== text) return;
      if (result.root !== root || result.path !== path || result.kind !== kind || result.binding_id !== binding) return;
      if (kind === 'text') {
        if (typeof result.text !== 'string' || typeof result.base !== 'string') return;
        if (result.draft && result.draft.text !== result.text) { this.conflict(value); return; }
        Object.assign(value, {text: result.text, base: result.base, entry: result.entry, macSourceChanged: false});
        this.changed(value, result.text !== text);
      } else if (result.url && result.entry.revision !== entry.revision) {
        Object.assign(value, {url: result.url, entry: result.entry});
        this.changed(value, true);
      }
    } catch { /* A missing or unreadable source leaves its existing view intact. */ }
  }
}
