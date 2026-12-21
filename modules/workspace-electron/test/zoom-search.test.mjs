import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp,rm,readFile} from 'node:fs/promises';
import path from 'node:path';
import os from 'node:os';
import {InterfaceZoom,zoomFactor,zoomShortcut} from '../src/interface-zoom.mjs';
import {workingTextResults,InteractiveSearch} from '../src/interactive-search.mjs';
import {mergeSearchHits,openSearchHit} from '../src/search-results.mjs';
import {navigationIntent} from '../renderer/navigation-intent.js';

test('native app zoom handles equals/shifted/numpad plus, minus and reset without intercepting ordinary typing',()=>{
  for(const key of ['+','='])assert.equal(zoomShortcut({type:'keyDown',meta:true,key},'darwin'),'in');
  assert.equal(zoomShortcut({type:'keyDown',meta:true,shift:true,key:'+'},'darwin'),'in');
  assert.equal(zoomShortcut({type:'keyDown',meta:true,key:'-'},'darwin'),'out');
  assert.equal(zoomShortcut({type:'keyDown',control:true,key:'0'},'linux'),'reset');
  assert.equal(zoomShortcut({type:'keyDown',control:true,code:'NumpadAdd'},'linux'),'in');
  for(const value of [{type:'keyUp',meta:true,key:'+'},{type:'keyDown',key:'='},{type:'keyDown',meta:true,alt:true,key:'+'}])assert.equal(zoomShortcut(value,'darwin'),null);
  assert.equal(zoomFactor(NaN),1);assert.equal(zoomFactor(100),2);assert.equal(zoomFactor(-1),.5);
});
test('interface zoom changes native page scale and persists independently of notes and editor font',async()=>{
  const dir=await mkdtemp(path.join(os.tmpdir(),'loom-zoom-'));try{
    const file=path.join(dir,'interface.json'),set=[],zoom=await new InterfaceZoom(file).init();
    await Promise.all([zoom.change('in',{setZoomFactor:v=>set.push(v)}),zoom.change('in',{setZoomFactor:v=>set.push(v)})]);
    assert.deepEqual(set,[1.1,1.2]);assert.equal((await new InterfaceZoom(file).init()).factor,1.2);
    await zoom.change('reset');assert.deepEqual(JSON.parse(await readFile(file,'utf8')),{zoom:1});
    await assert.rejects(zoom.change('unknown'));
  }finally{await rm(dir,{recursive:true,force:true});}
});
test('working text search finds unindexed current text without opening files and respects scope/deletions',()=>{
  const docs=[{root:'box',path:'Projects/atlas/current.md',text:'An Opportunity cost'},
    {root:'box',path:'Projects/atlas-old/other.md',text:'opportunity'},
    {root:'box',path:'Projects/atlas/gone.md',text:'opportunity',deleted:true},
    {root:'mac',path:'local.md',text:'opportunity'}];
  const hits=workingTextResults(docs,{root:'box',path:'Projects/atlas',query:'opportunity'});
  assert.equal(hits.length,1);assert.equal(hits[0].origin,'working');assert.match(hits[0].excerpt,/Opportunity/);
  assert.equal(mergeSearchHits(hits,[{...hits[0],origin:'indexed'}])[0].origin,'working');
});
test('indexed search cancels superseded HTTP/SQL work and reuses the Files metadata connection',async()=>{
  const calls=[],remote={api:async(route,query,options)=>{calls.push(options);if(calls.length===1)return new Promise((resolve,reject)=>options.signal.addEventListener('abort',()=>reject(Error('cancelled'))));return {data:{results:[]}};}};
  const search=new InteractiveSearch(remote,{roots:()=>[{ref:'box',source_path:'/srv/loom/box'}],records:()=>[]});
  const old=assert.rejects(search.indexed({root:'box',query:'first'}),/cancelled/);await search.indexed({root:'box',query:'second'});await old;
  assert.equal(calls[0].signal.aborted,true);assert.deepEqual(calls.map(call=>call.lane),['metadata','metadata']);assert.equal(calls[1].body.project_ref,undefined);
});
test('indexed results do not cross source boundaries or resurrect pending/deleted paths',async()=>{
  const remote={api:async()=>({data:{results:['/srv/loom/box/Projects/a/current.md','/srv/loom/box/Projects/a/old.md','/srv/loom/box-copy/secret.md'].map(path=>({path}))}})};
  const search=new InteractiveSearch(remote,{roots:()=>[{ref:'box',source_path:'/srv/loom/box'}],records:()=>[{root:'box',path:'Projects/a/new.md',pending:true,source:{path:'Projects/a/old.md'}}]});
  const result=await search.indexed({root:'box',path:'Projects/a',query:'some query'});assert.equal(result.results.length,1);assert.equal(result.results[0].relative_path,'Projects/a/current.md');
});
const pdfPath='/srv/loom/box/Projects/unregistered/report.pdf';
const pdfPassage={
  knowledge_chunk_id:'knowledge_chunk_01ARZ3NDEKTSV4RRFFQ69G5FAV',
  knowledge_object_id:'knowledge_object_01ARZ3NDEKTSV4RRFFQ69G5FAW',
  knowledge_object_version_id:'knowledge_object_version_01ARZ3NDEKTSV4RRFFQ69G5FAX',
  source_hash:'sha256:'+'1'.repeat(64),source_lifecycle:'active'
};
const pdfResult={path:pdfPath,content:'indexed_text',location:'page:83',pdf_page:83,passage_followup:pdfPassage,excerpt:'Terms under glass'};

