import assert from 'node:assert/strict';
import {execFileSync} from 'node:child_process';
import {mkdir,mkdtemp,readFile,readdir,realpath,rm,stat,symlink,writeFile} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import path from 'node:path';
import test from 'node:test';
import {buildRenderer} from '../scripts/build-renderer.mjs';
import {buildNativeHelper,inspectPackageSource,stagePackageInputs,verifyPackageSource} from '../scripts/package-inputs.mjs';

const desktop='modules/workspace-electron';

// Go discovery in these fixtures uses only the installed toolchain and its
// standard library, independently of any project cache or network.
process.env.GOTOOLCHAIN='local';
process.env.GOPROXY='off';
process.env.GOSUMDB='off';

async function fixture(t){
  const root=await realpath(await mkdtemp(path.join(tmpdir(),'loom-package-inputs-')));
  t.after(()=>rm(root,{recursive:true,force:true}));
  const runGit=(...args)=>execFileSync('git',args,{cwd:root,encoding:'utf8',env:{...process.env,
    GIT_CONFIG_NOSYSTEM:'1',GIT_CONFIG_GLOBAL:'/dev/null',
    GIT_AUTHOR_NAME:'Fixture',GIT_AUTHOR_EMAIL:'fixture@example.invalid',
    GIT_COMMITTER_NAME:'Fixture',GIT_COMMITTER_EMAIL:'fixture@example.invalid',
  }}).trim();
  const put=async(relative,contents)=>{
    const file=path.join(root,relative);
    await mkdir(path.dirname(file),{recursive:true});
    await writeFile(file,contents);
  };
  runGit('init','--quiet','--template=');
  await put('.gitignore','*.local\nnode_modules/\ndist/\n');
  await put('go.mod','module fixture.invalid/package\n\ngo 1.23\n');
  await put('go.sum','');
  await put('cmd/loom-workspace-fs/main.go','package main\nimport "fixture.invalid/package/internal/transitive"\nfunc main(){_ = transitive.Value}\n');
  await put('internal/transitive/value.go','package transitive\nimport _ "embed"\n//go:embed data/*\nvar Value string\n');
  await put('internal/transitive/data/base.txt','included');
  await put(`${desktop}/src/main.mjs`,'export default 1;\n');
  runGit('add','--all');
  runGit('commit','--quiet','-m','Fixture source');
  return {root,put,runGit};
}

test('a clean checkout reports its published-shape revision and all selected local Go inputs',async t=>{
  const {root,runGit}=await fixture(t);
  const before=await inspectPackageSource(root,{release:true});
  assert.equal(before.source,runGit('rev-parse','HEAD'));
  assert.equal(before.dirty,false);
  assert.ok(before.identity.has('internal/transitive/value.go'));
  assert.ok(before.identity.has('internal/transitive/data/base.txt'));
  assert.ok(before.identity.has('go.mod'));
  assert.ok(before.identity.has('go.sum'));
  assert.deepEqual(await verifyPackageSource(root,before,{release:true}),{source:before.source,dirty:false});
});

test('dirty transitive helper and module inputs block releases and remain visible in development',async t=>{
  const {root,put,runGit}=await fixture(t);
  for(const [file,contents] of [
    ['internal/transitive/value.go','package transitive\nvar Value="changed"\n'],
    ['go.mod','module fixture.invalid/package\n\ngo 1.24\n'],
    ['go.sum','\n'],
  ]){
    await put(file,contents);
    assert.equal((await inspectPackageSource(root)).dirty,true,file);
    await assert.rejects(inspectPackageSource(root,{release:true}),/require a clean checkout/);
    runGit('restore','--',file);
  }
});

test('ignored selected inputs are dirty even when Git status is empty',async t=>{
  const {root,put,runGit}=await fixture(t);
  await put('internal/transitive/data/extra.local','ignored but embedded');
  assert.equal(runGit('status','--porcelain'),'');
  const source=await inspectPackageSource(root);
  assert.equal(source.dirty,true);
  assert.ok(source.identity.has('internal/transitive/data/extra.local'));
  await assert.rejects(inspectPackageSource(root,{release:true}),/require committed build inputs/);
  await put('internal/transitive/data/extra.local','changed while staging');
  await assert.rejects(verifyPackageSource(root,source),/source changed during staging/);
});

test('source recheck detects another revision even when its tree is identical',async t=>{
  const {root,runGit}=await fixture(t);
  const before=await inspectPackageSource(root);
  runGit('commit','--quiet','--allow-empty','-m','Different revision');
  await assert.rejects(verifyPackageSource(root,before),/source changed during staging/);
});

