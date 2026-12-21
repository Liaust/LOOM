import {attachmentFile} from './inbox-links.js';
import {InboxEditor,prepareInline,captureLinks} from './inbox-editor.js';

const el = (tag, text, className) => {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text;
  if (className) node.className = className;
  return node;
};

const button = (label, action) => {
  const node = el('button',label);
  node.type = 'button';
  node.onclick = action;
  return node;
};

export class InboxView {
  constructor(options) {
    const {request,roots,selected,mobile=false,icon,pick,paste,drop,openFile,openTask,external,preview,dismiss,taskSheet=false}=options;
    Object.assign(this,{roots,selected,mobile,icon,pick,paste,drop,openFile,openTask,external,preview,dismiss});
    this.asTask=taskSheet;
    this.request=input=>request({...input,taskSheet});
    this.taskDraft=()=>request({action:'staged',taskSheet:true});
    this.messages = [];
    this.latest = new Set();
    this.sequence = 0;
    this.scroll = 0;
    this.writes = Promise.resolve();
    this.dialog = el('dialog',undefined,'loom-inbox');
    this.dialog.setAttribute('aria-label',taskSheet?'Shared task':'Inbox');
    this.dialog.classList.toggle('capture-sheet',taskSheet);
    const tool = (symbol, label, action) => {
      const node = button('',action);
      node.className = 'capture-tool';
      node.title = label;
      node.setAttribute('aria-label',label);
      node.append(icon(symbol));
      return node;
    };
    const header = el('header');
    const picker = el('label',undefined,'capture-box');
    this.box = el('select');
    this.box.setAttribute('aria-label','Inbox Box');
    this.label = el('span');
    picker.append(this.label,icon('chevron-down'),this.box);
    const close = tool(taskSheet?'chevron-down':'x',taskSheet?'Back to Inbox':'Close',()=>this.close());
    this.history = tool('history','History',()=>this.setHistory(!this.browsing));
    this.history.setAttribute('aria-pressed','false');
    if (taskSheet) {
      const caption = el('span','Shared task','capture-share');
      caption.prepend(icon('square-check'));
      header.append(close,caption,picker);
      if (mobile) this.dialog.addEventListener('click',event=>{
        if (event.target!==this.dialog) return;
        const {left,right,top,bottom}=this.dialog.getBoundingClientRect();
        if (event.clientX<left || event.clientX>right || event.clientY<top || event.clientY>bottom) void this.close();
      });
    } else {
      header.append(picker,this.history,close);
      if (mobile) header.prepend(close);
    }

    const search = this.search = el('input');
    search.type = 'search';
    search.placeholder = 'Search captures';
    search.setAttribute('aria-label','Search Inbox messages');
    this.unfiled = el('input');
    this.unfiled.type = 'checkbox';
    const filter = el('label','Unfiled');
    filter.prepend(this.unfiled);
    this.reader = el('section',undefined,'inbox-history');
    this.reader.hidden = true;
    const tools = el('div',undefined,'inbox-tools');
    tools.append(search,filter);
    this.timeline = el('section',undefined,'inbox-timeline');
    this.timeline.setAttribute('aria-label','Inbox timeline');
    this.pending = el('div',undefined,'inbox-pending');
    this.reader.append(tools,this.pending,this.timeline);
    this.error = el('p',undefined,'inbox-error');
    this.error.setAttribute('role','alert');

    this.content = new InboxEditor((file,remove)=>this.chip(file,remove),taskSheet);
    this.task = tool('square-check','Create a shared task',()=>{
      this.hideMenu();
      if (this.sheet?.dialog.open) { this.sheet.focusComposer(); return; }
      this.sheet ??= new InboxView({...options,taskSheet:true,selected:()=>this.binding().root,
        dismiss:async()=>{
          if (!mobile) await options.split(false,this);
          this.dialog.classList.remove('has-sheet');
          this.markDraft(this.sheet.fields());
          this.content.focus();
          this.remember();
          void this.run(()=>this.refresh());
        }});
      if (mobile) {
        this.dialog.classList.add('has-sheet');
        void this.sheet.open();
      } else {
        void this.run(()=>options.split(true,this));
      }
    });
    this.task.setAttribute('aria-haspopup','dialog');
    this.title = el('textarea',undefined,'capture-title');
    this.title.rows = 1;
    this.title.placeholder = 'Task title';
    this.title.setAttribute('aria-label','Task title');
    this.title.maxLength = 240;
    this.title.onkeydown = event=>{
      if (event.key==='Enter' && !event.isComposing) {
        event.preventDefault();
        this.content.focus();
      }
    };
    this.title.addEventListener('input',()=>this.fitTitle());
    this.title.addEventListener('paste',event=>{
      const text=event.clipboardData?.getData('text/plain');
      if (!text || !/[\r\n]/.test(text)) return;
      event.preventDefault();
      const [first,...rest]=text.split(/\r?\n|\r/);
      this.title.setRangeText(first,this.title.selectionStart,this.title.selectionEnd,'end');
      this.title.dispatchEvent(new Event('input'));
      this.content.focus();
      this.content.view.dispatch(this.content.view.state.replaceSelection(rest.join('\n')));
    });
    this.title.hidden = !taskSheet;
    const composer = this.composer = el('form');
    const actions = el('div',undefined,'capture-actions');
    this.send = tool('arrow-up',mobile?'Save':'Save (⌘ Return)',null);
    this.send.type = 'submit';
    const attach = this.attach = tool(mobile?'plus':'paperclip','Attach',()=>{
      if (!mobile) return this.run(()=>this.stage(()=>pick('files',taskSheet)));
      this.menu.hidden = !this.menu.hidden;
      attach.setAttribute('aria-expanded',String(!this.menu.hidden));
    });
    this.menu = el('div',undefined,'capture-menu');
    this.menu.hidden = true;
    if (mobile) {
      for (const [kind,label,symbol] of [['photos','Photos','image'],['files','Files','folder']]) {
        const option = button(label,()=>{
          this.hideMenu();
          void this.run(()=>this.stage(()=>pick(kind,taskSheet)));
        });
        option.prepend(icon(symbol));
        this.menu.append(option);
      }
      this.dialog.addEventListener('pointerdown',event=>{
        if (!this.menu.contains(event.target) && !attach.contains(event.target)) this.hideMenu();
      });
    }
    this.feedback = el('span',undefined,'capture-feedback');
    this.feedback.setAttribute('role','status');
    actions.append(attach);
    if (!taskSheet) actions.append(this.task);
    actions.append(this.feedback,this.send,this.menu);
    composer.addEventListener('beforeinput',event=>{
      if (this.sending) event.preventDefault();
    },true);
    composer.append(this.title,this.content.dom,actions);
    this.dialog.append(header,this.reader,this.error,composer);
    document.body.append(this.dialog);
    this.dialog.addEventListener('cancel',event=>{
      event.preventDefault();
      if (!this.menu.hidden) this.hideMenu();
      else if (this.browsing) this.setHistory(false);
      else this.close();
    });
    this.dialog.addEventListener('keydown',event=>{
      if (event.key==='Escape') event.stopPropagation();
      if (event.key==='Enter' && (event.metaKey||event.ctrlKey) && !event.isComposing && !this.browsing) {
        event.preventDefault();
        event.stopPropagation();
        if (!event.repeat) composer.requestSubmit();
      }
    },true);
    this.box.onchange = () => this.run(async () => {
      this.selectedMessage = null;
      this.updateSend();
      this.timeline.replaceChildren();
      this.pending.replaceChildren();
      if (this.browsing) await this.refresh({bottom:true});
      else await this.save();
    });
    this.remember=()=>{
      if (!this.ready || this.sending || this.closing || this.browsing || !this.dialog.open) return;
      clearTimeout(this.positionTimer);
      this.positionTimer=setTimeout(()=>void this.run(()=>this.flush()),180);
    };
    this.title.onselect=this.title.onscroll=this.content.onposition=this.remember;
    this.content.view.scrollDOM.addEventListener('scroll',this.remember);
    composer.addEventListener('focusin',event=>{
      if (event.target===this.title || event.target===this.content.view.contentDOM) {
        this.inTitle=event.target===this.title;
        this.remember();
      }
    });
    if (mobile) document.addEventListener('visibilitychange',()=>{
      if (document.hidden && this.dialog.open) void this.run(()=>this.flush());
    });
    this.title.oninput = this.content.oninput = () => {
      this.error.textContent = '';
      this.updateSend();
      if (this.ready) void this.run(()=>this.save());
    };
    search.oninput = () => {
      clearTimeout(this.searchTimer);
      this.searchTimer = setTimeout(()=>this.run(()=>this.refresh({bottom:true})),200);
    };
    this.unfiled.onchange = () => this.run(()=>this.refresh({bottom:true}));
    composer.onsubmit = event => {
      event.preventDefault();
      void this.run(()=>this.submit());
    };
    actions.onmousedown = event=>event.preventDefault();
    if (!mobile) {
      this.composer.addEventListener('paste',event => {
        if ([...(event.clipboardData?.items ?? [])].some(item=>item.kind==='file'&&item.type.startsWith('image/'))) {
          event.preventDefault();
          event.stopPropagation();
          void this.run(()=>this.stage(()=>paste(taskSheet)));
        }
      },true);
      this.dialog.ondragover = event => {
        if ([...(event.dataTransfer?.types ?? [])].includes('Files')) event.preventDefault();
      };
      this.dialog.addEventListener('drop',event => {
        if (!event.dataTransfer?.files.length) return;
        event.preventDefault();
        if (this.browsing) this.setHistory(false);
        const files = Array.from(event.dataTransfer.files);
        event.stopPropagation();
        void this.run(()=>this.stage(()=>drop(files,taskSheet),event));
      },true);
    }
  }