test('only published text matches with typed evidence carry a PDF destination',async()=>{
  const remote={api:async()=>({data:{results:[
    {...pdfResult,path:'/srv/loom/box/current.pdf',content:'metadata_only',location:'page:3',excerpt:'unrelated text'},
    pdfResult,
    {...pdfResult,path:'/srv/loom/box/heading.pdf',location:'page:9',pdf_page:undefined}
  ]}})};
  const search=new InteractiveSearch(remote,{roots:()=>[{ref:'box',source_path:'/srv/loom/box'}],records:()=>[]});
  const result=await search.indexed({root:'box',query:'current'});
  assert.deepEqual(result.results.map(({relative_path,origin,excerpt})=>[relative_path,origin,excerpt]),[
    ['current.pdf','metadata',''],['Projects/unregistered/report.pdf','indexed','Indexed page 83 · edition unverified · Terms under glass'],['heading.pdf','indexed','Terms under glass']
  ]);
  assert.deepEqual(result.results.map(hit=>hit.pdfCitation?.page),[undefined,83,undefined]);
});

test('Search opens the selected PDF page with Go IDs in ordinary and new tabs',async()=>{
  const root={ref:'box',source_path:'/srv/loom/box',box_id:'box_example',box_key:'original'};
  const response={...pdfPassage,pdf_page:83,historical:false,custody:{canonical_path:pdfPath}};
  const calls=[];
  const reader=new InteractiveSearch({api:async(route,query,options)=>{
    calls.push({route,query,options});
    if(route.endsWith('/files/search'))return {data:{results:[pdfResult]}};
    return {data:response};
  }},{roots:()=>[root],records:()=>[]});
  const {results:[hit]}=await reader.indexed({root:'box',path:'Projects/unregistered',query:'"under glass"'});
  assert.equal(calls[0].options.body.path,'/srv/loom/box/Projects/unregistered');
  assert.equal(calls[0].options.body.project_ref,undefined);
  const open=async(path,root,{boxId,pdfCitation,...intent})=>({intent,page:await reader.currentPDFPage(pdfCitation,{root,path,box_id:boxId})});
  for(const event of [{},{metaKey:true},{metaKey:true,shiftKey:true},{button:1}]){
    const intent=navigationIntent(event);
    assert.deepEqual(await openSearchHit(hit,'box',intent,open),{intent,page:83});
  }
  for(const {route,query,options} of calls.slice(1)){
    assert.equal(route,`/v1/knowledge/notes/passages/${pdfPassage.knowledge_chunk_id}`);
    assert.deepEqual(query,{box_id:'box_example',object_id:pdfPassage.knowledge_object_id,version_id:pdfPassage.knowledge_object_version_id,
      source_hash:pdfPassage.source_hash,source_lifecycle:'active',require_current:true});
    assert.equal(options.lane,'metadata');
  }
  assert.deepEqual(await openSearchHit({...hit,origin:'filename'},'box',{},open),{intent:{},page:null});
});

