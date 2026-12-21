import test from 'node:test';
import assert from 'node:assert/strict';
import {Dashboard} from '../src/dashboard.mjs';
import {BoxRoots} from '../src/box-roots.mjs';

const company='box:company',boxes=()=>new BoxRoots([
  {box_id:'personal',box_key:'personal',root_ref:'box',primary:true,available:true},
  {box_id:'company',box_key:'company',root_ref:company,available:true},
]);
test('Company projects binds query/cache and labels shared runtime Main-wide',async()=>{
  const calls=[],d=new Dashboard({api:async(route,q)=>{calls.push({route,q});return {data:{items:[{name:q.box_id||'global'}]}};}},{boxes:boxes()});
  await d.read({section:'projects',token:'personal',activeBox:'box'});
  const events=[],result=await d.read({section:'projects',token:'company',activeBox:company},e=>events.push(e));
  assert.equal(calls.filter(c=>c.route==='/v1/system/runtime').length,2);
  assert.equal(calls.find(c=>c.q.box_id==='company').route,'/v1/projects/overview');assert.equal(result.blocks.projects.data.items[0].name,'company');
  assert.equal(result.blocks.runtime.available,true);assert.equal(result.blocks.runtime.scope,'system');
  assert.equal(result.blocks.runtime.scopeLabel,'Main-wide');
  assert.equal(calls.filter(c=>c.route==='/v1/system/runtime').every(c=>!c.q.box_id&&!c.q.root),true);
  assert.equal(result.activeBox,company);assert.equal(events.every(e=>e.activeBox===company),true);
  assert.equal((await d.read({section:'projects',token:'again',box_id:'company'})).blocks.projects.cached,true);
  assert.equal((await d.read({section:'projects',token:'back',box_id:'personal'})).blocks.projects.data.items[0].name,'personal');
});
test('Company activity and schedules bind every owner read to the selected Box',async()=>{
  const calls=[];const d=new Dashboard({api:async(route,query,options)=>{calls.push({route,query,options});return {data:{items:[]}};}},{boxes:boxes()});
  for(const section of ['activity','schedules']){
    const result=await d.read({section,token:section,box_id:'company'});
    assert.equal(Object.values(result.blocks).every(v=>v.available===true&&v.scope==='box'),true);
  }
  assert.deepEqual(calls.map(c=>c.route),['/v1/jobs/overview','/v1/schedules/hermes','/v1/schedules/hermes/workspace']);assert.equal(calls.every(c=>c.query.box_id==='company'),true);
  assert.equal(calls.find(c=>c.route.endsWith('/workspace')).options.body.profile,'');
});
test('System scopes Health by one Box header and keeps cached host and Box reports separate',async()=>{
  const calls=[];
  let unavailable=false,wrongScope=false;
  const d=new Dashboard({api:async(route,q,options)=>{
    calls.push({route,q,headers:options.headers});
    if(route==='/v1/system/protection')return {data:{}};
    const box=options.headers?.['X-Loom-Box'];
    if(unavailable&&box==='company')throw Object.assign(Error('Unavailable'),{status:503});
    if(box==='personal')throw Object.assign(Error('Denied'),{status:403});
    const box_id=wrongScope?(box?undefined:'company'):box;
    return {data:{items:[{service:box||'host',check:'writes',...(box_id?{box_id}:{})}]}};
  }},{boxes:boxes()});
  const main=await d.read({section:'system',token:'main'});
  assert.equal(main.blocks.health.scope,'system');
  assert.equal(main.blocks.health.data.items[0].service,'host');
  const scoped=await d.read({section:'system',token:'box',box:company});
  assert.equal(scoped.blocks.health.scope,'box');
  assert.equal(scoped.blocks.health.data.items[0].service,'company');
  assert.equal(scoped.blocks.protection.scopeLabel,'Main-wide');
  assert.deepEqual(calls.map(({route,q,headers})=>[route,q,headers]),[
    ['/v1/system/health',{},undefined],['/v1/system/protection',{},undefined],
    ['/v1/system/health',{}, {'X-Loom-Box':'company'}],
  ]);

  unavailable=true;
  const stale=await d.read({section:'system',block:'health',token:'third',box:company,refresh:true});
  assert.equal(stale.blocks.health.stale,true);
  assert.equal(stale.blocks.health.data.items[0].box_id,'company');
  const denied=await d.read({section:'system',block:'health',token:'fourth',box:'box',refresh:true});
  assert.equal(denied.blocks.health.reason,'denied');
  assert.equal(denied.blocks.health.data,undefined);
  assert.equal((await d.read({section:'system',token:'back',block:'health'})).blocks.health.data.items[0].service,'host');

  const missing=await d.read({section:'system',token:'missing',box:'box:missing'});
  assert.equal(missing.blocks.health.reason,'single_box_required');
  assert.equal(missing.blocks.protection.available,true);
  assert.equal(calls.filter(call=>call.route==='/v1/system/health'&&!call.headers).length,1);

  unavailable=false;wrongScope=true;
  for(const scope of [{},{box:company}]){
    const mismatched=await d.read({section:'system',block:'health',token:'mismatch',refresh:true,...scope});
    assert.equal(mismatched.blocks.health.reason,'unsupported_response');
    assert.equal(mismatched.blocks.health.data,undefined);
  }
});

