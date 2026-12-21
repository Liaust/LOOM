import {savedRoot} from './box-roots.mjs';

const within=(value,parent)=>value===parent||value.startsWith(parent+'/');
const ref=value=>{if(typeof value!=='string'||!/^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/.test(value)||value.includes('..'))throw Error('Invalid project reference.');return value;};
export class ProjectLifecycle {
  constructor(notes,remote,{checkDrafts=()=>{},checkUploads=()=>{}}={}) {
    Object.assign(this,{notes,remote,checkDrafts,checkUploads});
    notes.db.exec('CREATE TABLE IF NOT EXISTS project_lifecycle (id TEXT PRIMARY KEY, record TEXT NOT NULL)');
  }
  get(id){const row=this.notes.db.prepare('SELECT record FROM project_lifecycle WHERE id=?').get(ref(id));if(!row)throw Error('Saved project review not found.');return JSON.parse(row.record);}
  save(op){this.notes.db.prepare('INSERT INTO project_lifecycle VALUES(?,?) ON CONFLICT(id) DO UPDATE SET record=excluded.record').run(op.id,JSON.stringify(op));}
  list(){return this.notes.db.prepare('SELECT record FROM project_lifecycle ORDER BY rowid DESC LIMIT 100').all().map(row=>JSON.parse(row.record));}
  blocked(relative,root='box'){
    const pathOperation=this.paths?.blocked(relative,root);if(pathOperation)return pathOperation;
    for(const row of this.notes.db.prepare('SELECT record FROM project_lifecycle').iterate()) {
      const op=JSON.parse(row.record);
      if(savedRoot(op)===root&&!['preview','complete','rejected'].includes(op.state)&&within(relative,op.boxPath))return op;
    }
  }
  checkAvailable(relative,root='box'){if(this.blocked(relative,root))throw Error('A project lifecycle operation needs review. Your local note is preserved.');}
  async checkLocal(op){
    const binding=this.notes.boxes.identity(savedRoot(op),op.box_id);
    await this.checkUploads(op.boxPath,binding);
    for(const r of this.notes.byID.values()) {
      if(r.deleted||r.root!==binding.root||!within(r.path,op.boxPath))continue;
      if(r.pending||r.held||r.pathOperation||r.treeOperation||r.externalText!==undefined||r.localAbsence)throw Error(`Resolve pending local changes in ${r.path} before ${op.kind}. No files were moved.`);
    }
  }
  async recover(id){
    return this.notes.change(async()=>{
      const op=this.get(id);if(op.state==='complete')return op;
      const binding=this.notes.boxes.identity(savedRoot(op),op.box_id);
      if(!['submitted','needs_review'].includes(op.state))throw Error('Only a previously submitted project operation can be recovered. Use Files for ordinary moves.');
      await this.checkLocal(op);
      op.state='submitted';delete op.error;this.save(op);this.notes.emit('project-lifecycle',{boxPath:op.boxPath,state:op.state,operation:op.kind,project:op.project});
      const plan=op.plan;
      try{
        const body={operation_id:plan.workspace.operation_id,plan_digest:plan.plan_digest,confirm:true};
        const {data}=await this.remote.api(`/v1/projects/${ref(op.project)}/archive/${op.kind==='restore'?'restore/':''}recover`,binding,{method:'POST',body});
        if(data.operation_id!==plan.workspace.operation_id||data.project_id!==op.project||data.plan_digest!==plan.plan_digest)throw Error('The source receipt does not match the saved project operation.');
        op.receipt=data;
        const complete=data.phase==='complete' && (op.kind!=='restore'||data.activation_state==='inactive');
        // Phase names are owned by Main. A blocked inactive restore is normal,
        // but an unknown phase is never promoted to completion.
        op.state=complete?'complete':'needs_review';
      }catch(error){op.state='needs_review';op.error=error.message;if(error.receipt?.operation_id===plan.workspace.operation_id)op.receipt=error.receipt;}
      if(op.state==='complete'&&op.kind==='archive')for(const r of this.notes.byID.values())if(!r.deleted&&r.root===binding.root&&within(r.path,op.boxPath)){r.retainedProject=op.id;this.notes.persist(r);}
      if(op.state==='complete'&&op.kind==='restore')for(const r of this.notes.byID.values())if(!r.deleted&&r.retainedProject&&r.root===binding.root&&within(r.path,op.boxPath)){r.restoreReady=op.id;this.notes.persist(r);}
      this.save(op);this.notes.emit('project-lifecycle',{boxPath:op.boxPath,state:op.state,operation:op.kind,project:op.project});this.notes.startWatch();return op;
    });
  }
}
