import { form, confirmAction } from './dialogs.js';
import {ActivityIntervalView,DashboardView,jobItem,nativeItem,renderBoxContributors,renderHostReadings} from './dashboard-view.js';
import {scheduleTiming} from '../src/schedule-timing.mjs';
import { navigationIntent } from './navigation-intent.js';
import { projectProse, resolveProjectLink, projectExternalURL, alternateProjectNavigation } from './project-links.js';
import {hostHistoryBoundary,hostHistoryPoints} from '../src/workspace-presentation.mjs';
import {recentKnowledge} from '../src/knowledge-model.mjs';

const el = (tag, cls, text) => { const n = document.createElement(tag); if (cls) n.className = cls; if (text !== undefined) n.textContent = text; return n; };
const human = value => String(value ?? 'Unknown').replaceAll('_', ' ');
const when = value => value ? new Date(value).toLocaleString() : '—';
export const relativeTime = (value, now = Date.now()) => {
  if(!value||!Number.isFinite(Date.parse(value)))return '—';
  const seconds=(Date.parse(value)-now)/1000,absolute=Math.abs(seconds),unit=absolute<60?'second':absolute<3600?'minute':absolute<86400?'hour':'day';
  return new Intl.RelativeTimeFormat(undefined,{numeric:'auto'}).format(Math.round(seconds/({second:1,minute:60,hour:3600,day:86400}[unit])),unit);
};
const statusClass = value => /failed|critical|error|blocked|conflict/.test(value)?'danger':/manual|paused|warning/.test(value)?'attention':/^(ok|healthy|accepted|completed|succeeded)$/.test(value)?'good':'';
const sectionTitle = section=>section==='schedules'?'Activity / Native routines':section[0].toUpperCase()+section.slice(1);

export class Sections {
  constructor({ api, box=()=>'box', boxLabel=box, boxBinding=box, container, navigation, icons, icon, notice, menu,openFolder, focusFolder, timeline, openFile, exportSnapshot,workingCopy,openData,openSection }) {
    this.box=box;this.boxLabel=boxLabel;this.boxBinding=boxBinding;
    Object.assign(this, { api, container, navigation, icons, icon, notice,menu,openFolder, focusFolder,timeline, openFile, exportSnapshot,workingCopy,openData,openSection });
    this.section = 'files'; this.filter = 'all'; this.query = ''; this.generation = 0; this.commands = [];
    this.dashboardMode='overview';this.dashboardBlocks={};this.viewMemory=new Map();this.hostRange='1h';
    this.dashboardView=new DashboardView({container:document.createElement('div'),box,select:item=>this.inspect({...item,scope:this.currentScope()}).catch(e=>this.notice(e.message)),inventory:(filter,extra)=>this.openInventory(filter,extra),icons:this.icons,button:this.button.bind(this)});
    this.api.onEvent?.(event=>{
      if(event.kind==='dashboard'&&event.token===this.dashboardToken&&this.dashboardActive)this.applyDashboardBlock(event.name,event.value);
      if(event.type==='dashboard-resume')void this.refreshDashboard(true);
      if(event.kind==='dashboard-visibility'){this.windowHidden=!event.visible;if(this.windowHidden)this.stopDashboard();else if(this.section!=='files'&&this.section!=='project')this.showDashboard(this.section,{resume:true});}
    });
    document.addEventListener('visibilitychange',()=>{
      if(document.hidden)this.stopDashboard();
      else if(!this.windowHidden&&this.dashboardActive){
        if(this.section==='activity')this.showDashboard(this.section,{resume:true});
        else this.refreshDashboard();
      }
    });
  }

  currentScope(){
    if(this.section==='system')return this.healthBox?{box:this.healthBox}:{};
    return this.mainWide?{all_boxes:true}:{box:this.box()};
  }

  setHealthBox(box){
    this.healthBox=box;
    this.healthReport=null;
    delete this.dashboardBlocks.health;
    return this.showDashboard('system');
  }

  showHealthHistory({service,check}){
    this.healthReport={service,check};
    delete this.dashboardBlocks.health;
    return this.showDashboard('system');
  }

  button(label, symbol, run, primary = false) {
    const b = el('button', primary ? 'action-button primary' : 'icon');
    b.type='button';
    b.dataset.tooltip = label; b.setAttribute('aria-label', label); b.append(this.icon(symbol));
    if (primary) b.append(el('span', '', label));
    b.onclick = event => Promise.resolve().then(() => run(event)).catch(error => this.notice(error.message)); return b;
  }

  async show(section, { refresh = false, ref } = {}) {
    if(section==='projects')return this.openSection('files');
    if(this.api.dashboard&&section!=='project')return this.showDashboard(section,{refresh});
    this.stopDashboard();this.dashboardActive=false;
    if (section !== this.section) { this.filter = 'all'; this.query = ''; }
    this.section = section; this.ref = ref;
    const generation = ++this.generation;
    this.commands = [];
    this.container.replaceChildren(el('p', 'empty', 'Loading'));
    this.renderNavigation();
    try {
      const data = await this.api.overview({ section, ref, refresh, ...(section==='project'?{box:this.box()}:this.currentScope()) });
      if (generation !== this.generation) return;
      this.data = data; this.render();
    } catch (error) {
      if (generation !== this.generation) return;
      this.container.replaceChildren(el('h1', 'section-title', section === 'project' ? 'Project' : human(section)), el('p', 'empty', error.message), this.button('Retry', 'refresh-cw', () => this.show(section, { ref, refresh: true })));
      this.icons();
    }
  }

  hide() { if(this.dashboardActive)this.viewMemory.set(this.section,{mode:this.dashboardMode,filter:this.filter,query:this.query,cursor:this.cursor,scroll:this.container.scrollTop});this.stopDashboard();this.dashboardActive=false;this.section='files';this.generation++; this.api.cancelOverview().catch(() => {}); }

