import {checkFileReviewHints, checkReviewedProject, fileReviewBox, validateFileReview, weakFileRevision} from '../src/file-review.mjs';

const changed = () => Error('The selected file or location changed. Refresh and review it again.');
const sameBinding = (one, other) =>
  ['ref', 'box_id', 'box_key', 'source_path', 'available', 'read_only', 'writable'].every(field => one?.[field] === other?.[field]);

export function fileReviews({action, context, describeRoot, observe, activeBox}) {
  let latest = 0;
  return function begin(root, path, entry) {
    const serial = ++latest, view = context(), fallbackBox = activeBox();
    const sourceRoot = {...describeRoot(root)};
    const source = {rootPath: sourceRoot.source_path, kind: entry.kind, revision: weakFileRevision(entry.revision)};
    const sourceBoxID = entry.box_id;
    const current = () => serial === latest && view === context();
    function check(review = {}) {
      if (!current()) throw changed();
      if (!sameBinding(sourceRoot, describeRoot(root)) ||
          sourceBoxID !== undefined && sourceBoxID !== sourceRoot.box_id) throw changed();
      const live = observe(root, path);
      if (live === null || live && source.kind && live.kind !== source.kind ||
          live && source.revision && weakFileRevision(live.revision) && live.revision !== source.revision) throw changed();
      checkFileReviewHints(review, live || source);
    }

    return {current, check, async read(operation, destination, expectedProject) {
      check();
      const targetRoot = destination?.root, targetBoxID = destination?.box_id;
      const input = Object.freeze({
        action: operation, root, path,
        ...(destination ? {to_root: targetRoot, to_path: destination.path} : {}),
      });
      const target = destination && {...describeRoot(targetRoot)};
      const box = fileReviewBox(input) || (root === 'storage' ? 'box' : fallbackBox);
      const boxBinding = {...describeRoot(box)};
      const checkScope = () => {
        if (!sameBinding(boxBinding, describeRoot(box)) ||
            targetRoot && (!sameBinding(target, describeRoot(targetRoot)) ||
              targetBoxID !== undefined && targetBoxID !== target.box_id)) throw changed();
      };
      checkScope();
      const review = await action({kind: 'file-review', input, source, box, box_id: boxBinding.box_id});
      validateFileReview(input, review, source);
      if (expectedProject) checkReviewedProject(review.project, expectedProject);
      const checkProof = () => { check(review); checkScope(); };
      checkProof();
      return {
        input, review, box, box_id: boxBinding.box_id, current, check: checkProof,
        dispatch(handlers) {
          checkProof();
          const route = fileReviewRoute(review, source.kind);
          const handler = handlers[route];
          if (!handler) throw Error(review.message);
          return handler(this);
        },
      };
    }};
  };
}

function fileReviewRoute({decision, project}, kind) {
  switch (decision) {
    case 'ordinary': return 'ordinary';
    case 'relocate_project':
      if (project && kind === 'directory') return 'workspace';
      break;
  }
}

export async function confirmReviewedFolderMove(proof, preview, confirm, mutate) {
  const {root, path, to_path} = proof.input;
  proof.check();
  if (preview.from !== path || preview.to !== to_path || !preview.operation_id ||
      preview.root !== undefined && preview.root !== root ||
      preview.box_id !== undefined && preview.box_id !== proof.box_id) throw changed();
  const accepted = await confirm(preview);
  proof.check();
  const result = await mutate({root, path, box_id: proof.box_id,
    operation: accepted ? 'confirm_folder_move' : 'dismiss_folder_move', operation_id: preview.operation_id});
  if (accepted) return result;
}
