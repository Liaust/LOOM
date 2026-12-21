import test from 'node:test';
import assert from 'node:assert/strict';
import {mobileThemes,mobileAppearance,applyMobileAppearance,privateAssetURL} from '../renderer/appearance.mjs';
import {defaults} from '../../workspace-electron/renderer/vira-appearance.js';
import {visibleExplorerEntries,nextExplorerVisibility} from '../../workspace-electron/renderer/explorer-visibility.js';

test('mobile exposes the shared themes; private assets are separately imported', () => {
  assert.deepEqual(mobileThemes.map(theme => theme.id),['graphite-jade','coffee-cream','vira']);
  assert.equal(mobileAppearance({},'graphite-jade').theme,'graphite-jade');
  assert.equal(mobileAppearance({theme:'coffee-cream'},'graphite-jade').theme,'coffee-cream');
  assert.equal(mobileAppearance({theme:'vira'}).theme,'vira');
  for (const theme of ['unknown',null]) assert.equal(mobileAppearance({theme}).theme,'coffee-cream');
});
test('mobile preferences reject corrupt values and bound readable text controls', () => {
  assert.equal(mobileAppearance(null).fontSize,17);
  assert.equal(mobileAppearance({fontSize:'20px',lineHeight:NaN,visibility:'invalid'}).fontSize,17);
  assert.deepEqual(mobileAppearance({fontSize:90,lineHeight:.1,propertiesCollapsed:1,visibility:'notes'}),{theme:'coffee-cream',fontSize:24,lineHeight:1.4,propertiesCollapsed:false,visibility:'notes',vira:defaults});
});
test('private mobile assets are allowlisted to this pack and native local origin',()=>{
  const id='aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee',name='a'.repeat(64)+'.svg',base=`file:///private/Container/appearance/${id}/`;
  const status={pack:{id,assets:[name]},asset_base_url:base},url=`loom-theme://pack/${id}/${name}`;
  const convert=value=>value.replace('file://','capacitor://localhost/_capacitor_file_');
  assert.equal(privateAssetURL(status,url,convert),convert(base+name));
  for(const value of [url.replace(name,'../outside.svg'),'https://example.com/a.svg',url.replace(id,'other')])assert.equal(privateAssetURL(status,value,convert),null);
  assert.equal(privateAssetURL({...status,asset_base_url:'https://example.com/'},url,convert),null);
  assert.equal(privateAssetURL(status,url,()=> 'https://example.com/a.svg'),null);
  assert.equal(mobileAppearance({vira:{customAccent:'javascript:bad',family:'Ocean'}}).vira.customAccent,'');
});
test('live appearance changes only presentation, not a document or native journal', () => {
  const properties=new Map(),root={dataset:{},style:{setProperty:(key,value)=>properties.set(key,value)}};
  const document={documentElement:root};
  const prefs=applyMobileAppearance({theme:'graphite-jade',fontSize:19,lineHeight:1.8,propertiesCollapsed:true},document);
  assert.equal(root.dataset.theme,'graphite-jade');assert.equal(root.dataset.propertiesCollapsed,'true');
  assert.equal(properties.get('--font-size'),'19px');assert.equal(properties.get('--editor-line-height'),'1.8');assert.equal(prefs.fontSize,19);
});
test('mobile reuses cumulative desktop filters without changing pages or folders', () => {
  const entries=['AGENTS.md','readme.MD','Note.md','Preview.pdf','Source.py'].map(name=>({name,path:name,kind:'file'}));
  entries.push({name:'README.md',path:'folder',kind:'directory'});
  const saved=structuredClone(entries);
  assert.deepEqual(['off','hide-guides','notes'].map(mode=>nextExplorerVisibility(mode).id),['hide-guides','notes','off']);
  assert.deepEqual(visibleExplorerEntries(entries,'notes').map(entry=>entry.name),['Note.md','Preview.pdf','README.md']);
  assert.deepEqual(entries,saved);assert.equal(visibleExplorerEntries(entries,'off'),entries);
});
