import {pinnedProjects,recentProjects} from './project-recents.js';
import {activityMatches, attentionSummary} from '../src/workspace-presentation.mjs';
import { FileTree } from './file-tree.js';
import { DocumentTabs } from './tabs.js';
import { Sections } from './sections.js';
import { resolveTaskAttachment } from './inbox-links.js';
import { WorkView } from './work-view.js';
import { workFileLocation } from '../src/work-request.mjs';
import { form, confirmAction } from './dialogs.js';
import { openExactFile } from '../src/exact-file-location.mjs';
import { boxReadError, fileReadIssue, verifyFileBox } from '../src/file-read-status.mjs';
import {reviewProjectLifecycle} from './project-lifecycle.js';
import {confirmReviewedFolderMove,fileReviews} from './file-review.js';
import {parentFilePath} from '../src/file-review.mjs';
import { canvasView, baseView, scrollHeading } from './note-views.js';
import { isMarkdown, editorLanguage,isEditableText } from '../src/file-formats.mjs';
import { LiveEditor } from './live-editor.js';
import { DocumentSaver } from './document-saver.js';
import { documentTemplate,documentName,quickOpenPath } from './file-commands.js';
import { documentMetrics } from './document-metrics.js';
import { sidebarWidth,sidebarBounds } from './sidebar-sizing.js';
import { ContextMenu } from './context-menu.js';
import {groupFileMenu} from './file-menu-model.js';
import {syntaxThemes} from './syntax-themes.js';
import {installTooltips} from './tooltips.js';
import {Settings} from './settings.js';
import {themeOptions} from './themes.js';
import {ExplorerFocus} from './explorer-focus.js';
import {CsvEditor} from './csv-editor.js';
import {CanvasEditor} from './canvas-editor.js';
import {PdfViewer} from './pdf-viewer.js';
import {DocumentPreview} from './document-preview.js';
import {interactiveBase} from './base-view.js';
import {KnowledgeView} from './knowledge-view.js';
import {TimelineView} from './timeline-view.js';
import {loadWorkspaceSession,saveWorkspaceSession} from '../src/session-state.mjs';
import {navigationIntent,bindNavigation} from './navigation-intent.js';
import {loadEditorPreferences,applyEditorPreferences} from './editor-preferences.js';
import {clipboardEntries,pasteTarget} from './file-clipboard.js';
import {NoteContext} from './note-context.js';
import {LinkPreview} from './link-preview.js';
import {mergeSearchHits,openSearchHit,visibleFilenameItems} from '../src/search-results.mjs';
import {isBoxRef,isWritableFileRoot} from '../src/box-roots.mjs';
import {visibleExplorerEntries,loadExplorerVisibility,saveExplorerVisibility,explorerVisibilityModes,explorerVisibilityMode,nextExplorerVisibility} from './explorer-visibility.js';
import {attachmentLink} from '../src/attachment-reference.mjs';
import {refreshApplicationFolders} from '../src/application-watch-refresh.mjs';
import {MacWatchRefresh} from './mac-watch-refresh.js';
import {TabStrip} from './tab-strip.js';
import {ViraAppearance} from './vira-appearance.js';

const $ = selector => document.querySelector(selector);
const api = new Proxy({}, {get:(_,name)=>{
  const value=window.workspace[name];
  if(!['overview','inspect','action','dashboard','applicationData'].includes(name)||typeof value!=='function')return value;
  return (input={})=>{
    if((name==='dashboard'&&input.section==='system')||(name==='inspect'&&input.kind==='protection'))return value(input);
    const explicit=input.root||input.input?.root||input.from_root;
    const box=input.box|| (isBoxRef(explicit)?explicit:state.activeBox);
    return value({...input,...input.all_boxes?{}:{box}});
  };
}});
installTooltips();
let statisticsTimer,paletteSearchTimer,paletteSearchSequence=0,contextSequence=0;
const state = { roots: [], root: 'box', path: '', section: 'files', filesView:'empty', entries: [], page: null, selected: -1, document: null, recents: [], editing: false, dirty: false, sequence: 0, paletteIndex: 0, paletteItems: [], paletteMode:'commands', cache: null };
state.entrySelectionRevision=0;
state.activeBox=localStorage.getItem('active-box')||'box';
state.explorerVisibility=loadExplorerVisibility(localStorage);
const writableRoot=root=>root==='mac'||(root==='storage'?isWritableFileRoot(state.roots.find(value=>value.ref===root)):isBoxRef(root)&&state.roots.some(value=>value.ref===root&&value.available!==false&&value.read_only!==true));
const mainContentRoot=root=>isBoxRef(root)||root==='storage';
const rail = [...document.querySelectorAll('.rail > button')];
const railIcons=rail.map(button=>button.querySelector('[data-lucide]').dataset.lucide);
const sectionLabel = section => ({schedules:'Native routines',activity:'Activity',system:'System'})[section] ||
  rail.find(button => (button.dataset.section || button.id) === section)?.getAttribute('aria-label') || 'Files';
const activeBoxAvailable = () => isBoxRef(state.activeBox)&&state.roots.some(root=>root.ref===state.activeBox&&root.available!==false);
const tabs = new DocumentTabs();
const tabStrip=new TabStrip($('#document-tabs'),$('#tabs-previous'),$('#tabs-next'));
const retainedSession=loadWorkspaceSession(localStorage);let restoringSession=true;
if(retainedSession?.activeBox)state.activeBox=retainedSession.activeBox;
const editors = new WeakMap();
const visualEditors=new WeakMap();let activeVisual=null;
let activeKnowledge=null;
applyEditorPreferences(loadEditorPreferences(localStorage));
const visualFile = value => /\.(canvas|base|csv|tsv)$/i.test(value.path);
const saver = new DocumentSaver({
  persist: persistDraft,
  write: (value, text, base) => {
    verifyFileBox(value.root,value.box_id,fileRoot(value.root));
    return api.save({ root: value.root, path: value.path, text, base, binding_id: value.binding_id });
  },
  saved: (value, result) => {
    if (value.root === 'mac' && !value.dirty) value.macSourceChanged = false;
    if (state.document === value) { state.dirty = value.dirty; $('#document-dirty').hidden = !value.dirty; renderAvailability(value); latency(value.root==='mac'?'Saved on this Mac':result.pending ? 'Saved locally · awaiting Main' : 'Saved locally · Main accepted'); }
    renderTabs();
  },
  failed: (value, error) => { if (state.document === value) { state.dirty = true; $('#document-dirty').hidden = false; notice(`Draft preserved: ${error.message}`); } },
});
const macWatch = new MacWatchRefresh({
  tabs,
  open: input => api.open(input),
  prepare: value => {
    if (state.document !== value) return;
    if (document.activeElement?.matches('.note-properties :is(input,textarea):not([readonly])')) return false;
    activeVisual?.flush?.();
  },
  changed: (value, contentChanged) => {
    if (value.kind === 'text' && contentChanged) {
      editors.get(value)?.replaceText(value.text);
      visualEditors.get(value)?.replaceText(value.text);
    }
    if (state.document !== value) return;
    if (contentChanged && (value.kind !== 'text' || /\.base$/i.test(value.path) && !state.editing)) renderDocument();
    else { renderAvailability(value); renderDocumentStats(); }
  },
  conflict: value => {
    value.macSourceChanged = true;
    if (state.document === value) renderAvailability(value);
  },
  refreshAttachments: value => editors.get(value)?.refreshAttachments(),
});
const annotationRequests = new Map();
try { state.recents = JSON.parse(localStorage.getItem('recent-files') || '[]').slice(0, 30); } catch { /* A damaged recent list must not prevent opening files. */ }
let noticeTimer, draftTimer;
let appearance;
const icons = (root = document) => {
  const render=root=>lucide.createIcons({root,attrs:{'aria-hidden':'true'}});
  if(appearance)appearance.refreshIcons(root,render);else render(root);
};
const node = (tag, className, text) => { const element = document.createElement(tag); if (className) element.className = className; if (text !== undefined) element.textContent = text; return element; };
const icon = name => { const element = node('i'); element.dataset.lucide = name; return element; };
const renderedIcon=name=>{const holder=node('span');holder.append(icon(name));icons(holder);return holder.firstChild;};
const work = new WorkView({
  request:input => api.work(input), icon, icons,
  openAttachment:async ref=>revealCapture({file:await resolveTaskAttachment(state.roots,api.showInbox,ref)}),
  scope:async () => (await api.work({action:'scope'})).scope,
  external:url => api.external(url),
  openFile:file => {
    const {root,path} = workFileLocation(file, state.roots);
    return openFile(path, root, {newTab:true});
  }
});
const inbox = {open:()=>api.capture().catch(error=>notice(error.message))};
async function revealCapture({file,task}) {
  if (task) {
    await showSection('tasks');
    if (work.view?.isConnected) await work.showTask(task);
  } else {
    await openFile(file.path,file.root,{newTab:true,inboxRevision:file.revision});
  }
}
document.addEventListener('keydown',event=>{
  if ((event.metaKey||event.ctrlKey)&&event.shiftKey&&event.code==='KeyI') {
    event.preventDefault(); void inbox.open();
  }
});
window.addEventListener('focus', () => { if (state.section === 'tasks') void work.refresh(false, true); });
const explorerFocus=new ExplorerFocus(localStorage);
const contextMenu=new ContextMenu($('#file-context-menu'),{icon:renderedIcon,failed:notice});
const formatBytes = size => !Number.isFinite(size) ? '' : size < 1024 ? `${size} B` : size < 1024 ** 2 ? `${(size / 1024).toFixed(1)} KB` : size < 1024 ** 3 ? `${(size / 1024 ** 2).toFixed(1)} MB` : `${(size / 1024 ** 3).toFixed(1)} GB`;
const fileIcon = entry => entry.kind === 'directory' ? 'folder' : /\.pdf$/i.test(entry.name) ? 'file-type' : /\.(png|jpg|jpeg|gif|webp)$/i.test(entry.name) ? 'image' : 'file-text';
const rootLabel = root => state.roots.find(value => value.ref === root)?.label || root;
const rawApplicationRoots = new Set();
let fileClipboard=null,clipboardBusy=false;
const tree = new FileTree($('#file-tree'), {
  onScopes:scopes=>{state.explorerScopes=scopes;watchTree();},
  visibilityMode:state.explorerVisibility,
  loader: async input => { const page = await api.list({ ...input, showRaw:rawApplicationRoots.has(input.root), watch: false }); annotate(input.root, page.entries);return page; }, roots: () => explorerFocus.roots(state.roots.filter(root => !root.hidden)),
  selected: () => state.document?{root:state.document.root,path:state.document.path,member:state.document.member}:state.creationTarget||{root:state.root,path:state.path},
  selectFolder:(root,path)=>{state.creationTarget={root,path};},
  contextMenu:(root,entry,event)=>showFileMenu(root,entry,event).catch(error=>notice(error.message)),
  command:(action,entries,event)=>treeCommand(action,entries,event).catch(error=>notice(error.message)),
  openFile, icon, icons, decorate: entry => indicators(entry.annotations),
  dropFiles:async(files,target)=>{try{await api.uploadDrop(files,target);await uploadProgress();}catch(error){notice(error.message);}},
  dropEntry:async(source,destination)=>{
    try { await moveEntry(source.path,source.root,{...source,name:source.path.split('/').pop(),kind:source.kind||(source.directory?'directory':'file')},destination); }
    catch(error) { notice(error.message); }
  },
});
const describeFileRoot = root => state.roots.find(value => value.ref === root);
const fileReviewView=()=>JSON.stringify([state.section,state.sequence,state.activeBox,tabs.activeTab]);
function observedFile(root,path) {
  const parent=parentFilePath(path);
  const cached=tree.model.branches.get(tree.model.key(root,parent))?.page;
  const visible=state.root===root&&state.path===parent&&state.filesView==='directory'&&!state.searchingResults ? state.page : null;
  const page=visible&&(visible.observedAt||0)>(cached?.observedAt||0) ? visible : cached||visible;
  return page?.entries.find(entry=>entry.relative_path===path&&!entry.member&&!entry.root_ref) ||
    (page?.has_more===false&&!page.offline&&page.observedAt ? null : undefined);
}
const beginFileReview=fileReviews({
  action:input=>api.action(input), describeRoot:describeFileRoot, observe:observedFile, activeBox:()=>state.activeBox,
  context:()=>JSON.stringify([fileReviewView(),tree.selectionRevision,state.entrySelectionRevision,
    visibleExplorerEntries(state.entries,state.explorerVisibility)[state.selected]?.relative_path]),
});
async function whileReviewCurrent(intent,work,reportSuperseded=false) {
  try { return await work(); }
  catch(error) {
    if(!intent||intent.current())throw error;
    if(reportSuperseded)throw Object.assign(Error('The file review was superseded.'),{code:'file_review_superseded'});
  }
}
let explorerWatchSignature='';
function watchedExplorerScopes(){
  if(state.section!=='files')return [];
  const scopes=state.sidebarKnowledge?[]:[...(state.explorerScopes||[])];
  if(state.filesView==='directory')scopes.push({root:state.root,path:state.path,directory:true});
  return scopes.filter(({root,path,directory})=>{
    if(!root.startsWith('appdata_'))return true;
    if(state.loading&&root===state.root&&path===state.path)return false;
    if(directory)return !state.page?.offline;
    if(document.body.classList.contains('navigation-collapsed'))return false;
    const page=tree.model.branch(root,path).page;
    return page&&!page.offline;
  }).map(({root,path})=>({root,path}));
}
function watchTree(){
  const scopes=watchedExplorerScopes();
  const signature=JSON.stringify(scopes);if(signature===explorerWatchSignature)return;
  explorerWatchSignature=signature;
  api.watchDirectories(scopes).catch(error=>{if(explorerWatchSignature===signature)explorerWatchSignature='';latency(`Live folders: ${error.message}`);});
}
const sections = new Sections({ api, box:()=>state.activeBox, boxLabel:(box=state.activeBox)=>rootLabel(box),boxBinding:currentBoxBinding, container: $('#section-pane'), navigation: $('#section-navigation'), icons, icon, notice, menu:(actions,anchor)=>{const rect=anchor.getBoundingClientRect();contextMenu.show(actions,{x:rect.left,y:rect.bottom+4},{label:'Project actions'});},openFolder: navigate, focusFolder:(root,path)=>focusFolder(root,path), timeline:(root,path)=>openTimeline({root,path}), openFile, exportSnapshot,workingCopy:makeWorkingCopy,openData:openApplicationData,openSection:showSection });
let activeSyntaxTheme='one-dark';try{activeSyntaxTheme=localStorage.getItem('syntax-theme')||activeSyntaxTheme;}catch{}
function setSyntaxTheme(id){
  if(!syntaxThemes.some(theme=>theme.id===id))return;
  activeSyntaxTheme=id;
  try{localStorage.setItem('syntax-theme',id);}catch{notice('Code highlighting changed for this session. The preference could not be saved.');}
  for(const value of tabs.items.values())editors.get(value)?.setTheme(id);
}
const settings=new Settings({dialog:$('#settings-dialog'),trigger:$('#settings-button'),icon,icons,notice,syntaxChanged:setSyntaxTheme,preferencesChanged:prefs=>{applyEditorPreferences(prefs);for(const value of tabs.items.values())editors.get(value)?.setPreferences(prefs);},api,fileVisibility:{current:()=>state.explorerVisibility,change:setExplorerVisibility,modes:explorerVisibilityModes.map(({id,name})=>({value:id,label:name}))}});
appearance=new ViraAppearance({document,api,changed:()=>{icons();for(const value of tabs.items.values())editors.get(value)?.setTheme(activeSyntaxTheme);}});
settings.appearance=appearance;
void appearance.load().then(()=>{if(settings.dialog.open&&settings.category==='theme')settings.renderCategory();});
let detailsNode;
const noteContext=new NoteContext($('#details-body'),{icon:renderedIcon,icons,navigate:(target,intent)=>target.reference?followLink({root:target.root,path:target.from},target.reference,intent):openFile(target.path,target.root,intent),heading:item=>{const editor=editors.get(state.document);if(editor){editor.view.dispatch({selection:{anchor:item.from},scrollIntoView:true});editor.focus();}},preview:previewLink});
try{noteContext.select(localStorage.getItem('note-context-tab')||'details');}catch{}
$('#details-body').addEventListener('click',()=>localStorage.setItem('note-context-tab',noteContext.selectedTab));
const editorPreviews=new LinkPreview($('#document-content'),{target:anchor=>state.document&&{root:state.document.root,from:state.document.path,reference:anchor.dataset.noteReference},preview:previewLink});
$('#document-content').addEventListener('pointerover',event=>{const link=event.target.closest?.('[data-note-reference]');if(link)link.dataset.noteLink='';},true);
async function previewLink(target,{signal,maxChars=1200}={}){
  if(isBoxRef(target.root)&&isBoxRef(state.document?.root)&&target.root!==state.document.root)return null;
  let resolved=target;if(target.reference){resolved=await api.resolveReference({root:target.root,from:target.from,reference:target.reference});if(signal?.aborted||!resolved||resolved.external||resolved.choices||resolved.requires_navigation||resolved.kind==='directory')return null;}
  if(isBoxRef(resolved.root)&&isBoxRef(target.root)&&resolved.root!==target.root)return null;
  if(signal?.aborted)return null;const current=tabs.get(resolved.root,resolved.path,undefined,currentBoxID(resolved.root));if(current?.kind==='text')return {text:current.text.slice(0,maxChars),title:current.entry.name,qualification:current.dirty?'Local draft · not yet accepted':current.root==='mac'?'On this Mac':'Open working copy'};
  const result=await api.previewText({root:resolved.root,path:resolved.path});if(signal?.aborted)return null;return {text:result.text.slice(0,maxChars),title:resolved.path.split('/').pop(),qualification:result.origin+(result.truncated?' · excerpt':'')};
}
function refreshNoteContext(){noteContext.update({document:state.document,graph:state.document?.graph,detailsNode});}

let filesReturnTab;
async function showFiles(){
  state.sidebarKnowledge=false;
  if(state.filesView!=='knowledge'){
    const returningToDocument=state.section!=='files'&&state.filesView==='document';
    showSection('files');
    if(returningToDocument)renderDocument();
    return;
  }
  const fallback=tabs.visible().find(({page})=>!['knowledge','timeline'].includes(page.kind));
  if(filesReturnTab&&tabs.page(filesReturnTab)?.kind==='file')return selectTab(filesReturnTab);
  for(let step=-1,page; (page=tabs.target(step)); step--){
    if(!['knowledge','timeline'].includes(page.kind))return goHistory(step);
  }
  if(fallback)return selectTab(fallback.id);
  return navigate(state.activeBox,'');
}

function showSection(section, {ref} = {}) {
  if (section==='inbox') return inbox.open();
  let taskMount;
  if(section==='projects'||section==='project'&&!ref)section='files';
  if(state.section==='files'&&section!=='files'){state.sequence++;state.loading=false;}
  if(section!=='files')tree.cancelEmptyCreate();
  if (section !== 'files') { stashDocument(); flushDraft().catch(error => notice(error.message)); }
  if (section !== 'tasks') work.hide();
  state.section = section;
  renderBoxScope();
  setDetailsOpen(section==='files'&&localStorage.getItem('note-context-open')==='true');
  document.body.classList.toggle('section-open', section !== 'files');
  $('#file-tree').hidden = section !== 'files'||Boolean(state.sidebarKnowledge); $('#knowledge-navigation').hidden=section!=='files'||!state.sidebarKnowledge;$('#tree-tools').hidden = section !== 'files'; $('#section-navigation').hidden = section === 'files'; $('#section-pane').hidden = section === 'files';
  $('#explorer-modes').hidden=section!=='files';
  $('#navigation-title').textContent = section==='files'?'':sectionLabel(section);
  $('#navigation-title').hidden=section==='files';$('#details-toggle').disabled=section!=='files';
  for(const button of rail){
    const destination=button.dataset.section||button.id;
    const current=destination===section;
    button.classList.toggle('selected',current);
    if(current)button.setAttribute('aria-current','page');else button.removeAttribute('aria-current');
  }
  if (section === 'files') { sections.hide(); breadcrumbs(); }
  else {
    $('#breadcrumbs').textContent = sectionLabel(section);
    if (section === 'tasks') {
      sections.hide();
      taskMount = work.mount($('#section-pane'), $('#section-navigation'));
    } else if(section!=='system'&&!activeBoxAvailable()){
      sections.hide();
      $('#section-navigation').replaceChildren();
      $('#section-pane').replaceChildren(node('h1','section-title',sectionLabel(section)),node('p','empty','Choose an available Box in the sidebar.'));
    }else sections.show(section,{ref});
  }
  resizeSidebar();renderFilesView();renderTabs();
  return taskMount;
}

