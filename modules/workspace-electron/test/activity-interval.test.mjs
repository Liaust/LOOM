import test from 'node:test';
import {hostHistoryPoints,hostMetricSeries} from '../src/workspace-presentation.mjs';
import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import {posix as remotePath} from 'node:path';
import {BoxRoots} from '../src/box-roots.mjs';
import {Dashboard,operatorActivity} from '../src/dashboard.mjs';
import {Operations} from '../src/operations.mjs';
import {ActivityIntervalView, DashboardView, jobItem} from '../renderer/dashboard-view.js';
import {Sections} from '../renderer/sections.js';

function element(tagName) {
  return {
    tagName, children:[], dataset:{}, attributes:{}, ownText:'', isConnected:true,
    append(...children) { this.children.push(...children); },
    replaceChildren(...children) { this.ownText = ''; this.children = children; },
    setAttribute(key,value) { this.attributes[key] = value; },
    removeAttribute(key) { delete this.attributes[key]; },
    set textContent(value) { this.ownText = value; this.children = []; },
    get textContent() { return [this.ownText,...this.children.map(child=>child.textContent)].join(' '); },
  };
}

function documentFixture(t) {
  const previous = globalThis.document;
  globalThis.document = {createElement:element,hidden:false};
  t.after(() => {
    if (previous === undefined) delete globalThis.document;
    else globalThis.document = previous;
  });
}

function findAll(root, filter) {
  return [...(filter(root) ? [root] : []),...root.children.flatMap(child=>findAll(child,filter))];
}

const local = {from:'2026-01-02T06:00:00',until:'2026-01-02T06:01:00'};
const boxID = 'box_a', scope = {box_id:boxID,node_id:'node-a'};
const response = (bounds, data) => ({...bounds, available:true,box_id:boxID,data:{version:1,...data}});
const subrange = (bounds, startMS, endMS) => ({
  from:new Date(Date.parse(bounds.from)+startMS).toISOString(),
  until:new Date(Date.parse(bounds.from)+endMS).toISOString(),
});

test('Activity opens scoped job evidence while both retired actions are rejected locally',async t=>{
  documentFixture(t);
  const box = 'box:company';
  const boxes = new BoxRoots([{box_id:'company',box_key:'company',root_ref:box,available:true}]);
  const jobs = [
    {job_id:'job_failed',display_name:'Failed run',job_type:'failed_run',status:'failed',failure_code:'codex_needs_input',manual_action_required:true},
    {job_id:'job_queued',job_type:'queued_run',status:'queued',updated_at:'2025-01-02T06:00:00Z',input_json:'fixture-job-payload'},
  ];
  const thread = '00000000-0000-4000-8000-000000000001';
  const calls = [], details = [];
  const remote = {async api(route,query,options){
    calls.push({route,boxID:query.box_id,method:options?.method||'GET'});
    if(route==='/v1/jobs/overview')return {data:{items:[jobs[0]],counts:{queued:1,attention:1}}};
    if(route==='/v1/jobs'){
      assert.equal(query.limit,30);
      assert.equal(query.state,undefined);
      assert.equal(query.hours,undefined);
      return {data:jobs};
    }
    const job=jobs.find(item=>route===`/v1/jobs/${item.job_id}`);
    assert.ok(job,`Unexpected history route: ${route}`);
    return {data:{job:{...job,attempt_count:1,max_attempts:2},
      outputs:[{output_key:'question',value_json:'A saved question'},{output_key:'thread_id',value_json:thread}],
      logs:[{stream:'stdout',tail_text:'Retained log tail'}],artifacts:[{artifact_id:'artifact_one',title:'Saved result'}]}};
  }};
  const operations = new Operations(remote,{boxes}), dashboard = new Dashboard(remote,{boxes});
  const rows = element('div'), content = element('div');
  const sections = Object.assign(Object.create(Sections.prototype),{
    section:'activity',filter:'all',query:'',box:()=>box,icons(){},dashboardActive:true,dashboardBlocks:{},
    container:{querySelector:selector=>selector==='#section-rows'?rows:null},
    api:{inspect:input=>operations.inspect(input),dashboard:input=>dashboard.read(input)},
    showDashboard(){return this.refreshDashboard();},paintDashboard(){},
    notice:message=>assert.fail(message),inspectDetail:(title,detail,scope)=>details.push({title,detail,scope}),
  });
  const view = Object.assign(Object.create(DashboardView.prototype),{
    container:content,select:item=>sections.inspect({...item,scope:sections.currentScope()}),
    inventory:(...args)=>sections.openInventory(...args),
  });
  const result = await dashboard.read({section:'activity',box,token:'history'});
  const local = {items:[{id:'local_hold',name:'Local review',owner:'local',status:'held'}]};
  view.activity(result.blocks,local);
  const history = findAll(content,node=>node.tagName==='section'&&node.textContent.includes('Main job history'))[0];
  assert.match(history.textContent,/Last recorded statuses.*Failed run/);
  assert.doesNotMatch(content.textContent,/Local review/);
  assert.doesNotMatch(content.textContent,/queued run/);
  assert.doesNotMatch(content.textContent,/Retry job|Cancel queued job|In progress|Current Main jobs/);
  const button = (parent,label) => findAll(parent,node=>node.tagName==='button'&&node.textContent.includes(label))[0];
  await button(history,'Failed run').onclick();
  await button(history,'View job history').onclick();
  const historyData = sections.dashboardBlocks.jobs.data;
  assert.doesNotMatch(JSON.stringify(historyData),/fixture-job-payload/);
  sections.data={items:historyData.items.map(jobItem)};
  sections.renderRows();
  assert.deepEqual(findAll(rows,node=>node.tagName==='button').map(node=>node.children[0].ownText),['failed run','queued run']);
  await button(rows,'queued run').onclick();
  assert.deepEqual(details.map(({title,scope})=>({title,scope})),[
    {title:'Failed run',scope:{box}},{title:'queued run',scope:{box}},
  ]);
  const [failed,queued] = details.map(item=>item.detail);
  assert.match(failed.summary,/Last recorded status: failed\nAttempts: 1\/2/);
  assert.match(queued.summary,/Last recorded status: queued/);
  assert.equal(failed.sections.find(s=>s.title==='Agent clarification').text,'A saved question');
  assert.equal(failed.sections.find(s=>s.title==='stdout log tail').text,'Retained log tail');
  assert.deepEqual(failed.sections.find(s=>s.title==='Saved result').inspect,{kind:'artifact',ref:'artifact_one'});
  assert.deepEqual(failed.links,[{name:'Open saved Codex conversation',url:`codex://threads/${thread}`}]);
  for(const [kind,ref] of [['job-retry','job_failed'],['job-cancel','job_queued']]){
    await assert.rejects(operations.action({kind,ref,box,owner:'jobs',force:true}),/Unsupported operation/);
  }
  assert.deepEqual(calls,['/v1/jobs/overview','/v1/jobs/job_failed','/v1/jobs','/v1/jobs/job_queued'].map(route=>({route,boxID:'company',method:'GET'})));
});

