import Papa from 'papaparse';

const clipboardCellLimit=100000,clipboardTextLimit=2*1024*1024;
const parseErrors=result=>result.errors.filter(e=>e.code!=='UndetectableDelimiter');
const clipboardTooLarge=text=>text.length>clipboardTextLimit||new TextEncoder().encode(text).byteLength>clipboardTextLimit;

export function csvCellRange(indices,anchor,active=anchor){
  if(!anchor||!active)return null;
  const a=indices.indexOf(anchor.row),b=indices.indexOf(active.row);
  if(a<0||b<0)return null;
  return{rows:indices.slice(Math.min(a,b),Math.max(a,b)+1),column:Math.min(anchor.column,active.column),width:Math.abs(anchor.column-active.column)+1};
}

export function csvClipboardRows(text,delimiter=','){
  if(typeof text!=='string'||clipboardTooLarge(text))throw Error('Clipboard text exceeds the 2 MiB paste limit.');
  if(text==='')return[['']];
  // Parse TSV explicitly: auto-detection can miss a small rectangle with a
  // terminal newline. Quoted tabs remain inside their cells.
  const tab=Papa.parse(text,{delimiter:'\t',dynamicTyping:false,skipEmptyLines:false});
  const result=tab.data.some(row=>row.length>1)||delimiter==='\t'?tab:Papa.parse(text,{delimiter,dynamicTyping:false,skipEmptyLines:false});
  const errors=parseErrors(result);if(errors.length)throw Error(`CSV paste: ${errors[0].message}`);
  const rows=result.data;
  if(/[\r\n]$/.test(text)&&rows.at(-1)?.length===1&&rows.at(-1)[0]==='')rows.pop();
  const width=rows[0]?.length||0;
  if(!width||rows.some(row=>row.length!==width))throw Error('Paste requires a rectangular table with equal column counts.');
  if(width>1000||rows.length*width>clipboardCellLimit)throw Error('Clipboard table exceeds the 100,000-cell paste limit.');
  return rows;
}

export class CsvModel {
  constructor(text,{delimiter}={}){
    const result=Papa.parse(text,{delimiter,skipEmptyLines:false,dynamicTyping:false});
    const errors=result.errors.filter(e=>e.code!=='UndetectableDelimiter');if(errors.length)throw Error(`CSV: ${errors[0].message}`);
    this.delimiter=delimiter||result.meta.delimiter||',';this.newline=result.meta.linebreak||'\n';this.terminal=/\r?\n$/.test(text);this.bom=text.startsWith('\uFEFF');
    this.rows=result.data;if(this.terminal&&this.rows.at(-1)?.length===1&&this.rows.at(-1)[0]==='')this.rows.pop();
    if(this.rows.length>100000||this.rows.some(r=>r.length>1000))throw Error('This table exceeds the visual editor limit. Open source mode instead.');
    if(!this.rows.length)this.rows=[['']];this.revision=0;this.measure();this.original=text;this.undoStack=[];this.redoStack=[];
  }
  measure(){this.columnCount=this.rows.reduce((n,row)=>Math.max(n,row.length),1);this.revision=(this.revision||0)+1;}
  snapshot(){return JSON.stringify({rows:this.rows,delimiter:this.delimiter});}
  change(fn){const previous=this.snapshot();fn(this.rows);if(previous===this.snapshot())return false;this.measure();this.undoStack.push(previous);this.redoStack=[];while(this.undoStack.length>30||this.undoStack.reduce((n,s)=>n+s.length,0)>8*1024*1024)this.undoStack.shift();return true;}
  setDelimiter(value){if(![',',';','\t','|'].includes(value))throw Error('Unsupported delimiter.');return this.change(()=>{this.delimiter=value;});}
  set(row,column,value){if(!Number.isInteger(row)||!this.rows[row]||!Number.isInteger(column)||column<0||column>=1000)throw Error('Invalid table cell.');return this.change(rows=>{while(rows[row].length<=column)rows[row].push('');rows[row][column]=String(value);});}
  copyRange({rows,column,width}){
    this.checkRange(rows,column,width);
    const text=Papa.unparse(rows.map(row=>Array.from({length:width},(_,c)=>this.rows[row][column+c]||'')),{delimiter:'\t',newline:'\r\n',quotes:true,skipEmptyLines:false});
    if(clipboardTooLarge(text))throw Error('Selected text exceeds the 2 MiB copy limit.');
    return text;
  }
  checkRange(rows,column,width){
    if(!Array.isArray(rows)||!rows.length||rows.some(row=>!Number.isInteger(row)||!this.rows[row])||new Set(rows).size!==rows.length||!Number.isInteger(column)||column<0||!Number.isInteger(width)||width<1||column+width>this.columnCount)throw Error('Paste or selection must fit the existing visible rows and columns.');
    if(rows.length*width>clipboardCellLimit)throw Error('Selected table exceeds the 100,000-cell clipboard limit.');
  }
  setRange(rowIds,column,values){
    const width=values[0]?.length||0;this.checkRange(rowIds,column,width);
    if(values.length!==rowIds.length||values.some(row=>!Array.isArray(row)||row.length!==width||row.some(value=>typeof value!=='string')))throw Error('Paste requires a rectangular table of text values.');
    return this.change(rows=>{for(let r=0;r<rowIds.length;r++){const row=rows[rowIds[r]];while(row.length<column+width)row.push('');for(let c=0;c<width;c++)row[column+c]=values[r][c];}});
  }
  addRow(){if(this.rows.length>=100000)throw Error('This table reached the 100,000-row visual editor limit.');return this.change(rows=>rows.push(Array.from({length:this.columnCount},()=>'')));}
  undo(){if(!this.undoStack.length)return false;this.redoStack.push(this.snapshot());Object.assign(this,JSON.parse(this.undoStack.pop()));this.measure();return true;}
  redo(){if(!this.redoStack.length)return false;this.undoStack.push(this.snapshot());Object.assign(this,JSON.parse(this.redoStack.pop()));this.measure();return true;}
  text(){return(this.bom?'\uFEFF':'')+Papa.unparse(this.rows,{delimiter:this.delimiter,newline:this.newline,skipEmptyLines:false})+(this.terminal?this.newline:'');}
  indices({header=true,query='',sort=null}={}){
    const q=query.toLocaleLowerCase();const ids=this.rows.map((_,i)=>i).filter(i=>(!header||i>0)&&(!q||this.rows[i].some(v=>v.toLocaleLowerCase().includes(q))));
    if(sort)ids.sort((a,b)=>(this.rows[a][sort.column]||'').localeCompare(this.rows[b][sort.column]||'',undefined,{numeric:true})*sort.direction||a-b);return ids;
  }
}
