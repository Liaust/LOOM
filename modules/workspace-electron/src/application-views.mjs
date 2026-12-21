import path from 'node:path';
import {
  applicationBinding, applicationCached, applicationContentRevision, applicationRoots,
  applicationViewRef, archiveCacheKey, archiveMember, archivePage,
  cachedArchiveMember, isApplicationDescriptor, isLegacyApplicationWorkspace, memberRevision, sameApplicationBinding,
} from './application-data.mjs';
import {registeredApplicationView} from './application-watch.mjs';
import {cachedFileStream,downloadFileCopy} from './file-download.mjs';

function storedView(descriptor) {
  return applicationBinding({...descriptor,available:true});
}

export function applicationDisconnected(error) {
  return !Number.isInteger(error.status) && (
    ['ECONNRESET','ECONNREFUSED','EPIPE','ETIMEDOUT','ERR_SOCKET_CLOSED'].includes(error.code) ||
    /^(SSH disconnected|Main connection unavailable|Main did not respond within|socket hang up|Connection closed\.)/.test(error.message));
}

export class ApplicationCatalogue {
  constructor(remote,changed=async()=>{},watchChanged=()=>{}) {
    this.remote=remote;
    this.changed=changed;
    this.watchChanged=watchChanged;
    this.descriptors=new Map();
    this.routes=new Map();
    this.watchConfirmed=new WeakSet();
    this.sequence=0;
    this.online=false;
  }

  restore(values) {
    const restored=[];
    for (const value of values.filter(isApplicationDescriptor)) {
      const {desktop_ref,previous_ref,...descriptor}=value;
      if (desktop_ref!==undefined && desktop_ref!==this.present(descriptor).ref) continue;
      restored.push({...descriptor,previous_ref:desktop_ref===undefined || previous_ref===true});
    }
    this.merge(restored,{},true);
  }

  merge(values,{project='',selection={},cursor=0,more=false},restoring=false) {
    const observed=new Map();
    for (const descriptor of values) {
      const {ref}=descriptor, prior=observed.get(ref);
      if (prior && (prior.conflicted || !sameApplicationBinding(storedView(prior),storedView(descriptor)) ||
        prior.available !== descriptor.available)) {
        observed.set(ref,{...prior,available:false,conflicted:true,reason:'Conflicting application data catalogue entries.'});
      } else {
        observed.set(ref,descriptor);
      }
    }
    // Omission from a partial catalogue does not establish withdrawal.
    if (!cursor) {
      for (const [ref,descriptor] of this.descriptors) {
        if ((!project || descriptor.project_id===project) &&
          (!selection.box_id || descriptor.box_id===selection.box_id) && !observed.has(ref)) {
          if (more) this.descriptors.set(ref,{...descriptor,pending:true});
          else this.descriptors.delete(ref);
        }
      }
    }
    for (const [ref,descriptor] of observed) {
      const prior=this.descriptors.get(ref);
      const same=sameApplicationBinding(storedView(prior),storedView(descriptor));
      const previous_ref=restoring ? descriptor.previous_ref : Boolean(same && prior.previous_ref);
      const conflict=cursor && prior && (prior.conflicted || !same);
      const observed={...descriptor,previous_ref,pending:restoring && descriptor.pending===true,...(conflict ?
        {available:false,conflicted:true,reason:'Application data identity changed during catalogue paging. Refresh the source list.'} : {})};
      this.descriptors.set(ref,observed);
      if (!restoring) this.watchConfirmed.add(observed);
    }
    this.sync();
    return [...observed.keys()].map(ref=>this.present(this.descriptors.get(ref)));
  }

  sync() {
    this.routes.clear();
    for (const descriptor of this.descriptors.values()) {
      const view=storedView(descriptor);
      if (!view) continue;
      this.routes.set(applicationViewRef(view),descriptor);
      if (descriptor.previous_ref) this.routes.set(descriptor.ref,descriptor);
    }
    this.remote.setApplicationViews([...this.descriptors.values()]);
    this.watchChanged();
  }

  present(descriptor) {
    const {previous_ref,pending,conflicted,...source}=descriptor;
    const view=storedView(descriptor);
    return view ? {...source,ref:applicationViewRef(view)} : {...source,available:false};
  }

