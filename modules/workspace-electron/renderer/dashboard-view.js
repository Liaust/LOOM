import {Chart,LineController,LineElement,PointElement,LinearScale,Tooltip} from 'chart.js';
import {protectionPresentation,hostHistoryPoints,hostMetricSeries,hostReading,healthReports} from '../src/workspace-presentation.mjs';
import {validActivityID} from '../src/activity-evidence.mjs';
Chart.register(LineController,LineElement,PointElement,LinearScale,Tooltip);
const node=(tag,cls,text)=>{const n=document.createElement(tag);if(cls)n.className=cls;if(text!==undefined)n.textContent=text;return n;};
const date=v=>v?new Date(v).toLocaleString():'Unknown';
const clock=v=>new Date(v).toLocaleTimeString([],{hour:'2-digit',minute:'2-digit'});
const number=v=>Number.isFinite(v)?v.toLocaleString():'—';
const human=v=>String(v||'unknown').replaceAll('_',' ');
const timeFormat = new Intl.DateTimeFormat(undefined, {dateStyle:'medium',timeStyle:'medium'});
const intervalReasons = {
  operator_only: 'Detailed process history is available only to the local operator on Main.',
  operator_connection_required: 'Main host history requires a configured operator connection.',
  operator_binding_invalid: 'The configured Activity operator binding is invalid.',
  denied: 'History access was denied.',
  unsupported: 'This version of Main does not serve Activity history.',
  unsupported_response: 'Main sent an incompatible Activity history response.',
  single_box_required: 'Activity history requires a registered Box.',
  unavailable: 'Activity history is unavailable.',
};
const gapLabels = {
  missing_source: 'Missing source', partial_coverage: 'Partial coverage', lost_samples: 'Lost samples',
  counter_reset: 'Counter reset', unsupported: 'Unsupported source', source_denied: 'Source denied',
  sampling_drift: 'Sampling drift', history_unavailable: 'History unavailable',
};
const transitionLabels = {
  receipt: 'Receipt retained', launch: 'Launch observed', exit: 'Exit observed',
  job_result: 'Result recorded', capability_receipt: 'Capability receipt retained',
};

function rangeLabel(window) {
  const start = Date.parse(window?.from), end = Date.parse(window?.until);
  return Number.isFinite(start) && Number.isFinite(end) && end > start
    ? timeFormat.formatRange(start, end) : 'Time range unknown';
}

function localDateTime(at) {
  const local = new Date(at - new Date(at).getTimezoneOffset() * 60_000);
  return local.toISOString().slice(0, 19);
}

function activityCPU(counters) {
  const ns = counters?.cpu_nanoseconds;
  return Number.isFinite(ns) && ns >= 0 ? ns : null;
}

function durationNS(ns) {
  if (ns > 0 && ns < 1000) return `${number(ns)} ns`;
  if (ns > 0 && ns < 1_000_000) return `${number(ns / 1000)} µs`;
  if (ns > 0 && ns < 1_000_000_000) return `${number(ns / 1_000_000)} ms`;
  return `${number(ns / 1_000_000_000)} s`;
}

const cpuLabel = ns => ns === null ? 'CPU unknown' : `${durationNS(ns)} CPU`;

function resourceBytes(counters) {
  const metrics = [['read_bytes','Read'],['write_bytes','Wrote'],['receive_bytes','Received'],['send_bytes','Sent']];
  return metrics.filter(([key])=>Number.isFinite(counters?.[key])).map(([key,label])=>{
    const value = counters[key];
    const unit = Math.min(3,Math.max(0,Math.floor(Math.log(Math.max(1,value))/Math.log(1024))));
    return `${label} ${number(value/1024**unit)} ${['B','KiB','MiB','GiB'][unit]}`;
  }).join(' · ');
}

function workName(work) {
  return work.ref?.job_id || work.work?.job_id || work.service_id ||
    (work.process?.pid ? `Process ${work.process.pid}` : human(work.kind));
}

function serviceEvidence(service, now) {
  const timestamp = service.observed_at;
  const day = typeof timestamp === 'string' &&
    timestamp.match(/^(\d{4}-\d{2}-\d{2})T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/)?.[1];
  if (!day) return {state:'not observed',at:null};
  const dayStart = new Date(`${day}T00:00:00Z`);
  const observed = Date.parse(service.observed_at);
  if (!Number.isFinite(observed) || observed > now || !Number.isFinite(dayStart.getTime()) || dayStart.toISOString().slice(0,10) !== day) {
    return {state:'not observed',at:null};
  }
  return {state:now - observed > 300_000 ? 'stale' : service.health,at:timestamp};
}

function intervalRows(parent, tag, rows, extraLabel) {
  const list = node(tag,'activity-interval-list');
  list.setAttribute('role','list');
  list.append(...rows.slice(0,6));
  parent.append(list);
  if (rows.length <= 6) return;
  const details = node('details','activity-evidence');
  const extra = node(tag,'activity-interval-list');
  extra.setAttribute('role','list');
  extra.append(...rows.slice(6));
  details.append(node('summary','',`Show ${rows.length-6} more ${extraLabel}`),extra);
  parent.append(details);
}