test('explicit Main-wide schedule view includes global inventory but no ambiguous native controls',async()=>{
  const calls=[],d=new Dashboard({api:async(route,query)=>{calls.push({route,query});return {data:{items:[]}};}},{boxes:boxes()});
  const result=await d.read({section:'schedules',token:'global',all_boxes:true});
  assert.deepEqual(calls.map(c=>c.route),['/v1/schedules/hermes']);assert.equal(calls.every(c=>c.query.all_boxes===true&&!c.query.box_id),true);
  assert.equal(result.scope,'all_boxes');assert.equal(result.blocks.hermesManagement.reason,'single_box_required');
});
test('late Personal dashboard never publishes or enters Company cache after switch',async()=>{
  let release;const events=[],d=new Dashboard({api:async(route,q)=>{if(route.includes('/projects/')&&q.box_id==='personal')return new Promise(r=>release=()=>r({data:{items:[{name:'private'}]}}));return {data:{items:[{name:'company'}]}};}},{boxes:boxes()});
  const old=d.read({section:'projects',token:'old',activeBox:'box'},e=>events.push(e));
  await d.read({section:'projects',token:'new',activeBox:company},e=>events.push(e));release();await old;
  assert.equal(events.some(e=>e.token==='old'&&e.name==='projects'),false);
  assert.equal([...d.cache.values()].some(v=>v.data.items?.some(i=>i.name==='private')),false);
});
test('Company failures never reuse Personal snapshots and cancellation is scope-qualified',async()=>{
  const d=new Dashboard({api:async(_r,q)=>{if(q.box_id==='company')throw Error('offline');return {data:{items:['Personal only']}};}},{boxes:boxes()});
  await d.read({section:'projects',token:'old',box_id:'personal'});
  const failed=await d.read({section:'projects',token:'new',box_id:'company'});
  assert.equal(failed.blocks.projects.available,false);assert.equal(failed.blocks.projects.data,undefined);
  d.controller=new AbortController();d.controllerScope=JSON.stringify(boxes().selection({root:company}));
  d.cancel({activeBox:'box'});assert.equal(d.controller.signal.aborted,false);d.cancel({activeBox:company});assert.equal(d.controller,null);
});

test('interval reads survive same-Box jobs refresh and isolate Box, bounds and generation',async()=>{
  const calls = [];
  const d = new Dashboard({api:async (route, query, {signal}) => {
    if (route !== '/v1/activity/interval') return {data:{items:[]}};
    return new Promise(resolve => calls.push({query, signal, resolve}));
  }}, {boxes:boxes()});
  const input = {section:'activity',block:'interval',from:'2026-01-02T06:00:00Z',until:'2026-01-02T06:01:00Z'};
  const personal = d.read({...input,box:'box',token:'personal'});
  await d.read({section:'activity',box:'box',token:'jobs'});
  assert.equal(calls[0].signal.aborted,false);
  const olderCompany = d.read({...input,box:company,token:'company1'});
  assert.equal(calls[0].signal.aborted,true);
  calls[0].resolve({data:{version:1}});
  assert.deepEqual((await personal).blocks,{});

  const newer = {...input,box:company,token:'company2',until:'2026-01-02T06:02:00Z'};
  const current = d.read(newer);
  assert.equal(calls[1].signal.aborted,true);
  calls[1].resolve({data:{version:1}});
  assert.deepEqual((await olderCompany).blocks,{});
  calls[2].resolve({data:{version:1,gaps:[{reason:'lost_samples'}]}});
  assert.equal((await current).blocks.interval.until,newer.until);
  assert.equal((await d.read(newer)).blocks.interval.cached,true);

  const otherBounds = d.read({...input,box:company,token:'other-bounds'});
  assert.equal(calls[3].query.until,input.until);
  await d.read({section:'system',token:'navigation',block:'protection'});
  calls[3].resolve({data:{version:1}});
  assert.equal(calls[3].signal.aborted,true);
  assert.deepEqual((await otherBounds).blocks,{});
  assert.deepEqual(calls.map(({query})=>query.box_id),['personal','company','company','company']);
});

test('retained Health exceptions use the exact service, check and resolved Box header',async()=>{
  const calls=[];
  const d=new Dashboard({api:async(route,q,options)=>{
    calls.push({route,q,headers:options.headers});
    return {data:{items:[{service:q.service,check:q.check,box_id:'company',state:'failed'}]}};
  }},{boxes:boxes()});
  const read={section:'system',block:'health',token:'history',box:company,
    healthReport:{service:'documents',check:'recent_writes'}};
  assert.equal((await d.read(read)).blocks.health.data.items[0].state,'failed');
  assert.deepEqual(calls,[{route:'/v1/system/health',
    q:{history:true,service:'documents',check:'recent_writes',limit:20},headers:{'X-Loom-Box':'company'}}]);
  await assert.rejects(d.read({...read,healthReport:{service:'documents'}}),/Invalid service evidence key/);
  assert.equal(calls.length,1);
});