  roots() { return [...this.descriptors.values()].map(descriptor=>this.present(descriptor)); }
  savedRoots() {
    return [...this.descriptors.values()].map(descriptor=>({...descriptor,desktop_ref:this.present(descriptor).ref}));
  }

  workspaceChanged() {
    this.sequence++;
    // Drop bindings that lost their registered owner before the catalogue
    // request. A later successful observation can establish a new binding.
    for (const [ref,descriptor] of this.descriptors) {
      if (descriptor.available===false) continue;
      try { this.remote.applicationView(ref); }
      catch { this.descriptors.set(ref,{...descriptor,available:false}); }
    }
    this.sync();
  }

  disconnect() {
    if (!this.online) return;
    this.online=false;
    this.watchChanged();
  }

  async read({project='',cursor=0,selection={}}={}) {
    cursor=Number(cursor);
    if(!Number.isSafeInteger(cursor)||cursor<0)throw Error('Invalid application data catalogue cursor.');
    const sequence=++this.sequence;
    if (!Object.keys(selection).length && !isLegacyApplicationWorkspace(this.remote.boxes)) selection={all_boxes:true};
    let page;
    try { page=await applicationRoots(this.remote,{project,cursor,selection}); }
    catch(error) {
      if(sequence===this.sequence && applicationDisconnected(error))this.disconnect();
      throw error;
    }
    if (sequence!==this.sequence) throw Error('Application data catalogue refreshed. Retry the source list.');
    this.online=true;
    const roots=this.merge(page.roots,{project,selection,cursor,more:Boolean(page.next_cursor)});
    await this.changed();
    if (sequence!==this.sequence) throw Error('Application data catalogue refreshed. Retry the source list.');
    return {...page,roots};
  }

  has(ref) { return this.routes.has(ref); }

  watchDirectory(ref, relative) {
    const descriptor = this.routes.get(ref);
    return Boolean(descriptor && !(descriptor.format === 'zotero-webdav' &&
      relative.split('/').some(part => /\.zip$/i.test(part))));
  }

  watchView(ref, paths = []) {
    const descriptor = this.routes.get(ref);
    if (!this.online || !descriptor || !this.watchConfirmed.has(descriptor) ||
        descriptor.pending || descriptor.available !== true ||
        paths.some(relative => !this.watchDirectory(ref, relative))) return null;
    let view;
    try { view = this.remote.applicationView(descriptor.ref); }
    catch { return null; }
    return registeredApplicationView(view) && applicationViewRef(view) === ref ? view : null;
  }

  observation(view) { return this.descriptors.get(view.root); }

  async confirm(view,observation) {
    this.remote.assertApplicationView(view);
    const current=this.observation(view);
    if (!current?.pending) return;
    if(current!==observation)throw Error('The application catalogue refreshed during the read. Reopen this file.');
    const confirmed={...current,pending:false};
    this.descriptors.set(view.root,confirmed);
    this.watchConfirmed.add(confirmed);
    this.sync();
    await this.changed();
    this.remote.assertApplicationView(view);
  }

  async withdraw(view,error) {
    if (this.remote.applicationViews.get(view.root)!==view) return;
    this.descriptors.set(view.root,{...this.descriptors.get(view.root),available:false,reason:error.message});
    // A catalogue response requested before the denial cannot restore the binding.
    this.sequence++;
    this.sync();
    await this.changed();
  }

  file(cache,ref,relative,expected={}) {
    const descriptor=this.routes.get(ref);
    if (!descriptor) throw Error('The selected application data view is no longer available. Reopen its source.');
    const view=this.remote.applicationView(descriptor.ref);
    const {box_id,box,box_key,view_revision,project_id,all_boxes}=expected;
    this.remote.applicationQuery(view,{root:view.root,box_id,box,box_key,view_revision,project_id,all_boxes},{});
    return new ApplicationFile(this,cache,descriptor,view,relative);
  }
}

class ApplicationFile {
  constructor(catalogue,cache,descriptor,view,relative) {
    this.catalogue=catalogue;
    this.remote=catalogue.remote;
    this.cache=cache;
    this.descriptor=descriptor;
    this.view=view;
    this.relative=relative;
    this.cacheRoot=applicationViewRef(view);
  }

  assert() { this.remote.assertApplicationView(this.view); }

  needsConfirmation() { return this.catalogue.observation(this.view)?.pending===true; }

  assertCached() {
    this.assert();
    if(this.needsConfirmation())throw Error('Confirm this application view on Main before using its retained copies.');
  }

