import path from 'node:path';
import {normalize} from './local-files.mjs';

const within = (value, folder) => !folder || value === folder || value.startsWith(folder + '/');
const absolute = value => typeof value === 'string' && path.posix.isAbsolute(value) && path.posix.normalize(value) === value;

export function watchSources(catalogue, box, watched) {
  if (!Array.isArray(catalogue) || !absolute(box.root_path)) return [];
  const sources = new Map();
  for (const source of catalogue) {
    const collection = source?.notes_source_root_id;
    if (source?.status !== 'active' || source.node_key !== box.node || typeof collection !== 'string' ||
        !/^[A-Za-z0-9_-]{1,160}$/.test(collection) || !absolute(source.source_path)) continue;
    const folder = path.posix.relative(box.root_path, source.source_path);
    if (folder === '..' || folder.startsWith('../') || !watched.some(value => within(value, folder))) continue;
    const previous = sources.get(collection);
    sources.set(collection, previous === undefined || previous === folder ? folder : null);
  }
  return [...sources].filter(([, folder]) => folder !== null);
}

export function verifiedWatchPage(page, collection, folder, cursor) {
  if (page?.collection !== collection || typeof page.more !== 'boolean' ||
      !Array.isArray(page.changes) || page.changes.length > 32) throw Error('Invalid verified watch page.');
  const scope = page.scope_folder;
  if (scope !== undefined && (typeof scope !== 'string' || normalize(scope, {allowHidden:true}) !== scope || !within(scope, folder))) {
    throw Error('Invalid verified watch coverage.');
  }
  if (['pending', 'reset'].includes(page.status) && !page.more && !page.changes.length && !page.next_cursor) return page;
  const next = page.next_cursor;
  if (page.status !== 'ready' || typeof next !== 'string' || !next || next.length > 96 || next === 'start' ||
      (next === cursor && (page.more || page.changes.length)) || (cursor === 'start' && (page.more || page.changes.length))) {
    throw Error('Invalid verified watch position.');
  }
  let revision = 0;
  for (const change of page.changes) {
    if (!change?.path || normalize(change.path, {allowHidden:true}) !== change.path ||
        !within(change.path, scope ?? folder) || !['text', 'asset', 'directory'].includes(change.kind) ||
        typeof change.present !== 'boolean' || !Number.isSafeInteger(change.revision) || change.revision <= revision) {
      throw Error('Invalid verified watch change.');
    }
    revision = change.revision;
  }
  return page;
}

export function replayDirectories(changes, watched) {
  const paths = new Set();
  for (const change of changes) {
    const parent = path.posix.dirname(change.path);
    paths.add(parent === '.' ? '' : parent);
    if (change.kind === 'directory') {
      paths.add(change.path);
      if (!change.present) for (const folder of watched) if (within(folder, change.path)) paths.add(folder);
    }
  }
  return [...paths];
}

export const shallowWatchHeaders = {'X-Loom-Watch-Observation':'shallow-v1'};

export function shallowWatchReady(event, watched, prior = new Map()) {
  if (!Object.hasOwn(event, 'observations')) return null;
  const samples = event.observations;
  const paths = new Set(event.paths);
  if (!samples || typeof samples !== 'object' || Array.isArray(samples) ||
      paths.size !== event.paths.length || paths.size !== watched.length ||
      !watched.every(path => paths.has(path))) throw Error('Invalid shallow directory observation scope.');
  const next = new Map(Object.entries(samples));
  if (next.size > 32 || [...next].some(([folder, digest]) =>
    !paths.has(folder) || typeof digest !== 'string' || !/^[a-f0-9]{64}$/.test(digest))) {
    throw Error('Invalid shallow directory observations.');
  }
  return {next, changed:watched.filter(folder => !next.has(folder) || next.get(folder) !== prior.get(folder))};
}
