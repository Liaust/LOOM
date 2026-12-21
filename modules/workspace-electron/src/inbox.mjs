import {createHash, randomUUID} from 'node:crypto';
import {constants} from 'node:fs';
import {mkdir, open, realpath, unlink} from 'node:fs/promises';
import path from 'node:path';
import {sourceFingerprint} from './copy-review.mjs';
import {ensureAttachmentDirectory} from './upload-directories.mjs';
import {isBoxRef} from './box-roots.mjs';

const directory = 'Documents/Inbox';
const limit = 64 * 1024 * 1024;
const idPattern = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/;
const draftID = sheet => sheet === true ? 'draft:task' : 'draft';
const blank = () => ({root:'', box_id:'', content:'', taskTitle:'', task:false, attachments:[]});

export class DesktopInbox {
  constructor({db, remote, uploads, boxes, staging, connected, changed}) {
    Object.assign(this,{db, remote, uploads, boxes, staging, connected, changed});
    this.owner = JSON.stringify([remote.host, remote.remoteSocket]);
    db.exec(`CREATE TABLE IF NOT EXISTS desktop_inbox(owner TEXT NOT NULL, id TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY(owner,id))`);
    this.get = db.prepare('SELECT value FROM desktop_inbox WHERE owner=? AND id=?');
    this.put = db.prepare('INSERT OR REPLACE INTO desktop_inbox(owner,id,value) VALUES(?,?,?)');
    this.remove = db.prepare('DELETE FROM desktop_inbox WHERE owner=? AND id=?');
    this.pending = db.prepare("SELECT value FROM desktop_inbox WHERE owner=? AND length(id)=36 ORDER BY rowid");
  }

  draft(taskSheet) {
    return JSON.parse(this.get.get(this.owner,draftID(taskSheet))?.value ?? 'null') ?? blank();
  }

  publicDraft(draft = this.draft()) {
    return {...draft, attachments:draft.attachments.map(({id,name}) => ({id,name}))};
  }

  saveDraft(input) {
    const draft = this.draft(input.taskSheet);
    if (typeof input.content !== 'string' || Buffer.byteLength(input.content) > 32768 ||
        typeof input.taskTitle !== 'string' || Buffer.byteLength(input.taskTitle) > 240) {
      throw Error('Inbox supports up to 32 KiB of text and a 240-byte task title.');
    }
    const root = input.root || draft.root, box_id = input.box_id || draft.box_id;
    if (root && (!isBoxRef(root) || !box_id)) throw Error('Choose an exact Main Box.');
    const next = {...draft, root, box_id, content:input.content, taskTitle:input.taskTitle, task:input.task === true};
    next.position = input.position;
    next.detached = draft.attachments.filter(f=>input.detached?.includes(f.id)).map(f=>f.id);
    this.put.run(this.owner,draftID(input.taskSheet),JSON.stringify(next));
    return this.publicDraft(next);
  }

  async stage({source, bytes, name},taskSheet) {
    const id = randomUUID();
    name = path.basename(name ?? source ?? 'Image.png').normalize('NFC');
    if (!name || name.startsWith('.') || /[\x00-\x1f\x7f\\]/u.test(name) || Buffer.byteLength(name) > 255) {
      throw Error('Choose a visible attachment filename.');
    }
    await mkdir(this.staging,{recursive:true,mode:0o700});
    if (await realpath(this.staging) !== this.staging) throw Error('Inbox staging is unavailable.');
    const stagePath = path.join(this.staging,id);
    if (source && (!path.isAbsolute(source) || await realpath(source) !== source)) throw Error('Choose an original regular file.');
    const input = source ? await open(source,constants.O_RDONLY|constants.O_NOFOLLOW|constants.O_NONBLOCK) : null;
    const hash = createHash('sha256');
    let size = 0;
    try {
      const before = input && await input.stat({bigint:true});
      if (before && (!before.isFile() || before.size > BigInt(limit)) || !source && (!Buffer.isBuffer(bytes) || bytes.length > limit)) {
        throw Error('Select regular files up to 64 MiB.');
      }
      const output = await open(stagePath,'wx',0o600);
      try {
        if (input) {
          const buffer = Buffer.alloc(1024 * 1024);
          while (true) {
            const {bytesRead} = await input.read(buffer);
            if (!bytesRead) break;
            size += bytesRead;
            if (size > limit) throw Error('The attachment exceeded 64 MiB.');
            const part = buffer.subarray(0,bytesRead);
            hash.update(part);
            await output.writeFile(part);
          }
          if (BigInt(size) !== before.size || sourceFingerprint(before) !== sourceFingerprint(await input.stat({bigint:true}))) {
            throw Error('The source changed while staging. Choose the current file.');
          }
        } else {
          size = bytes.length;
          hash.update(bytes);
          await output.writeFile(bytes);
        }
        await output.sync();
      } finally { await output.close(); }
    } catch (error) {
      await unlink(stagePath).catch(()=>{});
      throw error;
    } finally { await input?.close(); }
    const draft = this.draft(taskSheet);
    if (draft.attachments.length >= 16) {
      await unlink(stagePath);
      throw Error('Attach up to sixteen files to one message.');
    }
    draft.attachments.push({id,name,stagePath,size,hash:'sha256:'+hash.digest('hex')});
    this.put.run(this.owner,draftID(taskSheet),JSON.stringify(draft));
    return this.publicDraft(draft);
  }

