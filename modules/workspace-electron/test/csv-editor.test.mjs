import test from 'node:test';
import assert from 'node:assert/strict';
import {CsvModel,csvCellRange,csvClipboardRows} from '../src/csv-model.mjs';
import {CsvEditor} from '../renderer/csv-editor.js';

test('ranges use visible row order, not a contiguous source-row interval',()=>{
  assert.deepEqual(csvCellRange([4,2,7],{row:7,column:3},{row:4,column:1}),{rows:[4,2,7],column:1,width:3});
  assert.equal(csvCellRange([4,2],{row:7,column:0},{row:4,column:0}),null);
  assert.equal(csvCellRange([],null),null);
});

test('clipboard parsing respects TSV, source dialect, quotes, empty cells and line endings',()=>{
  assert.deepEqual(csvClipboardRows('a\tb\r\nc\td\r\n',';'),[['a','b'],['c','d']]);
  assert.deepEqual(csvClipboardRows('"a\tb";"say ""yes"""\r\n"multi\r\nline";\r\n',';'),[['a\tb','say "yes"'],['multi\r\nline','']]);
  assert.deepEqual(csvClipboardRows('one|two\nthree|four','|'),[['one','two'],['three','four']]);
  assert.deepEqual(csvClipboardRows(''),[['']]);
  assert.deepEqual(csvClipboardRows('""\r\n""\r\n'),[[''],['']]);
  assert.deepEqual(csvClipboardRows('"a;b,c\td"',';'),[['a;b,c\td']]);
  for(const text of ['a\tb\nc','a,b\nc','a\t"unclosed','"unclosed'])assert.throws(()=>csvClipboardRows(text),/rectangular|CSV paste/);
  assert.throws(()=>csvClipboardRows('x'.repeat(2*1024*1024+1)),/2 MiB/);
  assert.throws(()=>csvClipboardRows('\u00e9'.repeat(1024*1024+1)),/2 MiB/);
  assert.throws(()=>csvClipboardRows(Array(1002).fill('x').join('\t')),/limit/);
});

test('rectangular edits are atomic, retain text/dialect/BOM and make one undo step',()=>{
  const source='\uFEFFname;code;note\r\nAda;001;"a\r\nb"\r\nHidden;007;keep\r\nBob;002;plain\r\n';
  const model=new CsvModel(source),before=model.snapshot();
  const values=[['003','say "yes"; =SUM(A1)'],['004','<img src=x onerror=alert(1)>\tline\nnext']];
  assert.equal(model.setRange([3,1],1,values),true);assert.equal(model.undoStack.length,1);
  assert.deepEqual(model.rows[2],['Hidden','007','keep']);
  const saved=model.text(),round=new CsvModel(saved);assert.deepEqual(round.rows,model.rows);
  assert.equal(round.delimiter,';');assert.equal(round.newline,'\r\n');assert.equal(saved.startsWith('\uFEFF'),true);assert.equal(saved.endsWith('\r\n'),true);
  assert.deepEqual(csvClipboardRows(model.copyRange({rows:[3,1],column:1,width:2}),';'),values);
  assert.equal(model.undo(),true);assert.equal(model.snapshot(),before);assert.equal(model.redo(),true);assert.deepEqual(model.rows[3].slice(1),values[0]);
  const edited=model.snapshot(),history=model.undoStack.length;
  for(const [ids,col,data]of [[[3,99],0,[['bad'],['bad']]],[[3,1],2,[['x','y'],['x','y']]],[[3,1],0,[['x'],['x','y']]],[[3,3],0,[['x'],['y']]],[[3],0,[[42]]]]){
    assert.throws(()=>model.setRange(ids,col,data));assert.equal(model.snapshot(),edited);assert.equal(model.undoStack.length,history);
  }
  assert.equal(model.setRange([3,1],1,values),false);assert.equal(model.undoStack.length,history);
});