  stopDashboard(){clearTimeout(this.dashboardTimer);clearTimeout(this.filterTimer);this.dashboardQueued=false;this.contributorToken=null;this.activityInterval?.destroy();this.activityInterval=null;this.dashboardView.destroy();this.api.cancelOverview().catch(()=>{});this.dashboardToken=null;this.dashboardBusy=false;this.historyRefreshing=false;}
  async showDashboard(section,{refresh=false,resume=false}={}){
    this.stopDashboard();this.generation++;
    const box=section==='system'?this.healthBox:this.box();
    const binding=box?this.boxBinding(box):null;
    const boxChanged=this.boundBox!==box||this.boundBoxBinding!==binding;
    if(section!==this.section||!['activity','schedules'].includes(section))this.mainWide=false;
    if(boxChanged){this.mainWide=false;this.boundBox=box;this.boundBoxBinding=binding;this.cursor=null;this.dashboardBlocks={};}
    if(section!==this.section&&!resume){this.viewMemory.set(this.section,{mode:this.dashboardMode,filter:this.filter,query:this.query,cursor:this.cursor,scroll:this.container.scrollTop});const saved=this.viewMemory.get(section)||{};this.dashboardMode=saved.mode||'overview';this.filter=saved.filter||'all';this.query=saved.query||'';this.cursor=saved.cursor;this.restoreScroll=saved.scroll||0;this.dashboardBlocks={};}
    if(boxChanged){this.cursor=null;this.query='';if(section!=='system')this.filter='all';}
    if(section!==this.section)this.healthReport=null;
    this.section=section;this.ref=undefined;this.dashboardActive=true;
    this.commands=[{label:'Refresh current section',icon:'refresh-cw',run:()=>this.showDashboard(section,{refresh:true})}];
    this.container.replaceChildren();
    const header=el('div','section-heading');
    header.append(el('h1','',sectionTitle(section)));
    if(!['activity','system'].includes(section))
      header.append(el('small','section-qualification',this.mainWide?'Main-wide':this.boxLabel()));
    const controls=el('div','section-controls');
    if(section==='schedules'){
      this.createRoutine=this.button('New Hermes routine','plus',()=>this.newSchedule(),true);
      controls.append(this.createRoutine);
    }
    header.append(controls);this.container.append(header);
    if(section==='activity'&&this.dashboardMode==='overview')this.mountHostControls(controls);
    this.dashboardContent=el('div','dashboard-content');this.container.append(this.dashboardContent);this.dashboardView.container=this.dashboardContent;
    this.renderDashboardNavigation();this.paintDashboard();this.icons();await this.refreshDashboard(refresh||resume);
    if(this.restoreScroll){this.container.scrollTop=this.restoreScroll;this.restoreScroll=0;}
  }
  mountHostControls(controls){
    const range=el('select','host-range');
    range.setAttribute('aria-label','Main history range');
    for(const [key,label] of [['1h','1 hour'],['6h','6 hours'],['24h','24 hours'],['7d','7 days']]){
      const option=el('option','',label);option.value=key;range.append(option);
    }
    range.value=this.hostRange;
    range.onchange=()=>{
      this.hostRange=range.value;
      delete this.dashboardBlocks.history;
      this.contributorToken=null;
      this.contributorContent.replaceChildren();
      this.bucketSignature=null;
      clearTimeout(this.dashboardTimer);
      this.dashboardToken=null;
      this.dashboardBusy=false;
      this.dashboardQueued=false;
      this.historyRefreshing=false;
      void this.api.cancelOverview().catch(()=>{});
      this.paintDashboard();
      void this.refreshDashboard(true);
    };
    controls.append(range);

    this.contribution=el('div','host-contribution');
    this.restrictedInterval=null;
    this.bucketSelect=el('select','host-range');
    this.bucketSelect.setAttribute('aria-label','Inspect a recorded interval');
    this.bucketSelect.onchange=()=>{
      const bucket=this.contributorBuckets?.get(this.bucketSelect.value);
      if(bucket)void this.selectHostBucket(bucket);
      else{this.contributorToken=null;this.contributorContent.replaceChildren();}
    };
    this.contributorContent=el('div','host-contributor-results');
    this.contributorContent.setAttribute('role','status');
    this.contribution.append(this.bucketSelect,this.contributorContent);
    this.bucketSignature=null;

    if(!this.mainWide){
      this.intervalDetails=el('details','activity-evidence-details');
      this.intervalDetails.append(el('summary','','Detailed Box activity'));
      this.intervalDetails.ontoggle=()=>{
        if(this.intervalDetails.open&&!this.activityInterval)
          this.mountActivityInterval(false,this.intervalDetails);
      };
      this.contribution.append(this.intervalDetails);
    }
  }

  updateHostBuckets(){
    const timeline=hostHistoryPoints(this.dashboardBlocks.history?.data);
    const buckets=timeline?.buckets.filter(bucket=>['cpu_pct','cpu_peak_pct','cpu_temp_c','peak_temp_c']
      .some(key=>bucket[key]!==null))||[];
    const signature=buckets.map(bucket=>`${bucket.start}:${bucket.end}`).join(',');
    if(this.bucketSignature===signature)return;
    const selected=this.bucketSelect.value;
    this.bucketSignature=signature;
    this.contributorBuckets=new Map(buckets.map(bucket=>[String(bucket.start),bucket]));
    const empty=el('option','','Inspect a recorded interval');empty.value='';
    const time=new Intl.DateTimeFormat(undefined,{dateStyle:'short',timeStyle:'short'});
    this.bucketSelect.replaceChildren(empty,...buckets.map(bucket=>{
      const option=el('option','',time.formatRange(bucket.start,bucket.end));
      option.value=String(bucket.start);return option;
    }));
    this.bucketSelect.hidden=!buckets.length;
    if(this.contributorBuckets.has(selected))this.bucketSelect.value=selected;
    else if(selected){this.contributorToken=null;this.contributorContent.replaceChildren();}
  }

