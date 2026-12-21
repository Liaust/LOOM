import test from 'node:test';
import assert from 'node:assert/strict';
import {Dashboard,chronological} from '../src/dashboard.mjs';
import {BoxRoots} from '../src/box-roots.mjs';
import {scopedQuery} from '../src/transport.mjs';

const boxes = new BoxRoots([{box_id:'box_a',box_key:'workspace-a',root_ref:'box',available:true}]);
const interval = {section:'activity',block:'interval',box:'box',token:'interval',
  from:'2026-01-02T06:00:00Z',until:'2026-01-02T06:01:00Z'};

test('independent blocks publish before a slower owner, with bounded reads',async()=>{
 let finish;const slow=new Promise(r=>finish=r),events=[],calls=[];
 const d=new Dashboard({api:async route=>{calls.push(route);if(route.endsWith('/protection'))await slow;return {data:{items:[],observed_at:'2026-11-02T10:00:00Z'}};}});
 const work=d.read({section:'system',token:'one'},e=>events.push(e));await new Promise(r=>setImmediate(r));
 assert.equal(calls.length,2);assert.equal(events.length,1);finish();assert.equal(Object.keys((await work).blocks).length,2);
});
test('cached sources retain original evidence and failures back off without becoming fresh',async()=>{
 let calls=0,fail=false,now=1_000;const real=Date.now;Date.now=()=>now;
 try{const d=new Dashboard({api:async()=>{calls++;if(fail)throw Error('private failure');return {data:{observed_at:'2026-11-02T10:00:00Z'}};}});
 const first=await d.read({section:'activity',token:'one'});now+=100;assert.equal((await d.read({section:'activity',token:'two'})).blocks.jobs.cached,true);assert.equal(calls,1);
 now+=16000;fail=true;const failed=await d.read({section:'activity',token:'three'});assert.equal(failed.blocks.jobs.stale,true);assert.equal(failed.blocks.jobs.observedAt,first.blocks.jobs.observedAt);
 await d.read({section:'activity',token:'four'});assert.equal(calls,2);assert.ok(!JSON.stringify(failed).includes('private failure'));
 }finally{Date.now=real;}
});
test('cancelled late results never publish into a new page',async()=>{
 let finish;const d=new Dashboard({api:async()=>{await new Promise(r=>finish=r);return {data:{}};}}),events=[];
 const work=d.read({section:'activity',token:'one'},e=>events.push(e));d.cancel();finish();assert.deepEqual((await work).blocks,{});assert.equal(events.length,0);
});
test('project query paging has independent cache keys and chronological merge is owner stable',async()=>{
 const calls=[];const d=new Dashboard({api:async(route,q)=>{calls.push({route,q});return {data:{}};}});
 await d.read({section:'projects',token:'one',query:'One',state:'passive'});await d.read({section:'projects',token:'two',query:'Two',state:'working'});
 assert.deepEqual(calls.filter(c=>c.route.includes('projects')).map(c=>[c.q.query,c.q.state]),[['One',undefined],['Two',undefined]]);
 assert.deepEqual(chronological([{owner:'local',id:'a',at:'2026-01-01'},{owner:'jobs',id:'b',at:'2026-11-01'}]).map(i=>i.id),['b','a']);
 await assert.rejects(d.read({section:'unknown',token:'x'}),/Invalid/);
});

test('interval sends one exact Box and explicit bounds through the existing transport',async()=>{
  const calls = [];
  const d = new Dashboard({api:async (route, query, {signal}) => {
    calls.push({route, query:scopedQuery(boxes, route, query), signal});
    return {data:{version:1}};
  }}, {boxes});
  const response = await d.read(interval);
  assert.deepEqual(response.blocks.interval.data, {version:1});
  assert.deepEqual(calls.map(({route,query})=>({route,query})), [{
    route:'/v1/activity/interval', query:{box_id:'box_a',from:interval.from,until:interval.until,limit:40},
  }]);
  assert.ok(calls[0].signal instanceof AbortSignal);
  for (const input of [{...interval,box:undefined},{...interval,box:undefined,all_boxes:true}]) {
    assert.equal((await d.read(input)).blocks.interval.reason, 'single_box_required');
  }
  await assert.rejects(d.read({...interval,until:undefined}), /increasing interval/);
  await assert.rejects(d.read({...interval,until:interval.from}), /increasing interval/);
  await assert.rejects(d.read({...interval,until:'2026-01-10T06:01:00Z'}), /seven days/);
  assert.equal(calls.length, 1);
});

