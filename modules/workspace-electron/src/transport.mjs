import { spawn, execFile } from 'node:child_process';
import { mkdir, stat, unlink } from 'node:fs/promises';
import http from 'node:http';
import path from 'node:path';
import { performance } from 'node:perf_hooks';
import { promisify } from 'node:util';
import {BoxRoots,isBoxRef} from './box-roots.mjs';
import {applicationRoot,applicationBinding,sameApplicationBinding,isLegacyApplicationWorkspace} from './application-data.mjs';
import {applicationWatchBody,registeredApplicationView} from './application-watch.mjs';

const wait = ms => new Promise(resolve => setTimeout(resolve, ms));

export function scopedQuery(boxes,route,query={},body) {
  const result={...query};
  if(route==='/v1/files/roots')result.box_context='v1';
  const object=body&&typeof body==='object'&&!Buffer.isBuffer(body)?body:{};
  const roots=[query.root,object.root,object.from_root].filter(isBoxRef);
  const aliases=[query.box,object.box].filter(value=>value!==undefined&&value!=='');
  const ids=[query.box_id,object.box_id].filter(value=>value!==undefined&&value!=='');
  const all=query.all_boxes===true||query.all_boxes==='true'||object.all_boxes===true;
  if(all&&(roots.length||aliases.length||ids.length))throw Error('All Boxes conflicts with a bound request.');
  if(roots.length||aliases.length||ids.length){
    const selections=[...roots,...aliases,...ids].map(value=>boxes.selection({box:value}));
    if(selections.some(value=>value.root!==selections[0].root))throw Error('Request and saved body belong to different Boxes.');
    if(query.box_key)boxes.identity(selections[0].root,undefined,query.box_key);
    if(selections[0].box_id)result.box_id=selections[0].box_id;
  }
  // Replica/navigation descriptors are not owner API query parameters.
  delete result.box_key;delete result.box;
  if(isBoxRef(result.root)&&!route.startsWith('/v1/files/'))delete result.root;
  if(all)result.all_boxes=true;
  return result;
}

export function queryParameters(query) {
  const values=new URLSearchParams();
  for(const [name,value] of Object.entries(query))if(value!==undefined&&value!==null)for(const item of Array.isArray(value)?value:[value])values.append(name,String(item));
  return values;
}

export class MainFiles {
  constructor(directory, { host, remoteSocket = '/run/loom/loomd.sock',boxes=new BoxRoots() } = {}) {
    this.directory = directory;
    this.host = host;
    this.remoteSocket = remoteSocket;
    this.lanes = new Map();
    this.closed = false;
    this.applicationViews=new Map();
    this.boxes=boxes;
  }

  async lane(name) {
    if (this.closed) throw new Error('Connection closed.');
    if (this.lanes.has(name)) return this.lanes.get(name);
    const opening = this.startLane(name);
    this.lanes.set(name, opening);
    opening.catch(() => { if (this.lanes.get(name) === opening) this.lanes.delete(name); });
    return opening;
  }

  async startLane(name) {
    if (!this.host || this.host.startsWith('-')) throw new Error('Missing or invalid SSH host.');
    await mkdir(this.directory, { recursive: true, mode: 0o700 });
    const socket = path.join(this.directory, `${name}.sock`);
    await unlink(socket).catch(error => { if (error.code !== 'ENOENT') throw error; });
    let diagnostic = '';
    let exit;
    const environment = { ...process.env };
    // GUI apps do not necessarily inherit the login shell's ssh-agent socket.
    // Ask the existing macOS launch agent, never copy credentials into the app.
    if (!environment.SSH_AUTH_SOCK && process.platform === 'darwin') {
      const { stdout } = await promisify(execFile)('/bin/launchctl', ['getenv', 'SSH_AUTH_SOCK']);
      const candidate = stdout.trim();
      if (candidate && await stat(candidate).then(info => info.isSocket()).catch(() => false)) environment.SSH_AUTH_SOCK = candidate;
    }
    const child = spawn('/usr/bin/ssh', [
      '-T', '-N', '-o', 'BatchMode=yes', '-o', 'StrictHostKeyChecking=yes',
      '-o', 'ExitOnForwardFailure=yes', '-o', 'ConnectTimeout=8',
      '-o', 'ServerAliveInterval=30', '-o', 'ServerAliveCountMax=3',
      '-o', 'ControlMaster=no', '-S', 'none',
      '-L', `${socket}:${this.remoteSocket}`, this.host,
    ], { stdio: ['ignore', 'ignore', 'pipe'], env: environment });
    child.stderr.on('data', data => { diagnostic = (diagnostic + data).slice(-1200); });
    child.on('error', error => { exit = error.message; });
    const agent = new http.Agent({ keepAlive: true, maxSockets: ['watch','explorer-watch'].includes(name) ? 16 : name === 'metadata' ? 4 : 2, maxFreeSockets: 2 });
    child.on('exit', code => {
      exit = `SSH disconnected (${code}). ${diagnostic.trim()}`;
      agent.destroy();
      this.lanes.delete(name);
    });
    for (let attempt = 0; attempt < 200; attempt++) {
      if (exit || this.closed) break;
      if (await stat(socket).then(value => value.isSocket()).catch(() => false)) return { socket, child, agent };
      await wait(50);
    }
    child.kill();
    throw new Error(exit || `Main connection unavailable. ${diagnostic.trim()}`);
  }

