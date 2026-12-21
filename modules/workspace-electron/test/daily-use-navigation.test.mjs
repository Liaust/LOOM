import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdir,mkdtemp,readFile,rename,rm,writeFile} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import path from 'node:path';
import {exactFileLocation,openExactFile} from '../src/exact-file-location.mjs';
import {BoxRoots} from '../src/box-roots.mjs';
import {WorkspaceHistory} from '../src/history.mjs';
import {Operations} from '../src/operations.mjs';
import {DocumentTabs} from '../renderer/tabs.js';
import {DocumentSaver} from '../renderer/document-saver.js';
import {workspaceSession} from '../src/session-state.mjs';
import {draftFor,retargetDrafts,storeDraft} from '../src/path-drafts.mjs';
import {boxReadError,fileReadIssue,verifyFileBox} from '../src/file-read-status.mjs';
import {Tabs as PhoneTabs,restoredDrawerRoot} from '../../workspace-mobile/renderer/model.mjs';
import {validTarget} from '../../loom-work/model.js';

const box = {ref:'box:fixture',box_id:'fixture',box_key:'fixture',label:'Fixture',writable:true,source_path:'/fixture/work'};

test('exact paths stay in the selected workspace without a same-name or ancestor fallback', async () => {
  assert.deepEqual(exactFileLocation('/fixture/work/Reports/One.md',box),{root:box.ref,path:'Reports/One.md'});
  assert.deepEqual(exactFileLocation('Reports/One.md',box),{root:box.ref,path:'Reports/One.md'});
  const granted = {...box,path:'Reports'};
  assert.deepEqual(exactFileLocation('/fixture/work/Reports/One.md',granted),{root:box.ref,path:'Reports/One.md'});
  assert.throws(()=>exactFileLocation('Reports-old/One.md',granted),/outside the folder granted/);
  for(const input of ['/fixture/work-other/One.md','/fixture/work/../One.md','Reports//One.md','Reports/./One.md','One.md\nTwo.md']){
    assert.throws(()=>exactFileLocation(input,box));
  }
  let current=box,opened=false;
  await assert.rejects(openExactFile({currentWorkspace:()=>current,prompt:async()=>{
    current={...box,box_key:'replacement'};
    return {path:'Reports/One.md'};
  },open:()=>{opened=true;}}),/workspace changed/);
  assert.equal(opened,false);
});

test('a saved result can be opened by either client and its exact file and job receipts are scoped', async t => {
  const directory=await mkdtemp(path.join(tmpdir(),'loom-daily-use-'));
  t.after(()=>rm(directory,{recursive:true,force:true}));
  const workspace={...box,source_path:directory};
  const relative='Reports/Field study.md',absolute=path.join(directory,relative);
  await mkdir(path.dirname(absolute));
  await writeFile(absolute,'# Field study\n');
  const terminal={space:'space-1',tab:'tab-1',pane:'pane-1',terminal:'main/fixture',machine:'main'};
  const spaces=[{id:terminal.space,active:true,machine:'main',tabs:[{id:terminal.tab,active:true}]}];
  const machines=[{name:'main',layout:'ready'}];
  assert.ok(validTarget(terminal,spaces,[terminal],machines));
  const desktop=new DocumentTabs(),phone=new PhoneTabs();
  desktop.open({root:box.ref,path:'Draft.md',text:'Pending text',dirty:true});
  phone.open('Draft.md',false,box.ref);
  const navigate=open=>openExactFile({currentWorkspace:()=>workspace,prompt:async label=>{
    assert.equal(label,'Fixture');return {path:absolute};
  },open});
  await navigate(async(root,file)=>desktop.open({root,path:file,text:await readFile(path.join(directory,file),'utf8')},{newTab:true}));
  await navigate((root,file)=>phone.open(file,true,root));
  assert.equal(desktop.page().path,relative);
  assert.equal(desktop.get(box.ref,'Draft.md').text,'Pending text');
  assert.deepEqual(phone.currentResource,{root:box.ref,path:relative});
  assert.equal(phone.items[0].history.at(-1).path,'Draft.md');

  const receipt={id:'fixture_edit',root:box.ref,path:relative,state:'accepted'};
  const history=new WorkspaceHistory({json:async(endpoint,query)=>{
    assert.equal(endpoint,'history');assert.equal(query.root,box.ref);assert.equal(query.path,relative);
    return {data:{items:[receipt]}};
  }},{pendingHistory:()=>[]},{remember:()=>{}});
  assert.deepEqual((await history.read({root:desktop.page().root,path:desktop.page().path})).items,[receipt]);

  const thread='00000000-0000-4000-8000-000000000007';
  const operations=new Operations({api:async(route,query)=>{
    assert.equal(route,'/v1/jobs/fixture_job');assert.equal(query.box_id,'fixture');
    return {data:{job:{job_id:'fixture_job',status:'succeeded'},outputs:[{output_key:'thread_id',value_json:thread}]}};
  }},{boxes:new BoxRoots([box])});
  const detail=await operations.inspect({kind:'activity',owner:'jobs',box:box.ref,ref:'fixture_job',evidence:true});
  assert.match(detail.summary,/succeeded/);
  assert.deepEqual(detail.links,[{name:'Open saved Codex conversation',url:`codex://threads/${thread}`}]);
  assert.equal(validTarget(terminal,spaces,[{...terminal,terminal:'main/another'}],machines),false);
});

