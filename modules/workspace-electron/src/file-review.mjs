import {isBoxRef,isFilingRoot} from './box-roots.mjs';

const kinds = ['directory', 'file', 'symlink', 'special'];
const decisions = new Set([
  'ordinary', 'cross_box_unsupported', 'root_container', 'self_move',
  'managed_custody', 'managed_destination', 'unsupported_destination', 'unsupported_source',
  'ambiguous_project', 'nested_projects', 'retained_content', 'archive_collection',
  'project', 'registered_project', 'copy_required', 'archived_project', 'archive_project', 'restore_project', 'relocate_project', 'project_export',
]);
const exactProject = new Set(['project', 'registered_project', 'archived_project', 'archive_project', 'restore_project', 'relocate_project', 'project_export']);
const invalid = () => Error('Main did not return a file review for this exact selection. Refresh the selection and review again.');

export const parentFilePath = path => path.split('/').slice(0, -1).join('/');
export const weakFileRevision = value => typeof value === 'string' && /^W\/"[0-9a-f]+--?[0-9a-f]+"$/.test(value) ? value : undefined;
const relative = value => typeof value === 'string' && value.split('/').every(part => part && part !== '.' && part !== '..' && !/[\\\x00]/.test(part));
const absolute = value => typeof value === 'string' && (value === '/' || value.startsWith('/') && relative(value.slice(1)));
const sameProject = (one, other) => ['id', 'revision', 'path', 'status'].every(field => one[field] === other?.[field]);

export function fileReviewQuery(input) {
  const {action, root, path, to_root, to_path} = input || {};
  const transfer = action === 'move' || action === 'copy';
  if (!['inspect', 'delete', 'edit', 'move', 'copy'].includes(action) || typeof root !== 'string' || !root ||
      !relative(path) && !(action === 'inspect' && (path === '' || path === '.')) ||
      (transfer ? typeof to_root !== 'string' || !to_root || !relative(to_path) : to_root !== undefined || to_path !== undefined)) {
    throw Error('Choose an explicit file review source and destination for this action.');
  }
  return {action, root, path, ...(transfer ? {to_root, to_path} : {})};
}

export function fileReviewBox({root, to_root} = {}) {
  return isBoxRef(root) ? root : isBoxRef(to_root) ? to_root : undefined;
}

export function checkFileReviewHints(review, {kind, revision} = {}) {
  if ((review.source_kind !== undefined && (!kinds.includes(review.source_kind) || kind && review.source_kind !== kind)) ||
      (review.source_revision !== undefined && (!weakFileRevision(review.source_revision) ||
        weakFileRevision(revision) && review.source_revision !== revision))) throw invalid();
}

export function checkReviewedProject(project, expected) {
  if (!project || !expected || !sameProject(project, expected)) throw invalid();
}

export function validateFileReview(request, review, source = {}) {
  if (!review || Object.keys(fileReviewQuery(request)).some(field => review[field] !== request[field]) ||
      (request.to_root === undefined && (review.to_root !== undefined || review.to_path !== undefined))) throw invalid();
  const {action, root, path, to_root, to_path} = request;
  const {decision, ordinary, project} = review;
  if (!decisions.has(decision) || ordinary !== (decision === 'ordinary') ||
      typeof review.message !== 'string' || !review.message.trim()) throw invalid();

  const crossBox = isBoxRef(root) && isBoxRef(to_root) && root !== to_root;
  if (crossBox !== (decision === 'cross_box_unsupported') ||
      ordinary && (!isFilingRoot(root) || to_root !== undefined && (to_root !== root || to_path === path || to_path.startsWith(path + '/')))) throw invalid();
  checkFileReviewHints(review, source);

  const exact = exactProject.has(decision);
  if (exact || decision === 'archive_collection' && project !== undefined) {
    const sourcePath = source.rootPath === '/' ? '/' + path : source.rootPath + '/' + path;
    if (!project || typeof project.id !== 'string' || !/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/.test(project.id) ||
        project.id.includes('..') || typeof project.revision !== 'string' || !/^[a-f0-9]{32}$/.test(project.revision) ||
        typeof project.status !== 'string' || !project.status || !absolute(source.rootPath) || !absolute(project.path) ||
        (exact ? project.path !== sourcePath : !sourcePath.startsWith(project.path + '/')) ||
        (review.related !== undefined && (!Array.isArray(review.related) ||
          review.related.filter(item => item?.path === project.path).length !== 1 ||
          !review.related.some(item => sameProject(project, item))))) throw invalid();
    if (exact && (review.source_kind || source.kind) && (review.source_kind || source.kind) !== 'directory') throw invalid();
  } else if (project !== undefined) {
    throw invalid();
  }

  const archived = project?.status === 'archived';
  const projectDecisionMatches = {
    project: action === 'inspect' && isFilingRoot(root) && !archived,
    archived_project: ['storage', 'archive'].includes(root) && archived,
    registered_project: !archived && (action === 'delete' || root === 'storage' && action !== 'inspect'),
    archive_project: isBoxRef(root) && !archived && (action === 'delete' || action === 'move' && to_root === 'storage'),
    restore_project: action === 'move' && ['storage', 'archive'].includes(root) && isBoxRef(to_root) && archived,
    relocate_project: action === 'move' && isBoxRef(root) && to_root === root && !archived,
    project_export: action === 'copy',
    archive_collection: action === 'move' && isBoxRef(root) && to_root === 'storage' && !archived,
  };
  if ((exact || decision === 'archive_collection') && !projectDecisionMatches[decision]) throw invalid();
  return review;
}
