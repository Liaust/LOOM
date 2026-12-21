import {applicationRoot, sameApplicationBinding} from './application-data.mjs';

const maxBytes = 1024 * 1024;
const maxPaths = 4096;

export function registeredApplicationView(view) {
  return applicationRoot(view?.root) && Boolean(view.box_id && view.project_id && view.view_revision);
}

export function applicationWatchBody(paths) {
  if (!Array.isArray(paths) || !paths.length || paths.length > maxPaths) {
    throw Error('Invalid application watch scope.');
  }
  const requested = new Set();
  for (const relative of paths) {
    if (typeof relative !== 'string' || Buffer.byteLength(relative) > 4096 ||
        Buffer.from(relative).toString() !== relative || /[\\\0]/.test(relative) ||
        (relative !== '' && relative.split('/').some(part => !part || part === '.' || part === '..')) ||
        requested.has(relative)) {
      throw Error('Invalid application watch directory.');
    }
    requested.add(relative);
  }
  const body = {paths: [...requested].map(relative => relative || '.')};
  if (Buffer.byteLength(JSON.stringify(body)) > maxBytes) throw Error('Application watch scope is too large.');
  return body;
}

function frame(block, view, requested, ready) {
  if (!block.startsWith('data: ') || block.includes('\n')) throw Error('Invalid application watch frame.');
  const data = block.slice(6);
  const event = JSON.parse(data);
  // JSON.parse keeps the last value of a repeated key. Count keys in the wire
  // object as well, so a second echo cannot conceal a conflicting first echo.
  const colon = /[ \t\r\n]*:/y;
  let wireKeys = 0;
  for (const token of data.matchAll(/"(?:[^"\\]|\\[\s\S])*"/g)) {
    colon.lastIndex = token.index + token[0].length;
    if (colon.test(data)) wireKeys++;
  }
  if (!sameApplicationBinding(view, event) || wireKeys !== 6 || Object.keys(event).length !== 6 ||
      event.type !== (ready ? 'changed' : 'ready') || !Array.isArray(event.paths) ||
      !event.paths.length || event.paths.length > requested.size ||
      (!ready && event.paths.length !== requested.size) ||
      new Set(event.paths).size !== event.paths.length || event.paths.some(relative => !requested.has(relative))) {
    throw Error('Application watch notification did not match the confirmed view and directories.');
  }
  return event.paths.map(relative => relative === '.' ? '' : relative);
}

export async function* applicationWatchEvents(response, view, paths) {
  try {
    if (response.statusCode !== 200 || response.headers['content-type']?.split(';')[0].trim().toLowerCase() !== 'text/event-stream') {
      throw Error('The server did not provide an application watch stream.');
    }
    const requested = new Set(paths.map(relative => relative || '.'));
    const decoder = new TextDecoder('utf-8', {fatal: true});
    let buffer = '', searched = 0, ready = false;
    for await (const chunk of response) {
      buffer += decoder.decode(chunk, {stream: true});
      let end;
      while ((end = buffer.indexOf('\n\n', searched)) !== -1) {
        if (Buffer.byteLength(buffer.slice(0, end)) > maxBytes) throw Error('Oversized application watch notification.');
        const changed = frame(buffer.slice(0, end), view, requested, ready);
        ready = true;
        buffer = buffer.slice(end + 2);
        searched = 0;
        yield changed;
      }
      if (buffer.length > maxBytes) throw Error('Oversized application watch notification.');
      searched = Math.max(0, buffer.length - 1);
    }
    if (buffer || decoder.decode()) throw Error('Incomplete application watch notification.');
  } finally {
    response.destroy();
  }
}
