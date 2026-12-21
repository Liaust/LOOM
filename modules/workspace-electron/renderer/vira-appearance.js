export const viraKey='workspace-vira-appearance';
export const accents=Object.freeze({Vira:'#c792ea',White:'#ffffff',Tomato:'#f07178',Orange:'#f78c6c',Yellow:'#ffcb6b','Acid Lime':'#d4ff00',Lime:'#c3e88d',Teal:'#80cbc4','Bright Teal':'#00e5c0',Cyan:'#89ddff',Blue:'#82aaff',Indigo:'#8c9eff',Purple:'#c792ea',Pink:'#ff9cac'});
export const defaults=Object.freeze({family:'Anthracite',highContrast:true,accent:'Teal',customAccent:'',intensity:'vivid',iconFamily:'Anthracite',followFamily:true,outlinedFolders:false,uiStyle:'solid',followStyle:true,folderAccent:true,borders:false,shadows:true,contrastedTabs:false,topTabIndicator:false,hideArrows:true,syntax:true,disableItalics:false,solidLine:false});
export function preferences(value={}){
  const result={...defaults};for(const key of Object.keys(defaults)){
    if(typeof defaults[key]==='boolean'){if(typeof value[key]==='boolean')result[key]=value[key];}
  }
  for(const key of ['family','iconFamily'])if(typeof value[key]==='string'&&/^[A-Za-z]{2,20}$/.test(value[key]))result[key]=value[key];
  if(Object.hasOwn(accents,value.accent))result.accent=value.accent;
  if(['soft','normal','vivid'].includes(value.intensity))result.intensity=value.intensity;
  if(['solid','outline'].includes(value.uiStyle))result.uiStyle=value.uiStyle;
  if(/^#[\da-f]{6}$/i.test(value.customAccent||''))result.customAccent=value.customAccent.toLowerCase();
  return result;
}
export function loadPreferences(storage=globalThis.localStorage){try{return preferences(JSON.parse(storage.getItem(viraKey)||'{}'));}catch{return preferences();}}
const validColor=value=>typeof value==='string'&&/^#[\da-f]{6}([\da-f]{2})?$/i.test(value);
export function blend(a,b,weight){return '#'+[1,3,5].map(i=>Math.round(parseInt(a.slice(i,i+2),16)*weight+parseInt(b.slice(i,i+2),16)*(1-weight)).toString(16).padStart(2,'0')).join('');}
export function palette(variant,prefs){
  const colors=variant?.colors||{},get=(key,fallback)=>validColor(colors[key])?colors[key]:fallback;
  const bg=get('editor.background','#151719'),text=get('editor.foreground','#ccdbe3'),chrome=get('sideBar.background',bg),line=get('panel.border',blend(text,bg,.12));
  const accent=blend(prefs.customAccent||accents[prefs.accent],bg,{soft:.55,normal:.78,vivid:1}[prefs.intensity]);
  return {bg,surface:get('editorWidget.background',chrome),raised:get('dropdown.background',chrome),field:get('input.background',bg),chrome,rail:get('activityBar.background',chrome),navigation:chrome,
    'frame-line':prefs.borders?line:'transparent',line,border:get('input.border',blend(text,bg,.28)),text,heading:text,muted:get('descriptionForeground',blend(text,bg,.7)),subtle:blend(text,bg,.55),accent,focus:accent,
    link:get('textLink.foreground',accent),'link-line':blend(accent,bg,.5),hover:get('list.hoverBackground',blend(text,bg,.07)),selected:get('list.activeSelectionBackground',blend(accent,bg,.17)),
    'selected-inactive':get('list.inactiveSelectionBackground',blend(text,bg,.1)),'text-selection':get('editor.selectionBackground',blend(accent,bg,.25)),danger:get('errorForeground','#f07178'),warning:get('editorWarning.foreground','#ffcb6b'),success:get('gitDecoration.addedResourceForeground','#c3e88d'),info:get('editorInfo.foreground','#82aaff'),
    chip:blend(accent,bg,.14),'chip-text':accent,'code-bg':get('textCodeBlock.background',bg),'code-text':text,'primary-bg':blend(accent,bg,.22),'primary-border':blend(accent,bg,.5),'primary-hover':blend(accent,bg,.3),scrollbar:blend(text,bg,.25),'chart-grid':blend(text,bg,.08),'chart-neutral':blend(text,bg,.6),
    'md-strong':get('textLink.foreground',accent),'md-emphasis':'#a7c7a5','md-strong-emphasis':accent};
}
export function variantFor(pack,prefs){return pack?.variants?.find(v=>v.family===prefs.family&&v.highContrast===prefs.highContrast)||pack?.variants?.find(v=>v.family===prefs.family)||pack?.variants?.[0];}
export function fileAsset(pack,prefs,{name,directory=false,expanded=false}){
  const family=prefs.followFamily?prefs.family:prefs.iconFamily;
  const map=pack?.files?.[`vira-icons-${family.toLowerCase()}`];if(!map)return null;
  const names=directory?(expanded?map.folderNamesExpanded:map.folderNames):map.fileNames;
  let id=names?.[name]||names?.[name.toLowerCase()];
  if(!directory&&!id){const parts=name.toLowerCase().split('.');for(let i=1;i<parts.length&&!id;i++)id=map.fileExtensions?.[parts.slice(i).join('.')];}
  id ||= directory?(expanded?map.folderExpanded:map.folder):map.file;
  const url=map.definitions?.[id]?.[prefs.outlinedFolders?'outlined':'filled'];
  return /^loom-theme:\/\/pack\/[a-f0-9-]+\/[a-f0-9]+\.svg$/.test(url||'')?url:null;
}
const aliases={'folder-open':'folder','file-text':'files','file-type':'file-code',settings:'settings-gear',x:'close',plus:'add',minus:'remove','refresh-cw':'refresh','square-pen':'edit',palette:'paintcan','trash-2':'trash','circle-alert':'warning','circle-check':'pass','file-plus':'new-file','folder-plus':'new-folder',download:'cloud-download','circle':'circle-large-outline'};
let active=null;
export const activeVira=()=>active?.enabled?active:null;

export class ViraAppearance{
  constructor({document,api,storage=globalThis.localStorage,changed=()=>{},assetURL=url=>url,device='this Mac'}){Object.assign(this,{document,api,storage,changed,assetURL,device});this.prefs=loadPreferences(storage);this.pack=null;this.error=null;
    this.style=document.createElement('style');if(typeof __LOOM_EDITOR_NONCE__!=='undefined')this.style.nonce=__LOOM_EDITOR_NONCE__;document.head.append(this.style);active=this;
    document.defaultView.addEventListener('workspace-theme-changed',()=>{this.missingFallback=false;this.apply();});
  }
  get enabled(){return this.document.documentElement.dataset.theme==='vira'&&!!this.pack;}
  async load(){try{this.accept(await this.api.appearance({action:'status'}));}catch(error){this.error=error.message;this.apply();}return this;}
  accept(status){this.pack=status.pack;this.error=status.error;
    if(this.pack&&this.missingFallback){this.document.documentElement.dataset.theme='vira';this.missingFallback=false;}
    this.apply();
  }
  async import(){this.accept(await this.api.appearance({action:'import'}));}
  update(patch){this.prefs=preferences({...this.prefs,...patch});try{this.storage.setItem(viraKey,JSON.stringify(this.prefs));this.saveFailed=false;}catch{this.saveFailed=true;}this.apply();}
  reset(){this.update(defaults);}
  apply(){
    const root=this.document.documentElement,p=this.prefs,v=variantFor(this.pack,p),tokens=palette(v,p);
    if(root.dataset.theme==='vira'&&!this.pack){root.dataset.theme='graphite-jade';this.missingFallback=true;this.error ||= `VIRA is unavailable on ${this.device}. Import the local pack to restore it.`;}
    // Only validated colour tokens and fixed CSS identifiers enter the stylesheet.
    let css=`:root[data-theme="vira"],[data-preview-theme="vira"]{${Object.entries(tokens).map(([key,value])=>`--${key}:${value}`).join(';')}}`;
    const product=this.product();this.fontNames={};let index=0;
    for(const [id,url]of Object.entries(product?.fonts||{})){if(!/^loom-theme:\/\/pack\/[a-f0-9-]+\/[a-f0-9]+\.woff2$/.test(url))continue;const source=this.assetURL(url);if(!source)continue;const font=`loom-vira-${index++}`;this.fontNames[id]=font;css+=`@font-face{font-family:${font};src:url("${source}") format("woff2");font-display:swap;}`;}
    this.style.textContent=css;
    for(const [key,value]of Object.entries({borders:p.borders,shadows:p.shadows,contrastedTabs:p.contrastedTabs,topTabIndicator:p.topTabIndicator,hideArrows:p.hideArrows,solidLine:p.solidLine}))root.dataset[`vira${key[0].toUpperCase()+key.slice(1)}`]=String(value);
    this.changed();
  }
  product(){const p=this.prefs,outline=p.followStyle?p.outlinedFolders:p.uiStyle==='outline';return this.pack?.products?.[outline?'viraOutline':'viraUIIcons'];}
  refreshIcons(root,createLucide){
    const nodes=[...root.querySelectorAll('[data-lucide],[data-vira-ui],[data-file-icon]')];
    for(const old of nodes){
      const name=old.dataset.viraUi||old.dataset.lucide;let replacement;
      if(this.enabled&&old.dataset.fileIcon){
        const raw=fileAsset(this.pack,this.prefs,{name:old.dataset.fileName,directory:old.dataset.fileDirectory==='true',expanded:old.dataset.fileExpanded==='true'}),url=raw&&this.assetURL(raw);
        if(url){replacement=this.document.createElement('span');replacement.className='vira-file-icon';
          const expanded=old.dataset.fileDirectory==='true'&&old.dataset.fileExpanded==='true';
          if(expanded&&this.prefs.folderAccent){replacement.classList.add('vira-folder-tint');replacement.style.maskImage=`url("${url}")`;}
          else{const img=this.document.createElement('img');img.src=url;img.alt='';img.draggable=false;replacement.append(img);}
        }
      }else if(this.enabled&&name){
        const def=this.product()?.definitions?.[aliases[name]||name];
        if(def&&this.fontNames[def.font]){replacement=this.document.createElement('span');replacement.className='vira-ui-icon';replacement.textContent=def.character;replacement.style.fontFamily=this.fontNames[def.font];}
      }
      if(!replacement&&old.dataset.viraUi){replacement=this.document.createElement('i');replacement.dataset.lucide=name;}
      if(replacement){for(const attribute of old.attributes)if(attribute.name.startsWith('data-')||attribute.name==='aria-hidden')replacement.setAttribute(attribute.name,attribute.value);
        replacement.removeAttribute('data-lucide');if(name)replacement.dataset.viraUi=name;
        for(const cls of old.classList)if(!cls.startsWith('lucide')&&!cls.startsWith('vira-'))replacement.classList.add(cls);
        replacement.setAttribute('aria-hidden','true');old.replaceWith(replacement);
        if(replacement.tagName==='I'){delete replacement.dataset.viraUi;replacement.dataset.lucide=name;}
      }
    }
    createLucide(root);
  }
}
