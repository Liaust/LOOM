import {execFile,spawn} from 'node:child_process';
import {createHash} from 'node:crypto';
import {createWriteStream} from 'node:fs';
import {mkdtemp,rm,writeFile} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import path from 'node:path';
import {pipeline} from 'node:stream/promises';
import {pathToFileURL} from 'node:url';
import {promisify} from 'node:util';

const exec=promisify(execFile), REPO='example/loom-updates', GH='/opt/homebrew/bin/gh';
const assetBase=`https://api.github.com/repos/${REPO}/releases/assets/`;
const versionParts=v=>typeof v==='string'&&/^\d+\.\d+\.\d+$/.test(v)?v.split('.').map(Number):null;
export function newerVersion(candidate,current){const a=versionParts(candidate),b=versionParts(current);if(!a||!b||[...a,...b].some(v=>!Number.isSafeInteger(v)))return false;for(let i=0;i<3;i++){if(a[i]!==b[i])return a[i]>b[i];}return false;}

function assetID(url){
  if(typeof url!=='string'||!url.startsWith(assetBase))return null;
  const id=url.slice(assetBase.length);
  return /^[1-9][0-9]*$/.test(id)&&Number.isSafeInteger(Number(id))?id:null;
}

export function validateUpdateFeed(raw,{version,arch,platform='darwin',requireNewer=true}){
  if(!raw||raw.component!=='loom-workspace'||raw.channel!=='stable'||raw.platform!==platform||raw.arch!==arch||
    !versionParts(raw.version)?.every(Number.isSafeInteger)||(requireNewer&&!newerVersion(raw.version,version))||
    !/^[0-9a-f]{40}$/.test(raw.source||'')||!/^[0-9a-f]{64}$/.test(raw.sha256||'')||
    !Number.isSafeInteger(raw.size)||raw.size<1||raw.size>2*1024**3||typeof raw.notes!=='string'||raw.notes.length>12000||
    !assetID(raw.url))throw Error('The update feed is incompatible or invalid.');
  return {version:raw.version,source:raw.source,sha256:raw.sha256,size:raw.size,notes:raw.notes,url:raw.url};
}

// One release per version. Use GitHub's uploaded asset ID, byte count and
// digest, not a mutable "latest" link or an additional publication service.
export function selectRelease(releases,arch){
  let selected=null;
  for(const release of releases){
    if(release.draft!==false||release.prerelease!==false)continue;
    const version=/^workspace-v(\d+\.\d+\.\d+)$/.exec(release.tag_name)?.[1];
    if(!version||(selected&&!newerVersion(version,selected.version)))continue;
    const name=`LOOM-Workspace-${version}-darwin-${arch}.zip`;
    const asset=release.assets?.find(a=>a.name===name&&a.state==='uploaded');
    if(!asset)continue;
    if(String(asset.id)!==assetID(asset.url)||!asset.digest?.startsWith('sha256:'))throw Error('Invalid release asset.');
    selected={component:'loom-workspace',channel:'stable',platform:'darwin',arch,version,
      source:release.target_commitish,notes:release.body??'',size:asset.size,sha256:asset.digest.slice(7),url:asset.url};
  }
  return selected;
}

// Keep GitHub authorization inside gh. Squirrel uses its own request for the
// zip; hand it a local, verified copy and let it check the signing identity.
export async function stageRelease(candidate,stream,base=tmpdir()){
  const folder=await mkdtemp(path.join(base,'loom-update-'));
  const cleanup=()=>rm(folder,{recursive:true,force:true});
  try{
    const archive=path.join(folder,'Loom.zip'),feed=path.join(folder,'update.json');
    let size=0;
    const hash=createHash('sha256');
    await pipeline(stream,async function*(bytes){
      for await(const chunk of bytes){
        size+=chunk.length;
        if(size>candidate.size)throw Error('Oversized update.');
        hash.update(chunk);
        yield chunk;
      }
    },createWriteStream(archive,{flags:'wx',mode:0o600}));
    if(size!==candidate.size||hash.digest('hex')!==candidate.sha256)throw Error('Update verification failed.');
    await writeFile(feed,JSON.stringify({name:candidate.version,notes:candidate.notes,url:pathToFileURL(archive).href,
      sha256:candidate.sha256,size}),{flag:'wx',mode:0o600});
    return {url:pathToFileURL(feed).href,cleanup};
  }catch(error){await cleanup();throw error;}
}