test('single-cell copy protects literal source delimiters and missing ragged fields stay empty',()=>{
  const model=new CsvModel('name;value\nAda;literal\nBob\n');model.set(1,1,'a;b\t"quoted"\n=1+2');
  assert.deepEqual(csvClipboardRows(model.copyRange({rows:[1],column:1,width:1}),';'),[['a;b\t"quoted"\n=1+2']]);
  assert.deepEqual(csvClipboardRows(model.copyRange({rows:[2],column:0,width:2}),';'),[['Bob','']]);
  model.setRange([2],1,[['001']]);assert.deepEqual(model.rows[2],['Bob','001']);model.undo();assert.deepEqual(model.rows[2],['Bob']);
});

function element(tag){
  const attributes=new Map(),captures=new Set();
  return{tagName:tag.toUpperCase(),children:[],dataset:{},style:{},className:'',textContent:'',value:'',scrollTop:0,clientHeight:320,
    append(...nodes){for(const node of nodes){node.parentElement=this;this.children.push(node);}},
    replaceChildren(...nodes){for(const node of this.children)node.parentElement=null;this.children=[];this.append(...nodes);},
    setAttribute(name,value){attributes.set(name,String(value));},getAttribute(name){return attributes.get(name)??null;},
    addEventListener(name,fn){this[`on_${name}`]=fn;},
    contains(target){return this===target||this.children.some(node=>node.contains(target));},
    matches(selector){if(selector.startsWith('.'))return this.className.split(' ').includes(selector.slice(1));if(selector==='[data-width-column]')return this.dataset.widthColumn!==undefined;if(selector.startsWith('[aria-label='))return this.getAttribute('aria-label')===selector.slice(13,-2);return this.tagName===selector.toUpperCase();},
    querySelectorAll(selector){const choices=selector.split(',');return this.children.flatMap(node=>[...(choices.some(s=>node.matches(s))?[node]:[]),...node.querySelectorAll(selector)]);},
    querySelector(selector){return this.querySelectorAll(selector)[0]||null;},
    focus(){document.activeElement=this;this.onfocus?.();},select(){this.setSelectionRange(0,this.value.length);},setSelectionRange(start,end){this.selectionStart=start;this.selectionEnd=end;},
    setPointerCapture(id){captures.add(id);},hasPointerCapture(id){return captures.has(id);}
  };
}
const event=(extra={})=>({button:0,preventDefault(){this.defaultPrevented=true;},stopPropagation(){this.stopped=true;},...extra});
const clipboard=(text,{types=['text/plain']}={})=>event({clipboardData:{types,getData:type=>type==='text/plain'?text:'<b>HTML must not be used</b>',setData(type,value){this.written={type,value};}}});
function fixture(t,{text='name,code,note\nBob,002,keep\nHidden,007,untouched\nAda,001,keep\n',editable=true}={}){
  const old=globalThis.document,saves=[],notices=[];
  globalThis.document={createElement:element,createTextNode:text=>Object.assign(element('text'),{textContent:text}),activeElement:element('body')};
  const editor=new CsvEditor({text,editable,path:'table.csv',onChange:text=>saves.push(text),notice:text=>notices.push(text),icon:()=>element('i')});
  t.after(()=>{editor.destroy();if(old===undefined)delete globalThis.document;else globalThis.document=old;});
  return{editor,saves,notices};
}
const key=(editor,name,extra={})=>{const e=event({key:name,...extra});editor.viewport.onkeydown(e);return e;};

