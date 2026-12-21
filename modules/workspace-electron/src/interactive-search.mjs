import path from 'node:path';
import {isBoxRef} from './box-roots.mjs';

const within=(file,scope)=>!scope||file===scope||file.startsWith(scope+'/');
const exactID=(value,prefix)=>typeof value==='string'&&value.startsWith(prefix+'_')&&/^[0-7][0-9A-HJKMNP-TV-Z]{25}$/i.test(value.slice(prefix.length+1));
const scopedPDFPage=hit=>hit.content==='indexed_text'&&hit.passage_followup&&/\.pdf$/i.test(hit.path)&&
  Number.isSafeInteger(hit.pdf_page)&&hit.pdf_page>0&&hit.pdf_page<=999999;
export function workingTextResults(records,{root,path:scope='',query},limit=60){
  const needle=query.trim().toLocaleLowerCase(),out=[];
  if(needle.length<2)return out;
  for(const record of records){
    if(record.root!==root||record.deleted||record.directory||typeof record.text!=='string'||!within(record.path,scope))continue;
    const at=record.text.toLocaleLowerCase().indexOf(needle);
    if(at<0)continue;
    const start=Math.max(record.text.lastIndexOf('\n',at)+1,at-70);
    out.push({root,relative_path:record.path,name:path.posix.basename(record.path),kind:'file',origin:'working',pending:Boolean(record.pending||record.held),excerpt:record.text.slice(start,at+needle.length+100).replace(/\s+/g,' ').trim()});
    if(out.length===limit)break;
  }return out;
}
export class InteractiveSearch{
  constructor(remote,{records,roots}){Object.assign(this,{remote,records,roots});this.controller=null;}
  cancel(){this.controller?.abort();this.controller=null;}
  local(input){return {results:workingTextResults(this.records(),input),notice:'Current working copies only'};}
  async indexed({root,path:scope='',query}){
    this.cancel();const descriptor=this.roots().find(value=>value.ref===root);
    if(root==='mac')return {results:[],notice:'Current Mac working copies only; no Main index for Mac Box.'};
    if(!descriptor||descriptor.available===false||root==='local'||descriptor.source_kind?.startsWith('application_data'))throw Error('This source has no indexed content search.');
    const selection=descriptor.box_id?{box_id:descriptor.box_id}:{},request={query,mode:'lexical',source_node_key:'main',limit:30,source_lifecycle:isBoxRef(root)?'active':'all'};
    if(isBoxRef(root)&&root!=='box'&&!descriptor.box_id)throw Error('This Box has no registered search identity.');
    if(typeof descriptor.source_path!=='string'||!path.posix.isAbsolute(descriptor.source_path))throw Error('This source has no physical search location.');
    const base=descriptor.source_path.replace(/\/+$/,'');
    request.path=scope?base+'/'+scope:base||'/';
    const controller=this.controller=new AbortController(),started=performance.now();
    const checkCurrent=()=>{
      if(controller.signal.aborted)throw Error('Search cancelled.');
      const current=this.roots().find(value=>value.ref===root);
      if(!current||current.available===false||current.box_id!==descriptor.box_id||current.box_key!==descriptor.box_key||current.source_path!==descriptor.source_path)throw Error('Search scope changed. Run the search again.');
    };
    try{
      const result=(hits,notice)=>{
        const suppressed=this.suppressed(root);
        return {results:hits.filter(hit=>within(hit.relative_path,scope)&&!suppressed.has(hit.relative_path)),ms:Math.round(performance.now()-started),notice};
      };
      // One cancelable query can share the open Files connection without
      // waiting for another SSH login. Folder reads have three other sockets.
      const options={signal:controller.signal,lane:'metadata'};
      try{
        const {data}=await this.remote.api('/v1/knowledge/notes/files/search',selection,{...options,method:'POST',body:request});
        checkCurrent();
        const hits=(data.results||[]).filter(hit=>hit.path?.startsWith(base+'/')).map(hit=>{
          const metadata=hit.content==='metadata_only';
          const location=hit.content==='indexed_text'&&typeof hit.location==='string'?hit.location:'';
          const page=scopedPDFPage(hit)?hit.pdf_page:undefined;
          const locator=page?`Indexed page ${page} · edition unverified`:/\.pdf$/i.test(hit.path)?'':location;
          const excerpt=metadata?'':[locator,hit.excerpt].filter(Boolean).join(' · ');
          const relative=hit.path.slice(base.length+1);
          const pdfCitation=page?{...hit.passage_followup,page,source_mtime:hit.pdf_source_mtime,root,path:relative,box_id:descriptor.box_id,box_key:descriptor.box_key,source_path:hit.path}:undefined;
          return {...hit,root,box_id:descriptor.box_id,relative_path:relative,name:hit.title||path.posix.basename(hit.path),kind:'file',origin:metadata?'metadata':'indexed',excerpt,pdfCitation};
        });
        return result(hits,data.notice||'Published Main index. Unpublished text is outside its coverage.');
      }catch(error){
        if(error.code!=='knowledge.notes_bm25_unavailable'||!isBoxRef(root)||Buffer.byteLength(query.trim())>160)throw error;
        checkCurrent();
        const {data}=await this.remote.json('search',{root,path:scope,query,limit:30},options);
        checkCurrent();
        const hits=(data.entries||[]).filter(hit=>hit.kind==='file'&&typeof hit.relative_path==='string').map(hit=>({...hit,root,box_id:descriptor.box_id,origin:'filename'}));
        return result(hits,'Published content search unavailable. Filename matches from the current folder.');
      }
    }finally{if(this.controller===controller)this.controller=null;}
  }
  suppressed(root){
    const paths=new Set();
    for(const value of this.records())if(value.root===root&&(value.deleted||value.pending||value.held)){
      paths.add(value.path);if(value.source?.path)paths.add(value.source.path);
    }
    return paths;
  }
  async currentPDFPage(citation,{root,path:relative,box_id,modified_at}){
    if(!citation||citation.root!==root||citation.path!==relative||citation.box_id!==box_id||
      !/\.pdf$/i.test(relative)||!Number.isSafeInteger(citation.page)||citation.page<1||citation.page>999999||
      !exactID(citation.knowledge_chunk_id,'knowledge_chunk')||!exactID(citation.knowledge_object_id,'knowledge_object')||
      !exactID(citation.knowledge_object_version_id,'knowledge_object_version')||!/^sha256:[a-f0-9]{64}$/.test(citation.source_hash)||
      !['active','archived'].includes(citation.source_lifecycle))return null;
    const indexedTime=Date.parse(citation.source_mtime), openedTime=Date.parse(modified_at);
    if(Number.isFinite(indexedTime)&&Number.isFinite(openedTime)&&indexedTime!==openedTime)return null;
    const current=()=>{
      const owner=this.roots().find(value=>value.ref===root);
      return owner&&owner.available!==false&&owner.box_id===box_id&&owner.box_key===citation.box_key&&
        typeof owner.source_path==='string'&&owner.source_path.replace(/\/$/,'')+'/'+relative===citation.source_path&&
        !this.suppressed(root).has(relative);
    };
    if(!current())return null;
    const {knowledge_chunk_id,knowledge_object_id,knowledge_object_version_id,source_hash,source_lifecycle}=citation;
    const {data}=await this.remote.api(`/v1/knowledge/notes/passages/${knowledge_chunk_id}`,{
      box_id,object_id:knowledge_object_id,version_id:knowledge_object_version_id,source_hash,source_lifecycle,require_current:true
    },{lane:'metadata'});
    if(!current()||data.historical!==false||data.pdf_page!==citation.page||data.custody?.canonical_path!==citation.source_path||
      data.knowledge_chunk_id!==knowledge_chunk_id||data.knowledge_object_id!==knowledge_object_id||
      data.knowledge_object_version_id!==knowledge_object_version_id||data.source_hash!==source_hash||data.source_lifecycle!==source_lifecycle)return null;
    // Permission and locator were rechecked. The viewer's stat token only
    // pins its reads and says nothing about equality with the indexed bytes.
    return data.pdf_page;
  }
}