test('interval renderer labels interior gaps, true zero, trigger, evidence time and result',async t=>{
  documentFixture(t);
  const container = element('section'), jobs = [];
  const job = 'job_' + 'LongName'.repeat(12);
  const receipt = {source:'job_receipt',id:'receipt-a'};
  const view = new ActivityIntervalView({container,boxLabel:'Selected workspace',bounds:local,
    load:async bounds=>{
      const gap = {reason:'lost_samples',source:'process',lost_records:2,window:subrange(bounds,20_000,30_000)};
      return response(bounds,{covered:bounds,last_observed_at:bounds.until,
        work:[{kind:'job',scope,ref:{job_id:job,trigger_id:'trigger-a',session_id:'unverified-session'},
          transition:{kind:'job_result',at:bounds.until,evidence:receipt},
          outcomes:[{state:'succeeded',evidence:receipt}],cost:{cpu_nanoseconds:0}}],
        trend:[{scope,window:bounds,covered:bounds,work:{job_id:job},counters:{cpu_nanoseconds:0},gaps:[gap]},
          {scope,service_id:'service-a',window:bounds,counters:{read_bytes:0}}],
        gaps:[gap],truncated:true});
    },
    openJob:async target=>jobs.push(target),
  });
  await view.request();
  const fields = findAll(container,node=>node.tagName==='input');
  assert.deepEqual(fields.map(field=>field.type),['datetime-local','datetime-local']);
  assert.equal(findAll(container,node=>node.tagName==='form')[0].children.at(-1).type,'submit');
  assert.match(container.textContent,/Selected workspace/);
  assert.match(container.textContent,/Selected interval.*Last evidence.*Partial evidence/);
  assert.match(container.textContent,/response reached its limit/);
  assert.match(container.textContent,/0 s CPU/);
  assert.match(container.textContent,/CPU unknown.*Read 0 B/);
  assert.match(container.textContent,/Trigger trigger-a.*Result recorded.*Result succeeded/);
  assert.ok(container.textContent.includes(job));
  assert.equal(findAll(container,node=>node.tagName==='meter')[0].value,0);
  const gaps = findAll(container,node=>node.className?.includes('activity-interval-gaps'));
  assert.equal(gaps[0].children.length,1);
  assert.match(gaps[0].textContent,/Gap · Lost samples.*2 records lost/);
  assert.match(gaps[0].children[0].title,/:20\.000Z.*:30\.000Z/);
  assert.match(container.textContent,/Retained evidence.*job receipt · receipt-a/);
  assert.doesNotMatch(container.textContent,/unverified-session|Herdr|Open session/);
  assert.equal(findAll(container,node=>node.tagName==='a').length,0);
  const open = findAll(container,node=>node.tagName==='button'&&node.textContent.includes('Open job record'))[0];
  await open.onclick();
  assert.equal(jobs[0].job,job);
  assert.equal(jobs[0].boxID,boxID);
  assert.equal(jobs[0].isCurrent(),true);
  view.disconnect();
  await open.onclick();
  assert.equal(jobs.length,1);
});

