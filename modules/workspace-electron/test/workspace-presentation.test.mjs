import test from 'node:test';
import assert from 'node:assert/strict';
import {knowledgeFilterChips,removeKnowledgeFilter,attentionSummary,activityMatches,protectionPresentation,hostReading} from '../src/workspace-presentation.mjs';

test('host readings keep their sample time and qualify cached and delayed CPU',()=>{
 const sampled='2026-01-02T03:04:59Z',observed=Date.parse(sampled);
 const block={data:{host:{cpu:{available:true,value:0,sampled_at:sampled,stale_after_seconds:30}}}};
 assert.deepEqual(hostReading(block,'cpu',observed+1000),{value:0,observed,current:true});
 assert.equal(hostReading(block,'cpu',observed-7).current,true);
 assert.equal(hostReading(block,'cpu',observed-1001).current,false);
 assert.equal(hostReading({...block,stale:true},'cpu',observed-7).current,false);
 assert.equal(hostReading({...block,cached:true},'cpu',observed+1000).current,false);
 assert.equal(hostReading(block,'cpu',observed+31_000).current,false);
 assert.equal(hostReading(block,'temperature',observed).value,null);
});

test('every restored knowledge restriction is visible and individually removable',()=>{
 const filters={query:'x',category:'people',history:false,content:'notes',type:'person',tag:'subject/x',people:'Boss',property:'rank',propertyValue:0};
 assert.equal(knowledgeFilterChips(filters).length,8);
 assert.equal(removeKnowledgeFilter(filters,'category').category,undefined);
 assert.equal(removeKnowledgeFilter(filters,'history').history,true);
 assert.equal(removeKnowledgeFilter(filters,'property').propertyValue,undefined);
 assert.equal(removeKnowledgeFilter(filters,'tag').category,'people');
});
test('local holds and recovery route to attention while job history stays out of current work',()=>{
 const s=attentionSummary({summary:{counts:{accepted:12,held:2,conflict:1,queued:3,cancelled:5},local_recovery:2,placement_pending:1}});
 assert.deepEqual(s,{local:3,recovery:2,placement:1,pending:3});
 for(const status of ['held','conflict','local_recovery'])assert.ok(activityMatches({owner:'local',status},'attention'));
 assert.equal(activityMatches({owner:'jobs',status:'failed'},'attention'),false);
 assert.equal(activityMatches({owner:'jobs',status:'queued'},'running'),false);
 assert.equal(activityMatches({owner:'jobs',status:'queued'},'all'),true);
 for(const status of ['completed','failed','timed_out','cancelled'])assert.equal(activityMatches({owner:'jobs',status},'completed'),true);
});
test('unconfirmed previews and unknown states are not described as awaiting source acceptance',()=>{
 const local={summary:{counts:{preview:4,cancelled:2,resolved:3,accepted:8,queued:2,pending:1,prepared:1},local_recovery:0,placement_pending:0}};
 assert.equal(attentionSummary(local).pending,3);
 assert.equal(activityMatches({owner:'local',status:'queued'},'running'),true);
 assert.equal(activityMatches({owner:'local',status:'preview'},'running'),false);
 assert.equal(activityMatches({owner:'local',status:'cancelled'},'completed'),true);
});
test('retained critical findings do not become a fabricated current failed run',()=>{
 const value={available:true,state:'critical',last_success_at:'2026-11-13T13:00:00Z',last_failure_at:'2026-08-30T10:00:00Z',source_updated_at:'2026-11-13T13:00:00Z',stale_after_seconds:172800};
 const result=protectionPresentation(value,{},Date.parse('2026-11-13T18:00:00Z'));
 assert.equal(result.label,'Last success');assert.equal(result.state,'succeeded');assert.equal(result.ownerState,'critical');
 assert.equal(protectionPresentation({...value,last_failure_at:'2026-11-13T14:00:00Z'}).label,'Last run failed');
 assert.equal(protectionPresentation(value,{stale:true}).state,'stale');
 assert.equal(protectionPresentation({...value,last_success_at:null,last_failure_at:null}).label,'No dated run outcome');
});