  markDraft(draft) {
    const pending=Boolean(draft.taskTitle || draft.content ||
      draft.attachments?.some(file=>!draft.detached?.includes(file.id)));
    this.task.classList.toggle('has-draft',pending);
    this.task.title=pending?'Resume task draft':'Create a shared task';
    this.task.setAttribute('aria-label',this.task.title);
  }

  hideMenu() {
    this.menu.hidden = true;
    this.attach.setAttribute('aria-expanded','false');
  }

  fitTitle() {
    if (!this.asTask) return;
    this.title.style.height='auto';
    this.title.style.height=this.title.scrollHeight+2+'px';
  }

  focusComposer() {
    if (this.asTask && !this.title.value.trim()) this.title.focus();
    else this.content.focus();
  }

  setHistory(on) {
    if (on) {
      if (!this.browsing) void this.run(()=>this.flush());
      this.writingBox = this.box.value;
    }
    else if (this.browsing) {
      this.scroll = this.timeline.scrollTop;
      this.box.value = this.writingBox;
      this.updateSend();
    }
    this.browsing = on;
    this.dialog.classList.toggle('reading-history',on);
    this.sequence++;
    clearTimeout(this.searchTimer);
    this.hideMenu();
    this.history.setAttribute('aria-pressed',String(on));
    const label = on ? 'Back to writing' : 'History';
    this.history.title = label;
    this.history.setAttribute('aria-label',label);
    this.history.replaceChildren(this.icon(on?'square-pen':'history'));
    this.composer.hidden = on;
    this.reader.hidden = !on;
    this.error.textContent = '';
    if (on) {
      this.content.blur();
      if (this.timelineBox !== this.box.value) this.timeline.replaceChildren();
      this.timeline.scrollTop = this.scroll;
      void this.run(()=>this.refresh({bottom:this.messages.length===0}));
    } else {
      this.fitTitle();
      this.focusComposer();
      void this.run(()=>this.refresh());
    }
  }
  async run(action) {
    try { await action(); }
    catch (error) { this.error.textContent = error.message; }
  }