test('partial CLI and MCP evidence survives a history interruption without implying a size limit',async t=>{
  documentFixture(t);
  const file = new URL('../../../internal/loommcp/testdata/activity-partial.json',import.meta.url);
  const data = JSON.parse(await readFile(file,'utf8'));
  const boxes = new BoxRoots([{box_id:'fixture_box',box_key:'fixture-box',root_ref:'box',available:true}]);
  const calls = [];
  const dashboard = new Dashboard({api:async (route,query)=>{
    calls.push({route,query});
    return {data};
  }},{boxes});
  const bounds = {from:'2026-01-02T06:00:00Z',until:'2026-01-02T06:01:00Z'};
  const reply = await dashboard.read({section:'activity',block:'interval',box:'box',token:'partial',...bounds});
  assert.deepEqual(calls,[{route:'/v1/activity/interval',query:{box_id:'fixture_box',...bounds,limit:40}}]);
  assert.deepEqual(reply.blocks.interval.data,data);
  const container = element('section');
  const view = new ActivityIntervalView({container,boxLabel:'Fixture'});
  view.renderInterval(reply.blocks.interval,()=>true);
  assert.match(container.textContent,/Partial evidence/);
  assert.match(container.textContent,/fixture-service/);
  assert.match(container.textContent,/34 ns CPU/);
  assert.match(container.textContent,/History unavailable/);
  assert.match(container.textContent,/Part of the history was unavailable/);
  assert.doesNotMatch(container.textContent,/reached its limit|shorter interval|fixture-private-marker/i);
});

test('Main host shows the same short invocation, inclusive CPU and gaps as CLI and MCP',async t=>{
  documentFixture(t);
  const data = JSON.parse(await readFile(new URL('../../../internal/loommcp/testdata/activity-host-run.json',import.meta.url),'utf8'));
  const from = '2026-01-02T06:00:00Z', until = '2026-01-02T06:01:00Z';
  const bounds = {from,until};
  const boxes = new BoxRoots([{box_id:boxID,box_key:'fixture-box',root_ref:'box',available:true}]);
  const hostCalls=[], boxCalls=[];
  let hostResult = data;
  const binary = remotePath.join(remotePath.sep,'fixture','bin','loom');
  const config = remotePath.join(remotePath.sep,'fixture','config','loom.env');
  const activityOperator = operatorActivity('fixture-operator',async (file,args,{signal,timeout})=>{
    hostCalls.push(args);
    assert.equal(file,'/usr/bin/ssh');
    assert.ok(signal instanceof AbortSignal && timeout <= 8000);
    assert.ok(args.includes('StrictHostKeyChecking=yes') && args.includes('ForwardAgent=no'));
    assert.deepEqual(args.slice(args.indexOf('--')+1),['fixture-operator','sudo','-n',binary,'--config',config,'--json','activity','explain','--host-only',
      '--from',from,'--until',until,'--limit','40']);
    if (hostResult === null) throw Error('Fixture recorder unavailable');
    if (hostResult.ok === false) throw Object.assign(Error('Fixture privilege revoked'),{stdout:JSON.stringify(hostResult)});
    return {stdout:JSON.stringify({ok:true,data:hostResult})};
  },JSON.stringify([binary,config]));
  const dashboard = new Dashboard({api:()=>assert.fail('Host Activity used the Box connection')},{boxes,activityOperator});
  const read = extra => dashboard.read({section:'activity',block:'interval',box:'box',token:'fixture',...bounds,...extra});
  const reply = await read({hostOnly:true});
  assert.equal(reply.scope,'host');
  assert.equal(reply.blocks.interval.box_id,undefined);
  assert.deepEqual(reply.blocks.interval.data,data);
  assert.equal(hostCalls.length,1);
  assert.equal(boxCalls.length,0);
  const container = element('section');
  const view = new ActivityIntervalView({container,boxLabel:'Fixture'});
  view.renderInterval(reply.blocks.interval,()=>true);
  assert.match(container.textContent,/Main process exited.*Process result failed/);
  assert.match(container.textContent,/Observed duration 500 ms/);
  assert.match(container.textContent,/Invocation fixture-invocation/);
  assert.match(container.textContent,/34 ns CPU.*Run CPU unknown/);
  assert.match(container.textContent,/inclusive.*overlap/);
  assert.match(container.textContent,/Part of the history was unavailable/);
  assert.doesNotMatch(container.textContent,/reached its limit|Open job record|Open session/);

  hostResult = {...data,work:[{...data.work[0],scope:{...data.work[0].scope,box_id:boxID}}]};
  assert.equal((await read({hostOnly:true})).blocks.interval.reason,'unsupported_response');
  hostResult = {...data,work:[{...data.work[1],transition:{...data.work[1].transition,at:until}}]};
  assert.equal((await read({hostOnly:true})).blocks.interval.reason,'unsupported_response');
  hostResult = {ok:false,error:{code:'activity.scope_denied',summary:'Fixture privilege revoked'}};
  const revokedAt = hostCalls.length;
  assert.equal((await read({hostOnly:true})).blocks.interval.reason,'denied');
  assert.equal(hostCalls.length,revokedAt+1);
  hostResult = null;
  assert.equal((await read({hostOnly:true})).blocks.interval.reason,'unavailable');
  assert.equal(boxCalls.length,0);
  const withoutOperator = new Dashboard({api:async (route,query)=>{
    boxCalls.push({route,box:query.box_id});
    return {data:{version:1}};
  }},{boxes,activityOperator:null});
  assert.equal((await withoutOperator.read({section:'activity',block:'interval',box:'box',token:'unbound',...bounds})).blocks.interval.available,true);
  assert.deepEqual(boxCalls,[{route:'/v1/activity/interval',box:boxID}]);
  const unavailable = await withoutOperator.read({section:'activity',block:'interval',box:'box',token:'unbound',hostOnly:true,...bounds});
  assert.equal(unavailable.blocks.interval.reason,'operator_connection_required');
  assert.equal(boxCalls.length,1);
});

