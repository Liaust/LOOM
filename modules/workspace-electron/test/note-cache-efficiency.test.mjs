import test from 'node:test';
import assert from 'node:assert/strict';
import {DatabaseSync} from 'node:sqlite';
import {NoteGraph} from '../src/note-graph.mjs';
import {invalidateNoteDirectories} from '../src/note-cache-invalidation.mjs';

test('text and receipt notifications overlay metadata without another catalogue read',async()=>{
 const db=new DatabaseSync(':memory:');let calls=0;
 const record={id:'a',root:'box',path:'Notes/A.md',text:'# original',pending:false};
 const notes={db,records:new Map([[JSON.stringify(['box',record.path]),record]]),byID:new Map([['a',record]])};
 const graph=new NoteGraph(notes,{async json(){calls++;return {data:{items:[{id:'b',root:'box',path:'Notes/B.md',tags:['remote']}],coverage:'known'}};}}).init();
 await graph.catalog({root:'box',quick:true});assert.equal(calls,1);
 record.text='---\ntype: idea\n---\n[[B]] #fresh';record.pending=true;
 for(let n=0;n<8;n++){
   assert.equal(graph.noteChanged({root:'box',path:record.path,binding_id:'a',pending:n<7}),false);
   const result=await graph.catalog({root:'box',quick:true});
   assert.equal(calls,1);assert.equal(result.items.length,2);
   assert.equal(result.items.find(r=>r.path===record.path).values.type,'idea');
   assert.deepEqual(result.items.find(r=>r.path===record.path).tags,['fresh']);
 }
 assert.equal(graph.noteChanged({root:'box',path:record.path,previousPath:'Old.md',binding_id:'a'}),true);
 await graph.catalog({root:'box',quick:true});assert.equal(calls,2);
 assert.equal(graph.noteChanged({root:'box:company',path:record.path,binding_id:'a'}),true);
 db.close();
});

test('file cache invalidation touches affected parents and moved descendants only',()=>{
 const key=(root,path)=>JSON.stringify([root,path,'',false,false]);
 const cache=new Map(['Notes','Other','Notes/Moved','Notes/Moved/Child'].map(p=>[key('box',p),{}]));
 cache.set(key('box:company','Notes'),{});
 invalidateNoteDirectories(cache,{root:'box',path:'Notes/A.md'});
 assert.equal(cache.has(key('box','Notes')),false);assert.equal(cache.has(key('box','Other')),true);
 assert.equal(cache.has(key('box:company','Notes')),true);assert.equal(cache.has(key('box','Notes/Moved')),true);
 invalidateNoteDirectories(cache,{root:'box',previousPath:'Notes/Moved',path:'Archive/Moved'});
 assert.equal(cache.has(key('box','Notes/Moved')),false);assert.equal(cache.has(key('box','Notes/Moved/Child')),false);
 assert.equal(cache.has(key('box','Other')),true);assert.equal(cache.has(key('box:company','Notes')),true);
});
