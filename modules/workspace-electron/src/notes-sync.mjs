import { DatabaseSync } from 'node:sqlite';
import { mkdir, lstat, open, rename, link, unlink, readFile } from 'node:fs/promises';
import { watch } from 'node:fs';
import path from 'node:path';
import { randomUUID } from 'node:crypto';
import { LocalFiles, normalize, digest, assertMovePaths } from './local-files.mjs';
import { placeAcceptedPath } from './local-placement.mjs';
import { isEditableText, defaultFileName } from './file-formats.mjs';
import { TreeMoves } from './tree-moves.mjs';
import { ProjectLifecycle } from './project-lifecycle.mjs';
import {BoxRoots,savedRoot,sameBoxRoots} from './box-roots.mjs';
import { sameNoteIdentity, scopedNoteSnapshot } from './notes-refresh-identity.mjs';
import { shallowWatchHeaders, shallowWatchReady } from './file-watch-replay.mjs';
import { matchesSaveRequest, offlineSaveBase, saveReceipt } from './notes-save-identity.mjs';

const MAX_TEXT = 512 * 1024;
const MAX_WORKING_BYTES = 256 * 1024 ** 2;
const editable = isEditableText;
const key = (root, relative) => JSON.stringify([root, relative]);
const operationRootSQL="COALESCE(json_extract(record,'$.root'),json_extract(record,'$.request.root'),json_extract(record,'$.base.root'),'box')";
export const watchDirectories=paths=>paths.map(relative=>relative||'.');
const validateText = text => {
  if (typeof text !== 'string' || Buffer.byteLength(text) > MAX_TEXT || text.includes('\0')) throw Error('Native note editing currently supports UTF-8 files up to 512 KiB. The original and draft are preserved.');
  return text;
};
const refreshIdentityReview = 'The original Notes binding needs review. The local working copy is preserved. Locate the original or copy the local text to a separate file.';
function invalidFolderDestination(op) {
  if (op.kind !== 'rename' || !op.directory) return false;
  try { assertMovePaths(op.path, op.target, true); }
  catch (error) { return /different, non-overlapping/.test(error.message); }
  return false;
}
const refreshReviewState = (reason,source) => ({
  held:true,
  refreshReview:{reason,source:{root:source?.root,path:source?.path,box_id:source?.box_id,
    base_id:source?.base_id,generation:source?.generation,file_id:source?.file?.file_id,path_version:source?.file?.path_version,exists:source?.exists}},
});

// This owner has its own ordinary files and record-level journal. It never reads
// or writes the Obsidian database, plugin settings, aliases or pending intents.
export class NotesSync {
  constructor(directory, remote, { emit = () => {}, moveDirectory, workingRoot, boxes = new BoxRoots() } = {}) {
    this.directory = directory; this.remote = remote; this.emit = emit; this.boxes = boxes; this.rootWatches = new Map(); this.watchObservations = new Map();
    this.root = workingRoot || path.join(directory, 'working-set'); this.local = new LocalFiles(this.root);
    this.records = new Map(); this.byID = new Map(); this.workingBytes = 0; this.watchers = new Map(); this.reviews=new Map(); this.serial = Promise.resolve(); this.closed = false;
    this.trees = new TreeMoves(this, moveDirectory);
  }