export function renderHostReadings(container,bucket){
  container.replaceChildren();
  for(const [name,mean,peak,unit] of [
    ['CPU',bucket.cpu_pct,bucket.cpu_peak_pct,'%'],
    ['Temperature',bucket.cpu_temp_c,bucket.peak_temp_c,'°C'],
  ]){
    const values=[];
    if(Number.isFinite(mean))values.push(`${mean.toFixed(1)}${unit} average`);
    if(Number.isFinite(peak))values.push(`${peak.toFixed(1)}${unit} peak`);
    if(values.length)container.append(node('div','',`${name} · ${values.join(' · ')}`));
  }
  if(bucket.partial)container.append(node('small','section-qualification','Partial coverage'));
}

export function renderBoxContributors(container,interval,boxLabel){
  container.replaceChildren();
  if(!interval?.available){
    const message=interval?.reason==='operator_only'?'Process details are restricted to Main.':
      interval?.reason==='denied'?`Process details for ${boxLabel} are restricted.`:'Process details unavailable.';
    container.append(node('p','section-qualification',message));
    return;
  }
  const data=interval.data;
  const measured=(data?.work||[]).flatMap(item=>{
    const cpu=activityCPU(item.counters);
    return item.kind==='process_sample'&&cpu!==null?[{item,cpu}]:[];
  }).sort((a,b)=>b.cpu-a.cpu).slice(0,5);
  if(!measured.length){
    container.append(node('p','section-qualification',`No measured process contributors available for ${boxLabel} in this interval.`));
    return;
  }
  container.append(node('h3','',`Measured contributors · ${boxLabel}`));
  const list=node('ol','host-contributors');
  for(const {item,cpu} of measured)list.append(node('li','',`${workName(item)} · ${durationNS(cpu)} CPU`));
  container.append(list);
}

export class ActivityIntervalView {
  constructor({container, boxLabel, bounds, load, loadAttempt, openJob, allowHost = true, isActive = () => true, now = Date.now()}) {
    this.load = load;
    this.loadAttempt = loadAttempt;
    this.openJob = openJob;
    this.isActive = isActive;
    this.generation = 0;
    const heading = node('h2','', 'Interval history');
    const context = node('p','section-qualification');
    const form = node('form','activity-interval-controls');
    const sourceField = node('label','','Evidence');
    this.scope = node('select');
    const boxOption = node('option','',boxLabel), hostOption = node('option','','Main host (operator)');
    boxOption.value = 'box'; hostOption.value = 'host';
    this.scope.append(boxOption);
    if(allowHost)this.scope.append(hostOption);
    else sourceField.hidden=true;
    this.scope.value = 'box';
    const updateContext = () => {
      context.textContent = `${this.scope.value === 'host' ? 'Main host' : boxLabel} · ${timeFormat.resolvedOptions().timeZone}`;
    };
    updateContext();
    this.scope.onchange = () => { updateContext(); void this.request(); };
    sourceField.append(this.scope);
    form.append(sourceField);
    const initial = bounds || {from:localDateTime(now - 3_600_000),until:localDateTime(now)};
    for (const [key,label] of [['from','From'],['until','Until']]) {
      const field = node('label','',label);
      const input = node('input');
      input.type = 'datetime-local';
      input.required = true;
      input.step = '1';
      input.value = initial[key];
      input.oninput = () => this.clearAttemptEvidence();
      this[key] = input;
      field.append(input);
      form.append(field);
    }
    const apply = node('button','action-button','Load interval');
    apply.type = 'submit';
    form.append(apply);
    form.onsubmit = event => {
      event.preventDefault();
      void this.request(true);
    };
    this.status = node('p','section-qualification');
    this.status.setAttribute('role','status');
    this.content = node('div','activity-interval-results');
    container.append(heading, context, form, this.status, this.content);
  }

  get fields() { return {from:this.from.value,until:this.until.value}; }

  destroy() {
    this.generation++;
    this.attemptRequest = null;
    this.content.replaceChildren();
    this.status.textContent = '';
    this.status.removeAttribute('title');
  }

  disconnect() {
    this.destroy();
    this.status.textContent = 'Main is offline. See job history below.';
  }

