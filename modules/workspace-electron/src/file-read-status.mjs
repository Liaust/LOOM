import {isBoxRef} from './box-roots.mjs';

const definiteAbsence = new Set(['ENOENT','files.not_found','files.note_not_found','workspace.file_missing']);
const labels = { directory: 'Folder', timeline: 'History', knowledge: 'Knowledge' };
export const boxReadError = 'workspace.box_unavailable';

export function fileReadIssue(error, kind = 'file') {
  const label = labels[kind] || 'File';
  return {
    title: `${label} ${definiteAbsence.has(error?.code) ? 'not found' : 'unavailable'}`,
    detail: error?.message || 'Try the same location again.',
  };
}

export function verifyFileBox(root, boxID, descriptor) {
  if (!isBoxRef(root)) return;
  if (!descriptor || descriptor.available === false) {
    throw Object.assign(Error('This Box is unavailable. The saved location is preserved.'), {code:boxReadError});
  }
  if (boxID && boxID !== descriptor.box_id) {
    throw Object.assign(Error('This location belongs to a different Box. Choose its original workspace.'), {code:boxReadError});
  }
}