test('cold reopen follows an accepted folder move and retains unsent work in its original Box', async t => {
  const directory=await mkdtemp(path.join(tmpdir(),'loom-daily-reopen-'));
  t.after(()=>rm(directory,{recursive:true,force:true}));
  const first={...box,ref:'box',source_path:path.join(directory,'first')};
  const second={...box,ref:'box:other',box_id:'other',box_key:'other',source_path:path.join(directory,'second')};
  const original='Drafts/Result.md', moved='Readers/Result.md';
  for(const [owner,text] of [[first,'Original saved text'],[second,'Other Box text']]){
    await mkdir(path.join(owner.source_path,'Drafts'),{recursive:true});
    await writeFile(path.join(owner.source_path,original),text);
  }
  const desktop=new DocumentTabs(), phone=new PhoneTabs(), drafts=new Map();
  let sourceWrites=0;
  const draft={root:first.ref,box_id:first.box_id,binding_id:'fixture-note',path:original,text:'Unsent text',base:'fixture-base',editable:true,dirty:true};
  desktop.open(draft);phone.open(original,false,first.ref,first.box_id);
  desktop.open({root:second.ref,box_id:second.box_id,path:original},{newTab:true,background:true});
  phone.open(original,true,second.ref,second.box_id);
  phone.active=phone.items[0].id;
  desktop.visit({kind:'timeline',root:first.ref,box_id:first.box_id,path:'Drafts',saved:{kind:'edit'}});
  const saver=new DocumentSaver({
    delay:60000,
    persist:async ({root,path,text,base,binding_id})=>storeDraft(drafts,root,path,{text,base,binding_id}),
    write:async()=>{sourceWrites++;},
  });
  await saver.persist(draft);
  saver.schedule(draft);
  await rename(path.join(first.source_path,'Drafts'),path.join(first.source_path,'Readers'));
  assert.equal(retargetDrafts(drafts,first.ref,'Drafts','Readers').moved,1);
  assert.equal(desktop.move(first.ref,'Drafts','Readers',undefined,first.box_id),true);
  phone.relocate('Drafts','Readers',first.ref,first.box_id);
  draft.text='Unsent text after move';
  await saver.preserve([...desktop.items.values()]);
  const save=(name,value)=>writeFile(path.join(directory,name),JSON.stringify(value));
  const reopen=async name=>JSON.parse(await readFile(path.join(directory,name),'utf8'));
  await Promise.all([
    save('desktop-session',workspaceSession({version:1,active:desktop.activeTab,activeBox:second.ref,section:'activity',
      tabs:[...desktop.slots].map(([id,slot])=>({id,...slot}))})),
    save('device-session',{...phone.snapshot(),viewRoot:second.ref}),
    save('desktop-drafts',[...drafts]),
  ]);
  const restoredDesktop=new DocumentTabs(), desktopSession=await reopen('desktop-session'), deviceSession=await reopen('device-session');
  restoredDesktop.restore(desktopSession);
  const restoredPhone=new PhoneTabs(deviceSession), restoredDrafts=new Map(await reopen('desktop-drafts'));
  assert.equal(desktopSession.activeBox, second.ref);
  assert.equal(desktopSession.section,'activity');
  assert.equal(restoredDesktop.page().path,'Readers');
  assert.equal(restoredDesktop.page().saved.kind,'edit');
  const file=restoredDesktop.target(-1);
  restoredDesktop.visit(file,{step:-1});
  assert.deepEqual([file.root,file.path,file.box_id],[first.ref,moved,first.box_id]);
  assert.deepEqual(restoredPhone.currentResource,{root:first.ref,path:moved,box_id:first.box_id});
  assert.equal(restoredDrawerRoot(deviceSession,restoredPhone.root),second.ref);
  verifyFileBox(file.root,file.box_id,first);
  assert.equal(draftFor(restoredDrafts,file.root,file.path,draft.binding_id).text,'Unsent text after move');
  assert.equal(sourceWrites,0);
  assert.equal(await readFile(path.join(first.source_path,moved),'utf8'),'Original saved text');
  assert.equal(await readFile(path.join(second.source_path,original),'utf8'),'Other Box text');
  assert.equal(draftFor(restoredDrafts,second.ref,original),undefined);
  assert.equal(restoredDesktop.visible()[1].page.path,original);
  assert.equal(restoredPhone.items[1].history[0].path,original);
});

test('a late read for a changed Box is unavailable and missing is reserved for definite absence', async () => {
  const expected={...box,ref:'box'};
  let owner=expected, release;
  const pending=new Promise(resolve=>release=resolve);
  const open=async()=>{
    verifyFileBox(expected.ref,expected.box_id,owner);
    const data=await pending;
    verifyFileBox(expected.ref,expected.box_id,owner);
    return data;
  };
  const late=open();
  owner={...expected,box_id:'replacement'};
  release('old Box data');
  await assert.rejects(late,{code:boxReadError});
  assert.throws(()=>verifyFileBox(expected.ref,expected.box_id,undefined),{code:boxReadError});
  assert.equal(fileReadIssue({code:boxReadError}).title,'File unavailable');
  assert.equal(fileReadIssue({code:'ECONNRESET'},'directory').title,'Folder unavailable');
  assert.equal(fileReadIssue({code:'files.note_not_found'}).title,'File not found');
  assert.equal(fileReadIssue({code:'ENOENT'},'directory').title,'Folder not found');
});