  async selectHostBucket(bucket){
    if(this.windowHidden||document.hidden||!this.contributorBuckets?.has(String(bucket.start)))return;
    const box=this.box(),token=crypto.randomUUID();
    this.contributorToken=token;
    this.bucketSelect.value=String(bucket.start);
    renderHostReadings(this.contributorContent,bucket);
    if(this.mainWide)return;
    const details=el('div','');
    this.contributorContent.append(details);
    if(this.restrictedInterval)return renderBoxContributors(details,this.restrictedInterval,this.boxLabel());
    details.textContent='Looking for measured Box contributors…';
    const current=()=>this.contributorToken===token&&this.box()===box&&!this.windowHidden&&!document.hidden;
    try{
      const result=await this.api.dashboard({section:'activity',block:'interval',box,token,boxTransport:true,
        from:new Date(bucket.start).toISOString(),until:new Date(bucket.end).toISOString()});
      if(!current())return;
      const interval=result?.token===token&&result.activeBox===box?result.blocks.interval:null;
      if(!interval?.available&&['operator_only','denied','unsupported'].includes(interval?.reason)){
        this.restrictedInterval=interval;
        this.intervalDetails.hidden=true;
      }
      renderBoxContributors(details,interval,this.boxLabel());
    }catch{
      if(current())renderBoxContributors(details,null,this.boxLabel());
    }
  }

  mountActivityInterval(refresh,parent) {
    const pane = el('section','dashboard-content activity-interval');
    (parent||this.container).append(pane);
    const box = this.box();
    const current = () => this.activityInterval === view && this.box() === box && pane.isConnected &&
      !this.windowHidden && !document.hidden;
    const readInterval = async (bounds, reload, attemptEvidence) => {
      if (!current()) return;
      if (!attemptEvidence) this.activityWindow = {box,bounds:view.fields};
      const token = crypto.randomUUID();
      const result = await this.api.dashboard({section:'activity',block:'interval',box,...bounds,refresh:reload,token,
        ...(parent&&{boxTransport:true}),...(attemptEvidence && {attemptEvidence})});
      if (current() && result?.token === token && result.activeBox === box) return result.blocks.interval;
    };
    const view = new ActivityIntervalView({
      container:pane,boxLabel:this.boxLabel(),
      bounds:this.activityWindow?.box === box ? this.activityWindow.bounds : undefined,
      isActive:current,allowHost:!parent,
      load:readInterval,
      loadAttempt:(bounds,target) => readInterval(bounds,true,target),
      openJob:async ({job,title,boxID,isCurrent}) => {
        if (!current() || !isCurrent()) return;
        const scope = {box,box_id:boxID};
        const detail = await this.api.inspect({...scope,kind:'activity',ref:job,owner:'jobs',evidence:true});
        if (current() && isCurrent()) await this.inspectDetail(title,{...detail,links:[]},scope);
      },
    });
    this.activityInterval = view;
    void view.request(refresh);
  }

  dashboardConnectionLost() {
    if (!['activity','system'].includes(this.section) || !this.dashboardActive) return;
    clearTimeout(this.dashboardTimer);
    this.dashboardQueued = false;
    this.dashboardToken = null;
    this.dashboardBusy = false;
    this.historyRefreshing = false;
    this.api.cancelOverview().catch(()=>{});
    if(this.section==='system'){
      for(const name of ['health','protection']){
        const block=this.dashboardBlocks[name];
        this.dashboardBlocks[name]=block?.available?{...block,stale:true}:{available:false};
      }
      this.paintDashboard();
      return;
    }
    this.activityInterval?.disconnect();
    const jobs = this.dashboardBlocks.jobs;
    this.dashboardBlocks.jobs = jobs?.available ? {...jobs,stale:true} : {available:false,error:'Main unavailable'};
    for(const name of ['host','history']){
      const block=this.dashboardBlocks[name];
      this.dashboardBlocks[name]=block?.available?{...block,stale:true}:block||{available:false};
    }
    this.contributorToken=null;
    this.contributorContent?.replaceChildren();
    if(this.bucketSelect)this.bucketSelect.value='';
    this.paintDashboard();
  }

