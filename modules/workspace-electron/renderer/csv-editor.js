import {CsvModel,csvCellRange,csvClipboardRows} from '../src/csv-model.mjs';
import {selectControl} from './choice-controls.js';

const el=(tag,className,text)=>{const n=document.createElement(tag);n.className=className||'';if(text!==undefined)n.textContent=text;return n;};
export class CsvEditor {
  constructor({text,editable,onChange,icon,notice,path}){
    Object.assign(this,{editable,onChange,icon,notice,path});this.header=true;this.query='';this.sort=null;this.text=text;this.columnOffset=0;this.widths=new Map();this.cells=new Map();
    this.dom=el('div','csv-editor');const tools=el('div','view-controls');
    const search=el('input','table-filter');search.placeholder='Filter rows';search.setAttribute('aria-label','Filter table rows');search.oninput=()=>{clearTimeout(this.timer);this.timer=setTimeout(()=>{this.flush();this.query=search.value;this.viewport.scrollTop=0;this.render();},100);};
    const header=el('label','table-header-option'),check=el('input');check.type='checkbox';check.checked=true;check.onchange=()=>{this.flush();this.header=check.checked;this.render();};header.append(check,document.createTextNode('Header'));
    const add=el('button','icon');add.append(icon('list-plus'));add.setAttribute('aria-label','Add table row');add.dataset.tooltip='Add row';add.disabled=!editable;add.onclick=()=>{try{this.flush();this.model.addRow();this.changed();this.render();}catch(e){this.notice(e.message);}};
    this.delimiterHost=el('span');tools.append(search,header,this.delimiterHost,add);this.count=el('span','section-qualification');tools.append(this.count);
    for(const [label,symbol,step]of [['Previous columns','chevron-left',-20],['Next columns','chevron-right',20]]){const b=el('button','icon');b.append(icon(symbol));b.setAttribute('aria-label',label);b.onclick=()=>{this.flush();const columns=this.columnCount||1;this.columnOffset=Math.max(0,Math.min(Math.floor((columns-1)/20)*20,this.columnOffset+step));this.render();};tools.append(b);if(step<0)this.previous=b;else this.next=b;}
    this.viewport=el('div','csv-viewport');this.viewport.tabIndex=0;this.viewport.setAttribute('aria-label','CSV table');this.viewport.onscroll=()=>{if(!this.input&&!this.resizing)this.render();};
    this.viewport.onkeydown=e=>this.keyDown(e);this.viewport.oncopy=e=>this.copy(e);this.viewport.onpaste=e=>this.paste(e);
    this.viewport.onpointermove=e=>{if(this.resizing)this.setColumnWidth(this.resizing.column,this.resizing.width+e.clientX-this.resizing.x);};
    this.viewport.onpointerup=this.viewport.onpointercancel=this.viewport.onlostpointercapture=()=>{this.dragging=false;this.resizing=null;};this.viewport.onpointerleave=()=>{this.dragging=false;};
    this.tools=tools;this.dom.append(tools,this.viewport);this.parse(text);
  }
  changed(){this.text=this.model.text();this.onChange(this.text);}
  flush(){this.commit?.();}
  mount(){if(!this.model&&!this.worker)this.parse(this.text);}
  destroy(){this.flush();this.worker?.terminate();this.worker=null;clearTimeout(this.timer);}
  parse(text){
    this.worker?.terminate();this.worker=null;const delimiter=/\.tsv$/i.test(this.path)?'\t':undefined;
    if(text.length<=128*1024){this.model=new CsvModel(text,{delimiter});this.render();return;}
    this.model=null;this.viewport.replaceChildren(el('p','section-qualification','Reading table…'));for(const input of this.tools.querySelectorAll('input,button'))input.disabled=true;
    const worker=this.worker=new Worker(new URL('csv-worker.js',import.meta.url),{type:'module'});
    const fail=error=>{if(this.worker!==worker)return;worker.terminate();this.worker=null;this.viewport.replaceChildren(el('p','section-qualification warning',error));};
    worker.onmessage=({data})=>{if(this.worker!==worker)return;if(data.error)return fail(data.error);worker.terminate();this.worker=null;this.model=Object.assign(Object.create(CsvModel.prototype),data.model,{undoStack:[],redoStack:[]});this.model.measure();for(const input of this.tools.querySelectorAll('input,button'))input.disabled=false;this.tools.querySelector('[aria-label="Add table row"]').disabled=!this.editable;this.render();};worker.onerror=e=>fail(e.message||'Table parsing failed. The original source is preserved.');worker.postMessage({text,delimiter});
  }
  replaceText(text){if(text===this.text)return;this.flush();this.text=text;this.parse(text);}
  range(){return csvCellRange(this.rowIndices||[],this.anchor,this.active);}
  reconcileSelection(){
    const ids=this.rowIndices,columns=this.model.columnCount;
    if(!ids.length){this.active=this.anchor=null;return;}
    if(!this.active||!ids.includes(this.active.row)){this.active={row:ids[0],column:this.active?.column||0};this.anchor={...this.active};}
    this.active={...this.active,column:Math.min(columns-1,this.active.column)};
    if(!this.anchor||!ids.includes(this.anchor.row))this.anchor={...this.active};
    this.anchor={...this.anchor,column:Math.min(columns-1,this.anchor.column)};
  }
  paintSelection(){
    const range=this.range(),selected=new Set(range?.rows);
    for(const td of this.cells.values()){
      const row=Number(td.dataset.row),column=Number(td.dataset.column),active=this.active?.row===row&&this.active.column===column;
      const included=selected.has(row)&&column>=range.column&&column<range.column+range.width;
      td.tabIndex=active?0:-1;td.setAttribute('aria-selected',String(included));
      td.style.background=included?'var(--selected-inactive)':'';td.style.outline=active?'1px solid var(--accent)':'';td.style.outlineOffset='-1px';
    }
    this.viewport.tabIndex=this.cells.has(`${this.active?.row}:${this.active?.column}`)?-1:0;
  }
  focusActive(){(this.cells.get(`${this.active?.row}:${this.active?.column}`)||this.viewport).focus({preventScroll:true});}
  selectCell(cell,{extend=false,focus=true,reveal=false}={}){
    if(!cell||!this.rowIndices.includes(cell.row))return;
    this.active={...cell};if(!extend||!this.anchor)this.anchor={...cell};
    if(reveal){
      this.columnOffset=Math.floor(cell.column/20)*20;
      const row=this.rowIndices.indexOf(cell.row),top=row*32,bottom=(row+2)*32;
      if(top<this.viewport.scrollTop)this.viewport.scrollTop=top;
      else if(bottom>this.viewport.scrollTop+this.viewport.clientHeight)this.viewport.scrollTop=Math.max(0,bottom-this.viewport.clientHeight);
      this.render({focus});
    }else{this.paintSelection();if(focus)this.focusActive();}
  }
  navigationCell(key,reverse=false){
    if(!this.active||!this.rowIndices.length)return null;
    let row=this.rowIndices.indexOf(this.active.row),column=this.active.column;const last=this.model.columnCount-1;
    if(key==='Tab'){
      column+=reverse?-1:1;if(column>last){column=0;row++;}else if(column<0){column=last;row--;}
      if(row<0||row>=this.rowIndices.length)return null;
    }else if(key==='Enter')row+=reverse?-1:1;
    else if(key==='ArrowDown')row++;else if(key==='ArrowUp')row--;else if(key==='ArrowLeft')column--;else if(key==='ArrowRight')column++;else return null;
    return{row:this.rowIndices[Math.max(0,Math.min(this.rowIndices.length-1,row))],column:Math.max(0,Math.min(last,column))};
  }
  keyDown(e){
    if(!this.model||this.input||e.isComposing)return;
    if(e.target&&e.target!==this.viewport&&!e.target.matches('.csv-cell'))return;
    if(e.metaKey||e.ctrlKey){
      if(e.key.toLowerCase()==='z'&&this.editable){e.preventDefault();e.stopPropagation();if(e.shiftKey?this.model.redo():this.model.undo()){this.changed();this.render({focus:true});}}
      return;
    }
    if(e.altKey)return;
    const next=this.navigationCell(e.key,e.shiftKey);
    if(next){e.preventDefault();e.stopPropagation();this.selectCell(next,{extend:e.shiftKey&&e.key.startsWith('Arrow'),reveal:true});}
    else if(this.active&&this.editable&&(e.key==='F2'||e.key.length===1)){
      e.preventDefault();e.stopPropagation();this.selectCell(this.active,{reveal:true});this.edit(this.cells.get(`${this.active.row}:${this.active.column}`),this.active.row,this.active.column,e.key==='F2'?undefined:e.key);
    }
  }
  copy(e){
    if(this.input||!this.model||!this.range()||!e.clipboardData)return;
    e.preventDefault();try{e.clipboardData.setData('text/plain',this.model.copyRange(this.range()));}catch(error){this.notice(error.message);}
  }
  paste(e){
    if(this.input||!this.model)return;
    e.preventDefault();if(!this.editable||!e.clipboardData||!Array.from(e.clipboardData.types).includes('text/plain'))return;
    try{
      const range=this.range();if(!range)return;
      const values=csvClipboardRows(e.clipboardData.getData('text/plain'),this.model.delimiter),start=this.rowIndices.indexOf(range.rows[0]);
      // Capture the visible mapping once: edits may change the active sort or
      // filter, but must never redirect later cells in the same paste.
      const rows=this.rowIndices.slice(start,start+values.length);
      if(rows.length!==values.length)throw Error('Paste must fit the existing visible rows. Add rows or change the filter first.');
      if(this.model.setRange(rows,range.column,values)){
        this.anchor={row:rows[0],column:range.column};this.active={row:rows.at(-1),column:range.column+values[0].length-1};this.changed();this.render({focus:true});
      }
    }catch(error){this.notice(error.message);}
  }
  columnWidth(column){return this.widths.get(column)||170;}
  setColumnWidth(column,width){
    this.widths.set(column,Math.max(80,Math.min(600,Math.round(width))));
    for(const n of this.viewport.querySelectorAll('[data-width-column]')){const value=`${this.columnWidth(Number(n.dataset.widthColumn))}px`;n.style.width=n.style.minWidth=n.style.maxWidth=value;}
    this.resizeHandles?.get(column)?.setAttribute('aria-valuenow',String(this.columnWidth(column)));
    if(this.table)this.table.style.width=`${50+Array.from({length:this.columnEnd-this.columnOffset},(_,i)=>this.columnWidth(this.columnOffset+i)).reduce((a,b)=>a+b,0)}px`;
  }
  resizeHandle(column){
    const handle=el('span');this.resizeHandles.set(column,handle);handle.tabIndex=0;handle.setAttribute('role','separator');handle.setAttribute('aria-label',`Resize column ${column+1}`);handle.setAttribute('aria-orientation','vertical');handle.setAttribute('aria-valuemin','80');handle.setAttribute('aria-valuemax','600');handle.setAttribute('aria-valuenow',String(this.columnWidth(column)));handle.dataset.tooltip=`Resize column ${column+1}`;
    Object.assign(handle.style,{position:'absolute',right:'0',top:'0',width:'8px',height:'100%',cursor:'col-resize',touchAction:'none'});
    handle.onkeydown=e=>{if(!['ArrowLeft','ArrowRight'].includes(e.key))return;e.preventDefault();e.stopPropagation();this.setColumnWidth(column,this.columnWidth(column)+(e.key==='ArrowRight'?16:-16));handle.setAttribute('aria-valuenow',String(this.columnWidth(column)));};
    handle.onpointerdown=e=>{if(e.button!==0)return;e.preventDefault();e.stopPropagation();this.flush();this.resizing={column,x:e.clientX,width:this.columnWidth(column)};this.viewport.setPointerCapture(e.pointerId);};
    return handle;
  }
  render({focus=false}={}){
    if(!this.model)return;
    focus=focus||this.viewport.contains(document.activeElement);
    const previousRange=this.range();
    const indexKey=JSON.stringify([this.model.revision,this.header,this.query,this.sort]);if(this.indexModel!==this.model||indexKey!==this.indexKey){this.indexModel=this.model;this.indexKey=indexKey;this.rowIndices=this.model.indices(this);}const ids=this.rowIndices,columns=this.model.columnCount,height=32,start=Math.max(0,Math.min(ids.length-1,Math.floor(this.viewport.scrollTop/height)-5)),visible=ids.slice(start,start+Math.max(55,Math.ceil(this.viewport.clientHeight/height)+10));
    this.reconcileSelection();
    const range=this.range();
    if(previousRange&&range){const selected=new Set(previousRange.rows);if(selected.size!==range.rows.length||range.rows.some(row=>!selected.has(row)))this.anchor={...this.active};}
    this.cells=new Map();this.resizeHandles=new Map();
    this.columnCount=columns;this.columnOffset=Math.min(this.columnOffset,Math.floor((columns-1)/20)*20);const end=Math.min(columns,this.columnOffset+20);this.previous.disabled=!this.columnOffset;this.next.disabled=end>=columns;
    this.columnEnd=end;
    this.count.textContent=`${ids.length.toLocaleString()} ${ids.length===1?'row':'rows'} · ${columns} ${columns===1?'column':'columns'}${columns>20?' · '+(this.columnOffset+1)+'–'+end:''}`;
    if(this.delimiterHost.dataset.value!==this.model.delimiter){const select=selectControl({label:'CSV delimiter',name:'delimiter',value:this.model.delimiter,items:[{value:',',label:'Comma'},{value:';',label:'Semicolon'},{value:'\t',label:'Tab'},{value:'|',label:'Pipe'}]});select.addEventListener('change',()=>{if(!this.editable)return;this.flush();if(this.model.setDelimiter(select.querySelector('input').value)){this.changed();this.render();}});select.querySelector('button').disabled=!this.editable;this.delimiterHost.replaceChildren(select);this.delimiterHost.dataset.value=this.model.delimiter;}
    const table=this.table=el('table','csv-table'),head=el('thead'),hr=el('tr');table.setAttribute('role','grid');table.setAttribute('aria-label','CSV cells');table.setAttribute('aria-readonly',String(!this.editable));table.setAttribute('aria-multiselectable','true');table.setAttribute('aria-rowcount',String(ids.length+1));table.setAttribute('aria-colcount',String(columns+1));hr.append(el('th','csv-row-number','#'));
    this.sortButtons=new Map();
    for(let c=this.columnOffset;c<end;c++){const th=el('th'),b=el('button','',this.header?this.model.rows[0]?.[c]||`Column ${c+1}`:`Column ${c+1}`);this.sortButtons.set(c,b);th.dataset.widthColumn=c;th.style.position='relative';th.style.paddingRight='14px';Object.assign(b.style,{maxWidth:'100%',display:'block',height:'21px',lineHeight:'21px'});th.setAttribute('aria-sort',this.sort?.column===c?(this.sort.direction===1?'ascending':'descending'):'none');b.onclick=()=>{this.flush();this.sort={column:c,direction:this.sort?.column===c?-this.sort.direction:1};this.render();this.sortButtons.get(c)?.focus({preventScroll:true});};th.append(b,this.resizeHandle(c));hr.append(th);}head.append(hr);table.append(head);
    const body=el('tbody'),spacer=pixels=>{const tr=el('tr','csv-spacer'),td=el('td');td.colSpan=end-this.columnOffset+1;td.style.height=`${pixels}px`;tr.append(td);return tr;};
    if(start)body.append(spacer(start*height));
    for(const [offset,row]of visible.entries()){const tr=el('tr');tr.setAttribute('aria-rowindex',String(start+offset+2));tr.append(el('td','csv-row-number',row+1));for(let c=this.columnOffset;c<end;c++){
      const td=el('td','csv-cell'),value=el('span','',this.model.rows[row][c]||'');Object.assign(value.style,{display:'block',height:'21px',lineHeight:'21px',overflow:'hidden',textOverflow:'ellipsis'});td.append(value);td.dataset.row=row;td.dataset.column=c;td.dataset.widthColumn=c;td.setAttribute('role','gridcell');td.setAttribute('aria-colindex',String(c+2));td.setAttribute('aria-label',`Row ${row+1}, column ${c+1}`);this.cells.set(`${row}:${c}`,td);
      td.onfocus=()=>{if(this.active?.row!==row||this.active.column!==c)this.selectCell({row,column:c},{focus:false});};
      td.onpointerdown=e=>{if(e.button!==0||this.input&&td.contains(e.target))return;e.preventDefault();this.flush();this.dragging=true;this.selectCell({row,column:c},{extend:e.shiftKey});};
      td.onpointerenter=e=>{if(this.dragging&&(e.buttons&1))this.selectCell({row,column:c},{extend:true,focus:false});};
      td.ondblclick=()=>{this.selectCell({row,column:c});this.edit(this.cells.get(`${row}:${c}`),row,c);};tr.append(td);
    }body.append(tr);}
    if(start+visible.length<ids.length)body.append(spacer((ids.length-start-visible.length)*height));table.append(body);this.viewport.replaceChildren(table);this.setColumnWidth(this.columnOffset,this.columnWidth(this.columnOffset));this.paintSelection();if(focus)this.focusActive();
  }
  edit(td,row,column,initial){
    if(!this.editable||this.input||!td)return;const input=el('textarea','csv-cell-input');input.style.height='21px';input.value=initial??this.model.rows[row][column]??'';input.setAttribute('aria-label',`Row ${row+1}, column ${column+1}`);td.replaceChildren(input);this.input=input;
    let done=false;const finish=(cancel=false,focus=false)=>{if(done)return;done=true;this.input=null;this.commit=null;if(!cancel&&this.model.set(row,column,input.value))this.changed();this.render({focus});};this.commit=()=>finish();
    input.onblur=this.commit;input.onkeydown=e=>{e.stopPropagation();if(e.isComposing)return;if(e.key==='Escape'){e.preventDefault();finish(true,true);}else if(e.key==='Tab'||e.key==='Enter'&&!e.shiftKey){const next=this.navigationCell(e.key,e.shiftKey);if(next||e.key==='Enter')e.preventDefault();finish(false,true);if(next)this.selectCell(next,{reveal:true});}};input.focus();if(initial===undefined)input.select();else input.setSelectionRange(input.value.length,input.value.length);
  }
}