test('interval preserves partial evidence and never substitutes cached history after a failed refresh',async()=>{
  const scope = {box_id:'box_a',node_id:'node-a'};
  const partial = {version:1,work:[{scope,kind:'job'}],gaps:[{reason:'lost_samples'}],truncated:true};
  let reply = partial;
  const d = new Dashboard({api:async route => {
    if(route === '/v1/jobs/overview') return {data:{items:[]}};
    if(reply instanceof Error) throw reply;
    return {data:reply};
  }}, {boxes});
  assert.deepEqual((await d.read(interval)).blocks.interval.data, partial);
  assert.equal((await d.read(interval)).blocks.interval.cached, true);
  for (const [status, reason, code] of [
    [403,'denied'], [403,'denied','activity.scope_denied'],
    [403,'operator_only','activity.recorder_local_required'], [401,'denied','activity.recorder_local_required'],
    [404,'unsupported'], [503,'unavailable'], [undefined,'unavailable'],
  ]) {
    reply = Object.assign(Error('opaque remote error'), {status,code});
    const result = await d.read({...interval,refresh:true});
    assert.equal(result.blocks.interval.reason, reason);
    assert.equal(result.blocks.interval.data, undefined);
    assert.doesNotMatch(JSON.stringify(result), /opaque remote error/);
    assert.equal((await d.read({section:'activity',box:'box',token:'jobs'})).blocks.jobs.available, true);
  }
  for (const invalid of [{version:2}, {version:1,work:[{scope:{box_id:'box_b'}}]},
    {version:1,trend:[{scope,gaps:[{scope:{box_id:'box_b'}}]}]}]) {
    reply = invalid;
    assert.equal((await d.read(interval)).blocks.interval.reason, 'unsupported_response');
  }
});

const attemptEvidence = {box_id:'box_a',node_id:'node-a',job_id:'job-a',attempt_id:'attempt-a',event_id:'event-a'};
const attemptRead = {...interval,attemptEvidence};
const failedEvent = {source:'job_receipt',id:'event-a'};
const receiptAt = '2026-01-02T06:00:30Z';
const attemptWork = {kind:'job',scope:{box_id:'box_a',node_id:'node-a'},ref:{job_id:'job-a',attempt_id:'attempt-a'},
  transition:{kind:'job_result',at:receiptAt,evidence:failedEvent},
  outcomes:[{kind:'job_result',state:'failed',evidence:failedEvent}],
  cost:{cpu_nanoseconds:999}};
const retry = {...attemptWork,ref:{job_id:'job-a',attempt_id:'attempt-b'},
  transition:{...attemptWork.transition,evidence:{source:'job_receipt',id:'event-b'}},
  outcomes:[{kind:'job_result',state:'succeeded',evidence:{source:'job_receipt',id:'event-b'}}]};
const bucket = (kind, cpu_nanoseconds, work=attemptWork.ref) => ({
  scope:attemptWork.scope, kind, work, covered:{from:interval.from,until:interval.until}, counters:{cpu_nanoseconds},
});

