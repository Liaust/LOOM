import {execFile} from 'node:child_process';
import {promisify} from 'node:util';
import {validActivityID} from './activity-evidence.mjs';
import {BoxRoots,isBoxRef} from './box-roots.mjs';
import {hostRanges,hostHistoryPoints,hostHistoryBoundary} from './workspace-presentation.mjs';

const specs = {
  projects: [['projects','/v1/projects/overview',30_000],['runtime','/v1/system/runtime',15_000]],
  activity: [['jobs','/v1/jobs/overview',15_000]],
  schedules: [['hermes','/v1/schedules/hermes',60_000],['hermesManagement','/v1/schedules/hermes/workspace',60_000]],
  system: [['health','/v1/system/health',15_000],['protection','/v1/system/protection',60_000]],
};
const hostSpecs = [['host','/v1/system/host',5_000],['history','/v1/system/host/history',15_000]];

const intervalRoute = '/v1/activity/interval';
const intervalTTL = 15_000;
const maxInterval = 7 * 24 * 60 * 60 * 1000;
const rfc3339 = /^(\d{4}-\d{2}-\d{2})T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/;
const jobOutcomes = new Set(['unknown','succeeded','failed','cancelled','timed_out']);
const execute = promisify(execFile);

function intervalTime(value) {
  const day = typeof value === 'string' && value.length <= 256 && value.match(rfc3339)?.[1];
  if (!day) return NaN;
  const midnight = new Date(`${day}T00:00:00Z`);
  return Number.isFinite(midnight.getTime()) && midnight.toISOString().startsWith(day) ? Date.parse(value) : NaN;
}

function intervalBounds({from, until}) {
  const start = intervalTime(from), end = intervalTime(until);
  if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start || end - start > maxInterval) {
    throw Error('Choose an increasing interval of up to seven days.');
  }
  return {from, until};
}

function operatorCLI(sudoPaths) {
  if (sudoPaths === undefined) return ['loom','--json'];
  let paths;
  try { paths = JSON.parse(sudoPaths); } catch { return null; }
  // OpenSSH joins these words for the remote shell. Keep operator-supplied
  // paths absolute and shell-inert, without baking the binding into the app.
  const safePath = path => typeof path === 'string' && path.length <= 512 &&
    /^\/(?:[a-zA-Z0-9_.-]+\/)*[a-zA-Z0-9_.-]+$/.test(path) &&
    !path.split('/').some(part => part === '.' || part === '..');
  if (!Array.isArray(paths) || paths.length !== 2 || !paths.every(safePath)) return null;
  const [binary,config] = paths;
  return ['sudo','-n',binary,'--config',config,'--json'];
}

function operatorIntervalArgs(query) {
  const {from,until} = intervalBounds(query);
  const {hostOnly,box_id,node_id,job_id,limit} = query;
  const narrowed = node_id !== undefined || job_id !== undefined;
  if ((hostOnly !== undefined && typeof hostOnly !== 'boolean') ||
      (hostOnly ? box_id !== undefined || narrowed : typeof box_id !== 'string' || !isBoxRef(`box:${box_id}`)) ||
      (narrowed && (!validActivityID(node_id) || !validActivityID(job_id))) ||
      limit !== (narrowed ? 100 : 40)) throw Error('Invalid Activity operator query.');

  // SSH joins the remote command words before a shell parses them. Keep
  // valid opaque IDs literal, including shell characters in older records.
  const filter = (flag, value) => /^[a-zA-Z0-9_.:-]+$/.test(value)
    ? `--${flag}=${value}` : `'--${flag}=${value.replaceAll("'", "'\\''")}'`;
  const scope = hostOnly ? ['--host-only'] : [filter('box',box_id)];
  if (narrowed) scope.push(filter('node',node_id),filter('job',job_id));
  return [...scope,'--from',from,'--until',until,'--limit',String(limit)];
}