test('operator binding is explicit and validates paths and bounds before using SSH',async()=>{
  const from = '2026-01-02T06:00:00Z', until = '2026-01-02T06:01:00Z';
  const request = {section:'activity',block:'interval',box:'box',token:'operator',hostOnly:true,from,until};
  let calls = 0;
  const remote = {api:()=>assert.fail('Denied host read used Box transport')};
  const binary = remotePath.join(remotePath.sep,'fixture','bin','loom');
  const config = remotePath.join(remotePath.sep,'fixture','config','loom.env');
  const direct = new Dashboard(remote,{activityOperator:operatorActivity('fixture-operator',async (_file,args)=>{
    calls++;
    assert.equal(args.includes('sudo'),false);
    assert.deepEqual(args.slice(args.indexOf('--')+1, args.indexOf('--')+4),['fixture-operator','loom','--json']);
    throw Object.assign(Error('Fixture recorder requires root'),{
      stdout:JSON.stringify({ok:false,error:{code:'activity.recorder_local_required'}}),
    });
  })});
  // Renderer input cannot select a privileged command or inject shell words.
  const denial = await direct.read({...request,sudoPaths:JSON.stringify([binary,config])});
  assert.equal(denial.blocks.interval.reason,'operator_only');
  await assert.rejects(direct.read({...request,from:`${from};false`}),/increasing interval/);
  assert.equal(calls,1);
  const run = ()=>assert.fail('Invalid binding reached SSH');
  const bindings = [['-oProxyCommand=fixture',undefined],[undefined,JSON.stringify([binary,config])],
    ...['',JSON.stringify([`${binary};false`,config]),JSON.stringify([binary,'relative']),
      JSON.stringify([binary,`${config}\n`]),JSON.stringify([`${binary}/../loom`,config])].map(paths=>['fixture-operator',paths])];
  for (const [host,paths] of bindings) {
    const boxes = new BoxRoots([{box_id:boxID,box_key:'fixture-box',root_ref:'box',available:true}]);
    const invalid = new Dashboard(remote,{boxes,activityOperator:operatorActivity(host,run,paths)});
    assert.equal((await invalid.read(request)).blocks.interval.reason,'operator_binding_invalid');
    assert.equal((await invalid.read({...request,hostOnly:false})).blocks.interval.reason,'operator_binding_invalid');
  }
});

test('operator CLI rejects ambiguous filters and quotes valid opaque IDs',async()=>{
  const calls = [];
  const operator = operatorActivity('fixture-operator',async (_file,args)=>{
    calls.push(args);
    return {stdout:JSON.stringify({ok:true,data:{version:1}})};
  });
  const query = {box_id:boxID,from:'2026-01-02T06:00:00Z',until:'2026-01-02T06:01:00Z',limit:40};
  for (const invalid of [{...query,hostOnly:true},{...query,box_id:'box,other'},
    {...query,node_id:'node-a',limit:100},{...query,node_id:'..',job_id:'fixture-job',limit:100},{...query,limit:100}]) {
    await assert.rejects(operator(invalid,{}),/Invalid Activity operator query/);
  }
  assert.equal(calls.length,0);
  await operator({...query,node_id:'node-a',job_id:"legacy'job;$name",limit:100},{});
  assert.ok(calls[0].includes("'--job=legacy'\\''job;$name'"));
});

