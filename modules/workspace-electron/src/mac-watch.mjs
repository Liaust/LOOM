import {watch} from 'node:fs';
import {lstat} from 'node:fs/promises';
import {normalize} from './local-files.mjs';

const MAX_WATCHES = 64;
const MAX_NAMES = 64;
const FLUSH_MS = 150;
const filenameDecoder = new TextDecoder('utf-8', {fatal: true, ignoreBOM: true});

function visibleName(input) {
  let name = input;
  if (Buffer.isBuffer(input)) {
    try { name = filenameDecoder.decode(input); } catch { return null; }
  }
  if (typeof name !== 'string' || !name || name.length > 8192 || /[\/\\\0]/.test(name) || name === '.' || name === '..') return null;
  try { return normalize(name); } catch { return ''; }
}

export class MacDirectoryWatches {
  constructor({resolve, emit, openWatch = watch}) {
    Object.assign(this, {resolve, emit, openWatch});
    this.entries = new Map();
    this.closed = false;
  }

  async directory(relative) {
    const file = await this.resolve(relative);
    const info = await lstat(file);
    if (!info.isDirectory()) throw Error('Watch target is no longer a directory.');
    return {file, identity: `${info.dev}:${info.ino}`};
  }

  observe(relative) {
    if (this.closed) return;
    relative = normalize(relative);
    const existing = this.entries.get(relative);
    if (existing) return existing.ready;
    const entry = {names: new Set(), timer: null};
    this.entries.set(relative, entry);
    if (this.entries.size > MAX_WATCHES) this.remove(this.entries.keys().next().value);
    entry.ready = this.start(relative, entry);
    return entry.ready;
  }

  async start(relative, entry) {
    try {
      const {file, identity} = await this.directory(relative);
      if (this.entries.get(relative) !== entry) return;
      entry.identity = identity;
      entry.watcher = this.openWatch(file, {persistent: false, encoding: 'buffer'}, (_kind, name) => {
        if (this.entries.get(relative) !== entry) return;
        if (entry.names) {
          const visible = visibleName(name);
          if (visible === null) entry.names = null;
          else if (visible) {
            entry.names.add(visible);
            if (entry.names.size > MAX_NAMES) entry.names = null;
          }
        }
        // Start the window at the first event so a busy folder still flushes.
        entry.timer ??= setTimeout(() => { void this.flush(relative, entry); }, FLUSH_MS);
      });
      entry.watcher.on('error', () => this.remove(relative, entry));
      entry.watcher.on('close', () => this.remove(relative, entry));
    } catch { this.remove(relative, entry); }
  }

  async flush(relative, entry) {
    if (this.entries.get(relative) !== entry) return;
    // A native watcher can keep reporting on the old inode after a folder move.
    const current = await this.directory(relative).catch(() => null);
    if (this.entries.get(relative) !== entry) return;
    if (current?.identity !== entry.identity) { this.remove(relative, entry); return; }
    const macContentNames = entry.names && [...entry.names];
    entry.names = new Set();
    entry.timer = null;
    try { await this.emit('directory-changed', {root: 'mac', path: relative, macContentNames}); }
    catch { /* A closed renderer can no longer receive watch hints. */ }
  }

  remove(relative, entry = this.entries.get(relative)) {
    if (!entry || this.entries.get(relative) !== entry) return;
    this.entries.delete(relative);
    clearTimeout(entry.timer);
    entry.watcher?.close();
  }

  forgetSubtree(relative) {
    for (const observed of this.entries.keys()) {
      if (observed === relative || observed.startsWith(relative + '/')) this.remove(observed);
    }
  }

  close() {
    this.closed = true;
    for (const relative of this.entries.keys()) this.remove(relative);
  }
}