// Reuse the configured operator SSH alias and one native CLI invocation per
// read. The launch binding is fixed before renderer requests arrive.
export function operatorActivity(host, run = execute, sudoPaths) {
  if (host === undefined && sudoPaths === undefined) return null;
  const cli = typeof host === 'string' && /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$/.test(host) && operatorCLI(sudoPaths);
  return async (query, {signal}) => {
    if (!cli) throw Object.assign(Error('Invalid operator Activity binding.'), {code:'activity.operator_binding_invalid'});
    const args = operatorIntervalArgs(query);
    let result, failed;
    try {
      result = await run('/usr/bin/ssh', [
        '-T', '-S', 'none', '-o', 'BatchMode=yes', '-o', 'StrictHostKeyChecking=yes',
        '-o', 'ClearAllForwardings=yes', '-o', 'ForwardAgent=no', '-o', 'ForwardX11=no',
        '-o', 'PermitLocalCommand=no', '-o', 'ConnectTimeout=5', '--', host,
        ...cli,'activity','explain',...args,
      ], {signal, timeout:8000, maxBuffer:1024*1024});
    } catch (error) {
      // The CLI writes structured denials to stdout and exits nonzero. Read
      // only the known error codes. A failed SSH command cannot return data.
      result = error;
      failed = true;
    }
    let reply;
    try { reply = JSON.parse(result?.stdout); } catch { /* No typed reply. */ }
    // The v2.2 CLI adds interface help and distinct nonzero statuses.
    // Activity's wire payload remains an envelope on old and new binaries.
    if (!failed && reply?.ok === true && !Object.hasOwn(reply, 'error')) return reply;
    const code = reply?.ok === false && !Object.hasOwn(reply, 'data') ? reply.error?.code : null;
    const status = ['activity.recorder_local_required','activity.scope_denied'].includes(code) ? 403 : undefined;
    throw Object.assign(Error('Activity history is unavailable.'), {status, code:status ? code : undefined});
  };
}

function validInterval(data, boxID, hostOnly, bounds, operator) {
  let node;
  const start = intervalTime(bounds.from), end = intervalTime(bounds.until);
  const enclosed = range => {
    if (range === undefined) return true;
    const from = intervalTime(range?.from), until = intervalTime(range?.until);
    return start <= from && from <= until && until <= end;
  };
  const list = (items, check) => items === undefined || Array.isArray(items) && items.every(check);
  const scoped = item => {
    if (!hostOnly) return item?.scope?.box_id === boxID && (!operator || validActivityID(item.scope.node_id));
    const scope = item?.scope;
    if (scope?.box_id || !validActivityID(scope?.node_id) || (node && node !== scope.node_id)) return false;
    node = scope.node_id;
    return true;
  };
  const gap = item => Boolean(item && (!item.scope || scoped(item)) && (!operator || enclosed(item.window)));
  const work = item => {
    if (!scoped(item)) return false;
    if (operator && !enclosed(item.observed)) return false;
    if (operator && item.transition) {
      const at = intervalTime(item.transition.at);
      if (!(start <= at && at < end)) return false;
    }
    const run = item.service_run;
    return run === undefined || hostOnly && item.kind === 'service' && validActivityID(item.service_id) && !item.cost &&
      validActivityID(run?.boot_id) && validActivityID(run?.invocation_id) &&
      Number.isSafeInteger(run.start_monotonic_us) && run.start_monotonic_us > 0 &&
      ['launch','exit'].includes(item.transition?.kind);
  };
  const at = intervalTime(data?.last_observed_at);
  return data?.version === 1 && (!operator || enclosed(data.covered) &&
    (data.last_observed_at === undefined || start <= at && at <= end)) && list(data.work, work) &&
    list(data.trend, item => scoped(item) && (!operator || enclosed(item.window) && enclosed(item.covered)) && list(item.gaps, gap)) &&
    list(data.gaps, gap);
}

