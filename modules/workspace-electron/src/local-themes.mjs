import {readFile,writeFile,mkdir,rename,readdir,lstat,realpath,rm} from 'node:fs/promises';
import path from 'node:path';
import {createHash,randomUUID} from 'node:crypto';

const jsonLimit=4*1024*1024,assetLimit=2*1024*1024;
const inside=(root,file)=>file.startsWith(root+path.sep);
const color=/^#[0-9a-f]{3,8}$/i;
const cleanColors=value=>Object.fromEntries(Object.entries(value||{}).filter(([k,v])=>k.length<150&&typeof v==='string'&&color.test(v)));

// Every component is checked: realpath alone would silently accept symlinked assets.
async function safeFile(root,relative,limit){
  if(typeof relative!=='string'||relative.includes('\\')||path.isAbsolute(relative))throw Error('Invalid theme asset path');
  const file=path.resolve(root,relative);if(!inside(root,file))throw Error('Theme asset escapes its local pack');
  let cursor=root;for(const part of path.relative(root,file).split(path.sep)){cursor=path.join(cursor,part);if((await lstat(cursor)).isSymbolicLink())throw Error('Linked theme assets are not supported');}
  const info=await lstat(file);if(!info.isFile()||info.size>limit)throw Error('Theme file is invalid or too large');
  return readFile(file);
}
const json=async(root,file)=>JSON.parse((await safeFile(root,file,jsonLimit)).toString('utf8'));