  renderDashboardNavigation(){
    const labels=this.section==='system'?[['services','Services'],['protection','Protection']]:
      this.section==='activity'?[['all','Job history']]:[['all','All schedules'],['enabled','Enabled']];
    if(['activity','schedules'].includes(this.section))labels.push(['main-wide','Main-wide']);
    this.navigation.replaceChildren(...[['overview','Overview'],...labels].map(([key,label])=>{
      const selected=this.dashboardMode==='overview'?(this.mainWide?key==='main-wide':key==='overview'):key===this.filter;
      const button=el('button',`section-nav-item${selected?' selected':''}`,label);
      if(selected)button.setAttribute('aria-current','page');
      button.onclick=()=>{
        if(!['overview','main-wide'].includes(key))return this.openInventory(key);
        this.mainWide=key==='main-wide';
        this.dashboardBlocks={};this.healthReport=null;this.dashboardMode='overview';
        this.filter='all';this.query='';this.cursor=null;
        return this.showDashboard(this.section);
      };
      return button;
    }));
    if(['activity','schedules'].includes(this.section)){
      const routines=this.section==='schedules';
      const button=el('button','section-nav-item',routines?'Back to Activity':'Native routines');
      button.onclick=()=>this.openSection(routines?'activity':'schedules');
      this.navigation.append(button);
    }
  }
  async refreshDashboard(refresh=false){
    if(!this.dashboardActive||this.section==='files'||this.section==='project'||this.windowHidden||document.hidden)return;
    if(this.dashboardBusy){this.dashboardQueued=refresh||this.dashboardQueued==='force'?'force':'normal';return;}
    const token=crypto.randomUUID();this.dashboardToken=token;this.dashboardBusy=token;
    const hostOverview=this.section==='activity'&&this.dashboardMode==='overview';
    const boundary=hostOverview?hostHistoryBoundary(this.hostRange):null;
    const hostHistory=hostOverview&&(refresh||!this.dashboardBlocks.history||this.historyBoundary!==boundary);
    if(hostHistory){
      this.historyRefreshing=true;
      this.dashboardView.updateHistoryStatus(this.dashboardBlocks.history,true);
    }
    try{
      const jobHistory=this.section==='activity'&&this.dashboardMode==='inventory';
      const result=await this.api.dashboard({
        ...this.currentScope(),section:this.section,token,refresh,jobHistory,state:'all',
        ...(this.section==='system'&&this.dashboardMode==='inventory'&&
          {block:this.filter==='protection'?'protection':'health',healthReport:this.healthReport||undefined}),
        ...(hostOverview&&{hostRange:this.hostRange,hostOverview,hostHistory}),
        status:this.section==='schedules'&&['active','paused','disabled'].includes(this.filter)?this.filter:undefined,
        query:this.query||undefined,cursor:this.cursor||undefined,
      });
      if(this.dashboardToken!==token||result.hidden)return;
      for(const [name,value]of Object.entries(result.blocks))this.applyDashboardBlock(name,value);
      if(result.blocks.history?.available&&!result.blocks.history.stale)this.historyBoundary=boundary;
      this.dashboardFailures=Object.values(result.blocks).every(b=>!b.available||b.stale)?(this.dashboardFailures||0)+1:0;
    }catch(e){
      if(this.dashboardToken===token){
        if(hostOverview){
          for(const name of hostHistory?['host','history']:['host']){
            const previous=this.dashboardBlocks[name];
            this.applyDashboardBlock(name,previous?.available?{...previous,stale:true}:{available:false});
          }
        }else if(this.section==='system'&&this.healthBox){
          this.dashboardBlocks.health={available:false};
          this.paintDashboard();
        }else this.notice(e.message);
      }
    }
    finally{
      if(this.dashboardBusy===token)this.dashboardBusy=false;
      if(this.dashboardToken===token){
        if(hostHistory){
          this.historyRefreshing=false;
          this.dashboardView.updateHistoryStatus(this.dashboardBlocks.history,false);
        }
        if(this.dashboardQueued){
          const force=this.dashboardQueued==='force';
          this.dashboardQueued=false;
          queueMicrotask(()=>this.refreshDashboard(force));
        }else if((this.dashboardMode==='overview'||this.section==='system'&&!this.healthReport)&&!this.windowHidden&&!document.hidden){
          const delay=(this.section==='system'||this.section==='activity'?15000:60000)*Math.min(8,2**(this.dashboardFailures||0));
          this.dashboardTimer=setTimeout(()=>this.refreshDashboard(),Math.min(delay,120000));
        }
      }
    }
  }
  applyDashboardBlock(name,value){
    const previous=this.dashboardBlocks[name];
    this.dashboardBlocks[name]=value;
    if(name==='history')this.historyRefreshing=false;
    if(name==='host'&&this.dashboardView.updateHostReadings(value))return;
    if(!previous||['savedAt','cached','stale','available','reason','error'].some(key=>previous[key]!==value[key])||
       !Object.hasOwn(value,'savedAt'))this.paintDashboard();
  }
  openInventory(filter='all'){
    if(this.healthReport)delete this.dashboardBlocks.health;
    this.healthReport=null;
    this.dashboardMode='inventory';this.filter=filter;this.cursor=null;
    if(this.section==='activity')delete this.dashboardBlocks.jobs;
    return this.showDashboard(this.section);
  }
  paintDashboard(){
    if(!this.dashboardContent||!this.dashboardActive)return;
    if(this.section==='schedules')this.createRoutine.hidden=!this.canCreateRoutine();
    if(this.section==='system'){
      this.dashboardView.render('system',this.dashboardBlocks,{
        mode:this.dashboardMode==='overview'?'overview':this.filter,
        healthReport:this.healthReport,openHealthHistory:report=>this.showHealthHistory(report),
        scopeLabel:this.healthBox?this.boxLabel(this.healthBox):'Main-wide',
        inspectFindings:async()=>{
          try{await this.inspectDetail('Retained protection findings',await this.api.inspect({kind:'protection'}));}
          catch(error){this.notice(error.message);}
        },
      });
      return;
    }
    if(this.dashboardMode==='overview'){
      if(this.section==='activity'){
        this.updateHostBuckets();
        this.dashboardView.render(this.section,this.dashboardBlocks,{contribution:this.contribution,selectBucket:bucket=>this.selectHostBucket(bucket),historyRefreshing:this.historyRefreshing});
      }else this.dashboardView.render(this.section,this.dashboardBlocks);
      return;
    }
    this.dashboardView.destroy();const outer=this.dashboardContent;
    if(['activity','schedules'].includes(this.section)){
      if(!outer.querySelector('.section-filter')){const input=el('input','section-filter');input.type='search';input.placeholder=`Filter ${this.section}`;input.setAttribute('aria-label',`Filter ${this.section}`);input.value=this.query;
        input.oninput=()=>{this.query=input.value;this.cursor=null;this.renderRows();};
        input.onkeydown=event=>{if(event.key==='Enter')event.preventDefault();};outer.append(input,el('div','inventory-results'));
      }
    }else outer.replaceChildren();
    const pane=['activity','schedules'].includes(this.section)?outer.querySelector('.inventory-results'):outer;pane.replaceChildren();let data,items=[];
    if(this.section==='activity'){data=this.dashboardBlocks.jobs?.data;items=(data?.items||[]).map(jobItem);}
    if(this.section==='schedules'){
      const {hermes,hermesManagement}=this.dashboardBlocks,h=hermes?.data;
      const management=!hermes?.stale&&hermesManagement?.available&&!hermesManagement.stale?hermesManagement.data:undefined;
      items=(h?.availability==='available'?h.jobs||[]:[]).map(s=>nativeItem(s,h.source,management));
    }
    for(const block of Object.values(this.dashboardBlocks))if(block.error)pane.append(el('p','section-qualification warning',block.error));
    this.data={items,limited:data?.complete===false||this.section==='activity',observedAt:this.section==='activity'?this.dashboardBlocks.jobs?.observedAt:data?.observed_at};
    const target=el('div',`section-table resources-${this.section}`);target.id='section-rows';pane.append(target);this.renderRows();
  }