  async request(refresh = false) {
    const generation = ++this.generation;
    this.attemptRequest = null;
    const isCurrent = () => this.generation === generation && this.isActive();
    const start = Date.parse(this.from.value), end = Date.parse(this.until.value);
    this.content.replaceChildren();
    this.status.removeAttribute('title');
    if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start || end - start > 7 * 86_400_000) {
      this.status.textContent = 'Choose an increasing interval of up to seven days.';
      return;
    }
    const bounds = {from:new Date(start).toISOString(),until:new Date(end).toISOString()};
    const hostOnly = this.scope.value === 'host';
    this.status.textContent = 'Loading interval…';
    try {
      const result = await this.load(hostOnly ? {...bounds,hostOnly:true} : bounds, refresh);
      if (!isCurrent()) return;
      if (result?.from !== bounds.from || result.until !== bounds.until || (result.scope === 'host') !== hostOnly || !result.available) {
        this.status.textContent = `${intervalReasons[result?.reason] || intervalReasons.unavailable} See job history below.`;
        return;
      }
      this.renderInterval(result, isCurrent);
    } catch {
      if (isCurrent()) {
        this.content.replaceChildren();
        this.status.textContent = 'Activity history is unavailable. See job history below.';
      }
    }
  }

  renderInterval({data, from, until, cached, box_id, scope}, isCurrent) {
    const work = data.work || [], trend = data.trend || [];
    const gaps = new Map();
    const recordGap = (gap, fallback) => {
      const window = gap.window || fallback;
      const key = JSON.stringify([gap.reason,gap.source,gap.scope?.node_id,window?.from,window?.until,gap.lost_records]);
      gaps.set(key,{...gap,window});
    };
    for (const gap of data.gaps || []) recordGap(gap);
    for (const bucket of trend) for (const gap of bucket.gaps || []) recordGap(gap,bucket.window);
    this.status.textContent = [`Selected interval · ${rangeLabel({from,until})}`, cached && 'Cached history',
      data.last_observed_at && `Last evidence ${date(data.last_observed_at)}`,
      (gaps.size || data.truncated) && 'Partial evidence'].filter(Boolean).join(' · ');
    this.status.title = `${from} – ${until}`;
    if (!work.length && !trend.length && !gaps.size && !data.truncated) {
      this.content.append(node('p','dashboard-empty','No retained Activity evidence in this interval.'));
      return;
    }
    if (data.truncated) {
      const interrupted = [...gaps.values()].some(gap => gap.reason === 'history_unavailable');
      const message = interrupted
        ? 'Part of the history was unavailable. Showing the evidence received.'
        : 'The response reached its limit. A shorter interval may show more detail.';
      this.content.append(node('p','section-qualification warning',message));
    }

    const measured = trend.filter(bucket => activityCPU(bucket.counters) !== null || resourceBytes(bucket.counters));
    if (measured.length || gaps.size) {
      const trendSection = node('section','activity-interval-trend');
      trendSection.append(node('h3','','Resource trend'));
      if (scope === 'host') {
        trendSection.append(node('p','section-qualification','Host and service CPU are inclusive. Process measurements overlap those totals.'));
      }
      this.renderTrend(trendSection,measured,[...gaps.values()]);
      this.content.append(trendSection);
    }
    if (work.length) {
      const workSection = node('section','activity-interval-work');
      workSection.append(node('h3','','Top work in this interval'));
      if (scope === 'host') {
        workSection.append(node('p','section-qualification','Service runs come from native manager snapshots. Runs replaced between snapshots can be missed.'));
      }
      intervalRows(workSection,'ol',work.map(item=>this.renderWork(item,box_id,{from,until},isCurrent)),'work records');
      this.content.append(workSection);
    }
  }

  renderTrend(section, trend, gaps) {
    const max = Math.max(1,...trend.map(bucket => activityCPU(bucket.counters) ?? 0));
    const rows = trend.map(bucket=>{
      const when = bucket.covered || bucket.window;
      const cpu = activityCPU(bucket.counters);
      const row = node('li','activity-trend-row');
      const label = node('strong','',workName(bucket));
      const time = node('span','section-qualification',`${bucket.covered ? 'Observed' : 'Bucket'} · ${rangeLabel(when)}`);
      if (when) time.title = `${when.from} – ${when.until}`;
      row.append(label,time,node('span','activity-trend-cost',cpuLabel(cpu)));
      if (cpu !== null) {
        const meter = node('meter','activity-trend-meter');
        meter.max = max;
        meter.value = cpu;
        meter.setAttribute('aria-label',`${workName(bucket)} · ${cpuLabel(cpu)}`);
        row.append(meter);
      }
      const traffic = resourceBytes(bucket.counters);
      if (traffic) row.append(node('p','section-qualification activity-trend-bytes',traffic));
      return row;
    });
    if (rows.length) intervalRows(section,'ul',rows,'samples');
    else section.append(node('p','dashboard-empty','No measured resource samples in this interval.'));
    if (!gaps.length) return;
    const missing = node('ul','activity-interval-list activity-interval-gaps');
    for (const gap of gaps.sort((a,b)=>(a.window?.from || '').localeCompare(b.window?.from || ''))) {
      const loss = Number.isFinite(gap.lost_records) ? ` · ${number(gap.lost_records)} records lost` : '';
      const entry = node('li','',`Gap · ${gapLabels[gap.reason] || human(gap.reason)} · ${rangeLabel(gap.window)}${gap.source ? ` · ${human(gap.source)}` : ''}${loss}`);
      if (gap.window) entry.title = `${gap.window.from} – ${gap.window.until}`;
      missing.append(entry);
    }
    section.append(missing);
  }

  renderWork(item, boxID, bounds, isCurrent) {
    const work = node('li','activity-work-row');
    const title = workName(item);
    const cost = activityCPU(item.cost);
    const transition = item.transition;
    const outcomes = item.outcomes || [];
    const run = item.service_run;
    const aggregate = item.kind === 'service' && !run;
    const state = run ? {launch:'Main process started',exit:'Main process exited'}[transition?.kind] : transitionLabels[transition?.kind];
    const elapsed = run && item.observed && Date.parse(item.observed.until) - Date.parse(item.observed.from);
    work.append(node('strong','',title),node('span','activity-trend-cost',run ? 'Run CPU unknown' : cpuLabel(cost)));
    const metadata = node('p','section-qualification');
    metadata.textContent = [run ? `Invocation ${run.invocation_id}` : aggregate ? 'Inclusive service measurement' :
      item.ref?.trigger_id ? `Trigger ${item.ref.trigger_id}` : 'Trigger unknown',
      state && `${state} · ${date(transition.at)}`, !state && item.observed && rangeLabel(item.observed),
      elapsed > 0 && `Observed duration ${durationNS(elapsed * 1_000_000)}`,
      !aggregate && (outcomes.length ? `${run ? 'Process result' : 'Result'} ${outcomes.map(outcome=>human(outcome.state)).join(', ')}` : 'Result unknown'),
      resourceBytes(item.cost)].filter(Boolean).join(' · ');
    work.append(metadata);

    const evidence = new Map();
    for (const ref of [transition?.evidence,...outcomes.map(outcome=>outcome.evidence),...(item.evidence || [])]) {
      if (ref?.source && ref.id) evidence.set(JSON.stringify([ref.source,ref.id]),ref);
    }
    if (evidence.size) {
      const details = node('details','activity-evidence');
      details.append(node('summary','','Retained evidence'));
      const list = node('ul','activity-interval-list');
      for (const {source,id} of evidence.values()) list.append(node('li','',`${human(source)} · ${id}`));
      details.append(list);
      work.append(details);
    }
    const job = item.ref?.job_id;
    const attempt = item.ref?.attempt_id;
    const nodeID = item.scope?.node_id;
    const isReceipt = ref => ref?.source === 'job_receipt' && validActivityID(ref.id);
    const receipt = outcomes.find(outcome=>outcome.kind === 'job_result' && isReceipt(outcome.evidence))?.evidence ||
      (isReceipt(transition?.evidence) ? transition.evidence : [...evidence.values()].find(isReceipt));
    if (this.loadAttempt && item.kind === 'job' && item.scope?.box_id === boxID && receipt &&
        [job,attempt,nodeID].every(validActivityID)) {
      const inspect = node('button','dashboard-link','Inspect attempt evidence');
      inspect.type = 'button';
      inspect.setAttribute('aria-label',`Inspect attempt evidence for ${job}, attempt ${attempt}`);
      const feedback = node('div','section-qualification');
      feedback.setAttribute('role','status');
      const target = {box_id:boxID,node_id:nodeID,job_id:job,attempt_id:attempt,event_id:receipt.id};
      inspect.onclick = () => this.inspectAttempt(bounds,target,feedback,isCurrent);
      work.append(inspect,feedback);
    }

    if (this.openJob && item.scope?.box_id === boxID && item.kind === 'job' &&
        typeof job === 'string' && /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/.test(job) && !job.includes('..') &&
        [...evidence.values()].some(ref=>ref.source === 'job_receipt')) {
      const open = node('button','dashboard-link','Open job record');
      open.type = 'button';
      const feedback = node('span','section-qualification');
      feedback.setAttribute('role','status');
      open.onclick = async () => {
        if (!isCurrent()) return;
        open.disabled = true;
        feedback.textContent = '';
        try { await this.openJob({job,title,boxID,isCurrent}); }
        catch { if (isCurrent()) feedback.textContent = 'Job record unavailable.'; }
        finally { if (isCurrent()) open.disabled = false; }
      };
      work.append(open,feedback);
    }
    return work;
  }

  async inspectAttempt(bounds, target, feedback, isCurrent) {
    if (!isCurrent()) return;
    this.clearAttemptEvidence();
    const request = {feedback};
    this.attemptRequest = request;
    feedback.textContent = 'Checking receipt…';
    let result;
    try { result = await this.loadAttempt(bounds,target); }
    catch { /* An unavailable read provides no verification. */ }
    if (!isCurrent() || this.attemptRequest !== request) return;
    if (!result?.available || result.from !== bounds.from || result.until !== bounds.until ||
        result.box_id !== target.box_id || !result.evidence) {
      feedback.textContent = intervalReasons[result?.reason] || 'Not verified';
      return;
    }
    const {outcome,at,lifetimeCPU,intervalCPU,truncated} = result.evidence;
    const measurement = value => Number.isFinite(value) ? durationNS(value) : 'Unknown';
    feedback.replaceChildren(
      node('p','',`Attempt ${target.attempt_id} · Outcome ${human(outcome)}`),
      node('p','',`Job receipt ${target.event_id} · Node ${target.node_id}${at ? ` · ${date(at)}` : ''}`),
      node('p','',`Lifetime CPU · ${measurement(lifetimeCPU)}`),
      node('p','',`Observed interval CPU · ${measurement(intervalCPU)}`),
    );
    if (truncated) feedback.append(node('p','', 'Some interval evidence was omitted.'));
  }

  clearAttemptEvidence() {
    this.attemptRequest?.feedback.replaceChildren();
    this.attemptRequest = null;
  }
}

