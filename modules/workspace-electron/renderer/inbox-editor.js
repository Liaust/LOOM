import {EditorState,StateField} from '@codemirror/state';
import {Decoration,EditorView,WidgetType,keymap,placeholder} from '@codemirror/view';
import {defaultKeymap,history,historyKeymap,isolateHistory} from '@codemirror/commands';

export function captureLinks(text) {
  const links = [];
  for (const match of text.matchAll(/https?:\/\/[^\s<>"']+/gi)) {
    try {
      const raw = match[0].replace(/[.,;:!?)\]]+$/, '');
      const url = new URL(raw);
      links.push({href:url.href,label:url.host+(url.pathname==='/'?'':url.pathname),start:match.index,raw});
    } catch { /* Still typing. */ }
  }
  return links;
}

// IDs are local to the unsent draft. On send, refer to the committed upload
// order, not the current text order (two files can have the same name).
const marker = id=>'![[inbox:'+id+']]';
const inline = /!\[\[inbox:([a-z0-9_-]+)\]\]/gi;
export function prepareInline(content,files) {
  const active = files.filter(file=>content.includes(marker(file.id)));
  const detached = files.filter(file=>!active.includes(file)).map(file=>file.id);
  const renderedContent = content.replace(inline,(token,id)=>{
    const index = active.findIndex(file=>file.id===id);
    if (index<0) return token;
    return '!['+active[index].name.replace(/[\]\n\r]/g,'_')+'](inbox:'+(index+1)+')';
  });
  return {detached,renderedContent};
}

class FileWidget extends WidgetType {
  constructor(file,render) { super(); this.file=file; this.render=render; }
  eq(other) { return this.file.id===other.file.id; }
  toDOM(view) {
    const chip=this.render(this.file,()=>{
      const from=view.posAtDOM(chip);
      const token=marker(this.file.id);
      if (view.state.sliceDoc(from,from+token.length)!==token) return;
      view.dispatch({changes:{from,to:from+token.length},selection:{anchor:from},annotations:isolateHistory.of('full'),userEvent:'delete'});
      view.focus();
    });
    return chip;
  }
}

export class InboxEditor {
  constructor(render,task) {
    this.files=[];
    const decorations=state=>{
      const text=state.doc.toString();
      const ranges=[];
      for (const match of text.matchAll(inline)) {
        const file=this.files.find(file=>file.id===match[1]);
        if (file) ranges.push(Decoration.replace({widget:new FileWidget(file,render)}).range(match.index,match.index+match[0].length));
      }
      for (const {start,raw} of captureLinks(text)) {
        ranges.push(Decoration.mark({class:'capture-url'}).range(start,start+raw.length));
      }
      return Decoration.set(ranges,true);
    };
    const tokens=StateField.define({
      create:decorations,
      update:(old,tr)=>tr.docChanged?decorations(tr.state):old,
      provide:field=>[EditorView.decorations.from(field),EditorView.atomicRanges.of(view=>view.state.field(field))]
    });
    this.extensions=[EditorView.cspNonce.of(__LOOM_EDITOR_NONCE__),EditorView.lineWrapping,
      EditorView.editorAttributes.of({class:'capture-editor'}),
      placeholder(task?'Task content':'Write something…'),
      EditorView.contentAttributes.of({'aria-label':task?'Task content':'Inbox message',spellcheck:'true'}),
      tokens,history(),keymap.of([...defaultKeymap,...historyKeymap]),
      EditorView.updateListener.of(update=>{
        if (update.selectionSet && !update.docChanged) this.onposition?.();
        if (!update.docChanged) return;
        if (this.insertion!=null) this.insertion=update.changes.mapPos(this.insertion,-1);
        this.oninput?.();
      })];
    this.view=new EditorView({extensions:this.extensions});
    this.dom=this.view.dom;
  }

  position() {
    const {anchor,head}=this.view.state.selection.main;
    const scroll=this.view.scrollDOM.scrollTop;
    // The estimated height of offscreen wrapped lines changes after layout.
    // Keep a document anchor as well as the offset into its visible line.
    const line=this.view.viewportLineBlocks.find(block=>block.bottom>scroll);
    return {anchor,head,scroll,...(line?{top:line.from,offset:scroll-line.top}:{})};
  }

  reset({content='',attachments=[],detached=[],position}) {
    this.files=attachments;
    this.insertion=null;
    // Files from Share and pre-inline drafts don't yet have a position.
    for (const {id} of attachments) {
      if (!content.includes(marker(id)) && !detached.includes(id)) content+=marker(id);
    }
    const doc=content.replace(/\r\n?/g,'\n');
    const clamp=n=>Number.isInteger(n)?Math.max(0,Math.min(n,doc.length)):doc.length;
    const selection={anchor:clamp(position?.anchor),head:clamp(position?.head)};
    this.view.setState(EditorState.create({doc,selection,extensions:this.extensions}));
    if (position) {
      const current=this.view.state.doc;
      const restore=()=>this.view.requestMeasure({
        read:()=>current!==this.view.state.doc?null:Number.isInteger(position.top)?
          this.view.lineBlockAt(clamp(position.top)).top+position.offset:position.scroll,
        write:top=>{ if (top!=null) this.view.scrollDOM.scrollTop=top; }
      });
      restore();
      // The first pass mounts the viewport, the second has real line heights.
      requestAnimationFrame(()=>requestAnimationFrame(restore));
    }
  }

  rememberPosition(event) {
    const point=event && this.view.posAtCoords({x:event.clientX,y:event.clientY});
    this.insertion=point??this.view.state.selection.main.head;
  }

  insert(attachments) {
    const added=attachments.filter(file=>!this.files.some(f=>f.id===file.id));
    if (!added.length) return;
    this.files=attachments;
    const insert=added.map(file=>marker(file.id)).join('');
    const from=this.insertion??this.view.state.selection.main.head;
    this.insertion=null;
    this.view.dispatch({changes:{from,insert},selection:{anchor:from+insert.length},scrollIntoView:true,annotations:isolateHistory.of('full'),userEvent:'input'});
  }

  get value() { return this.view.state.doc.toString(); }
  focus() { this.view.focus(); }
  blur() { this.view.contentDOM.blur(); }
}