  unstage(id,taskSheet) {
    const draft = this.draft(taskSheet);
    const removed = draft.attachments.find(item => item.id === id);
    if (!removed) return this.publicDraft(draft);
    draft.attachments = draft.attachments.filter(item => item.id !== id);
    this.put.run(this.owner,draftID(taskSheet),JSON.stringify(draft));
    void unlink(removed.stagePath).catch(()=>{});
    return this.publicDraft(draft);
  }

  queue(input) {
    this.saveDraft(input);
    const draft = this.draft(input.taskSheet);
    const discarded = draft.attachments.filter(f=>draft.detached.includes(f.id));
    draft.attachments = draft.attachments.filter(f=>!draft.detached.includes(f.id));
    if (typeof input.renderedContent === 'string') draft.content = input.renderedContent;
    if (Buffer.byteLength(draft.content)>32768) throw Error('Shorten the message before saving.');
    const binding = this.boxes.identity(draft.root,draft.box_id);
    if (!binding.box_id || draft.task && !draft.taskTitle.trim() ||
        !draft.content.trim() && !draft.attachments.length && !draft.task) {
      throw Error('Choose a Main Box and add a message, attachment or shared task title.');
    }
    const id = randomUUID();
    const record = {...draft,id,payload:{
      id,root:draft.root,box_id:draft.box_id,content:draft.content,sent_at:new Date().toISOString(),
      uploads:draft.attachments.map(item => 'desktop_upload_'+item.id),
      ...(draft.task ? {task_title:draft.taskTitle} : {}),
      ...(draft.task && input.shareTaskBody === true ? {share_task_body:true} : {})
    }};
    const replacement = {...blank(),root:draft.root,box_id:draft.box_id};
    this.db.exec('SAVEPOINT inbox_queue');
    try {
      this.put.run(this.owner,id,JSON.stringify(record));
      this.put.run(this.owner,draftID(input.taskSheet),JSON.stringify(replacement));
      this.db.exec('RELEASE inbox_queue');
    } catch (error) {
      this.db.exec('ROLLBACK TO inbox_queue; RELEASE inbox_queue');
      throw error;
    }
    for (const file of discarded) void unlink(file.stagePath).catch(()=>{});
    void this.pump();
    return this.publicDraft(replacement);
  }

  rows() { return this.pending.all(this.owner).map(({value}) => JSON.parse(value)); }

  pump(retry = false) {
    if (!this.connected()) return this.running;
    if (this.running) { this.again = true; return this.running; }
    this.running = this.deliver(retry).finally(() => {
      this.running = null;
      this.changed();
      if (this.again) { this.again = false; void this.pump(); }
    });
    return this.running;
  }

  async deliver(retry) {
    for (const record of this.rows()) {
      if (!this.connected()) return;
      if (record.held && !retry) continue;
      try {
        const binding = this.boxes.identity(record.root,record.box_id);
        for (const attachment of record.attachments) {
          const uploadID = 'desktop_upload_'+attachment.id;
          let saved;
          try { saved = this.uploads.get(uploadID); } catch { /* No upload was queued yet. */ }
          if (!saved) {
            const folder = directory+'/'+record.id;
            for (const [index,destination] of ['Documents',directory,folder].entries()) {
              await ensureAttachmentDirectory(this.remote,{destination:destination+'/attachment',id:uploadID+'-'+index},binding);
            }
            saved = await this.uploads.enqueueAttachment({...attachment,...binding,destination:folder+'/'+attachment.name});
          }
          if (['held','paused'].includes(saved.state)) {
            await this.uploads.control({id:uploadID,action:'resume'});
          }
        }
        if (record.attachments.length) await this.uploads.pump();
        for (const id of record.payload.uploads) {
          const saved = this.uploads.get(id);
          if (saved.state !== 'accepted') throw Error(saved.error || 'An attachment is awaiting Main.');
        }
        const {data} = await this.remote.api('/v1/inbox',{}, {method:'POST',body:record.payload});
        if (data.id !== record.id || data.box_id !== record.box_id) throw Error('Main returned an unrelated Inbox receipt.');
        this.remove.run(this.owner,record.id);
        for (const attachment of record.attachments) await unlink(attachment.stagePath).catch(()=>{});
      } catch (error) {
        record.error = error.message;
        record.held = [400,403,409].includes(error.status);
        this.put.run(this.owner,record.id,JSON.stringify(record));
      }
    }
  }

  async request(input) {
    switch (input.action) {
      case 'staged':
      case 'draft': return this.publicDraft(this.draft(input.taskSheet));
      case 'save': return this.saveDraft(input);
      case 'send': return this.queue(input);
      case 'remove': return this.unstage(input.id,input.taskSheet);
      case 'pending': return {items:this.rows().map(({id,root,box_id,error})=>({id,root,box_id,error}))};
      case 'retry': await this.pump(true); return {};
      case 'list':
      case 'show': {
        const binding = this.boxes.identity(input.root,input.box_id);
        if (!binding.box_id || input.action === 'show' && !idPattern.test(input.id)) throw Error('Choose an exact Inbox message.');
        const route = '/v1/inbox'+(input.action === 'show' ? '/'+input.id : '');
        const {data} = await this.remote.api(route,{box_id:binding.box_id,q:input.q,cursor:input.cursor,unfiled:input.unfiled});
        return data;
      }
      default: throw Error('Unsupported Inbox action.');
    }
  }
}
