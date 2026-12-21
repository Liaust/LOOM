import test from 'node:test';
import assert from 'node:assert/strict';
import {visibleExplorerEntries,loadExplorerVisibility,saveExplorerVisibility,explorerVisibilityModes,explorerVisibilityMode,nextExplorerVisibility} from '../renderer/explorer-visibility.js';

test('visibility preference defaults off, survives reopening and tolerates unavailable storage',()=>{
  const values=new Map(),storage={getItem:key=>values.get(key),setItem:(key,value)=>values.set(key,value)};
  assert.equal(loadExplorerVisibility(storage),'off');
  for(const mode of explorerVisibilityModes){saveExplorerVisibility(storage,mode.id);assert.equal(loadExplorerVisibility(storage),mode.id);}
  assert.equal(loadExplorerVisibility({getItem(){throw Error('unavailable');}}),'off');
  assert.throws(()=>saveExplorerVisibility(storage,'invalid'),/Unknown/);
});

test('directory projections keep canonical entries and pagination untouched',()=>{
  const entries=[{kind:'file',name:'README.md'},{kind:'file',name:'AGENTS.MD'},{kind:'file',name:'note.md'},{kind:'directory',name:'AGENTS.md'}];
  const page={entries,has_more:true,next_cursor:'next'};
  assert.deepEqual(visibleExplorerEntries(entries,'hide-guides').map(entry=>entry.name),['note.md','AGENTS.md']);
  assert.equal(page.entries,entries);assert.equal(entries.length,4);assert.equal(page.next_cursor,'next');
  assert.equal(visibleExplorerEntries(entries,'off'),entries);
});

test('three states cycle in order, and existing boolean preferences migrate without changing their meaning',()=>{
  let mode='off';for(const expected of ['hide-guides','notes','off','hide-guides']){mode=nextExplorerVisibility(mode).id;assert.equal(mode,expected);}
  assert.equal(explorerVisibilityMode('invalid').id,'off');
  const values=new Map([['explorer-hide-readme-agents','true']]),storage={getItem:k=>values.get(k),setItem:(k,v)=>values.set(k,v)};
  assert.equal(loadExplorerVisibility(storage),'hide-guides');saveExplorerVisibility(storage,'notes');assert.equal(loadExplorerVisibility(storage),'notes');
  assert.equal(values.get('explorer-hide-readme-agents'),'true');values.set('explorer-visibility-mode','broken');assert.equal(loadExplorerVisibility(storage),'off');
});

test('notes mode cumulatively hides guide files and code while retaining notes and attachments',()=>{
  const keep=['note.markdown','note.mdown','paper.PDF','image.png','photo.JPG','scan.tiff','diagram.svg','photo.heic','voice.m4a','music.mp3','clip.mov','data.CSV','data.tsv','map.canvas','table.base','report.docx','sheet.xlsx','book.epub','attachments.zip'];
  const hide=['README.md','AGENTS.MD','readme.MD','aGeNtS.md','main.py','lib.rs','Main.java','source.rb','index.tsx','index.html','style.css','data.yaml','data.yml','data.json','data.jsonl','Makefile','Dockerfile','.env','.gitignore','package-lock.json','script.sh','binary.exe','notes.md.bak','trace.log'];
  const entries=[...keep,...hide].map(name=>({kind:'file',name}));entries.push({kind:'directory',name:'code.py'},{kind:'file',name:'root.json',root_ref:'application-test'});
  assert.deepEqual(visibleExplorerEntries(entries,'notes').map(v=>v.name),[...keep,'code.py','root.json']);
  assert.equal(entries.length,keep.length+hide.length+2);
});

test('notes mode is a subset of guide filtering, including directories with guide-like names',()=>{
  const entries=['AGENTS.md','README.md','note.md','main.py','paper.pdf'].map(name=>({kind:'file',name}));entries.push({kind:'directory',name:'AGENTS.md'});
  const guides=visibleExplorerEntries(entries,'hide-guides'),notes=visibleExplorerEntries(entries,'notes');
  assert.ok(notes.every(entry=>guides.includes(entry)));assert.deepEqual(notes.map(entry=>entry.name),['note.md','paper.pdf','AGENTS.md']);
});