  renderNavigation() {
    const items = this.section === 'activity' ? [['all', 'All activity'], ['attention', 'Needs attention'], ['running', 'In progress'], ['completed', 'Completed']]
        : this.section === 'schedules' ? [['all', 'All schedules'], ['enabled', 'Enabled']]
          : this.section === 'system' ? [['all', 'Overview'], ['services', 'Services'], ['workers', 'Workers'], ['protection', 'Protection']]
            : [['all', 'Project overview']];
    this.navigation.replaceChildren(...items.map(([key, label]) => {
      const b = el('button', `section-nav-item${this.filter === key ? ' selected' : ''}`, label);
      if(this.filter===key)b.setAttribute('aria-current','page');
      b.onclick = () => {
        this.filter = key;
        if (this.section === 'system' && (key === 'protection' || this.ref === 'protection')) this.show('system', { ref: key === 'protection' ? 'protection' : undefined });
        else { this.renderNavigation(); if (this.data) this.render(); }
      }; return b;
    }));
  }

  render() {
    const pane = this.container; pane.replaceChildren();
    const title = this.section === 'project' ? this.data.name || 'Project' : sectionTitle(this.section);
    const header = el('div', 'section-heading'); header.append(el('h1', '', title));
    const controls = el('div', 'section-controls');
    header.append(controls); pane.append(header);
    if (this.data.cached || this.data.offline) pane.append(el('p', 'section-qualification', `${this.data.offline ? 'Offline snapshot' : 'Snapshot'} · ${when(this.data.observedAt)}`));
    for (const error of this.data.errors || []) pane.append(el('p', 'section-qualification warning', error));
    if (['activity', 'schedules'].includes(this.section)) {
      const search = el('input', 'section-filter'); search.type = 'search'; search.setAttribute('aria-label', `Filter ${this.section}`); search.placeholder = 'Filter'; search.value = this.query;
      search.oninput = () => { this.query = search.value; this.renderRows(); }; pane.append(search);
      const target = el('div', `section-table resources-${this.section}`); target.id = 'section-rows'; pane.append(target); this.renderRows();
    } else if (this.section === 'project') this.renderProject();
    else this.renderSystem();
    this.commands = [
      ...(this.section === 'project'&&this.data.path&&this.exportSnapshot?[{label:'Export project snapshot',icon:'package-open',run:()=>this.exportSnapshot(this.ref)}]:[]),
      { label: 'Refresh current section', icon: 'refresh-cw', run: () => this.show(this.section, { ref: this.ref, refresh: true }) },
    ];
    this.icons();
  }

  renderRows() {
    const rows = this.container.querySelector('#section-rows');
    if (!rows) return;
    const query = this.query.toLowerCase();
    const items = (this.data.items || []).filter(item => {
      const searchable=[item.name,item.owner,item.status,item.description];
      if (query && !searchable.join(' ').toLowerCase().includes(query)) return false;
      if (this.filter === 'all') return true;
      if (this.section === 'schedules') return this.filter === 'enabled' ? item.enabled : item.owner === this.filter;
      if (this.filter === 'attention') return /failed|error|blocked|conflict|manual|unavailable/.test(item.status);
      if (this.filter === 'running') return /running|pending|queued|processing|waiting/.test(item.status);
      if (this.filter === 'completed') return /completed|succeeded|accepted/.test(item.status);
      return true;
    });
    const header=el('div','resource-heading');
    const labels = ['Name', 'Owner', 'Status'];
    if (this.section === 'schedules') labels.push('Next run', 'Actions');
    else labels.push('Updated');
    for (const label of labels) header.append(el('span', '', label));
    rows.replaceChildren(header);
    for (const item of items) {
      item.scope||=this.currentScope();
      const row = el('div', 'resource-row');
      const name = el('button', 'resource-name'); name.append(el('strong', '', item.name));
      if(item.description||item.path)name.append(el('small','',item.description||item.path));name.dataset.tooltip=[item.name,item.description||item.path].filter(Boolean).join('\n');
      name.onclick = () => this.inspect(item).catch(error => this.notice(error.message));
      row.append(name);
      const owner = item.owner === 'jobs' ? 'Job history' : item.owner || '—';
      const status = el('span', `resource-status status-label ${statusClass(item.status)}`, human(item.status));
      row.append(el('span', 'resource-owner', owner), status);
      if (this.section === 'schedules') {
        const actions=el('div','resource-actions');
        const time = el('span', 'resource-time', item.enabled ? relativeTime(item.next) : '—'); time.dataset.tooltip = `Next: ${when(item.next)}\n${item.expression || ''} · ${item.timezone || 'Native timezone'}\nLast: ${when(item.last)} · ${item.result || 'Unknown'}`; row.append(time);
        if (item.owner==='hermes'&&item.controllable&&!item.managed) {
          if (['active', 'scheduled', 'paused', 'disabled'].includes(item.status)) actions.append(this.button(item.enabled ? 'Pause schedule' : 'Resume schedule', item.enabled ? 'pause' : 'play', () => this.scheduleStatus(item)));
          if (item.status === 'paused') actions.append(this.button('Edit timing', 'calendar-cog', () => this.editTiming(item)));
        }
        row.append(actions);
      } else {const time=el('span','resource-time',relativeTime(item.at));time.dataset.tooltip=when(item.at);row.append(time);}
      rows.append(row);
    }
    if (!items.length) rows.append(el('p', 'empty', 'No matching entries'));
    const limit=this.section==='activity'&&this.dashboardMode==='inventory'?' · bounded job history':' · bounded recent window';
    const foot = el('p', 'section-qualification', `${items.length} shown${this.data.limited ? limit : ''} · Loaded ${relativeTime(this.data.observedAt)}`);foot.dataset.tooltip=when(this.data.observedAt); rows.append(foot); this.icons(rows);
  }

