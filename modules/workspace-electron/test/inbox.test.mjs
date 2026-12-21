import test from 'node:test';
import assert from 'node:assert/strict';
import {DatabaseSync} from 'node:sqlite';
import {mkdtemp,readFile,realpath,rm,writeFile} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import path from 'node:path';
import {DesktopInbox} from '../src/inbox.mjs';
import {captureLinks,prepareInline} from '../renderer/inbox-editor.js';
import {resolveTaskAttachment} from '../renderer/inbox-links.js';

test('inline references track the file, even after reordering or deleting same-name files',async()=>{
  const files=['one','two','three'].map(id=>({id,name:'pic.png'}));
  const content='A ![[inbox:three]] B ![[inbox:one]] C';
  assert.deepEqual(prepareInline(content,files),{detached:['two'],
    renderedContent:'A ![pic.png](inbox:2) B ![pic.png](inbox:1) C'});
  const roots=[{box_id:'b',ref:'box'}], ref={box:'b',id:'message',index:1};
  const moved={path:'notes/pic.png',root:'box',revision:'rev'};
  const show=async input=>{
    assert.equal(input.id,'message');
    return {attachments:[{file:{revision:'other'}},{}],results:[{attachment:1,file:moved}]};
  };
  assert.deepEqual(await resolveTaskAttachment(roots,show,ref),moved);
  await assert.rejects(resolveTaskAttachment([],show,ref),/not available/);
  await assert.rejects(resolveTaskAttachment(roots,async()=>({}),ref),/no longer/);
});

test('capture link positions preserve surrounding text',()=>{
  const text='See https://example.org/a?draft=1, and https://example.org/a?draft=2.';
  const links=captureLinks(text);
  assert.equal(links.length,2);
  const {start,raw,label}=links[1];
  assert.equal(label,'example.org/a');
  assert.equal(text.slice(0,start)+text.slice(start+raw.length),'See https://example.org/a?draft=1, and .');
  assert.deepEqual(captureLinks('file:///private javascript:example https://'),[]);
});

test('Inbox retains three offline sends across reopen and reuses a lost acknowledgement', async t => {
  const temp=await realpath(await mkdtemp(path.join(tmpdir(),'loom-inbox-')));
  const db=new DatabaseSync(path.join(temp,'outbox.sqlite'));
  t.after(async()=>{db.close();await rm(temp,{recursive:true});});
  const staging=path.join(temp,'staging');
  const root='box', box_id='box_fixture';
  const binding={root,box_id};
  const boxes={identity(actual,box){
    if(actual!==root||box!==box_id)throw Error('Different Box.');
    return binding;
  }};
  const files=new Map();
  const uploads={
    get(id){if(!files.has(id))throw Error('Unknown upload');return files.get(id);},
    async enqueueAttachment(row){
      const id='desktop_upload_'+row.id;
      const item={id,state:'accepted',path:row.destination,bytes:await readFile(row.stagePath,'utf8')};
      files.set(id,item);
      return item;
    },
    async pump(){},
  };
  let online=false, loseReply=true;
  const accepted=new Map(), transmitted=[];
  const remote={
    host:'fixture',remoteSocket:'/fixture',
    async json(action){assert.equal(action,'note');return {data:{exists:true}};},
    async api(route,_query,{body}){
      assert.equal(route,'/v1/inbox');
      assert.deepEqual({root:body.root,box_id:body.box_id},binding);
      assert.ok(body.uploads.every(id=>files.has(id)));
      transmitted.push(body);
      if(accepted.has(body.id))assert.deepEqual(accepted.get(body.id),body);
      else accepted.set(body.id,body);
      if(loseReply){loseReply=false;throw Error('Connection interrupted after Main accepted the send.');}
      return {data:{id:body.id,box_id}};
    }
  };
  const make=()=>new DesktopInbox({db,remote,uploads,boxes,staging,connected:()=>online,changed:()=>{}});
  const photo=path.join(temp,'image.png'),pdf=path.join(temp,'example.pdf');
  await writeFile(photo,'synthetic image');
  await writeFile(pdf,'synthetic PDF');
  let inbox=make();
  await inbox.stage({source:photo});
  inbox.queue({...binding,content:'The image',taskTitle:''});
  await inbox.stage({source:pdf});
  inbox.queue({...binding,content:'',taskTitle:''});
  inbox.queue({...binding,content:'Private task context',taskTitle:'Shared title',task:true});
  assert.equal(accepted.size,0);

  inbox=make();
  assert.equal(inbox.rows().length,3);
  online=true;
  await inbox.pump();
  assert.equal(accepted.size,3);
  assert.equal(inbox.rows().length,1);
  await inbox.pump(true);
  assert.equal(inbox.rows().length,0);
  assert.equal(files.size,2);
  assert.equal(transmitted.length,4);
  assert.equal(transmitted[0].id,transmitted[3].id);
  assert.deepEqual([...files.values()].map(item=>item.path.split('/').pop()),['image.png','example.pdf']);
  assert.deepEqual([...accepted.values()].filter(item=>item.task_title).map(item=>item.task_title),['Shared title']);
  assert.ok([...accepted.values()].every(item=>!item.share_task_body));

  online=false;
  await inbox.stage({source:photo});
  const position={anchor:3,head:5,scroll:28,top:1,offset:2,split:true};
  inbox.saveDraft({...binding,content:'Private note',taskTitle:'',position});
  await inbox.stage({source:photo},true);
  const {attachments}=await inbox.stage({source:pdf},true);
  const content='Read ![[inbox:'+attachments[1].id+']] tonight';
  const fields={...binding,content,taskSheet:true,task:true,taskTitle:'Review',...prepareInline(content,attachments)};
  inbox.saveDraft(fields);
  inbox=make();
  assert.deepEqual(inbox.draft(true).detached,[attachments[0].id]);
  assert.equal(inbox.rows().length,0);
  inbox.queue({...fields,shareTaskBody:true});
  online=true;
  await inbox.pump();
  assert.equal(inbox.publicDraft().content,'Private note');
  assert.deepEqual(inbox.publicDraft().position,position);
  assert.equal(inbox.publicDraft().attachments.length,1);
  assert.equal(transmitted.at(-1).share_task_body,true);
  assert.equal(transmitted.at(-1).content,'Read ![example.pdf](inbox:1) tonight');
  assert.deepEqual(transmitted.at(-1).uploads,['desktop_upload_'+attachments[1].id]);
});
