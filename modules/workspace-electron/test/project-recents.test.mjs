import test from 'node:test';
import assert from 'node:assert/strict';
import {recentProjects,rememberProject,pinnedProjects,togglePinnedProject} from '../renderer/project-recents.js';

test('legacy recents stay Personal, scoped recents never bleed between Boxes',()=>{
  const values=new Map([['loom.recentProjects',JSON.stringify([{id:'p',name:'Personal project'}])]]);
  const storage={getItem:key=>values.get(key),setItem:(key,value)=>values.set(key,value)};
  assert.equal(recentProjects(storage,'box')[0].id,'p');
  assert.deepEqual(recentProjects(storage,'box:company'),[]);
  rememberProject(storage,'box:company',{id:'c',name:'Company project'});
  assert.deepEqual(recentProjects(storage,'box:company').map(({id,name})=>({id,name})),[{id:'c',name:'Company project'}]);
  assert.ok(Number.isFinite(Date.parse(recentProjects(storage,'box:company')[0].visitedAt)));
  assert.equal(recentProjects(storage,'box')[0].id,'p');
  rememberProject(storage,'box',{id:'p2',name:'Second personal project'});
  assert.deepEqual(recentProjects(storage,'box').map(item=>item.id),['p2','p']);
  assert.equal(recentProjects(storage,'box:company')[0].id,'c');
});
test('project pins are local per-Box preferences, independent of visit and lifecycle',()=>{
 const values=new Map(),storage={getItem:k=>values.get(k),setItem:(k,v)=>values.set(k,v)},project={id:'p',name:'Research'};
 assert.equal(togglePinnedProject(storage,'box',project),true);assert.deepEqual(pinnedProjects(storage,'box'),[project]);assert.deepEqual(pinnedProjects(storage,'box:company'),[]);
 assert.deepEqual(recentProjects(storage,'box'),[]);assert.equal(togglePinnedProject(storage,'box',project),false);assert.deepEqual(pinnedProjects(storage,'box'),[]);
});
