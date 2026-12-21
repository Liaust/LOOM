import {createElement,icons} from 'lucide';
import {InboxView} from './inbox-view.js';
import {ViraAppearance} from './vira-appearance.js';

const api = window.capture;
const appearance = new ViraAppearance({document,api});
const theme = appearance.load();
let roots = [];
const motion=()=>!matchMedia('(prefers-reduced-motion: reduce)').matches;
const inbox = new InboxView({
  split:async(open,note)=>{
    const sheet=note.sheet;
    const historyX=note.history.getBoundingClientRect().left;
    const {dx}=await api.inbox({action:'split',open});
    document.body.classList.toggle('split',open);
    note.task.hidden=open;
    if (!open) { sizeToText(); return; }
    sheet.fold=async()=>{
      if (!motion()) return;
      const end=sheet.dialog.animate([
        {clipPath:'inset(0 round 20px)'},{clipPath:'inset(0 calc(100% - 52px) calc(100% - 52px) 0 round 26px)'}
      ],{duration:160,easing:'ease-in',fill:'forwards'});
      try { await end.finished; } finally { end.cancel(); }
    };
    void sheet.open();
    measure.observe(sheet.content.view.contentDOM);
    measure.observe(sheet.title);
    measure.observe(sheet.error);
    sizeToText();
    if (!motion()) return;
    const easing='cubic-bezier(.2,.82,.22,1)';
    const offset=historyX+dx-note.history.getBoundingClientRect().left;
    for (const [part,x] of [[note.dialog,dx],[note.history,offset]]) {
      if (x) part.animate([{transform:'translateX('+x+'px)'},{transform:'none'}],{duration:290,easing});
    }
    sheet.dialog.animate([
      {clipPath:'inset(0 calc(100% - 52px) calc(100% - 52px) 0 round 26px)', transform:'translateX('+dx+'px)'},
      {clipPath:'inset(0 6% 14% 0 round 36px)',offset:.52},
      {clipPath:'inset(0 round 20px)',transform:'none'}
    ],{duration:340,easing});
    for (const part of sheet.dialog.children) {
      part.animate([{opacity:0,transform:'translateY(-5px)'},{opacity:1,transform:'none'}],{duration:185,delay:90,fill:'backwards',easing});
    }
  },
  icon:name=>createElement(icons[name.replace(/(^|-)([a-z])/g,(_,dash,c)=>c.toUpperCase())]),
  request:async input=>{
    const result = await api.inbox(input);
    if (input.action==='draft') roots = result.roots;
    return result;
  },
  roots:()=>roots,
  selected:()=>localStorage.getItem('active-box') || 'box',
  pick:(_,taskSheet)=>api.inbox({action:'pick',taskSheet}),
  paste:taskSheet=>api.inbox({action:'paste',taskSheet}),
  drop:api.drop,
  external:url=>api.inbox({action:'external',url}),
  openFile:file=>api.inbox({action:'reveal',file}),
  openTask:task=>api.inbox({action:'reveal',task}),
  preview:file=>api.inbox({action:'preview',file}),
  dismiss:()=>window.close()
});
// The clear space under the two buttons must not intercept clicks in other apps.
document.body.append(inbox.task,inbox.history);
const grip=document.createElement('span');
grip.className='capture-grip';
grip.title='Move Inbox';
grip.append(createElement(icons.Inbox));
inbox.dialog.prepend(grip);

// Measure the document, not the scroller: the latter already fills the
// window and would prevent the bar shrinking after a send.
let requestedHeight=0;
function sizeToText() {
  const sheet=inbox.sheet;
  const noteHeight=inbox.browsing?480:Math.max(60,inbox.content.view.contentDOM.offsetHeight+26+inbox.error.offsetHeight);
  const taskHeight=sheet?.dialog.open?Math.max(322,
    sheet.content.view.contentDOM.offsetHeight+sheet.title.offsetHeight+sheet.error.offsetHeight+166):0;
  inbox.dialog.style.setProperty('--writing-height',noteHeight+'px');
  if (sheet) sheet.dialog.style.setProperty('--writing-height',taskHeight+'px');
  const height=Math.max(noteHeight,taskHeight)+20;
  if (requestedHeight===height) return;
  requestedHeight=height;
  void api.inbox({action:'fit',height});
}
const measure=new ResizeObserver(sizeToText);
for (const part of [inbox.content.view.contentDOM,inbox.error,inbox.reader]) measure.observe(part);
let passthrough=false;
window.addEventListener('mousemove',event=>{
  const clear=event.target===document.body && event.clientX<innerWidth-8 &&
    event.clientY>8 && event.clientY<innerHeight-8 && event.buttons===0;
  if (clear===passthrough) return;
  passthrough=clear;
  void api.inbox({action:'passthrough',enabled:clear});
});
document.addEventListener('keydown',event=>{
  if (event.key!=='Escape' || event.isComposing || event.repeat) return;
  event.preventDefault();
  if (inbox.sheet?.dialog.open) void inbox.sheet.close();
  else if (inbox.browsing) inbox.setHistory(false);
  else void inbox.close();
},true);
window.beginRecovery = async()=>{
  for (const view of [inbox,inbox.sheet]) if (view) view.dialog.inert = true;
  try { await Promise.all([inbox.flush(),inbox.sheet?.flush()]); }
  catch (error) { window.endRecovery(); throw error; }
};
window.endRecovery = ()=>{
  for (const view of [inbox,inbox.sheet]) if (view) view.dialog.inert = false;
};
api.onEvent(event=>{
  const active=inbox.sheet?.dialog.open?inbox.sheet:inbox;
  if (event.type==='manual-height') {
    document.body.style.setProperty('--manual-height',Math.max(60,event.height-20)+'px');
  } else if (event.type==='write') active.setHistory(false);
  else void active.run(()=>active.refresh());
});
void Promise.all([theme,inbox.open()]).then(()=>api.ready());
