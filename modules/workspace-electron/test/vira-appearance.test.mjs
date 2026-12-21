import test from 'node:test';
import assert from 'node:assert/strict';
import {defaults,preferences,loadPreferences,viraKey,palette,variantFor,fileAsset,blend,ViraAppearance} from '../renderer/vira-appearance.js';
import {viraHighlight} from '../renderer/syntax-themes.js';

test('VIRA preferences are independent, allowlisted and resilient to damaged storage',()=>{
  const data=new Map([['workspace-theme','coffee-cream'],['syntax-theme','contrast'],[viraKey,JSON.stringify({...defaults,family:'Ocean',accent:'Pink',customAccent:'#AABBCC',outlinedFolders:true})]]);
  const prefs=loadPreferences({getItem:key=>data.get(key)});assert.equal(prefs.family,'Ocean');assert.equal(prefs.customAccent,'#aabbcc');assert.equal(prefs.outlinedFolders,true);assert.equal(data.get('workspace-theme'),'coffee-cream');
  assert.deepEqual(preferences({family:'url(bad)',accent:'bad',customAccent:'red',intensity:'bad',borders:'yes'}),defaults);
  assert.deepEqual(loadPreferences({getItem(){throw Error('unavailable');}}),defaults);
});
test('colour adapter uses only valid tokens and supports accent intensity and contrast families',()=>{
  const normal={family:'Example',highContrast:false,colors:{'editor.background':'#101010','editor.foreground':'#eeeeee'}},contrast={...normal,highContrast:true,colors:{'editor.background':'#080808'}};
  const pack={variants:[normal,contrast]};assert.equal(variantFor(pack,{family:'Example',highContrast:true}),contrast);
  const value=palette(normal,preferences({accent:'White',intensity:'soft',borders:false}));assert.equal(value.bg,'#101010');assert.equal(value.accent,blend('#ffffff','#101010',.55));assert.equal(value['frame-line'],'transparent');
  assert.equal(palette({colors:{'editor.background':'url(https://bad)'}},defaults).bg,'#151719');
});
test('Markdown italic emphasis never inherits the active link or ordinary foreground',()=>{
 const colors={'editor.foreground':'#DBCEE1','textLink.activeForeground':'#DBCEE1'};
 const value=palette({colors},defaults);assert.equal(value['md-emphasis'],'#a7c7a5');assert.notEqual(value['md-emphasis'].toLowerCase(),value.text.toLowerCase());
 assert.equal(palette({colors:{...colors,'textLink.activeForeground':'#ff0000'}},defaults)['md-emphasis'],value['md-emphasis']);
});
test('file association precedence and style follow preferences without external asset URLs',()=>{
  const url='loom-theme://pack/aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee/'+'a'.repeat(64)+'.svg',other=url.replace(/a\.svg$/,'b.svg');
  const pack={files:{'vira-icons-example':{file:'default',folder:'default',folderExpanded:'open',fileNames:{'special.md':'named'},fileExtensions:{'test.js':'compound',js:'simple'},definitions:{default:{filled:url,outlined:other},named:{filled:other},compound:{filled:other},open:{filled:other}}}}};
  const prefs=preferences({family:'Example'});assert.equal(fileAsset(pack,prefs,{name:'special.md'}),other);assert.equal(fileAsset(pack,prefs,{name:'something.test.js'}),other);assert.equal(fileAsset(pack,prefs,{name:'folder',directory:true,expanded:true}),other);
  assert.equal(fileAsset(pack,{...prefs,outlinedFolders:true},{name:'unknown'}),other);
  pack.files['vira-icons-example'].definitions.default.filled='https://example.com/image.svg';assert.equal(fileAsset(pack,prefs,{name:'unknown'}),null);
});
test('TextMate data is adapted to maintained editor tags; italics are independently optional',()=>{
  const variant={tokens:[{scope:'comment',settings:{foreground:'#123456',fontStyle:'italic'}},{scope:['string','constant.numeric'],settings:{foreground:'#abcdef'}},{scope:'keyword.control.python',settings:{foreground:'#987654'}},{scope:'meta.object.key string',settings:{foreground:'#ff0000'}}]};
  const style=viraHighlight(variant);assert.ok(style.specs.some(v=>v.color==='#123456'&&v.fontStyle==='italic'));assert.ok(style.specs.some(v=>v.color==='#abcdef'));
  assert.ok(viraHighlight(variant,{disableItalics:true}).specs.every(v=>!v.fontStyle));
  assert.ok(style.specs.some(v=>v.color==='#987654'));
  assert.ok(style.specs.every(v=>v.color!=='#ff0000'));
});
test('missing pack falls back without losing selection; import restores and live preferences persist',async()=>{
  const values=new Map([['workspace-theme','vira'],['syntax-theme','contrast']]),storage={getItem:k=>values.get(k),setItem:(k,v)=>values.set(k,v)};
  const document={documentElement:{dataset:{theme:'vira'}},head:{append(){}},createElement:()=>({}),defaultView:new EventTarget()};let changes=0;
  const pack={variants:[{family:'Anthracite',highContrast:true,colors:{}}],files:{},products:{}};
  const appearance=new ViraAppearance({document,storage,api:{appearance:async input=>({pack:input.action==='import'?pack:null})},changed:()=>changes++});
  await appearance.load();assert.equal(document.documentElement.dataset.theme,'graphite-jade');assert.equal(values.get('workspace-theme'),'vira');
  await appearance.import();assert.equal(document.documentElement.dataset.theme,'vira');assert.equal(appearance.enabled,true);
  appearance.update({accent:'Pink',outlinedFolders:true});assert.equal(loadPreferences(storage).accent,'Pink');assert.equal(values.get('syntax-theme'),'contrast');assert.ok(changes>=3);
  document.documentElement.dataset.theme='coffee-cream';document.defaultView.dispatchEvent(new Event('workspace-theme-changed'));assert.equal(appearance.enabled,false);
});