test('a changing unrelated file stays conservative without blocking development packaging',async t=>{
  const {root,put,runGit}=await fixture(t);
  const before=await inspectPackageSource(root);
  await put('unrelated.txt','working file');
  assert.deepEqual(await verifyPackageSource(root,before),{source:runGit('rev-parse','HEAD'),dirty:true});
  await assert.rejects(verifyPackageSource(root,before,{release:true}),/require a clean checkout/);
});

test('the standalone helper can compile a local fixture without a Git worktree',async t=>{
  const root=await realpath(await mkdtemp(path.join(tmpdir(),'loom-standalone-helper-')));
  t.after(()=>rm(root,{recursive:true,force:true}));
  const command=path.join(root,'cmd','loom-workspace-fs');
  await mkdir(command,{recursive:true});
  await writeFile(path.join(command,'main.go'),'package main\nfunc main(){}\n');
  await writeFile(path.join(root,'go.mod'),'module fixture.invalid/package\n\ngo 1.23\n');
  await writeFile(path.join(root,'go.sum'),'\n');
  const output=path.join(root,'helper');
  await buildNativeHelper(root,output);
  assert.ok((await stat(output)).mode&0o100);
  assert.equal(await readFile(path.join(root,'go.sum'),'utf8'),'\n');
});

async function desktopFixture(t){
  const {root,put,runGit}=await fixture(t);
  const appRoot=path.join(root,desktop);
  const putApp=(relative,contents)=>put(`${desktop}/${relative}`,contents);
  const packages={'':{},'node_modules/katex':{},'node_modules/pdfjs-dist':{},'node_modules/dev-kit':{dev:true},
    'node_modules/katex/node_modules/allowed':{},'node_modules/absent':{optional:true}};
  await putApp('package.json',JSON.stringify({name:'fixture',type:'module'}));
  await putApp('package-lock.json',JSON.stringify({packages}));
  await putApp('assets/entitlements.mac.plist','fixture entitlements');
  await putApp('assets/images/spool.svg','fixture icon');
  for(const name of ['app.js','capture.js','theme-bootstrap.js','csv-worker.js'])await putApp(`renderer/${name}`,`// fresh ${name}`);
  await putApp('renderer/capture.html','LOOM_EDITOR_STYLE_NONCE');
  for(const name of ['styles.css','workspace-qol.css','note-context.css','knowledge-qol.css','project-qol.css','work.css','inbox.css','themes.css']){
    await putApp(`renderer/${name}`,'url(../assets/images/spool.svg)');
  }
  await putApp('renderer/index.html','LOOM_EDITOR_STYLE_NONCE ../node_modules/katex source');
  runGit('add','--all');
  runGit('commit','--quiet','-m','Fixture desktop sources');
  await putApp('node_modules/katex/dist/katex.min.css','katex CSS');
  await putApp('node_modules/katex/dist/fonts/font.woff2','font');
  await putApp('node_modules/katex/node_modules/allowed/index.js','allowed nested package');
  await putApp('node_modules/katex/node_modules/unknown/index.js','unlisted nested package');
  await putApp('node_modules/pdfjs-dist/build/pdf.worker.mjs','pdf worker');
  await putApp('node_modules/pdfjs-dist/web/pdf_viewer.css',':root{background:url(images/icon.svg)}');
  for(const dir of ['cmaps','standard_fonts','wasm','web/images'])await putApp(`node_modules/pdfjs-dist/${dir}/asset`,'PDF asset');
  await putApp('node_modules/dev-kit/index.js','development-only package');
  const output=path.join(root,'.loom-acceptance','candidate');
  await mkdir(path.dirname(output));
  return {root,appRoot,putApp,runGit,output};
}

