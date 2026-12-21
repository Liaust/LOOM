import test from 'node:test';
import assert from 'node:assert/strict';
import {bindSearchInput} from '../renderer/search.mjs';

test('rapid Return after a query change cannot open the previous first result', async t => {
  t.mock.timers.enable({apis:['setTimeout']});
  const input={value:'first'};
  const opened=[];
  let first;
  const controls=bindSearchInput(input,{
    delay:350,active:()=>true,reset:()=>{first=undefined;},
    load:query=>{first=query;},pick:()=>{if(first)opened.push(first);},move:()=>{}
  });
  controls.start();
  input.value='second';input.oninput();
  const enter=()=>input.onkeydown({key:'Enter',preventDefault(){}});
  enter();
  assert.deepEqual(opened,[]);
  t.mock.timers.tick(350);
  enter();
  assert.deepEqual(opened,['second']);
});

test('a delayed response is rejected after a query, scope or sheet change', t => {
  t.mock.timers.enable({apis:['setTimeout']});
  const input={value:'same query'}, replies=[];
  let active=true;
  const controls=bindSearchInput(input,{
    delay:350,active:()=>active,reset(){},load:(_,current)=>{replies.push(current);},pick(){},move(){}
  });
  controls.start();
  input.value='different query';input.oninput();
  assert.equal(replies[0](),false);
  t.mock.timers.tick(350);
  assert.equal(replies[1](),true);
  active=false;
  assert.equal(replies[1](),false);
  active=true;controls.stop();
  assert.equal(replies[1](),false);
});