test('attempt reads recheck the selected failed receipt and use only its measured trend buckets',async()=>{
  const calls = [];
  let data = {version:1,work:[attemptWork]};
  const d = new Dashboard({api:async(route,query)=>{
    calls.push({route,query:scopedQuery(boxes,route,query)});
    return {data};
  }},{boxes});
  await d.read(interval);
  const outside = {...bucket('process_sample',999),covered:{from:interval.until,until:'2026-01-02T06:02:00Z'}};
  data = {version:1,work:[retry,attemptWork],truncated:true,trend:[
    bucket('host_sample',999),bucket('service_sample',999),bucket('process_lifetime',0),
    bucket('process_sample',7),bucket('process_sample',13),bucket('process_sample',999,retry.ref),outside,
  ]};
  const verified = (await d.read(attemptRead)).blocks.interval;
  assert.deepEqual(verified.evidence, {outcome:'failed',at:receiptAt,lifetimeCPU:0,intervalCPU:20,truncated:true});
  assert.equal(verified.data,undefined);
  assert.deepEqual(calls[1], {route:'/v1/activity/interval',query:{
    box_id:'box_a',from:interval.from,until:interval.until,limit:100,node_id:'node-a',job_id:'job-a',
  }});
  assert.deepEqual((await d.read(interval)).blocks.interval.data.work, [attemptWork]);
  assert.equal((await d.read(interval)).blocks.interval.cached,true);
  assert.equal(calls.length,2);

  data = {version:1,work:[retry],truncated:true};
  assert.equal((await d.read(attemptRead)).blocks.interval.reason,'not_verified');
  assert.equal(calls.length,3);
  assert.equal(d.cache.size,1);
});

test('attempt verification requires the receipt bound to one exact Box, node, job and attempt',async()=>{
  let data;
  const d = new Dashboard({api:async()=>({data})},{boxes});
  const mismatch = [
    {scope:{...attemptWork.scope,box_id:'box_b'}},
    {scope:{...attemptWork.scope,node_id:'node-b'}},
    {ref:{...attemptWork.ref,job_id:'job-b'}},
    {ref:{...attemptWork.ref,attempt_id:'attempt-b'}},
    {transition:undefined,outcomes:undefined,evidence:[{source:'process',id:'event-a'}]},
    {transition:retry.transition,outcomes:retry.outcomes},
    {transition:{...attemptWork.transition,at:interval.until}},
  ];
  for (const change of mismatch) {
    data = {version:1,truncated:true,evidence:[failedEvent],work:[{...attemptWork,...change}]};
    const result = (await d.read(attemptRead)).blocks.interval;
    assert.equal(result.available,false);
    assert.equal(result.evidence,undefined);
  }
  data = {version:1,work:[{...attemptWork,transition:undefined,evidence:[failedEvent],outcomes:retry.outcomes}]};
  assert.deepEqual((await d.read(attemptRead)).blocks.interval.evidence, {
    outcome:'unknown',at:null,lifetimeCPU:null,intervalCPU:null,truncated:false,
  });
});

test('invalid attempt IPC targets or bounds are rejected before any route is called',async()=>{
  const d = new Dashboard({api:async()=>assert.fail('invalid request reached the transport')},{boxes});
  for (const target of [
    null, {...attemptEvidence,box_id:'box_b'}, {...attemptEvidence,node_id:'../node-a'},
    {...attemptEvidence,job_id:'job a'}, {...attemptEvidence,attempt_id:''},
    {...attemptEvidence,event_id:'ñ'.repeat(129)},
  ]) {
    await assert.rejects(d.read({...attemptRead,attemptEvidence:target}), /Invalid Activity attempt evidence request/);
  }
  await assert.rejects(d.read({...attemptRead,from:'2026-02-29T06:00:00Z',until:'2026-03-01T06:00:00Z'}), /increasing interval/);
  assert.equal((await d.read({...attemptRead,box:undefined,all_boxes:true})).blocks.interval.reason,'single_box_required');
});