export const jobItem=j=>({id:j.job_id||j.id,name:j.display_name||human(j.job_type),description:j.failure_code==='codex_needs_input'?'Coding agent saved a question':j.failure_code?human(j.failure_code):'',owner:'jobs',status:j.status,at:j.updated_at});
export const nativeItem=(s,source={},management)=>{const profile=s.profile||source.profile,m=management?.items?.find(j=>j.id===s.id&&(j.profile||management.profile||'mina')===profile);return{id:s.id,name:m?.name||s.display_name||`${profile||'Hermes'} · ${s.id}`,owner:'hermes',host:s.host||source.host,profile,managed:Boolean(s.project)||Boolean(m?.managed),controllable:Boolean(m&&!m.managed&&!m.terminal),status:s.native_state,enabled:s.enabled,next:s.next_run_at,last:s.last_run_at,result:s.last_result,expression:s.schedule?.expression,timezone:s.schedule?.timezone||m?.timezone||management?.timezone};};

export class DashboardView{
 constructor({container,box=()=>'box',select,inventory,icons,button}){Object.assign(this,{container,box,select,inventory,icons,button});this.charts=[];window.addEventListener('workspace-theme-changed',()=>this.retheme());}
 retheme(){for(const chart of this.charts){this.chartColors(chart);chart.update('none');}}
 chartColors(chart){
  const css=getComputedStyle(document.documentElement),color=role=>css.getPropertyValue(`--${role}`).trim();
  for(const scale of Object.values(chart.options.scales)){scale.ticks.color=color('muted');if(scale.grid.display!==false)scale.grid.color=color('chart-grid');}
  Object.assign(chart.options.plugins.tooltip,{backgroundColor:color('raised'),titleColor:color('heading'),bodyColor:color('text'),borderColor:color('border'),borderWidth:1,cornerRadius:8});
  for(const dataset of chart.data.datasets)dataset.borderColor=color(dataset.tone||'info');
 }
 destroy(){for(const c of this.charts)c.destroy();this.charts=[];}
 band(title,subtitle){const n=node('section','dashboard-band');const h=node('div','dashboard-band-heading');h.append(node('h2','',title));if(subtitle)h.append(node('small','',subtitle));n.append(h);this.container.append(n);return n;}
 action(label,run,cls='dashboard-link'){const b=node('button',cls,label);if(label)b.dataset.dashboardAction=label;b.onclick=run;return b;}
 quality(block){if(!block?.available)return 'Unavailable';return `${block.stale?'Stale · ':block.cached?'Cached · ':''}${date(block.observedAt)}`;}
 block(name,block){const n=this.band(name,this.quality(block));if(!block?.available)n.append(node('p','dashboard-empty',block?.error||'Loading owner evidence…'));else if(block.error)n.append(node('p','section-qualification warning',block.error));return n;}
 render(section,blocks,options){
  this.destroy();
  const focus=this.container.contains(document.activeElement)?document.activeElement:null;
  const action=focus?.dataset.dashboardAction;
  const scroll=this.container.scrollTop;
  this.container.replaceChildren();
  this[section](blocks,options);
  if(focus?.isConnected)focus.focus({preventScroll:true});
  else if(action)[...this.container.querySelectorAll('[data-dashboard-action]')]
    .find(button=>button.dataset.dashboardAction===action)?.focus({preventScroll:true});
  this.container.scrollTop=scroll;this.icons(this.container);
 }
 chart(parent,{series,label,onClick,ymax,domain,unit}){
  const frame=node('div','dashboard-chart'),canvas=node('canvas');
  canvas.setAttribute('role','img');canvas.setAttribute('aria-label',label);
  canvas.textContent=label;frame.append(canvas);parent.append(frame);
  const multiDay=domain.until-domain.from>86400_000;
  const axis=new Intl.DateTimeFormat(undefined,multiDay?
    {weekday:'short',hour:'2-digit',minute:'2-digit'}:{hour:'2-digit',minute:'2-digit'});
  const x={type:'linear',min:domain.from,max:domain.until,grid:{display:false},
    ticks:{maxTicksLimit:6,maxRotation:0,callback:at=>axis.format(at)},border:{display:false}};
  const y={beginAtZero:ymax!==undefined,...ymax?{max:ymax}:{},grid:{},border:{display:false},
    ticks:{maxTicksLimit:4,precision:0,callback:value=>`${value}${unit}`},
    afterFit:scale=>{scale.width=52;}};
  const tooltip={callbacks:{
    title:([item])=>item?.raw.bucket?timeFormat.formatRange(item.raw.bucket.start,item.raw.bucket.end):'',
    label:item=>`${item.dataset.label}: ${item.parsed.y.toFixed(1)}${unit}${item.raw.bucket?.partial?' · partial coverage':''}`,
  }};
  const chart=new Chart(canvas,{type:'line',data:{datasets:series.map(values=>({
    borderWidth:2,pointRadius:2,pointHitRadius:9,spanGaps:false,...values,
  }))},options:{responsive:true,maintainAspectRatio:false,animation:false,normalized:true,
    interaction:{mode:'nearest',axis:'x',intersect:false},plugins:{legend:{display:false},tooltip},scales:{x,y},
    onClick:(event,items,chart)=>{if(items.length)onClick(items[0].index,items[0].datasetIndex,chart.scales.x.getValueForPixel(event.x));}}});
  this.chartColors(chart);chart.update('none');this.charts.push(chart);
 }
 resource(name,status,at,run){const r=this.action('',run,'dashboard-resource');const mark=node('span','dashboard-mark');mark.dataset.state=status;r.append(mark,node('strong','',name),node('span','',human(status)),node('small','',at?date(at):'No dated evidence'));return r;}
 activity(b,options){
  if(options?.contribution)this.hostActivity(b,options);
  if(!b.jobs)return;
  const history=this.block('Main job history',b.jobs);
  if(b.jobs.data){
    history.append(node('p','section-qualification','Last recorded statuses. Queued and running entries are retained records.'));
    const jobs=b.jobs.data.items||[];
    for(const job of jobs.slice(0,6)){const item=jobItem(job);history.append(this.resource(item.name,item.status,item.at,()=>this.select(item)));}
    if(!jobs.length)history.append(node('p','dashboard-empty','No job records in this window'));
  }
  history.append(this.action('View job history',()=>this.inventory('all')));
 }

