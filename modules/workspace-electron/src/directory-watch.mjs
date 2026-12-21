import {watch} from 'node:fs';
import {lstat} from 'node:fs/promises';
import path from 'node:path';
import {applicationRoot} from './application-data.mjs';
import {applicationWatchEvents} from './application-watch.mjs';
import {isBoxRef} from './box-roots.mjs';
import {replayDirectories,shallowWatchHeaders,shallowWatchReady,verifiedWatchPage,watchSources} from './file-watch-replay.mjs';

const within = (value, folder) => !folder || value === folder || value.startsWith(folder + '/');

const relative = value => {
  if(typeof value!=='string'||value.includes('\\')||value.includes('\0')||value.startsWith('/')||value.split('/').some(p=>p==='.'||p==='..'))throw Error('Invalid directory subscription.');
  return value.replace(/\/+$/,'');
};

// Explorer membership is independent of the downloaded Notes working set.
// Subscriptions read no payloads and never enroll, index or adopt files.
export class DirectoryWatch {
  constructor(remote,{localRoot,emit=()=>{},retryMs=500,localWatch=watch,probeMs=1250,visible=()=>true,applicationView=()=>null,applyVerified=()=>{},watchPositions,onReplayReset=()=>{}}={}){
    Object.assign(this,{remote,localRoot,emit,retryMs,localWatch,probeMs,visible,applicationView,applyVerified,watchPositions,onReplayReset});
    this.groups=new Map();this.closed=false;
  }
  setScopes(scopes){
    if(this.closed)return;
    if(!Array.isArray(scopes)||scopes.length>4096)throw Error('Too many explorer directories.');
    const grouped=new Map();
    for(const scope of scopes){
      if(typeof scope.root!=='string'||!scope.root)throw Error('Invalid explorer root.');
      if(!grouped.has(scope.root))grouped.set(scope.root,new Set());
      grouped.get(scope.root).add(relative(scope.path));
    }
    if(grouped.size>16)throw Error('Too many explorer roots.');
    for(const [root,state] of this.groups)if(!grouped.has(root)){this.stop(state);this.groups.delete(root);}
    for(const [root,values]of grouped){
      const paths=[...values].sort(),signature=JSON.stringify(paths),prior=this.groups.get(root);
      if(prior?.signature===signature)continue;
      if(prior)this.stop(prior);
      const state={root,paths,signature,failures:0,application:applicationRoot(root),view:null,positions:prior?.positions||new Map(),replayIdentity:prior?.replayIdentity,observations:prior?.observations};
      this.groups.set(root,state);
      if(!state.application)void this.open(state);
    }
    this.refreshApplications();
  }
  current(state){return !this.closed&&this.groups.get(state.root)===state;}
  stop(state){
    state.controller?.abort();
    clearTimeout(state.retry);clearTimeout(state.debounce);clearTimeout(state.probe);
    state.retry=null;state.debounce=null;state.dirty?.clear();
    for(const watcher of state.watchers||[])watcher.close();
    state.watchers?.clear();
  }
  reconnect(){
    for(const state of this.groups.values()){
      if(state.application)continue;
      this.stop(state);state.failures=0;void this.open(state);
    }
  }
  refreshApplications(){
    for(const state of this.groups.values()){
      if(!state.application)continue;
      const visible=this.visible();
      const view=this.applicationView(state.root,state.paths);
      if(view!==state.view || !visible){
        this.stop(state);
        state.controller=null;
      }
      if(view!==state.view){
        state.view=view;
        state.retired=false;
      }
      if(visible && view && !state.controller && !state.retired)void this.openApplication(state);
    }
  }
  changed(state,paths,current=()=>this.current(state)){
    if(!paths.length||!current())return;
    state.dirty??=new Set();for(const value of paths)state.dirty.add(value);
    if(!state.debounce)state.debounce=setTimeout(()=>{
      state.debounce=null;
      const paths=[...state.dirty];state.dirty.clear();
      if(current())this.emit('explorer-changed',{root:state.root,paths});
    },50);
  }
  async openApplication(state){
    const view=state.view, controller=state.controller=new AbortController();
    const current=()=>this.current(state) && state.controller===controller && !controller.signal.aborted &&
      this.visible() && this.applicationView(state.root,state.paths)===view;
    try {
      const response=await this.remote.watchApplication(view,state.paths,{signal:controller.signal});
      if(!current()){response.destroy();return;}
      for await(const paths of applicationWatchEvents(response,view,state.paths)){
        if(!current())return;
        this.changed(state,paths,current);
      }
    } catch {
      // Unsupported, withdrawn and broken streams all leave explicit refresh available.
    } finally {
      if(state.controller===controller){
        const retired=current();
        this.stop(state);
        state.controller=null;
        if(retired){
          state.retired=true;
          this.emit('explorer-watch-status',{root:state.root,error:'Application folder watch ended. Refresh the folder manually.'});
        }
      }
    }
  }
  async localDirectory(root,relative){
    let candidate=relative;
    for(;;){
      try{
        const absolute=await this.localRoot(root,candidate);
        const info=await lstat(absolute,{bigint:true});
        if(!info.isDirectory())throw Object.assign(Error('Not a directory.'),{code:'ENOTDIR'});
        return {absolute, candidate, identity:`${info.dev}:${info.ino}:${info.birthtimeNs}`, modified:info.mtimeNs};
      }catch(error){
        if(!['ENOENT','ENOTDIR'].includes(error.code)||!candidate)throw error;
        candidate=path.posix.dirname(candidate);
        if(candidate==='.')candidate='';
      }
    }
  }
  async openLocal(state,current){
    const slots=[],watchers=state.watchers=new Set();
    const failed=error=>{
      if(!current())return;
      this.stop(state);this.failed(state,error);
    };
    const bind=(slot,folder)=>{
      for(const w of slot.watches){watchers.delete(w);w.close();}
      slot.watches=[];slot.folder=folder;
      const attach=(dir,parent)=>{
        const w=this.localWatch(dir,{persistent:false},(_kind,name)=>{
          if(!current()||!watchers.has(w))return;
          if(parent&&name&&name!==path.basename(folder.absolute))return;
          this.changed(state,[slot.relative]);
        });
        slot.watches.push(w);watchers.add(w);
        w.on('error',error=>{if(watchers.has(w))failed(error);});
      };
      attach(folder.absolute,false);
      if(folder.candidate)attach(path.dirname(folder.absolute),true);
    };
    for(const relative of state.paths){
      const folder=await this.localDirectory(state.root,relative);
      if(!current())return;
      const slot={relative,watches:[]};slots.push(slot);bind(slot,folder);
    }
    if(!current())return;
    state.failures=0;this.changed(state,state.paths);

    // Native events can be lost, including when a directory is replaced.
    // Read a bounded round-robin of directory metadata, never file listings.
    let cursor=0;
    const reconcile=async()=>{
      try{
        if(current()&&this.visible()){
          for(let n=0;n<Math.min(8,slots.length);n++){
            const slot=slots[cursor++%slots.length],old=slot.folder;
            const next=await this.localDirectory(state.root,slot.relative);
            if(!current())return;
            if(old.absolute!==next.absolute||old.identity!==next.identity||old.candidate!==next.candidate){
              bind(slot,next);
            }else{
              if(old.modified===next.modified)continue;
              slot.folder=next;
            }
            this.changed(state,[slot.relative]);
          }
        }
        if(current())schedule();
      }catch(error){failed(error);}
    };
    const schedule=()=>{
      state.probe=setTimeout(reconcile,this.probeMs);state.probe.unref?.();
    };
    schedule();
  }
  async replay(state, current, signal, {consumer='explorer',onPaths=paths=>this.emit('explorer-changed',{root:state.root,paths})}={}) {
    const invalidated = new Set();
    const box = isBoxRef(state.root) && this.remote.boxes?.get(state.root);
    if (!box?.box_id || !box.node || !this.remote.watchChanges) return invalidated;
    const binding = {root:state.root,box_id:box.box_id,box_key:box.box_key};
    const identity = JSON.stringify([consumer,binding.root,binding.box_id,binding.box_key,box.node,box.root_path]);
    const stillBound = () => current() && this.remote.boxes.get(state.root) === box;
    if (identity !== state.replayIdentity) {
      state.positions.clear();
      state.replayIdentity = identity;
    }
    let catalogue;
    try {
      ({data:catalogue} = await this.remote.api('/v1/knowledge/notes/roots', {...binding,node_key:box.node,status:'active',omit_counts:true}, {signal}));
    } catch { return invalidated; }
    if (!stillBound()) return invalidated;
    const sources = watchSources(catalogue, box, state.paths);
    const keys = new Set(sources.map(source => JSON.stringify(source)));
    for (const key of state.positions.keys()) if (!keys.has(key)) state.positions.delete(key);
    for (const [collection, folder] of sources) {
      if (!stillBound()) break;
      const key = JSON.stringify([collection,folder]);
      let cursor = state.positions.get(key) || this.watchPositions?.get(identity,key) || 'start';
      let resuming = cursor !== 'start';
      try {
        // The owner retains at most four 32-change pages. A moving head can
        // leave more work for the next reconnect without starting an idle loop.
        for (let count = 0; count < 4; count++) {
          const data = await this.remote.watchChanges(binding, collection, cursor, {signal});
          if (!stillBound()) break;
          const page = verifiedWatchPage(data, collection, folder, cursor);
          if (page.status === 'pending') break;
          if (page.status === 'reset') {
            if (cursor === 'start') break;
            state.positions.delete(key);
            this.watchPositions?.set(identity,key,null);
            this.onReplayReset(state.root,page.scope_folder ?? folder);
            cursor = 'start';
            resuming = false;
            continue;
          }
          if (page.changes.length) {
            await this.applyVerified(binding, page.changes, stillBound);
            if (!stillBound()) break;
            const paths = replayDirectories(page.changes, state.paths);
            onPaths(paths);
            for (const folder of paths) invalidated.add(folder);
          }
          if (cursor !== page.next_cursor) this.watchPositions?.set(identity,key,page.next_cursor);
          cursor = page.next_cursor;
          state.positions.set(key, cursor);
          if (!page.more) {
            if (resuming && page.scope_folder !== undefined) {
              for (const path of state.paths) if (within(path==='.'?'':path,page.scope_folder)) invalidated.add(path);
            }
            break;
          }
        }
      } catch {
        // Keep the last accepted cursor. Ready still supplies shallow fallback
        // for watched directories whose changes could not be established.
      }
    }
    return invalidated;
  }
  async open(state){
    if(!this.current(state))return;
    const controller=state.controller=new AbortController();
    const current=()=>this.current(state)&&state.controller===controller&&!controller.signal.aborted;
    try{
      if(['mac','local'].includes(state.root)){
        await this.openLocal(state,current);return;
      }
      const response=await this.remote.request('watch',{root:state.root},{method:'POST',body:{root:state.root,paths:state.paths},headers:shallowWatchHeaders,lane:'explorer-watch',signal:controller.signal});
      if(!current()){response.destroy();return;}
      state.failures=0;
      let buffer='', ready=false, shallow=false;const decoder=new TextDecoder();
      for await(const chunk of response){
        if(!current())break;
        buffer+=decoder.decode(chunk,{stream:true});
        if(buffer.length>1024*1024)throw Error('Oversized explorer notification.');
        let end;
        while((end=buffer.indexOf('\n\n'))>=0){
          if(!current())return;
          const block=buffer.slice(0,end);buffer=buffer.slice(end+2);
          const data=block.split('\n').filter(line=>line.startsWith('data: ')).map(line=>line.slice(6)).join('\n');if(!data)continue;
          const event=JSON.parse(data);
          if(event.root&&event.root!==state.root)throw Error('Explorer notification changed root.');
          if(!['ready','changed'].includes(event.type)||!Array.isArray(event.paths))continue;
          const paths=event.paths.map(p=>p==='.'?'':relative(p));
          if(paths.some(p=>!state.paths.includes(p)))throw Error('Explorer notification exceeded its scope.');
          if(event.type==='ready' && !ready){
            ready=true;
            const sample=shallowWatchReady({...event,paths},state.paths,state.observations);
            if(sample){
              shallow=true;
              if(sample.changed.length)this.emit('explorer-changed',{root:state.root,paths:sample.changed});
              state.observations=sample.next;
              continue;
            }
            state.observations=undefined;
            const replayed=await this.replay(state,current,controller.signal);
            if(!current())return;
            this.changed(state,paths.filter(folder=>!replayed.has(folder)));
          }else if(event.type==='changed'){
            for(const folder of paths)state.observations?.delete(folder);
            if(shallow){
              if(paths.length)this.emit('explorer-changed',{root:state.root,paths});
            }else this.changed(state,paths);
          }
        }
      }
      if(current())this.failed(state,new Error('Explorer notification stream disconnected.'));
    }catch(error){if(current()){this.stop(state);this.failed(state,error);}}
  }
  failed(state,error){
    if(!this.current(state))return;
    this.emit('explorer-watch-status',{root:state.root,error:error.message});
    if([400,401,403,404].includes(error.status))return;
    const delay=Math.min(30000,this.retryMs*2**Math.min(state.failures++,6));
    state.retry=setTimeout(()=>{state.retry=null;void this.open(state);},delay);state.retry.unref?.();
  }
  close(){this.closed=true;for(const state of this.groups.values())this.stop(state);this.groups.clear();}
}
