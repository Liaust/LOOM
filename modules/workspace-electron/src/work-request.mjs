import { exactFileLocation } from './exact-file-location.mjs';
import { isFilingRoot } from './box-roots.mjs';

// Agents commonly attach a native Main path. Never try that path locally
// or search other roots by basename if the device has no matching grant.
export function workFileLocation(file, roots) {
  const available = roots.filter(root => isFilingRoot(root.ref) && root.available !== false);
  const absolute = file.path?.startsWith('/');
  if (file.root && !file.host && !absolute) {
    const owner = available.find(root=>root.ref===file.root);
    if (!owner || !file.path) throw Error('This file isn’t in an available Main workspace.');
    return exactFileLocation(file.path,owner);
  }
  if ((absolute || file.host) && !['main','loom-main'].includes(file.host)) {
    throw Error('This file is on a different machine.');
  }
  const matches = available.filter(root => {
    if (file.root && file.root !== root.ref) return false;
    return absolute ? root.source_path && file.path.startsWith(root.source_path.replace(/\/+$/, '') + '/') : Boolean(file.root);
  });
  if (matches.length !== 1) throw Error('This file isn’t in an available Main workspace.');
  return exactFileLocation(file.path, matches[0]);
}

// Keep both renderers on the same small subset of the work API. The main
// process maps actions to routes; renderers cannot supply a URL or method.
function ref(value, prefix) {
  if (typeof value !== 'string' || value[0] !== prefix || !/^[BTQ][1-9]\d{0,18}$/.test(value)) {
    throw Error('Invalid work reference.');
  }
  return value;
}

function text(value, limit) {
  if (typeof value !== 'string' || !value.trim() || new TextEncoder().encode(value.trim()).length > limit) throw Error('Invalid work text.');
  return value.trim();
}

export function workRequest(input) {
  const { action, board, task, cursor } = input;
  const query = {};
  if (cursor) query.cursor = text(cursor, 4096);
  const read = path => ({ path, method: 'GET', query });
  const taskPath = () => 'tasks/' + ref(task, 'T');
  const boardPath = () => 'boards/' + ref(board, 'B');
  const write = (method, path, body) => {
    if (typeof input.request !== 'string' || !/^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/i.test(input.request)) {
      throw Error('Missing work request ID.');
    }
    return { path, method, body: { ...body, request_id: input.request } };
  };
  switch (action) {
    case 'boards':
      query.limit = '50';
      if (input.filed) query.filed = 'filed';
      return read('boards');
    case 'board':
      return read(boardPath());
    case 'tasks':
      query.limit = input.limit === 1 ? '1' : '40';
      if (board) {
        query.board_id = ref(board, 'B');
        query.include_refs = 'true';
      }
      if (input.text) query.text = text(input.text, 300);
      switch (input.filter) {
        case 'open': query.status = 'open'; break;
        case 'done': query.status = 'done'; break;
        case 'needs': query.needs = 'operator'; break;
        case 'mine': query.status = 'open'; query.assignee = 'operator'; break;
        default: throw Error('Invalid work filter.');
      }
      return read('tasks');
    case 'task':
      return read(taskPath());
    case 'notes':
      return read(taskPath() + '/notes');
    case 'links':
      if (input.backlinks) query.backlinks = 'true';
      return read((task ? taskPath() : boardPath()) + '/links');
    case 'answer':
      return write('POST', taskPath() + '/notes', {
        kind: 'answer', question_id: ref(input.question, 'Q'), text: text(input.text, 16000)
      });
    case 'status':
      if (!Number.isSafeInteger(input.version) || input.version < 1 || !['open', 'done'].includes(input.status)) {
        throw Error('Missing task version or status.');
      }
      return write('PATCH', taskPath(), { status: input.status, if_version: input.version });
    default: throw Error('Unsupported work action.');
  }
}

export async function desktopWork(remote, input) {
  const {path, query, method, body} = workRequest(input);
  try {
    const { data } = await remote.api('/v1/' + path, query, { method, body });
    return { data };
  } catch (error) {
    if (error.status === 404 && !path.includes('/')) throw Error('Tasks aren’t available on this version of Main.');
    if (error.status === 401 || error.status === 403) return {accessDenied:true};
    throw error;
  }
}