 updateHostReadings(block){
  const readings=this.container.querySelectorAll('[data-host-metric]');
  for(const plot of readings){
    const {value,observed,current}=hostReading(block,plot.dataset.hostMetric);
    plot.querySelector('.host-value').textContent=value===null?'—':`${value.toFixed(1)}${plot.dataset.unit}`;
    plot.querySelector('.host-observation').textContent=value===null?
      (block?'Current reading unavailable':'Loading current reading…'):
      observed===null?'Reading time unavailable':`${current?'Sampled':'Last observed'} ${date(observed)}`;
  }
  return readings.length>0;
 }
 updateHistoryStatus(history,refreshing){
  const status=this.container.querySelector('[data-host-history-status]');
  if(!status)return;
  const timeline=hostHistoryPoints(history?.data);
  const recorded=timeline?.buckets.findLast(bucket=>[bucket.cpu_pct,bucket.cpu_temp_c].some(value=>value!==null));
  const through=recorded?`Recorded intervals through ${date(recorded.end)}.`:'';
  let detail='';
  if(refreshing)detail='Checking for newly closed intervals…';
  else if(history?.stale)detail='History refresh failed. Showing saved intervals.';
  else if(history?.reason==='unsupported')detail='This version of Main does not serve host history.';
  else if(history?.reason==='denied')detail='This connection cannot read host history.';
  else if(history&&!history.available)detail='Main host history unavailable.';
  else if(!history)detail='Loading Main host history…';
  else if(!recorded)detail='No measured intervals in this range.';
  else if(recorded.end<timeline.until)detail='Recent intervals have no observations yet.';
  status.textContent=[through,detail].filter(Boolean).join(' ');
 }
 hostActivity({host,history},{contribution,selectBucket,historyRefreshing}){
  const timeline=hostHistoryPoints(history?.data);
  const n=this.band('Main resources',timeline?timeFormat.formatRange(timeline.from,timeline.until):'');
  const status=node('p','section-qualification');status.dataset.hostHistoryStatus='';
  n.append(status);
  const plots=node('div','host-plots');n.append(plots);
  for(const [key,label,tone,unit,mean,peak,peakAt,max]of [
    ['cpu','CPU','info','%','cpu_pct','cpu_peak_pct','cpu_peak_at',100],
    ['temperature','CPU temperature','warning','°C','cpu_temp_c','peak_temp_c','peak_temp_at'],
  ]){
    const plot=node('section','host-plot');
    plot.dataset.hostMetric=key;plot.dataset.unit=unit;
    plot.append(node('h3','',label),node('strong','host-value'),node('p','host-observation'));
    plots.append(plot);
    if(!timeline)continue;
    const measured=timeline.buckets.filter(bucket=>bucket[mean]!==null||bucket[peak]!==null);
    if(!measured.length){plot.append(node('p','dashboard-empty','No recorded samples in this interval.'));continue;}
    const points=hostMetricSeries(timeline.buckets,mean),peaks=hostMetricSeries(timeline.buckets,peak);
    const maximum=measured.reduce((value,bucket)=>bucket[peak]!==null&&
      (!value||bucket[peak]>value[peak])?bucket:value,null);
    plot.append(node('p','section-qualification',maximum?
      `Mean and peak · highest ${maximum[peak].toFixed(1)}${unit} at ${maximum[peakAt]!==null?date(maximum[peakAt]):`${clock(maximum.start)}–${clock(maximum.end)}`}`:
      'Mean · no recorded peaks'));
    this.chart(plot,{series:[
      {label:'Mean',data:points,tone},
      {label:'Peak',data:peaks,tone:'chart-neutral',borderDash:[3,3]},
    ],label:`${label} history, mean and peak in ${unit}`,domain:timeline,unit,ymax:max,
    onClick:(index,dataset,at)=>{const bucket=(dataset?peaks:points)[index]?.bucket;if(bucket&&at>=bucket.start&&at<bucket.end)selectBucket(bucket);}});
  }
  this.updateHostReadings(host);
  this.updateHistoryStatus(history,historyRefreshing);
  if(timeline){
    const coverage=timeline.buckets.reduce((covered,bucket)=>covered+(bucket.partial?0:bucket.end-bucket.start),0);
    if(timeline.buckets.some(bucket=>bucket.cpu_peak_pct!==null||bucket.peak_temp_c!==null))
      n.append(node('p','section-qualification','Dashed lines show peaks.'));
    if(coverage<timeline.until-timeline.from||timeline.buckets.some(bucket=>bucket.cpu_pct===null||bucket.cpu_temp_c===null))
      n.append(node('p','section-qualification','Breaks show missing or partial observations.'));
  }
  n.append(contribution);
 }
 schedules(b){
  const h=b.hermes?.data,native=(h?.availability==='available'?h.jobs||[]:[]).map(s=>nativeItem(s,h.source,b.hermesManagement?.data)),occurrences=[];
  for(const item of native)if(item.enabled&&item.next)occurrences.push({at:item.next,item});
  occurrences.sort((a,b)=>a.at.localeCompare(b.at));const groups=new Map();for(const o of occurrences){const day=new Date(o.at).toLocaleDateString([],{weekday:'short',month:'short',day:'numeric'});if(!groups.has(day))groups.set(day,[]);groups.get(day).push(o);}
  const timeline=this.band('Upcoming occurrences',`Display timezone: ${Intl.DateTimeFormat().resolvedOptions().timeZone}`),grid=node('div','schedule-timeline');
  for(const [day,os]of groups){const column=node('section','schedule-day');column.append(node('h3','',day));for(const {at,item}of os.slice(0,30)){const btn=this.action('',()=>this.select(item),'schedule-occurrence');btn.dataset.owner=item.owner;btn.append(node('time','',clock(at)),node('strong','',item.name),node('small','',`Hermes · ${item.profile} · ${item.timezone||'Timezone not supplied'}`));column.append(btn);}if(os.length>30)column.append(node('small','',`${os.length-30} more occurrences in this day`));grid.append(column);}timeline.append(grid);
  if(!occurrences.length)timeline.append(node('p','dashboard-empty','No supplied upcoming occurrences'));
  timeline.append(node('p','section-qualification','Next run reported by Hermes.'));
  if(h?.availability!=='available')timeline.append(node('p','section-qualification warning','Hermes inventory unavailable; this is not an empty schedule list.'));
  const n=this.block('Hermes schedules',b.hermes);
  if(h?.availability==='available')n.append(this.action(`${native.filter(s=>s.enabled).length} enabled Hermes routines in the loaded native inventory`,()=>this.inventory('enabled')));
  const results=this.band('Last reported results','Dispatch is not task completion');for(const i of native.filter(i=>i.last).sort((a,b)=>b.last.localeCompare(a.last)).slice(0,6))results.append(this.resource(i.name,i.result,i.last,()=>this.select(i)));results.append(this.action('All schedules',()=>this.inventory('all')));
 }
 system({health,protection},{mode='overview',healthReport,openHealthHistory,inspectFindings,scopeLabel='Main-wide'}={}){
  if(healthReport&&mode==='services'){
    const band=this.band(`${human(healthReport.service)} · ${human(healthReport.check)} history`,scopeLabel);
    band.append(this.action('Back to Services',()=>this.inventory('services')));
    const exceptions=healthReports(health).filter(report=>['degraded','failed'].includes(report.state));
    if(!health)band.append(node('p','dashboard-empty','Loading retained reports…'));
    else if(!health.available)band.append(node('p','dashboard-empty','Service history unavailable for this scope.'));
    else if(!exceptions.length)band.append(node('p','dashboard-empty','No retained exceptions in this result.'));
    else for(const report of exceptions)this.healthRow(band,report,{historical:true});
    if(health?.data?.more)band.append(node('p','section-qualification','Showing the most recent retained results.'));
    return;
  }
  if(mode==='protection'){
    this.protection(protection,{detail:true,inspectFindings});
    return;
  }
  const overview=mode==='overview';
  const band=this.band(overview?'Needs attention':'Service reports',scopeLabel);
  const items=healthReports(health).filter(report=>report.state!=='retired');
  const faults=items.filter(report=>report.freshness==='current'&&['failed','degraded'].includes(report.state));
  const pending=items.filter(report=>report.freshness!=='current'||report.state==='unknown');
  if(!health)band.append(node('p','dashboard-empty','Loading service reports…'));
  else if(!health.available)band.append(node('p','dashboard-empty',health.reason==='unsupported'?
    'This version of Main does not serve Health reports.':'Service reports unavailable for this scope.'));
  else if(!items.length)band.append(node('p','dashboard-empty','No service reports for this scope.'));
  else if(overview){
    for(const report of faults)this.healthRow(band,report);
    if(!faults.length&&items.some(report=>report.freshness==='current'&&report.state==='healthy'))
      band.append(node('p','dashboard-empty','No active failures in the current reports.'));
    if(pending.length){
      const label=health.stale?'Main unavailable · previous reports are shown in Services':
        'Some reports are overdue or have unknown coverage.';
      band.append(node('p','section-qualification',label));
      for(const report of pending.filter(item=>item.freshness==='overdue').slice(0,3))this.healthRow(band,report);
    }
  }else{
    if(health.stale)band.append(node('p','section-qualification warning','Main unavailable · showing previous reports.'));
    for(const report of [...faults,...pending,...items.filter(item=>item.freshness==='current'&&item.state==='healthy')])
      this.healthRow(band,report,{openHealthHistory});
  }
  if(health?.data?.more)band.append(node('p','section-qualification','This view shows a bounded set of reports.'));
  if(overview){
    band.append(this.action('Services',()=>this.inventory('services')));
    this.protection(protection,{detail:false,inspectFindings});
  }
 }