test('selection survives rerenders and scrolling; Shift and pointer ranges extend visibly',t=>{
  const {editor,saves}=fixture(t);editor.selectCell({row:3,column:1});editor.render();
  assert.deepEqual(editor.active,{row:3,column:1});assert.equal(document.activeElement,editor.cells.get('3:1'));
  editor.viewport.onscroll();assert.deepEqual(editor.active,{row:3,column:1});
  key(editor,'ArrowUp',{shiftKey:true});assert.deepEqual(editor.range(),{rows:[2,3],column:1,width:1});
  key(editor,'ArrowLeft',{shiftKey:true});assert.deepEqual(editor.range(),{rows:[2,3],column:0,width:2});
  assert.equal([...editor.cells.values()].filter(td=>td.getAttribute('aria-selected')==='true').length,4);
  assert.equal([...editor.cells.values()].filter(td=>td.tabIndex===0).length,1);
  editor.cells.get('1:2').onpointerdown(event());editor.cells.get('3:1').onpointerenter(event({buttons:1}));
  assert.deepEqual(editor.range(),{rows:[1,2,3],column:1,width:2});editor.viewport.onpointerup();assert.equal(editor.dragging,false);assert.equal(saves.length,0);
});

test('keyboard navigation follows sort/filter, crosses column pages and virtual rows, and exits at Tab boundaries',t=>{
  const text=Array.from({length:100},(_,r)=>Array.from({length:23},(_,c)=>`${r}:${c}`).join(',')).join('\n');
  const {editor}=fixture(t,{text,editable:false});
  editor.sort={column:0,direction:-1};editor.render();editor.selectCell({row:90,column:19});key(editor,'ArrowRight');
  assert.deepEqual(editor.active,{row:90,column:20});assert.equal(editor.columnOffset,20);assert.equal(document.activeElement,editor.cells.get('90:20'));
  editor.selectCell({row:90,column:22});key(editor,'Tab');assert.deepEqual(editor.active,{row:89,column:0});key(editor,'Tab',{shiftKey:true});assert.deepEqual(editor.active,{row:90,column:22});
  key(editor,'Enter');assert.equal(editor.active.row,89);key(editor,'Enter',{shiftKey:true});assert.equal(editor.active.row,90);
  editor.sort=null;editor.query='';editor.render();editor.selectCell({row:70,column:0},{reveal:true});assert.ok(editor.viewport.scrollTop>0);assert.equal(document.activeElement,editor.cells.get('70:0'));
  editor.selectCell({row:99,column:22},{reveal:true});assert.equal(key(editor,'Tab').defaultPrevented,undefined);
  editor.selectCell({row:1,column:0},{reveal:true});assert.equal(key(editor,'Tab',{shiftKey:true}).defaultPrevented,undefined);
  editor.query='5:0';editor.viewport.scrollTop=0;editor.render();assert.ok(editor.rowIndices.every(row=>editor.model.rows[row][0].includes('5:0')));assert.ok(editor.rowIndices.includes(editor.active.row));
});

test('edit mode keeps native text navigation, commits Tab/Enter once, and Escape cancels',t=>{
  const {editor,saves}=fixture(t);editor.selectCell({row:1,column:1});key(editor,'F2');
  let input=editor.input;assert.equal(input.value,'002');input.value='009';input.onkeydown(event({key:'ArrowLeft'}));assert.equal(editor.input,input);assert.equal(saves.length,0);
  const composing=event({key:'Enter',isComposing:true});input.onkeydown(composing);assert.equal(editor.input,input);assert.equal(composing.defaultPrevented,undefined);
  input.onkeydown(event({key:'Tab'}));assert.equal(editor.model.rows[1][1],'009');assert.deepEqual(editor.active,{row:1,column:2});assert.equal(saves.length,1);input.onblur();assert.equal(saves.length,1);
  key(editor,'x');input=editor.input;assert.equal(input.value,'x');input.value='literal\ntext';input.onkeydown(event({key:'Enter',shiftKey:true}));assert.equal(editor.input,input);
  input.onkeydown(event({key:'Enter'}));assert.equal(editor.model.rows[1][2],'literal\ntext');assert.deepEqual(editor.active,{row:2,column:2});
  key(editor,'F2');editor.input.value='discard';editor.input.onkeydown(event({key:'Escape'}));assert.equal(editor.model.rows[2][2],'untouched');assert.equal(editor.input,null);
  key(editor,'z',{ctrlKey:true});assert.equal(editor.model.rows[1][2],'keep');key(editor,'z',{metaKey:true,shiftKey:true});assert.equal(editor.model.rows[1][2],'literal\ntext');
  key(editor,'F2');editor.input.onkeydown(event({key:'Tab',shiftKey:true}));assert.deepEqual(editor.active,{row:2,column:1});
});