  async inspect(item, refreshLocal=()=>this.show('activity',{refresh:true})) {
    if(item.owner==='local'&&item.status==='preview'&&item.directory){
      const detail=await this.api.inspect({owner:'local',kind:'activity',ref:item.id});
      if(await confirmAction('Dismiss unconfirmed move?',detail.summary+'\n\nNo move will be sent. The saved preview stays in history.','Dismiss preview'))await this.api.mutate({root:item.root,path:item.path,operation:'dismiss_folder_move',operation_id:item.id});
      await refreshLocal();return;
    }
    if(item.owner==='local'&&item.directory&&['conflict','held'].includes(item.status)){
      const review=await this.api.keepFolderHere({id:item.id});
      if(!review.can_cancel)return this.inspectDetail('Folder operation needs review',review);
      if(await confirmAction('Keep folder here?',review.summary,'Keep folder here')){
        await this.api.keepFolderHere({id:item.id,confirm:true});this.notice('Invalid move cancelled. Folder and saved edits preserved.');await refreshLocal();
      }
      return;
    }
    if(item.owner==='local'&&item.path&&item.root&&['conflict','held'].includes(item.status)){
      let review;
      try{review=await this.api.reviewNote({root:item.root,path:item.path});}
      catch(error){
        const project=item.path?.match(/^Projects\/([^/]+)\//)?.[1];if(!project)throw error;
        const name=item.path.split('/').at(-1),target=`Notes/${project}-${name.replace(/(\.[^.]+)$/,'-recovered$1')}`;
        let recovery;try{recovery=await this.api.recoverArchivedNote({root:item.root,path:item.path,project,target});}catch{throw error;}
        if(await confirmAction('Recover edited archive note?',recovery.summary,'Save recovered copy')){
          const result=await this.api.recoverArchivedNote({root:item.root,path:item.path,project,target,token:recovery.token});
          this.notice(result.status==='resolved'?'Recovered copy accepted on Main · archived original preserved':'Recovered copy saved · awaiting Main; original requests still held');await refreshLocal();
        }
        return;
      }
      const result=await form('Review note conflict',[
        {name:'main',label:review.sourceExists?'Current Main version':'Main file is absent',type:'textarea',value:review.source,readOnly:true},
        ...(review.external!==undefined?[{name:'external',label:'External local version',type:'textarea',value:review.external,readOnly:true}]:[]),
        {name:'text',label:'Version to save',type:'textarea',value:review.local,required:false},
      ],{submit:review.sourceExists?'Save reviewed version':'Recreate reviewed note',description:review.path});
      if(result){await this.api.resolveNote({token:review.token,text:result.text});this.notice('Reviewed version saved locally · awaiting Main');await refreshLocal();}
      return;
    }
    if (item.owner==='local'&&(item.status==='local_recovery'||!item.path||!item.root))return this.inspectDetail('Local recovery',await this.api.inspect({owner:'local',kind:'activity',ref:item.id}));
    if (item.path && item.root) return this.openFile(item.path, item.root);
    const scope=item.scope||this.currentScope(),detail = await this.api.inspect({ ...scope,kind: this.section, ref: item.id, owner: item.owner, profile:item.profile,host:item.host,evidence:true });
    if(detail.job){const j=detail.job;detail.summary=`Owner: Hermes\nProfile: ${j.profile||item.profile}\nStatus: ${j.paused?'Paused':j.terminal?'Completed':'Scheduled'}\nTimezone: ${detail.timezone}\nName: ${j.name}\nSchedule: ${j.schedule?.expr||j.schedule?.run_at||j.schedule?.display||'Unknown'}\nManagement: ${j.managed?'Project declaration; edit the project source':'Native agent routine'}`;detail.sections=[{title:'Task',text:j.prompt}];detail.qualification='Read from the exact registered profile on Main. Viewing does not run this task.';}
    await this.inspectDetail(item.name,detail,scope);
  }

  async inspectDetail(title,detail,scope=this.currentScope()){
    const content=el('div','owner-evidence');
    for(const link of detail.links||[])content.append(this.button(link.name,'external-link',()=>this.api.external(link.url),true));
    for(const section of detail.sections||[]){
      const band=el('section','evidence-section');band.append(el('h3','',section.title),el('pre','evidence-text',section.text||'No retained value'));
      if(section.inspect)band.append(this.button(section.label||'Inspect artifact','file-search',async()=>{
        try{
          const next=await this.api.inspect({...section.inspect,...scope});if(!content.isConnected)return;
          const dialog=document.querySelector('#action-dialog');
          await new Promise(resolve=>{dialog.addEventListener('close',resolve,{once:true});dialog.close();});
          await this.inspectDetail(section.title,next,scope);
        }catch(error){let failure=band.querySelector('.field-error');if(!failure){failure=el('p','field-error');failure.setAttribute('role','status');band.append(failure);}failure.textContent=error.message;}
      },true));content.append(band);
    }
    if(detail.qualification)content.append(el('p','section-qualification',detail.qualification));
    if(detail.sections&&!detail.sections.length)content.append(el('p','empty','No matching retained findings'));
    return form(title,[],{submit:'Close',description:detail.summary,content});
  }

  renderProject() {
    const d = this.data, p = this.container;
    const actions = el('div', 'section-controls project-primary-actions'),secondary=[];
    if (d.path) actions.append(this.button('Open folder', 'folder-open', () => this.openFolder(d.root || 'box', d.path), true));
    if (d.path&&this.focusFolder) actions.append(this.button('Focus folder', 'focus', () => this.focusFolder(d.root||'box',d.path), true));
    if(this.openData)secondary.push({label:'Application data',icon:'database',run:()=>this.openData(this.ref)});
    if(d.path&&this.timeline)secondary.push({label:'Timeline',icon:'history',run:()=>this.timeline(d.root||'box',d.path)});
    if(d.path&&this.exportSnapshot)secondary.push({label:'Export snapshot',icon:'package-open',run:()=>this.exportSnapshot(this.ref)});
    if(d.path&&this.workingCopy)secondary.push({label:'Working copy on Mac',icon:'copy',run:()=>this.workingCopy(d.root||'box',d.path)});
    const basecamp = projectExternalURL(d.basecamp);
    if (basecamp) actions.append(this.button('Open Basecamp', 'external-link', () => this.api.external(basecamp), true));
    actions.append(this.button('Project context', 'notebook-text', async()=>{
      const context=await this.api.inspect({kind:'project-context',ref:this.ref});
      if(context.sections?.length)context.summary=context.summary.split('\n').filter(line=>!['purpose:','current_focus:','progress:','blockers:','next_action:'].some(key=>line.startsWith(key))).join('\n');
      await this.inspectDetail('Project context',context);
    }));
    if(secondary.length&&this.menu)actions.append(this.button('More project actions','ellipsis',event=>this.menu(secondary,event.currentTarget)));
    actions.append(this.button('Back to Files', 'arrow-left', () => this.openSection('files'))); p.append(actions);
    if(d.path)p.append(el('p','project-statusline',`${d.root==='storage'?'Storage':this.boxLabel()} / ${d.path}`));
    const overview=el('div','project-overview'),current=el('div','project-current'),resources=el('div','project-resources');overview.append(current,resources);p.append(overview);
    current.append(el('p','section-qualification',`Project-file guidance · read ${when(d.observedAt)}. Open source/context to resolve conflicting stages.`));
    const proseKeys=['Focus','Next action','Blockers','Progress','Purpose','Description'];
    const prose = value => projectProse(value, d, { navigate: (target, intent) => this.openProjectLink(target, intent), failed: error => this.notice(error.message) });
    for(const key of proseKeys)if(d.facts?.[key]){const band=el('section','project-context-band');band.append(el('h2','',key==='Focus'?'Current focus':key),prose(d.facts[key]));(['Purpose','Description'].includes(key)?p:current).append(band);}
    const evidence=el('details','project-evidence');evidence.append(el('summary','','Project evidence'));
    const facts = el('dl', 'facts');
    for (const [label, value] of Object.entries(d.facts || {})) { if([...proseKeys,'Status','Work state'].includes(label)||value===null||value===undefined||value==='')continue;facts.append(el('dt', '', label), el('dd', '', typeof value === 'string' ? value : JSON.stringify(value))); }evidence.append(facts);p.append(evidence);
    for (const group of (d.groups || []).filter(group=>group.items?.length)) {
      const band = el('section', 'detail-band'); band.append(el('h2', '', group.title));
      for (const item of group.items || []) {
        const row = el('div', 'detail-line project-resource'); row.append(el('strong', '', item.name), prose(item.description || item.status || ''));
        const target = resolveProjectLink(item.path, d, { rooted: true, root: item.root || d.root || 'box' });
        if (target) {
          if (!target.external && item.kind === 'directory') target.directory = true;
          row.append(alternateProjectNavigation(this.button('Open resource', 'arrow-up-right', event => {
            event.preventDefault();return this.openProjectLink(target, navigationIntent(event));
          })));
        }
        band.append(row);
      }
      if (!group.items?.length) band.append(el('p', 'section-qualification', group.empty || 'No entries')); resources.append(band);
    }
    if(d.path&&this.api.knowledgeCatalog){const shelf=el('section','detail-band project-recent-notes');shelf.append(el('h2','','Recent source notes'),el('p','section-qualification','Loading known metadata…'));resources.prepend(shelf);const generation=this.generation,ref=this.ref;
      this.api.knowledgeCatalog({root:d.root||'box',path:d.path,compact:true,quick:true}).then(result=>{if(generation!==this.generation||this.ref!==ref||!shelf.isConnected)return;shelf.replaceChildren(el('h2','','Recent source notes'));const items=recentKnowledge(result.items||[],[],5);for(const item of items){const b=el('button','project-note-link',item.path.split('/').pop().replace(/\.md$/i,''));b.dataset.tooltip=item.path;b.onclick=()=>this.openFile(item.path,item.root);shelf.append(b);}shelf.append(el('p','section-qualification',items.length?'Source observation order, not a task list.':'No dated notes in the loaded metadata; open the project folder for every file.'));}).catch(()=>{if(shelf.isConnected)shelf.replaceChildren(el('h2','','Recent source notes'),el('p','section-qualification','Metadata unavailable; the project folder remains accessible.'));});
    }
  }

  openProjectLink(target, intent) {
    if (target.external) return this.api.external(target.external);
    if (target.directory) return this.openFolder(target.root, target.path, intent);
    return this.openFile(target.path, target.root, { ...intent, ...(target.heading ? { heading: target.heading } : {}) });
  }

  renderSystem() {
    for (const group of this.data.groups || []) {
      if (this.filter !== 'all' && this.filter !== group.key) continue;
      const band = el('section', 'detail-band'); band.append(el('h2', '', group.title));
      for (const item of group.items || []) {
        const row = el('div', 'detail-line'),evidence=el('div','evidence-summary');
        row.append(el('strong', '', item.name), el('span', /^-?\d/.test(item.status)?'metric-value':`status-label ${statusClass(item.status)}`, human(item.status)));
        if(item.evidenceAt){const age=el('small','',`${item.evidenceLabel||'Observed'} ${relativeTime(item.evidenceAt)}`);age.dataset.tooltip=when(item.evidenceAt);evidence.append(age);}
        if(item.detail){const detail=el('details',''),summary=el('summary','','Evidence');detail.append(summary,el('p','',item.detail));evidence.append(detail);}
        row.append(evidence);band.append(row);
      }
      if (!group.items?.length) band.append(el('p', 'section-qualification', 'No current data')); this.container.append(band);
    }
  }

  canCreateRoutine(){
    const block=this.dashboardBlocks.hermesManagement,options=block?.data;
    return !this.mainWide&&block?.available&&!block.stale&&Boolean(options?.profile||options?.profiles?.length===1);
  }

  async newSchedule() {
    if(!this.canCreateRoutine())throw Error('A registered Hermes profile is unavailable for this Box.');
    const scope={box:this.box()},label=this.boxLabel();
    const current=()=>this.section==='schedules'&&this.box()===scope.box&&!this.mainWide;
    const choice=await form('New Hermes routine',[{name:'cadence',label:'Timing',options:[{value:'daily',label:'Every day'},{value:'weekly',label:'Every week'},{value:'once',label:'Once'},{value:'advanced',label:'Advanced cron'}]}],{submit:'Continue',description:label});
    if(!choice||!current())return;
    const options=await this.api.inspect({...scope,kind:'hermes-options'}),zone=options.timezone;
    if(!current())return;
    const profile=options.profile||(options.profiles?.length===1?options.profiles[0].id:null);
    if(!profile)throw Error('A registered native agent is unavailable for this Box.');
    const agent=options.profiles?.find(p=>p.id===profile)?.name||profile;
    const value=await form(`Schedule a ${agent} task`,[
      {name:'name',label:'Name'},
      {name:'prompt',label:`Task for ${agent}`,type:'textarea'},
      ...this.timingFields(choice.cadence,zone),
    ],{submit:'Create paused',description:`${label} · ${agent} on Main · ${zone}. Delivery remains in Hermes.`});
    if(!value||!current())return;
    const timing=scheduleTiming({...value,cadence:choice.cadence});
    await this.api.action({...scope,kind:'schedule-create',...value,...timing,owner:'hermes',host:'main',profile});
    await this.show('schedules',{refresh:true});
    this.notice('Schedule created paused');
  }

  timingFields(cadence,zone){return cadence==='once'?[{name:'at',label:`Run at (${Intl.DateTimeFormat().resolvedOptions().timeZone})`,type:'datetime-local'}]:[
    ...(cadence==='advanced'?[{name:'expression',label:'Cron expression',placeholder:'0 9 * * 1'}]:[{name:'time',label:'Time',type:'time',value:'09:00'},...(cadence==='weekly'?[{name:'weekday',label:'Day',options:['Sunday','Monday','Tuesday','Wednesday','Thursday','Friday','Saturday'].map((label,value)=>({label,value})),value:'1'}]:[])]),
    {name:'timezone',label:'Hermes profile timezone',value:zone,readOnly:true}];}

  async scheduleStatus(item) {
    const scope=item.scope||this.currentScope();let native;
    if(item.owner==='hermes'){const d=await this.api.inspect({...scope,kind:'schedule',ref:item.id,owner:'hermes',profile:item.profile,host:item.host});native=d.job;if(!native||native.managed||native.terminal)throw Error('This routine stays managed by its project declaration or terminal history.');}
    if (!await confirmAction(item.enabled ? 'Pause schedule?' : 'Resume schedule?', `${item.name}\n${item.expression || ''} · ${item.timezone || 'UTC'}`, item.enabled ? 'Pause' : 'Resume')) return;
    await this.api.action({ ...scope,kind: item.enabled ? 'schedule-pause' : 'schedule-resume', ref: item.id,...native?{owner:'hermes',host:item.host,profile:item.profile,revision:native.revision}:{} });
    await this.show('schedules', { refresh: true });
  }

  async editTiming(item) {
    const scope=item.scope||this.currentScope();
    if(item.owner==='hermes'){
      const d=await this.api.inspect({...scope,kind:'schedule',ref:item.id,owner:'hermes',profile:item.profile,host:item.host}),j=d.job;
      if(!j?.editable||!j.paused)throw Error('Only paused native prompt routines can be edited here. Declared/script routines use their original owner.');
      const value=await form(`Edit paused ${j.profile||item.profile} routine`,[{name:'name',label:'Name',value:j.name},{name:'prompt',label:'Task',type:'textarea',value:j.prompt},{name:'expression',label:'Schedule',value:j.schedule?.expr||j.schedule?.run_at||j.schedule?.display}],{submit:'Save paused',description:`Hermes profile timezone: ${d.timezone}. This does not resume or run the task.`});
      if(value)await this.api.action({...scope,kind:'schedule-edit',owner:'hermes',host:item.host,profile:item.profile,ref:item.id,revision:j.revision,...value});
      if(value)await this.show('schedules',{refresh:true});return;
    }

  }

}
