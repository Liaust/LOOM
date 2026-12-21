import {packager} from '@electron/packager';
import {mkdir,mkdtemp,readdir,rename,writeFile} from 'node:fs/promises';
import {fileURLToPath} from 'node:url';
import path from 'node:path';
import {execFileSync} from 'node:child_process';
import {buildIcons} from './build-icons.mjs';
import {buildRenderer} from './build-renderer.mjs';
import {buildNativeHelper,inspectPackageSource,stagePackageInputs,verifyPackageSource} from './package-inputs.mjs';

const root=path.resolve(path.dirname(fileURLToPath(import.meta.url)),'..');
if(process.platform!=='darwin')throw Error('Local macOS packaging must run on the Mac.');
const release=process.argv.includes('--release');
const identity=process.env.WORKSPACE_SIGN_IDENTITY,profile=process.env.WORKSPACE_NOTARY_PROFILE,releaseVersion=process.env.WORKSPACE_RELEASE_VERSION;
if(release){
  if(!identity?.startsWith('Developer ID Application:')||!profile||!/^\d+\.\d+\.\d+$/.test(releaseVersion||''))throw Error('Signed release requires WORKSPACE_SIGN_IDENTITY, WORKSPACE_NOTARY_PROFILE and WORKSPACE_RELEASE_VERSION. No unsigned fallback.');
}
const repository=path.resolve(root,'../..');
const before=await inspectPackageSource(repository,{release});
const packages=path.join(repository,'.loom-acceptance','workspace-desktop-v1','packages');
await mkdir(packages,{recursive:true,mode:0o700});
const output=await mkdtemp(path.join(packages,`${new Date().toISOString().replace(/[:.]/g,'-')}-`));
const {stage,rendererSource,dependencies,manifest}=await stagePackageInputs(root,output,before);
const dist=path.join(stage,'dist');
await mkdir(dist);
await buildRenderer({sourceRoot:rendererSource,dependencies,output:path.join(dist,'renderer'),fresh:true});
await rename(dependencies,path.join(stage,'node_modules'));

const icon=await buildIcons(path.join(stage,'assets','Loom.icon'),path.join(output,'icons'));
const moveHelper=path.join(output,'loom-workspace-fs');
await buildNativeHelper(repository,moveHelper,before);
if(release)manifest.version=releaseVersion;
const electronVersion=manifest.devDependencies.electron;
// The app includes production code only, never the working set, SSH state,
// journals, developer tooling, private receipts or the repository checkout.
delete manifest.devDependencies;delete manifest.overrides;delete manifest.scripts;
await writeFile(path.join(stage,'package.json'),JSON.stringify(manifest,null,2));
const {source,dirty}=await verifyPackageSource(repository,before,{release});
await writeFile(path.join(stage,'build.json'),JSON.stringify({source,dirty,built_at:new Date().toISOString(),kind:release?'signed-notarized':'local-development',userdata:'LOOM Files'}));
// Packager clears its temp base before each run, including during other notary waits.
const paths=await packager({dir:stage,out:output,tmpdir:output,name:'Loom',icon,platform:'darwin',arch:process.arch,electronVersion,extraResource:[moveHelper],
  appBundleId:'org.example.loom.workspace',appVersion:manifest.version,asar:true,prune:false,overwrite:false,
  osxSign:release?{identity,continueOnError:false,preAutoEntitlements:false,preEmbedProvisioningProfile:false,
    optionsForFile:file=>({hardenedRuntime:true,entitlements:path.basename(file)==='loom-workspace-fs'?[]:path.join(stage,'assets','entitlements.mac.plist')})}:false,
  osxNotarize:release?{keychainProfile:profile}:false});
for(const p of paths){
  const appPath=path.join(p,'Loom.app');
  if(!release){
    // Packaging renames helpers and replaces Electron's resources. Seal the
    // nested bundles before their parent, without using a Keychain identity.
    const sign=file=>execFileSync('/usr/bin/codesign',['--force','--sign','-','--timestamp=none',file]);
    const frameworks=path.join(appPath,'Contents','Frameworks');
    for(const entry of await readdir(frameworks,{withFileTypes:true})){
      if(entry.isDirectory() && /\.(app|framework)$/.test(entry.name))sign(path.join(frameworks,entry.name));
    }
    sign(appPath);
  }
  execFileSync('/usr/bin/codesign',['--verify','--deep','--strict',appPath],{stdio:'inherit'});
  if(release)execFileSync('/usr/bin/xcrun',['stapler','validate',appPath],{stdio:'inherit'});
}
console.log(JSON.stringify({applications:paths.map(p=>path.join(p,'Loom.app')),source,dirty,signing:release?'Developer ID signed and notarized':'ad hoc local development; not notarized',userdata:'LOOM Files'},null,2));