  async init() {
    await mkdir(this.directory, { recursive: true, mode: 0o700 });
    for (const target of [this.directory, this.root]) {
      await mkdir(target, { mode: 0o700 }).catch(e => { if (e.code !== 'EEXIST') throw e; });
      if ((await lstat(target)).isSymbolicLink()) throw Error('Client state cannot be a symbolic link.');
    }
    const database = path.join(this.directory, 'notes.sqlite');
    const info = await lstat(database).catch(e => { if (e.code !== 'ENOENT') throw e; });
    if (info && (!info.isFile() || info.isSymbolicLink())) throw Error('Invalid client journal.');
    this.db = new DatabaseSync(database);
    this.db.exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;
      CREATE TABLE IF NOT EXISTS files (id TEXT PRIMARY KEY, path TEXT UNIQUE NOT NULL, record TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS operations (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT UNIQUE NOT NULL, file_id TEXT NOT NULL, state TEXT NOT NULL, record TEXT NOT NULL);
      CREATE INDEX IF NOT EXISTS operations_pending ON operations(state,seq);
      CREATE TABLE IF NOT EXISTS box_operations (seq INTEGER PRIMARY KEY, id TEXT UNIQUE NOT NULL, file_id TEXT NOT NULL, state TEXT NOT NULL, record TEXT NOT NULL);
      CREATE TABLE IF NOT EXISTS watch_positions (binding TEXT NOT NULL, source TEXT NOT NULL, cursor TEXT NOT NULL, PRIMARY KEY(binding,source));
      CREATE TEMP VIEW IF NOT EXISTS native_operations AS SELECT * FROM operations UNION ALL SELECT * FROM box_operations;`);
    this.lifecycle=new ProjectLifecycle(this,this.remote);
    for (const row of this.db.prepare('SELECT record FROM files').all()) {
      const r = JSON.parse(row.record); normalize(r.path); if(!r.deleted)this.records.set(key(r.root, r.path), r);else this.persist(r);this.byID.set(r.id,r);this.workingBytes+=Buffer.byteLength(r.text||'');
    }
    for (const row of this.db.prepare("SELECT record FROM native_operations WHERE state='accepted' AND json_extract(record,'$.kind')='tree_move' AND json_extract(record,'$.placement.stage')<>'done'").all()) await this.trees.finish(JSON.parse(row.record));
    for (const r of [...this.byID.values()]) {
      if (r.deleted && !r.pathOperation) continue;
      if (!this.recordAvailable(r) || r.treeOperation || r.retainedProject || this.lifecycle.blocked(r.path,r.root)) continue;
      const pathOperation = r.pathOperation && JSON.parse(this.db.prepare('SELECT record FROM native_operations WHERE id=?').get(r.pathOperation.id)?.record || 'null');
      if (pathOperation?.state === 'accepted') {
        await this.finishPath(r, pathOperation);
        if (!r.deleted) this.watchLocal(r);
        continue;
      }
      if (!r.deleted) {
        if(r.observation||r.localAbsence||r.refreshReview)continue;
        const saved=r.pathOperation&&JSON.parse(this.db.prepare('SELECT record FROM native_operations WHERE id=?').get(r.pathOperation.id)?.record||'null');
        if(saved?.placement?.external)continue;
        const disk = await this.local.read(r.localPath).catch(() => null);
        if (disk && disk.text !== r.text && disk.base !== r.diskHash) {
          // An external editor may have saved after our last checkpoint. Preserve
          // its bytes instead of rematerializing older journal content over them.
          if(r.pending){r.externalText=disk.text;r.held=true;this.persist(r);}
          else this.queue(r, 'edit', disk.text);
        } else await this.materialize(r);
        this.watchLocal(r);
      }
    }
  }

  get(root, relative) { const r = this.records.get(key(root, relative)); return r && !r.deleted ? r : undefined; }
  available(root) { try { this.boxes.identity(root); return true; } catch { return false; } }
  recordAvailable(r) { try { this.boxes.identity(r.root,r.box_id,r.box_key);return r.localPath===this.localPath(r.root,r.path); } catch { return false; } }
  localPath(root, relative) { return this.boxes.localPath(root,relative); }
  relativePath(root, localPath) { return this.boxes.relative(root,localPath); }
  change(run) {
    const result = this.serial.catch(() => {}).then(run); this.serial = result; return result;
  }
  transaction(run) {
    this.db.exec('BEGIN IMMEDIATE');
    try { const value = run(); this.db.exec('COMMIT'); return value; } catch (e) { this.db.exec('ROLLBACK'); throw e; }
  }
  persist(r) { this.db.prepare('INSERT INTO files VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET path=excluded.path,record=excluded.record').run(r.id, r.deleted?JSON.stringify([r.root,'retired',r.id]):key(r.root,r.path), JSON.stringify(r)); }
  watchPosition(binding, source) {
    return this.db.prepare('SELECT cursor FROM watch_positions WHERE binding=? AND source=?').get(binding,source)?.cursor;
  }
  saveWatchPosition(binding, source, cursor) {
    if (cursor === null) this.db.prepare('DELETE FROM watch_positions WHERE binding=? AND source=?').run(binding,source);
    else this.db.prepare(`INSERT INTO watch_positions VALUES(?,?,?) ON CONFLICT(binding,source)
      DO UPDATE SET cursor=excluded.cursor WHERE cursor<>excluded.cursor`).run(binding,source,cursor);
  }
  insertOp(op) {
    const table=savedRoot(op)==='box'?'operations':'box_operations';
    const seq=this.db.prepare('SELECT COALESCE(MAX(seq),0)+1 AS seq FROM native_operations').get().seq;
    this.db.prepare(`INSERT INTO ${table}(seq,id,file_id,state,record) VALUES(?,?,?,?,?)`).run(seq,op.id,op.fileKey,op.state,JSON.stringify(op));
  }
  saveOp(op) { for(const table of ['operations','box_operations'])this.db.prepare(`UPDATE ${table} SET state=?,record=? WHERE id=?`).run(op.state, JSON.stringify(op), op.id); }
  activitySummary(root) {
    const counts = Object.fromEntries(this.db.prepare(`SELECT state,COUNT(*) AS count FROM native_operations ${root?'WHERE '+operationRootSQL+'=?':''} GROUP BY state`).all(...root?[root]:[]).map(r=>[r.state,Number(r.count)]));
    let placement=0,recovery=0;
    // Local placement qualifiers are not the same as Main acceptance.
    for(const r of this.records.values()){if(root&&r.root!==root)continue;if(r.pathOperation)placement++;if(r.localRecoveryNeeded)recovery++;}
    return {counts,placement_pending:placement,local_recovery:recovery,observed_at:new Date().toISOString(),complete:true};
  }
  activity(root) {
    return this.db.prepare(`SELECT record FROM native_operations ${root?'WHERE '+operationRootSQL+'=?':''} ORDER BY CASE WHEN state IN ('held','conflict') OR json_extract(record,'$.placement.error') IS NOT NULL THEN 0 WHEN state IN ('queued','pending') THEN 1 WHEN state='preview' THEN 2 ELSE 3 END,seq DESC LIMIT 50`).all(...root?[root]:[]).map(row => {
      const op = JSON.parse(row.record);
      const r=this.byID.get(op.fileKey);
      if(op.kind==='metadata_action')return {id:op.id,name:op.target||op.path,...(op.state==='accepted'&&op.action!=='delete'?{root:op.root||op.request?.root||'box',box_id:op.box_id,path:op.target||op.path}:{}),owner:'local',status:op.placement?.error?'local_recovery':op.state,description:op.placement?.error||op.reason||`${op.action} · remote asset`,at:op.at};
      return { id: op.id, name: op.target || op.path, directory:Boolean(op.directory||r?.directory), ...(!r?.deleted?{path:r?.path||op.target||op.path,root:r?.root||op.root||'box',box_id:r?.box_id||op.box_id}:{}), owner: 'local',
        status: op.placement?.error ? 'local_recovery' : op.mainFirst&&op.state==='accepted'&&(r?.pathOperation?.id===op.id||op.kind==='tree_move'&&op.placement.stage!=='done') ? 'local_pending' : op.state, description: op.placement?.error || op.reason || `${op.kind} · native client`, at: op.at };
    });
  }
  pendingHistory({root,path:scope='',from,to,kind}){
    const rows=this.db.prepare("SELECT id,file_id,state,json_extract(record,'$.at') AS at,json_extract(record,'$.path') AS path,json_extract(record,'$.target') AS target,json_extract(record,'$.kind') AS kind FROM native_operations WHERE state NOT IN ('accepted','resolved','cancelled') AND file_id IN (SELECT id FROM files WHERE json_extract(record,'$.root')=?) ORDER BY seq DESC LIMIT 100").all(root);
    return rows.filter(row=>{const r=this.byID.get(row.file_id);return r?.root===root&&(!scope||row.path===scope||row.path?.startsWith(scope+'/'))&&(!from||row.at>=from)&&(!to||row.at<to)&&(!kind||row.kind===kind);}).map(row=>({id:row.id,file_id:row.file_id,at:row.at,path:row.path,target:row.target,current_path:this.byID.get(row.file_id)?.path,kind:row.kind,state:'local_'+row.state,reason:'Recent local operation; not source acceptance.'}));
  }
  inspect(id){
    const row=this.db.prepare('SELECT record FROM native_operations WHERE id=?').get(id);if(!row)throw Error('No local operation found.');
    const op=JSON.parse(row.record);
    const localPending=op.mainFirst&&!['preview','cancelled','resolved'].includes(op.state)&&(this.byID.get(op.fileKey)?.pathOperation?.id===op.id||op.kind==='tree_move'&&op.placement.stage!=='done');
    return {summary:[`Operation: ${op.id}`,`Path: ${op.path}`,op.target?`Destination: ${op.target}`:'',`Action: ${op.kind}`,`State: ${op.state}`,`Source receipt: ${op.receipt?.state||'Not received'}`,op.mainFirst?`Local placement: ${['preview','cancelled'].includes(op.state)?'not requested':op.placement?.stage||'waiting for Main'}`:'',op.mainFirst?`Local handover: ${['preview','cancelled'].includes(op.state)?'not requested':localPending?'pending':'complete'}`:'',op.placement?.error?`Local recovery: ${op.placement.error}`:'',op.reason?`Reason: ${op.reason}`:'',op.resolvedBy?`Resolved by: ${op.resolvedBy}`:''].filter(Boolean).join('\n')};
  }
  notify(r,extra={}) { return this.emit('note-sync', { root:r.root, path:r.path, binding_id:r.id, pending:r.pending, held:r.held, deleted:r.deleted, pendingTarget:r.pathOperation?.target, localRecoveryNeeded:r.localRecoveryNeeded, ...extra }); }

  async keepFolderHere({id,confirm=false}) {
    if(typeof confirm!=='boolean')throw Error('Explicit keep-in-place confirmation required.');
    const result=await this.change(async()=>{
      if(this.suspended)throw Error('Recovery capture is in progress. The saved move is preserved.');
      const load=id=>JSON.parse(this.db.prepare('SELECT record FROM native_operations WHERE id=?').get(id)?.record||'null');
      const op=load(id);if(!op)throw Error('No saved folder operation found.');
      if(op.state==='cancelled'&&op.cancellation?.mode==='keep_original_folder')return {status:'already_cancelled',can_cancel:false,summary:this.inspect(id).summary};
      const r=this.byID.get(op.fileKey);
      const untouched=v=>v.kind==='rename'&&v.directory&&v.mainFirst&&v.placement?.stage==='waiting'&&!v.placement.external&&!v.receipt;
      if(op.state!=='held'||!invalidFolderDestination(op)||!untouched(op)||!op.request||!r||r.deleted||r.treeOperation||r.localRecoveryNeeded||!r.directory||savedRoot(op)!==r.root||r.path!==op.path||r.localPath!==op.placement.from||!this.recordAvailable(r)){
        if(confirm)throw Error('This move cannot be safely cancelled in place. Its request and files remain preserved.');
        return {can_cancel:false,summary:this.inspect(id).summary};
      }
      const binding=this.boxes.identity(r.root,r.box_id,r.box_key);
      const related=this.db.prepare("SELECT record FROM native_operations WHERE file_id=? AND state NOT IN ('accepted','resolved','cancelled') ORDER BY seq").all(r.id).map(row=>JSON.parse(row.record));
      const cancelled=related.filter(v=>untouched(v)&&v.path===op.path&&v.target===op.target&&savedRoot(v)===r.root);
      if(!cancelled.some(v=>v.id===r.pathOperation?.id))throw Error('The current folder request changed. Review it again.');
      for(const v of cancelled){
        this.boxes.identity(r.root,v.box_id,v.box_key);
        if(v.request&&(v.request.root!==r.root||v.request.path!==op.path||v.request.target!==op.target||v.request.kind!=='rename'||!v.request.directory||v.request.file_id!==op.request.file_id||v.request.generation!==op.request.generation))throw Error('A saved duplicate has different source bindings. All requests remain preserved.');
      }
      const before=await lstat(await this.local.resolve(r.localPath));
      if(!before.isDirectory()||`${before.dev}:${before.ino}`!==r.diskIdentity)throw Error('The local folder identity changed. No cancellation was applied.');
      let rejected=false;
      try{await this.remote.json('note',binding,{method:'POST',body:op.request});}
      catch(error){if(error.status===422&&error.code==='files.note_invalid_operation')rejected=true;else throw error;}
      if(!rejected)throw Error('Main did not confirm permanent rejection. The move remains preserved for review.');
      const source=(await this.remote.json('note',{...binding,path:r.path,directory:true})).data;
      if(!source.exists||source.root!==r.root||source.path!==r.path||source.file?.entry_kind!=='directory'||source.file.file_id!==op.request.file_id||source.generation!==op.request.generation)throw Error('Main no longer has the same original folder. No cancellation was applied.');
      const summary=[this.inspect(id).summary,`Keep folder: ${r.path}`,`Invalid move requests to cancel: ${cancelled.length}`,`Other saved operations preserved: ${related.length-cancelled.length}`].join('\n');
      if(!confirm)return {can_cancel:true,summary};
      const after=await lstat(await this.local.resolve(r.localPath));
      if(!after.isDirectory()||`${after.dev}:${after.ino}`!==r.diskIdentity||!this.recordAvailable(r))throw Error('The local folder changed during review. No cancellation was applied.');
      const remaining=related.filter(v=>!cancelled.some(c=>c.id===v.id));
      const at=new Date().toISOString();
      const beforeRecord=structuredClone(r);
      try{this.transaction(()=>{
        for(const v of cancelled){
          v.cancellation={mode:'keep_original_folder',at,anchor:id,source,previousState:v.state,previousReason:v.reason};
          v.state='cancelled';v.reason='Cancelled by explicit keep-in-place review; original folder and saved edits preserved.';this.saveOp(v);
        }
        delete r.pathOperation;r.source=source;r.pending=remaining.length>0;if(remaining.length)r.lastOperation=remaining.at(-1).id;r.held=remaining.some(v=>['held','conflict'].includes(v.state))||r.externalText!==undefined;this.persist(r);
      });}catch(error){Object.assign(r,beforeRecord);throw error;}
      this.notify(r,{operation_id:id});this.startWatch();
      return {status:'cancelled',cancelled:cancelled.map(v=>v.id),preserved:remaining.map(v=>({id:v.id,kind:v.kind,state:v.state})),path:r.path};
    });
    if(confirm)this.pump();return result;
  }

  async finishPath(r, op) {
    const previousPath = op.path;
    const notifyCurrent = extra => {
      const current = this.get(r.root, r.path);
      if (!current || current === r) return this.notify(r, extra);
    };
    const check = () => {
      const { binding, registered } = this.noteSaveBinding(op, r);
      const saved = op.placement?.binding;
      const receipt = op.request && saveReceipt(op.receipt, op, binding, op.base);
      const destination = op.kind === 'rename' && this.get(r.root, op.target);
      if (this.byID.get(op.fileKey) !== r || (!r.deleted && this.get(r.root, r.path) !== r) || !this.recordAvailable(r) || !this.matchesNotePlacement(r, op) ||
          r.treeOperation || r.retainedProject || this.lifecycle?.blocked(r.path, r.root) ||
          (r.deleted && (op.kind !== 'delete' || op.placement.stage !== 'done')) || (destination && destination !== r) ||
          (r.path !== previousPath && (r.path !== op.target || op.placement.stage !== 'done')) ||
          (saved && (saved.box_id !== (registered.box_id ?? null) || saved.box_key !== (registered.box_key ?? null))) ||
          !receipt?.note || r.source?.base_id !== receipt.note.base_id || r.source.exists !== receipt.note.exists || !sameNoteIdentity(r.source, receipt.note)) {
        throw Error('The saved move receipt or local binding changed. Main acceptance and local files are preserved for review.');
      }
    };
    try {
      check();
      if (!op.placement.external && op.placement.stage !== 'done') {
        op.placement.identity ??= r.diskIdentity;
        if (!op.placement.identity) throw Error('The original local file identity is unavailable. Main accepted; local files were preserved.');
      }
      if (op.directory && op.placement.stage !== 'done') {
        const children = await this.local.list(op.placement.from).catch(error => { if (error.code !== 'ENOENT') throw error; return { entries: [] }; });
        if (children.entries.some(entry => !this.records.get(key(r.root, this.relativePath(r.root,entry.relative_path)))?.deleted)) throw Error('New local children need review. Main accepted; the local folder was preserved.');
      }
      check();
      await placeAcceptedPath(this.local, path.join(this.directory, 'local-recovery'), op, async () => { check(); this.saveOp(op); });
      check();
      if (op.kind === 'rename') {
        this.records.delete(key(r.root, r.path));
        r.path = op.target; r.localPath = op.placement.to;
        this.records.set(key(r.root, r.path), r);
        const disk = r.directory ? null : await this.local.read(r.localPath);
        check();
        if (disk && disk.text !== r.text) {
          if(disk.base===r.diskHash)await this.materialize(r);
          else {
            r.externalText = disk.text;
            throw Error('Main accepted the move; a concurrent local edit is preserved at its new path and needs review.');
          }
        }
        this.watchLocal(r);
      } else r.deleted = true;
      if (r.deleted && this.records.get(key(r.root, r.path)) === r) this.records.delete(key(r.root, r.path));
      // Keep pathOperation durable until the external draft owner acknowledges
      // handover. Restart can replay this even after the working path changed.
      check();
      await notifyCurrent({ previousPath, operation_id: op.id, pathAccepted: true });
      check();
      delete op.placement.error;
      const completed = { ...r, pending: r.lastOperation !== op.id, held: false };
      delete completed.pathOperation; delete completed.localRecoveryNeeded; delete completed.localAbsence;
      this.transaction(() => { this.saveOp(op); this.persist(completed); });
      delete r.pathOperation; delete r.localRecoveryNeeded; delete r.localAbsence;
      Object.assign(r, completed);
      notifyCurrent({ operation_id: op.id, pathAccepted: true });
      this.startWatch();
    } catch (error) {
      if (this.byID.get(op.fileKey) !== r || r.pathOperation?.id !== op.id) return;
      if (op.placement) op.placement.error = error.message;
      r.localRecoveryNeeded = error.message; r.held = true; r.pending = true;
      this.transaction(() => { this.saveOp(op); this.persist(r); });
      notifyCurrent({ operation_id: op.id, pathAccepted: true });
    }
  }

  async materialize(r, expectedDisk) {
    if (r.deleted) return; // Retained bytes/history are not silently unlinked.
    const parts = normalize(r.localPath).split('/'); let directory = this.root;
    for (const part of parts.slice(0,-1)) {
      directory = path.join(directory,part);
      await mkdir(directory,{mode:0o700}).catch(e=>{if(e.code!=='EEXIST')throw e;});
      if (!(await lstat(directory)).isDirectory() || (await lstat(directory)).isSymbolicLink()) throw Error('Unsafe local parent.');
    }
    if (r.directory) {
      const target=path.join(directory,parts.at(-1)); await mkdir(target,{mode:0o700}).catch(e=>{if(e.code!=='EEXIST')throw e;});
      if (!(await lstat(target)).isDirectory() || (await lstat(target)).isSymbolicLink()) throw Error('Unsafe local folder.');
      const info=await lstat(target);r.diskIdentity=`${info.dev}:${info.ino}`;this.persist(r);return;
    }
    const destination=path.join(directory,parts.at(-1)), temporary=path.join(directory,`.loom-${randomUUID()}.tmp`);
    const info=await lstat(destination).catch(e=>{if(e.code!=='ENOENT')throw e;});
    if(info && (!info.isFile()||info.isSymbolicLink()))throw Error('Unsafe local note.');
    const before=info?await this.local.read(r.localPath):null;
    if(expectedDisk&&(!before||before.base!==expectedDisk.base||before.entry.revision!==expectedDisk.entry.revision))throw Error('The local working copy changed during refresh.');
    if(before?.text===r.text){r.diskHash=before.base;const info=await lstat(destination);r.diskIdentity=`${info.dev}:${info.ino}`;this.persist(r);return;}
    if(before&&before.text!==r.text&&before.base!==r.diskHash){
      r.externalText=before.text;r.held=true;if(!expectedDisk)this.persist(r);
      throw Error('An external local edit was preserved. Review it before replacing either version.');
    }
    const file=await open(temporary,'wx',0o600);
    try { await file.writeFile(r.text,'utf8'); await file.sync(); } finally { await file.close(); }
    if(before){
      const current=await this.local.read(r.localPath);
      if(current.base!==before.base||expectedDisk&&current.entry.revision!==before.entry.revision)throw Error('The local note changed during materialization. Both the journal and local bytes are preserved.');
    }
    if(!before){
      // link is a no-replace publication; a newly arrived external destination
      // must not be overwritten by an earlier absent-path observation.
      await link(temporary,destination);await unlink(temporary);
    }else{
      const retained=path.join(this.directory,'local-recovery');await mkdir(retained,{mode:0o700,recursive:true});
      const saved=path.join(retained,`${r.id}-${randomUUID()}.txt`);
      // Atomically displace, retain and inspect the actual current inode. Never
      // use an unconditional rename over a destination an external editor can
      // replace between checks. Publication then uses no-replace link.
      await rename(destination,saved);
      const capturedInfo=await lstat(saved);
      const captured=capturedInfo.isFile()?await readFile(saved,'utf8'):undefined;
      if(captured===undefined||digest(Buffer.from(captured))!==before.base||expectedDisk&&(capturedInfo.ino!==info.ino||capturedInfo.dev!==info.dev)){
        await link(saved,destination).catch(e=>{if(e.code!=='EEXIST')throw e;});
        if(captured!==undefined)r.externalText=captured;
        r.held=true;if(!expectedDisk)this.persist(r);
        throw Error('A racing external edit was retained. Review it before saving over either version.');
      }
      await link(temporary,destination);await unlink(temporary);
    }
    r.diskHash=digest(Buffer.from(r.text));const placed=await lstat(destination);r.diskIdentity=`${placed.dev}:${placed.ino}`;this.persist(r);
  }

  watchLocal(r) {
    if (r.directory || !this.recordAvailable(r)) return;
    const parent = path.posix.dirname(r.localPath);
    if (this.watchers.has(parent)) return;
    if (this.watchers.size >= 1024) {this.emit('sync-error',{error:'Local watch capacity reached. Additional files remain saved; refresh them explicitly.'});return;}
    const watcher=watch(path.join(this.root,parent),{persistent:false},(_event,name)=>{
      if(!name||name.startsWith('.'))return;
      if(this.suspended)return;
      const target=this.get(r.root,this.relativePath(r.root,path.posix.join(parent,name)));
      if(!target||target.treeOperation||target.retainedProject)return;
      void this.change(async()=>{
        const disk=await this.local.read(target.localPath).catch(()=>null);
        if(disk && disk.text!==target.text&&!target.held&&!target.pathOperation&&!target.retainedProject){this.queue(target,'edit',disk.text);this.notify(target);this.pump();}
      }).catch(e=>this.emit('sync-error',{error:e.message}));
    });
    watcher.on('error',()=>{watcher.close();this.watchers.delete(parent);});this.watchers.set(parent,watcher);
  }

  async adopt(root, relative, { absent = false, directory = false } = {}) {
    relative=normalize(relative);
    const binding=this.boxes.identity(root);
    if(!directory&&!editable(relative))throw Error('This is not a supported writable note.');
    const existing=this.get(root,relative);if(existing)return existing;
    if(this.records.size>=100000)throw Error('Local working-set entry capacity reached. Existing files and pending edits remain preserved.');
    const {data:source}=await this.remote.json('note',{...binding,path:relative,...(directory?{directory:'true'}:{})});
    if(!source?.file?.file_id||!source.base_id||!source.generation||source.path!==relative||source.root!==root)throw Error('Main returned an incomplete source base.');
    validateText(source.text);
    if(absent===source.exists)throw Error(absent?'The destination already exists.':'The source note is missing.');
    const record={id:randomUUID(),...binding,path:relative,localPath:this.localPath(root,relative),text:source.text,directory,source,pending:false,held:false};
    return this.change(async()=>{
      if(this.suspended)throw Error('Recovery capture is in progress. Reopen the file shortly.');
      const concurrent=this.get(root,relative);if(concurrent)return concurrent;
      if(this.records.size>=100000)throw Error('Local working-set entry capacity reached. Existing files are preserved.');
      if(this.workingBytes+Buffer.byteLength(record.text)>MAX_WORKING_BYTES)throw Error('Local working-set text budget reached (256 MiB). Existing files and pending edits remain preserved.');
      this.persist(record);this.records.set(key(root,relative),record);this.byID.set(record.id,record);this.workingBytes+=Buffer.byteLength(record.text);
      await this.materialize(record);this.watchLocal(record);this.startWatch();return record;
    });
  }

  queue(r, kind, text='', target, { mainFirst = false, retryConflict = false } = {}) {
    const binding=this.boxes.identity(r.root,r.box_id,r.box_key);
    if(this.get(r.root,r.path)!==r||!this.recordAvailable(r))throw Error('The local note binding changed. Reopen the current note. Existing bytes are preserved.');
    this.lifecycle?.checkAvailable(r.path,r.root);
    if(r.retainedProject)throw Error(r.retainedProjectKind==='retain_child'?'This folder was retained in Storage. Its local copy and history remain preserved; make a separate working copy to edit it.':'This local copy belongs to an archived project. Make a separate working copy to edit it.');
    validateText(text);
    if(r.held&&!retryConflict)throw Error('This note has a conflict or held operation. Your draft is preserved; inspect its source before retrying.');
    const op={id:`desktop_${randomUUID().replaceAll('-','')}`,...binding,fileKey:r.id,kind,path:r.path,target,
      text,base:r.source,predecessor:r.pending&&!retryConflict?r.lastOperation:undefined,state:'queued',at:new Date().toISOString(),directory:r.directory};
    if (mainFirst) {
      op.mainFirst = true;
      op.placement = { from: r.localPath, ...(target ? { to: this.localPath(r.root,target) } : {}), stage: 'waiting' };
    }
    const before=structuredClone(r);
    try {
      this.transaction(()=>{
        this.workingBytes+=Buffer.byteLength(text)-Buffer.byteLength(r.text);r.text=text;r.pending=true;r.lastOperation=op.id;
        if(retryConflict)r.held=false;
        this.insertOp(op);
        if(mainFirst)r.pathOperation={id:op.id,kind,target};
        else {
          if(kind==='rename'){this.records.delete(key(r.root,r.path));r.path=target;r.localPath=this.localPath(r.root,target);this.records.set(key(r.root,target),r);}
          if(kind==='delete')r.deleted=true;
        }
        this.persist(r);
      });
    }catch(e){this.workingBytes+=Buffer.byteLength(before.text)-Buffer.byteLength(r.text);this.records.delete(key(r.root,r.path));Object.assign(r,before);this.records.set(key(r.root,r.path),r);throw e;}
    return op;
  }

  rejectedRename(r,target) {
    if(!target||r.pathOperation?.kind!=='rename'||r.pathOperation.target!==target||
       r.pathOperation.id!==r.lastOperation||r.localRecoveryNeeded||r.refreshReview||r.externalText!==undefined||
       r.localAbsence||r.text!==r.source?.text)return false;
    const saved=this.noteOperation(r.pathOperation.id);
    return saved?.state==='conflict'&&saved.receipt?.state==='conflict'&&saved.placement?.stage==='waiting'&&
      saved.request?.base_id===r.source.base_id&&this.matchesNotePlacement(r,saved);
  }

  async read(r) {
    const read=await this.local.read(r.localPath);
    return {...read,editable:!r.directory&&!r.retainedProject&&r.pathOperation?.kind!=='delete',pending:r.pending,held:r.held,pendingTarget:r.pathOperation?.target,localRecoveryNeeded:r.localRecoveryNeeded,binding_id:r.id,recoveredCopy:r.recoveredCopy};
  }
  async save(root, relative, text, expected) {
    if(this.suspended)throw Error('Recovery capture is in progress. Your editor draft is preserved; save again shortly.');
    const r=this.get(root,normalize(relative));if(!r)throw Error('Open this native local note before saving.');
    await this.change(async()=>{
      if(r.treeOperation)throw Error('This folder is moving. Your editor draft is preserved; save it again after the move completes.');
      if(r.pathOperation?.kind==='delete')throw Error('Removal is awaiting Main. Your editor draft remains preserved.');
      if(digest(Buffer.from(r.text))!==expected)throw Error('The note changed locally; your draft is preserved. Reopen it before saving.');
      const disk=await this.local.read(r.localPath);
      if(disk.base!==expected)throw Error('An external editor changed this note. Your draft is preserved.');
      this.queue(r,'edit',text);await this.materialize(r);this.notify(r);
    });
    this.pump();return {...await this.read(r),status:'saved_locally_pending_source'};
  }

  async mutate({root,box_id,target_root=root,path:relative,operation,name,target,text='',directory=false}) {
    if(this.suspended)throw Error('Recovery capture is in progress. Try the file action again shortly.');
    relative=normalize(relative);
    sameBoxRoots(root,target_root);this.boxes.identity(root,box_id);
    this.trees.assertAvailable(relative,root);
    this.lifecycle?.checkAvailable(relative,root);
    const destination=operation==='rename'?normalize(target||path.posix.join(path.posix.dirname(relative),name||'')):undefined;
    if(operation==='rename'){
      assertMovePaths(relative,destination,directory);
      this.trees.assertAvailable(destination,root);
    }
    if (directory && operation === 'rename') {
      const { data: children } = await this.remote.json('entries', { root, path: relative, limit: 1 });
      const localChildren = await this.local.list(this.localPath(root,relative)).catch(error => { if (error.code !== 'ENOENT') throw error; return { entries: [] }; });
      if (children.entries?.length || children.has_more || localChildren.entries.length) return this.trees.preview(relative, destination,{root});
    }
    let r;
    if(operation.startsWith('create_')) {
      validateText(text);
      if(operation==='create_note')name=defaultFileName(name||'');
      if(!name||name.includes('/')||name.includes('\\')||name.startsWith('.'))throw Error('Use one visible name.');
      const destination=normalize(path.posix.join(relative,name));
      this.trees.assertAvailable(destination,root);
      try{r=await this.adopt(root,destination,{absent:true,directory:operation==='create_folder'});}
      catch(error){
        if(Number.isInteger(error.status)||!/network|connect|SSH|timed out|did not respond|ECONN|socket|unavailable/i.test(error.message))throw error;
        r=await this.stageLocal(destination,{root,directory:operation==='create_folder',text:operation==='create_folder'?'':text});this.startWatch();this.pump();
        return {root,path:r.path,local_path:r.localPath,operation_id:r.lastOperation,status:'saved_locally_pending_source'};
      }
      await this.change(async()=>{this.queue(r,'edit',r.directory?'':text);await this.materialize(r);this.notify(r);});
    } else {
      r=this.get(root,relative)||await this.adopt(root,relative,{directory});
      if(r.pathOperation&&!this.rejectedRename(r,destination))throw Error('A path change is already awaiting Main or local recovery. Existing content and the request are preserved.');
      if(r.directory){
        if(r.pending&&!this.rejectedRename(r,destination))throw Error('Wait for this folder’s source receipt before changing it again.');
        const {data:children}=await this.remote.json('entries',{root,path:relative,limit:1});
        const localChildren=await this.local.list(r.localPath);
        const liveLocal=localChildren.entries.some(entry=>{
          const retained=this.records.get(key(root,this.relativePath(root,entry.relative_path)));
          return !retained?.deleted;
        });
        if(children.entries?.length||children.has_more)throw Error('Nonempty folder moves need the existing reviewed child-operation workflow. Main still reports children; no files were moved.');
        if(liveLocal)throw Error('Nonempty folder moves need the existing reviewed child-operation workflow. Local child placement or untracked content still needs attention; no files were moved.');
      }
      if(operation!=='rename'&&operation!=='trash')throw Error('Unsupported note operation.');
      if(destination)assertMovePaths(relative,destination,r.directory);
      if(destination&&this.get(root,destination))await this.refresh(destination,root);
      await this.change(async()=>{
        if(destination&&this.get(root,destination))throw Error('The destination is already in the local working set.');
        const retryConflict=this.rejectedRename(r,destination);
        if(r.pathOperation&&!retryConflict)throw Error('A path change is already pending.');
        if(destination&&[...this.records.values()].some(value=>value!==r&&value.root===root&&value.pathOperation?.target===destination))throw Error('The destination has another pending move.');
        if(destination){
          const existing=await this.local.stat(this.localPath(root,destination)).catch(error=>{if(error.code!=='ENOENT')throw error;return null;});
          if(existing)throw Error('The local destination exists. It was preserved; no move was requested.');
        }
        if(retryConflict&&!r.directory){
          const disk=await this.local.read(r.localPath);
          if(disk.base!==r.diskHash||disk.text!==r.text)throw Error('The working copy changed after the conflict. Your edit is preserved.');
        }
        const op=this.queue(r,operation==='trash'?'delete':'rename',r.text,destination,{mainFirst:true,retryConflict});
        if(r.localAbsence&&operation==='trash'){op.placement.external=true;op.placement.identity=r.diskIdentity;this.saveOp(op);}
        this.notify(r);
      });
    }
    this.startWatch();this.pump();
    return {root,path:r.path,local_path:r.localPath,target:r.pathOperation?.target,operation_id:r.lastOperation,status:r.pathOperation?'pending_main':'saved_locally_pending_source'};
  }

  pump() {
    if(this.closed||this.suspended)return this.running;
    this.requested=true;
    if(this.running)return this.running;
    this.running=(async()=>{do{this.requested=false;await this.send();}while(this.requested&&!this.closed&&!this.suspended)})()
      .catch(e=>{this.emit('sync-error',{error:e.message});this.retry();}).finally(()=>{this.running=null;});
    return this.running;
  }
  async send() {
    let cursor=0;
    for(;;){
      const rows=this.db.prepare("SELECT seq,record FROM native_operations WHERE state IN ('queued','pending') AND seq>? ORDER BY seq LIMIT 100").all(cursor);
      if(!rows.length)return;
      for(const row of rows) {
      if(this.suspended||this.closed)return;
      cursor=row.seq;
      const op=JSON.parse(row.record);
      if (!['tree_move', 'metadata_action'].includes(op.kind)) { await this.sendNote(op.id); continue; }
      let root,binding;
      try{root=savedRoot(op);binding=this.boxes.identity(root,op.box_id,op.box_key);const file=this.byID.get(op.fileKey);if(file&&(file.root!==root||!this.recordAvailable(file)))throw Error('Saved request and local file have conflicting Box replica identity.');}
      catch(error){op.state='held';op.reason=error.message;this.saveOp(op);this.emit('sync-error',{error:error.message});continue;}
      if (op.kind === 'tree_move') { await this.trees.send(op); continue; }
      if (op.kind === 'metadata_action') { await this.binary.send(op); continue; }
      }
    }
  }

  noteOperation(id) {
    const row = this.db.prepare('SELECT record FROM native_operations WHERE id=?').get(id);
    return row && JSON.parse(row.record);
  }

  noteSaveBinding(op, r) {
    const root = savedRoot(op);
    const registered = this.boxes.identity(root, op.box_id, op.box_key);
    const binding = { ...registered };
    if (r) this.boxes.identity(root, r.box_id, r.box_key);
    for (const field of ['box_id', 'box_key']) {
      if (op[field] !== undefined && r?.[field] !== undefined && op[field] !== r[field]) throw Error('Saved request and note have conflicting Box identity.');
      // The unregistered Personal alias can replay a saved binding in place.
      binding[field] ??= op[field] ?? r?.[field];
    }
    return { binding, registered };
  }

  activeNoteSave(op, r) {
    if (this.closed || this.suspended || !r?.pending || r.held || r.treeOperation || r.retainedProject ||
        r.root !== savedRoot(op) || Boolean(r.directory) !== Boolean(op.directory) ||
        !this.recordAvailable(r) || this.lifecycle?.blocked(r.path, r.root)) return false;
    const legacyDelete = r.deleted && op.kind === 'delete' && !op.mainFirst && r.lastOperation === op.id;
    if (!legacyDelete && this.get(r.root, r.path) !== r) return false;
    if (op.mainFirst && (r.path !== op.path || !this.matchesNotePlacement(r, op, true))) return false;
    // Edits queued while a request is in flight may extend its chain.
    const seen = new Set();
    for (let id = r.lastOperation; id && !seen.has(id);) {
      if (id === op.id) return true;
      seen.add(id);
      const later = this.noteOperation(id);
      if (later?.fileKey !== r.id || !['queued', 'pending'].includes(later.state)) return false;
      id = later.predecessor;
    }
    return false;
  }

  noteSaveContext(id, holdUnavailable = false) {
    const op = this.noteOperation(id);
    if (!op || !['queued', 'pending'].includes(op.state)) return;
    const r = this.byID.get(op.fileKey);
    let identity;
    try { identity = this.noteSaveBinding(op, r); }
    catch (error) {
      if (holdUnavailable) {
        op.state = 'held'; op.reason = error.message;
        this.saveOp(op); this.emit('sync-error', { error: error.message });
      }
      return;
    }
    if (!this.activeNoteSave(op, r)) return;
    return { op, r, ...identity, accepted: r.source, relative: r.path, localPath: r.localPath,
      predecessor: op.predecessor ? this.noteOperation(op.predecessor) : undefined };
  }

  currentNoteSave(context) {
    const current = this.noteSaveContext(context.op.id);
    return current && current.r === context.r && current.relative === context.relative &&
      current.localPath === context.localPath && current.accepted === context.accepted &&
      current.registered.box_id === context.registered.box_id && current.registered.box_key === context.registered.box_key &&
      current.binding.box_id === context.binding.box_id && current.binding.box_key === context.binding.box_key &&
      JSON.stringify(current.op) === JSON.stringify(context.op) &&
      JSON.stringify(current.predecessor) === JSON.stringify(context.predecessor) ? current : undefined;
  }

  matchesNotePlacement(r, op, allowDuplicate = false) {
    return op.placement && r.pathOperation && (r.pathOperation.id === op.id || allowDuplicate && invalidFolderDestination(op)) && r.pathOperation.kind === op.kind &&
      r.pathOperation.target === op.target && op.placement.from === this.localPath(r.root, op.path) &&
      (op.kind === 'rename' ? op.placement.to === this.localPath(r.root, op.target) : op.kind === 'delete' && !op.placement.to);
  }

  holdNoteSave(op, r, reason) {
    op.state = 'held';
    op.reason = reason;
    this.transaction(() => { this.saveOp(op); this.persist({ ...r, held: true }); });
    r.held = true;
    this.notify(r);
  }

  noteSaveSource(context) {
    const { op, r, binding, predecessor } = context;
    let source = op.base;
    if (op.predecessor) {
      let sameRoot;
      try { sameRoot = predecessor && savedRoot(predecessor) === binding.root; }
      catch { /* A conflicting predecessor is held below. */ }
      const sameFile = sameRoot && predecessor.fileKey === op.fileKey &&
        Boolean(predecessor.directory) === Boolean(op.directory) &&
        (predecessor.box_id === undefined || predecessor.box_id === binding.box_id) &&
        (predecessor.box_key === undefined || predecessor.box_key === binding.box_key);
      if (sameFile && ['queued', 'pending', 'held', 'conflict'].includes(predecessor.state)) return;
      const keepHere = sameFile && predecessor.state === 'cancelled' && predecessor.cancellation?.mode === 'keep_original_folder' &&
        op.kind === 'edit' && op.path === predecessor.path;
      if (keepHere) {
        source = predecessor.cancellation.source;
      } else {
        source = sameFile && predecessor.state === 'accepted' && predecessor.request &&
          saveReceipt(predecessor.receipt, predecessor, binding, predecessor.base)?.note;
      }
      const expectedPath = op.request?.path ?? (!keepHere && predecessor?.kind === 'rename' ? predecessor.target : op.path);
      if (!scopedNoteSnapshot(source, binding, expectedPath, Boolean(op.directory)) || !source.exists ||
          r.source?.base_id !== source.base_id || !sameNoteIdentity(r.source, source)) {
        this.holdNoteSave(op, r, 'The preceding source receipt does not match this saved draft. The request chain is preserved.');
        return;
      }
    }
    if (source?.base_id) return source;
    if (op.unbound && !op.request && !op.predecessor) return null;
    this.holdNoteSave(op, r, 'The saved source base is unavailable. The request and local draft are preserved.');
  }

  async sendNote(id) {
    let context = await this.change(() => {
      const current = this.noteSaveContext(id, true);
      if (!current) return;
      const { op, r, binding } = current;
      if (op.unbound && !op.base?.base_id) {
        const parent = this.get(binding.root, path.posix.dirname(op.path));
        if (parent?.held) {
          this.holdNoteSave(op, r, 'The offline parent folder needs source-owner review. This child remains saved locally.');
          return;
        }
        if (parent?.pending) return;
      }
      const source = this.noteSaveSource(current);
      if (source !== undefined) return { ...current, source };
    });
    if (!context) return;

    if (!context.source) {
      const { registered, op } = context;
      let observed, failure;
      try {
        observed = (await this.remote.json('note', { ...registered, path: op.path, ...(op.directory ? { directory: 'true' } : {}) })).data;
      } catch (error) { failure = error; }

      context = await this.change(() => {
        const current = this.currentNoteSave(context);
        if (!current) return;
        const { op, r, binding } = current;
        if (failure) { this.noteSaveFailure(op, r, failure); return; }
        const source = offlineSaveBase(observed, binding, op.path, Boolean(op.directory));
        if (!source) {
          this.holdNoteSave(op, r, 'The offline destination is now occupied or its absent base is unavailable. Local content is preserved.');
          return;
        }
        op.base = source;
        this.transaction(() => { this.saveOp(op); this.persist({ ...r, source }); });
        r.source = source;
        return { ...current, accepted: source, source };
      });
      if (!context) return;
    }

    context = await this.change(() => {
      const current = this.currentNoteSave(context);
      if (!current) return;
      const { op, r, binding } = current;
      const source = context.source;
      const request = { root: binding.root, path: source.path, operation_id: op.id, file_id: source.file?.file_id,
        base_id: source.base_id, generation: source.generation, ...(binding.root==='storage'?{box_id:binding.box_id}:{}), kind: op.kind, text: op.kind === 'edit' ? op.text : '',
        ...(op.target ? { target: op.target } : {}), directory: op.directory };
      if (!scopedNoteSnapshot(source, binding, request.path, Boolean(op.directory)) ||
          (op.request ? !matchesSaveRequest(op.request, request, binding) : !op.predecessor && source.path !== op.path)) {
        this.holdNoteSave(op, r, 'The sealed save no longer matches its saved source base. The request and local draft are preserved.');
        return;
      }
      if (!op.request) { op.request = request; this.saveOp(op); }
      return { ...current, op: this.noteOperation(op.id), source };
    });
    if (!context) return;

    let result, failure;
    try { result = (await this.remote.json('note', context.registered, { method: 'POST', body: context.op.request })).data; }
    catch (error) { failure = error; }
    await this.change(async () => {
      const current = this.currentNoteSave(context);
      if (!current) return;
      const { op, r, binding, registered } = current;
      if (failure) { this.noteSaveFailure(op, r, failure); return; }
      const receipt = saveReceipt(result, op, binding, context.source);
      if (!receipt || (receipt.state === 'accepted' && op.mainFirst && (!this.matchesNotePlacement(r, op) || invalidFolderDestination(op)))) {
        this.holdNoteSave(op, r, 'Main returned an unrelated or incomplete save receipt. The saved request and local draft are preserved.');
        return;
      }
      op.receipt = receipt;
      op.state = receipt.state;
      op.reason = receipt.reason;
      const accepted = op.state === 'accepted';
      const updated = { ...r, source: accepted ? receipt.note : r.source,
        pending: !accepted || Boolean(op.mainFirst) || r.lastOperation !== op.id,
        held: op.state === 'held' || op.state === 'conflict' };
      if (accepted && op.mainFirst) {
        op.placement.binding = { box_id: registered.box_id ?? null, box_key: registered.box_key ?? null };
        if (!op.placement.identity && !op.placement.external) op.placement.identity = r.diskIdentity;
      }
      this.transaction(() => { this.saveOp(op); this.persist(updated); });
      Object.assign(r, updated);
      if (accepted && op.mainFirst) await this.finishPath(r, op);
      else this.notify(r);
      if (op.state === 'pending') this.retry();
    });
  }

  noteSaveFailure(op, r, error) {
    if (error instanceof SyntaxError || error.message === 'Metadata page exceeded 2 MiB.') {
      this.holdNoteSave(op, r, 'Main returned unreadable save data. The saved request and local draft are preserved.');
    } else if (error.status >= 400 && error.status < 500) {
      this.holdNoteSave(op, r, error.message);
    } else {
      this.emit('sync-error', { root: r.root, error: error.message });
      this.retry();
    }
  }

  retry() {
    if(this.closed||this.retryTimer)return;
    this.retryDelay=Math.min((this.retryDelay||500)*2,30000);
    this.retryTimer=setTimeout(()=>{this.retryTimer=null;this.pump();this.startWatch();},this.retryDelay);this.retryTimer.unref?.();
  }

  async refresh(relative,root='box',stillWatching=()=>true) {
    const r=this.get(root,relative);
    if(!r||r.pending||r.pathOperation||r.treeOperation||r.refreshReview||this.closed||this.suspended||!stillWatching())return;
    if(r.retainedProject&&!r.restoreReady)return;
    const binding=this.boxes.identity(root,r.box_id,r.box_key);
    if(!this.recordAvailable(r))return;
    this.lifecycle?.checkAvailable(relative,root);
    const {source:accepted,lastOperation,text,localPath,retainedProject,restoreReady}=r;
    const current=()=>{
      if(this.closed||this.suspended||!stillWatching()||this.get(root,relative)!==r||r.path!==relative||
        r.pending||r.treeOperation||r.pathOperation||r.refreshReview||!this.recordAvailable(r)||
        r.source!==accepted||r.lastOperation!==lastOperation||r.text!==text||r.localPath!==localPath||
        r.retainedProject!==retainedProject||r.restoreReady!==restoreReady||this.lifecycle?.blocked(relative,root))return false;
      const active=this.boxes.identity(root);
      return active.box_id===binding.box_id&&active.box_key===binding.box_key;
    };
    let source, observedAbsent=false;
    try{source=(await this.remote.json('note',{...binding,path:relative,...(r.directory?{directory:'true'}:{})})).data;}
    catch(error){
      if(error.status!==404||error.code!=='files.note_not_found')throw error;
      // A missing parent prevents a Note snapshot. Verify absence through Files
      // rather than treating an unavailable membership or network as deletion.
      try{await this.remote.json('stat',{...binding,path:relative});throw error;}
      catch(statError){if(statError.status!==404||statError.code!=='files.not_found')throw error;}
      observedAbsent=true;
      source={root,path:relative,exists:false,observation:{kind:'source_path_absent',path:relative,at:new Date().toISOString()}};
    }
    await this.change(async()=>{
      if(!current())return;
      const scoped=scopedNoteSnapshot(source,binding,relative,r.directory);
      if(r.retainedProject){
        const disk=r.directory?null:await this.local.read(localPath).catch(error=>{if(error.code!=='ENOENT')throw error;return null;});
        if(!current())return;
        if(!scoped||!source.exists||!r.directory&&(!disk||disk.text!==r.text||source.text!==r.text))throw Error('Restored source and retained local copy need review. Both versions remain preserved.');
        r.source=source;delete r.retainedProject;delete r.restoreReady;this.persist(r);this.watchLocal(r);this.notify(r);return;
      }
      if(!observedAbsent&&!(scoped&&sameNoteIdentity(accepted,source))){
        if(!r.held)this.holdRefresh(r,refreshIdentityReview,source);
        if(source?.root!==root||source.path!==relative)throw Error(`Main returned an unrelated refresh source. ${refreshIdentityReview}`);
        return;
      }
      if(!source.exists){await this.retireObserved(r,source,current);return;}
      if(r.held)return;
      if(r.observation){this.holdRefresh(r,refreshIdentityReview,source);return;}
      if(r.directory)return;
      const disk=await this.local.read(localPath).catch(error=>{if(error.code!=='ENOENT')throw error;return null;});
      if(!current()||r.held)return;
      if(!disk){this.holdRefresh(r,'The local working copy is missing. Return it to its original location to review the saved versions.',source);return;}
      if(disk.text!==r.text){this.queue(r,'edit',disk.text);this.notify(r);this.pump();return;}
      validateText(source.text);
      if(source.hash===accepted.hash&&source.base_id===accepted.base_id)return;
      const updated={...r,source,text:source.text};
      try{
        // Until placement succeeds, reopening must keep the previous base and
        // avoid materializing at a path a concurrent editor may have moved.
        this.persist({...r,...refreshReviewState('The refresh stopped during local placement. Review the saved and working versions.',source)});
        await this.materialize(updated,disk);
      }catch(error){
        if(updated.externalText!==undefined)r.externalText=updated.externalText;
        this.holdRefresh(r,`${error.message} Your working copy and previous source base are preserved for review.`,source);
        return;
      }
      Object.assign(r,updated);
      this.workingBytes+=Buffer.byteLength(source.text)-Buffer.byteLength(text);
      this.notify(r,{contentChanged:true});
    });
  }

  holdRefresh(r,reason,source) {
    Object.assign(r,refreshReviewState(reason,source));
    this.persist(r);this.notify(r);this.emit('sync-error',{root:r.root,error:reason});
  }

  async review(root,relative) {
    relative=normalize(relative);
    const r=this.get(root,relative);if(!r?.held||r.directory)throw Error('This note has no reviewable text conflict.');
    const binding=this.boxes.identity(root,r.box_id,r.box_key),accepted=r.source;
    if(!this.recordAvailable(r))throw Error(refreshIdentityReview);
    const operations=this.db.prepare("SELECT record FROM native_operations WHERE file_id=? AND state<>'accepted' AND state<>'resolved' ORDER BY seq").all(r.id).map(row=>JSON.parse(row.record));
    if(operations.some(op=>op.kind!=='edit'))throw Error('Path-operation conflicts require source-owner review; no rename or removal was retried.');
    const {data:source}=await this.remote.json('note',{...binding,path:relative});
    if(!scopedNoteSnapshot(source,binding,relative,false)||!source.exists||!sameNoteIdentity(accepted,source))throw Error(r.refreshReview?.reason||refreshIdentityReview);
    validateText(source.text);
    const disk=await this.local.read(r.localPath);
    if(this.get(root,relative)!==r||r.source!==accepted||!r.held||!this.recordAvailable(r))throw Error('The saved note changed. Open the current note to review it.');
    const token=randomUUID(),review={at:Date.now(),id:r.id,root,path:r.path,last:r.lastOperation,hash:digest(Buffer.from(r.text)),diskHash:disk.base,diskText:disk.text,accepted,binding,source,covered:operations.map(op=>op.id)};
    this.reviews.set(token,review);while(this.reviews.size>8)this.reviews.delete(this.reviews.keys().next().value);
    return {token,path:r.path,local:r.text,source:source.text,sourceExists:source.exists,...(disk.text!==r.text?{external:disk.text}:{})};
  }

  async archivedRecoverySource(root,relative,project) {
    if(typeof project!=='string'||!/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/.test(project)||project.includes('..'))throw Error('Choose an exact registered project.');
    const binding=this.boxes.identity(root),box=this.boxes.get(root);
    const {data:detail}=await this.remote.api(`/v1/projects/${project}`,binding);
    const p=detail.project,a=p?.archive_state;
    if(p?.status!=='archived'||a?.phase!=='complete'||a.status!=='archived'||!a.operation_id||a.project_id!==p.project_id||p.metadata?.home_box_id!==binding.box_id||!path.posix.isAbsolute(box.root_path||''))throw Error('A completed archive in this Box is required.');
    const active=path.posix.relative(box.root_path,a.active_path||'');
    if(!active||active.startsWith('../')||!relative.startsWith(active+'/'))throw Error('This note does not belong to the archived project.');
    const {data:inspection}=await this.remote.api(`/v1/projects/${p.project_id}/archive/inspect`,binding);
    const physical=inspection.physical,payload=physical?.current_payload;
    if(physical?.project_id!==p.project_id||physical.archive_operation_id!==a.operation_id||physical.status!=='archived'||physical.evidence_status!=='verified'||payload?.root!=='storage'||typeof payload.relative_path!=='string'||normalize(payload.relative_path)!==payload.relative_path)throw Error('The current retained archive location is unverified.');
    const archivePath=normalize(payload.relative_path+'/'+relative.slice(active.length+1));
    const {data:stat}=await this.remote.json('stat',{root:'storage',path:archivePath});
    if(stat.kind!=='file'||!stat.revision)throw Error('The archived original is unavailable.');
    try{await this.remote.json('stat',{...binding,path:relative});throw Error('The old working path is occupied. Both copies remain preserved.');}
    catch(error){if(error.status!==404||error.code!=='files.not_found')throw error;}
    return {project:p.project_id,operation:a.operation_id,active,archivePath,revision:stat.revision};
  }

  async recoverArchivedNote({root='box',path:relative,target,project,token}={}) {
    relative=normalize(relative);target=normalize(target);
    const binding=this.boxes.identity(root),r=this.get(root,relative);
    if(!r||r.directory||!this.recordAvailable(r)||r.pathOperation||r.treeOperation)throw Error('Choose a retained text edit without a pending path operation.');
    if(r.recoveredCopy?.path===target)return {status:'resolved',...r.recoveredCopy};
    if(!r.held||!isEditableText(target)||target===relative)throw Error('Choose a held text file and a separate writable recovery path.');
    const pending=()=>this.db.prepare("SELECT record FROM native_operations WHERE file_id=? AND state NOT IN ('accepted','resolved','cancelled') ORDER BY seq").all(r.id).map(row=>JSON.parse(row.record));
    const check=async review=>{
      if(this.suspended)throw Error('Recovery capture is in progress. The saved edits remain preserved.');
      if(this.get(root,relative)!==r||!r.held||!this.recordAvailable(r)||r.pathOperation||r.treeOperation)throw Error('The original local binding changed. Review it again.');
      await this.lifecycle.checkDrafts(relative,binding);await this.lifecycle.checkDrafts(target,binding);
      const disk=await this.local.read(r.localPath),ops=pending();
      if(disk.text!==r.text||r.externalText!==undefined&&r.externalText!==disk.text||!ops.length||ops.some(op=>op.kind!=='edit'||savedRoot(op)!==root))throw Error('Review the separate local versions or path operations first. Nothing was replaced.');
      const proof=await this.archivedRecoverySource(root,relative,project);
      if(target===proof.active||target.startsWith(proof.active+'/'))throw Error('Recovery must not recreate the archived project.');
      const hash=digest(Buffer.from(JSON.stringify(ops)));
      if(review&&(review.id!==r.id||review.diskHash!==disk.base||review.last!==r.lastOperation||review.operationsHash!==hash||JSON.stringify(proof)!==JSON.stringify(review.proof)))throw Error('The saved edit, archive or request chain changed. Review it again.');
      return {disk,ops,proof,hash};
    };
    if(!token)return this.change(async()=>{
      const {disk,ops,proof,hash}=await check();
      const review={kind:'archived_recovery',at:Date.now(),root,path:relative,target,project,id:r.id,last:r.lastOperation,diskHash:disk.base,operationsHash:hash,proof};
      const token=randomUUID();this.reviews.set(token,review);
      return {token,path:relative,target,archivePath:proof.archivePath,edits:ops.length,summary:`Preserve the complete local note at ${target}. Keep Storage/${proof.archivePath} unchanged. Resolve ${ops.length} old requests only after the recovered note is accepted on Main.`};
    });
    const review=this.reviews.get(token);
    if(review?.kind!=='archived_recovery'||Date.now()-review.at>300000||review.root!==root||review.path!==relative||review.target!==target||review.project!==project)throw Error('Recovery review expired or belongs to another note.');
    await this.change(()=>check(review));
    let recovered=this.get(root,target);
    if(!recovered){
      await this.mutate({root,path:path.posix.dirname(target)==='.'?'':path.posix.dirname(target),name:path.posix.basename(target),operation:'create_note',text:r.text});
      recovered=this.get(root,target);
    }
    if(!recovered||recovered.text!==r.text)throw Error('The recovery destination has different content. Both versions remain preserved.');
    await this.pump();
    return this.change(async()=>{
      const {ops,proof}=await check(review);
      const row=this.db.prepare('SELECT record FROM native_operations WHERE id=?').get(recovered.lastOperation),op=row&&JSON.parse(row.record);
      if(recovered.pending||recovered.held||op?.state!=='accepted'||op.receipt?.operation_id!==op.id||op.receipt.note?.text!==r.text)return {status:'awaiting_recovery_acceptance',path:target};
      const {data:source}=await this.remote.json('note',{...binding,path:target}),disk=await this.local.read(recovered.localPath);
      if(!source.exists||source.root!==root||source.path!==target||source.file?.file_id!==op.receipt.note.file?.file_id||source.text!==r.text||disk.text!==r.text||(await this.local.read(r.localPath)).base!==review.diskHash)throw Error('Main and the recovered local copy no longer match. Old requests remain held.');
      const recovery={root,path:target,operation_id:op.id,source_base_id:source.base_id,archivePath:proof.archivePath,archiveOperation:proof.operation,at:new Date().toISOString()},before=structuredClone(r);
      try{this.transaction(()=>{
        for(const previous of ops){previous.originalState??=previous.state;previous.state='resolved';previous.resolvedBy=op.id;previous.recoveryResolution={mode:'recovered_working_copy',...recovery};this.saveOp(previous);}
        r.recoveredCopy=recovery;r.retainedProject=proof.operation;r.pending=false;r.held=false;this.persist(r);
      });}catch(error){Object.assign(r,before);for(const k of Object.keys(r))if(!(k in before))delete r[k];throw error;}
      this.reviews.delete(token);this.notify(r,{recoveredCopy:recovery});this.startWatch();return {status:'resolved',...recovery};
    });
  }

  // New local files have no authority to replace a remote destination. Their
  // absent base is acquired only on reconnect, before sealing the first request.
  async stageLocal(relative,{root='box',box_id,directory=false,text=''}={}) {
    const binding=this.boxes.identity(root,box_id);
    relative=normalize(relative);validateText(text);
    if(!relative||!directory&&!editable(relative))throw Error('Only supported text files and folders can be created locally.');
    return this.change(async()=>{
      if(this.suspended)throw Error('Recovery capture is in progress.');
      const existing=this.get(root,relative);if(existing)return existing;
      if(this.records.size>=100000||this.workingBytes+Buffer.byteLength(text)>MAX_WORKING_BYTES)throw Error('Local working-set capacity reached. The external file remains preserved.');
      const r={id:randomUUID(),...binding,path:relative,localPath:this.localPath(root,relative),directory,text,source:{...binding,path:relative},pending:false,held:false};
      this.persist(r);this.records.set(key(root,relative),r);this.byID.set(r.id,r);this.workingBytes+=Buffer.byteLength(text);
      const op=this.queue(r,'edit',directory?'':text);op.unbound=true;this.saveOp(op);
      await this.materialize(r);this.watchLocal(r);this.notify(r);this.startWatch();return r;
    });
  }

  async externalPath(r,target) {
    if(r.pending||r.held||r.treeOperation||r.pathOperation||r.retainedProject)return;
    if([...this.records.values()].some(parent=>parent.root===r.root&&parent.directory&&parent.held&&r.path.startsWith(parent.path+'/')))throw Error('An external parent-folder change needs review. Descendant source files are preserved.');
    await this.change(async()=>{
      if(r.pending||r.held||this.suspended)return;
      const old=await this.local.stat(r.localPath).catch(e=>{if(e.code!=='ENOENT')throw e;return null;});
      if(old)return;
      if(!target){
        r.localAbsence=true;r.localRecoveryNeeded='The local path is missing; an external move or removal needs review. Main was not changed. Choose Remove explicitly to confirm deletion.';this.persist(r);this.notify(r);return;
      }
      if(target){
        target=normalize(target);
        if(r.directory||this.get(r.root,target))throw Error('The external folder move or destination needs review. All local content is preserved.');
        const info=await lstat(await this.local.resolve(this.localPath(r.root,target)));
        const read=await this.local.read(this.localPath(r.root,target));
        if(`${info.dev}:${info.ino}`!==r.diskIdentity||read.base!==r.diskHash)throw Error('External move identity is not established. Local files are preserved.');
      }
      const op=this.queue(r,target?'rename':'delete',r.text,target,{mainFirst:true});
      delete r.localAbsence;
      op.placement.external=true;op.placement.identity=r.diskIdentity;this.saveOp(op);this.notify(r);
    });
    this.pump();
  }

  async retireObserved(r,source,current) {
    // Absence is a source observation, not an invented accepted edit. Save a
    // replayable placement before retiring any unchanged local projection.
    const childrenHold='The source folder is absent, but local children remain. They were preserved.';
    const waitingOnChildren=r.directory&&r.held&&r.localRecoveryNeeded===childrenHold;
    if(r.pending||r.held&&!waitingOnChildren)return;
    if(r.directory){
      const {entries}=await this.local.list(r.localPath).catch(error=>{if(error.code!=='ENOENT')throw error;return {entries:[]};});
      if(!current())return;
      if(entries.length){
        if(!waitingOnChildren){r.held=true;r.localRecoveryNeeded=childrenHold;this.persist(r);this.notify(r);}
        return;
      }
      if(waitingOnChildren){r.held=false;delete r.localRecoveryNeeded;}
    }else{
      const disk=await this.local.read(r.localPath).catch(error=>{if(error.code!=='ENOENT')throw error;return null;});
      if(!current())return;
      if(disk&&disk.text!==r.text){this.holdRefresh(r,'The source path is absent and the local copy has changed. Keep the local edit for review.',source);return;}
    }
    const id=r.observation?.id||randomUUID();
    const op=r.observation||{id,kind:'delete',mainFirst:true,state:'accepted',directory:r.directory,placement:{from:r.localPath,stage:'waiting'},sourceAbsence:source.base_id};
    r.observation=op;this.persist(r);
    try{
      const recoveryRoot=path.join(this.directory,'local-recovery');
      await placeAcceptedPath(this.local,recoveryRoot,op,async()=>this.persist(r));
      if(!r.directory){
        const retained=await new LocalFiles(recoveryRoot).read(path.relative(recoveryRoot,op.placement.retained));
        if(retained.text!==r.text){
          this.holdRefresh(r,'The local copy changed during retirement. Restore the newer bytes from local recovery to review them.',source);
          return;
        }
      }
      r.deleted=true;if(source.base_id)r.source=source;else r.observedAbsent=source.observation;this.records.delete(key(r.root,r.path));this.persist(r);this.notify(r,{sourceAbsent:true});this.startWatch();
    }catch(error){r.held=true;r.localRecoveryNeeded=error.message;this.persist(r);this.notify(r);}
  }

  async resolve(token,text) {
    validateText(text);const review=this.reviews.get(token);
    if(!review||Date.now()-review.at>300000)throw Error('Conflict review expired. Review the current versions again.');
    const r=this.get(review.root||'box',review.path);if(!r||r.id!==review.id)throw Error('The note moved. Review it again.');
    await this.change(async()=>{
      const binding=this.boxes.identity(r.root,r.box_id,r.box_key);
      if(this.get(r.root,review.path)!==r||!r.held||r.source!==review.accepted||!this.recordAvailable(r)||
        binding.box_id!==review.binding.box_id||binding.box_key!==review.binding.box_key)throw Error('The saved note changed. Open the current note to review it.');
      const disk=await this.local.read(r.localPath);
      const active=this.boxes.identity(r.root);
      if(active.box_id!==binding.box_id||active.box_key!==binding.box_key||r.lastOperation!==review.last||digest(Buffer.from(r.text))!==review.hash||disk.base!==review.diskHash)throw Error('The local note changed after review. No version was replaced.');
      const op={id:`desktop_${randomUUID().replaceAll('-','')}`,...binding,fileKey:r.id,kind:'edit',path:r.path,text,base:review.source,state:'queued',at:new Date().toISOString(),directory:false,
        resolution:{covered:review.covered,previousLocal:r.text,externalLocal:review.diskText,reviewedSourceBase:review.source.base_id,sourceObservation:r.observation}};
      this.transaction(()=>{
        for(const id of review.covered){const previous=JSON.parse(this.db.prepare('SELECT record FROM native_operations WHERE id=?').get(id).record);previous.originalState=previous.state;previous.state='resolved';previous.resolvedBy=op.id;this.saveOp(previous);}
        this.insertOp(op);
        this.workingBytes+=Buffer.byteLength(text)-Buffer.byteLength(r.text);r.source=review.source;r.text=text;r.pending=true;r.held=false;r.diskHash=disk.base;r.lastOperation=op.id;delete r.externalText;delete r.refreshReview;delete r.observation;this.persist(r);
      });
      await this.materialize(r);this.watchLocal(r);this.reviews.delete(token);this.notify(r);
    });
    this.pump();return {status:'saved_locally_pending_source'};
  }

  watchScopes() {
    const scopes=new Map();
    const add=(root,relative)=>{if(!this.available(root))return;if(!scopes.has(root))scopes.set(root,new Set());scopes.get(root).add(relative);};
    for(const r of this.records.values())if(!r.deleted&&!r.retainedProject&&!this.selections?.sourceMissing(path.posix.dirname(r.path),r.root))add(r.root,path.posix.dirname(r.path));
    for(const {root,path:relative} of this.selections?.watchScopes()||[])add(root,relative);
    return new Map([...scopes].map(([root,paths])=>[root,[...paths].sort()]));
  }
  async refreshVerifiedChanges({root}, changes, current) {
    const directories = changes.filter(change => change.kind === 'directory' && !change.present).map(change => change.path + '/');
    const records = new Set(changes.map(change => this.get(root, change.path)));
    if (directories.length) {
      for (const record of this.records.values()) {
        if (record.root === root && directories.some(prefix => record.path.startsWith(prefix))) records.add(record);
      }
    }
    const selected = [...records].filter(record => record && !record.deleted && !record.retainedProject);
    // Let the existing refresh owner confirm identity, retire clean absences and
    // hold pending operations. Replay cannot infer which two paths are a move.
    selected.sort((a,b) => b.path.length - a.path.length);
    for (const record of selected) {
      if (!current()) return;
      if (this.get(root, record.path) === record) await this.refresh(record.path, root, current);
    }
  }
  stopWatches() {
    clearTimeout(this.watchTimer);
    for(const state of this.rootWatches.values())state.controller?.abort();
    this.rootWatches.clear();
  }
  startWatch() {
    if(this.closed||this.suspended||!this.remote.request)return;
    const scopes=this.watchScopes();
    for(const root of this.watchObservations.keys())if(!scopes.has(root))this.watchObservations.delete(root);
    if([...scopes.values()].reduce((n,paths)=>n+paths.length,0)>4096){this.stopWatches();this.emit('sync-error',{error:'Live sync exceeds its 4,096-folder watch capacity. No partial coverage is claimed; pause a selection or reduce its scope.'});return;}
    for(const [root,state] of this.rootWatches)if(!scopes.has(root)){state.controller?.abort();this.rootWatches.delete(root);}
    if([...scopes].every(([root,paths])=>{const state=this.rootWatches.get(root);return state?.active&&!state.controller.signal.aborted&&state.signature===JSON.stringify(paths);}))return;
    clearTimeout(this.watchTimer);this.watchTimer=setTimeout(()=>{void this.openWatch();},100);this.watchTimer.unref?.();
  }
  async openWatch() {
    if(this.closed||this.suspended||!this.remote.request)return;
    const scopes=this.watchScopes();
    if([...scopes.values()].reduce((n,paths)=>n+paths.length,0)>4096)return;
    await Promise.all([...scopes].map(([root,paths])=>this.openRootWatch(root,paths)));
  }
  async openRootWatch(root,paths) {
    const old=this.rootWatches.get(root),signature=JSON.stringify(paths);
    if(old?.active&&!old.controller.signal.aborted&&old.signature===signature)return;
    old?.controller?.abort();
    const controller=new AbortController(),state={root,paths,controller,signature,active:true,connected:old?.connected||false,positions:old?.positions||new Map(),replayIdentity:old?.replayIdentity};this.rootWatches.set(root,state);
    const current=()=>!this.closed&&!this.suspended&&this.rootWatches.get(root)===state&&!controller.signal.aborted;
    try {
      const reconnect=!state.connected,previous=new Set(JSON.parse(old?.signature||'[]')),binding=this.boxes.identity(root);
      const canonical=values=>values.map(value=>value==='.'?'':value);
      const watched=canonical(paths),admitted=new Set(watchDirectories(paths));
      const response=await this.remote.request('watch',binding, {method:'POST',body:{root,paths},headers:shallowWatchHeaders,lane:'watch',signal:controller.signal});
      state.connected=true;
      let buffer='';const decoder=new TextDecoder();
      for await(const chunk of response){
        buffer+=decoder.decode(chunk,{stream:true});if(buffer.length>1024*1024)throw Error('Oversized watch event.');
        let end;while((end=buffer.indexOf('\n\n'))>=0){
          const frame=buffer.slice(0,end);buffer=buffer.slice(end+2);const line=frame.split('\n').find(l=>l.startsWith('data: '));if(!line)continue;
          const event=JSON.parse(line.slice(6));if(!['ready','changed'].includes(event.type))continue;
          if(event.root&&event.root!==root)throw Error('Watch notification belongs to another Box root.');
          if(!current())return;
          if(Object.hasOwn(event,'observations')&&!Array.isArray(event.paths))throw Error('Working-set observations lack a directory scope.');
          const eventPaths=watchDirectories(event.paths||paths);
          if(eventPaths.some(value=>!admitted.has(value)))throw Error('Working-set notification exceeded its directory scope.');
          this.retryDelay=0;
          const sample=event.type==='ready'?shallowWatchReady({...event,paths:canonical(eventPaths)},watched,this.watchObservations.get(root)):null;
          if(sample)state.shallow=true;
          let observed=sample?watchDirectories(sample.changed):
            event.type==='ready'&&!reconnect?paths.filter(p=>!previous.has(p)):eventPaths;
          if(!sample&&event.type==='ready'){
            this.watchObservations.delete(root);
            if(this.replayWatch){
              const verified=await this.replayWatch(state,current,controller.signal);
              if(!current())return;
              observed=observed.filter(folder=>!verified.has(folder)&&!(folder==='.'&&verified.has('')));
            }
          }
          if(event.type==='changed')for(const folder of canonical(eventPaths))this.watchObservations.get(root)?.delete(folder);
          if(observed.length)this.selections?.sourceChanged(observed,false,root);
          const changed=new Set(observed);
          const selected=changed.size?[...this.records.values()].filter(r=>r.root===root&&!r.deleted&&!r.retainedProject&&changed.has(path.posix.dirname(r.path))&&!this.selections?.covers(r.path,root)).sort((a,b)=>b.path.split('/').length-a.path.split('/').length):[];
          for(const r of selected)try{await this.refresh(r.path,root,current);}catch(e){
            const parent=path.posix.dirname(r.path);
            sample?.next.delete(parent==='.'?'':parent);
            this.emit('sync-error',{error:e.message});
          }
          if(!current())return;
          if(sample)this.watchObservations.set(root,sample.next);
          this.pump();
          const notification=state.shallow?observed:eventPaths;
          if(notification.length)this.emit('source-notification',{...binding,paths:canonical(notification)});
        }
      }
      if(!controller.signal.aborted){state.connected=false;this.retry();}
    }catch(e){if(!controller.signal.aborted){state.connected=false;this.emit('sync-error',{error:e.message});if(!(e.status>=400&&e.status<500&&![404,408,429].includes(e.status)))this.retry();}}
    finally {state.active=false;}
  }

  async close() {
    if(this.closed)return;
    this.closed=true;clearTimeout(this.retryTimer);this.stopWatches();
    for(const watcher of this.watchers.values())watcher.close();
    await this.running;await this.serial.catch(()=>{});this.db?.close();
  }
}