 healthRow(parent,report,{historical,openHealthHistory}={}){
  const row=node('article','health-report');
  const label=historical?`Historical ${human(report.state)}`:report.freshness==='current'?
    report.recovered?'Recovered':human(report.state):
    report.freshness==='offline'?`Last reported ${human(report.state)} · offline`:
    report.freshness==='overdue'?`Overdue · last reported ${human(report.state)}`:'Freshness unknown';
  const state=node('span','health-state',label);
  state.dataset.state=historical?'historical':report.freshness==='current'?report.state:report.freshness;
  const title=node('div','health-report-title');
  title.append(node('strong','',`${human(report.service)} · ${human(report.check)}`),state);
  row.append(title);
  if(report.summary)row.append(node('p','',report.summary));
  const seen=report.observed_at?`Observed ${date(report.observed_at)}`:'Observation time unavailable';
  row.append(node('small','',`${report.node?`${report.node} · `:''}${seen}${report.changed_at&&report.changed_at!==report.observed_at?` · changed ${date(report.changed_at)}`:''}`));
  if(openHealthHistory){
    const history=this.action('View retained exceptions',()=>openHealthHistory(report));
    const label=`Retained exceptions for ${human(report.service)} · ${human(report.check)}`;
    history.setAttribute('aria-label',label);
    history.dataset.dashboardAction=label;
    row.append(history);
  }
  parent.append(row);
 }