test('a late PDF answer loses its destination on rename, replacement or withdrawal',async()=>{
  let descriptor={ref:'box',source_path:'/srv/loom/box',box_id:'box_example',box_key:'original'},records=[],reply;
  const admit=()=>({...pdfPassage,pdf_page:83,historical:false,custody:{canonical_path:pdfPath}});
  const reader=new InteractiveSearch({api:async(route)=>route.endsWith('/files/search')?{data:{results:[pdfResult]}}:{data:await reply()}},
    {roots:()=>[descriptor],records:()=>records});
  const {results:[hit]}=await reader.indexed({root:'box',query:'"under glass"'});
  const at={root:'box',box_id:descriptor.box_id,path:hit.relative_path};
  for(const unsuitable of [{historical:true},{pdf_page:82},{custody:{canonical_path:pdfPath.replace('report','renamed')}},{source_hash:'sha256:'+'2'.repeat(64)}]){
    reply=()=>({...admit(),...unsuitable});
    assert.equal(await reader.currentPDFPage(hit.pdfCitation,at),null);
  }
  reply=()=>{records=[{root:'box',path:at.path,deleted:true}];return admit();};
  assert.equal(await reader.currentPDFPage(hit.pdfCitation,at),null);
  records=[];
  reply=()=>{descriptor={...descriptor,box_key:'replacement'};return admit();};
  assert.equal(await reader.currentPDFPage(hit.pdfCitation,at),null);
  descriptor={...descriptor,box_key:'original'};
  reply=()=>{throw Object.assign(Error('Passage unavailable'),{status:404});};
  await assert.rejects(reader.currentPDFPage(hit.pdfCitation,at),/Passage unavailable/);
});
test('unavailable published content uses scoped filename search and labels the coverage',async()=>{
  const remote={
    api:async()=>{throw Object.assign(Error('backend unavailable'),{code:'knowledge.notes_bm25_unavailable'});},
    json:async(endpoint,query,options)=>{
      assert.equal(endpoint,'search');
      assert.equal(options.lane,'metadata');
      assert.equal(options.signal.aborted,false);
      assert.deepEqual(query,{root:'box',path:'Projects/a',query:'report',limit:30});
      return {data:{entries:[{relative_path:'Projects/a/report.pdf',kind:'file'},{relative_path:'Projects/ab/report.pdf',kind:'file'},{relative_path:'Projects/a/old-report.pdf',kind:'file'}]}};
    }
  };
  const search=new InteractiveSearch(remote,{roots:()=>[{ref:'box',box_id:'box_example',source_path:'/srv/loom/box'}],records:()=>[{root:'box',path:'Projects/a/old-report.pdf',deleted:true}]});
  const result=await search.indexed({root:'box',path:'Projects/a',query:'report'});
  assert.deepEqual(result.results.map(hit=>[hit.relative_path,hit.origin]),[['Projects/a/report.pdf','filename']]);
  assert.match(result.notice,/content search unavailable/i);
});
test('an in-flight result cannot follow a Box rebinding',async()=>{
  let descriptor={ref:'box',box_id:'box_example',box_key:'original',source_path:'/srv/loom/box'};
  const remote={api:async()=>{descriptor={...descriptor,box_key:'replacement'};return {data:{results:[]}};}};
  const search=new InteractiveSearch(remote,{roots:()=>[descriptor],records:()=>[]});
  await assert.rejects(search.indexed({root:'box',query:'orchid'}),/scope changed/);
});


test('the entire Storage root is scoped before ranking and can include active files',async()=>{
  const roots=()=>[{ref:'storage',source_path:'/srv/loom/storage/',box_id:'box_example'}];
  const reader=new InteractiveSearch({api:async(route,selection,options)=>{
    assert.equal(route,'/v1/knowledge/notes/files/search');
    assert.equal(selection.box_id,'box_example');
    assert.equal(options.body.source_lifecycle,'all');
    assert.equal(options.body.path,'/srv/loom/storage');
    return {data:{results:[{path:'/srv/loom/storage/ordinary.pdf',lifecycle:'active',content:'indexed_text'}]}};
  }},{roots,records:()=>[]});
  const result=await reader.indexed({root:'storage',query:'report'});
  assert.deepEqual(result.results.map(hit=>hit.relative_path),['ordinary.pdf']);
});

test('a different observed PDF timestamp skips the page lookup and leaves the path usable',async()=>{
  const mtime='2026-03-01T10:00:00Z';
  const root={ref:'box',source_path:'/srv/loom/box',box_id:'box_example',box_key:'original'};
  const reader=new InteractiveSearch({api:async(route)=>{
    assert.equal(route,'/v1/knowledge/notes/files/search');
    return {data:{results:[{...pdfResult,pdf_source_mtime:mtime}]}};
  }},{roots:()=>[root],records:()=>[]});
  const {results:[hit]}=await reader.indexed({root:'box',query:'under glass'});
  assert.match(hit.excerpt,/edition unverified/);
  const args={root:'box',path:hit.relative_path,box_id:root.box_id,modified_at:'2026-03-02T10:00:00Z'};
  assert.equal(await reader.currentPDFPage(hit.pdfCitation,args),null);
  assert.equal(await openSearchHit(hit,'box',{},path=>path),args.path);
});