test('copy is quoted plain text only; paste snapshots sorted filtered destinations before edits',t=>{
  const {editor,saves,notices}=fixture(t);editor.query='keep';editor.sort={column:0,direction:1};editor.render();
  assert.deepEqual(editor.rowIndices,[3,1]);editor.selectCell({row:3,column:0});editor.selectCell({row:1,column:1},{extend:true});
  const copied=clipboard('');editor.viewport.oncopy(copied);assert.equal(copied.clipboardData.written.type,'text/plain');assert.deepEqual(csvClipboardRows(copied.clipboardData.written.value),[['Ada','001'],['Bob','002']]);
  const before=editor.model.snapshot(),pasted=clipboard('Zed\t=1+2\r\nAbel\t<img onerror=alert(1)>\r\n');editor.viewport.onpaste(pasted);
  assert.equal(pasted.defaultPrevented,true);assert.deepEqual(editor.model.rows[3],['Zed','=1+2','keep']);assert.deepEqual(editor.model.rows[1],['Abel','<img onerror=alert(1)>','keep']);
  assert.deepEqual(editor.model.rows[2],['Hidden','007','untouched']);assert.deepEqual(editor.model.rows[0],['name','code','note']);assert.equal(saves.length,1);assert.equal(notices.length,0);
  const preview=editor.cells.get('1:1').children[0];assert.equal(preview.textContent,'<img onerror=alert(1)>');assert.equal(preview.tagName,'SPAN');assert.equal(preview.children.length,0);assert.equal(preview.style.height,'21px');
  key(editor,'z',{ctrlKey:true});assert.equal(editor.model.snapshot(),before);key(editor,'z',{ctrlKey:true,shiftKey:true});assert.equal(editor.model.rows[3][1],'=1+2');
});

test('paste never reaches hidden rows when edited values remove destinations from the filter',t=>{
  const {editor}=fixture(t);editor.query='keep';editor.render();editor.selectCell({row:1,column:2});editor.paste(clipboard('changed\r\nalso changed'));
  assert.equal(editor.model.rows[1][2],'changed');assert.equal(editor.model.rows[3][2],'also changed');assert.equal(editor.model.rows[2][2],'untouched');assert.deepEqual(editor.rowIndices,[]);assert.equal(editor.range(),null);
});

test('bad rectangles, out-of-bounds and HTML-only clipboard input do not mutate or save',t=>{
  const {editor,saves,notices}=fixture(t);editor.query='keep';editor.render();editor.selectCell({row:3,column:2});
  const before=editor.model.snapshot();
  for(const text of ['a\tb','a\r\nb','a\tb\nc','a\t"unclosed']){editor.paste(clipboard(text));assert.equal(editor.model.snapshot(),before);}
  assert.equal(notices.length,4);assert.equal(saves.length,0);assert.equal(editor.model.undoStack.length,0);
  editor.paste(clipboard('overwrite',{types:['text/html']}));assert.equal(editor.model.snapshot(),before);
  key(editor,'F2');const nativePaste=clipboard('native');editor.paste(nativePaste);assert.equal(nativePaste.defaultPrevented,undefined);editor.input.onkeydown(event({key:'Escape'}));
});

test('read-only cells support selection/navigation/copy but reject typing, paste, edit and undo',t=>{
  const {editor,saves}=fixture(t,{editable:false}),before=editor.model.snapshot();key(editor,'ArrowRight');key(editor,'Enter');
  assert.deepEqual(editor.active,{row:2,column:1});key(editor,'x');key(editor,'F2');assert.equal(editor.input,undefined);
  editor.paste(clipboard('changed'));editor.edit(editor.cells.get('2:1'),2,1);key(editor,'z',{ctrlKey:true});
  const copied=clipboard('');editor.copy(copied);assert.equal(copied.clipboardData.written.value,'"007"');assert.equal(editor.model.snapshot(),before);assert.equal(saves.length,0);
});

