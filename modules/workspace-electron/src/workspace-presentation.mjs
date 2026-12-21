const timestamp=value=>Number.isFinite(Date.parse(value))?Date.parse(value):null;
const count=value=>Number.isInteger(value)&&value>=0?value:null;

export function activityMatches(item,filter='all') {
  const state=item.status||'';
  if(filter==='attention')return item.owner!=='jobs'&&['held','conflict','local_recovery','blocked','unavailable'].includes(state);
  if(filter==='running')return item.owner!=='jobs'&&['running','pending','queued','processing','waiting','uploaded','local_pending','awaiting_source','awaiting_receipt'].includes(state);
  if(filter==='completed')return item.owner==='jobs'?['completed','succeeded','failed','timed_out','cancelled'].includes(state):['completed','succeeded','accepted','resolved','cancelled'].includes(state);
  return true;
}

export function attentionSummary(local) {
  const c=local?.summary?.counts;
  return {
    local:c?(c.held||0)+(c.conflict||0):null,
    recovery:count(local?.summary?.local_recovery),
    placement:count(local?.summary?.placement_pending),
    pending:c?(c.queued||0)+(c.pending||0):null,
  };
}

// A retained aggregate finding is not a new execution outcome. Keep both.
export function protectionPresentation(value,block={},now=Date.now()) {
  if(!value?.available)return {label:'Evidence unavailable',state:'unknown',at:null,ownerState:value?.state||'unknown'};
  const success=timestamp(value.last_success_at),failure=timestamp(value.last_failure_at),source=timestamp(value.source_updated_at);
  const stale=Boolean(block.stale||value.source_state==='stale'||source!==null&&Number.isFinite(value.stale_after_seconds)&&now-source>value.stale_after_seconds*1000);
  const failed=failure!==null&&(success===null||failure>=success),at=failed?value.last_failure_at:success!==null?value.last_success_at:null;
  return {label:failed?'Last run failed':success!==null?'Last success':'No dated run outcome',state:stale?'stale':failed?'failed':success!==null?'succeeded':'unknown',at,stale,ownerState:value.state||'unknown'};
}

export function knowledgeFilterChips(filters={}) {
  const out=[];
  for(const [key,label]of [['category','Category'],['type','Type'],['tag','Tag'],['people','Person'],['query','Search']])if(filters[key])out.push({key,label:`${label}: ${filters[key]}`});
  if(filters.history===false)out.push({key:'history',label:'History hidden'});
  if(filters.content&&filters.content!=='all')out.push({key:'content',label:filters.content==='notes'?'Notes and views':'Content: '+filters.content});
  if(filters.property)out.push({key:'property',label:`${filters.property}: ${filters.propertyMissing?'Unclassified / unknown':JSON.stringify(filters.propertyValue)}`});
  return out;
}

export function removeKnowledgeFilter(filters,key) {
  const next={...filters};
  if(key==='property')for(const k of ['property','propertyValue','propertyMissing'])delete next[k];
  else if(key==='history')next.history=true;
  else if(key==='content')next.content='all';
  else delete next[key];
  return next;
}


export const hostRanges=Object.freeze({'1h':60,'6h':360,'24h':1440,'7d':10080});
const hostIntervalMinutes={'1h':5,'6h':5,'24h':10,'7d':60};

export function hostHistoryBoundary(range,now=Date.now()) {
  const interval=hostIntervalMinutes[range]*60_000;
  return Math.floor(now/interval)*interval;
}

export function hostReading(block,key,now=Date.now()) {
  const metric=block?.data?.host?.[key],observed=timestamp(metric?.sampled_at);
  const value=metric?.available&&Number.isFinite(metric.value)?metric.value:null;
  const delayed=observed!==null&&metric?.stale_after_seconds>0&&now-observed>metric.stale_after_seconds*1000;
  // Main and the Mac can differ by a few milliseconds even when both clocks sync.
  const current=value!==null&&observed!==null&&observed<=now+1000&&!block.cached&&!block.stale&&
    metric.source_state!=='stale'&&!delayed;
  return {value,observed,current};
}
const hostMetrics=['cpu_pct','cpu_peak_pct','cpu_temp_c','peak_temp_c'];

export function hostHistoryPoints(data) {
  const from=timestamp(data?.from),until=timestamp(data?.until);
  if(from===null||until===null||until<=from||until-from>7*86400_000||
     !Number.isInteger(data.step_seconds)||data.step_seconds<1||!Array.isArray(data.buckets)||
     data.buckets.length>1000)return null;
  const gaps=(Array.isArray(data.gaps)?data.gaps:[]).flatMap(gap=>{
    const start=timestamp(gap?.start),end=timestamp(gap?.end);
    return start!==null&&end!==null&&start<end?[{start,end}]:[];
  });
  const buckets=[];
  for(const bucket of [...data.buckets].sort((a,b)=>Date.parse(a?.start)-Date.parse(b?.start))){
    const start=timestamp(bucket?.start),end=timestamp(bucket?.end);
    if(start===null||end===null||start<from||end>until||start>=end||
       start<(buckets.at(-1)?.end??from))continue;
    const coverage=Number.isFinite(bucket.covered_seconds)&&bucket.covered_seconds>0?bucket.covered_seconds:0;
    const metrics=Object.fromEntries(hostMetrics.map(key=>[key,coverage&&Number.isFinite(bucket[key])?bucket[key]:null]));
    const partial=coverage<(end-start)/1000||gaps.some(gap=>gap.start<end&&gap.end>start);
    const peakTimes=Object.fromEntries(['cpu_peak_at','peak_temp_at'].map(key=>{
      const at=timestamp(bucket[key]);
      return [key,at!==null&&at>=start&&at<end?at:null];
    }));
    buckets.push({start,end,partial,...metrics,...peakTimes});
  }
  return {from,until,buckets};
}

export function hostMetricSeries(buckets,key) {
  const points=[];
  let previous;
  for(const bucket of buckets){
    if(previous&&(bucket.start>previous.end||bucket.partial||previous.partial)){
      points.push({x:(previous.end+bucket.start)/2,y:null});
    }
    points.push({x:(bucket.start+bucket.end)/2,y:bucket[key],bucket});
    previous=bucket;
  }
  return points;
}

export function healthReports(block,now=Date.now()) {
  const states=['healthy','degraded','failed','unknown','retired'];
  const freshness=['current','overdue','unknown'];
  return (block?.data?.items||[]).flatMap(report=>{
    if(typeof report?.service!=='string'||!report.service||typeof report.check!=='string'||!report.check)return [];
    const observed=timestamp(report.observed_at),changed=timestamp(report.changed_at);
    const dated=observed!==null&&observed<=now;
    const validUntil=timestamp(report.valid_until);
    return [{
      ...report,
      state:states.includes(report.state)?report.state:'unknown',
      freshness:block?.stale?'offline':!dated?'unknown':report.freshness==='current'&&validUntil!==null&&now>=validUntil?
        'overdue':freshness.includes(report.freshness)?report.freshness:'unknown',
      observed_at:dated?report.observed_at:null,
      changed_at:dated&&changed!==null&&changed<=observed?report.changed_at:null,
    }];
  }).sort((a,b)=>(b.observed_at||'').localeCompare(a.observed_at||''));
}