  async request(endpoint, query = {}, options = {}) {
    return this.apiRequest(`/v1/files/${endpoint}`, query, options);
  }

  setApplicationViews(roots) {
    const next = new Map();
    for (const descriptor of roots) {
      if (!applicationRoot(descriptor.ref)) continue;
      const {ref} = descriptor;
      const binding = applicationBinding(descriptor);
      if (next.has(ref) && !sameApplicationBinding(next.get(ref), binding)) {
        next.set(ref, null);
      } else {
        const prior = this.applicationViews.get(ref);
        next.set(ref, sameApplicationBinding(prior, binding) ? prior : binding);
      }
    }
    this.applicationViews = next;
  }

  applicationView(root) {
    const view = this.applicationViews.get(root);
    if (!view) throw Error('Application data view is unavailable or has conflicting catalogue entries. Refresh its source list.');
    this.assertApplicationView(view);
    return view;
  }

  assertApplicationView(view) {
    if (this.applicationViews.get(view.root) !== view) throw Error('The application data view changed. Reopen its source.');
    const box = view.box_id && [...this.boxes.boxes.values()].find(box => box.box_id === view.box_id);
    if (!(box && box.available !== false) && !(!view.box_id && isLegacyApplicationWorkspace(this.boxes))) {
      throw Error('The application data view has no available registered Box owner. Refresh its source list.');
    }
    return box;
  }

  applicationQuery(view, query, headers) {
    const box = this.assertApplicationView(view);
    const boxAliases = box ? [box.box_id, box.box_key, box.ref] : [];
    const otherBoxHeader = Object.entries(headers).some(([name,value]) =>
      name.toLowerCase() === 'x-loom-box' && (view.box_id===undefined || value!==view.box_id));
    if (query.root !== view.root ||
        (query.view_revision !== undefined && query.view_revision !== view.view_revision) ||
        (query.project_id !== undefined && query.project_id !== view.project_id) ||
        (query.box_id !== undefined && query.box_id !== view.box_id) ||
        (query.box_key !== undefined && query.box_key !== box?.box_key) ||
        (query.box !== undefined && !boxAliases.includes(query.box)) ||
        otherBoxHeader ||
        (query.all_boxes !== undefined && ![false, 'false'].includes(query.all_boxes))) {
      throw Error('Request conflicts with the selected application data view or its Box owner.');
    }
    const result = {...query, box_id:view.box_id, project_id:view.project_id, view_revision:view.view_revision};
    delete result.box;
    delete result.box_key;
    delete result.all_boxes;
    return result;
  }

  setBoxes(boxes){this.boxes=boxes instanceof BoxRoots?boxes:new BoxRoots(boxes);return this.boxes;}

