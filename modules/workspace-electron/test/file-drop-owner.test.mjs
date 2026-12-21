import test from 'node:test';
import assert from 'node:assert/strict';
import {fileDropEffect} from '../renderer/file-tree.js';
test('Mac drag moves only within Mac, and copies explicitly to Main Box',()=>{
 assert.equal(fileDropEffect('mac','mac'),'move');assert.equal(fileDropEffect('mac','box'),'copy');
 assert.equal(fileDropEffect('mac','storage'),null);assert.equal(fileDropEffect('box','mac'),null);
 assert.equal(fileDropEffect('box','storage'),null);assert.equal(fileDropEffect('storage','box'),null);
 assert.equal(fileDropEffect('appdata_test','mac'),null);
});

test('Storage drag moves within one available protected root',()=>{
 const storage={ref:'storage',box_id:'personal',available:true,writable:true,read_only:false};
 assert.equal(fileDropEffect('storage','storage',[storage]),'move');
 assert.equal(fileDropEffect('storage','storage',[{...storage,read_only:true}]),null);
 assert.equal(fileDropEffect('box','storage',[storage]),null);
});