test('one authorized desktop CLI reads the selected Box and rechecks the exact attempt',async t=>{
  documentFixture(t);
  const company = 'box:company';
  const boxes = new BoxRoots([
    {box_id:boxID,box_key:'fixture-box',root_ref:'box',available:true},
    {box_id:'company',box_key:'company',root_ref:company,available:true},
  ]);
  const calls = [];
  const binary = remotePath.join(remotePath.sep,'fixture','bin','loom');
  const config = remotePath.join(remotePath.sep,'fixture','config','loom.env');
  const activityOperator = operatorActivity('fixture-operator',(_file,args,{signal})=>new Promise((resolve,reject)=>{
    assert.deepEqual(args.slice(args.indexOf('--')+1,args.indexOf('activity')),['fixture-operator','sudo','-n',binary,'--config',config,'--json']);
    calls.push({words:args.slice(args.indexOf('activity')),signal,resolve,reject});
  }),JSON.stringify([binary,config]));
  const dashboard = new Dashboard({api:()=>assert.fail('Configured Activity read used ordinary transport')},{boxes,activityOperator});
  let box = 'box';
  const sections = Object.assign(Object.create(Sections.prototype),{
    box:()=>box,boxLabel:()=>box,activityWindow:{box,bounds:local},container:element('div'),
    api:{dashboard:input=>dashboard.read(input)},
  });
  const flush = ()=>new Promise(resolve=>setImmediate(resolve));
  const reply = (index,data)=>calls[index].resolve({stdout:JSON.stringify({ok:true,data:{version:1,...data}})});
  const from = new Date(local.from).toISOString(), until = new Date(local.until).toISOString();
  const receipt = {source:'job_receipt',id:'fixture-job-event'};
  const ref = {job_id:'fixture-job',attempt_id:'fixture-attempt'};
  const row = {scope,kind:'job',ref,transition:{kind:'job_result',at:from,evidence:receipt},
    outcomes:[{kind:'job_result',state:'failed',evidence:receipt}]};
  sections.mountActivityInterval(false);
  assert.deepEqual(calls[0].words,['activity','explain',`--box=${boxID}`,'--from',from,'--until',until,'--limit','40']);
  reply(0,{work:[row],gaps:[{reason:'history_unavailable',window:{from,until}}],truncated:true});
  await flush();
  assert.match(sections.container.textContent,/fixture-job.*Result failed/);
  assert.match(sections.container.textContent,/Part of the history was unavailable/);

  const inspection = attemptButtons(sections.container)[0].onclick();
  assert.deepEqual(calls[1].words,['activity','explain',`--box=${boxID}`,'--node=node-a','--job=fixture-job',
    '--from',from,'--until',until,'--limit','100']);
  reply(1,{work:[row],trend:[{scope,work:ref,kind:'process_lifetime',window:{from,until},covered:{from,until},counters:{cpu_nanoseconds:0}}]});
  await inspection;
  assert.match(sections.container.textContent,/Outcome failed.*Lifetime CPU · 0 s/);

  const revoked = attemptButtons(sections.container)[0].onclick();
  calls[2].reject(Object.assign(Error('operator denied'),{stdout:JSON.stringify({ok:false,error:{code:'activity.scope_denied'}})}));
  await revoked;
  assert.match(sections.container.textContent,/History access was denied/);
  assert.doesNotMatch(sections.container.textContent,/Outcome failed.*Lifetime CPU/);

  const personal = sections.activityInterval.request();
  box = company;
  sections.mountActivityInterval(false);
  assert.ok(calls[3].signal.aborted);
  assert.deepEqual(calls[4].words.slice(0,3),['activity','explain','--box=company']);
  reply(4,{});
  reply(3,{work:[row]});
  await personal;
  await flush();
  assert.match(sections.activityInterval.status.textContent,/Selected interval/);
  assert.match(sections.activityInterval.content.textContent,/No retained Activity evidence/);
  assert.doesNotMatch(sections.activityInterval.content.textContent,/fixture-job/);
  assert.equal(dashboard.cache.size,0);
});

