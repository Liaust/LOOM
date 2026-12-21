import test from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp,mkdir,writeFile,readFile,symlink,rm} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import {LocalThemes} from '../src/local-themes.mjs';

async function fixture(t){
  const root=await mkdtemp(path.join(os.tmpdir(),'loom-local-themes-'));t.after(()=>rm(root,{recursive:true,force:true}));
  const source=path.join(root,'extensions/vira.vsc-vira-theme-1.2.3'),destination=path.join(root,'private');await mkdir(source,{recursive:true});
  const save=(name,data)=>writeFile(path.join(source,name),typeof data==='string'?data:JSON.stringify(data));
  await save('package.json',{publisher:'vira',name:'vsc-vira-theme',version:'1.2.3',main:'never-run.cjs',contributes:{themes:[{label:'Vira Example',path:'theme.json'}],iconThemes:[{id:'vira-icons-example',path:'icons.json'}],productIconThemes:[{id:'viraUIIcons',path:'ui.json'}]}});
  await save('never-run.cjs','throw Error("Must not execute an extension");');
  await save('theme.json',{colors:{'editor.background':'#101010','editor.foreground':'#eeeeee',invalid:'url(https://example.com)'},tokenColors:[{scope:'string',settings:{foreground:'#abcdef',fontStyle:'italic'}}]});
  await save('icons.json',{file:'file',folder:'folder',iconDefinitions:{file:{iconPath:'test.svg'},folder:{iconPath:'test.svg'}},fileExtensions:{md:'file'}});
  await save('test.svg','<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><circle cx="8" cy="8" r="4"/></svg>');
  await save('ui.json',{fonts:[{id:'synthetic',src:[{format:'woff2',path:'synthetic.woff2'}]}],iconDefinitions:{file:{fontId:'synthetic',fontCharacter:'\\f101'}}});
  await save('synthetic.woff2','wOF2-synthetic-test-data');
  return {source,destination,save,manager:new LocalThemes(destination,{extensions:path.dirname(source)})};
}
test('local appearance imports only declared data, persists and serves allowlisted assets',async t=>{
  const {manager,destination}=await fixture(t);assert.equal((await manager.load()).available,false);
  const state=await manager.importInstalled();assert.equal(state.available,true);assert.equal(state.pack.version,'1.2.3');assert.equal(state.pack.assets.length,2);
  assert.deepEqual(state.pack.variants[0].colors,{'editor.background':'#101010','editor.foreground':'#eeeeee'});
  assert.equal(state.pack.products.viraUIIcons.definitions.file.character,'\uf101');
  const url=state.pack.files['vira-icons-example'].definitions.file.filled;
  const result=await manager.response({method:'GET',url});assert.equal(result.status,200);assert.equal(result.headers.get('Content-Type'),'image/svg+xml');
  for(const bad of [url.replace(/[^/]+$/,'pack.json'),url.replace('/'+state.pack.id+'/', '/wrong/'),url.replace('pack/','other/'),url+'/extra'])assert.equal((await manager.response({method:'GET',url:bad})).status,404);
  const restored=new LocalThemes(destination);assert.equal((await restored.load()).pack.id,state.pack.id);
  assert.equal(await readFile(path.join(destination,'current.json'),'utf8'),JSON.stringify({id:state.pack.id}));
});
test('failed refresh retains the valid pack and rejects links, traversal and active SVG',async t=>{
  const {manager,save,source}=await fixture(t);const original=await manager.importInstalled();
  await save('icons.json',{iconDefinitions:{file:{iconPath:'../escape.svg'}}});await assert.rejects(()=>manager.importInstalled(),/escapes/);assert.equal(manager.pack.id,original.pack.id);
  await save('icons.json',{iconDefinitions:{file:{iconPath:'linked.svg'}}});await symlink(path.join(source,'test.svg'),path.join(source,'linked.svg'));await assert.rejects(()=>manager.importInstalled(),/Linked/);
  await save('icons.json',{iconDefinitions:{file:{iconPath:'test.svg'}}});await save('test.svg','<svg onload="alert(1)"></svg>');await assert.rejects(()=>manager.importInstalled(),/Unsafe/);
  assert.equal(manager.pack.id,original.pack.id);assert.equal(manager.importing,false);
});
test('missing local extension and unrelated publisher are actionable, never executed',async t=>{
  const {manager,save}=await fixture(t);await save('package.json',{publisher:'unrelated',name:'vsc-vira-theme'});await assert.rejects(()=>manager.importInstalled(),/Install VIRA/);
});