  async watchApplication(view, paths, {signal} = {}) {
    if (!registeredApplicationView(view)) throw Error('Application watches require a registered view.');
    const query = this.applicationQuery(view, {root: view.root}, {});
    const body = applicationWatchBody(paths);
    return this.#sendRequest('/v1/files/watch', query, {
      lane: 'explorer-watch', headers: {}, signal, method: 'POST', body, view,
    });
  }

  async watchChanges(binding, collection, cursor, {signal} = {}) {
    const current = () => this.boxes.identity(binding.root, binding.box_id, binding.box_key);
    current();
    // The existing Unix-socket reader accepts exactly these three parameters.
    const response = await this.#sendRequest('/v1/files/watch', {root: binding.root, collection, cursor}, {
      lane: 'metadata', method: 'GET', headers: {Accept: 'application/json'}, signal,
    });
    try {
      current();
      if (!/^application\/json(?:;|$)/i.test(response.headers['content-type'] || '')) {
        throw Error('Verified file changes are unavailable.');
      }
      const {data} = await this.readJSON(response);
      current();
      return data;
    } finally {
      if (!response.readableEnded) response.destroy();
    }
  }

  async apiRequest(route, query = {}, { lane = 'metadata', headers = {}, signal, method = 'GET', body, view } = {}) {
    if (!/^\/v1\/[a-z0-9_./-]+$/i.test(route) || route.includes('..')) throw new Error('Invalid API route.');
    if (route === '/v1/files/watch' &&
        (view || [query.root].flat().some(applicationRoot) || applicationRoot(body?.root) || query.view_revision !== undefined)) {
      throw Error('Application watches require a bound directory subscription.');
    }
    // Resolve before the first await: sidebar/catalog changes cannot retarget
    // queued requests while a transport lane is opening.
    if (view || route.startsWith('/v1/files/') && applicationRoot(query.root)) {
      if (!route.startsWith('/v1/files/') || !['GET','HEAD'].includes(method) || body !== undefined) throw Error('Application data requests are read-only.');
      view ??= this.applicationView(query.root);
      query = this.applicationQuery(view, query, headers);
    } else {
      query = scopedQuery(this.boxes,route,query,body);
    }
    return this.#sendRequest(route, query, {lane, headers, signal, method, body, view});
  }

  async #sendRequest(route, query, {lane, headers, signal, method, body, view}) {
    const parameters=queryParameters(query);
    const binary = Buffer.isBuffer(body);
    const payload = body === undefined ? null : binary ? body : JSON.stringify(body);
    if (payload && Buffer.byteLength(payload) > 4 * 1024 * 1024) throw new Error('Request exceeds 4 MiB.');
    const started = performance.now();
    const connection = await this.lane(lane);
    if (signal?.aborted) throw new Error('Request cancelled.');
    const send=fresh=>new Promise((resolve, reject) => {
      if (view) this.assertApplicationView(view);
      let receivedHeaders=false;
      const request = http.request({
        socketPath: connection.socket, path: route + (parameters.size ? `?${parameters}` : ''),
        method, agent: fresh?false:connection.agent, headers: { ...(payload ? { 'Content-Type': binary ? 'application/octet-stream' : 'application/json', 'Content-Length': Buffer.byteLength(payload) } : {}), ...headers }, signal,
      }, response => {
        receivedHeaders=true;
        if (view) {
          try { this.assertApplicationView(view); }
          catch (error) { response.destroy(); reject(error); return; }
        }
        if (['watch','explorer-watch'].includes(lane) && response.statusCode === 200) request.setTimeout(0);
        response.loomMs = performance.now() - started;
        if (response.statusCode >= 200 && response.statusCode < 300) return resolve(response);
        let body = '';
        response.on('data', data => { body += data; if (body.length > 65536) request.destroy(new Error('Oversized error response.')); });
        response.on('end', () => {
          let message, envelope;
          try { envelope = JSON.parse(body); message = envelope.error?.summary; } catch { /* Not all transport failures contain JSON. */ }
          const error = new Error(message || `Main returned HTTP ${response.statusCode}.`);
          error.status = response.statusCode;
          error.code = envelope?.error?.code;
          if (envelope?.data) error.receipt = envelope.data;
          reject(error);
        });
      });
      request.on('error', error=>{
        // A server restart/keep-alive race can retire an otherwise healthy
        // SSH lane's idle HTTP socket. Only reads may try one fresh socket.
        if(!fresh&&!receivedHeaders&&!signal?.aborted&&request.reusedSocket&&['GET','HEAD'].includes(method)&&['ECONNRESET','EPIPE','ERR_SOCKET_CLOSED'].includes(error.code))send(true).then(resolve,reject);
        else reject(error);
      });
      const timeout = method === 'POST' && (route==='/v1/files/workspace-path'||route==='/v1/files/snapshot'||route==='/v1/files/retained-move'||route==='/v1/project-exports'||/^\/v1\/projects\/[A-Za-z0-9_.-]+\/archive\/(restore\/)?(apply|recover)$/.test(route)) ? 195000 : 30000;
      request.setTimeout(timeout, () => request.destroy(new Error(`Main did not respond within ${timeout / 1000} seconds. Inspect the saved operation before recovery.`)));
      request.end(payload);
    });
    return send(false);
  }

  async json(endpoint, query, options) {
    const response = await this.request(endpoint, query, options);
    return this.readJSON(response);
  }

  async api(route, query, options) {
    return this.readJSON(await this.apiRequest(route, query, options));
  }

  async readJSON(response) {
    let size = 0;
    const chunks = [];
    for await (const chunk of response) {
      size += chunk.length;
      if (size > 2 * 1024 * 1024) { response.destroy(); throw new Error('Metadata page exceeded 2 MiB.'); }
      chunks.push(chunk);
    }
    const envelope = JSON.parse(Buffer.concat(chunks).toString('utf8'));
    if (!envelope.ok) throw new Error(envelope.error?.summary || 'Main refused the request.');
    return { data: envelope.data, ms: response.loomMs };
  }

  async content(root, relative, options = {}) {
    return this.request('content', { root, path: relative }, { lane: 'content', ...options });
  }

  async smallText(root,relative,limit=4096){
    const {data:metadata}=await this.json('stat',{root,path:relative});
    if(metadata.kind!=='file'||metadata.size>limit)throw Error('Project mapping is missing or exceeds its small-file limit.');
    const response=await this.content(root,relative);let size=0;const chunks=[];
    for await(const chunk of response){size+=chunk.length;if(size>limit){response.destroy();throw Error('Project mapping exceeded its limit.');}chunks.push(chunk);}
    if(size!==metadata.size||response.headers.etag!==metadata.revision)throw Error('Project mapping changed during read.');
    return new TextDecoder('utf-8',{fatal:true}).decode(Buffer.concat(chunks));
  }

  async close() {
    this.closed = true;
    const lanes = await Promise.allSettled([...this.lanes.values()]);
    for (const result of lanes) if (result.status === 'fulfilled') {
      result.value.agent.destroy();
      result.value.child.kill();
    }
    this.lanes.clear();
  }
}