function attemptEvidence(data, target, bounds) {
  const matchesAttempt = (scope, ref) => scope?.box_id === target.box_id && scope.node_id === target.node_id &&
    ref?.job_id === target.job_id && ref.attempt_id === target.attempt_id;
  const matchesEvent = evidence => evidence?.source === 'job_receipt' && evidence.id === target.event_id;
  const matches = (data.work || []).filter(item => item.kind === 'job' && matchesAttempt(item.scope, item.ref));
  if (matches.length !== 1) return null;

  const [{transition, outcomes, evidence}] = matches;
  const results = Array.isArray(outcomes)
    ? outcomes.filter(outcome => outcome?.kind === 'job_result' && matchesEvent(outcome.evidence))
    : [];
  const transitionMatches = matchesEvent(transition?.evidence);
  if (!transitionMatches && !results.length && !(Array.isArray(evidence) && evidence.some(matchesEvent))) return null;

  const start = intervalTime(bounds.from), end = intervalTime(bounds.until);
  const at = transitionMatches ? intervalTime(transition.at) : null;
  if (transitionMatches && !(start <= at && at < end)) return null;

  // Work cost mixes the two measurement kinds. Sum only represented, exact-attempt trend buckets.
  const reading = {process_lifetime:null,process_sample:null};
  for (const bucket of data.trend || []) {
    if (!Object.hasOwn(reading, bucket.kind) || !matchesAttempt(bucket.scope, bucket.work)) continue;
    const from = intervalTime(bucket.covered?.from), until = intervalTime(bucket.covered?.until);
    const ns = bucket.counters?.cpu_nanoseconds;
    if (!(start <= from && from <= until && until <= end) || !Number.isInteger(ns) || ns < 0) continue;
    reading[bucket.kind] = (reading[bucket.kind] ?? 0) + ns;
  }
  const outcome = results.length === 1 && jobOutcomes.has(results[0].state) ? results[0].state : 'unknown';
  return {
    outcome,
    at:transitionMatches ? transition.at : null,
    lifetimeCPU:reading.process_lifetime,
    intervalCPU:reading.process_sample,
    truncated:data.truncated === true,
  };
}

function intervalFailure(error) {
  if (error?.code === 'activity.operator_binding_invalid') return 'operator_binding_invalid';
  if (error?.status === 403 && error.code === 'activity.recorder_local_required') return 'operator_only';
  if ([401, 403].includes(error?.status)) return 'denied';
  if ([404, 405, 501].includes(error?.status)) return 'unsupported';
  return 'unavailable';
}

export const chronological = items => [...items].sort((a,b)=>(b.at||'').localeCompare(a.at||'')||`${a.owner}:${a.id}`.localeCompare(`${b.owner}:${b.id}`));

