import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import {mkdtemp,rm} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import {MainFiles} from '../src/transport.mjs';
import {BoxRoots} from '../src/box-roots.mjs';

async function fixture(t){
 const dir=await mkdtemp(path.join(os.tmpdir(),'loom-http-reuse-')),socket=path.join(dir,'api.sock'),agent=new http.Agent({keepAlive:true,maxSockets:1});let count=0;
 const server=http.createServer((request,response)=>{count++;if(count===2){request.socket.destroy();return;}response.end(JSON.stringify({ok:true,data:{count,method:request.method}}));});
 await new Promise(resolve=>server.listen(socket,resolve));
 const remote=new MainFiles(dir);remote.lane=async()=>({socket,agent});
 t.after(async()=>{agent.destroy();server.closeAllConnections();await new Promise(resolve=>server.close(resolve));await rm(dir,{recursive:true,force:true});});
 return {remote,count:()=>count};
}
test('a stale reused read socket gets one fresh read, without restarting its SSH lane',async t=>{
 const f=await fixture(t);assert.equal((await f.remote.api('/v1/health')).data.count,1);
 assert.equal((await f.remote.api('/v1/health')).data.count,3);assert.equal(f.count(),3);
});
test('a reused-socket failure never replays a write',async t=>{
 const f=await fixture(t);await f.remote.api('/v1/health');
 await assert.rejects(f.remote.api('/v1/files/workspace-path',{}, {method:'POST',body:{operation:'rename'}}),/socket hang up/);assert.equal(f.count(),2);
});

test('verified changes send only the three watch parameters over the existing socket', async t => {
 const dir = await mkdtemp(path.join(os.tmpdir(), 'loom-watch-request-'));
 const socket = path.join(dir, 'api.sock');
 const requests = [];
 const server = http.createServer((request, response) => {
  requests.push(request.url);
  response.setHeader('content-type', 'application/json');
  response.end(JSON.stringify({ok:true,data:{status:'ready',collection:'enrolled',changes:[],next_cursor:'position',more:false}}));
 });
 await new Promise(resolve => server.listen(socket, resolve));
 const binding = {root:'box:work',box_id:'work',box_key:'work_box'};
 const boxes = new BoxRoots([{...binding,ref:binding.root,writable:true}]);
 const remote = new MainFiles(dir, {boxes});
 const agent = new http.Agent();
 remote.lane = async name => {
  assert.equal(name, 'metadata');
  return {socket,agent};
 };
 t.after(async () => {
  agent.destroy();
  await new Promise(resolve => server.close(resolve));
  await rm(dir,{recursive:true,force:true});
 });
 assert.equal((await remote.watchChanges(binding, 'enrolled', 'start')).next_cursor, 'position');
 await assert.rejects(remote.watchChanges({...binding,box_key:'old'}, 'enrolled', 'start'), /replica key conflicts/);
 assert.deepEqual(requests, ['/v1/files/watch?root=box%3Awork&collection=enrolled&cursor=start']);
});