test('private renderer staging uses tracked app assets and allowlisted production dependencies',async t=>{
  const {root,appRoot,putApp,runGit,output}=await desktopFixture(t);
  await mkdir(output);
  await putApp('dist/renderer/app.js','stale bundle');
  await putApp('dist/renderer/debris.mjs','stale debris');
  await putApp('src/extra.mjs','untracked app source');
  await putApp('src/private.local','ignored source');
  await putApp('assets/private.local','ignored asset');
  await putApp('assets/intent.svg','intent-to-add asset');
  runGit('add','-N',`${desktop}/assets/intent.svg`);
  await putApp('assets/staged.svg','new staged asset');
  runGit('add',`${desktop}/assets/staged.svg`);
  const snapshot=await inspectPackageSource(root);
  assert.equal(snapshot.dirty,true);
  const {stage,rendererSource,dependencies}=await stagePackageInputs(appRoot,output,snapshot);
  const dist=path.join(stage,'dist');
  await mkdir(dist);
  const rendererOutput=path.join(dist,'renderer');
  const args={sourceRoot:rendererSource,output:rendererOutput,dependencies,fresh:true,
    bundle:async ({entryPoints:[entry],outfile,metafile,nodePaths})=>{
      assert.equal(metafile,true);
      assert.deepEqual(nodePaths,[dependencies]);
      await writeFile(outfile,await readFile(entry));
      return {metafile:{inputs:{[path.relative(rendererSource,entry)]:{}}}};
    }};
  await buildRenderer(args);
  await assert.rejects(buildRenderer(args),{code:'EEXIST'});
  assert.equal(await readFile(path.join(rendererOutput,'app.js'),'utf8'),'// fresh app.js');
  assert.equal(await readFile(path.join(appRoot,'dist','renderer','app.js'),'utf8'),'stale bundle');
  assert.ok(!(await readdir(rendererOutput)).includes('debris.mjs'));
  assert.deepEqual(await readdir(path.join(stage,'src')),['main.mjs']);
  assert.deepEqual((await readdir(path.join(stage,'assets'))).sort(),['entitlements.mac.plist','images','staged.svg']);
  assert.equal(await readFile(path.join(stage,'assets','images','spool.svg'),'utf8'),'fixture icon');
  assert.deepEqual((await readdir(dependencies)).sort(),['katex','pdfjs-dist']);
  assert.deepEqual(await readdir(path.join(dependencies,'katex','node_modules')),['allowed']);
  assert.match(await readFile(path.join(rendererOutput,'index.html'),'utf8'),/^\S+ \.\.\/\.\.\/node_modules\/katex source$/);
  assert.match(await readFile(path.join(rendererOutput,'styles.css'),'utf8'),/\.\.\/\.\.\/assets\/images\/spool\.svg/);
  assert.match(await readFile(path.join(rendererOutput,'pdf-viewer.css'),'utf8'),/pdf-images\/icon\.svg/);
  assert.equal(await readFile(path.join(rendererOutput,'fonts','font.woff2'),'utf8'),'font');
  await putApp('src/main.mjs','export default 2;\n');
  assert.equal(await readFile(path.join(stage,'src','main.mjs'),'utf8'),'export default 1;\n');
  await assert.rejects(verifyPackageSource(root,snapshot),/source changed during staging/);
});

test('the package renderer rejects imports resolved outside the staged input roots',async t=>{
  const {root,appRoot,output}=await desktopFixture(t);
  await mkdir(output);
  const source=await inspectPackageSource(root);
  const {stage,rendererSource,dependencies}=await stagePackageInputs(appRoot,output,source);
  await assert.rejects(buildRenderer({sourceRoot:rendererSource,output:path.join(stage,'renderer'),dependencies,fresh:true,
    bundle:async()=>({metafile:{inputs:{[path.join(root,'unrelated.js')]:{}}}})}),/outside its staged inputs/);
});

test('ordinary renderer development can rebuild the existing output in place',async t=>{
  const {appRoot,putApp}=await desktopFixture(t);
  await putApp('dist/renderer/app.js','previous development renderer');
  const output=path.join(appRoot,'dist','renderer');
  const bundle=async({entryPoints:[entry],outfile})=>writeFile(outfile,await readFile(entry));
  await buildRenderer({sourceRoot:appRoot,output,bundle});
  assert.equal(await readFile(path.join(output,'app.js'),'utf8'),'// fresh app.js');
});

test('packaging rejects tracked symlinks, linked parents and linked dependency files',async t=>{
  const {root,appRoot,output,runGit}=await desktopFixture(t);
  await mkdir(output);
  const file=path.join(appRoot,'src','main.mjs');
  const src=path.dirname(file);
  await rm(file);
  await symlink('../package.json',file);
  await assert.rejects(inspectPackageSource(root),/refuses symbolic links/);
  runGit('restore','--',`${desktop}/src/main.mjs`);
  await rm(file);
  await rm(src,{recursive:true});
  await symlink('assets',src);
  await assert.rejects(inspectPackageSource(root),/refuses symbolic links/);
  await rm(src);
  runGit('restore','--',`${desktop}/src/main.mjs`);
  await symlink('katex.min.css',path.join(appRoot,'node_modules','katex','dist','linked.css'));
  const before=await inspectPackageSource(root);
  await assert.rejects(stagePackageInputs(appRoot,output,before),/refuses linked or special dependency files/);
});
