import {themeOptions,themeID,loadTheme,saveTheme,applyTheme} from './themes.js';
import {syntaxThemes} from './syntax-themes.js';
import {selectControl} from './choice-controls.js';
import {loadEditorPreferences,saveEditorPreferences,shortcuts} from './editor-preferences.js';
import {accents} from './vira-appearance.js';

const node=(tag,cls,text)=>{const n=document.createElement(tag);if(cls)n.className=cls;if(text!==undefined)n.textContent=text;return n;};
const categories=[{id:'theme',name:'Appearance',icon:'palette'},{id:'editor',name:'Editor',icon:'text-cursor-input'},
  {id:'files',name:'Files',icon:'folder'},{id:'updates',name:'Updates',icon:'download'},{id:'shortcuts',name:'Shortcuts',icon:'keyboard'}];

export class Settings{
  constructor({dialog,trigger,icon,icons,notice,syntaxChanged,preferencesChanged,api,fileVisibility}){
    Object.assign(this,{dialog,trigger,icon,icons,notice,syntaxChanged,preferencesChanged,api,fileVisibility});this.category='theme';
    dialog.setAttribute('aria-labelledby','settings-heading');
    dialog.addEventListener('close',()=>{const target=this.opener?.isConnected&&!this.opener.closest('dialog:not([open])')?this.opener:this.trigger;target.focus({preventScroll:true});});
    let outside=false;
    const isOutside=e=>{const r=dialog.getBoundingClientRect();return e.target===dialog&&(e.clientX<r.left||e.clientX>r.right||e.clientY<r.top||e.clientY>r.bottom);};
    dialog.addEventListener('pointerdown',e=>outside=isOutside(e));
    dialog.addEventListener('click',e=>{if(outside&&isOutside(e))dialog.close();outside=false;});
  }
  open(category){
    if(this.dialog.open){if(category&&categories.some(c=>c.id===category)){this.category=category;this.renderCategory();}this.dialog.querySelector('.settings-content')?.focus();return;}
    if(document.querySelector('dialog[open]'))return;
    this.opener=document.activeElement===document.body?this.trigger:document.activeElement;
    if(category&&categories.some(c=>c.id===category))this.category=category;
    this.dialog.replaceChildren();const shell=node('div','settings-shell'),sidebar=node('aside','settings-sidebar');
    const header=node('h2','settings-title','Settings');header.id='settings-heading';sidebar.append(header);
    const nav=node('nav','settings-categories');nav.setAttribute('aria-label','Settings categories');
    for(const item of categories){const b=node('button','settings-category');b.type='button';b.dataset.category=item.id;b.append(this.icon(item.icon),node('span','',item.name));
      b.onclick=()=>{this.category=item.id;this.renderCategory();};nav.append(b);}
    sidebar.append(nav);this.content=node('section','settings-content');this.content.tabIndex=-1;this.content.setAttribute('aria-live','polite');
    const close=node('button','icon settings-close');close.type='button';close.setAttribute('aria-label','Close settings');close.dataset.tooltip='Close settings';close.append(this.icon('x'));close.onclick=()=>this.dialog.close();
    shell.append(sidebar,this.content,close);this.dialog.append(shell);this.renderCategory();this.dialog.showModal();this.icons(this.dialog);
    nav.querySelector(`[data-category="${this.category}"]`).focus();
  }
  selectTheme(id){
    if(themeID(id)!==id)throw Error('Unknown workspace theme');
    applyTheme(document,id);
    if(!saveTheme(id))this.notice('Theme applied for this session. The preference could not be saved.');
    for(const input of this.dialog.querySelectorAll('input[name="workspace-theme"]'))input.checked=input.value===id;
    if(this.viraOptions)this.viraOptions.hidden=id!=='vira'||!this.appearance?.pack;
  }
  renderCategory(){
    this.renderSerial=(this.renderSerial||0)+1;
    for(const button of this.dialog.querySelectorAll('.settings-category')){const active=button.dataset.category===this.category;button.classList.toggle('selected',active);if(active)button.setAttribute('aria-current','page');else button.removeAttribute('aria-current');}
    this.content.replaceChildren();this.content.scrollTop=0;
    if(this.category==='theme')this.renderThemes();else if(this.category==='files')this.renderFiles();else if(this.category==='updates')this.renderUpdates();else if(this.category==='shortcuts')this.renderShortcuts();else this.renderEditor();
    this.content.querySelector('h1')?.setAttribute('id','settings-section-heading');
    this.content.setAttribute('aria-labelledby','settings-section-heading');
    this.icons(this.dialog);
  }
  renderThemes(){
    const h=node('h1','','Appearance');h.id='settings-section-heading';this.content.setAttribute('aria-labelledby',h.id);this.content.append(h);
    const group=node('fieldset','theme-options');const legend=node('legend','sr-only','Workspace theme');group.append(legend);
    const current=themeID(document.documentElement.dataset.theme||loadTheme());
    for(const theme of themeOptions){
      const label=node('label','theme-option'),input=node('input');input.type='radio';input.name='workspace-theme';input.value=theme.id;input.checked=theme.id===current;
      if(theme.id==='vira'&&!this.appearance?.pack){input.disabled=true;label.dataset.tooltip='Import the locally installed VIRA pack first';}
      const preview=node('span','theme-preview');preview.dataset.previewTheme=theme.id;preview.setAttribute('aria-hidden','true');
      const side=node('span','theme-preview-sidebar');for(let i=0;i<5;i++)side.append(node('span'));
      const page=node('span','theme-preview-page');page.append(node('span','theme-preview-heading'));
      for(let i=0;i<3;i++)page.append(node('span','theme-preview-line'));
      const accent=node('span','theme-preview-colors');for(const tone of ['accent','link','success','warning','danger']){const swatch=node('i');swatch.className=`swatch-${tone}`;accent.append(swatch);}page.append(accent);preview.append(side,page);
      const caption=node('span','theme-caption');caption.append(node('span','',theme.name),node('span','theme-check'));caption.lastChild.append(this.icon('check'));
      label.append(input,preview,caption);input.onchange=()=>{if(input.checked)this.selectTheme(theme.id);};group.append(label);
    }
    this.content.append(group);
    const row=node('div','settings-row'),controls=node('div','settings-actions'),value=node('button','quiet-action','100%');value.dataset.zoomValue='true';value.setAttribute('aria-label','Reset interface zoom');value.dataset.tooltip='Reset interface zoom';
    const change=async action=>{try{this.zoomChanged(await this.api.zoom({action}));}catch(error){this.notice(error.message);}};
    for(const [action,symbol,label]of [['out','minus','Zoom out'],['in','plus','Zoom in']]){const b=node('button','icon');b.type='button';b.setAttribute('aria-label',label);b.dataset.tooltip=label;b.append(this.icon(symbol));b.onclick=()=>change(action);controls.append(b);}
    value.onclick=()=>change('reset');controls.insertBefore(value,controls.lastChild);row.append(node('span','','Interface size'),controls);this.content.append(row);
    this.api.zoom?.({action:'status'}).then(result=>{if(value.isConnected)this.zoomChanged(result);}).catch(()=>{});
    const local=node('div','settings-row'),status=node('span','muted',this.appearance?.pack?`Local VIRA · ${this.appearance.pack.version}`:'VIRA is not imported on this Mac');
    local.append(status,this.button(this.appearance?.pack?'Refresh local pack':'Import from Cursor',async()=>{await this.appearance.import();this.renderCategory();}));this.content.append(local);
    if(this.appearance?.error)this.content.append(node('p','field-error',this.appearance.error));
    this.viraOptions=node('details','vira-customisation');
    this.viraOptions.hidden=current!=='vira'||!this.appearance?.pack;
    this.viraOptions.append(node('summary','','Customise VIRA'));
    const controlsPanel=node('div');
    this.viraOptions.append(controlsPanel);
    this.viraOptions.ontoggle=()=>{
      if(this.viraOptions.open&&!controlsPanel.hasChildNodes()){
        this.renderVira(controlsPanel);
        this.icons(controlsPanel);
      }
    };
    this.content.append(this.viraOptions);
  }
  renderVira(panel){
    const appearance=this.appearance;if(!appearance?.pack)return;
    const p=appearance.prefs,update=patch=>{appearance.update(patch);if(appearance.saveFailed)this.notice('Appearance changed for this session. The preference could not be saved.');};
    const row=(label,control)=>{const line=node('div','settings-row');line.append(node('span','',label),control);panel.append(line);return control;};
    let family,style;
    const syncIcons=()=>{
      const current=appearance.prefs;
      if(family){family.setValue(current.followFamily?current.family:current.iconFamily);family.querySelector('button').disabled=current.followFamily;}
      if(style){style.setValue(current.followStyle?current.outlinedFolders?'outline':'solid':current.uiStyle);style.querySelector('button').disabled=current.followStyle;}
    };
    const choose=(key,label,values)=>{const select=selectControl({name:`vira-${key}`,label,value:p[key],items:values.map(v=>typeof v==='string'?{value:v,label:v}:v)});select.addEventListener('change',event=>{update({[key]:event.target.value});syncIcons();});return row(label,select);};
    const toggle=(key,label,after)=>{const input=node('input');input.type='checkbox';input.checked=p[key];input.setAttribute('aria-label',label);input.onchange=()=>{update({[key]:input.checked});after?.(input.checked);};row(label,input);return input;};
    const families=[...new Set(appearance.pack.variants.map(v=>v.family))];
    panel.append(node('h2','','Colours'));
    choose('family','Colour family',families);toggle('highContrast','High contrast');
    const swatches=node('div','vira-swatches');swatches.setAttribute('role','group');swatches.setAttribute('aria-label','Accent colour');
    let custom;
    for(const [name,color]of Object.entries(accents)){const button=node('button','vira-swatch');button.type='button';button.setAttribute('aria-label',name);button.dataset.tooltip=name;button.setAttribute('aria-pressed',String(p.accent===name&&!p.customAccent));button.style.setProperty('--swatch',color);
      button.onclick=()=>{update({accent:name,customAccent:''});custom.value='';for(const candidate of swatches.children)candidate.setAttribute('aria-pressed',String(candidate===button));};swatches.append(button);}
    row('Accent',swatches);
    custom=node('input','vira-hex');custom.type='text';custom.placeholder='#RRGGBB';custom.maxLength=7;custom.value=p.customAccent;custom.setAttribute('aria-label','Custom accent colour');custom.autocomplete='off';custom.spellcheck=false;
    custom.onchange=()=>{const value=custom.value.trim();if(value&&!/^#[\da-f]{6}$/i.test(value)){custom.setAttribute('aria-invalid','true');this.notice('Use a six-digit hex colour, such as #80cbc4.');return;}custom.removeAttribute('aria-invalid');update({customAccent:value});for(const button of swatches.children)button.setAttribute('aria-pressed',String(!value&&button.getAttribute('aria-label')===appearance.prefs.accent));};
    custom.onkeydown=event=>{if(event.key==='Enter'){event.preventDefault();custom.blur();}};row('Custom accent',custom);
    choose('intensity','Accent intensity',[{value:'soft',label:'Soft'},{value:'normal',label:'Normal'},{value:'vivid',label:'Vivid'}]);
    panel.append(node('h2','','Icons'));
    toggle('followFamily','File icons follow colour family',syncIcons);family=choose('iconFamily','File icon family',families);
    toggle('outlinedFolders','Outlined folder icons',syncIcons);toggle('folderAccent','Tint expanded folders with accent');
    toggle('followStyle','UI icons follow folder style',syncIcons);style=choose('uiStyle','UI icon style',[{value:'solid',label:'Solid'},{value:'outline',label:'Outline'}]);syncIcons();
    panel.append(node('h2','','Interface'));
    for(const [key,label]of [['borders','Panel borders'],['shadows','Popup shadows'],['contrastedTabs','Contrasted tabs'],['topTabIndicator','Top tab indicator'],['hideArrows','Hide explorer arrows']])toggle(key,label);
    panel.append(node('h2','','Editor'));
    toggle('syntax','Use VIRA code colours');toggle('disableItalics','Disable syntax italics');toggle('solidLine','Solid active-line highlight');
    panel.append(this.button('Reset VIRA customisation',()=>{appearance.reset();panel.replaceChildren();this.renderVira(panel);this.icons(panel);}));
  }
  zoomChanged({factor}){const value=this.dialog.querySelector('[data-zoom-value]');if(value)value.textContent=`${Math.round(factor*100)}%`;}
  renderEditor(){
    const h=node('h1','','Editor');h.id='settings-section-heading';this.content.setAttribute('aria-labelledby',h.id);this.content.append(h);
    const row=node('div','settings-row');const title=node('span','','Code highlighting');
    let current='one-dark';try{current=localStorage.getItem('syntax-theme')||current;}catch{}
    const select=selectControl({name:'syntax-theme',label:'Code highlighting',value:syntaxThemes.some(t=>t.id===current)?current:'one-dark',items:syntaxThemes.map(t=>({value:t.id,label:t.name}))});
    select.addEventListener('change',event=>this.syntaxChanged(event.target.value));row.append(title,select);this.content.append(row);
    const prefs=loadEditorPreferences(localStorage);
    const attachment=node('div','settings-row');attachment.append(node('span','','New attachments'),node('span','muted','Attachments/ beside the note'));this.content.append(attachment);
    for(const [key,label,min,max,step]of [['fontSize','Text size',12,26,1],['lineHeight','Line spacing',1.3,2.2,.05],['width','Readable width',540,1400,20]]){
      const line=node('label','settings-row'),input=node('input');input.type='number';input.min=min;input.max=max;input.step=step;input.value=prefs[key];input.setAttribute('aria-label',label);input.onchange=()=>{if(!input.validity.valid)return;const next={...loadEditorPreferences(localStorage),[key]:Number(input.value)};if(!saveEditorPreferences(localStorage,next))this.notice('Preference changed for this session only.');this.preferencesChanged?.(next);};line.append(node('span','',label),input);this.content.append(line);
    }
    const line=node('label','settings-row'),input=node('input');input.type='checkbox';input.checked=prefs.propertiesCollapsed;input.onchange=()=>{const next={...loadEditorPreferences(localStorage),propertiesCollapsed:input.checked};saveEditorPreferences(localStorage,next);this.preferencesChanged?.(next);};line.append(node('span','','Collapse properties by default'),input);this.content.append(line);
  }
  renderShortcuts(){
    this.content.append(node('h1','','Shortcuts'));const input=node('input','table-filter'),list=node('div','shortcut-list');input.placeholder='Find a shortcut';input.setAttribute('aria-label','Find a shortcut');
    const render=()=>{list.replaceChildren();const q=input.value.toLowerCase();for(const [group,label,keys]of shortcuts.filter(row=>row.join(' ').toLowerCase().includes(q))){const row=node('div','settings-row');row.append(node('span','',label),node('kbd','',keys.replaceAll('Mod',navigator.platform.includes('Mac')?'⌘':'Ctrl')));list.append(row);}if(!list.children.length)list.append(node('p','muted','No matching shortcuts.'));};input.oninput=render;this.content.append(input,list);render();
  }
  button(label,run){const b=node('button','quiet-action',label);b.type='button';b.onclick=async()=>{b.disabled=true;try{await run();}catch(error){this.notice(error.message);}finally{b.disabled=false;}};return b;}
  renderFiles(){
    const heading=node('h1','','Files');heading.id='settings-section-heading';
    this.content.setAttribute('aria-labelledby',heading.id);
    const row=node('div','settings-row');
    const filter=selectControl({name:'file-filter',label:'File visibility',value:this.fileVisibility.current(),items:this.fileVisibility.modes});
    filter.addEventListener('change',event=>this.fileVisibility.change(event.target.value));
    row.append(node('span','','File visibility'),filter);
    this.content.append(heading,row);
  }
  async renderUpdates(){
    const content=this.content,serial=this.renderSerial;content.append(node('h1','','Updates'));
    try{const state=await this.api.updates({action:'status'});if(this.category!=='updates'||this.renderSerial!==serial)return;
      content.append(node('p','',`Installed ${state.version}`),node('p','muted',state.message||state.state));
      if(state.lastChecked)content.append(node('p','muted','Last checked '+new Date(state.lastChecked).toLocaleString(undefined,{dateStyle:'medium',timeStyle:'short'})));
      if(state.available)content.append(node('h2','',`Version ${state.available.version}`),node('p','',state.available.notes||''));
      const actions=node('div','settings-actions');
      if(['idle','current','failed','available'].includes(state.state))actions.append(this.button('Check for updates',async()=>{await this.api.updates({action:'check'});this.renderCategory();}));
      if(state.state==='available')actions.append(this.button('Download update',async()=>{await this.api.updates({action:'download'});this.renderCategory();}));
      if(state.state==='ready')actions.append(this.button('Restart and install',()=>this.api.updates({action:'install'})));
      content.append(actions);
    }catch(error){if(this.category==='updates')content.append(node('p','field-error',error.message));}
  }
}
