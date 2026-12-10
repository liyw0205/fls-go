import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { ROOT, goTool, jsonFile } from './release-common.mjs';
import { runtimeSmoke } from './smoke-release.mjs';

async function client(url) {
  const login=await fetch(url+'/api/v1/auth/login',{method:'POST',headers:{'Content-Type':'application/json',Origin:url},body:JSON.stringify({username:"admin",password:'synthetic-release-password',mode:'bearer'}),signal:AbortSignal.timeout(5000)});
  assert.equal(login.status,200);const authorization='Bearer '+(await login.json()).data.session_token;
  let sequence=1;
  const request=async(method,path,body,expected=200,identity={})=>{
    const id=(sequence++).toString(16).padStart(32,'0');
    const response=await fetch(url+'/api/v1/'+path,{method,headers:{Authorization:authorization,'Content-Type':'application/json',Origin:url,...(method==='GET'?{}:{'X-Request-ID':identity.request??id,'Idempotency-Key':identity.key??id})},...(body===undefined?{}:{body:JSON.stringify(body)}),signal:AbortSignal.timeout(5000)});
    assert.equal(response.status,expected,`${method} ${path}`);assert.equal(response.headers.get('cache-control'),'no-store');
    const result=await response.json();if(expected<300)assert.equal(result.ok,true);return result.data;
  };
  request.authorization=authorization;
  return request;
}