  binding() {
    const option = this.box.selectedOptions[0];
    return {root:option?.dataset.root ?? '',box_id:option?.value ?? ''};
  }

  fields() {
    const content=this.content.value;
    const {detached}=prepareInline(content,this.content.files);
    const position={...this.content.position(),
      inTitle:this.inTitle===true,start:this.title.selectionStart,end:this.title.selectionEnd,
      titleScroll:this.title.scrollTop,split:!this.mobile && Boolean(this.sheet?.dialog.open)};
    return {...this.binding(),content,detached,task:this.asTask,taskTitle:this.title.value,position};
  }

  flush() {
    clearTimeout(this.positionTimer);
    if (!this.dialog.open || !this.ready || this.sending || this.browsing) return this.writes;
    return this.save();
  }

  save() {
    clearTimeout(this.positionTimer);
    const snapshot = this.fields();
    this.writes = this.writes.catch(()=>{}).then(()=>this.request({...snapshot,action:'save'}));
    return this.writes;
  }

  useDraft(draft) {
    const selected = this.selected();
    const boxes = new Map();
    for (const root of this.roots()) {
      if (!boxes.has(root.box_id) || root.writable && !root.read_only) boxes.set(root.box_id,root);
    }
    const available = [...boxes.values()];
    this.box.replaceChildren(new Option('Choose Box',''));
    for (const root of available) {
      const option = new Option(root.label,root.box_id);
      option.dataset.root = root.ref;
      option.dataset.writable = String(root.writable!==false && !root.read_only);
      this.box.append(option);
    }
    const box = draft.box_id || (available.find(root=>root.ref===selected) ??
      available.find(root=>root.ref==='box') ?? available[0])?.box_id;
    if (box && !boxes.has(box)) {
      this.box.append(new Option('Saved Box unavailable',box));
      this.box.lastChild.dataset.root = draft.root;
    }
    this.box.value = box || '';
    this.content.reset(draft);
    this.title.value = draft.taskTitle ?? '';
    this.fitTitle();
    if (this.asTask && draft.position) {
      const p=draft.position;
      this.title.setSelectionRange(p.start,p.end);
      this.title.scrollTop=p.titleScroll||0;
      if (p.inTitle) this.title.focus();
      else this.content.focus();
    }
    this.updateSend();
  }