test('interval renders a one-second window, empty history and a labelled unavailable fallback',async t=>{
  documentFixture(t);
  const container = element('section'), calls = [];
  const view = new ActivityIntervalView({container,boxLabel:'Company',
    bounds:{from:local.from,until:'2026-01-02T06:00:01'},load:async (bounds,refresh)=>{
      calls.push({bounds,refresh});
      return refresh ? {...bounds,available:false,reason:'unsupported'} : response(bounds,{});
    },
  });
  await view.request();
  assert.equal(Date.parse(calls[0].bounds.until)-Date.parse(calls[0].bounds.from),1000);
  assert.match(container.textContent,/No retained Activity evidence/);
  let prevented = false;
  findAll(container,node=>node.tagName==='form')[0].onsubmit({preventDefault:()=>{prevented = true;}});
  await Promise.resolve();
  assert.equal(prevented,true);
  assert.equal(calls[1].refresh,true);
  assert.match(container.textContent,/version of Main does not serve Activity history.*See job history below/);
  view.until.value = view.from.value;
  await view.request();
  assert.equal(calls.length,2);
  assert.match(container.textContent,/increasing interval/);
});

test('operator-only history is distinct from an empty result or general access failure',async t=>{
  documentFixture(t);
  const container = element('section');
  const view = new ActivityIntervalView({container,boxLabel:'Workspace',bounds:local,
    load:async bounds=>({...bounds,available:false,reason:'operator_only'}),
  });
  await view.request();
  assert.match(container.textContent,/only to the local operator on Main.*See job history below/);
  assert.doesNotMatch(container.textContent,/denied|No retained Activity evidence/);
});

test('new bounds and disconnect invalidate older responses',async t=>{
  documentFixture(t);
  const container = element('section'), waiting = [];
  const view = new ActivityIntervalView({container,boxLabel:'Workspace',bounds:local,
    load:bounds=>new Promise(resolve=>waiting.push({resolve,bounds})),openJob:async()=>assert.fail('stale receipt opened'),
  });
  const old = view.request();
  view.until.value = '2026-01-02T06:02:00';
  const current = view.request(true);
  waiting[1].resolve(response(waiting[1].bounds,{}));
  await current;
  const display = container.textContent;
  waiting[0].resolve(response(waiting[0].bounds,{work:[{scope,kind:'job',ref:{job_id:'wrong-window'}}]}));
  await old;
  assert.equal(container.textContent,display);

  const pending = view.request(true);
  view.disconnect();
  waiting[2].resolve(response(waiting[2].bounds,{work:[{scope,kind:'job',ref:{job_id:'old-connection'}}]}));
  await pending;
  assert.match(container.textContent,/Main is offline/);
  assert.doesNotMatch(container.textContent,/old-connection/);
});

test('desktop Activity mount keeps scope on the interval and does not render a late Box result',async t=>{
  documentFixture(t);
  const requests = [];
  let box = 'box';
  const sections = Object.assign(Object.create(Sections.prototype),{
    box:()=>box,boxLabel:()=>box,container:element('div'),api:{
      dashboard:request=>new Promise(resolve=>requests.push({request,resolve})),
    },
  });
  sections.mountActivityInterval(false);
  const personal = sections.activityInterval;
  assert.equal(requests[0].request.block,'interval');
  assert.equal(requests[0].request.box,'box');
  assert.equal(requests[0].request.all_boxes,undefined);
  box = 'box:company';
  personal.destroy();
  sections.mountActivityInterval(false);
  for (const [index,job] of [[0,'personal-only'],[1,'company-only']]) {
    const {resolve,request} = requests[index];
    resolve({token:request.token,activeBox:request.box,blocks:{interval:response(request,{
      work:[{scope,kind:'job',ref:{job_id:job}}],
    })}});
  }
  await Promise.resolve();
  await Promise.resolve();
  assert.match(sections.container.textContent,/company-only/);
  assert.doesNotMatch(sections.container.textContent,/personal-only/);

  const company = sections.activityInterval;
  company.scope.value = 'host';
  company.scope.onchange();
  assert.equal(requests[2].request.hostOnly,true);
  assert.equal(requests[2].request.box,'box:company');
  company.scope.value = 'box';
  company.scope.onchange();
  assert.equal(requests[3].request.hostOnly,undefined);
  const host = requests[2], current = requests[3];
  current.resolve({token:current.request.token,activeBox:box,blocks:{interval:response(current.request,{
    work:[{scope,kind:'job',ref:{job_id:'company-reloaded'}}],
  })}});
  host.resolve({token:host.request.token,activeBox:box,blocks:{interval:{...host.request,scope:'host',available:true,
    data:{version:1,work:[{scope:{node_id:'fixture-node'},kind:'service',service_id:'stale-host-only'}]},
  }}});
  await Promise.resolve();
  await Promise.resolve();
  assert.match(sections.container.textContent,/company-reloaded/);
  assert.doesNotMatch(sections.container.textContent,/stale-host-only/);
});