export function privateReleaseAccess({arch,appPath}){
  return {
    load:async()=>{
      const {stdout}=await exec(GH,['api','--hostname','github.com',`repos/${REPO}/releases?per_page=50`],
        {timeout:20000,maxBuffer:2*1024*1024});
      return selectRelease(JSON.parse(stdout),arch);
    },
    stage:async candidate=>{
      const id=assetID(candidate.url);
      if(!id)throw Error('Invalid update URL.');
      await exec('/usr/bin/codesign',['--verify','--deep','--strict',appPath],{timeout:30000,maxBuffer:32768});
      const {stderr}=await exec('/usr/bin/codesign',['-dv','--verbose=4',appPath],{timeout:15000,maxBuffer:32768});
      if(!stderr.includes('Authority=Developer ID Application:'))throw Error('Developer ID signature is required.');
      const child=spawn(GH,['api','--hostname','github.com',`repos/${REPO}/releases/assets/${id}`,'-H','Accept: application/octet-stream'],
        {stdio:['ignore','pipe','ignore'],timeout:10*60*1000});
      const result=new Promise(resolve=>{
        child.once('error',()=>resolve(false));
        child.once('close',code=>resolve(code===0));
      });
      try{
        const staged=await stageRelease(candidate,child.stdout);
        if(await result)return staged;
        await staged.cleanup();
        throw Error('Download failed.');
      }finally{if(child.exitCode===null)child.kill();}
    },
  };
}

export class AppUpdates {
  constructor({native,build,version,arch=process.arch,platform=process.platform,emit=()=>{},load,stage,prepareInstall}){
    Object.assign(this,{native,build,version,arch,platform,emit,load,stage,prepareInstall});
    this.enabled=platform==='darwin'&&build.kind==='signed-notarized';
    this.state=this.enabled?'idle':'setup';
    this.message=this.enabled?'Automatic updates enabled.':'Automatic updates require the signed Mac app.';
    native.on('error',()=>this.finish('failed','Update failed. The installed app and local work are unchanged.'));
    native.on('update-not-available',()=>this.finish('current','No compatible update is available.'));
    native.on('update-downloaded',()=>this.finish('ready','Ready to install on quit, or restart now.'));
  }
  status(){return {version:this.version,source:this.build.source||'',state:this.state,lastChecked:this.lastChecked??null,message:this.message,available:this.candidate?{version:this.candidate.version,notes:this.candidate.notes}:null};}
  change(state,message){this.state=state;this.message=message;this.emit('app-update',this.status());return this.status();}
  finish(state,message){
    void this.staged?.cleanup().catch(()=>{});
    this.staged=null;
    return this.change(state,message);
  }
  start(){
    if(!this.enabled||this.interval)return;
    const run=()=>{void this.checkIfDue().catch(()=>{});};
    this.interval=setInterval(run,15*60*1000);
    this.interval.unref();
    run();
  }
  async checkIfDue(){
    if(!this.enabled||['checking','downloading','ready','installing'].includes(this.state))return this.status();
    if(this.lastChecked&&this.state!=='failed'&&Date.now()-this.lastChecked<6*60*60*1000)return this.status();
    return this.automaticCheck();
  }
  async automaticCheck(){
    await this.check();
    return this.state==='available'?this.download():this.status();
  }
  async check(){
    if(this.checking)return this.checking;
    if(!this.enabled||['downloading','ready','installing'].includes(this.state))return this.status();
    this.checking=(async()=>{
      this.change('checking','Checking for updates…');
      try{
        const feed=await this.load();
        if(feed)validateUpdateFeed(feed,{...this,requireNewer:false});
        this.lastChecked=Date.now();
        if(!feed||!newerVersion(feed.version,this.version)){this.candidate=null;return this.change('current','You have the current Loom version.');}
        this.candidate=validateUpdateFeed(feed,this);
        return this.change('available',`Version ${this.candidate.version} is available.`);
      }catch{this.candidate=null;return this.change('failed','Could not check for updates. Check your connection and GitHub access.');}
    })().finally(()=>{this.checking=null;});
    return this.checking;
  }
  async download(){
    if(this.state!=='available'||!this.candidate||!this.enabled)throw Error('No verified signed update is selected.');
    this.change('downloading','Downloading and verifying the signed update…');
    try{
      this.staged=await this.stage(this.candidate);
      this.native.setFeedURL({url:this.staged.url});
      this.native.checkForUpdates();
      return this.status();
    }catch{
      this.finish('failed','Update could not be verified. The installed version is unchanged.');
      throw Error(this.message);
    }
  }
  async install(){
    if(this.state!=='ready')throw Error('Download a verified update first.');
    this.change('installing','Preserving local work before restart…');
    try{await this.prepareInstall();}catch{this.change('ready','Restart held: local work could not be fully preserved.');throw Error(this.message);}
    this.native.quitAndInstall();return this.status();
  }
}