function selectBox(root){
  if(!isBoxRef(root)||!state.roots.some(value=>value.ref===root&&value.available!==false))throw Error('Choose an available Box.');
  state.activeBox=root;localStorage.setItem('active-box',root);renderBoxScope();
}
function renderBoxScope(){
  let button=$('#box-scope');
  if(!button){
    button=document.createElement('button');button.id='box-scope';button.className='explorer-scope';
    $('#navigation').querySelector('header').after(button);
    button.onclick=()=>{
      const section=state.section;
      const system=section==='system';
      const available=state.roots.filter(value=>isBoxRef(value.ref)&&value.available!==false);
      const actions=available.map(value=>({id:value.ref,label:value.label,icon:'folder',run:()=>{
        if(system){renderHealthScope(value.ref);return;}
        sections.hide();selectBox(value.ref);showSection(section);
      }}));
      if(system)actions.unshift({id:'main',label:'Main-wide',icon:'server',run:()=>renderHealthScope()});
      contextMenu.show(actions,{x:button.getBoundingClientRect().left,y:button.getBoundingClientRect().bottom});
    };
  }
  const system=state.section==='system';
  button.hidden=state.section==='files'||state.section==='tasks';
  const root=system?sections.healthBox:state.activeBox;
  const selected=state.roots.find(value=>isBoxRef(value.ref)&&value.ref===root&&value.available!==false);
  button.textContent=selected?.label||(system&&!root?'Main-wide':'Choose Box');
  button.setAttribute('aria-label',system?'Select Health scope':'Select workspace Box');
}

function renderHealthScope(root){
  void sections.setHealthBox(root).catch(error=>notice(error.message));
  renderBoxScope();
}

function renderFilesView(){
  watchTree();
  editorPreviews.cancel();
  if(state.filesView!=='document')noteContext.update({document:null});
  const visible=state.section==='files';
  if(!visible||state.filesView!=='document'){activeVisual?.destroy?.();activeVisual=null;}
  if(!visible||state.filesView!=='knowledge'){activeKnowledge?.destroy();activeKnowledge=null;}
  $('#knowledge-pane').hidden=!visible||state.filesView!=='knowledge';
  if(visible&&state.filesView==='knowledge'&&!activeKnowledge)renderKnowledge();
  $('#empty-pane').hidden=!visible||state.filesView!=='empty';
  $('#unavailable-pane').hidden=!visible||state.filesView!=='unavailable';
  $('#directory-pane').hidden=!visible||state.filesView!=='directory';
  $('#document-pane').hidden=!visible||state.filesView!=='document';
  $('#document-actions').hidden=!visible||state.filesView!=='document';
  $('.toolbar').hidden=visible&&state.filesView==='empty'&&!tabs.target(-1)&&!tabs.target(1);
  document.body.classList.toggle('document-open',visible&&state.filesView==='document');
  renderDocumentStats();
}

async function newTab(){
  tree.cancelEmptyCreate();
  const sequence=++state.sequence;
  stashDocument();await flushDraft();if(sequence!==state.sequence)return;
  const tab=tabs.newTab();displayEmpty({tab,record:false});
}
function displayEmpty(options){
  tabs.visit({kind:'empty'},options);
  state.document=null;state.dirty=false;state.editing=false;state.filesView='empty';
  showSection('files');renderTabs();tree.render();
}
async function showPage(page,options){
  if(page.kind==='timeline'||page.kind==='knowledge')return openKnowledgePage(page,options);
  if(page.kind==='file')return openFile(page.path,page.root,{...options,sessionPage:page,member:page.member});
  if(page.kind==='directory')return navigate(page.root,page.path,{...options,sessionPage:page});
  const sequence=++state.sequence;
  stashDocument();await flushDraft();if(sequence===state.sequence)displayEmpty(options);
}
async function selectTab(tab){const page=tabs.page(tab);if(page)return showPage(page,{tab,record:false});}
async function goHistory(step){const page=tabs.target(step);if(page)return showPage(page,{tab:tabs.activeTab,step});}
async function reopenTab(){stashDocument();await flushDraft();const previous=tabs.activeTab,id=tabs.reopenClosed();if(!id)return notice('No recently closed tabs.');tabs.activeTab=previous;return selectTab(id);}
async function cycleTabs(step){stashDocument();await flushDraft();const previous=tabs.activeTab,id=tabs.cycle(step);tabs.activeTab=previous;if(id)return selectTab(id);}
function pruneEditors(){for(const value of tabs.prune(value=>saver.running.has(value))){editors.get(value)?.destroy();editors.delete(value);}}

function toggleNavigation(force){
  const collapsed=typeof force==='boolean'?force:!document.body.classList.contains('navigation-collapsed');
  document.body.classList.toggle('navigation-collapsed',collapsed);$('#navigation').inert=collapsed;
  $('#navigation-toggle').setAttribute('aria-expanded',String(!collapsed));
  localStorage.setItem('navigation-collapsed',String(collapsed));
  resizeSidebar();
  watchTree();
}

let preferredSidebar=Number(localStorage.getItem('navigation-width'))||246;
let preferredSectionSidebar=Number(localStorage.getItem('section-navigation-width'))||184;
function resizeSidebar(value=state.section==='files'?preferredSidebar:preferredSectionSidebar,persist=false){
  if(persist){if(state.section==='files'){preferredSidebar=value;localStorage.setItem('navigation-width',String(value));}else{preferredSectionSidebar=value;localStorage.setItem('section-navigation-width',String(value));}}
  const details=document.body.classList.contains('details-open')?parseFloat(getComputedStyle(document.body).getPropertyValue('--details-width'))||280:0;
  const width=sidebarWidth(value,innerWidth,details),bounds=sidebarBounds(innerWidth,details),handle=$('#navigation-resize');
  document.body.style.setProperty('--navigation-width',document.body.classList.contains('navigation-collapsed')?'0px':`${width}px`);
  handle.setAttribute('aria-valuemin',String(bounds.min));handle.setAttribute('aria-valuemax',String(bounds.max));handle.setAttribute('aria-valuenow',String(Math.round(width)));
}

function stashDocument() {
  if(state.filesView==='knowledge'&&activeKnowledge?.snapshot){const page=tabs.page();if(page?.kind==='knowledge'||page?.kind==='timeline'){page.saved={...activeKnowledge.snapshot(),scroll:$('#knowledge-pane').scrollTop};if(page.kind==='knowledge')page.view=page.saved.mode;}}
  activeVisual?.flush?.();
  commitPropertyInput();
  if (!state.document) return;
  const editor = editors.get(state.document);
  Object.assign(state.document, { dirty: state.dirty, editing: state.editing, selection: editor ? editor.selection() : state.document.selection });
}

function renderTabs() {
  macWatch.syncTabs();
  const container = $('#document-tabs');
  const scrollLeft=container.scrollLeft;
  container.replaceChildren(...tabs.visible().map(({id,page,value,pinned}) => {
    const name=page.kind==='empty'?'New tab':page.kind==='timeline'?'Timeline':page.kind==='knowledge'?page.view==='graph'?'Connections':'Knowledge':page.kind==='directory'?page.path.split('/').pop()||rootLabel(page.root):value?.entry.name||page.member?.name||page.path.split('/').pop();
    const tab = node('div', 'document-tab'); tab.setAttribute('role', 'tab'); tab.setAttribute('aria-selected', String(state.section==='files'&&tabs.activeTab===id)); tab.dataset.tooltip = page.kind==='empty'?name:`${rootLabel(page.root)}/${page.path}`;
    const label = node('button', 'tab-label');if(page.kind!=='empty')label.append(icon(page.kind==='timeline'?'history':page.kind==='knowledge'?page.view==='graph'?'network':'library':page.kind==='directory'?'folder':fileIcon(value?.entry||{name})));label.append(node('span','',`${value?.dirty ? '• ' : ''}${name}`)); label.onclick = () => selectTab(id).catch(error=>notice(error.message));
    const close = node('button', 'icon'); close.dataset.tooltip = 'Close tab'; close.setAttribute('aria-label', `Close ${name}`); close.append(icon('x')); close.onclick = () => closeTab(id).catch(error => notice(error.message));
    if(pinned){tab.classList.add('pinned');const mark=node('span','tab-pin');mark.append(icon('pin'));tab.append(mark);}
    tab.draggable=true;tab.ondragstart=event=>{event.dataTransfer.setData('application/x-loom-tab',id);event.dataTransfer.effectAllowed='move';};tab.ondragover=event=>{if([...event.dataTransfer.types].includes('application/x-loom-tab')){event.preventDefault();event.dataTransfer.dropEffect='move';}};tab.ondrop=event=>{event.preventDefault();const source=event.dataTransfer.getData('application/x-loom-tab'),rect=tab.getBoundingClientRect(),order=[...tabs.slots.keys()],before=event.clientX>rect.left+rect.width/2?order[order.indexOf(id)+1]||null:id;if(source&&tabs.reorder(source,before))renderTabs();};
    tab.onauxclick=event=>{if(event.button===1){event.preventDefault();closeTab(id).catch(e=>notice(e.message));}};
    tab.oncontextmenu=event=>{event.preventDefault();contextMenu.show([{label:pinned?'Unpin tab':'Pin tab',icon:'pin',run:()=>{tabs.pin(id,!pinned);renderTabs();}},{label:'Close tab',icon:'x',run:()=>closeTab(id)},{label:'Close other unpinned tabs',icon:'copy-x',run:async()=>{for(const slot of tabs.visible())if(slot.id!==id&&!slot.pinned)await closeTab(slot.id);}},{label:'Close unpinned tabs',icon:'list-x',run:async()=>{for(const slot of tabs.visible())if(!slot.pinned)await closeTab(slot.id);}},{separator:true},{label:'Reopen closed tab',icon:'rotate-ccw',run:reopenTab}],{x:event.clientX,y:event.clientY});};
    tab.append(label, close); return tab;
  }));
  icons(container);
  container.scrollLeft=scrollLeft;tabStrip.render(tabs.activeTab);
  rememberSession();
}
function rememberSession(){
 if(restoringSession)return;
 const visible=tabs.page(),value=state.document;
 if(visible?.kind==='file'&&value&&tabs.get(visible.root,visible.path,visible.member,visible.box_id)===value){visible.selection=editors.get(value)?.selection()||value.selection;visible.sourceMode=value.sourceMode===true;}
 saveWorkspaceSession(localStorage,{version:1,tabs:[...tabs.slots].map(([id,slot])=>({id,...slot})),active:tabs.activeTab,activeBox:state.activeBox,section:state.section,sidebarKnowledge:state.sidebarKnowledge});
}

function indicators(annotation) {
  const group = node('span', 'file-indicators'); if (!annotation) return group;
  const availability = { local: ['hard-drive', annotation.owner==='mac'?'On this Mac':'Local replica'], offline: ['pin', 'Kept offline'], cached: ['download', 'Cached'], remote: ['cloud', 'On demand'] }[annotation.availability];
  if (availability) { const mark = node('span'); mark.dataset.tooltip = availability[1]; mark.setAttribute('role','img');mark.setAttribute('aria-label',availability[1]);mark.append(icon(availability[0])); group.append(mark); }
  const stages = [['index', 'scan-text', 'Search index'], ['embeddings', 'network', 'Embeddings'], ['ocr', 'text-search', 'OCR'], ['vision', 'scan-eye', 'Image description']];
  for (const [field, symbol, label] of stages) {
    const status = annotation[field]; if (!status || status === 'not_requested' || status === 'unknown') continue;
    const mark = node('span', /failed|blocked|stale/.test(status) ? 'warning' : ''); mark.dataset.tooltip = `${label}: ${status.replaceAll('_', ' ')}`;mark.setAttribute('role','img');mark.setAttribute('aria-label',mark.dataset.tooltip);mark.append(icon(symbol)); group.append(mark);
  }
  if (annotation.pending || annotation.held) { const mark = node('span', annotation.held ? 'warning' : ''); mark.dataset.tooltip = annotation.held ? 'Local sync requires attention' : 'Local changes pending source acceptance';mark.setAttribute('role','img');mark.setAttribute('aria-label',mark.dataset.tooltip);mark.append(icon(annotation.held ? 'circle-alert' : 'refresh-cw')); group.append(mark); }
  return group;
}

function annotate(root, entries, refresh = false) {
  if (root === 'local' || root==='application-data'||root.startsWith('appdata_')||!entries.length) return;
  const paths = entries.filter(entry => !entry.pending).slice(0, 100).map(entry => entry.relative_path), key = JSON.stringify([root, paths]);
  if (!paths.length) return;
  let request = annotationRequests.get(key);
  if (!request || refresh || Date.now() - request.at > 30000) { request = { promise: api.annotations({ root, paths }), at: Date.now() }; annotationRequests.set(key, request); while (annotationRequests.size > 128) annotationRequests.delete(annotationRequests.keys().next().value); }
  request.promise.then(result => {
    for (const entry of entries) entry.annotations = result.entries.find(value => value.path === entry.relative_path);
    if (state.root === root && state.entries.some(entry => paths.includes(entry.relative_path))) {
      for (const entry of state.entries) entry.annotations = result.entries.find(value => value.path === entry.relative_path) || entry.annotations;
      renderEntries(false);
    } else tree.render();
    if (state.document?.root === root) {
      const annotation = result.entries.find(value => value.path === state.document.path);
      if (annotation) { state.document.annotations = annotation; editControl(state.document); }
    }
  }).catch(() => { annotationRequests.delete(key); });
}

function notice(message) { $('#notice').textContent = message; $('#notice').hidden = false; clearTimeout(noticeTimer); noticeTimer = setTimeout(() => { $('#notice').hidden = true; }, 10000); }
function connection(connected, text) {
  const reconnected = connected && !state.mainConnected;
  state.mainConnected=connected;
  if(reconnected && state.section==='tasks')void work.refresh(false,true);
  if(reconnected && state.section==='activity')void sections.refreshDashboard(true);
  $('#connection-dot').classList.toggle('offline', !connected);
  const label = text || (connected ? 'Main connected' : 'Main offline');
  $('#connection-button').dataset.tooltip = `Workspace status · ${label}`;
  $('#connection-button').setAttribute('aria-label',`Workspace status · ${label}`);
  $('#main-connection-state').textContent=label;
  if (!connected&&!text) sections.dashboardConnectionLost();
}
function latency(text) { state.lastActivity=text;$('#connection-button').dataset.tooltip=`${$('#connection-button').getAttribute('aria-label')} · ${text}`; }
function renderDocumentStats(){
  const value=state.document,visible=state.section==='files'&&state.filesView==='document'&&Boolean(value);$('#document-status').hidden=!visible;if(!visible)return;
  const text=value.kind==='text'&&typeof value.text==='string',markdown=text&&isMarkdown(value.path),metrics=text?documentMetrics(value.text,{links:false}):null;
  $('#status-links').hidden=!markdown;$('#status-properties').hidden=!markdown;
  $('#status-backlinks').hidden=!markdown;$('#status-backlinks').textContent=value.graph?`${value.graph.backlinks.length}${value.graph.truncated?'+':''} ${value.graph.origin==='main'?'known':'cached/local'} backlinks`:'Backlinks';$('#status-backlinks').dataset.tooltip=value.graph?.qualification||'Load known backlinks';
  $('#status-properties').textContent=`${metrics?.properties||0} properties`;$('#status-properties').dataset.tooltip=metrics?.propertyError||'Edit YAML properties';
  $('#status-words').hidden=!text;$('#status-characters').hidden=!text;
  $('#status-words').textContent=text?`${metrics.words.toLocaleString()} words`:'';$('#status-characters').textContent=text?`${metrics.characters.toLocaleString()} characters`:'';
  $('#latency').textContent=value.openTiming||'';$('#latency').dataset.tooltip='File retrieval and first editor frame; not indexing or source-acceptance latency';
}
function renderRoots() {
  renderBoxScope();
  tree.render();
  $('#explorer-global').setAttribute('aria-selected',String(!state.sidebarKnowledge&&explorerFocus.mode==='explorer'));
  $('#explorer-focus').setAttribute('aria-selected',String(!state.sidebarKnowledge&&explorerFocus.mode==='focus'));
  $('#explorer-knowledge').setAttribute('aria-selected',String(Boolean(state.sidebarKnowledge)));
  const scope=$('#explorer-scope');scope.hidden=explorerFocus.mode!=='focus';scope.textContent=explorerFocus.scope?.path.split('/').pop()||rootLabel(explorerFocus.scope?.root);scope.dataset.tooltip=explorerFocus.scope?`${rootLabel(explorerFocus.scope.root)}/${explorerFocus.scope.path} · choose focus`:'';
}
async function focusFolder(root,path){
  state.sidebarKnowledge=false;tree.cancelEmptyCreate();showSection('files');
  const scroll=explorerFocus.switch('focus',tree.model,$('#file-tree'),{root,path});
  state.creationTarget={root,path};
  await tree.load(root,path);renderRoots();$('#file-tree').scrollTop=scroll;toggleNavigation(false);
}
async function changeExplorer(mode){
  state.sidebarKnowledge=false;showSection('files');
  if(mode==='focus'&&!explorerFocus.scope)return focusFolder(state.creationTarget?.root||state.root,state.creationTarget?.path??state.path);
  tree.cancelEmptyCreate();const scroll=explorerFocus.switch(mode,tree.model,$('#file-tree'));renderRoots();
  if(mode==='focus'){state.creationTarget=explorerFocus.scope;await tree.load(explorerFocus.scope.root,explorerFocus.scope.path);}
  $('#file-tree').scrollTop=scroll;
}
async function revealInTree(root,relative){
  state.sidebarKnowledge=false;showSection('files');
  const scope=explorerFocus.mode==='focus'&&explorerFocus.scope;
  if(scope&&(scope.root!==root||relative!==scope.path&&!relative.startsWith(scope.path+'/')))await changeExplorer('explorer');
  renderRoots();toggleNavigation(false);const parent=relative.split('/').slice(0,-1).join('/');await tree.reveal(root,parent);tree.render();
  const row=[...$('#file-tree').querySelectorAll('[role=treeitem]')].find(row=>row.dataset.root===root&&row.dataset.path===relative);row?.scrollIntoView({block:'nearest'});if(row)tree.focus(row);
}
async function chooseFocus(){
  const choices=explorerFocus.recent.map(s=>({value:JSON.stringify(s),label:`${rootLabel(s.root)}/${s.path}`}));
  if(!choices.length)return focusFolder(state.root,state.path);
  const choice=await form('Focused folder',[{name:'scope',label:'Folder',options:choices}],{submit:'Focus'});if(choice){const scope=JSON.parse(choice.scope);await focusFolder(scope.root,scope.path);}
}
function breadcrumbs() {
  const parts = state.path.split('/').filter(Boolean);
  const root = node('button', '', rootLabel(state.root)); root.onclick = () => navigate(state.root, '');
  const children = [root];
  parts.forEach((part, index) => { const button = node('button', '', part); button.dataset.tooltip = part; button.onclick = () => navigate(state.root, parts.slice(0, index + 1).join('/')); children.push(icon('chevron-right'), button); });
  if(state.document){children.push(icon('chevron-right'),node('span','breadcrumb-current',state.document.entry.name));children.at(-1).dataset.tooltip=state.document.path;const scope=explorerFocus.mode==='focus'&&explorerFocus.scope;if(scope&&(scope.root!==state.document.root||state.document.path!==scope.path&&!state.document.path.startsWith(scope.path+'/'))){const reveal=node('button','outside-focus');reveal.setAttribute('aria-label','Outside focused folder · reveal in tree');reveal.dataset.tooltip='Outside focused folder · reveal in tree';reveal.append(icon('locate-fixed'));reveal.onclick=()=>revealInTree(state.document.root,state.document.path).catch(e=>notice(e.message));children.push(reveal);}}
  $('#breadcrumbs').replaceChildren(...(state.filesView==='empty'?[]:children));
  $('#up').disabled = !state.path;
  $('#back').disabled = !tabs.target(-1);$('#forward').disabled=!tabs.target(1);
  icons();
}