const jobReceipt = {source:'job_receipt',id:'event-one'};
const receiptRow = {
  scope,kind:'job',ref:{job_id:'job-one',attempt_id:'attempt-one'},
  transition:{kind:'exit',evidence:{source:'process',id:'exit-one'}},
  outcomes:[{kind:'job_result',state:'failed',evidence:jobReceipt}],
};
const verified = {outcome:'failed',at:null,lifetimeCPU:0,intervalCPU:null,truncated:false};
const attemptButtons = container => findAll(container,node=>node.tagName==='button' && node.textContent === 'Inspect attempt evidence');

test('attempt inspector uses the existing Box interval IPC and labels verified zero and unknown separately',async t=>{
  documentFixture(t);
  const requests = [];
  let evidence = verified;
  const sections = Object.assign(Object.create(Sections.prototype),{
    box:()=>'box',boxLabel:()=>'Workspace',container:element('div'),
    activityWindow:{box:'box',bounds:local},
    api:{dashboard:async request=>{
      requests.push(request);
      const interval = request.attemptEvidence
        ? {...response(request,{}),available:Boolean(evidence),evidence}
        : response(request,{work:[receiptRow,{...receiptRow,ref:{job_id:'job-only'}}]});
      return {token:request.token,activeBox:request.box,blocks:{interval}};
    }},
  });
  sections.mountActivityInterval(false);
  await Promise.resolve();
  await Promise.resolve();
  const [inspect] = attemptButtons(sections.container);
  assert.equal(attemptButtons(sections.container).length,1);
  assert.match(inspect.attributes['aria-label'],/job-one, attempt attempt-one/);
  assert.equal(findAll(sections.container,node=>node.tagName==='button' && node.textContent==='Open job record').length,2);
  await inspect.onclick();
  const [loaded, selected] = requests;
  assert.equal(selected.section,'activity');
  assert.equal(selected.block,'interval');
  assert.equal(selected.box,'box');
  assert.equal(selected.from,loaded.from);
  assert.equal(selected.until,loaded.until);
  assert.equal(selected.refresh,true);
  assert.deepEqual(selected.attemptEvidence,{
    box_id:boxID,node_id:'node-a',job_id:'job-one',attempt_id:'attempt-one',event_id:'event-one',
  });
  assert.match(sections.container.textContent,/Attempt attempt-one · Outcome failed.*Job receipt event-one · Node node-a/);
  assert.match(sections.container.textContent,/Lifetime CPU · 0 s.*Observed interval CPU · Unknown/);

  evidence = null;
  await inspect.onclick();
  assert.match(sections.container.textContent,/Not verified/);
  assert.doesNotMatch(sections.container.textContent,/Lifetime CPU/);
});

test('pending attempt evidence cannot render after a newer action or an interval context change',async t=>{
  documentFixture(t);
  for (const change of ['draft','interval','refresh','disconnect','hidden','box','superseded']) {
    let activeBox = 'box';
    const pending = [];
    const sections = Object.assign(Object.create(Sections.prototype),{
      box:()=>activeBox,boxLabel:()=>activeBox,container:element('div'),activityWindow:{box:'box',bounds:local},
      api:{dashboard:request=>{
        const reply = interval => ({token:request.token,activeBox:request.box,blocks:{interval}});
        if (request.attemptEvidence) return new Promise(resolve=>pending.push(()=>{
          resolve(reply({...response(request,{}),evidence:verified}));
        }));
        return Promise.resolve(reply(response(request,{work:[receiptRow]})));
      }},
    });
    sections.mountActivityInterval(false);
    await Promise.resolve();
    await Promise.resolve();
    const view = sections.activityInterval;
    const [inspect] = attemptButtons(sections.container);
    const row = findAll(sections.container,node=>node.className==='activity-work-row')[0];
    const read = inspect.onclick();
    assert.match(row.textContent,/Checking receipt/);
    let newer;
    switch (change) {
      case 'draft':
        view.until.value = '2026-01-02T06:02:00';
        view.until.oninput();
        break;
      case 'interval':
        view.until.value = '2026-01-02T06:02:00';
        await view.request(true);
        break;
      case 'refresh': await view.request(true); break;
      case 'disconnect': view.disconnect(); break;
      case 'hidden': document.hidden = true; break;
      case 'box': activeBox = 'box:company'; break;
      case 'superseded': newer = inspect.onclick(); break;
    }
    pending[0]();
    await read;
    assert.doesNotMatch(row.textContent,/Attempt attempt-one|Not verified/,change);
    assert.doesNotMatch(sections.container.textContent,/Lifetime CPU/,change);
    if (newer) {
      pending[1]();
      await newer;
      assert.match(row.textContent,/Attempt attempt-one · Outcome failed/);
    }
    document.hidden = false;
  }
});