export class LocalThemes{
  constructor(directory,{extensions=path.join(process.env.HOME||'','.cursor/extensions')}={}){this.directory=directory;this.extensions=extensions;this.pack=null;}
  async load(){
    try{const pointer=JSON.parse(await readFile(path.join(this.directory,'current.json'),'utf8'));if(!/^[a-f0-9-]{36}$/.test(pointer.id))throw Error('Invalid pack identity');
      const root=path.join(this.directory,pointer.id);const pack=await json(root,'pack.json');
      if(pack.schema!==1||pack.id!==pointer.id||!pack.variants?.length||!Array.isArray(pack.assets))throw Error('Invalid local theme pack');
      this.pack=pack;
    }catch(error){this.pack=null;if(error.code!=='ENOENT')this.error='The local VIRA pack could not be read. Import it again in Theme settings.';}
    return this.status();
  }
  async discover(){
    const entries=await readdir(this.extensions,{withFileTypes:true}).catch(()=>[]),found=[];
    for(const entry of entries.filter(e=>e.isDirectory()&&e.name.startsWith('vira.vsc-vira-theme-'))){
      try{const root=await realpath(path.join(this.extensions,entry.name)),manifest=await json(root,'package.json');
        if(manifest.publisher==='vira'&&manifest.name==='vsc-vira-theme')found.push({root,version:manifest.version});
      }catch{/* A partial extension installation is not importable. */}
    }
    return found.sort((a,b)=>String(b.version).localeCompare(String(a.version),undefined,{numeric:true}))[0]||null;
  }
  status(){return {available:!!this.pack,pack:this.pack,error:this.error||null};}
  async importInstalled(){const found=await this.discover();if(!found)throw Error('Install VIRA in Cursor first, then import its local appearance pack.');return this.import(found.root);}
  async import(source){
    if(this.importing)throw Error('A theme import is already running');this.importing=true;
    let stage;
    try{
      const root=await realpath(source),manifest=await json(root,'package.json');
      if(manifest.publisher!=='vira'||manifest.name!=='vsc-vira-theme'||typeof manifest.version!=='string')throw Error('Not a VIRA appearance extension');
      const contributions=manifest.contributes||{};
      if(!contributions.themes?.length||contributions.themes.length>40||contributions.iconThemes?.length>20||contributions.productIconThemes?.length>4)throw Error('Unexpected VIRA appearance inventory');
      await mkdir(this.directory,{recursive:true,mode:0o700});
      const id=randomUUID();stage=path.join(this.directory,`.import-${id}`);await mkdir(stage,{mode:0o700});
      const assets=new Map(),memo=new Map();let total=0;
      const asset=async relative=>{
        const file=path.relative(root,path.resolve(root,relative));if(memo.has(file))return memo.get(file);
        const ext=path.extname(file).toLowerCase();if(!['.svg','.woff2'].includes(ext))throw Error('Unsupported theme asset type');
        const bytes=await safeFile(root,file,assetLimit);total+=bytes.length;
        if(total>64*1024*1024||memo.size>=3000)throw Error('Theme asset budget exceeded');
        if(ext==='.svg'){
          const svg=bytes.toString('utf8');
          if(!/^\s*(?:<\?xml[^>]*>\s*)?<svg[\s>]/i.test(svg)||/<(?:script|foreignObject)\b|\bon\w+\s*=|(?:href\s*=\s*["']\s*(?:https?:|\/\/|data:))|url\(\s*["']?https?:/i.test(svg))throw Error('Unsafe SVG icon');
        }
        const name=createHash('sha256').update(bytes).digest('hex')+ext;
        if(!assets.has(name)){await writeFile(path.join(stage,name),bytes,{mode:0o600});assets.set(name,true);}
        const url=`loom-theme://pack/${id}/${name}`;memo.set(file,url);return url;
      };
      const variants=[];
      for(const item of contributions.themes){
        const data=await json(root,item.path),label=String(item.label||data.name),match=/^Vira (.+?)( High Contrast)?$/i.exec(label);
        if(!match||!Object.keys(data.colors||{}).length)throw Error('Unexpected VIRA colour theme');
        variants.push({id:String(item.id||label),name:label,family:match[1],highContrast:!!match[2],colors:cleanColors(data.colors),
          tokens:(data.tokenColors||[]).slice(0,500).map(t=>({scope:Array.isArray(t.scope)?t.scope.filter(v=>typeof v==='string').slice(0,100):typeof t.scope==='string'?t.scope:'',settings:{...cleanColors(t.settings),fontStyle:typeof t.settings?.fontStyle==='string'?t.settings.fontStyle.slice(0,100):''}}))});
      }
      const files={};
      for(const item of contributions.iconThemes||[]){
        const data=await json(root,item.path),definitions={};
        for(const [key,value]of Object.entries(data.iconDefinitions||{})){
          if(!value.iconPath)continue;
          const relative=path.join(path.dirname(item.path),value.iconPath),filled=await asset(relative);
          let outlined=filled;if(relative.includes('folders/filled/'))outlined=await asset(relative.replace('folders/filled/','folders/outlined/'));
          definitions[key]={filled,outlined};
        }
        files[item.id]={...Object.fromEntries(['file','folder','folderExpanded','rootFolder','rootFolderExpanded','fileExtensions','fileNames','folderNames','folderNamesExpanded','languageIds'].map(k=>[k,data[k]])),definitions};
      }
      const products={};
      for(const item of contributions.productIconThemes||[]){
        const data=await json(root,item.path),fonts={};for(const font of data.fonts||[]){const src=font.src?.find(v=>v.format==='woff2');if(src)fonts[font.id]=await asset(path.join(path.dirname(item.path),src.path));}
        const definitions={};for(const [name,def]of Object.entries(data.iconDefinitions||{})){const match=/^\\([0-9a-f]{4,6})$/i.exec(def.fontCharacter||'');if(match&&fonts[def.fontId])definitions[name]={character:String.fromCodePoint(parseInt(match[1],16)),font:def.fontId};}
        products[item.id]={fonts,definitions};
      }
      const pack={schema:1,id,version:manifest.version,variants,files,products,assets:[...assets.keys()]};
      await writeFile(path.join(stage,'pack.json'),JSON.stringify(pack),{mode:0o600});
      await rename(stage,path.join(this.directory,id));stage=null;
      const temporary=path.join(this.directory,`.current-${id}.json`);await writeFile(temporary,JSON.stringify({id}),{mode:0o600});await rename(temporary,path.join(this.directory,'current.json'));
      this.pack=pack;this.error=null;return this.status();
    }finally{this.importing=false;if(stage)await rm(stage,{recursive:true,force:true});}
  }
  async response(request){
    try{const url=new URL(request.url),parts=url.pathname.split('/').filter(Boolean),[id,name]=parts;
      if(request.method!=='GET'||url.hostname!=='pack'||parts.length!==2||id!==this.pack?.id||!this.pack.assets.includes(name)||!/^\w+\.(svg|woff2)$/.test(name))return new Response(null,{status:404});
      const bytes=await safeFile(path.join(this.directory,id),name,assetLimit);
      return new Response(bytes,{headers:{'Content-Type':name.endsWith('.svg')?'image/svg+xml':'font/woff2','Cache-Control':'private, max-age=31536000, immutable','X-Content-Type-Options':'nosniff','Content-Security-Policy':"default-src 'none'; style-src 'unsafe-inline'"}});
    }catch{return new Response(null,{status:404});}
  }
}