test('grid navigation leaves header buttons and resize handles to their native keyboard handlers',t=>{
  const {editor}=fixture(t),before={...editor.active};
  for(const target of [editor.resizeHandles.get(0),editor.table.querySelector('button')]){
    const enter=key(editor,'Enter',{target});assert.equal(enter.defaultPrevented,undefined);assert.deepEqual(editor.active,before);
  }
  editor.sortButtons.get(0).focus();editor.sortButtons.get(0).onclick();assert.equal(document.activeElement,editor.sortButtons.get(0));
});

test('sort/filter remaps cannot silently expand a selected range into unrelated rows',t=>{
  const {editor}=fixture(t);editor.selectCell({row:1,column:0});editor.selectCell({row:3,column:1},{extend:true});editor.query='keep';editor.render();
  assert.deepEqual(editor.range(),{rows:[3],column:1,width:1});
  editor.query='';editor.render();editor.selectCell({row:1,column:0});editor.selectCell({row:2,column:1},{extend:true});editor.query='keep';editor.render();assert.deepEqual(editor.range(),{rows:[1],column:1,width:1});
  editor.query='';editor.sort={column:0,direction:1};editor.render();editor.selectCell({row:3,column:0});editor.selectCell({row:1,column:1},{extend:true});editor.sort=null;editor.render();assert.deepEqual(editor.range(),{rows:[1],column:1,width:1});
});

test('column sizing is bounded view-only state retained across rerenders and editing flush',t=>{
  const {editor,saves}=fixture(t),before=editor.model.snapshot();let handle=editor.resizeHandles.get(1);handle.onkeydown(event({key:'ArrowRight'}));
  assert.equal(editor.columnWidth(1),186);assert.equal(editor.cells.get('1:1').style.width,'186px');editor.render();assert.equal(editor.columnWidth(1),186);
  editor.selectCell({row:1,column:1});key(editor,'F2');editor.input.value='009';handle=editor.resizeHandles.get(1);handle.onpointerdown(event({clientX:100,pointerId:9}));
  assert.equal(editor.input,null);assert.equal(editor.viewport.hasPointerCapture(9),true);editor.viewport.onpointermove(event({clientX:500}));assert.equal(editor.columnWidth(1),586);editor.viewport.onpointermove(event({clientX:1000}));assert.equal(editor.columnWidth(1),600);
  assert.equal(editor.resizeHandles.get(1).getAttribute('aria-valuenow'),'600');editor.viewport.onpointerup();editor.setColumnWidth(1,-100);assert.equal(editor.columnWidth(1),80);
  assert.equal(editor.model.undoStack.length,1);assert.equal(saves.length,1);editor.model.undo();assert.equal(editor.model.snapshot(),before);assert.equal(editor.columnWidth(1),80);
});

test('worker-parsed tables recover measured columns and the same clipboard/edit model',t=>{
  const previous=globalThis.Worker,workers=[];globalThis.Worker=class{constructor(){workers.push(this);}terminate(){}postMessage(data){this.request=data;}};
  t.after(()=>{if(previous===undefined)delete globalThis.Worker;else globalThis.Worker=previous;});
  const text='name,code,note\nAda,001,'+'x'.repeat(129*1024)+'\n';const {editor}=fixture(t,{text}),worker=workers[0],model=new CsvModel(worker.request.text);
  worker.onmessage({data:{model:{rows:model.rows,delimiter:model.delimiter,newline:model.newline,terminal:model.terminal,bom:model.bom}}});
  assert.equal(editor.model.columnCount,3);assert.ok(editor.model.revision>0);assert.equal(editor.cells.size,3);editor.selectCell({row:1,column:1});editor.paste(clipboard('004'));assert.equal(editor.model.rows[1][1],'004');assert.equal(editor.model.undo(),true);
});