test('System separates current faults, old failure evidence and missing report coverage',t=>{
  documentFixture(t);
  const container=element('div');
  const view=Object.assign(Object.create(DashboardView.prototype),{
    container,inventory(){},
  });
  const now=new Date(Date.now()-1000).toISOString();
  const report={node:'fixture-main',service:'documents',check:'recent_writes',state:'failed',
    summary:'Uploads failed',freshness:'current',observed_at:now,changed_at:now};
  const protection={available:true,data:{
    local:{available:true,last_success_at:now},
    cloud:{available:true,state:'unknown',last_success_at:now},
    coverage:{available:true,state:'partial',captured_at:now},
  }};
  view.system({health:{available:true,data:{items:[report]}},protection});
  assert.match(container.textContent,/documents · recent writes.*failed.*Uploads failed/);
  assert.match(container.textContent,/Local package.*Cloud confirmation.*No cloud confirmation.*Partial coverage/);
  assert.doesNotMatch(container.textContent,/workers|issue count|Upload confirmed/);
  container.replaceChildren();
  view.system({health:{available:true,data:{items:[{...report,state:'healthy',summary:'Uploads recovered'}]}},protection});
  assert.match(container.textContent,/No active failures in the current reports/);
  assert.doesNotMatch(container.textContent,/Uploads failed|Uploads recovered/);
  container.replaceChildren();
  view.system({health:{available:true,data:{items:[{...report,freshness:'overdue'}]}},protection});
  assert.match(container.textContent,/Overdue · last reported failed/);
  container.replaceChildren();
  view.system({health:{available:true,stale:true,data:{items:[report]}},protection},{mode:'services'});
  assert.match(container.textContent,/previous reports.*Last reported failed · offline/);
  container.replaceChildren();
  view.system({health:{available:true,data:{items:[]}}});
  assert.match(container.textContent,/No service reports for this scope/);
});

test('host selection keeps measured values when Box inspection is restricted and never requests broader data',async t=>{
  documentFixture(t);
  const requests=[];
  const view=Object.assign(Object.create(Sections.prototype),{
    box:()=> 'box',boxLabel:()=> 'Personal',dashboardBlocks:{},
    api:{dashboard:async input=>{
      requests.push(input);
      return {token:input.token,activeBox:input.box,blocks:{interval:{available:false,reason:'operator_only'}}};
    }},
  });
  view.mountHostControls(element('div'));
  const first={start:100000,end:200000,cpu_pct:0,cpu_peak_pct:8.21,cpu_temp_c:null,partial:true};
  const second={start:200000,end:300000,cpu_pct:12,cpu_temp_c:44,peak_temp_c:54};
  view.contributorBuckets=new Map([first,second].map(b=>[String(b.start),b]));
  await view.selectHostBucket(first);
  assert.match(view.contributorContent.textContent,/0\.0% average.*8\.2% peak.*Partial coverage.*restricted to Main/);
  assert.doesNotMatch(view.contributorContent.textContent,/Temperature|No measured/);
  assert.equal(view.intervalDetails.hidden,true);
  await view.selectHostBucket(second);
  assert.match(view.contributorContent.textContent,/12\.0% average.*44\.0°C average.*54\.0°C peak/);
  assert.doesNotMatch(view.contributorContent.textContent,/8\.2%|Partial coverage/);
  assert.equal(requests.length,1);
  assert.equal(requests[0].boxTransport,true);
  assert.equal(requests[0].box,'box');
  view.mainWide=true;
  await view.selectHostBucket(first);
  assert.match(view.contributorContent.textContent,/8\.2% peak/);
  assert.doesNotMatch(view.contributorContent.textContent,/restricted/);
  assert.equal(requests.length,1);
});

test('host history uses dated points, preserves zero and breaks at absent and partial observations',()=>{
  const from='2026-01-02T03:00:00Z', until='2026-01-02T03:05:00Z';
  const at=minute=>new Date(Date.parse(from)+minute*60_000).toISOString();
  const bucket=(minute,coverage,cpu)=>({start:at(minute),end:at(minute+1),covered_seconds:coverage,cpu_pct:cpu,cpu_temp_c:null});
  const result=hostHistoryPoints({from,until,step_seconds:60,
    buckets:[bucket(0,60,0),bucket(2,60,12),bucket(2,60,99),bucket(3,8,36),bucket(4,0,45)],
    gaps:[{start:at(1),end:at(2)}],
  });
  assert.equal(result.buckets.length,4);
  assert.deepEqual(hostMetricSeries(result.buckets,'cpu_pct').map(point=>point.y),[0,null,12,null,36,null,null]);
  assert.equal(result.buckets[2].partial,true);
  assert.equal(result.buckets[3].cpu_pct,null);
  assert.equal(hostHistoryPoints({from,until,step_seconds:0,buckets:[]}),null);
});
