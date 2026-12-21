import DOMPurify from 'dompurify';
const element=(tag,cls,text)=>{const node=document.createElement(tag);if(cls)node.className=cls;if(text!==undefined)node.textContent=text;return node;};
const tags=['h1','h2','h3','h4','h5','h6','p','br','strong','b','em','i','u','s','sup','sub','ul','ol','li','table','thead','tbody','tr','td','th','blockquote','pre','code','a','span','hr'];
export function sanitizedDocument(html){return DOMPurify.sanitize(html,{ALLOWED_TAGS:tags,ALLOWED_ATTR:['href','id','colspan','rowspan'],ALLOW_DATA_ATTR:false,ALLOW_ARIA_ATTR:false});}

export class DocumentPreview{
 constructor({url,name,load,download,external,icon,notice,onReady=()=>{}}){
  Object.assign(this,{url,name,load,download,external,icon,notice,onReady});this.scale=100;
  this.dom=element('section','document-preview');this.dom.setAttribute('aria-label',name);
  const tools=element('div','view-controls'),button=(label,symbol,run)=>{const b=element('button','icon');b.type='button';b.setAttribute('aria-label',label);b.dataset.tooltip=label;b.append(icon(symbol));b.onclick=()=>Promise.resolve().then(run).catch(error=>notice(error.message));return b;};
  this.label=element('span','section-qualification','Word · read-only');
  const zoom=step=>{this.scale=Math.max(70,Math.min(160,this.scale+step));this.article.style.fontSize=`${this.scale*16/100}px`;};
  tools.append(this.label,button('Decrease document text size','minus',()=>zoom(-10)),button('Increase document text size','plus',()=>zoom(10)),button('Save original document copy','download',download));
  this.status=element('p','section-qualification','Opening Word document…');this.status.setAttribute('role','status');
  this.article=element('article','word-reading-preview');this.dom.append(tools,this.status,this.article);
  this.article.addEventListener('click',event=>{const link=event.target.closest('a');if(!link)return;event.preventDefault();const href=link.getAttribute('href');if(href?.startsWith('#')){let id;try{id=decodeURIComponent(href.slice(1));}catch{return;}[...this.article.querySelectorAll('[id]')].find(node=>node.id===id)?.scrollIntoView({block:'start'});}else if(/^https?:\/\//i.test(href||''))Promise.resolve(external(href)).catch(error=>notice(error.message));});
 }
 async mount(){
  if(this.started)return;this.started=true;const start=performance.now();
  try{const result=await this.load(this.url);if(this.destroyed)return;this.article.innerHTML=sanitizedDocument(result.html);
   for(const link of this.article.querySelectorAll('a')){const href=link.getAttribute('href')||'';if(!/^(?:https?:\/\/|#)/i.test(href))link.removeAttribute('href');}
   this.status.textContent=result.qualification;this.label.textContent='Word · read-only';
   const headings=[...this.article.querySelectorAll('h1,h2,h3')];
   if(headings.length){const outline=element('nav','word-outline');outline.setAttribute('aria-label','Document outline');for(const [i,heading]of headings.slice(0,100).entries()){const b=element('button','',heading.textContent);b.onclick=()=>heading.scrollIntoView({block:'start'});outline.append(b);}const body=element('div','word-preview-body');this.article.replaceWith(body);body.append(outline,this.article);}
   this.onReady(performance.now()-start);
  }catch(error){if(!this.destroyed){this.status.classList.add('warning');this.status.textContent=`Preview unavailable: ${error.message} Save the original to open it in its usual app.`;}}
 }
 flush(){}
 destroy(){this.destroyed=true;}
}