  async read(action) {
    this.assert();
    try {
      const result=await action();
      try { this.assert(); }
      catch (error) { result?.destroy?.(); throw error; }
      return result;
    } catch (error) {
      if (applicationDisconnected(error)) this.catalogue.disconnect();
      if (['files.root_not_found','files.root_changed','files.application_private','files.application_unavailable','files.access_denied'].includes(error.code) ||
          [401,403].includes(error.status)) await this.catalogue.withdraw(this.view,error);
      throw error;
    }
  }

  async json(endpoint,query={}) {
    const observation=this.catalogue.observation(this.view);
    const result=await this.read(()=>this.remote.json(endpoint,{...query,root:this.view.root,path:this.relative},{view:this.view}));
    await this.catalogue.confirm(this.view,observation);
    return result;
  }

  content(options={}) {
    return this.read(()=>this.remote.content(this.view.root,this.relative,{...options,view:this.view}));
  }

  cached(revision,member) {
    this.assertCached();
    const relative=member ? archiveCacheKey(this.relative,member) : this.relative;
    return applicationCached(this.cache,this.view,member ? this.cacheRoot+':member' : this.cacheRoot,relative,revision);
  }

  async stat() { return (await this.json('stat')).data; }

  async open(offline) {
    if (!offline) {
      try {
        const metadata=await this.stat();
        return {metadata,cached:this.cached(metadata.revision),offline:false};
      } catch (error) {
        if (!applicationDisconnected(error)) throw error;
      }
    }
    const cached=this.cached();
    if (!cached) throw Error('This application file is not cached for the selected view. Reconnect to Main to open it.');
    const metadata={kind:'file',name:path.posix.basename(this.relative),relative_path:this.relative,
      size:cached.size,revision:cached.revision,modified_at:cached.modifiedAt};
    return {metadata,cached,offline:true};
  }

  fetch(metadata) {
    return this.read(()=>this.cache.fetch(this.cacheRoot,this.relative,metadata,
      async()=>applicationContentRevision(await this.content(),metadata.revision)));
  }

  async archivePage() {
    const observation=this.catalogue.observation(this.view);
    const result=await this.read(()=>archivePage(this.remote,this.view.root,this.relative,{view:this.view}));
    await this.catalogue.confirm(this.view,observation);
    return result;
  }

  async member(selection,offline) {
    const open=async offline=>{
      if(offline)this.assertCached();
      const observation=this.catalogue.observation(this.view);
      const result=await this.read(()=>cachedArchiveMember(this.remote,this.cache,this.view.root,this.relative,selection,
        {offline,view:this.view}));
      if(!offline)await this.catalogue.confirm(this.view,observation);
      this.assertCached();
      return result;
    };
    try { return await open(offline); }
    catch (error) {
      if (offline || !applicationDisconnected(error)) throw error;
      return open(true);
    }
  }

  async memberMetadata(selection,offline,{allowOffline=true}={}) {
    const member=archiveMember(selection), revision=memberRevision(member.archiveRevision,member.id);
    if (!offline) {
      try {
        const page=await this.archivePage();
        if (!page.entries.some(entry=>entry.member.id===member.id && entry.member.name===member.name &&
          entry.member.archiveRevision===member.archiveRevision)) throw Error('The selected attachment changed. Refresh its source archive.');
        return {revision};
      } catch (error) {
        if (!allowOffline || !applicationDisconnected(error)) throw error;
      }
    }
    if (!this.cached(revision,member)) throw Error('This attachment is not cached. Reconnect to Main to open it.');
    return {revision};
  }

  async verify(metadata,member) {
    const current=member ? await this.memberMetadata(member,false,{allowOffline:false}) : await this.stat();
    if (current.revision!==metadata.revision) throw Error('Source changed during download. No copy was published.');
  }

  exportCopy({output,metadata,cached,offline,member,verifyDestination}) {
    this.assertCached();
    return downloadFileCopy({output,metadata,
      load:async()=>{
        this.assertCached();
        return cached ? cachedFileStream(cached.diskPath) : applicationContentRevision(await this.content(),metadata.revision);
      },
      verify:offline ? undefined : ()=>this.verify(metadata,member),
      verifyDestination:async destination=>{
        await verifyDestination(destination);
        this.assertCached();
      }});
  }
}
