import {execFileSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {constants} from 'node:fs';
import {cp,lstat,mkdir,mkdtemp,open,rm,writeFile} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import path from 'node:path';

const desktop='modules/workspace-electron';
const desktopInputs=['src','renderer','assets','README.md','package.json','package-lock.json',
  'scripts/package-mac.mjs','scripts/package-inputs.mjs','scripts/build-renderer.mjs','scripts/build-icons.mjs'];
const helper='./cmd/loom-workspace-fs';
const goFiles=['GoFiles','CgoFiles','CFiles','CXXFiles','MFiles','HFiles','FFiles','SFiles',
  'SwigFiles','SwigCXXFiles','SysoFiles','EmbedFiles'];
const listInputs='{{if .Module}}{{if and .Module.Replace (not .Module.Replace.Version)}}{{printf "%s%c" .Module.Replace.GoMod 0}}{{end}}'+
  '{{if or .Module.Main (and .Module.Replace (not .Module.Replace.Version))}}{{$dir := .Dir}}'+
  goFiles.map(field=>`{{range .${field}}}{{printf "%s/%s%c" $dir . 0}}{{end}}`).join('')+'{{end}}{{end}}';

function git(repository,...args){
  return execFileSync('git',['--no-optional-locks','-c','core.fsmonitor=false',...args],{
    cwd:repository,encoding:'utf8',maxBuffer:32*1024*1024,
  });
}

function go(repository,args,stdio){
  // Use the same module and target for discovery and compilation. An ambient
  // workspace, overlay or alternate modfile would make the source ambiguous.
  const env={...process.env,GOWORK:'off',GOENV:'off',GOFLAGS:'',GOOS:process.platform,
    GOARCH:process.arch==='x64'?'amd64':process.arch};
  return execFileSync('go',args,{cwd:repository,env,stdio,encoding:'utf8',maxBuffer:32*1024*1024});
}

async function goWithModuleFiles(repository,moduleFiles,command,args,stdio){
  // Readonly Go commands can still write go.sum. Give Go private copies of
  // the inspected metadata while keeping the repository as its module root.
  const scratch=await mkdtemp(path.join(tmpdir(),'loom-package-module-'));
  try{
    for(const [name,input] of moduleFiles)await writeFile(path.join(scratch,name),input.data);
    return go(repository,[command,'-mod=readonly',`-modfile=${path.join(scratch,'go.mod')}`,...args],stdio);
  }finally{
    await rm(scratch,{recursive:true,force:true});
  }
}

export async function buildNativeHelper(repository,output,snapshot){
  const moduleFiles=snapshot?.moduleFiles??await readModuleFiles(repository);
  await goWithModuleFiles(repository,moduleFiles,'build',['-trimpath','-o',output,helper],'inherit');
}

function nulFields(output){
  return output.split('\0').filter(Boolean);
}

async function inspectPath(root,relative){
  const parts=relative.split('/');
  if(parts.some(part=>!part||part==='.'||part==='..'))throw Error('Packaging requires a path inside its source root.');
  let current=root;
  let info;
  for(const part of parts){
    current=path.join(current,part);
    try{info=await lstat(current);}catch(error){if(error.code==='ENOENT')return null;throw error;}
    if(info.isSymbolicLink())throw Error('Packaging refuses symbolic links in its inputs.');
  }
  return {file:current,info};
}

async function inputFile(repository,relative,algorithm){
  const entry=await inspectPath(repository,relative);
  if(!entry)return null;
  if(!entry.info.isFile())throw Error('Packaging requires regular source files.');
  const file=await open(entry.file,constants.O_RDONLY|constants.O_NOFOLLOW|constants.O_NONBLOCK);
  try{
    const info=await file.stat();
    if(!info.isFile()||info.ino!==entry.info.ino||info.dev!==entry.info.dev){
      throw Error('A package source file changed while opening it.');
    }
    const data=await file.readFile();
    const mode=info.mode&0o100?'100755':'100644';
    const oid=createHash(algorithm).update(`blob ${data.length}\0`).update(data).digest('hex');
    return {data,identity:`${mode} ${oid}`,mode:info.mode&0o777};
  }finally{
    await file.close();
  }
}

async function readModuleFiles(repository,algorithm='sha1'){
  const moduleFiles=new Map();
  for(const name of ['go.mod','go.sum']){
    const input=await inputFile(repository,name,algorithm);
    if(input)moduleFiles.set(name,input);
  }
  if(!moduleFiles.has('go.mod'))throw Error('Packaging requires the native helper module file.');
  return moduleFiles;
}

export async function inspectPackageSource(repository,{release=false}={}){
  const source=git(repository,'rev-parse','--verify','HEAD^{commit}').trim();
  const algorithm=source.length===64?'sha256':'sha1';
  let dirty=Boolean(git(repository,'status','--porcelain=v1','-z','--untracked-files=all','--ignore-submodules=none'));
  if(release&&dirty)throw Error('Signed releases require a clean checkout.');

  const scopes=desktopInputs.map(relative=>`${desktop}/${relative}`);
  // An intent-to-add entry has no staged content and is still untracked for
  // packaging purposes.
  const intentToAdd=new Set(nulFields(git(repository,'diff','--name-only','-z','--no-renames','--diff-filter=A','--',...scopes)));
  const workspacePaths=nulFields(git(repository,'ls-files','-z','--cached','--',...scopes))
    .filter(relative=>!intentToAdd.has(relative));
  const moduleFiles=await readModuleFiles(repository,algorithm);
  // Go reports files for the exact build target, including embedded files in
  // transitive packages and files that Git status may ignore.
  const selectedGoFiles=nulFields(await goWithModuleFiles(repository,moduleFiles,'list',['-deps','-f',listInputs,helper]))
    .map(file=>file.replace(/^\n+/,'')).filter(Boolean).map(file=>path.relative(repository,file));
  const required=new Set(['go.mod',...selectedGoFiles]);
  const entries=new Set([...workspacePaths,'go.sum',...required]);
  const committed=new Map(nulFields(git(repository,'ls-tree','-r','-z',source)).map(entry=>{
    const tab=entry.indexOf('\t');
    const [mode,,oid]=entry.slice(0,tab).split(' ');
    return [entry.slice(tab+1),`${mode} ${oid}`];
  }));
  const workspace=new Set(workspacePaths);
  const files=new Map();
  const identity=new Map();
  for(const relative of [...entries].sort()){
    const input=relative==='go.mod'||relative==='go.sum'?moduleFiles.get(relative):await inputFile(repository,relative,algorithm);
    if(input?.identity!==committed.get(relative))dirty=true;
    if(!input){
      if(required.has(relative))throw Error('A selected native helper input disappeared during inspection.');
      continue;
    }
    identity.set(relative,input.identity);
    if(workspace.has(relative))files.set(relative.slice(desktop.length+1),input);
  }
  if(git(repository,'rev-parse','--verify','HEAD^{commit}').trim()!==source)throw Error('Git HEAD changed during package input inspection.');
  if(release&&dirty)throw Error('Signed releases require committed build inputs.');
  return {source,dirty,files,identity,moduleFiles};
}

export async function verifyPackageSource(repository,before,{release=false}={}){
  const after=await inspectPackageSource(repository,{release});
  if(after.source!==before.source||after.identity.size!==before.identity.size||
    [...before.identity].some(([file,identity])=>after.identity.get(file)!==identity)){
    throw Error('Package source changed during staging. Retry from a stable checkout.');
  }
  return {source:before.source,dirty:before.dirty||after.dirty};
}

export async function stagePackageInputs(appRoot,output,{files}){
  const stage=path.join(output,'source');
  const rendererSource=path.join(output,'renderer-inputs');
  const dependencies=path.join(output,'node_modules');
  const finishFile=async(root,relative,{data,mode})=>{
    const destination=path.join(root,relative);
    await mkdir(path.dirname(destination),{recursive:true});
    await writeFile(destination,data,{flag:'wx',mode});
  };

  const manifestInput=files.get('package.json');
  const lockInput=files.get('package-lock.json');
  if(!manifestInput||!lockInput)throw Error('Packaging requires a tracked manifest and dependency lock.');
  const manifest=JSON.parse(manifestInput.data);
  const lock=JSON.parse(lockInput.data);
  await mkdir(stage,{mode:0o700});
  await mkdir(rendererSource,{mode:0o700});
  await mkdir(dependencies,{mode:0o700});
  for(const [relative,input] of files){
    const directory=relative.split('/')[0];
    if(directory==='src'||directory==='assets'||relative==='README.md')await finishFile(stage,relative,input);
    if(['src','assets','renderer'].includes(directory)||relative==='package.json')await finishFile(rendererSource,relative,input);
  }

  for(const [relative,dependency] of Object.entries(lock.packages)){
    if(!relative.startsWith('node_modules/')||dependency.dev||dependency.devOptional)continue;
    const entry=await inspectPath(appRoot,relative);
    if(!entry&&dependency.optional)continue;
    if(!entry?.info.isDirectory())throw Error('Packaging requires installed production dependencies.');
    await cp(entry.file,path.join(output,relative),{recursive:true,dereference:false,filter:async file=>{
      // Copy nested packages only through their own lock entries.
      if(file!==entry.file&&path.basename(file)==='node_modules')return false;
      const info=await lstat(file);
      if(!info.isDirectory()&&!info.isFile())throw Error('Packaging refuses linked or special dependency files.');
      return true;
    }});
  }
  return {stage,rendererSource,dependencies,manifest};
}
