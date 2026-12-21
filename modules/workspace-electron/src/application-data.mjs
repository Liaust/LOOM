import path from 'node:path';
import {createHash} from 'node:crypto';

export const applicationRoot = ref => typeof ref==='string' && /^appdata_[A-Za-z0-9_-]{1,768}$/.test(ref);
export const applicationGroup = {ref:'application-data',label:'Application data',node:'main',read_only:true,available:true,source_kind:'application_data_group',source_path:''};
const identifier = /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/;
const isIdentifier = value => typeof value === 'string' && identifier.test(value);

export function isApplicationDescriptor(root) {
  return applicationRoot(root?.ref) && root.read_only === true && root.source_kind === 'application_data';
}

export function isLegacyApplicationWorkspace(boxes) {
  return boxes.boxes.size === 1 && !boxes.unavailable.length && !boxes.get('box')?.box_id && boxes.get('box')?.available === true;
}

export function applicationBinding(root) {
  if (!isApplicationDescriptor(root) || root.available === false ||
      typeof root.view_revision !== 'string' || !root.view_revision || root.view_revision.length > 512 ||
      (root.box_id !== undefined && !isIdentifier(root.box_id)) ||
      (root.project_id !== undefined && !isIdentifier(root.project_id)) ||
      (root.box_id && !root.project_id)) return null;
  const {ref, box_id, project_id, view_revision} = root;
  return Object.freeze({root:ref, box_id, project_id, view_revision});
}

export function sameApplicationBinding(a,b) {
  return Boolean(a && b && a.root === b.root && a.box_id === b.box_id &&
    a.project_id === b.project_id && a.view_revision === b.view_revision);
}

// The provider ref can survive a Box transfer or a new view revision.
export function applicationViewRef(view) {
  const identity=JSON.stringify([view.root,view.project_id,view.box_id,view.view_revision]);
  return 'appdata_view_'+createHash('sha256').update(identity).digest('hex');
}

export async function applicationRoots(remote,{project='',cursor=0,selection={}}={}){
  const {data}=await remote.json('application-data',{...selection,project_id:project,cursor,limit:100});
  if(!Array.isArray(data.roots)||data.roots.length>500)throw Error('Invalid application data catalogue.');
  return {...data,roots:data.roots.map(root=>{
    if(!isApplicationDescriptor(root) || project && root.project_id!==project ||
      selection.box_id && root.box_id!==selection.box_id)throw Error('Invalid application data source.');
    return {...root,parent_ref:applicationGroup.ref};
  })};
}

export function archiveMember(value){
  if(!value||typeof value.id!=='string'||!/^[A-Za-z0-9_-]{1,160}$/.test(value.id)||typeof value.name!=='string'||!value.name||value.name.length>4096||typeof value.archiveRevision!=='string'||value.archiveRevision.length>512)throw Error('Choose a listed archive member.');
  return {id:value.id,name:value.name,archiveRevision:value.archiveRevision};
}
export const archiveCacheKey=(archive,member)=>JSON.stringify({archive,member:archiveMember(member).id,revision:member.archiveRevision});
export const memberRevision=(revision,id)=>revision.replace(/"$/,'')+'-'+id+'"';

export function applicationCached(cache,view,cacheRoot,relative,revision) {
  const cached=cache.get(cacheRoot,relative,revision);
  if(cached || !view || view.box_id || !/^sha256:[a-f0-9]{64}$/.test(view.view_revision))return cached;
  // The old keys lacked Box identity. Only the single legacy workspace can
  // reuse those bytes, and the original ETag must describe this exact view.
  const retained=cache.get(view.root,relative,revision);
  return typeof retained?.revision==='string' && retained.revision.startsWith(`W/"${view.view_revision.slice(7)}-`) ? retained : null;
}

export function applicationContentRevision(response,revision) {
  if(response.headers?.etag===revision)return response;
  response.destroy();
  throw Error('The application file revision could not be verified. Reopen its source.');
}

export async function archivePage(remote,root,relative,{view}={}){
  const {data,ms}=await remote.json('archive-members',{root,path:relative},{view});
  if(view)remote.assertApplicationView(view);
  return {root,path:relative,entries:data.members.map(member=>({name:member.name,relative_path:relative,kind:'file',size:member.size,member:{id:member.id,name:member.name,archiveRevision:data.archive.revision}})),has_more:false,order:'archive',ms};
}

export async function cachedArchiveMember(remote,cache,root,archive,selection,{offline=false,view=remote?.applicationView?.(root)}={}){
  const selected=archiveMember(selection),key=archiveCacheKey(archive,selected);
  const cacheRoot=view ? applicationViewRef(view)+':member' : root;
  if(view)remote.assertApplicationView(view);
  const revision=memberRevision(selected.archiveRevision,selected.id);
  if(offline){
    const cached=applicationCached(cache,view,cacheRoot,key,revision);
    if(!cached)throw Error('This attachment is not cached. Reconnect to Main to open it.');
    return {cached,metadata:{name:path.posix.basename(selected.name),relative_path:archive,size:cached.size,revision:cached.revision},member:selected,offline:true};
  }
  const {data}=await remote.json('archive-members',{root,path:archive},{view});
  if(view)remote.assertApplicationView(view);
  if(data.archive.revision!==selected.archiveRevision)throw Error('The source archive changed. Refresh its attachment list before opening.');
  const member=data.members.find(item=>item.id===selected.id);
  if(!member||member.name!==selected.name)throw Error('The selected attachment is no longer available.');
  const metadata={name:path.posix.basename(member.name),relative_path:archive,size:member.size,revision,crc32:member.crc32,modified_at:data.archive.modified_at};
  if(metadata.size>cache.maxFileBytes||metadata.size>cache.maxBytes)throw Error('This attachment exceeds the preview cache limit. Download its original ZIP instead.');
  const cached=applicationCached(cache,view,cacheRoot,key,revision) ||
    await cache.fetch(cacheRoot,key,metadata,async()=>applicationContentRevision(
      await remote.request('archive-content',{root,path:archive,member:member.id,revision:data.archive.revision},{lane:'content',view}),revision));
  if(view)remote.assertApplicationView(view);
  return {cached,metadata,member:selected,offline:false};
}