  chip({id,name},onRemove) {
    const chip = el('span',undefined,'capture-chip');
    const glyph = this.icon('file-text');
    const label = el('span',name);
    const remove = button('',onRemove);
    remove.setAttribute('aria-label','Remove '+name);
    remove.title = 'Remove '+name;
    remove.append(this.icon('x'));
    chip.title = name;
    chip.append(glyph,label,remove);
    if (/\.(avif|gif|hei[cf]|jpe?g|png|webp)$/i.test(name)) {
      void this.request({action:'thumbnail',id}).then(({src})=>{
        if (!src || !chip.isConnected) return;
        const image = el('img');
        image.alt = name;
        image.onload = ()=>{label.hidden = true;glyph.replaceWith(image);};
        image.src = src;
      }).catch(()=>{}); // A file chip remains usable without a preview.
    }

    return chip;
  }

  async open() {
    if (this.dialog.open) { this.setHistory(false); return; }
    this.error.textContent = '';
    this.feedback.textContent = '';
    this.ready = false;
    this.content.reset({});
    this.title.value = '';
    if (this.mobile) this.dialog.showModal();
    else this.dialog.show();
    // Focus in the initiating tap on iOS, before crossing the native bridge.
    this.focusComposer();
    this.opening = this.run(async()=>{
      await this.writes;
      const draft = await this.request({action:'draft'});
      const early = this.content.value;
      const title = this.title.value;
      this.ready = true;
      // Preserve the unsent title of a pre-sheet draft in the note. Never
      // automatically send the note or transfer its files to a shared task.
      const legacy = !this.asTask && draft.task && draft.taskTitle;
      if (early || title || legacy) delete draft.position;
      this.useDraft({...draft, taskTitle:this.asTask?(draft.taskTitle||'')+title:'',
        content:(legacy?legacy+'\n':'')+(draft.content ?? '')+early});
      if (early || title || legacy) await this.save();
      if (!this.asTask) {
        const task=await this.taskDraft();
        this.markDraft(task);
        if (!this.mobile && draft.position?.split && !this.closing && this.dialog.open) this.task.click();
      }
      void this.run(()=>this.refresh());
    });
    await this.opening;
  }