test('a late operator reply is discarded when the selected Box alias changes identity',async()=>{
  let pending;
  const currentBoxes = new BoxRoots([{box_id:'box_a',box_key:'workspace-a',root_ref:'box',available:true}]);
  const d = new Dashboard({api:()=>assert.fail('Configured Activity read used ordinary transport')},{
    boxes:currentBoxes,activityOperator:(query,{signal})=>new Promise(resolve=>{pending={query,signal,resolve};}),
  });
  const old = d.read(interval);
  assert.equal(pending.query.box_id,'box_a');
  currentBoxes.replace([{box_id:'box_b',box_key:'workspace-b',root_ref:'box',available:true}]);
  pending.resolve({data:{version:1,work:[attemptWork]}});
  assert.deepEqual((await old).blocks,{});
  const newer = d.read(interval);
  assert.equal(pending.query.box_id,'box_b');
  d.setBoxes([{box_id:'box_c',box_key:'workspace-c',root_ref:'box',available:true}]);
  assert.equal(pending.signal.aborted,true);
  pending.resolve({data:{version:1}});
  assert.deepEqual((await newer).blocks,{});
  assert.equal(d.cache.size,0);
});

test('Activity loads scoped jobs and independent Main reads, with no history substitution on an older server',async()=>{
  const calls=[];
  let completeHistory;
  const remote={host:'fixture-main',api:(route,query,{signal})=>{
    calls.push({route,query,signal});
    if(route==='/v1/system/host/history')return new Promise(resolve=>{completeHistory=()=>resolve({
      data:{...query,step_seconds:60,buckets:[],gaps:[],episodes:[]},
    });});
    return Promise.resolve({data:route==='/v1/system/host'?{host:{generated_at:'2026-01-02T03:00:00Z'}}:{items:[]}});
  }};
  const d=new Dashboard(remote,{boxes,activityOperator:null});
  const events=[];
  const request={section:'activity',hostRange:'6h',box:'box',token:'first'};
  const pending=d.read(request,event=>events.push(event.name));
  await new Promise(resolve=>setImmediate(resolve));
  assert.deepEqual(events.sort(),['host','jobs']);
  const history=calls.find(call=>call.route.endsWith('/history'));
  assert.deepEqual(Object.keys(history.query),['from','until']);
  assert.equal(Date.parse(history.query.until)-Date.parse(history.query.from),6*3600_000);
  assert.deepEqual(calls.find(call=>call.route==='/v1/system/host').query,{});
  assert.equal(calls.find(call=>call.route==='/v1/jobs/overview').query.box_id,'box_a');
  const staleHistory=completeHistory;
  const next=d.read({...request,hostRange:'7d',token:'second'});
  assert.equal(history.signal.aborted,true);
  staleHistory();
  completeHistory();
  assert.equal((await pending).blocks.history,undefined);
  assert.equal((await next).blocks.history.available,true);

  const get=remote.api;
  remote.api=(route,query,options)=>route.endsWith('/history')?
    Promise.reject(Object.assign(Error('Missing route'),{status:404})):get(route,query,options);
  const old=await d.read({...request,hostRange:'7d',refresh:true});
  assert.equal(old.blocks.host.available,true);
  assert.equal(old.blocks.history.reason,'unsupported');
  assert.equal(old.blocks.history.data,undefined);
});

test('daily Activity reuses a closed history window while CPU samples update',async t=>{
  let now=Date.parse('2026-01-02T03:04:30Z');
  t.mock.method(Date,'now',()=>now);
  const reads=[];
  const remote={host:'fixture-main',api:async (route,query)=>{
    reads.push({route,query});
    return {data:route.endsWith('/history')?{...query,step_seconds:300,buckets:[]}:
      {host:{cpu:{available:true,value:0,sampled_at:new Date(now).toISOString()}}}};
  }};
  const dashboard=new Dashboard(remote,{boxes,activityOperator:null});
  const request={section:'activity',hostRange:'1h',box:'box',hostOverview:true,token:'activity'};
  await dashboard.read(request);
  now+=15_000;
  const current=await dashboard.read(request);
  assert.equal(current.blocks.host.data.host.cpu.value,0);
  assert.equal(current.blocks.history.cached,true);
  now+=15_000;
  const closed=await dashboard.read(request);
  assert.equal(closed.blocks.history.data.until,'2026-01-02T03:05:00.000Z');
  assert.equal(reads.filter(read=>read.route.endsWith('/history')).length,2);
  assert.equal(reads.filter(read=>read.route==='/v1/system/host').length,3);
  assert.equal(reads.some(read=>read.route.includes('/jobs')),false);
});