 protection(block,{detail,inspectFindings}){
  const n=this.band('Protection','Main-wide');
  const data=block?.data;
  if(!block)n.append(node('p','dashboard-empty','Loading protection outcomes…'));
  else if(!data)n.append(node('p','dashboard-empty','Protection outcomes unavailable.'));
  else{
    for(const [name,value] of [['Local package',data.local],['Cloud confirmation',data.cloud]]){
      const cloud=name==='Cloud confirmation';
      const outcome=protectionPresentation(value,block);
      // Cloud success comes from the upload verdict, rather than a worker's
      // retained success timestamp.
      const pairedVerdict=Object.hasOwn(data,'current_protection');
      let label=outcome.label;
      if(!cloud&&pairedVerdict&&value?.available)
        label=value.state==='ok'?'Package verified':value.state==='critical'?'Last package verification failed':'No package verdict';
      if(cloud&&value?.available){
        const verdict=value.verification_state||value.state;
        if(verdict==='failed')label='Last upload failed';
        else if(verdict==='succeeded')label=data.current_protection==='matching_upload'?'Upload confirmed for this package':'Last upload confirmed';
        else label='No cloud confirmation';
      }
      const row=node('article','health-report');
      const title=node('div','health-report-title');
      const condition=node('span','health-state',label+(outcome.stale?' · stale evidence':''));
      condition.dataset.state=outcome.stale?'overdue':label.includes('failed')?'failed':'';
      title.append(node('strong','',name),condition);row.append(title);
      const reported=cloud&&label.toLowerCase().includes('upload confirmed')?value.last_success_at:
        cloud&&label==='Last upload failed'?value.last_failure_at:cloud?null:outcome.at;
      const observed=pairedVerdict&&value?.available&&
        ['ok','critical','succeeded','failed'].includes(value.state)?value.source_updated_at||reported:reported;
      if(observed)row.append(node('small','',date(observed)));
      if(detail&&value?.last_failure_at&&!label.includes('failed')&&value.last_failure_at!==observed)
        row.append(node('p','section-qualification',`Previous failure · ${date(value.last_failure_at)}`));
      const attempt=cloud?data.last_upload_attempt:data.last_package_attempt;
      if(detail&&attempt?.started_at&&['queued','running','skipped','cancelled'].includes(attempt.status))
        row.append(node('p','section-qualification',`Latest attempt ${human(attempt.status)} · ${date(attempt.started_at)}`));
      n.append(row);
    }
    const coverage=data.coverage;
    const captured=Date.parse(coverage?.captured_at);
    const stale=block.stale||coverage?.source_state==='stale'||Number.isFinite(captured)&&
      coverage?.stale_after_seconds>0&&Date.now()-captured>coverage.stale_after_seconds*1000;
    const coverageLabel=!coverage?.available?'Coverage report unavailable':coverage.state==='ok'?'Reported coverage':
      ['warning','critical','partial'].includes(coverage.state)?'Partial coverage reported':`Coverage ${human(coverage.state)}`;
    n.append(node('p','section-qualification',`${coverageLabel}${stale?' · stale evidence':''}${coverage?.available&&Number.isFinite(captured)?` · ${date(captured)}`:''}`));
  }
  if(!detail)n.append(this.action('Protection',()=>this.inventory('protection')));
  if(detail){
    if(inspectFindings)n.append(this.action('Review retained protection findings',inspectFindings));
    if(data?.notes_recovery?.reason)n.append(node('p','section-qualification',data.notes_recovery.reason));
  }
 }

}