export async function taskSmoke(binary,dataDir,identity,web,env=process.env) {
  const scratch=mkdtempSync(join(tmpdir(),'fls-task-client-'));
  const fixture=join(scratch,process.platform==='win32'?'fixture.exe':'fixture');
  try {
    const initial=await runtimeSmoke(binary,dataDir,identity,web,env,{inspect:async url=>{
      const request=await client(url);const source={name:'Synthetic task',command:'printf test',env:{TOKEN:'synthetic-private-task-value'}};
      const preview=async(kind,targets=[],revisions={},options={})=>request('POST','operations/preview',{kind,targets,revisions,options});
      const createPreview=await preview('tasks.create',[],{},source);
      assert.ok(createPreview.confirmation_token && createPreview.intent_hash);
      assert.ok(!JSON.stringify(createPreview).includes(source.env.TOKEN),'Preview leaked task secret');
      const confirmedSource={...source,confirmation_token:createPreview.confirmation_token};
      const original=await request('POST','tasks',confirmedSource,201,{request:'1'.repeat(32),key:'2'.repeat(32)});
      const task=original.result.task;assert.equal(task.enabled,true);assert.deepEqual(task.env_set,{TOKEN:true});assert.ok(!JSON.stringify(original).includes(source.env.TOKEN));
      const replay=await request('POST','tasks',confirmedSource,201,{request:'3'.repeat(32),key:'2'.repeat(32)});assert.deepEqual(replay,original);
      assert.deepEqual(await request('GET','operations/by-request/'+'3'.repeat(32)),original);
      await request('POST','tasks',confirmedSource,409,{request:'4'.repeat(32),key:'5'.repeat(32)});
      await request('POST',`tasks/${task.id}/enabled`,{revision:1,enabled:false},200,{request:'6'.repeat(32),key:'7'.repeat(32)});
      const copy=await request('POST',`tasks/${task.id}/copy`,{revision:2,name:'Copied task'});assert.notEqual(copy.result.task.id,task.id);assert.equal(copy.result.task.run_count,0);assert.deepEqual(copy.result.task.env_set,{TOKEN:true});
      const saved=await request('PUT',`tasks/${task.id}`,{revision:2,name:'Updated task',command:'printf updated'});assert.equal(saved.result.task.revision,3);assert.equal(saved.result.scheduler_apply.code,'scheduler_pending');
      const bulk={action:'pin',items:[{id:task.id,revision:3},{id:task.id,revision:3},{id:'missing-task',revision:1}]};
      const bulkPreview=await preview('tasks.bulk',bulk.items.map(item=>item.id),Object.fromEntries(bulk.items.map(item=>[item.id,item.revision])),{action:bulk.action});
      assert.ok(bulkPreview.confirmation_token && bulkPreview.items.length===2);
      const confirmedBulk={...bulk,confirmation_token:bulkPreview.confirmation_token};
      const submitted=await request('POST','tasks/bulk',confirmedBulk,202,{request:'8'.repeat(32),key:'9'.repeat(32)});
      let completed;const deadline=Date.now()+10000;
      do {completed=await request('GET',`jobs/${submitted.job.id}`);if(completed.status==='partial')break;await new Promise(resolve=>setTimeout(resolve,10));}while(Date.now()<deadline);
      assert.equal(completed.status,'partial');assert.deepEqual([completed.result.total,completed.result.applied,completed.result.failed],[2,1,1]);
      assert.equal((await request('POST','tasks/bulk',confirmedBulk,202,{request:'8'.repeat(32),key:'9'.repeat(32)})).job.id,completed.id);
      assert.equal((await request('GET',`tasks/${task.id}`)).revision,4);
      assert.equal((await request('GET','jobs?kind=tasks.bulk&status=partial')).total,1);
      const missing={action:'copy',items:Array.from({length:100},(_,i)=>({id:'missing-cancel-'+i,revision:1}))};
      let cancelled=false;
      for(let attempt=0;attempt<8&&!cancelled;attempt++) {
        const result=await request('POST','tasks/bulk',missing,202);
        for(let retry=0;retry<30&&!cancelled;retry++) {
          const job=await request('GET',`jobs/${result.job.id}`);
          if(!['queued','running'].includes(job.status))break;
          const id=(10000+attempt*100+retry).toString(16).padStart(32,'0');
          const response=await fetch(url+`/api/v1/jobs/${job.id}/cancel`,{method:'POST',headers:{Authorization:request.authorization,'Content-Type':'application/json',Origin:url,'X-Request-ID':id,'Idempotency-Key':id},body:JSON.stringify({expected_version:job.version}),signal:AbortSignal.timeout(5000)});
          if(response.status===202) {const receipt=(await response.json()).data;assert.equal(receipt.kind,'jobs.cancel');assert.equal(receipt.state,'succeeded');cancelled=true;}
          else {assert.equal(response.status,409);const error=(await response.json()).error;assert.ok(['stale_version','unsupported_operation'].includes(error.code));}
        }
      }
      assert.equal(cancelled,true,'No explicit cancellation receipt was accepted');
      return {task_id:task.id,revision:4,copy_id:copy.result.task.id};
    }});
    const source=initial.operation_receipts;
    const build=spawnSync(goTool(ROOT,jsonFile(join(ROOT,'packaging/toolchains.json')).go),['build','-trimpath','-o',fixture,'./packaging/task-fixture'],{cwd:ROOT,encoding:'utf8',timeout:120000});assert.equal(build.status,0,build.stderr||build.error?.message);
    const seed=spawnSync(fixture,[],{input:JSON.stringify({data_dir:dataDir,task_id:source.task_id,revision:source.revision}),encoding:'utf8',env,timeout:10000});assert.equal(seed.status,0,'Synthetic interrupted job seed failed');const evidence=JSON.parse(seed.stdout);
    let snapshot;
    const inspect=async url=>{
      const request=await client(url);const job=await request('GET','jobs/'+evidence.job_id);
      assert.deepEqual([job.status,job.code],['unknown','restart_unknown']);
      const operation=await request('GET','operations/by-request/'+evidence.request_id);assert.deepEqual([operation.state,operation.code],['unknown','restart_unknown']);
      const repeated=await request('POST','tasks/bulk',evidence.bulk,202,{request:evidence.request_id,key:evidence.key});assert.deepEqual(repeated.job,job);assert.deepEqual(repeated.operation,operation);
      if(snapshot)assert.deepEqual(job,snapshot,'Restart rewrote unknown job');else snapshot=job;
      return {job,operation};
    };
    await runtimeSmoke(binary,dataDir,identity,web,env,{inspect:async url=>{
      const result=await inspect(url);const request=await client(url);
      const deletion=await request('POST','operations/preview',{kind:'tasks.delete',targets:[source.task_id],revisions:{[source.task_id]:source.revision},options:{}});
      assert.ok(deletion.confirmation_token);
      await request('DELETE','tasks/'+source.task_id,{revision:source.revision,confirmation_token:deletion.confirmation_token},200,{request:'a'.repeat(32),key:'b'.repeat(32)});
      await request('GET','tasks/'+source.task_id,undefined,404);
      return result;
    },forceStop:true});
    await runtimeSmoke(binary,dataDir,identity,web,env,{inspect:async url=>{
      const original=await inspect(url);const request=await client(url);
      const path=`operations/${original.operation.id}/reconcile`;
      const version=original.operation.version;
      await request('POST',path,{expected_version:version,action:'confirm_applied'},409);
      const body={expected_version:version,action:'confirm_not_applied'};
      const reference={request:'c'.repeat(32),key:'c'.repeat(32)};
      const receipt=await request('POST',path,body,200,reference);
      assert.equal(receipt.kind,'operations.reconcile');assert.equal(receipt.state,'succeeded');
      assert.equal(receipt.result.status,'failed');assert.equal(receipt.result.result.applied,0);
      assert.deepEqual(await request('POST',path,body,200,reference),receipt);
      await request('POST',path,body,409);
      const job=await request('GET','jobs/'+evidence.job_id);
      const operation=await request('GET','operations/'+original.operation.id);
      assert.equal(job.status,'failed');assert.equal(operation.state,'failed');
      assert.equal(operation.events.at(-1).phase,'reconcile');
      return {job,operation,reconcile:receipt};
    }});
    const db=new DatabaseSync(join(dataDir,'data/panel.sqlite'),{readOnly:true});
    try {
      assert.equal(db.prepare('SELECT count(*) AS n FROM tasks').get().n,1,'Unknown job repeated a task copy');
      assert.equal(db.prepare("SELECT count(*) AS n FROM runs WHERE id='run_synthetic_retained' AND task_id IS NULL AND task_name='Retained snapshot'").get().n,1,'Task deletion discarded history');
      const cipher=db.prepare('SELECT value_cipher FROM task_env WHERE task_id=? AND key=?').get(source.copy_id,'TOKEN').value_cipher;assert.ok(!Buffer.from(cipher).includes(Buffer.from('synthetic-private-task-value')));
      assert.equal(db.prepare("SELECT count(*) AS n FROM jobs WHERE input_json LIKE '%synthetic-private-task-value%' OR result_json LIKE '%synthetic-private-task-value%'").get().n,0);
    } finally {db.close();}
    return {task_crud:true,secret_redaction:true,copy_secret_rebound:true,bulk_partial:true,explicit_cancel:true,restart_unknown:true,task_reconcile:true,no_reexecution:true,history_retained:true};
  } finally {rmSync(scratch,{recursive:true,force:true});}
}