function renderKnowledge(){
 const page=state.knowledgePage;if(!page)return;
 const Owner=page.kind==='timeline'?TimelineView:KnowledgeView;
 const choices=new Map(),add=(root,path)=>{const value=JSON.stringify({root,path});choices.set(value,{value,label:(root==='box'?'Main Box':root==='mac'?'Mac Box':rootLabel(root))+(path?' / '+path:'')});};
 for(const root of state.roots.filter(r=>!r.hidden&&r.available&&r.ref!=='local')){add(root.ref,'');for(const entry of tree.model.branches.get(tree.model.key(root.ref,''))?.page?.entries||[])if(entry.kind==='directory')add(root.ref,entry.relative_path);}
 if(explorerFocus.scope)add(explorerFocus.scope.root,explorerFocus.scope.path);add(page.root,page.path);
 const scope={root:page.root,path:page.path,...page.kind==='timeline'?{box_id:page.box_id}:{}};
 const boundIntent=(root,intent)=>root===page.root&&page.box_id?{...intent,sessionPage:{box_id:page.box_id}}:intent;
 activeKnowledge=new Owner({api,scope,scopeChoices:[...choices.values()],changeScope:scope=>openKnowledge(activeKnowledge.mode,scope,null,undefined,activeKnowledge.snapshot()).catch(e=>notice(e.message)),changed:markKnowledgeNavigation,mode:page.view,restore:page.saved,center:page.center,
   open:(path,root,intent)=>openFile(path,root,boundIntent(root,intent)),folder:(root,path,intent)=>navigate(root,path,boundIntent(root,intent)),
   icon:renderedIcon,notice,preview:item=>previewLink({root:item.root,path:item.path},{maxChars:6000}),recents:state.recents});
 $('#knowledge-pane').replaceChildren(activeKnowledge.dom);const current=activeKnowledge;current.ready?.then(()=>{if(activeKnowledge===current)$('#knowledge-pane').scrollTop=page.saved?.scroll||0;});
}
async function openKnowledge(view='categories',scope=explorerFocus.mode==='focus'?explorerFocus.scope:{root:state.root==='local'?'box':state.root,path:''},center,options,saved){
 return openKnowledgePage({kind:'knowledge',root:scope.root,path:scope.path||'',view,center,saved},options);
}
async function openTimeline(scope=explorerFocus.mode==='focus'?explorerFocus.scope:{root:state.root==='local'?'box':state.root,path:state.document?.path||state.path},options,saved){
 return openKnowledgePage({kind:'timeline',root:scope.root,path:scope.path||'',saved},options);
}
async function openKnowledgePage(page,options){
 const sequence=++state.sequence;
 stashDocument();await flushDraft();if(sequence!==state.sequence)return;
 if(!options&&tabs.page()?.kind==='file'){
   filesReturnTab=tabs.activeTab;
   const open=tabs.visible().find(slot=>slot.page.kind===page.kind);
   options={tab:open?.id||tabs.newTab({reuseEmpty:false})};
 }
 activeKnowledge?.destroy();activeKnowledge=null;
 try{page=bindFilePage(page);}
 catch(error){tabs.visit(page,options);showUnavailable(page,error,()=>openKnowledgePage(page,{record:false}));return;}
 tabs.visit(page,options);state.knowledgePage=page;state.root=page.root;state.path=page.path;state.document=null;state.dirty=false;state.filesView='knowledge';showSection('files');renderTabs();renderRoots();
}
function knowledgeNavigation(){
 const nav=$('#knowledge-navigation');nav.replaceChildren();
 for(const [label,symbol,category]of [['Overview','library',''],['All known files','files','all'],['Subjects','tags','subjects'],['People','users','people'],['Reading','book-open','reading'],['Concepts','lightbulb','concepts'],['History','history','history'],['Saved Bases','table-properties','bases']]){const b=node('button','knowledge-nav-item');b.dataset.category=category;b.append(renderedIcon(symbol),node('span','',label));b.onclick=()=>Promise.resolve().then(async()=>{if(state.knowledgePage?.kind!=='knowledge'||!activeKnowledge)await openKnowledge();const view=activeKnowledge;await view.ready;if(activeKnowledge!==view||!view.result)return;view.filters={history:true,content:category==='all'?'all':'notes',category:category==='all'?'':category};view.mode=category?'table':'categories';view.page=0;view.render();}).catch(e=>notice(e.message));nav.append(b);}if(activeKnowledge?.snapshot&&state.knowledgePage?.kind==='knowledge')markKnowledgeNavigation(activeKnowledge.snapshot());
}
function markKnowledgeNavigation(view){const page=tabs.page();if(page?.kind==='knowledge'){page.view=view.mode;page.center=view.center;page.saved={...view,scroll:$('#knowledge-pane').scrollTop};state.knowledgePage=page;rememberSession();}const category=view.filters.category||(view.mode==='categories'?'':view.mode==='table'?'all':null);for(const b of $('#knowledge-navigation').children)if(b.dataset.category===category)b.setAttribute('aria-current','page');else b.removeAttribute('aria-current');}

