import test from 'node:test';
import assert from 'node:assert/strict';
import {filenameFailurePage,visibleFilenameItems} from '../src/search-results.mjs';

test('an invalid directory cursor ends continuation and requests an explicit search restart',()=>{
 const page=filenameFailurePage({code:'files.cursor_invalid'});
 assert.equal(page.restart_required,true);assert.equal(page.has_more,false);assert.equal(page.next_cursor,'');
 assert.deepEqual(page.entries,[]);assert.match(page.notice,/Known matches remain available/);
});
test('permission, binding and transport failures do not become cursor resets',()=>{
 for(const code of ['files.root_changed','files.access_denied','ECONNRESET',undefined])assert.equal(filenameFailurePage({code}),null);
});


test('a continued page stays selectable after 60 real hits and cached suggestions',()=>{
 const known=Array.from({length:60},(_,index)=>({label:`Cached report ${index+1}`}));
 const actual=Array.from({length:61},(_,index)=>({label:`Report ${index+1}`,group:'Filename matches'}));
 assert.equal(visibleFilenameItems(known,'report').length,60);
 const visible=visibleFilenameItems([...known,...actual],'report');
 assert.equal(visible.length,61);
 assert.equal(visible[60].label,'Report 61');
});
