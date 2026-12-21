import { scopedNoteSnapshot } from './notes-refresh-identity.mjs';

const nonempty = value => typeof value === 'string' && value.length > 0;
const matchesIfPresent = (value, expected) => value === undefined || value === expected;
const sameCollection = (saved, observed) => saved === undefined || observed === undefined || saved === observed;
const receiptStates = new Set(['accepted', 'conflict', 'held', 'pending']);

// Main's file path is collection-relative, while the note path is Box-relative.
function collectionPrefix(relative, fileRelative) {
  if (!nonempty(relative) || !nonempty(fileRelative)) return;
  if (relative === fileRelative) return '';
  if (relative.endsWith('/' + fileRelative)) return relative.slice(0, -fileRelative.length);
}

function saveSnapshot(note, binding, relative, directory) {
  return scopedNoteSnapshot(note, binding, relative, directory) &&
    (note.file.entry_kind === undefined ? !directory : note.file.entry_kind === (directory ? 'directory' : '')) &&
    note.file.retained === undefined &&
    (note.file.deleted === undefined || typeof note.file.deleted === 'boolean') &&
    (note.file.collection_id === undefined || nonempty(note.file.collection_id)) &&
    (note.file.relative_path === undefined || collectionPrefix(relative, note.file.relative_path) !== undefined) &&
    typeof note.text === 'string' && nonempty(note.hash);
}

function boundSnapshot(note) {
  const { root, path, box_id, box_key, generation, base_id, exists, hash, text } = note;
  const { file_id, collection_id, relative_path, path_key, path_version, entry_kind, deleted } = note.file;
  const file = { file_id };
  for (const [field, value] of Object.entries({ collection_id, relative_path, path_version, entry_kind, deleted })) {
    if (value !== undefined) file[field] = value;
  }
  if (typeof path_key === 'string') file.path_key = path_key;
  const snapshot = { root, path, generation, base_id, exists, hash, text, file };
  if (box_id !== undefined) snapshot.box_id = box_id;
  if (box_key !== undefined) snapshot.box_key = box_key;
  return snapshot;
}

export function offlineSaveBase(note, binding, relative, directory) {
  if (saveSnapshot(note, binding, relative, directory) && note.exists === false && !note.file.deleted && note.text === '') {
    return boundSnapshot(note);
  }
}

// A retained receipt uses the request generation even when the live Personal
// source has since changed. Match the sealed request, never a new observation.
export function saveReceipt(result, op, binding, source) {
  const request = op.request;
  if (!request || request.operation_id !== op.id || request.root !== binding.root || request.kind !== op.kind ||
    (op.mainFirst && request.path !== op.path) || request.target !== op.target || Boolean(request.directory) !== Boolean(op.directory) ||
    result?.root !== request.root || result.operation_id !== request.operation_id || !receiptStates.has(result.state) ||
    !matchesIfPresent(result.box_id, binding.box_id) || !matchesIfPresent(result.box_key, binding.box_key) ||
    !matchesIfPresent(request.box_id, binding.box_id) ||
    ((binding.root !== 'box' || request.box_id !== undefined) && result.box_id === undefined)) return;

  const receipt = { root: result.root, operation_id: result.operation_id, state: result.state };
  if (result.box_id !== undefined) receipt.box_id = result.box_id;
  if (typeof result.reason === 'string') receipt.reason = result.reason;
  if (['current', 'deferred', 'unavailable'].includes(result.links_state)) receipt.links_state = result.links_state;
  if (result.state !== 'accepted') return result.note === undefined ? receipt : undefined;

  const relative = request.kind === 'rename' ? request.target : request.path;
  const note = result.note, removing = request.kind === 'delete';
  if (!saveSnapshot(note, binding, relative, Boolean(request.directory)) ||
    note.file.file_id !== request.file_id || note.generation !== request.generation ||
    note.exists !== !removing || (note.file.deleted === true) !== removing) return;

  const base = source?.base_id === request.base_id ? source : undefined;
  const prefix = collectionPrefix(request.path, base?.file?.relative_path);
  const oldVersion = base?.file?.path_version ?? 0;
  // Directory ensure uses the same path-versioned commit as directory moves.
  const advancesPath = request.kind !== 'edit' || request.directory;
  if (!sameCollection(base?.file?.collection_id, note.file.collection_id) ||
    (prefix !== undefined && note.file.relative_path !== undefined && collectionPrefix(relative, note.file.relative_path) !== prefix) ||
    (base && (note.file.path_version ?? 0) !== oldVersion + (advancesPath ? 1 : 0))) return;

  const expectedText = request.kind === 'edit' ? request.text : removing ? '' : base?.text;
  if (!matchesIfPresent(expectedText, note.text)) return;
  return { ...receipt, note: boundSnapshot(note) };
}

export function matchesSaveRequest(saved, expected, binding) {
  return ['root', 'path', 'operation_id', 'file_id', 'base_id', 'generation', 'kind', 'text', 'target']
    .every(field => saved[field] === expected[field]) &&
    matchesIfPresent(saved.box_id, binding.box_id) &&
    (saved.directory === undefined ? !expected.directory : saved.directory === Boolean(expected.directory));
}