function renderEntries(remember = true) {
  const status=$('#directory-status');
  status.hidden=!state.page?.offline&&!state.folderIssue;
  status.textContent=state.folderIssue?`${state.folderIssue.title}. Showing the saved folder view. Use Refresh to retry.`:
    state.page?.offline?'Showing the saved folder view. Reconnect for current files.':'';
  const sorted = [...state.entries].sort((a, b) => (b.kind === 'directory') - (a.kind === 'directory') || a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' }));
  state.entries = sorted;
  const visible=visibleExplorerEntries(sorted,state.explorerVisibility);
  $('#entries').replaceChildren(...visible.map((entry, index) => {
    const row = node('button', 'file-row'); row.setAttribute('role', 'option'); row.setAttribute('aria-selected', String(index === state.selected)); row.dataset.path = entry.relative_path;
    const name = node('span', 'file-name'); name.append(icon(fileIcon(entry)), node('span', '', entry.name), indicators(entry.annotations));
    row.append(name, node('span', 'file-date', entry.modified_at ? new Date(entry.modified_at).toLocaleDateString(undefined, { day: '2-digit', month: 'short', year: 'numeric' }) : ''), node('span', 'file-size', entry.kind === 'directory' ? '' : formatBytes(entry.size)));
    row.dataset.tooltip = entry.relative_path;
    row.oncontextmenu = event => { event.preventDefault();showFileMenu(state.root,entry,event).catch(error=>notice(error.message)); };
    bindNavigation(row,intent => {
      if(state.selected!==index)state.entrySelectionRevision++;
      state.selected=index;
      $('#entries').querySelectorAll('[role=option]').forEach((value,i)=>value.setAttribute('aria-selected',String(i===index)));
      if(entry.kind!=='directory')openFile(entry.relative_path,state.root,{member:entry.member,...intent});
    });
    row.ondblclick = () => { if (entry.kind === 'directory') navigate(entry.root_ref||state.root, entry.relative_path);else if(!entry.member&&state.roots.find(r=>r.ref===state.root)?.format==='zotero-webdav'&&/\.zip$/i.test(entry.name))navigate(state.root,entry.relative_path); };
    row.onkeydown = event => { if (event.key === 'Enter') { event.preventDefault(); entry.kind === 'directory' ? navigate(entry.root_ref||state.root, entry.relative_path) : openFile(entry.relative_path,state.root,{member:entry.member}); } };
    return row;
  }));
  if (!visible.length) $('#entries').append(node('p', 'empty', state.loading ? 'Loading' : state.page?.has_more ? 'More entries available' : sorted.length ? 'No visible files' : 'Empty folder'));
  if (remember && state.page && !state.searchingResults) tree.model.remember(state.root, state.path, { ...state.page, entries: sorted });
  tree.render();
  $('#load-more').hidden = !state.page?.has_more;
  icons();
}

function renderExplorerVisibility(){
  const button=$('#hide-readme-agents');
  const mode=explorerVisibilityMode(state.explorerVisibility),next=nextExplorerVisibility(mode.id);
  button.dataset.filterActive=String(mode.id!=='off');button.dataset.visibilityMode=mode.id;
  button.dataset.tooltip=`File filter: ${mode.name}\nNext: ${next.name}`;
  button.setAttribute('aria-label',`File filter: ${mode.name}. Next: ${next.name}`);
  button.replaceChildren(icon(mode.icon));icons(button);
}
function setExplorerVisibility(mode){
  state.explorerVisibility=explorerVisibilityMode(mode).id;
  try{saveExplorerVisibility(localStorage,state.explorerVisibility);}catch{notice('Visibility changed for this session. The preference could not be saved.');}
  state.selected=-1;
  tree.setVisibilityMode(state.explorerVisibility);
  renderExplorerVisibility();
  renderEntries(false);
}
function toggleExplorerVisibility(){setExplorerVisibility(nextExplorerVisibility(state.explorerVisibility).id);}
renderExplorerVisibility();

function acceptedRemoval(root,relative){
  const inside=value=>value===relative||value.startsWith(`${relative}/`);
  tree.model.remove(root,relative);
  for(const value of tabs.items.values())if(value.root===root&&value.box_id===currentBoxID(root)&&inside(value.path)){
    value.deleted=true;value.editable=false;editors.get(value)?.configure(value.path,false,Boolean(value.sourceMode));
    if(value===state.document){$('#edit').disabled=true;$('#save').disabled=true;$('#availability').textContent='Removed on Main · local recovery retained';}
  }
  state.recents=state.recents.filter(entry=>entry.root!==root||!inside(entry.path));
  localStorage.setItem('recent-files',JSON.stringify(state.recents));
  if(state.root===root&&tabs.page()?.box_id===currentBoxID(root)){
    state.entries=state.entries.filter(entry=>!inside(entry.relative_path));
    if(state.page)state.page={...state.page,entries:state.entries};
    renderEntries(false);
    if(state.filesView==='directory'){
      const parent=relative.split('/').slice(0,-1).join('/');
      const page=tabs.page();
      if(inside(state.path)){
        state.sequence++;state.loading=false;
        showUnavailable(page,{code:'files.not_found',message:'The folder was removed.'},()=>navigate(root,page.path,{refresh:true,sessionPage:page}));
      }else if(state.path===parent)navigate(root,state.path,{refresh:true,sessionPage:page}).catch(error=>notice(error.message));
    }
  }else tree.render();
}

async function flushDraft() {
  commitPropertyInput();
  clearTimeout(draftTimer);
  if (!state.document || !state.dirty) return;
  const document = state.document;
  document.dirty = state.dirty; document.editing = state.editing;
  await persistDraft(document);
}
async function persistDraft(value) { await api.draft({ root: value.root, path: value.path, text: value.text, base: value.base, binding_id: value.binding_id }); }
window.flushDraft = flushDraft;
window.flushWorkspace = async () => {
  stashDocument(); const documents = [...tabs.items.values()];
  clearTimeout(draftTimer);
  await saver.preserve(documents);
  rememberSession();
};
window.beginRecovery=async()=>{document.body.inert=true;try{await window.flushWorkspace();}catch(error){document.body.inert=false;throw error;}};
window.endRecovery=()=>{document.body.inert=false;};

function fileRoot(root){return state.roots.find(value=>value.ref===root);}
function currentBoxID(root){return isBoxRef(root)?fileRoot(root)?.box_id:undefined;}
function currentBoxBinding(root){
  const descriptor=fileRoot(root);
  return descriptor?JSON.stringify([descriptor.box_id,descriptor.box_key,descriptor.available!==false]):null;
}
function bindFilePage(page) {
  const descriptor=fileRoot(page.root);
  verifyFileBox(page.root,page.box_id,descriptor);
  return isBoxRef(page.root)&&descriptor.box_id ? {...page,box_id:descriptor.box_id} : page;
}
async function readFileView(action,input) {
  const result=await api[action](input,true);
  if(!result.ok)throw Object.assign(new Error(result.error),{code:result.code});
  return result.data;
}

async function navigate(root, relative, { tab=tabs.activeTab,step=0,record=true,refresh = false,newTab=false,background=false,sessionPage,keepBox=false } = {}) {
  const sequence=background?state.sequence:++state.sequence;
  let opening=false,visited=false;
  let page={...sessionPage,kind:'directory',root,path:relative};
  try {
    if(background){page=bindFilePage(page);tab=tabs.newTab({activate:false,reuseEmpty:false});tabs.visit(page,{tab,activate:false});renderTabs();return;}
    if (state.section !== 'files') showSection('files');
    stashDocument();
    await flushDraft();
    if(sequence!==state.sequence)return;
    opening=true;
    if(newTab)tab=tabs.newTab({reuseEmpty:false});
    page=bindFilePage(page);
    if(isBoxRef(root)&&!keepBox)selectBox(root);
    const changed = state.filesView!=='directory'||state.root!==root||state.path!==relative||tabs.page()?.box_id!==page.box_id;
    tabs.visit(page,{tab,step,record:record&&!refresh});visited=true;
    state.root = root; state.path = relative; state.creationTarget={root,path:relative};state.document = null; state.filesView='directory';state.dirty = false; state.editing = false; state.selected = -1;
    state.folderIssue=null;
    state.searchingResults = false;
    renderTabs();
    state.loading = true;
    if (changed) { state.entries = []; state.page = null; renderEntries(); }
    renderFilesView();
    renderRoots(); breadcrumbs();
    const started = performance.now();
    if (!refresh) {
      const cached = await readFileView('list',{ root, path: relative, box_id:page.box_id, showRaw:rawApplicationRoots.has(root), cached: true, cacheOnly: true }).catch(() => null);
      if (sequence !== state.sequence) return;
      bindFilePage(page);
      if (cached) { state.entries = cached.entries; state.page = cached; renderEntries(); latency(`${root === 'local' ? 'Local' : cached.cached ? 'Directory cache' : 'Main'} · ${Math.round(performance.now() - started)} ms`); }
    }
    const listing = await readFileView('list',{ root, path: relative, box_id:page.box_id, showRaw:rawApplicationRoots.has(root) });
    if (sequence !== state.sequence) return;
    bindFilePage(page);
    state.entries = listing.entries; state.page = listing; state.loading = false; renderEntries();
    annotate(root, state.entries, refresh);
    latency(`${listing.offline?'Offline inventory':root === 'local' ? 'Local' : 'Main'} · ${listing.ms} ms request · ${state.entries.length}${listing.has_more ? '+' : ''} entries`);
    requestAnimationFrame(() => {if(sequence===state.sequence)void tree.reveal(root,relative).catch(()=>{});});
    await renderDetails();
  } catch (error) {
    if(background){notice(error.message);return;}
    if(sequence!==state.sequence)return;
    state.loading=false;
    if(opening){
      if(visited&&state.page&&error.code!==boxReadError){state.folderIssue=fileReadIssue(error,'directory');renderEntries(false);}
      else{
        if(!visited)tabs.visit(page,{tab,step,record});
        showUnavailable(page,error,()=>navigate(root,relative,{record:false,refresh:true,sessionPage:page}));
      }
    }else notice(error.message);
  }
}

const deferredPDFDestinations=new WeakMap();
async function openFile(relative, root = state.root, { tab=tabs.activeTab,step=0,record=true,refresh = false, edit = false,sessionPage,member,newTab=false,background=false,heading,keepBox=false,boxId,pdfCitation,inboxRevision } = {}) {
  const sequence=background?state.sequence:++state.sequence;
  let opening=false;
  let page={...sessionPage,kind:'file',root,path:relative,...member?{member}:{},...boxId?{box_id:boxId}:{}};
  const citation=pdfCitation||deferredPDFDestinations.get(sessionPage);
  try {
    if(!newTab&&!background&&!step&&record&&!refresh&&tabs.slots.get(tab)?.pinned&&tabs.page(tab)?.kind==='file'&&(tabs.page(tab).root!==root||tabs.page(tab).path!==relative))newTab=true;
    if((newTab||background)&&tabs.slots.size>=tabs.limit)throw Error('Close a tab before opening another.');
    if (state.section !== 'files'&&!background) showSection('files');
    stashDocument();
    await flushDraft();
    if(!background&&sequence!==state.sequence)return;
    if(!background)state.loading=false;
    opening=true;
    page=bindFilePage(page);
    if(background&&citation){
      const target=tabs.newTab({activate:false,reuseEmpty:false});
      tabs.visit(page,{tab:target,activate:false});
      deferredPDFDestinations.set(tabs.page(target),citation);
      renderTabs();return;
    }
    const started = performance.now();
    const prior=tabs.get(root,relative,member,page.box_id),retained=refresh||citation||inboxRevision?null:prior;
    const macRequest = refresh && prior?.root === 'mac' ? macWatch.begin(prior) : null;
    let result = retained || await readFileView('open',{ root, path: relative, box_id:page.box_id, refresh,member,pdfCitation:citation,inboxRevision });
    if (!background&&sequence !== state.sequence) return;
    bindFilePage(page);
    if(!background&&isBoxRef(root)&&!keepBox)selectBox(root);
    const acceptRefresh = !macRequest || macWatch.isLatest(prior, macRequest) && !prior.dirty;
    if (refresh && prior) {
      if (prior.dirty) notice('Your current draft is preserved. Save or resolve it before replacing its content.');
      else if (acceptRefresh) {
        const sourceMode = prior.sourceMode;
        Object.assign(prior, result, { sourceMode });
        if (macRequest) prior.macSourceChanged = false;
      }
      result = prior;
    }
    if(page.box_id)result.box_id=page.box_id;
    result.readIssue=null;
    if(background){
      if(result.draft&&result.draft.text!==result.text){result.text=result.draft.text;result.base=result.draft.base;result.dirty=true;}
      tabs.open(result,{newTab:true,background:true});if(heading)tabs.page([...tabs.slots.keys()].at(-1)).heading=heading;renderTabs();return result;
    }
    if(newTab)tab=tabs.newTab({reuseEmpty:false});
    const parent = relative.split('/').slice(0, -1).join('/');
    if (state.root !== root || state.path !== parent || tabs.page()?.box_id!==page.box_id) {
      state.root = root; state.path = parent; state.entries=[];state.page=null;renderRoots();breadcrumbs();
      tree.model.load(root, parent).then(listing => {
        if (sequence === state.sequence && currentBoxID(root)===page.box_id) { state.entries = listing.entries; state.page = listing; renderEntries(); }
      }).catch(() => {});
    }
    if(!retained&&sessionPage){result.selection=sessionPage.selection;result.sourceMode=sessionPage.sourceMode===true;}
    tabs.open(result,{tab,step,record:record&&!refresh}); state.document = result;state.filesView='document';state.creationTarget={root,path:parent}; state.dirty = Boolean(result.dirty); state.editing = Boolean(result.editable && (!visualFile(result) || result.editing || result.sourceMode||edit));
    if (!retained && acceptRefresh && result.draft && result.draft.text !== result.text) {
      result.text = result.draft.text; result.base = result.draft.base; state.dirty = true;
      result.dirty = true;
      notice('Recovered your local draft. Saving checks the current file on disk.');
    }
    state.recents = [{ root, path: relative,...member?{member}:{} }, ...state.recents.filter(value => value.root !== root || value.path !== relative||value.member?.id!==member?.id)].slice(0, 30);
    localStorage.setItem('recent-files', JSON.stringify(state.recents));
    renderFilesView();
    const pdfPage=citation&&result.kind==='pdf'&&result.citedPDFPage===citation.page?citation.page:undefined;
    renderDocument(pdfPage);
    if(citation){
      deferredPDFDestinations.delete(sessionPage);
      if(pdfPage===undefined)notice('Search page unavailable. Opened the file.');
    }else{
      const destination=heading||sessionPage?.heading;if(destination){applyDestination(result,destination);delete tabs.page().heading;}
    }
    renderTabs();
    pruneEditors();
    if(isMarkdown(result.path))refreshGraph(result);
    requestAnimationFrame(() => {
      if(state.document!==result)return;
      result.openTiming=`${retained&&!refresh?0:result.ms} ms open · ${Math.round(performance.now()-started)} ms view`;renderDocumentStats();
      latency(`${result.origin === 'local' ? 'Local' : result.origin === 'cached' ? 'Cache' : 'Main'} · ${result.ms} ms open · ${Math.round(performance.now() - started)} ms to view${result.offline ? ' · offline copy' : ''}`);
      tree.reveal(root, parent).then(()=>{if(state.document===result)$('#file-tree [aria-selected=true]')?.scrollIntoView({block:'nearest'});});
    });
    await renderDetails();return result;
  } catch (error) {
    if(background){notice(error.message);return;}
    if(sequence!==state.sequence)return;
    if(!opening){notice(error.message);return;}
    if(refresh&&error.code!==boxReadError&&state.document?.root===root&&state.document.path===relative&&state.document.box_id===page.box_id){
      state.document.readIssue=fileReadIssue(error);renderAvailability(state.document);return;
    }
    tabs.visit(page,{tab,step,record});showUnavailable(page,error,()=>openFile(relative,root,{record:false,refresh:true,sessionPage:page,member}));
  }
}
function showUnavailable(page,error,retry){
  const parent=page.path.split('/').slice(0,-1).join('/'),issue=fileReadIssue(error,page.kind);
  const boxLabel=page.box_id&&page.box_id!==currentBoxID(page.root)?page.box_id:rootLabel(page.root);
  state.root=page.root;state.path=parent;state.document=null;state.dirty=false;state.editing=false;state.filesView='unavailable';
  state.entries=[];state.page=null;state.creationTarget=null;
  $('#unavailable-title').textContent=issue.title;
  $('#unavailable-reason').textContent=`${boxLabel}${page.path?' / '+page.path:''}. ${issue.detail}`;
  $('#unavailable-retry').onclick=retry;
  $('#unavailable-folder').onclick=()=>navigate(page.root,parent,{sessionPage:{box_id:page.box_id}});
  showSection('files');renderTabs();
}

function renderAvailability(value) {
  if(value.readIssue){$('#availability').textContent=`${value.readIssue.title} · ${value.dirty?'Local draft preserved':'Showing the open version'}`;$('#availability').dataset.tooltip=value.readIssue.detail;return;}
  if(value.dirty&&!value.deleted&&!value.mainMovedTo){$('#availability').textContent='Local draft';$('#availability').dataset.tooltip=value.writeQualification||'';return;}
  if(value.recoveredCopy){$('#availability').textContent='Recovered working copy saved on Main';$('#availability').dataset.tooltip=value.recoveredCopy.path+' · archived original and local history preserved';return;}
  $('#availability').textContent = value.root==='mac'?(value.deleted?'Removed on Mac · recovery retained':value.macSourceChanged?'Mac file changed · draft preserved':'On this Mac'):value.mainMovedTo ? 'Main moved · preview preserved' : value.deleted ? 'Removed on Main · recovery retained' : value.binding_id ? value.localRecoveryNeeded ? 'Main accepted · local recovery needed' : value.held ? 'Local · needs attention' : value.pendingTarget ? `Move pending · ${value.pendingTarget}` : value.pending ? 'Local · awaiting Main' : 'Local · Main accepted'
    : value.mode === 'local' ? 'Local recovery' : value.offline ? 'Offline copy' : value.mode === 'cached' ? 'Cached' : 'On demand';
  $('#availability').dataset.tooltip=value.writeQualification||'';
}

async function linkedTarget(value, reference) {
  let target=await api.resolveReference({root:value.root,from:value.path,reference,navigate:true});
  if(target.choices){
    const choice=await form('Choose linked file',[{name:'path',label:'File',options:target.choices.map(c=>({value:JSON.stringify([c.root||value.root,c.path]),label:`${rootLabel(c.root||value.root)} / ${c.path}`}))}],{submit:'Open'});
    if(!choice)return null;const [root,path]=JSON.parse(choice.path);target={root,path,heading:target.heading};
  }
  return target;
}
async function followLink(value, reference, intent={}) {
  try {
    const target=await linkedTarget(value,reference);if(!target)return;
    if(target.external)return api.external(target.external);
    if(target.kind==='directory')return navigate(target.root,target.path,intent);
    if(intent.newTab||target.path!==state.document?.path||target.root!==state.document?.root)await openFile(target.path,target.root,{...intent,heading:target.heading});
    else if(target.heading)applyDestination(state.document,target.heading);
  }catch(error){notice(error.message);}
}
function applyDestination(value,heading){const page=value.kind==='pdf'&&/^page=(\d+)/i.exec(heading);if(page)activeVisual?.go?.(Number(page[1]));else if(!editors.get(value)?.heading(heading))scrollHeading($('#document-content'),heading);}

async function refreshGraph(value){
  try{const graph=await api.noteGraph({root:value.root,path:value.path});value.graph=graph;if(state.document===value){renderDocumentStats();refreshNoteContext();}return graph;}
  catch(error){value.graphError=error.message;if(state.document===value)$('#status-backlinks').dataset.tooltip=`Backlinks unavailable: ${error.message}`;return null;}
}
async function openTag(value,tag){
  state.tagResults=[];state.tagMessage=`#${tag}`;palette('tag');const sequence=paletteSearchSequence;
  try{const result=await api.noteGraph({root:value.root,path:value.path,action:'tag',tag});if(sequence!==paletteSearchSequence||!$('#palette').open)return;
    state.tagResults=result.items.map(item=>command(item.name,'hash',intent=>openFile(item.path,item.root,intent),item.path));state.tagMessage=`#${tag} · ${result.origin} · ${result.coverage}`;renderPalette();
  }catch(error){if(sequence===paletteSearchSequence){state.tagMessage=error.message;renderPalette();}}
}
async function showRelations(backlinks=false){
  const value=state.document;if(!value)return;const graph=await refreshGraph(value);if(state.document!==value)return;
  if(!graph)return notice(value.graphError||'Link metadata unavailable.');
  state.linkResults=backlinks?graph.backlinks.map(item=>command(item.name||item.path.split('/').pop(),'corner-up-left',intent=>openFile(item.path,item.root,intent),`${item.kind==='local_pending'?'Local pending · ':''}${item.path}`))
    :graph.forward.map(item=>command(item.target,'link',intent=>followLink(value,item.target,intent)));
  state.linkMessage=`${graph.origin} · ${graph.qualification}${graph.truncated?' · bounded result, more links may exist':''}${graph.warnings?.length?' · '+graph.warnings.join('; '):''}`;palette('links');
}

function editControl(value) {
  const button = $('#edit'); button.hidden = !isMarkdown(value.path)&&!visualFile(value);button.disabled=Boolean(value.deleted);
  button.dataset.tooltip = isMarkdown(value.path) ? value.sourceMode ? 'Live preview' : 'Markdown source' : state.editing ? 'View file' : value.editable?'Edit source':'View source';
  button.setAttribute('aria-label', button.dataset.tooltip); button.classList.toggle('active', isMarkdown(value.path) ? Boolean(value.sourceMode) : state.editing);
  button.replaceChildren(icon(isMarkdown(value.path) ? value.sourceMode ? 'text' : 'code-2' : 'pencil'));
  icons(button);
}

function renderDocument(pdfPage) {
  editorPreviews.cancel();
  const value = state.document;
  if (!value) return;
  breadcrumbs();
  $('#document-name').textContent = value.entry.name;
  $('#document-dirty').hidden = !state.dirty;
  renderAvailability(value);
  editControl(value); $('#save').hidden = !value.editable;
  $('#pin').hidden = value.local_path !== undefined || value.root === 'local'||value.root.startsWith('appdata_'); $('#pin').classList.toggle('active', value.pinned);
  $('#pin').disabled = value.entry.size > 256 * 1024 ** 2;
  const content = $('#document-content');
  activeVisual?.destroy?.();activeVisual=null;
  const changed=text=>{value.text=text;value.dirty=true;if(state.document===value){state.dirty=true;$('#document-dirty').hidden=false;renderAvailability(value);renderDocumentStats();}saver.schedule(value);persistDraft(value).catch(e=>notice(e.message));};
  const showEditor = () => {
    let editor = editors.get(value);
    if (!editor) {
      editor = new LiveEditor({ text: value.text, path: value.path, editable: value.editable, sourceMode: Boolean(value.sourceMode), selection: value.selection,
        onChange: text => {
          value.text = text; value.dirty = true;
          if (state.document === value) { state.dirty = true; $('#document-dirty').hidden = false; renderAvailability(value); }
          clearTimeout(draftTimer); draftTimer = setTimeout(() => persistDraft(value).catch(error => notice(`Draft could not be preserved: ${error.message}`)), 350);
          saver.schedule(value);
          clearTimeout(statisticsTimer);statisticsTimer=setTimeout(()=>{renderDocumentStats();if(document.body.classList.contains('details-open'))refreshNoteContext();},250);
        }, onSave: () => saver.save(value), follow: (reference,intent) => followLink(value, reference,intent),
        asset:async reference=>{
          const asset=await api.attachmentPreview({root:value.root,path:value.path,binding:value.binding_id,reference});
          macWatch.trackAttachment(value,asset);
          return asset;
        },releaseAsset:lease=>{macWatch.releaseAttachment(value,lease);return api.releaseAttachment(lease).catch(()=>{});},
        attachmentLinked:async item=>{await persistDraft(value);return api.attachments({root:value.root,path:value.path,binding:value.binding_id,action:'linked',id:item.id,reference:item.reference});},
        attach:(action,payload)=>action==='drop'?api.attachDrop(payload,{root:value.root,path:value.path,binding:value.binding_id}):api.attachments({root:value.root,path:value.path,binding:value.binding_id,action}),
        existingAttachment:async entry=>{if(entry.root!==value.root||entry.directory||entry.kind==='directory'||!entry.path)throw Error('Choose a file from this Box. Cross-Box copies require an explicit copy action.');return `![[${attachmentLink(value.path,entry.path)}]]`;},
        external:url=>api.external(url),form,icon:renderedIcon,notice,rename:name=>renameTitle(value,name),theme:activeSyntaxTheme,suggest:query=>query.attachment?api.attachments({root:value.root,path:value.path,binding:value.binding_id,action:'complete',query:query.query}):api.noteGraph({root:value.root,path:value.path,action:'complete',...query}),openTag:tag=>openTag(value,tag),
      }); editors.set(value, editor);
    } else { editor.replaceText(value.text); editor.configure(value.path, value.editable, Boolean(value.sourceMode)); }
    if(isMarkdown(value.path)&&value.editable)api.attachments({root:value.root,path:value.path,binding:value.binding_id,action:'list'}).then(items=>editor.reconcileAttachments(items)).catch(()=>{});
    if (content.firstChild !== editor.dom) content.replaceChildren(editor.dom);
    editor.focus();
  };
  if (value.kind === 'text') {
    if (!visualFile(value) || state.editing) showEditor();
    else if (/\.(canvas|csv|tsv)$/i.test(value.path)) {
      try {let view=visualEditors.get(value);if(!view||view.path!==value.path||view.editable!==value.editable){const Owner=/\.canvas$/i.test(value.path)?CanvasEditor:CsvEditor;view=new Owner({text:value.text,path:value.path,editable:value.editable,onChange:changed,icon:renderedIcon,notice,follow:(reference,intent)=>followLink(value,reference,intent),pickFile:()=>pickCanvasFile(value),form,suggest:query=>api.noteGraph({root:value.root,path:value.path,action:'complete',...query}),openTag:tag=>openTag(value,tag)});view.path=value.path;visualEditors.set(value,view);}else view.replaceText(value.text);activeVisual=view;content.replaceChildren(view.dom);view.mount?.();}
      catch(error){notice(error.message);state.editing=true;showEditor();editControl(value);}
    } else content.replaceChildren(interactiveBase({query:options=>api.baseQuery({root:value.root,path:value.path,text:value.text,...options}),open:openFile,active:()=>state.document===value&&!state.editing,configure:value.editable?async(viewIndex,changes)=>{const text=await api.baseDefinition({root:value.root,path:value.path,text:value.text,viewIndex,changes});changed(text);}:null}));
  } else if (value.kind === 'pdf') {
    const view=new PdfViewer({url:value.url,size:value.entry.size,name:value.entry.name,icon:renderedIcon,notice,form,
      external:url=>api.external(url),page:value.pdfPage||1,searchPage:pdfPage,onPage:page=>{value.pdfPage=page;},
      onReady:ms=>{if(state.document===value&&activeVisual===view){value.openTiming=`${value.ms} ms open · ${Math.round(ms)} ms PDF`;renderDocumentStats();}},
      download:()=>api.downloadFile({root:value.root,path:value.path,member:value.member}).then(result=>{if(!result.cancelled)notice('PDF copy saved. Original unchanged.');}),
      copyPage:value.member?null:page=>api.copyPath({root:value.root,path:value.path,page}).then(()=>notice('PDF page link copied.'))});
    activeVisual=view;content.replaceChildren(view.dom);view.mount();
  } else if (/\.docx$/i.test(value.entry.name)) {
    const view=new DocumentPreview({url:value.url,name:value.entry.name,load:url=>api.documentPreview({url}),icon:renderedIcon,notice,external:url=>api.external(url),download:()=>api.downloadFile({root:value.root,path:value.path,member:value.member}),onReady:ms=>{if(state.document===value){value.openTiming=`${value.ms} ms open · ${Math.round(ms)} ms preview`;renderDocumentStats();}}});activeVisual=view;content.replaceChildren(view.dom);void view.mount();
  } else if (value.kind === 'image') {
    const image = node('img', 'image-preview'); image.alt = value.entry.name; image.src = value.url; image.onerror = () => notice('Image preview failed. Refresh and reopen the file.'); content.replaceChildren(image);
  } else {
    const view = node('div', 'binary'); view.append(icon('file'), node('strong', '', value.entry.name), node('span', '', `${formatBytes(value.entry.size)} · ${value.mode === 'local' ? 'Local file' : value.mode === 'cached' ? 'Cached on this Mac' : 'Available from Main'}`)); content.replaceChildren(view);
  }
  icons();
  renderDocumentStats();
  refreshNoteContext();
}

async function save() {
  activeVisual?.flush?.();
  commitPropertyInput();
  const value = state.document;
  if (!value?.editable) return;
  await saver.save(value);
}

function commitPropertyInput(){
  const input=document.activeElement;
  if(input?.matches('input,textarea')&&input.closest('.note-properties')){
    if(!input.validity.valid)throw Error('Complete the property value before leaving this note.');
    input.blur();
  }
}

async function renderDetails() {
  const snapshot = await api.state(); state.cache = snapshot.cache;
  const body = node('div','note-context-details');detailsNode=body;
  const value = state.document;
  const root = state.roots.find(root => root.ref === (value?.root || state.root));
  body.append(node('h2', '', 'Original path'), node('div', 'detail-path', `${root?.source_path || ''}/${value?.path || state.path}`));
  if(value?.member)body.append(node('h2','','Archive member'),node('div','detail-path',value.member.name));
  const detail = (label, content) => { const row = node('div', 'detail-row'); row.append(node('span', '', label), node('span', '', content)); body.append(row); };
  detail('Location', (value?.root||state.root)==='mac'?'Mac-owned file':value?.mode || (state.root === 'local' ? 'Local' : 'Main'));
  if (value) { detail('Size', formatBytes(value.entry.size)); detail('Access', value.editable ? 'Local note editing' : 'Read-only'); detail('Offline', value.mode === 'local' ? 'Available locally' : value.pinned ? 'Pinned' : value.mode === 'cached' ? 'Evictable cache' : 'Not downloaded'); }
  if (value?.local_path !== undefined) detail(value.root==='mac'?'Local file':'Local replica', value.local_path);
  const annotation = value?.annotations || state.entries.find(e => e.relative_path === value?.path)?.annotations;
  if (annotation) for (const [field, label] of [['index', 'Text index'], ['embeddings', 'Embeddings'], ['ocr', 'OCR'], ['vision', 'Image description'], ['freshness', 'Source observation']]) detail(label, (annotation[field] || 'unknown').replaceAll('_', ' '));
  if (isBoxRef(value?.root) && !annotation) detail('Enrichment', 'Not observed');
  body.append(node('h2', '', 'Recent requests'));
  snapshot.timings.slice(0, 12).forEach(timing => { const row = node('div', 'timing'); row.dataset.tooltip = timing.detail; row.append(node('span', '', `${timing.operation} / ${timing.origin}`), node('strong', '', `${timing.ms} ms`)); body.append(row); });
  refreshNoteContext();
}

function setDetailsOpen(open){document.body.classList.toggle('details-open',open);$('#details').hidden=!open;$('#details-toggle').setAttribute('aria-expanded',String(open));}
function details() { const open = !document.body.classList.contains('details-open');setDetailsOpen(open);try{localStorage.setItem('note-context-open',String(open));}catch{}resizeSidebar(); renderDetails().catch(error => notice(error.message)); }

async function createEntry(directory,kind='note',destination) {
  try {
    const chosen=destination||(explorerFocus.mode==='focus'?explorerFocus.scope:state.creationTarget)||{root:state.root,path:state.path};
    const root=writableRoot(chosen.root)?chosen.root:!destination&&state.filesView==='empty'?state.activeBox:chosen.root,parent=writableRoot(chosen.root)?chosen.path:'';
    if (!writableRoot(root)) return notice('Choose an available writable folder.');
    const template=documentTemplate(kind);state.sidebarKnowledge=false;showSection('files');renderRoots();toggleNavigation(false);
    const result=await tree.beginCreate(root,parent,{directory,placeholder:directory?'New folder':template.name,onCommit:name=>api.mutate({root,path:parent,operation:directory?'create_folder':'create_note',name:directory?name:documentName(name,kind),...(!directory?{text:template.text}:{})})});
    if(!result)return;
    await tree.model.load(root,parent,{refresh:true});tree.render();
    if(!directory)await openFile(result.path,root);
    else if(state.filesView==='directory'&&state.root===root&&state.path===parent)await navigate(root,parent,{refresh:true});
    notice(root==='mac'?'Created on this Mac':'Created locally · source acceptance pending');
  } catch (error) { notice(error.message); }
}

async function renameTitle(value,name){
  if(value.titleRenaming)throw Error('This rename is still waiting for Main.');
  const path=value.path;await flushDraft();if(!await saver.save(value))throw Error('The note draft is preserved; resolve its save before renaming.');
  if(value.path!==path||value.deleted)throw Error('This file changed path. Review its current title before renaming.');
  value.titleRenaming=true;
  try{const result=await api.mutate({root:value.root,path,operation:'rename',name,binding_id:value.binding_id,base:value.base});notice(result.status==='pending_main'?'Rename saved · awaiting Main':'Rename requested');return result;}
  finally{value.titleRenaming=false;}
}

function fileActions(relative,root,entry){const rect=$('#file-actions').getBoundingClientRect(),member=state.document?.root===root&&state.document.path===relative?state.document.member:entry.member;return showFileMenu(root,{...entry,relative_path:relative,member},{clientX:rect.left,clientY:rect.bottom});}
async function showFileMenu(root,entry,event){
  const sequence=++contextSequence,relative=entry.relative_path,directory=entry.kind==='directory',target={root,path:directory?relative:relative.split('/').slice(0,-1).join('/')};
  const actions=[],action=(id,label,symbol,run,danger=false)=>actions.push({id,label,icon:symbol,run,danger}),run=key=>performFileAction(relative,root,entry,key);
  if(!directory){action('open-tab','Open in new tab','plus',()=>openFile(relative,root,{member:entry.member,newTab:true}));action('open-background','Open in background tab','copy-plus',()=>openFile(relative,root,{member:entry.member,newTab:true,background:true}));}
  action('reveal-tree','Reveal in file tree','locate-fixed',()=>revealInTree(root,relative));
  const intent=directory&&relative&&mainContentRoot(root)?beginFileReview(root,relative,entry):null;
  const inspection=await intent?.read('inspect').catch(()=>null);
  if(sequence!==contextSequence||intent&&!intent.current())return;
  const lifecycle=inspection?.review;
  if(lifecycle?.project){
    const {id}=lifecycle.project;
    const useProject=handler=>async()=>{
      if(!intent.current())return;
      const next=beginFileReview(root,relative,entry);
      return whileReviewCurrent(next,async()=>handler(await next.read('inspect',undefined,lifecycle.project)));
    };
    action('export-project','Export project snapshot…','package-open',useProject(proof=>exportSnapshot(id,proof)));
  }
  if(directory&&relative&&mainContentRoot(root))action('working-copy','Make working copy on Mac…','copy',()=>makeWorkingCopy(root,relative));
  if(directory)action('focus','Focus folder','focus',()=>focusFolder(root,relative));
  if(isBoxRef(root))action('timeline','Timeline','history',()=>openTimeline({root,path:relative}));
  if(!directory&&(mainContentRoot(root)||root==='archive'))action('save-copy','Save copy to Mac…','download',()=>api.downloadFile({root,path:relative}).then(result=>{if(!result.cancelled)notice('Copy saved on Mac. Main original unchanged.');}));
  if(writableRoot(root)&&(!inspection||!['managed_custody','archived_project','retained_content'].includes(lifecycle?.decision))){
    const selected=tree.selectedEntries(),entries=selected.some(e=>e.root===root&&e.path===relative)?selected:[{root,path:relative,directory,member:entry.member}];
    if(relative){action('copy','Copy','copy',()=>treeCommand('copy',entries));action('cut','Cut','scissors',()=>treeCommand('cut',entries));}
    if(directory&&fileClipboard)action('paste','Paste','clipboard-paste',()=>treeCommand('paste',[{root,path:relative,directory:true}]));
    if(directory&&isBoxRef(root))action('upload','Upload from Mac…','upload',()=>uploadFiles(target));
    if(root==='mac'&&relative)action('copy-main','Copy to Main…','upload',()=>sendMac(relative));
    action('new-note','New note','square-pen',()=>createEntry(false,'note',target));
    action('new-canvas','New canvas','layout-dashboard',()=>createEntry(false,'canvas',target));action('new-base','New base','list-tree',()=>createEntry(false,'base',target));
    action('new-folder','New folder','folder-plus',()=>createEntry(true,'note',target));
    if(relative&&!directory&&isEditableText(relative)&&entry.size<=512*1024)action('duplicate','Duplicate','copy',()=>duplicateFile(root,relative,entry));
    if(relative){action('rename','Rename','pencil',()=>run('rename'));action('move',directory?'Move folder to…':'Move file to…','folder-input',()=>run('move'));}
  }
  if(directory){action('find','Find file in folder','search',()=>openSearch('files',{root,path:relative}));if(mainContentRoot(root))action('offline','Download for offline use','download',()=>downloadFolder(root,relative));}
  if(directory&&state.roots.find(r=>r.ref===root)?.format==='zotero-webdav')action('webdav-files',rawApplicationRoots.has(root)?'Hide WebDAV companion files':'Show WebDAV companion files','files',async()=>{if(rawApplicationRoots.has(root))rawApplicationRoots.delete(root);else rawApplicationRoots.add(root);await tree.model.load(root,relative,{refresh:true});tree.render();if(state.filesView==='directory'&&state.root===root&&state.path===relative)await navigate(root,relative,{refresh:true});});
  if(root.startsWith('appdata_')&&!directory){action('open',entry.member?'Open attachment':'Open file','file',()=>openFile(relative,root,{member:entry.member}));if(!entry.member&&/\.zip$/i.test(entry.name))action('browse-attachments','Browse attachments','folder-open',()=>navigate(root,relative));action('save-copy',entry.member?'Save attachment copy…':'Download original…','download',()=>api.downloadFile({root,path:relative,member:entry.member}).then(result=>{if(!result.cancelled)notice('Copy saved. Main source unchanged.');}));}
  if(!root.startsWith('appdata_')&&root!=='application-data')action('properties',root==='mac'?'Properties':'Properties and folder rules','sliders-horizontal',()=>run('details'));
  if(isBoxRef(root)&&relative)action('enrich','Selective enrichment','sparkles',()=>run('enrich'));
  const paths=await api.paths({root,path:relative,member:entry.member}).catch(()=>({remote:state.roots.find(r=>r.ref===root)?.source_path?`${state.roots.find(r=>r.ref===root).source_path}/${relative}`:null}));
  if(sequence!==contextSequence||intent&&!intent.current())return;
  if(paths.remote)action('copy-path',entry.member?'Copy archive path':'Copy path','copy',()=>api.copyPath({root,path:relative,member:entry.member,location:'remote'}));
  if(entry.member)action('copy-member','Copy member name','copy',()=>api.copyPath({root,path:relative,member:entry.member,location:'member'}));
  if(paths.local){action('copy-local-path',paths.cached?'Copy cached-copy path':'Copy local path','hard-drive',()=>api.copyPath({root,path:relative,member:entry.member,location:'local'}));action('reveal-finder','Reveal in Finder','folder-open',()=>api.revealLocal({root,path:relative,member:entry.member}));}
  if(root!=='storage'&&writableRoot(root)&&relative&&!lifecycle?.project)action('trash','Remove with recovery','trash-2',()=>run('trash'),true);
  contextMenu.show(groupFileMenu(actions),{x:event.clientX,y:event.clientY});
}
async function duplicateFile(root,relative,entry){
  await flushDraft();const current=state.document?.root===root&&state.document.path===relative?state.document:await api.open({root,path:relative});
  if(current.kind!=='text')throw Error('Only editable text can be duplicated here.');
  const dot=entry.name.lastIndexOf('.'),suggestion=dot>0?`${entry.name.slice(0,dot)} copy${entry.name.slice(dot)}`:`${entry.name} copy.md`;
  const choice=await form('Duplicate file',[{name:'name',label:'Name',value:suggestion}],{submit:'Duplicate'});if(!choice)return;
  const result=await api.mutate({root,path:relative.split('/').slice(0,-1).join('/'),operation:'create_note',name:documentName(choice.name),text:current.text});
  await tree.refresh();await openFile(result.path,root);
}
async function treeCommand(action,entries){
  const capture=entry=>{
    const observed=observedFile(entry.root,entry.path);
    const fileKind=observed?.kind&&observed.kind!=='directory'?observed.kind:'file';
    return {...entry,name:entry.path.split('/').pop(),kind:entry.directory?'directory':fileKind,
      revision:observed?.revision,box_id:describeFileRoot(entry.root)?.box_id};
  };
  if(action==='rename'){const selected=clipboardEntries(entries);if(selected.length!==1)throw Error('Rename one entry at a time.');const e=capture(selected[0]);return performFileAction(e.path,e.root,e,'rename');}
  if(action==='copy'||action==='cut'){
    const selected=clipboardEntries(entries);
    fileClipboard={cut:action==='cut',entries:action==='cut'?selected.map(capture):selected};
    notice(`${fileClipboard.entries.length} ${action==='cut'?'ready to move':'copied'} · choose a destination folder and paste`);return;
  }
  if(action!=='paste')return;if(!fileClipboard)throw Error('Copy or cut files in the file tree first.');if(clipboardBusy)throw Error('A paste is already in progress.');
  const selected=entries.length===1?entries[0]:null,target=selected?{root:selected.root,path:selected.directory?selected.path:selected.path.split('/').slice(0,-1).join('/')} :state.creationTarget||{root:state.root,path:state.path};
  const snapshot=fileClipboard,plans=snapshot.entries.map(entry=>({entry,...pasteTarget(entry,target,snapshot.cut,{writableStorage:writableRoot(target.root)})}));
  // Validate the complete selection before the first owner is called.
  for(const {entry}of plans)if(!snapshot.cut&&entry.directory&&!(entry.root==='mac'&&isBoxRef(target.root)||mainContentRoot(entry.root)&&target.root==='mac'))throw Error('Folder copies use the reviewed Main ↔ Mac working-copy actions. Same-machine folder duplication is not available; nothing was changed.');
  const view=fileReviewView();
  clipboardBusy=true;let completed=0;
  try{stashDocument();await flushDraft();for(const {entry,path,name}of plans){
    if(snapshot.cut&&fileReviewView()!==view)return;
    const opened=tabs.get(entry.root,entry.path,undefined,currentBoxID(entry.root));if(opened?.dirty&&!await saver.save(opened))throw Error('Save the source draft before pasting.');
    if(snapshot.cut){
      if(fileReviewView()!==view)return;
      const result=await moveEntry(entry.path,entry.root,entry,target,{reportSuperseded:true});
      if(!result)throw Error('Move cancelled; remaining entries stay on the clipboard.');
    }
    else if(entry.root==='mac'&&isBoxRef(target.root)){if(!await sendMac(entry.path,target.path,target.root))throw Error('Copy cancelled; originals preserved.');}
    else if(entry.directory){if(!await makeWorkingCopy(entry.root,entry.path,path))throw Error('Copy cancelled; originals preserved.');}
    else{const value=opened||await api.open({root:entry.root,path:entry.path});if(value.kind!=='text'||value.entry.size>4*1024*1024)throw Error('This file needs Download original; clipboard paste supports text and reviewed working-copy folders.');await api.mutate({root:target.root,path:target.path,operation:'create_note',name,text:value.text});}
    completed++;if(snapshot.cut)snapshot.entries=snapshot.entries.filter(e=>e!==entry);
  }await tree.model.load(target.root,target.path,{refresh:true});tree.render();
    if(!snapshot.cut||fileReviewView()===view)notice(`${completed} ${snapshot.cut?'move requests submitted':'copy requests submitted'} · source acceptance is shown separately`);
  }catch(error){if(!snapshot.cut||fileReviewView()===view&&error.code!=='file_review_superseded')notice(`${completed} of ${plans.length} submitted. ${error.message}`);}
  finally{clipboardBusy=false;if(fileClipboard===snapshot&&snapshot.cut&&!snapshot.entries.length)fileClipboard=null;}
}

async function exportSnapshot(project,proof){
  const choice=await form('Export project snapshot',[{name:'mode',label:'Format',value:'portable',options:[{value:'portable',label:'Portable project'},{value:'human',label:'Human-readable documents'},{value:'archival',label:'Project with registration references'}]}],{submit:'Choose destination',description:'Policy-filtered tar snapshot. Source lifecycle is unchanged. Ownership and timestamps are normalized; retained recovery history is not included.'});
  if(!choice)return;
  proof?.check();
  const result=await api.action({kind:'project-export',project,mode:choice.mode});
  if(!result.cancelled&&(!proof||proof.current()))notice(`Snapshot saved · ${result.summary.included.count} entries · ${formatBytes(result.summary.archive_bytes)} · ${result.summary.ignored.count} excluded by policy`);
}
async function makeWorkingCopy(root,relative,target){
  await flushDraft();
  const choice=await form('Make working copy on Mac',[{name:'target',label:'New folder path in Mac Box',value:target||`${relative.split('/').at(-1)} copy`}],{submit:'Review copy',description:`${rootLabel(root)}/${relative}\nThe Main original stays unchanged. This is an independent copy, not sync or project registration.`});
  if(!choice)return;
  const review=await api.directoryCopy({action:'review',root,path:relative,target:choice.target}),summary=review.summary;
  if(!await confirmAction('Create this working copy?',`${rootLabel(root)}/${relative}\n→ Mac Box/${choice.target}\n\n${summary.included.count} entries · ${formatBytes(summary.included.bytes)} · ${summary.ignored.count} excluded\n${review.qualification}`,'Create copy'))return;
  const result=await api.directoryCopy({action:'apply',review:review.review,target:choice.target});
  await tree.refresh();notice(`Working copy created on Mac · ${result.summary.included.count} entries · Main original preserved`);return result;
}
async function performFileAction(relative,root,entry,action){
  if(action==='move')return moveEntry(relative,root,entry);
  const needsReview=entry.kind==='directory'&&
    (action==='rename'&&mainContentRoot(root)||action==='trash'&&isBoxRef(root));
  const intent=needsReview ? beginFileReview(root,relative,entry) : null;
  return whileReviewCurrent(intent,()=>performFileActionScoped(relative,root,entry,action,intent));
}
async function performFileActionScoped(relative,root,entry,action,intent){
  await flushDraft();const choice={action};
  if(choice.action==='offline')return downloadFolder(root,relative);
  if (choice.action === 'details') {
    if (['local','mac'].includes(root)) { if (!document.body.classList.contains('details-open')) details(); return; }
    const explanation = await api.explain({ root, path: relative });
    const intent = explanation.intent || {};
    await form(entry.name, [], { submit: 'Close', description: [explanation.source_path, `Access: ${explanation.read_only ? 'Read-only' : 'Source permissions'}`, `Search policy: ${intent.search || 'Unknown'}`, `Enrichment policy: ${Array.isArray(intent.enrichment) ? intent.enrichment.join(', ') || 'None' : 'Inherited / unknown'}`, `Protection policy: ${intent.protect === null ? 'Inherited / unknown' : intent.protect}`, `Descriptor: ${intent.descriptor || 'Not observed'}`, explanation.qualification].join('\n\n') });
    return;
  }
  if (choice.action === 'enrich') {
    const selection = await form('Selective enrichment', [{ name: 'ocr', label: 'OCR', type: 'checkbox' }, { name: 'vision', label: 'Image descriptions', type: 'checkbox' }, { name: 'embeddings', label: 'Embeddings', type: 'checkbox' }, ...entry.kind === 'directory' ? [{ name: 'recursive', label: 'Include subfolders', type: 'checkbox' }] : []], { submit: 'Preview' });
    if (!selection) return;
    const preview = await api.enrich({ root, path: relative, directory: entry.kind === 'directory', ocr: Boolean(selection.ocr), vision: Boolean(selection.vision), embeddings: Boolean(selection.embeddings), recursive: Boolean(selection.recursive) });
    const description = `${preview.count} eligible files${preview.truncated ? ' · bounded selection; more files exist' : ''}\n${preview.inventory}\n\n${preview.entries.map(value => `${value.path}${value.blocked ? ` · blocked: ${value.blocked}` : value.wait ? ` · ${value.wait}` : ''}`).join('\n')}`;
    if (!preview.count) { await form('Enrichment preview', [], { submit: 'Close', description }); return; }
    if (!await confirmAction('Queue enrichment?', description, 'Queue selected stages')) return;
    const receipt = await api.enrich({ token: preview.token }); notice(`Enrichment requested · ${receipt.failed || 0} failed requests`); return;
  }
  if (choice.action === 'rename') {
    intent?.check();
    const value = await form('Rename', [{ name: 'value', label: 'New name', value: entry.name }], { submit: 'Rename' });
    if (!value) return;
    if(intent)return moveMainEntry(relative,root,entry,{root,path:[parentFilePath(relative),value.value].filter(Boolean).join('/'),exact:true},intent);
    return changeFile(relative,root,'rename',value.value);
  }
  const remove=async proof=>{
    if(!await confirmAction('Remove file or folder?', `${relative}\n\n${root==='mac'?'Mac retains the original in a hidden source-side recovery journal. Nothing is sent to Main.':'Main retains the existing source recovery journal.'} This does not erase recovery history.`, 'Remove with recovery'))return;
    return changeFile(relative,root,'trash',undefined,proof);
  };
  if(!intent)return remove();
  const proof=await intent.read('delete');
  return proof.dispatch({ordinary:remove});
}

async function changeFile(relative,root,operation,name,proof){
  proof?.check();
  const active=state.document?.root===root&&state.document?.path===relative;
  const result=await api.mutate({root,path:relative,operation,name,box_id:proof?.box_id,binding_id:active?state.document.binding_id:undefined,base:active?state.document.base:undefined});
  if(result.status==='preview'){
    await api.mutate({root,path:relative,operation:'dismiss_folder_move',operation_id:result.operation_id});
    throw Error('This entry is now a folder. Refresh it and review the folder move.');
  }
  if(proof&&!proof.current())return result;
  await tree.model.load(root,parentFilePath(relative),{refresh:true}).catch(()=>{});
  tree.render();
  if(!proof||proof.current()){
    notice(root==='mac'?'Saved on this Mac':result.status==='pending_main'?'Request saved · awaiting Main':'Request saved · check Files and sync for acceptance');
    if(!state.document&&(!proof||state.root===root))await navigate(root,state.path,{refresh:true});
  }
  return result;
}

async function flushProject(relative,root=state.activeBox){
  stashDocument();await flushDraft();
  for(const value of tabs.items.values())if(value.root===root&&(value.path===relative||value.path.startsWith(relative+'/'))){
    if(value.dirty){await persistDraft(value);if(!await saver.save(value))throw Error('A project draft needs saving. All local text is preserved.');}
  }
}
async function inspectSavedProjectOperation(saved){
  const root=saved.root||state.activeBox;
  return reviewProjectLifecycle({api:{action:input=>api.action({...input,box:root})},saved,notice,
    flush:()=>flushProject(saved.boxPath,root),changed:async result=>{
      for(const value of tabs.items.values())if(result.kind==='archive'&&value.root===root&&(value.path===result.boxPath||value.path.startsWith(result.boxPath+'/'))){value.editable=false;editors.get(value)?.configure(value.path,false,Boolean(value.sourceMode));}
      await tree.refresh();if(sections.section==='project')await sections.show('project',{ref:result.project,refresh:true});
    }});
}
async function savedProjectOperations(){
  const saved=[...await api.action({kind:'project-lifecycle-list'}),...(await api.action({kind:'retained-list'})).map(op=>({...op,retained:true})),...(await api.action({kind:'workspace-path-list'})).map(op=>({...op,workspacePath:true})),...(await api.directoryCopy({action:'saved'})).map(op=>({...op,localCopy:true}))];if(!saved.length)return notice('No saved filesystem operations.');
  const choice=await form('Saved filesystem operations',[{name:'id',label:'Operation',options:saved.map(op=>({value:op.id,label:`${op.localCopy?op.path:op.boxPath||op.source} · ${op.kind||'relocation'} · ${op.state}`}))}],{submit:'Inspect'});
  if(choice){const op=saved.find(op=>op.id===choice.id);if(op.localCopy){
    if(op.state==='complete')return form('Working copy complete',[],{submit:'Close',description:`Mac Box/${op.path}\nMain source and project lifecycle are unchanged.`});
    if(!op.request)return form('Working copy not published',[],{submit:'Close',description:op.error||'The source was not changed. Create a fresh review to try again.'});
    if(await confirmAction('Recover this exact working copy?',`Mac Box/${op.path}\n\n${op.error||''}\nUse the saved verified snapshot. Existing files are never overwritten; an already published copy is recognised only by its exact native receipt.`,'Recover')){await api.directoryCopy({action:'recover',id:op.id});await tree.refresh();notice('Working copy verified · source unchanged');}
  }else if(op.workspacePath)await workspacePathReview(op);else if(op.retained)await retainedMove(op);else await inspectSavedProjectOperation(op);}
}
async function workspacePathReview(op,proof){
  proof?.check();
  const kind=op.kind==='retain_child'?'Retain folder':'Move project';
  if(!['planned','preview','complete','cancelled'].includes(op.state))op=await api.action({kind:'workspace-path-inspect',id:op.id});
  const description=`${rootLabel(op.from_root||'box')}/${op.source}\n→ ${rootLabel(op.to_root)}/${op.destination}\n\n${op.entries} entries · ${formatBytes(op.bytes)}\n${op.qualification}\n${op.error||''}`;
  if(['complete','cancelled'].includes(op.state))return form(`${kind} · ${op.state}`,[],{submit:'Close',description});
  await flushProject(op.source,proof?.box);
  proof?.check();
  const choice=await form(kind,[{name:'action',label:'Action',value:'apply',options:[{value:'apply',label:['planned','preview'].includes(op.state)?'Apply reviewed move':'Recover this exact operation'},{value:'cancel',label:'Cancel only if nothing moved'}]}],{submit:'Continue',description});
  if(!choice)return;
  if(!await confirmAction(choice.action==='cancel'?'Cancel this operation?':kind,description,choice.action==='cancel'?'Verify and cancel':'Confirm'))return;
  const action=choice.action==='cancel'?'cancel':['planned','preview'].includes(op.state)?'apply':'recover';
  proof?.check();
  const result=await api.action({kind:`workspace-path-${action}`,id:op.id});
  if(proof&&!proof.current())return result;
  await tree.refresh();
  if(proof&&!proof.current())return result;
  if(['complete','cancelled'].includes(result.state))notice(result.state==='cancelled'?'Cancelled · no files moved':result.kind==='retain_child'?'Folder retained · parent project remains active':'Project moved · identity and history preserved');
  else await form('Filesystem operation needs review',[],{submit:'Close',description:`${result.error||result.qualification||'Main acceptance or local placement is not yet confirmed.'}\n\nOperation: ${op.id}\nUse Saved filesystem operations to inspect this same request. No automatic retry was started.`});
  return result;
}
async function retainedMove(op,proof){
  proof?.check();
  if(!['planned','complete','cancelled'].includes(op.state))op=await api.action({kind:'retained-inspect',id:op.id});
  if(op.state==='complete'){await form('Retained move complete',[],{submit:'Close',description:`Storage/${op.source}\n→ Storage/${op.destination}\n\n${op.qualification}`});return op;}
  if(op.state==='cancelled'){await form('Retained move cancelled',[],{submit:'Close',description:`Storage/${op.source}\n\nMain verified the original source root and absent destination. Nothing was moved or deleted. The saved review and history remain.`});return op;}
  const recovery=op.state!=='planned';
  const decision=await form(recovery?'Saved retained operation':'Retained move review',[{name:'action',label:'Action',value:'apply',options:[{value:'apply',label:recovery?'Recover this exact move':'Move collection'},{value:'cancel',label:'Cancel if nothing moved'}]}],{submit:'Review',description:`Storage/${op.source}\n→ Storage/${op.destination}\n\n${op.entries} entries · ${formatBytes(op.bytes)}\n${op.qualification}\n${op.error||''}`});
  if(!decision)return;
  if(decision.action==='cancel'){
    if(!await confirmAction('Cancel this exact move?','Main will cancel only if the original source root still exists and the destination is absent. No files, newer edits or history will be removed.','Verify and cancel'))return;
    proof?.check();
    const result=await api.action({kind:'retained-cancel',id:op.id});
    if(proof&&!proof.current())return result;
    if(result.state==='cancelled')notice('Move cancelled · files and history preserved');
    else await form('Cancellation needs review',[],{submit:'Close',description:`${result.error||'Cancellation not confirmed.'}\n\nOperation: ${op.id}\nRecover the same saved request; no automatic retry was started.`});
    return result;
  }
  if(!await confirmAction(recovery?'Review saved retained move':'Move retained collection?',`Storage/${op.source}\n→ Storage/${op.destination}\n\n${op.entries} entries · ${formatBytes(op.bytes)}\n${op.qualification}\n${op.error||''}`,recovery?'Recover this exact move':'Move collection'))return;
  proof?.check();
  const result=await api.action({kind:'retained-apply',id:op.id});
  if(proof&&!proof.current())return result;
  if(result.state==='complete'){await tree.refresh();if(!proof||proof.current())notice('Retained collection moved · original history preserved');}
  else await form('Retained move needs review',[],{submit:'Close',description:`${result.error||'Move not confirmed.'}\n\nOperation: ${op.id}\nNo automatic retry was started. Use Saved filesystem operations to inspect and recover this exact request.`});
  return result;
}
async function moveEntry(relative,root,entry,destination,{reportSuperseded=false}={}){
  if(destination)destination={...destination};
  if(root!=='mac'&&destination?.root!=='mac'){
    const intent=beginFileReview(root,relative,entry);
    return whileReviewCurrent(intent,async()=>{
      await flushDraft();
      return moveMainEntry(relative,root,entry,destination,intent);
    },reportSuperseded);
  }
  await flushDraft();
  if(root==='mac'&&isBoxRef(destination?.root))return sendMac(relative,destination.path,destination.root);
  if(root==='mac'){
    if(destination&&destination.root!=='mac')throw Error('Copy to Main explicitly; local files are never silently archived or removed.');
    const choice=destination?{path:[destination.path,entry.name].filter(Boolean).join('/')} :await form('Move on Mac',[{name:'path',label:'Destination path in Mac Box',value:relative}],{submit:'Move'});
    if(!choice)return;const result=await api.mutate({root,path:relative,operation:'rename',target:choice.path});await tree.refresh();notice('Moved on this Mac');return result;
  }
  if(entry.kind==='directory')return makeWorkingCopy(root,relative,[destination.path,entry.name].filter(Boolean).join('/'));
  throw Error('Use Save copy to Mac to keep a separate local copy. Main files are not moved to another machine.');
}

async function moveMainEntry(relative,root,entry,destination,intent){
  intent.check();
  if(!writableRoot(root)||destination&&destination.root!==root)throw Error('Choose a destination in the same writable root.');
  const choice=destination?{...destination,path:destination.exact?destination.path:[destination.path,entry.name].filter(Boolean).join('/')}:
    await form(`Move in ${rootLabel(root)}…`,[{name:'path',label:'Destination path including final name',value:relative}],{submit:'Review'});
  if(!choice)return;
  choice.root=root;
  const proof=await intent.read('move',choice);
  return proof.dispatch({
    ordinary:moveOrdinaryEntry,
    workspace:async bound=>{
      const {input,box,box_id,review}=bound;
      if(review.decision!=='relocate_project')throw Error('The source is guarded by an existing filing operation.');
      return workspacePathReview(await api.action({kind:'workspace-path-preview',operation:'relocate_project',project:review.project.id,
        box,box_id,from_root:input.root,from:input.path,to:input.to_path}),bound);
    },
  });
}

async function moveOrdinaryEntry(proof){
  const {root,path,to_path:target}=proof.input,box_id=proof.box_id;
  let result=await api.mutate({root,path,box_id,operation:'rename',target});
  if(result.status==='preview'){
    result=await confirmReviewedFolderMove(proof,result,preview=>confirmAction('Move folder on Main?',
      `${preview.from}\n→ ${preview.to}\n\n${preview.entries} entries · ${formatBytes(preview.bytes)}\n${preview.local_files} local records follow without downloading remote descendants.\n\n${preview.qualification}`,'Move folder'),
    input=>api.mutate(input));
    if(!result)return;
  }
  if(proof.current()){
    await tree.refresh();
    if(proof.current())notice(result.status==='pending_main'?'Move saved · awaiting Main':'Move requested');
  }
  return result;
}

async function sendMac(relative,destination,targetRoot=state.activeBox){
  if(destination===undefined){const choice=await form('Copy to Main',[{name:'path',label:`Destination folder in ${rootLabel(targetRoot)}`,value:''}],{submit:'Review copy',description:'The Mac original stays on this Mac. This does not enroll or index it.'});if(!choice)return;destination=choice.path;}
  await flushDraft();const review=await api.sendMac({action:'review',path:relative,destination,targetRoot});
  if(!await confirmAction('Copy to Main?',`${relative}\n→ ${rootLabel(targetRoot)} / ${destination||''}\n\n${review.entries.toLocaleString()} entries · ${(review.bytes/1024).toFixed(1)} KiB\nKeep the Mac original. Existing destination names are kept separately. This is a copy, not a move or sync enrollment.`,'Copy'))return;
  const result=await api.sendMac({action:'apply',review:review.review});notice('Copy queued to Main · Mac original preserved');return result;
}

async function downloadFolder(root=state.root,relative=state.path){
  try{
    const fields=[{name:'assets',label:'Also download attachments and other files',type:'checkbox'}];
    if(isBoxRef(root))fields.push({name:'continuous',label:'Keep this folder in sync',type:'checkbox'});
    const choice=await form('Offline folder',fields,{submit:'Preview',description:`${rootLabel(root)}/${relative}`});if(!choice)return;
    const preview=await api.offline({operation:'preview',root,path:relative,assets:Boolean(choice.assets)});
    if(!await confirmAction('Download folder?',`${preview.files}${preview.limited?'+':''} files · ${formatBytes(preview.bytes)}${preview.limited?' or more':''}\n${preview.qualification}\n\nNo files are moved. Indexing and enrollment settings do not change.`,'Download'))return;
    await api.offline({operation:choice.continuous?'select':'start',root,path:relative,assets:Boolean(choice.assets)});notice(choice.continuous?'Continuous folder sync enabled.':'Folder download started.');
  }catch(error){notice(error.message);}
}
async function offlineProgress(){
  try{
    const selected=await api.offline({operation:'selections'});
    const jobs=[...selected.map(s=>({...s,selection:true,files:0})),...await api.offline({operation:'jobs'})];if(!jobs.length)return notice('No folder downloads or sync selections.');
    const choice=await form('Folder downloads',[{name:'id',label:'Operation',options:jobs.map(j=>({value:j.id,label:`${j.path||j.root} · ${j.state} · ${j.files} files · ${formatBytes(j.bytes)}${j.reason?' · '+j.reason:''}`}))},{name:'operation',label:'Action',options:[{value:'close',label:'Close'},{value:'pause',label:'Pause'},{value:'resume',label:'Resume'}]}],{submit:'Continue'});
    if(choice&&choice.operation!=='close'){const job=jobs.find(j=>j.id===choice.id);await api.offline({...choice,operation:job?.selection?choice.operation==='pause'?'pause_selection':'resume_selection':choice.operation});notice(choice.operation==='pause'?'Paused. Local files are preserved.':'Resumed.');}
  }catch(error){notice(error.message);}
}

function openSearch(mode='files',scope={root:state.activeBox,path:''}){if(mode==='search'&&scope.root==='workspace')scope={root:state.activeBox,path:''};state.fileScope={...scope};state.searchScope={...scope};palette(mode);}
function pickCanvasFile(value){
 if($('#palette').open||document.querySelector('dialog[open]'))return Promise.reject(Error('Finish the current dialog first.'));
 return new Promise(resolve=>{openSearch('files',{root:value.root,path:''});state.filePicker={root:value.root,resolve};$('#palette-back').hidden=true;$('#palette-input').placeholder='Add file to Canvas';$('#palette-input').setAttribute('aria-label','Add file to Canvas');renderPaletteScopes();renderPalette();});
}
const command = (label, iconName, run, hint = '') => ({ label, icon: iconName, run, hint });
const modeCommand=(label,symbol,run,hint)=>({...command(label,symbol,run,hint),keepOpen:true});
async function openApplicationData(project = ''){
  const page=await api.applicationData({project,box:state.activeBox});state.roots=(await api.state()).roots;renderRoots();
  if(!page.roots.length)return notice('No application data views are available in this Box.');
  if(page.roots.length===1)return navigate(page.roots[0].ref,'');
  state.applicationChoices=page.roots.map(root=>command(root.label,'database',()=>navigate(root.ref,''),root.available?'Read-only - on demand':root.reason||'Unavailable'));
  palette('application-data');$('#palette-input').placeholder='Application data';$('#palette-input').setAttribute('aria-label','Application data');
}
function savedProjectCommands(){
  const box=state.activeBox;
  const links=new Map([...recentProjects(localStorage,box),...pinnedProjects(localStorage,box)].map(item=>[item.id,item]));
  return [...links.values()].map(item=>({...command(item.name,'history',()=>{
    if(state.activeBox===box)showSection('project',{ref:item.id});
  }),'group':'Saved project links'}));
}
function fileCommands(){
  const known=new Map(),remember=(root,relative,name,symbol='file-text',member,group,boxId)=>{
    const scope=state.paletteMode==='files'&&state.fileScope;if(scope&&(scope.root==='workspace'?!['box','mac'].includes(root):scope.root!==root||scope.path&& !relative.startsWith(scope.path+'/')))return;
    if(state.filePicker&&(root!==state.filePicker.root||member))return;
    const k=JSON.stringify([root,relative,member]);if(!known.has(k))known.set(k,{...command(name||member?.name||relative.split('/').pop(),symbol,intent=>openFile(relative,root,{member,boxId,...intent}),`${root==='box'?'Main':root==='mac'?'Mac':rootLabel(root)} · ${relative.split('/').slice(0,-1).join('/')}`),file:{root,path:relative,member},group});
  };
  if(state.paletteMode==='files')for(const entry of state.filenameResults||[]){
    remember(entry.root,entry.relative_path,entry.name,fileIcon(entry),undefined,entry.cached?'Known files':'Filename matches',entry.box_id);
  }
  for(const value of state.recents){
    const parent=value.path.split('/').slice(0,-1).join('/'),page=tree.model.branches.get(tree.model.key(value.root,parent))?.page;
    if(tabs.get(value.root,value.path,undefined,currentBoxID(value.root))?.deleted||page&&!page.has_more&&!page.entries.some(entry=>entry.relative_path===value.path))continue;
    remember(value.root,value.path,null,'history',value.member);
  }
  for(const value of tabs.items.values())if(!value.deleted&&value.box_id===currentBoxID(value.root))remember(value.root,value.path,value.entry.name,fileIcon(value.entry),value.member);
  for(const branch of tree.model.branches.values())for(const entry of branch.page?.entries||[])if(entry.kind==='file')remember(branch.root,entry.relative_path,entry.name,fileIcon(entry),entry.member);
  return [...known.values()];
}
async function uploadFiles(target=state.creationTarget||{root:state.root,path:state.path}) {
  if(!isBoxRef(target.root))throw Error('Select a Box folder for the upload.');
  await api.uploadPick(target);return uploadProgress();
}
let fileSyncAction;
async function fileSyncStatus(){
  if(document.querySelector('dialog[open]'))return;
  if(fileSyncAction)await fileSyncAction.catch(()=>{});
  if(fileSyncAction||document.querySelector('dialog[open]'))return;
  const action=showFileSyncStatus();
  fileSyncAction=action;
  let reopen;
  try{reopen=await action;}
  catch(error){notice(error.message);}
  finally{fileSyncAction=null;}
  if(reopen)await fileSyncStatus();
}

async function showFileSyncStatus(){
  const root=state.section==='files'&&isBoxRef(state.document?.root||state.root)
    ?state.document?.root||state.root:state.activeBox;
  const binding=currentBoxBinding(root);
  const panel=node('div','file-sync-panel');
  const dialog=$('#action-dialog');
  let next;
  const action=(label,run)=>{
    const button=node('button','quiet-action',label);
    button.type='button';
    button.onclick=()=>{next=run;dialog.close();};
    return button;
  };
  const connectionState=$('#main-connection-state').textContent||'Main connection unknown';
  panel.append(node('p','muted',connectionState));
  const controls=node('div','file-sync-actions');
  controls.append(action('Activity',()=>showSection('activity')),action('System and protection',()=>showSection('system')));
  const status=node('section','file-sync-details');panel.append(status);
  panel.append(controls);
  const details=node('details','');
  details.append(node('summary','','Connection and file tools'),
    action('Reconnect to Main',reconnect),action('Uploads',uploadProgress),
    action('Offline folders',offlineProgress),action('Saved filesystem operations',savedProjectOperations));
  panel.append(details);
  status.textContent='Loading local file activity…';
  api.availability({box:root}).then(result=>{
    if(!status.isConnected||!dialog.open||root!==result.box||binding!==currentBoxBinding(root))return;
    status.replaceChildren(node('h3','',rootLabel(root)));
    const counts=attentionSummary(result);
    status.append(node('p','muted',counts.pending?`${counts.pending} awaiting Main`:'No changes awaiting Main.'));
    const items=result.items.filter(item=>activityMatches(item,'attention')||activityMatches(item,'running')||item.status==='preview');
    for(const item of items){
      const row=node('div','transfer-row'),text=node('div','transfer-description');
      text.append(node('strong','',item.name),node('small','muted',item.description||item.status.replaceAll('_',' ')));
      const review=activityMatches(item,'attention')||item.status==='preview';
      row.append(text,action(review?'Review':'Open',async()=>{
        if(binding!==currentBoxBinding(root))throw Error('The active Box changed. Open Files and sync again.');
        if(review||item.path&&item.root)await sections.inspect(item,()=>{});
        else await sections.inspectDetail('Saved file operation',await api.inspect({kind:'activity',owner:'local',ref:item.id}));
      }));
      status.append(row);
    }
    if(!items.length&&(counts.local||counts.recovery||counts.placement))status.append(node('p','muted','Review saved filesystem operations for outstanding changes.'));
    status.append(node('p','muted',`${result.cache.files} cached files · ${formatBytes(result.cache.bytes)} on this Mac`));
    if(result.pins.length){
      status.append(node('h3','','Pinned files'));
      for(const pin of result.pins){
        const row=node('div','transfer-row');row.append(node('span','transfer-description',pin.root==='storage'?`Storage / ${pin.path}`:pin.path),action('Unpin',async()=>{
          if(binding!==currentBoxBinding(root))throw Error('The active Box changed. Open Files and sync again.');
          await api.pin({root:pin.root,path:pin.path,value:false});
          if(state.document?.root===pin.root&&state.document.path===pin.path){state.document.pinned=false;renderDocument();}
          return true;
        }));status.append(row);
      }
    }
  }).catch(error=>{if(status.isConnected)status.textContent=error.message;});
  await form('Workspace status',[],{submit:'Close',content:panel});
  return (await next?.())===true;
}
let uploadPanel;
async function uploadProgress(){
  if($('#action-dialog').open)return;
  uploadPanel=node('div','transfer-list');
  const panel=uploadPanel;
  const render=async()=>{
    const entries=await api.uploads();if(uploadPanel!==panel)return;
    uploadPanel.replaceChildren();
    const controls=node('div','settings-actions');for(const [action,title]of [['pause_all','Pause all'],['resume_all','Resume paused']]){const b=node('button','quiet-action',title);b.type='button';b.onclick=async()=>{try{await api.uploads({action:'control',control:action});await render();}catch(error){notice(error.message);}};controls.append(b);}uploadPanel.append(controls);
    if(!entries.length)uploadPanel.append(node('p','muted','No uploads.'));
    for(const item of entries){
      const row=node('div','transfer-row'),label=node('div','transfer-description');
      label.append(node('strong','',item.path||item.name),node('small','muted',`${item.state}${item.kind==='file'?` · ${formatBytes(item.offset)} / ${formatBytes(item.size)}`:''}${item.error?` · ${item.error}`:''}`));
      if(item.exclusionCount)label.append(node('small','muted',`${item.exclusionCount} exclusions\n${item.excluded.join('\n')}`));
      row.append(label);
      if(item.kind==='file'&&item.size){const p=document.createElement('progress');p.max=item.size;p.value=item.offset;label.append(p);}
      if(['queued','uploading','paused','held'].includes(item.state))for(const [action,symbol] of [[['paused','held'].includes(item.state)?'resume':'pause',['paused','held'].includes(item.state)?'play':'pause'],['cancel','x']]){
        const b=node('button','icon');b.type='button';b.setAttribute('aria-label',`${action} ${item.name}`);b.dataset.tooltip=action;b.append(icon(symbol));b.onclick=async()=>{b.disabled=true;try{await api.uploads({action:'control',id:item.id,control:action});}catch(error){notice(error.message);}finally{b.disabled=false;await render();}};row.append(b);
      }
      uploadPanel.append(row);
    }
    icons(uploadPanel);
  };
  await render();const stop=api.onEvent(event=>{if(event.type==='uploads-changed')render().catch(error=>notice(error.message));});
  try{await form('Uploads',[],{submit:'Close',content:uploadPanel});}finally{stop();uploadPanel=null;}
}
function openCurrentGraph(){
  let scope=explorerFocus.mode==='focus'?explorerFocus.scope:{root:state.root==='local'?'box':state.root,path:''};const value=state.document;
  if(value&&(scope.root!==value.root||scope.path&&value.path!==scope.path&&!value.path.startsWith(scope.path+'/')))scope={root:value.root,path:value.path.split('/').slice(0,-1).join('/')};
  return openKnowledge('graph',scope,value?{root:value.root,path:value.path}:null);
}
function filePathWorkspace() {
  const root=state.section==='files'&&state.filesView!=='empty'?state.root:state.activeBox;
  const saved=state.section==='files'?tabs.page():null;
  if(saved?.box_id&&saved.root===root&&saved.box_id!==currentBoxID(root))return undefined;
  return state.roots.find(value=>value.ref===root&&value.available!==false&&
    (mainContentRoot(root)||['mac','local'].includes(root)));
}
const openFileByPath=()=>openExactFile({currentWorkspace:filePathWorkspace,
  prompt:label=>form('Open file by path',[{name:'path',label:'File path'}],{
    submit:'Open file',description:`${label} · Paste an exact path within this workspace.`,
  }),open:(root,path)=>openFile(path,root)});
async function inspectRetainedJob(){
  const descriptor=state.roots.find(root=>root.ref===state.activeBox&&root.available!==false);
  if(!descriptor||!state.mainConnected)throw Error('Choose a connected Box to inspect a retained job.');
  const box=descriptor.ref,section=state.section;
  const value=await form('Find retained job',[{name:'id',label:'Job reference'}],{
    submit:'Inspect history',description:`${rootLabel(box)} · Enter the exact job reference from its receipt.`,
  });
  const current=()=>state.activeBox===box&&state.section===section&&state.mainConnected&&
    state.roots.some(root=>root.ref===box&&root.available!==false&&root.box_id===descriptor.box_id&&root.box_key===descriptor.box_key);
  if(!value||!current())return;
  const detail=await api.inspect({kind:'activity',owner:'jobs',box,ref:value.id,evidence:true});
  if(current())await sections.inspectDetail('Retained job',detail,{box});
}
function commands() {
  const actions = [
    command('Focus current folder','focus',()=>focusFolder(state.root,state.path)),command('Show all files','folders',()=>changeExplorer('explorer')),command('Choose focused folder','folder-search',chooseFocus),
    ...rail.flatMap((button,index)=>button.id==='search-button'?[]:[command(`Open ${button.getAttribute('aria-label')}`,railIcons[index],()=>button.id==='files'?showFiles():showSection(button.dataset.section||button.id))]),
    command('Open Activity','activity',()=>showSection('activity')),
    command('Open System','server-cog',()=>showSection('system')),
    command('Open native routines','calendar-clock',()=>showSection('schedules')),
    ...sections.commands,
    ...state.roots.filter(root => !root.hidden&&root.available!==false).map(root => command(`Open ${root.ref==='mac'?'Mac Box':root.label}`, root.ref === 'storage' ? 'archive' : 'folder', () => navigate(root.ref, ''))),
    command('Open local recovery files', 'hard-drive', () => navigate('local', '')),
    command('New tab','plus',newTab),
    modeCommand('Search files','file-search',()=>openSearch('files'),'⌘O'),
    modeCommand('Search contents','search',()=>openSearch('search')),
    ...(filePathWorkspace()?[command('Open file by path','file',openFileByPath)]:[]),
    ...(state.section==='activity'&&state.mainConnected&&activeBoxAvailable()?[command('Find retained job by reference','history',inspectRetainedJob)]:[]),
    command('Reopen closed tab','rotate-ccw',reopenTab,'⌘⇧T'),command('Keyboard shortcuts','keyboard',()=>settings.open('shortcuts')),
    command('New note', 'square-pen', () => createEntry(false),'⌘N'), command('New folder', 'folder-plus', () => createEntry(true)),
    command('Upload files or folders to Main…','upload',()=>uploadFiles()),command('Upload progress','list-checks',uploadProgress),
    command('Check for Loom updates','download',async()=>{await api.updates({action:'check'});settings.open('updates');}),
    command('Workspace status','folder-sync',fileSyncStatus),command('Application data','database',()=>openApplicationData()),
    command('New base','list-tree',()=>createEntry(false,'base')),command('New canvas','layout-dashboard',()=>createEntry(false,'canvas')),
    command('Browse knowledge','library',()=>openKnowledge()),command('Open graph','network',openCurrentGraph),
    ...(isBoxRef(state.document?.root||state.root)?[command(state.document?'Open this file’s history':'Open folder history','history',()=>openTimeline({root:state.document?.root||state.root,path:state.document?.path||state.path}))]:[]),
    command('Zoom in','zoom-in',()=>api.zoom({action:'in'}),'⌘+'),command('Zoom out','zoom-out',()=>api.zoom({action:'out'}),'⌘−'),command('Reset interface zoom','scan',()=>api.zoom({action:'reset'}),'⌘0'),
    command('Download current folder for offline use','download',()=>downloadFolder()),
    ...(mainContentRoot(state.root)&&state.path?[command('Make working copy of current folder on Mac…','copy',()=>makeWorkingCopy(state.root,state.path))]:[]),
    ...state.roots.filter(value=>isBoxRef(value.ref)&&value.available!==false).map(value=>command(`Use ${value.label} workspace`,'folder',()=>{const section=state.section;if(section==='files')return navigate(value.ref,'');sections.hide();selectBox(value.ref);showSection(section);})),
    command('Folder download progress and pause/resume','list-checks',offlineProgress),
    command('Saved filesystem operations','archive',savedProjectOperations),
    command('Refresh view', 'refresh-cw', refreshView),
    command('Open settings','settings',()=>settings.open(),'⌘,'),
    ...themeOptions.map(theme=>command(`Theme: ${theme.name}`,'palette',()=>settings.selectTheme(theme.id))),
    command('Parent folder', 'arrow-up', () => navigate(state.root, state.path.split('/').slice(0, -1).join('/'))),
    command('Show file details', 'panel-right', details), command('Reconnect to Main', 'server', reconnect),
    command('Toggle left sidebar','panel-left',()=>toggleNavigation(),'⌘\\'),
    ...(state.document&&isMarkdown(state.document.path)?[command('Show backlinks','corner-up-left',()=>showRelations(true)),command('Show forward links','link',()=>showRelations(false))]:[]),
    ...syntaxThemes.map(theme=>command(`Syntax theme: ${theme.name}`,'palette',()=>setSyntaxTheme(theme.id))),
    command('Open local recovery folder', 'folder-input', chooseLocal),
    command('Collapse all folders', 'fold-vertical', () => { tree.cancelEmptyCreate();tree.model.collapseAll(); tree.render(); }),
    ...explorerVisibilityModes.map(mode=>command(`File filter: ${mode.name}${mode.id===state.explorerVisibility?' (current)':''}`,mode.icon,()=>setExplorerVisibility(mode.id))),
    command('Refresh expanded folders', 'refresh-cw', () => tree.refresh()),
  ];
  if (state.document) {actions.push(command('Reveal current file in tree','locate-fixed',()=>revealInTree(state.document.root,state.document.path)));actions.push(command('Close file', 'x', closeDocument)); actions.push(command('Refresh current file', 'refresh-cw', refreshView));if(editors.has(state.document))actions.push(command('Find and replace in file','search',()=>editors.get(state.document).find(),'⌘F')); }
  if(state.document&&(mainContentRoot(state.document.root)||state.document.root==='archive'))actions.push(command('Save copy to Mac…','download',()=>api.downloadFile({root:state.document.root,path:state.document.path})));
  if (state.document?.editable) {
    if(state.document.root==='mac'&&isMarkdown(state.document.path))actions.push(command('Retry local attachment imports','rotate-ccw',async()=>{const value=state.document;const items=await api.attachments({root:value.root,path:value.path,binding:value.binding_id,action:'retry-local'});editors.get(value)?.reconcileAttachments(items);notice('Local attachment imports checked. Existing files preserved.');}));
    if (isMarkdown(state.document.path)) {actions.push(command(state.document.sourceMode ? 'Live Markdown preview' : 'Markdown source', 'code-2', toggleEdit));actions.push(command('Add property','list-plus',()=>{if(state.document.sourceMode)toggleEdit();editors.get(state.document)?.addProperty();}));actions.push(command('Insert attachment…','paperclip',()=>editors.get(state.document)?.importAttachment()));actions.push(command('Insert section divider','minus',()=>editors.get(state.document)?.insertDivider()));}
    else if (visualFile(state.document)) actions.push(command(state.editing ? 'View file' : 'Edit source', 'pencil', toggleEdit));
    actions.push(command('Save local file', 'save', save, '⌘S'));
  }
  if (state.document && state.document.local_path === undefined && !state.document.root.startsWith('appdata_')&&state.document.root !== 'local' && state.document.entry.size <= 256 * 1024 ** 2) actions.push(command(state.document.pinned ? 'Allow cache eviction' : 'Keep offline', 'pin', pin));
  if (state.document) actions.push(command('File actions', 'ellipsis', () => fileActions(state.document.path, state.document.root, state.document.entry)));
  if (state.page?.has_more) actions.push(command('Load more files', 'chevrons-down', loadMore));
  if(tabs.target(-1))actions.push(command('Back','arrow-left',()=>goHistory(-1),'⌘['));
  if(tabs.target(1))actions.push(command('Forward','arrow-right',()=>goHistory(1),'⌘]'));
  return [...actions.map(value=>({...value,group:'Commands'})), ...state.entries.filter(entry=>entry.kind==='directory').map(entry => ({...command(entry.name, fileIcon(entry), () => navigate(state.root, entry.relative_path), 'folder'),group:'Folders'})), ...fileCommands().map(value=>({...value,group:'Recent and loaded files'})), ...savedProjectCommands()];
}
function renderPalette() {
  const query = $('#palette-input').value.toLowerCase();
  const source=state.paletteMode==='application-data'?state.applicationChoices||[]:state.paletteMode==='search'?state.searchResults||[]:state.paletteMode==='links'?state.linkResults||[]:state.paletteMode==='tag'?state.tagResults||[]:state.paletteMode==='files'?fileCommands():commands();
  state.paletteItems = state.paletteMode==='files' ? visibleFilenameItems(source,query)
    : state.paletteMode==='search' ? source
    : source.filter(value => `${value.label} ${value.hint}`.toLowerCase().includes(query)).slice(0,60);
  if(state.paletteMode==='files'&&(state.filenameCursor||state.filenameRestart)){
    const restart=state.filenameRestart;
    state.paletteItems.push({...modeCommand(state.filenameLoading?'Searching…':restart?'Restart filename search':'Continue filename search','chevrons-down',()=>{
      $('#palette-input').focus({preventScroll:true});
      if(restart){state.filenameResults=[];state.filenameCursor=null;state.filenameRestart=false;return loadFilenamePage();}
      return loadFilenamePage(true);
    }),disabled:Boolean(state.filenameLoading),searchAction:true});
  }
  const exact=['files','commands'].includes(state.paletteMode)?quickOpenPath($('#palette-input').value,state.roots,state.root):null;
  if(exact&&(!state.filePicker||exact.root===state.filePicker.root))state.paletteItems.unshift({...command(exact.path.split('/').pop(),'file-input',intent=>openFile(exact.path,exact.root,intent),`${rootLabel(exact.root)}/${exact.path}`),file:exact});
  state.paletteIndex = Math.max(0, Math.min(state.paletteIndex, state.paletteItems.length - 1));
  if(state.paletteItems[state.paletteIndex]?.disabled){const next=state.paletteItems.findIndex((value,index)=>index>=state.paletteIndex&&!value.disabled);state.paletteIndex=next<0?state.paletteItems.findIndex(value=>!value.disabled):next;}
  const results=[];let group;
  for(const [index,value] of state.paletteItems.entries()){
    if(value.group&&value.group!==group){const heading=node('div','palette-group',value.group);heading.setAttribute('role','presentation');results.push(heading);group=value.group;}
    const button = node('button', 'palette-result'); button.id=`palette-option-${index}`;button.tabIndex=-1;button.setAttribute('role', 'option'); button.setAttribute('aria-selected', String(index === state.paletteIndex)); button.append(icon(value.icon), node('span', '', value.label), node('small', '', value.hint));
    button.disabled=Boolean(value.disabled);if(value.disabled)button.setAttribute('aria-disabled','true');
    button.onpointermove=()=>{if(button.disabled||state.paletteIndex===index)return;state.paletteIndex=index;$('#palette-results [aria-selected=true]')?.setAttribute('aria-selected','false');button.setAttribute('aria-selected','true');$('#palette-input').setAttribute('aria-activedescendant',button.id);};
    bindNavigation(button,(intent,event)=>runPaletteItem(value,event));results.push(button);
  }
  const list=$('#palette-results'),scrollTop=list.scrollTop;
  list.replaceChildren(...results);
  list.scrollTop=scrollTop;
  $('#palette-input').setAttribute('role','combobox');$('#palette-input').setAttribute('aria-autocomplete','list');$('#palette-input').setAttribute('aria-controls','palette-results');$('#palette-input').setAttribute('aria-expanded','true');
  if(state.paletteItems[state.paletteIndex])$('#palette-input').setAttribute('aria-activedescendant',`palette-option-${state.paletteIndex}`);else $('#palette-input').removeAttribute('aria-activedescendant');
  $('#palette-hint').textContent=state.paletteMode==='search'?state.searchMessage||'Current working copies + published Main index':state.paletteMode==='files'?state.filenameMessage||'Recent and cached files':state.paletteMode==='tag'?state.tagMessage:state.paletteMode==='links'?state.linkMessage:'';
  $('#palette-hint').hidden=!$('#palette-hint').textContent;
  if (!state.paletteItems.length) $('#palette-results').append(node('p', 'empty', state.paletteMode==='search'?'No results to open':state.paletteMode==='links'||state.paletteMode==='tag'?'No known matches in this coverage':state.paletteMode==='files'?'No known files to open':'No matching files or commands'));
  icons();
}
function runPaletteItem(value,event){if(value.disabled)return;if(state.filePicker&&!value.searchAction){if(!value.file||value.file.root!==state.filePicker.root||value.file.member)return;const picker=state.filePicker;state.filePicker=null;picker.resolve(value.file.path);$('#palette').close();return;}if(!value.keepOpen)$('#palette').close();Promise.resolve().then(()=>value.run(navigationIntent(event))).catch(error=>notice(error.message));}
function palette(mode='commands') {
  if(document.querySelector('dialog[open]:not(#palette)'))return;
  state.filenameRestart=false;
  if(state.filePicker&&mode!=='files'){state.filePicker.resolve(null);state.filePicker=null;}
  clearTimeout(paletteSearchTimer);++paletteSearchSequence;api.search({cancel:true}).catch(()=>{});api.find({cancel:true}).catch(()=>{});state.filenameLoading=null;state.filenameResults=[];state.filenameCursor=null;state.filenameMessage='';state.paletteMode=mode;state.searchResults=[];state.searchMessage='';$('#palette-back').hidden=mode==='commands';$('#palette-input').placeholder=mode==='search'?'Search contents':mode==='links'?'Linked notes':mode==='tag'?'Tagged notes':mode==='files'?'Search files':'Open file or run command';$('#palette-input').setAttribute('aria-label',$('#palette-input').placeholder);$('#palette-input').value = ''; state.paletteIndex = 0;renderPaletteScopes(); renderPalette(); if(!$('#palette').open)$('#palette').showModal(); $('#palette-input').focus();
}
function renderPaletteScopes(){
  if(state.filePicker){$('#palette-kind').hidden=true;$('#palette-scope').hidden=true;return;}
  const kinds=$('#palette-kind');kinds.replaceChildren();kinds.hidden=!['files','search'].includes(state.paletteMode);
  if(!kinds.hidden)for(const [mode,label]of [['files','Files'],['search','Contents']]){const b=node('button',`palette-scope${state.paletteMode===mode?' selected':''}`,label);b.setAttribute('aria-pressed',String(state.paletteMode===mode));b.onclick=()=>{const query=$('#palette-input').value,scope=state[state.paletteMode==='files'?'fileScope':'searchScope'];openSearch(mode,scope);$('#palette-input').value=query;updatePalette();};kinds.append(b);}
  const bar=$('#palette-scope');bar.replaceChildren();bar.hidden=!['files','search'].includes(state.paletteMode);if(bar.hidden)return;
  const mode=state.paletteMode,key=mode==='files'?'fileScope':'searchScope',current=state[key]||{root:'box',path:''};state[key]=current;
  const scopes=[...(mode==='files'?[{root:'workspace',path:'',label:'Personal + Mac'}]:[]),...state.roots.filter(value=>isBoxRef(value.ref)&&value.available!==false).map(value=>({root:value.ref,path:'',label:`${value.label} · Main`})),{root:'storage',path:'',label:'Storage'},{root:'mac',path:'',label:'Box · Mac'}];
  if(mainContentRoot(state.root)&&state.path)scopes.push({root:state.root,path:state.path,label:'This folder'});
  if(!scopes.some(s=>s.root===current.root&&s.path===current.path))scopes.push({...current,label:current.path.split('/').pop()||rootLabel(current.root)});
  for(const scope of scopes){const b=node('button',`palette-scope${current.root===scope.root&&current.path===scope.path?' selected':''}`,scope.label);b.setAttribute('aria-pressed',String(current.root===scope.root&&current.path===scope.path));b.dataset.tooltip=`${rootLabel(scope.root)}/${scope.path}`;b.onclick=()=>{state[key]={root:scope.root,path:scope.path};renderPaletteScopes();updatePalette();$('#palette-input').focus();};bar.append(b);}
}
async function loadFilenamePage(more=false){
  const sequence=paletteSearchSequence,query=$('#palette-input').value.trim(),scope=state.fileScope;
  if(query.length<2||state.filenameLoading||!scope)return;
  const owner=scope.root==='workspace'?{root:'box',path:''}:scope;
  const boxId=currentBoxID(owner.root), cursor=more?state.filenameCursor:undefined;
  const current=()=>sequence===paletteSearchSequence&&$('#palette').open&&boxId===currentBoxID(owner.root);
  const previousIndex=state.paletteIndex;
  const loading=Symbol();state.filenameLoading=loading;state.filenameMessage='Searching filenames…';renderPalette();
  try{
    const page=await api.find({...owner,query,cursor});
    if(!current())return;
    state.filenameCursor=page.next_cursor;state.filenameRestart=Boolean(page.restart_required);
    if(page.restart_required){state.filenameMessage=page.notice;return;}
    const known=new Map(state.filenameResults.map(entry=>[JSON.stringify([entry.root,entry.relative_path]),entry]));
    for(const entry of page.entries||[])if(entry.kind==='file'){
      known.set(JSON.stringify([owner.root,entry.relative_path]),{...entry,root:owner.root,box_id:boxId});
    }
    state.filenameResults=[...known.values()];
    const count=state.filenameResults.filter(entry=>!entry.cached).length;
    const scopeLabel=[rootLabel(owner.root),owner.path].filter(Boolean).join('/');
    const coverage=page.has_more?'More folders remain':page.notice||(page.coverage==='complete'?'Filesystem search complete':'Limited coverage. Try a narrower folder.');
    state.filenameMessage=`${count?`${count} filename matches`:page.has_more?'No filename matches so far':'No filename matches in this coverage'} · ${scopeLabel} · ${coverage}`;
    if(!more&&scope.root==='workspace'){
      renderPalette();
      const mac=await api.find({root:'mac',path:'',query,phase:'known'}).catch(()=>null);
      if(!current())return;
      state.filenameResults.push(...(mac?.entries||[]).map(entry=>({...entry,root:'mac',cached:true})));
    }
  }catch(error){if(current())state.filenameMessage=error.message;}
  finally{if(state.filenameLoading===loading){state.filenameLoading=null;if(current()){
    if(more)state.paletteIndex=previousIndex;
    renderPalette();
  }}}
}
function updatePalette(){
  state.paletteIndex=0;clearTimeout(paletteSearchTimer);const sequence=++paletteSearchSequence;
  api.search({cancel:true}).catch(()=>{});
  if(state.paletteMode==='files'){
    state.filenameRestart=false;
    api.find({cancel:true}).catch(()=>{});state.filenameLoading=null;state.filenameResults=[];state.filenameCursor=null;state.filenameMessage='';renderPalette();$('#palette-results').scrollTop=0;
    if($('#palette-input').value.trim().length>=2&&!quickOpenPath($('#palette-input').value,state.roots,state.root))paletteSearchTimer=setTimeout(()=>loadFilenamePage(),200);return;
  }
  if(state.paletteMode!=='search')return renderPalette();
  const query=$('#palette-input').value.trim(),scope=state.searchScope||{root:'box',path:''};state.searchResults=[];state.searchMessage=query.length<2?'Enter at least two characters':'Searching current working copies…';renderPalette();
  if(query.length<2)return;
  paletteSearchTimer=setTimeout(async()=>{
    const current=()=>sequence===paletteSearchSequence&&$('#palette').open;
    const groups={working:'Current working copies',metadata:'File metadata',filename:'Current filenames',indexed:'Published Main text'};
    const renderHits=hits=>{state.searchResults=hits.map(hit=>({...command(hit.name,'file-search',intent=>openSearchHit(hit,scope.root,intent,openFile),`${hit.relative_path}${hit.excerpt?' · '+hit.excerpt:''}`),group:groups[hit.origin]}));};
    let working=[];
    try{const local=await api.search({...scope,query,phase:'local'});if(!current())return;working=local.results||[];renderHits(working);state.searchMessage=`${working.length} local matches${scope.root==='mac'?' · Known working copies only':' · Searching published Main index…'}`;renderPalette();
      if(scope.root==='mac')return;
      const result=await api.search({...scope,query,phase:'indexed'});if(!current())return;
      const hits=mergeSearchHits(working,result.results||[]);renderHits(hits);state.searchMessage=`${hits.length} matches shown · ${result.ms} ms · ${result.notice}`;renderPalette();
    }catch(error){if(current()){state.searchMessage=`${working.length} local matches · Main index: ${error.message}`;renderPalette();}}
  },180);
}
async function closeTab(id) {
  stashDocument(); await flushDraft(); const page=tabs.page(id),current=page?.kind==='file'?tabs.get(page.root,page.path,page.member,page.box_id):null,wasActive=id===tabs.activeTab;
  if (current&&current.box_id===currentBoxID(current.root)) {
    if (!await saver.save(current)) { notice('The draft remains open. Resolve the save issue before closing it.'); return; }
  } else if(current?.dirty) await saver.preserve([current]);
  const next=tabs.close(id);macWatch.syncTabs();if(wasActive){if(next)return showPage(next,{tab:tabs.activeTab,record:false});return newTab();}
  renderTabs();pruneEditors();tree.render();renderDetails();
}
async function closeDocument() { return closeTab(tabs.activeTab); }
function toggleEdit() {
  if (!state.document||state.document.deleted) return;
  stashDocument();
  if (isMarkdown(state.document.path)) state.document.sourceMode = !state.document.sourceMode;
  else if (visualFile(state.document)) { state.editing = !state.editing; state.document.editing = state.editing; }
  renderDocument();
}
async function pin() { try { const value = state.document; $('#pin').disabled = true; const result = await api.pin({ root: value.root, path: value.path, value: !value.pinned }); value.pinned = result.pinned; value.mode = 'cached'; renderDocument(); await renderDetails(); } catch (error) { notice(error.message); } finally { if (state.document) $('#pin').disabled = state.document.entry.size > 256 * 1024 ** 2; } }
async function chooseLocal() { try { await closeDocument(); const result = await api.chooseLocal(); if (result) { tree.model.resetRoot('local'); state.roots[0] = result; await navigate('local', ''); } } catch (error) { notice(error.message); } }
async function reconnect() {
  connection(false, 'Connecting to Main');
  try {
    state.roots = await api.connect();
    connection(true);
    renderRoots();
    if(state.section==='tasks')return;
    if(state.section==='system')void sections.show('system',{refresh:true});
    else if(state.section!=='files'){
      if(sections.section==='files'||!activeBoxAvailable())showSection(state.section);
      else if(state.section==='activity')void sections.show('activity',{refresh:true});
    }
  } catch (error) { connection(false); notice(error.message); }
}
async function refreshView(){
  if (state.section === 'tasks') return work.refresh();
  try{
    if(state.section!=='files'){
      if(sections.section==='files'||state.section!=='system'&&!activeBoxAvailable())return showSection(state.section);
      return sections.show(sections.section,{ref:sections.ref,refresh:true});
    }
    if(state.filesView==='unavailable')return $('#unavailable-retry').onclick?.();
    const current=state.document,sequence=state.sequence;await tree.refresh().catch(error=>notice(error.message));
    if(sequence!==state.sequence||state.section!=='files')return;
    if(current&&state.document===current)return openFile(current.path,current.root,{refresh:true,sessionPage:tabs.page(),member:current.member});
    if(state.filesView==='directory')return navigate(state.root,state.path,{refresh:true,sessionPage:tabs.page()});
    if((await api.state()).connectionState!=='connected')await reconnect();
  }catch(error){notice(error.message);}
}

$('#palette-button').onclick = ()=>palette(); $('#palette-close').onclick = () => $('#palette').close();$('#palette-back').onclick=()=>palette();
let backdropStart=false;
$('#palette').addEventListener('pointerdown',event=>{const rect=$('#palette').getBoundingClientRect();backdropStart=event.target===$('#palette')&&(event.clientX<rect.left||event.clientX>rect.right||event.clientY<rect.top||event.clientY>rect.bottom);});
$('#palette').addEventListener('click',event=>{const rect=$('#palette').getBoundingClientRect();if(backdropStart&&event.target===$('#palette')&&(event.clientX<rect.left||event.clientX>rect.right||event.clientY<rect.top||event.clientY>rect.bottom))$('#palette').close();backdropStart=false;});
$('#palette').addEventListener('close',()=>{if(state.filePicker){state.filePicker.resolve(null);state.filePicker=null;}clearTimeout(paletteSearchTimer);++paletteSearchSequence;api.find({cancel:true}).catch(()=>{});api.search({cancel:true}).catch(()=>{});$('#palette-input').setAttribute('aria-expanded','false');$('#palette-input').removeAttribute('aria-activedescendant');});
document.addEventListener('pointerdown',()=>{++contextSequence;},true);
$('#connection-button').onclick = fileSyncStatus;
$('#availability').onclick = fileSyncStatus; $('#refresh').onclick = refreshView;
$('#explorer-global').onclick=()=>changeExplorer('explorer').catch(e=>notice(e.message));$('#explorer-focus').onclick=()=>changeExplorer('focus').catch(e=>notice(e.message));$('#explorer-scope').onclick=()=>chooseFocus().catch(e=>notice(e.message));
$('#explorer-knowledge').onclick=()=>{state.sidebarKnowledge=true;knowledgeNavigation();openKnowledge().catch(e=>notice(e.message));};
$('#search-button').onclick=()=>openSearch('files');
$('#settings-button').onclick=()=>settings.open();
$('#update-button').onclick=()=>settings.open('updates');
function updateIndicator(value){const b=$('#update-button');b.hidden=!value.available||!['available','downloading','ready'].includes(value.state);b.dataset.tooltip=value.available?`Loom ${value.available.version} · ${value.state}`:'Loom update';b.setAttribute('aria-label',b.dataset.tooltip);}
api.updates?.({action:'status'}).then(updateIndicator).catch(()=>{});
$('#status-links').onclick=()=>showRelations();$('#status-backlinks').onclick=()=>showRelations(true);
$('#status-properties').onclick=()=>{if(state.document?.sourceMode)toggleEdit();const editor=editors.get(state.document);if(editor){editor.view.scrollDOM.scrollTop=0;editor.view.dom.querySelector('.property-input')?.focus();}};
const resizeHandle=$('#navigation-resize');let dragPointer=null;
resizeHandle.onpointerdown=event=>{if(event.button!==0)return;event.preventDefault();resizeHandle.focus({preventScroll:true});dragPointer=event.pointerId;resizeHandle.setPointerCapture(event.pointerId);document.body.classList.add('resizing-sidebar');};
resizeHandle.onpointermove=event=>{if(event.pointerId===dragPointer)resizeSidebar(sidebarWidth(event.clientX-44,innerWidth,document.body.classList.contains('details-open')?parseFloat(getComputedStyle(document.body).getPropertyValue('--details-width')):0),true);};
const endResize=()=>{dragPointer=null;document.body.classList.remove('resizing-sidebar');};resizeHandle.onpointerup=endResize;resizeHandle.onpointercancel=endResize;resizeHandle.onlostpointercapture=endResize;
resizeHandle.onkeydown=event=>{const bounds=sidebarBounds(innerWidth,document.body.classList.contains('details-open')?parseFloat(getComputedStyle(document.body).getPropertyValue('--details-width')):0),current=Number(resizeHandle.getAttribute('aria-valuenow'));const value=event.key==='ArrowLeft'?current-16:event.key==='ArrowRight'?current+16:event.key==='Home'?bounds.min:event.key==='End'?bounds.max:null;if(value!==null){event.preventDefault();resizeSidebar(sidebarWidth(value,innerWidth,document.body.classList.contains('details-open')?parseFloat(getComputedStyle(document.body).getPropertyValue('--details-width')):0),true);}};
window.addEventListener('resize',()=>resizeSidebar());
$('#navigation-toggle').onclick=()=>toggleNavigation();$('#new-tab').onclick=()=>newTab().catch(e=>notice(e.message));
$('#details-toggle').onclick = details; $('#details-close').onclick = details;
$('#up').onclick = () => navigate(state.root, state.path.split('/').slice(0, -1).join('/'));
$('#back').onclick = () => goHistory(-1).catch(error=>notice(error.message));$('#forward').onclick=()=>goHistory(1).catch(error=>notice(error.message));
$('#files').onclick = () => showFiles().catch(error=>notice(error.message));
document.querySelectorAll('[data-section]').forEach(button => { button.onclick = () => showSection(button.dataset.section); });
$('#new-note').onclick = () => createEntry(false); $('#new-folder').onclick = () => createEntry(true); $('#search-files').onclick = () => openSearch('search');
$('#empty-new-note').onclick=()=>createEntry(false);$('#empty-new-canvas').onclick=()=>createEntry(false,'canvas');$('#empty-go-file').onclick=()=>openSearch('files');
$('#empty-new-base').onclick=()=>createEntry(false,'base');
$('#file-actions').onclick = () => fileActions(state.document.path, state.document.root, state.document.entry);
$('#collapse-tree').onclick = () => { tree.cancelEmptyCreate();tree.model.collapseAll(); tree.render(); };
$('#hide-readme-agents').onclick = toggleExplorerVisibility;
$('#edit').onclick = toggleEdit; $('#save').onclick = save; $('#pin').onclick = pin;
async function loadMore() {
  const {root,path,page:previous,sequence}=state;
  try {
    const page=await api.list({root,path,cursor:previous.next_cursor});
    if(root.startsWith('appdata_')&&(sequence!==state.sequence||previous!==state.page))return;
    state.entries.push(...page.entries);state.page=page;renderEntries();annotate(state.root,page.entries);
  } catch(error) { notice(error.message); }
}
$('#load-more').onclick = loadMore;
$('#palette-input').oninput = updatePalette;
$('#palette-input').onkeydown = event => {
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') { event.preventDefault();const step=event.key==='ArrowDown'?1:-1;let index=state.paletteIndex+step;while(state.paletteItems[index]?.disabled)index+=step;if(index>=0&&index<state.paletteItems.length)state.paletteIndex=index;renderPalette();$('#palette-results [aria-selected=true]')?.scrollIntoView({block:'nearest'}); }
  if (event.key === 'Enter' && state.paletteItems[state.paletteIndex]) {event.preventDefault();runPaletteItem(state.paletteItems[state.paletteIndex],event);}
};
$('#entries').onkeydown = event => {
  const entries=visibleExplorerEntries(state.entries,state.explorerVisibility);
  if (event.key === 'ArrowDown' || event.key === 'ArrowUp') { event.preventDefault(); state.selected = Math.max(0, Math.min(entries.length - 1, state.selected + (event.key === 'ArrowDown' ? 1 : -1))); renderEntries(); $('#entries [aria-selected=true]')?.scrollIntoView({ block: 'nearest' }); }
  if (event.key === 'Enter' && entries[state.selected]) { const value = entries[state.selected]; value.kind === 'directory' ? navigate(value.root_ref||state.root, value.relative_path) : openFile(value.relative_path,state.root,{member:value.member}); }
};
document.addEventListener('keydown',event=>{
  if(!document.querySelector('dialog[open]')&&state.section==='files'){
    const key=event.key.toLowerCase(),mod=event.metaKey||event.ctrlKey;let run;
    if(mod&&event.shiftKey&&!event.altKey&&key==='t')run=reopenTab;
    else if(event.ctrlKey&&!event.metaKey&&key==='tab')run=()=>cycleTabs(event.shiftKey?-1:1);
    else if(mod&&event.altKey&&(key==='arrowleft'||key==='arrowright'))run=()=>cycleTabs(key==='arrowleft'?-1:1);
    if(run){event.preventDefault();event.stopPropagation();Promise.resolve(run()).catch(e=>notice(e.message));return;}
  }
  if(!(event.metaKey||event.ctrlKey)||event.altKey||event.shiftKey)return;
  const key=event.key.toLowerCase();
  if(key==='f'&&state.section==='files'&&state.document?.kind==='pdf'){event.preventDefault();activeVisual?.toggleFind(true);return;}
  if($('#action-dialog').open)return;
  if(key===','){event.preventDefault();if($('#palette').open)$('#palette').close();settings.open();return;}
  if($('#settings-dialog').open)return;
  if($('#palette').open&&key!=='p')return;
  const run=key==='p'?()=>$('#palette').open?$('#palette').close():palette()
    :key==='o'?()=>openSearch('files'):key==='n'?()=>createEntry(false):key==='t'?newTab:key==='\\'?()=>toggleNavigation()
    :key==='['?()=>goHistory(-1):key===']'?()=>goHistory(1):key==='w'&&state.section==='files'?closeDocument:null;
  if(!run)return;
  event.preventDefault();event.stopPropagation();Promise.resolve(run()).catch(error=>notice(error.message));
},true);
document.addEventListener('keydown', event => {
  if (event.defaultPrevented) return;
  if($('#action-dialog').open||$('#palette').open||$('#settings-dialog').open)return;
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 's') { event.preventDefault(); save(); }
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'w' && state.section === 'files' && state.document) { event.preventDefault(); closeDocument(); }
  if (event.key === 'Escape' && !$('#palette').open && state.document && !state.editing) closeDocument();
});
api.onEvent(event => {
  if (event.type==='inbox-reveal') void revealCapture(event).catch(error=>notice(error.message));
  if(event.type==='connection'&&event.state==='connected'&&state.document)editors.get(state.document)?.refreshAttachments();
  if(event.type==='attachments-changed')for(const value of tabs.items.values())if(value.root===event.root&&value.binding_id===event.binding_id){const editor=editors.get(value);if(editor)api.attachments({root:value.root,path:value.path,binding:value.binding_id,action:'list'}).then(items=>editor.reconcileAttachments(items)).catch(()=>{});}
  if(event.type==='asset-sync'&&/\.(png|jpe?g|gif|webp|avif|bmp|pdf)$/i.test(event.path||'')&&state.document?.root===event.root)editors.get(state.document)?.refreshAttachments();
  if(event.type==='interface-zoom'){document.documentElement.style.setProperty('--app-zoom',String(event.factor));settings.zoomChanged(event);if(event.error)notice('Zoom changed for this session; the preference could not be saved.');}
  if(event.type==='mac-path'){
    const from = event.deleted ? event.path : event.previousPath;
    for (const value of tabs.items.values()) if (value.root === 'mac' && (value.path === from || value.path.startsWith(from + '/'))) macWatch.invalidate(value);
    stashDocument();
    if(event.deleted){
      for(const value of tabs.items.values())if(value.root==='mac'&&(value.path===event.path||value.path.startsWith(event.path+'/'))){value.deleted=true;value.editable=false;editors.get(value)?.configure(value.path,false,Boolean(value.sourceMode));}
      acceptedRemoval('mac',event.path);
    }else{
      explorerFocus.moved('mac',event.previousPath,event.path);
      if(!tabs.move('mac',event.previousPath,event.path,event.path))notice('The Mac move completed. Both open versions are preserved; reopen the current path.');
      if(state.root==='mac'&&(state.path===event.previousPath||state.path.startsWith(event.previousPath+'/')))state.path=event.path+state.path.slice(event.previousPath.length);
      if(state.document?.root==='mac')renderDocument();
    }
    if(event.draftRecoveryNeeded)notice('The Mac move completed. Existing drafts at both paths are preserved for review.');
    renderTabs();if(state.document)renderAvailability(state.document);return;
  }
  if(event.type==='roots-changed'){api.state().then(snapshot=>{
    const scope=state.paletteMode==='files'?state.fileScope:state.searchScope;
    const ref=scope?.root==='workspace'?'box':scope?.root,before=fileRoot(ref),after=snapshot.roots.find(root=>root.ref===ref);
    const activeSection=state.section;
    const dashboardRoot=activeSection==='system'?sections.healthBox:activeSection==='activity'?state.activeBox:undefined;
    const previousBinding=dashboardRoot&&currentBoxBinding(dashboardRoot);
    state.roots=snapshot.roots;explorerWatchSignature='';renderRoots();
    if(dashboardRoot&&currentBoxBinding(dashboardRoot)!==previousBinding)showSection(activeSection);
    if($('#palette').open&&['files','search'].includes(state.paletteMode)&&ref&&(!after||after.available===false||
      before?.box_id!==after.box_id||before?.box_key!==after.box_key||before?.source_path!==after.source_path)){
      clearTimeout(paletteSearchTimer);++paletteSearchSequence;api.search({cancel:true}).catch(()=>{});api.find({cancel:true}).catch(()=>{});
      state.searchResults=[];state.filenameResults=[];state.filenameCursor=null;state.filenameRestart=false;state.filenameLoading=null;
      state.searchMessage=state.filenameMessage='Search scope changed. Run the search again.';renderPalette();
    }
  }).catch(error=>notice(error.message));}
  if(event.type==='retained-move'){
    for(const value of tabs.items.values())if(value.root==='storage'&&(value.path===event.from||value.path.startsWith(event.from+'/'))){value.mainMovedTo=event.to+value.path.slice(event.from.length);value.writeQualification=`Main location: Storage/${value.mainMovedTo}. This preview and any offline copy are preserved.`;}
    if(state.document)renderAvailability(state.document);
  }
  if(event.type==='workspace-path'&&event.kind==='retain_child'&&event.state==='complete'){
    for(const value of tabs.items.values())if(value.root===(event.from_root||'box')&&(value.path===event.source||value.path.startsWith(event.source+'/'))){value.editable=false;value.mainMovedTo=event.destination+value.path.slice(event.source.length);value.writeQualification=`Retained in Storage/${value.mainMovedTo}. This local copy and its history are preserved.`;editors.get(value)?.configure(value.path,false,Boolean(value.sourceMode));}
    if(state.document)renderAvailability(state.document);
  }
  if(event.type==='project-lifecycle'){
    for(const value of tabs.items.values())if(value.root===(event.root||'box')&&(value.path===event.boxPath||value.path.startsWith(event.boxPath+'/'))){
      const readOnly=['submitted','needs_review'].includes(event.state)||event.state==='complete'&&event.operation==='archive';
      if(readOnly){value.lifecycleEditable??=value.editable;value.editable=false;editors.get(value)?.configure(value.path,false,Boolean(value.sourceMode));}
      else if(event.state==='rejected'&&value.lifecycleEditable!==undefined){value.editable=value.lifecycleEditable;delete value.lifecycleEditable;editors.get(value)?.configure(value.path,value.editable,Boolean(value.sourceMode));}
    }
    if(state.document)renderAvailability(state.document);
  }
  if(event.type==='app-update'){updateIndicator(event);if($('#settings-dialog').open&&settings.category==='updates')settings.renderCategory();return;}
  if(event.type==='asset-sync'){
    if(event.previousPath&&!event.deleted)explorerFocus.moved(event.root,event.previousPath,event.path);
    const boxID=currentBoxID(event.root),existing=tabs.get(event.root,event.previousPath,undefined,boxID),active=existing&&existing===state.document;
    if(event.deleted){if(existing){existing.deleted=true;existing.editable=false;}if(active)$('#availability').textContent='Removed on Main · recovery retained';}
    else if(event.previousPath&&event.path!==event.previousPath){
      const moved=tabs.move(event.root,event.previousPath,event.path,undefined,boxID);
      if(moved){renderTabs();if(active)openFile(event.path,event.root,{refresh:true,sessionPage:tabs.page()}).catch(e=>notice(e.message));}
      else notice('Main accepted the move. An independent destination tab was preserved.');
    }
    if(event.deleted)acceptedRemoval(event.root,event.path);
    else{
      tree.model.load(event.root,event.previousPath.split('/').slice(0,-1).join('/'),{refresh:true}).then(()=>tree.render()).catch(()=>{});
    if(state.filesView==='directory'&&state.root===event.root)navigate(state.root,state.path,{refresh:true,sessionPage:tabs.page()}).catch(()=>{});
    }
    notice(event.deleted?'Removed on Main · recovery retained':'Asset moved on Main');
  }
  if(event.type==='offline-progress'&&event.state==='complete')notice(`Offline download complete · ${event.files} files · ${event.skipped} skipped`);
  if (event.type === 'palette') palette();
  if(event.type==='settings'){if($('#palette').open)$('#palette').close();settings.open();}
  if (event.type === 'connection') connection(event.state === 'connected');
  if(event.type==='dashboard-resume'&&state.section==='tasks')void work.refresh(false,true);
  if (event.type === 'note-sync') {
    const boxID=currentBoxID(event.root);
    if(event.previousPath&&event.previousPath!==event.path){
      explorerFocus.moved(event.root,event.previousPath,event.path);
      if (state.root === event.root && tabs.page()?.box_id===boxID && (state.path === event.previousPath || state.path.startsWith(`${event.previousPath}/`))) {
        state.path = event.path + state.path.slice(event.previousPath.length); breadcrumbs();
        if (state.filesView==='directory') navigate(event.root,state.path,{refresh:true,sessionPage:tabs.page()}).catch(error => notice(error.message));
      }
      const previousPath=state.document?.path,previousFormat=previousPath&&editorLanguage(previousPath);
      stashDocument();
      const moved=tabs.move(event.root,event.previousPath,event.path,event.localPath,boxID);
      if(!moved)notice('Main accepted the move. Both open drafts are preserved; reopen the moved file to reconcile them.');
      if(moved)renderTabs();
      if(moved&&state.document?.root===event.root&&state.document.path!==previousPath){
        $('#document-name').textContent=state.document.entry.name;
        renderDocument();
      }
      tree.model.load(event.root,event.previousPath.split('/').slice(0,-1).join('/'),{refresh:true}).then(()=>tree.render()).catch(()=>{});
    }
    const document=tabs.get(event.root,event.path,undefined,boxID);
    if(document&&state.document===document&&(event.contentChanged||event.deleted)){
      try{commitPropertyInput();}catch(error){notice(error.message);document.sourceChanged=true;return;}
    }
    if(document){document.pending=event.pending;document.held=event.held;document.pendingTarget=event.pendingTarget;document.localRecoveryNeeded=event.localRecoveryNeeded;}
    if(event.deleted&&document){document.deleted=true;document.editable=false;editors.get(document)?.configure(document.path,false,Boolean(document.sourceMode));if(state.document===document){$('#edit').disabled=true;$('#save').disabled=true;}}
    if(document&&state.document===document)renderAvailability(document);
    if(state.document===document&&!event.pending&&!event.held)latency(event.deleted?'Removed on Main · recovery retained':'Main accepted');
    if(event.pathAccepted&&!event.pending&&!event.localRecoveryNeeded)notice(event.deleted?'Removed on Main · recovery retained':'Move accepted on Main');
    if(event.deleted&&(event.pathAccepted||event.sourceAbsent||!event.pending&&!event.held))acceptedRemoval(event.root,event.path);
    if(event.draftRecoveryNeeded)notice('The move was accepted. Existing drafts at both paths were preserved for review.');
    if(event.contentChanged&&document){
      document.sourceChanged=true;
      if(!document.dirty) {
        const expectedText=document.text;
        readFileView('open',{root:event.root,path:event.path,box_id:boxID}).then(result=>{
          if(currentBoxID(event.root)!==boxID)return;
          if(state.document===document)commitPropertyInput();
          if(document.dirty||document.text!==expectedText)return;
          Object.assign(document,{text:result.text,base:result.base,entry:result.entry,pending:result.pending,held:result.held});
          editors.get(document)?.replaceText(document.text);visualEditors.get(document)?.replaceText(document.text);
          if(state.document===document)renderAvailability(document);
        }).catch(error=>notice(error.message));
      } else if(state.document===document)$('#availability').textContent='Main changed · local draft preserved';
    }
    annotationRequests.clear();
  }
  if(event.type==='sync-error')latency(`Sync: ${event.error}`);
  if(event.type==='source-notification'){
    annotationRequests.clear();
    tree.model.sourceChanged(event.root,event.paths||[]).then(()=>tree.render()).catch(()=>{});
  }
  if(event.type==='explorer-changed'){
    if(event.root.startsWith('appdata_')){
      void refreshApplicationFolders(event,{
        state,scopes:watchedExplorerScopes,model:tree.model,renderTree:()=>tree.render(),
        renderDirectory:page=>{
          const selected=visibleExplorerEntries(state.entries,state.explorerVisibility)[state.selected];
          state.entries=page.entries;state.page=page;
          state.selected=selected?visibleExplorerEntries(page.entries,state.explorerVisibility)
            .findIndex(entry=>entry.relative_path===selected.relative_path):-1;
          renderEntries(false);
        },
      }).catch(error=>latency(`Live folders: ${error.message}`));
      return;
    }
    tree.model.sourceChanged(event.root,event.paths||[]).then(()=>tree.render()).catch(()=>{});
    if(state.section==='files'&&state.filesView==='directory'&&state.root===event.root&&(event.paths||[]).includes(state.path))navigate(state.root,state.path,{refresh:true,sessionPage:tabs.page()});
  }
  if(event.type==='explorer-watch-status'&&(!event.root.startsWith('appdata_')||
    watchedExplorerScopes().some(scope=>scope.root===event.root)))latency(`Live folders: ${event.error}`);
  if (event.type === 'source-current' && state.document?.root === event.root && state.document?.path === event.path) {
    $('#availability').textContent = event.current ? 'Cached · current' : event.error ? 'Cached · source unverified' : 'Cached · source changed';
  }
  if (event.type === 'directory-changed') {
    if (Object.hasOwn(event, 'macContentNames')) void macWatch.refresh(event);
    tree.model.sourceChanged(event.root,[event.path]).then(()=>tree.render()).catch(()=>{});
    if(state.filesView==='directory' && state.root===event.root && state.path===event.path)navigate(state.root,state.path,{refresh:true,sessionPage:tabs.page()});
  }
  if (event.type === 'cached') {
    if (state.document?.root === event.root && state.document?.path === event.path) { state.document.mode = 'cached'; $('#availability').textContent = 'Cached'; $('#pin').disabled = false; }
    renderDetails();
  }
  if (event.type === 'cache-error') notice(`File remains available on demand; cache fill failed: ${event.error}`);
});
(async () => {
  toggleNavigation(localStorage.getItem('navigation-collapsed')==='true');renderFilesView();renderTabs();
  const snapshot = await api.state();document.documentElement.style.setProperty('--app-zoom',String(snapshot.zoomFactor||1)); state.roots = snapshot.roots;connection(snapshot.connectionState==='connected');renderRoots(); icons();
  if(retainedSession){
    tabs.restore(retainedSession);state.sidebarKnowledge=retainedSession.sidebarKnowledge;knowledgeNavigation();renderTabs();
    const keepBox=retainedSession.section!=='files',before=state.sequence;
    await showPage(tabs.page(),{tab:tabs.activeTab,record:false,keepBox});
    if(keepBox&&state.section==='files'&&state.sequence===before+1)showSection(retainedSession.section);
  }
  restoringSession=false;rememberSession();
  setDetailsOpen(localStorage.getItem('note-context-open')==='true'&&state.section==='files');resizeSidebar();
  await reconnect();
  if(explorerFocus.mode==='focus'&&explorerFocus.scope){if(!state.sidebarKnowledge&&state.section==='files')await focusFolder(explorerFocus.scope.root,explorerFocus.scope.path);}else if(activeBoxAvailable()){await tree.model.expand(state.activeBox,'');tree.render();}
})().catch(error => notice(error.message));