export class Dashboard {
  constructor(remote,{boxes=new BoxRoots(),activityOperator=operatorActivity(process.env.LOOM_ACTIVITY_OPERATOR_SSH_HOST,
    execute,process.env.LOOM_ACTIVITY_OPERATOR_SUDO_PATHS)}={}){
    this.remote=remote;this.boxes=boxes;this.activityOperator=activityOperator;this.cache=new Map();this.failures=new Map();
  }
  setBoxes(boxes){
    this.boxes=boxes instanceof BoxRoots?boxes:new BoxRoots(boxes);
    if (this.intervalSelection && !this.intervalBoxCurrent(this.intervalSelection)) this.cancelInterval();
    if(this.controllerSelection&&!this.intervalBoxCurrent(this.controllerSelection))this.cancel();
  }
  selection(input={}){return this.boxes.selection({...input,root:isBoxRef(input.root)?input.root:undefined});}
  intervalBoxCurrent(selection){
    if (!selection.root) return true;
    try {
      const current = this.boxes.identity(selection.root);
      return current.box_id === selection.box_id && current.box_key === selection.box_key;
    } catch { return false; }
  }
  cancel(input){
    const scope = input && JSON.stringify(this.selection(input));
    if (!scope || scope === this.controllerScope) {
      this.controller?.abort();
      this.controller = null;
      this.controllerSelection = null;
    }
    if (!scope || scope === JSON.stringify(this.intervalSelection)) this.cancelInterval();
  }
  cancelInterval(){
    this.intervalController?.abort();
    this.intervalController = null;
    this.intervalSelection = null;
  }
  async readInterval(input, selection) {
    this.cancelInterval();
    const bounds = intervalBounds(input);
    if (input.hostOnly !== undefined && typeof input.hostOnly !== 'boolean') throw Error('Invalid Activity scope.');
    const hostOnly = input.hostOnly === true;
    const box_id = hostOnly ? undefined : selection.box_id;
    const result = {section:'activity',token:input.token,activeBox:selection.root,box_id,scope:hostOnly?'host':'box',blocks:{}};
    const complete = value => {
      result.blocks.interval = {...value,...bounds,...(hostOnly ? {scope:'host'} : {box_id})};
      return result;
    };
    const target = input.attemptEvidence;
    if (hostOnly && (target !== undefined || input.box_id !== undefined || selection.all_boxes)) {
      throw Error('Host Activity takes no Box or job selection.');
    }
    const operator = input.boxTransport===true&&!hostOnly?null:this.activityOperator;
    if (hostOnly && !operator) return complete({available:false,reason:'operator_connection_required'});
    if (!hostOnly && !box_id) return complete({available:false,reason:'single_box_required'});
    if (target !== undefined && (target?.box_id !== box_id ||
        ![target.node_id,target.job_id,target.attempt_id,target.event_id].every(validActivityID))) {
      throw Error('Invalid Activity attempt evidence request.');
    }
    const query = {...(hostOnly ? {hostOnly:true} : {box_id}), ...bounds, limit:target ? 100 : 40,
      ...(target && {node_id:target.node_id,job_id:target.job_id})};
    // Operator reads and exact attempts recheck access on each request.
    const key = target || operator ? null : JSON.stringify([intervalRoute, selection, query]);
    const previous = key && this.cache.get(key);
    if (!input.refresh && previous && Date.now() - previous.savedAt < intervalTTL) {
      return complete({...structuredClone(previous), cached: true});
    }

    const controller = new AbortController();
    this.intervalController = controller;
    this.intervalSelection = selection;
    const isCurrent = () => !controller.signal.aborted && this.intervalBoxCurrent(selection);
    try {
      const {data} = operator
        ? await operator(query,{signal:controller.signal})
        : await this.remote.api(intervalRoute, query, {signal:controller.signal});
      if (!isCurrent()) return result;
      if (!validInterval(data, box_id, hostOnly, bounds, Boolean(operator))) {
        if (key) this.cache.delete(key);
        return complete({available: false, reason: 'unsupported_response'});
      }
      if (target) {
        const evidence = attemptEvidence(data, target, bounds);
        return evidence ? complete({available:true,evidence}) : complete({available:false,reason:'not_verified'});
      }
      const value = {available: true, data, savedAt: Date.now(), cached: false};
      if (key) {
        this.cache.set(key, structuredClone(value));
        if (this.cache.size > 32) this.cache.delete(this.cache.keys().next().value);
      }
      return complete(value);
    } catch (error) {
      if (!isCurrent()) return result;
      if (key) this.cache.delete(key);
      return complete({available: false, reason: intervalFailure(error)});
    } finally {
      if (this.intervalController === controller) {
        this.intervalController = null;
        this.intervalSelection = null;
      }
    }
  }
  async read(input={},publish=()=>{}){
    const {section,token,refresh=false,block}=input;
    if(!specs[section]||typeof token!=='string'||token.length>100)throw Error('Invalid dashboard request');
    const interval = section === 'activity' && block === 'interval';
    const hostRange=section==='activity'&&input.hostRange;
    if(hostRange&&(typeof hostRange!=='string'||!Object.hasOwn(hostRanges,hostRange)))throw Error('Invalid host history range');
    const requests=hostRange?[...hostSpecs,...specs[section]]:specs[section];
    if(block&&!interval&&!requests.some(s=>s[0]===block))throw Error('Invalid dashboard block');
    const report=input.healthReport;
    if(report!==undefined&&(section!=='system'||block!=='health'||
      ![report?.service,report?.check].every(key=>typeof key==='string'&&/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(key))))
      throw Error('Invalid service evidence key.');
    let capturedSelection;
    try{capturedSelection=this.selection(input);}
    catch(error){
      if(section!=='system'||input.box===undefined)throw error;
      // The selected Box may disappear while System is open. Leave that
      // Health block unavailable and still read the independent protection.
      capturedSelection={};
    }
    const selection=section==='system'?{}:capturedSelection;
    if (interval) return this.readInterval(input, selection);
    const jobHistory = section === 'activity' && input.jobHistory === true;
    const query={};
    if(section==='projects'){
      if(input.query&& (typeof input.query!=='string'||input.query.length>160))throw Error('Invalid project query');
      if(input.cursor&&(typeof input.cursor!=='string'||input.cursor.length>1024))throw Error('Invalid cursor');
      Object.assign(query,{limit:24,...input.query?{query:input.query}:{},...input.cursor?{cursor:input.cursor}:{}});
    }
    if(jobHistory)query.limit=30;
    else if(section==='activity'){
      query.hours=input.hours===1?1:24;
      if(input.state&&!['all','running','queued','attention','completed'].includes(input.state))throw Error('Invalid job state');
      if(input.state)query.state=input.state;
      if(input.since||input.until){if(!Number.isFinite(Date.parse(input.since))||!Number.isFinite(Date.parse(input.until)))throw Error('Invalid job window');query.since=input.since;query.until=input.until;}
    }
    const historyUntil=hostRange?hostHistoryBoundary(hostRange):null;
    const historyQuery=hostRange?{from:new Date(historyUntil-hostRanges[hostRange]*60_000).toISOString(),
      until:new Date(historyUntil).toISOString()}:undefined;
    const scopeKey = JSON.stringify(capturedSelection);
    if (section !== 'activity' || JSON.stringify(this.intervalSelection) !== scopeKey) this.cancelInterval();
    this.controller?.abort();const controller=new AbortController();this.controller=controller;this.controllerScope=scopeKey;this.controllerSelection=capturedSelection;
    const context={...selection,scope:section==='system'?'system':selection.all_boxes?'all_boxes':'box',...(capturedSelection.root?{activeBox:capturedSelection.root}:{})};
    const result={section,token,...context,blocks:{}};
    const isCurrent=()=>!controller.signal.aborted&&this.intervalBoxCurrent(capturedSelection);
    await Promise.all(requests.filter(([name])=>{
      if(block)return block===name;
      if(input.hostOverview===true&&hostRange&&name==='jobs')return false;
      return name!=='history'||input.hostHistory!==false;
    }).map(async([name,route,ttl])=>{
      const blockSelection=name==='health'&&input.box!==undefined?capturedSelection:selection;
      const scoped=['projects','jobs','hermes','hermesManagement'].includes(name)||name==='health'&&input.box!==undefined;
      const scope=scoped?(blockSelection.all_boxes?'all_boxes':'box'):'system';
      if(name==='hermesManagement'&&selection.all_boxes||name==='health'&&scoped&&!blockSelection.box_id){const value={available:false,scope,reason:'single_box_required'};result.blocks[name]=value;publish({kind:'dashboard',token,section,...context,name,value});return;}
      const headers=name==='health'&&scoped?{'X-Loom-Box':blockSelection.box_id}:undefined;
      const q=name==='history'?historyQuery:name==='health'?(report?
        {history:true,service:report.service,check:report.check,limit:20}:{}):{
        ...(['projects','jobs'].includes(name)?query:{}),...(scoped?blockSelection:{})};
      const listJobs=name==='jobs'&&jobHistory;
      const source=listJobs?'/v1/jobs':route;
      const globalRead=['host','history'].includes(name);
      const key=JSON.stringify([this.remote.host,source,q,globalRead?'host':blockSelection,name==='history'?hostRange:null]);
      let previous=this.cache.get(key);
      // A rolling window moves at minute boundaries. A failure may retain a
      // dated snapshot of the same range, never one from a different target.
      const lastHistoryKey=JSON.stringify([this.remote.host,source,'last',hostRange]);
      if(name==='history'&&!previous)previous=this.cache.get(lastHistoryKey);
      let value;
      const failure=this.failures.get(key);
      if(!refresh&&failure&&Date.now()<failure.retryAt)value=structuredClone(failure.value);
      else if(!refresh&&previous&&(name==='history'?this.cache.has(key):Date.now()-previous.savedAt<ttl))value={...structuredClone(previous),cached:true};
      else {
        try{
          const response=(await this.remote.api(source,q,{signal:controller.signal,headers,...name==='hermesManagement'?{method:'POST',body:{operation:'workspace_info',include_names:true,profile:selection.root&&selection.root!=='box'?'':'mina'}}:{}})).data;
          if(!isCurrent())return;
          // The job list includes full records. Publish only inventory fields to the renderer.
          const data=listJobs?{items:response.slice(0,query.limit).map(({job_id,job_type,status,failure_code,updated_at})=>({
            job_id,job_type,status,failure_code,updated_at,
          }))}:response;
          if(name==='health'&&(!Array.isArray(data?.items)||data.items.some(item=>!item||(item.box_id||'')!==(scoped?blockSelection.box_id:'')||
            report&&(item.service!==report.service||item.check!==report.check))))
            throw Object.assign(Error('Invalid service health response'),{reason:'unsupported_response'});
          if(name==='history'){
            const history=hostHistoryPoints(data);
            if(!history||history.from!==Date.parse(q.from)||history.until!==Date.parse(q.until))
              throw Object.assign(Error('Invalid host history response'),{reason:'unsupported_response'});
          }
          value={data,available:true,scope,scopeLabel:scope==='system'?'Main-wide':scope==='all_boxes'?'All Boxes':'Selected Box',observedAt:data.observed_at||data.host?.generated_at||new Date().toISOString(),savedAt:Date.now(),cached:false};
          this.cache.set(key,structuredClone(value));
          if(name==='history')this.cache.set(lastHistoryKey,structuredClone(value));
          while(this.cache.size>32)this.cache.delete(this.cache.keys().next().value);
          this.failures.delete(key);
        }catch(e){
          if(!isCurrent())return;
          const reason=e.reason||(['history','health'].includes(name)?intervalFailure(e):undefined);
          value=previous&&!['denied','operator_only','unsupported','unsupported_response'].includes(reason)
            ?{...structuredClone(previous),cached:true,stale:true,error:'Owner unavailable; showing the previous snapshot'}
            :{available:false,scope,reason,error:Number.isInteger(e.status)?`Owner unavailable (HTTP ${e.status})`:'Main unavailable'};
          if(!value.available){
            this.cache.delete(key);
            if(name==='history')this.cache.delete(lastHistoryKey);
          }
          this.failures.set(key,{value:structuredClone(value),retryAt:Date.now()+Math.min(120_000,ttl*2**Math.min(3,failure?.attempts||0)),attempts:(failure?.attempts||0)+1});
          if(this.failures.size>32)this.failures.delete(this.failures.keys().next().value);
        }
      }
      if(isCurrent()){result.blocks[name]=value;publish({kind:'dashboard',token,section,...context,name,value});}
    }));
    if(this.controller===controller){this.controller=null;this.controllerSelection=null;}
    return result;
  }
}