  async stage(action,event) {
    if (this.busy || this.sending || !this.ready) return;
    this.content.rememberPosition(event);
    this.busy = true;
    this.updateSend();
    try {
      await this.save();
      const result = await action();
      if (result?.attachments) this.content.insert(result.attachments);
      this.error.textContent = '';
    } catch (error) {
      // A multi-file selection may have staged some files before failing.
      this.content.insert((await this.request({action:'staged'})).attachments);
      throw error;
    } finally {
      this.content.insertion = null;
      this.busy = false;
      this.updateSend();
      this.content.focus();
    }
  }

  updateSend() {
    this.label.textContent = this.box.selectedOptions[0]?.text || 'Choose Box';
    const save = this.asTask?'Create shared task':'Save';
    this.send.title = save + (this.mobile?'':' (⌘ Return)');
    this.send.setAttribute('aria-label',this.send.title);
    const locked = !this.ready || this.sending || this.busy;
    this.attach.disabled = this.history.disabled = this.box.disabled = this.task.disabled = Boolean(locked);
    this.send.disabled = locked || this.box.selectedOptions[0]?.dataset.writable !== 'true' ||
      (this.asTask ? !this.title.value.trim() : !this.content.value.trim());
  }

  async submit() {
    if (this.send.disabled || this.browsing) return;
    this.sending = true;
    this.updateSend();
    if (this.asTask) this.title.focus();
    else this.content.focus();
    const snapshot = this.fields();
    const {renderedContent} = prepareInline(snapshot.content,this.content.files);
    try {
      const size = new TextEncoder().encode(renderedContent).length;
      const refs = renderedContent.match(/!\[[^\]\n]*\]\(inbox:[1-9]\d?\)/g)?.length ?? 0;
      if (size>32768 || snapshot.task && size+refs*(snapshot.box_id.length+38)>32000) {
        throw Error('Shorten the message before saving.');
      }
      this.composer.setAttribute('aria-busy','true');
      const queued = this.writes = this.writes.catch(()=>{}).then(()=>this.request({...snapshot,
        renderedContent,shareTaskBody:snapshot.task,action:'send'}));
      const draft = await queued;
      this.useDraft(draft);
      this.error.textContent = '';
      this.feedback.textContent = this.asTask?'Task saved':'Saved';
      clearTimeout(this.feedbackTimer);
      this.feedbackTimer = setTimeout(()=>{if (!this.pendingCount) this.feedback.textContent = '';},1600);
      void this.run(()=>this.refresh());
    } catch (error) {
      this.writes = this.writes.catch(()=>{});
      throw error;
    } finally {
      this.composer.removeAttribute('aria-busy');
      this.sending = false;
      this.updateSend();
      this.focusComposer();
    }
  }
  async refresh({bottom = false,cursor} = {}) {
    if (!this.dialog.open || !this.ready) return;
    const request = ++this.sequence;
    const binding = this.binding();
    const scroll = this.timeline.scrollTop;
    const oldHeight = this.timeline.scrollHeight;
    const nearBottom = oldHeight - scroll - this.timeline.clientHeight < 24;
    const {items} = await this.request({action:'pending'});
    if (request !== this.sequence) return;
    const pending = items.filter(item=>item.box_id===binding.box_id);
    this.pendingCount = pending.length;
    this.history.classList.toggle('has-pending',pending.length>0);
    if (pending.length) this.feedback.textContent = pending.some(item=>item.error) ? 'Check history' : 'Saved on this device';
    else if (['Saved on this device','Check history'].includes(this.feedback.textContent)) {
      this.feedback.textContent = 'Saved';
      clearTimeout(this.feedbackTimer);
      this.feedbackTimer = setTimeout(()=>{if (!this.pendingCount) this.feedback.textContent = '';},1600);
    }
    if (!this.browsing) return;
    this.pending.replaceChildren();
    if (pending.length) {
      this.pending.append(el('span',pending.length===1 ? 'One send saved on this device' : pending.length+' sends saved on this device'));
      const failures = pending.filter(item=>item.error);
      if (failures.length) {
        this.pending.append(el('p',failures[0].error));
        this.pending.append(button('Retry',()=>this.run(async()=>{
          await this.request({action:'retry'});
          await this.refresh();
        })));
      }
    }
    if (!binding.root) { this.timeline.replaceChildren(); this.messages = []; this.latest.clear(); return; }
    try {
      const page = await this.request({...binding,action:'list',q:this.search.value,unfiled:this.unfiled.checked,cursor});
      if (request !== this.sequence) return;
      const pageItems = (page.messages ?? []).reverse();
      const changed = this.timelineBox !== binding.box_id || this.timelineQuery !== this.search.value || this.timelineFilter !== this.unfiled.checked;
      const reset = bottom || changed;
      const pageIDs = new Set(pageItems.map(item=>item.id));
      if (cursor) {
        this.hasHistory = true;
        this.messages = [...pageItems,...this.messages.filter(item=>!pageIDs.has(item.id))];
        if (this.messages.length > 200) {
          this.messages = this.messages.slice(0,200);
          this.historyWindow = true;
        }
      } else if (reset || !this.hasHistory) {
        this.hasHistory = false;
        this.historyWindow = false;
        this.messages = pageItems;
      } else if (!this.historyWindow) {
        const earlier = this.messages.filter(item=>!this.latest.has(item.id)&&!pageIDs.has(item.id));
        this.messages = [...earlier,...pageItems];
      }
      if (!cursor) this.latest = pageIDs;
      this.timelineBox = binding.box_id;
      this.timelineQuery = this.search.value;
      this.timelineFilter = this.unfiled.checked;
      if (cursor || reset || !this.hasHistory) this.cursor = page.next_cursor;
      this.error.textContent = '';
      this.render(binding);
      this.timeline.scrollTop = bottom || !this.hasHistory&&nearBottom&&!this.restoreSelection
        ? this.timeline.scrollHeight : cursor ? scroll + this.timeline.scrollHeight-oldHeight : scroll;
      if (this.selectedMessage) {
        const card = [...this.timeline.querySelectorAll('article')].find(row=>row.dataset.id===this.selectedMessage);
        if (card && !bottom && this.restoreSelection) card.scrollIntoView({block:'nearest'});
      }
      this.restoreSelection = false;
    } catch (error) {
      if (request !== this.sequence) return;
      if (this.timelineBox !== binding.box_id) { this.timeline.replaceChildren(); this.messages = []; }
      this.error.textContent = error.message;
    }
  }

  render(binding) {
    const cards = this.messages.map(message=>{
      const card = el('article');
      card.dataset.id = message.id;
      const date = new Date(message.created_at);
      const time = el('time',date.toLocaleString());
      time.dateTime = message.created_at;
      card.append(time);
      const placed = new Set();
      if (message.content) {
        const body = el('p',undefined,'inbox-message');
        const text = value=>{
          let offset = 0;
          for (const {start,raw,href} of captureLinks(value)) {
            body.append(value.slice(offset,start),button(raw,()=>this.run(()=>this.external(href))));
            offset = start+raw.length;
          }
          body.append(value.slice(offset));
        };
        let offset = 0;
        for (const match of message.content.matchAll(/!\[[^\]\n]*\]\(inbox:([1-9]\d?)\)/g)) {
          const index=Number(match[1])-1;
          const file=message.attachments?.[index];
          if (!file) continue;
          text(message.content.slice(offset,match.index));
          this.fileLink(body,message,binding,file.name,attachmentFile(message,index),item=>attachmentFile(item,index),true);
          offset=match.index+match[0].length;
          placed.add(index);
        }
        text(message.content.slice(offset));
        card.append(body);
      }
      for (const [index, attachment] of (message.attachments ?? []).entries()) {
        if (!placed.has(index)) this.fileLink(card,message,binding,attachment.name,attachment.file,item=>item.attachments[index]?.file);
      }
      for (const link of message.results ?? []) {
        const label = link.attachment == null ? link.label : (message.attachments[link.attachment]?.name ?? 'Attachment')+' → '+link.label;
        if (link.task_id) {
          card.append(button(label,()=>this.run(async()=>{
            const latest = await this.request({...binding,action:'show',id:message.id});
            if (!latest.results.some(result=>result.id===link.id&&result.task_id===link.task_id)) throw Error('This task is no longer available.');
            await this.openTask(link.task_id);
            await this.leave(message.id);
          })));
        } else {
          this.fileLink(card,message,binding,label,link.file,item=>item.results.find(row=>row.id===link.id)?.file);
        }
      }
      return card;
    });
    if (this.cursor) cards.unshift(button('Earlier messages',()=>this.run(()=>this.refresh({cursor:this.cursor}))));
    if (this.historyWindow) cards.push(button('Latest messages',()=>this.run(()=>this.refresh({bottom:true}))));
    if (!cards.length) cards.push(el('p',this.unfiled.checked ? 'No unfiled messages.' : 'No messages.'));
    this.timeline.replaceChildren(...cards);
  }

  fileLink(card,message,binding,label,file,select,inline=false) {
    if (!file) { card.append(el('span',label+' · unavailable')); return; }
    const verify = async () => {
      const current = select(await this.request({...binding,action:'show',id:message.id}));
      if (!current) throw Error('This file is no longer verified at the recorded location.');
      return current;
    };
    card.append(button(label,()=>this.run(async()=>{
      const current = await verify();
      await this.openFile(current);
      await this.leave(message.id);
    })));
    if (!inline && this.preview && /\.(avif|gif|jpe?g|png|webp)$/i.test(file.path)) {
      const details = el('details');
      details.append(el('summary','Preview '+label));
      details.ontoggle = () => {
        if (!details.open || details.querySelector('img')) return;
        void this.run(async()=>{
          const source = await this.preview(await verify());
          if (!source || !details.isConnected || !details.open) return;
          const image = el('img');
          image.alt = label;
          image.src = source;
          details.append(image);
        });
      };
      card.append(details);
    }
  }

  async close() {
    if (this.busy || this.sending || this.closing || this.sheet?.busy || this.sheet?.sending) return;
    this.closing = true;
    try {
      await this.opening;
      if (!this.ready && (this.content.value || this.title.value)) return;
      await Promise.all([this.flush(),this.sheet?.flush()]);
      this.sequence++;
      clearTimeout(this.feedbackTimer);
      if (this.asTask && !this.mobile) await this.fold?.();
      if (this.asTask && this.mobile && !matchMedia('(prefers-reduced-motion: reduce)').matches) {
        const exit=this.dialog.animate([{transform:'none',opacity:1},{transform:'translateY(12%) scale(.94,.82)',opacity:0}],
          {duration:125,easing:'ease-in'});
        await exit.finished.catch(()=>{});
      }
      this.dialog.close();
      if (this.browsing) this.setHistory(false);
      this.hideMenu();
      await this.dismiss?.();
    } catch (error) { this.error.textContent = error.message; }
    finally { this.closing = false; }
  }

  leave(id) {
    this.selectedMessage = id;
    this.restoreSelection = true;
    return this.close();
  }
}
