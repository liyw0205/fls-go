import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { ROOT, goTool, jsonFile } from './release-common.mjs';
import { runtimeSmoke } from './smoke-release.mjs';

export async function operationSmoke(binary,dataDir,identity,web,env=process.env) {
  const scratch=mkdtempSync(join(tmpdir(),'fls-operation-client-'));
  const client=join(scratch,process.platform==='win32'?'fixture.exe':'fixture');
  try {
    await runtimeSmoke(binary,dataDir,identity,web,env);
    const build=spawnSync(goTool(ROOT,jsonFile(join(ROOT,'packaging/toolchains.json')).go),['build','-trimpath','-o',client,'./packaging/operation-fixture'],{cwd:ROOT,encoding:'utf8',timeout:120000});
    assert.equal(build.status,0,build.stderr||build.error?.message);
    const seed=spawnSync(client,[],{input:JSON.stringify({data_dir:dataDir}),encoding:'utf8',timeout:10000});
    assert.equal(seed.status,0,'Synthetic operation fixture failed');
    const evidence=JSON.parse(seed.stdout);assert.equal(evidence.callbacks,1);
    const inspect=async url=>{
      const get=(path,headers={})=>fetch(url+'/api/v1/'+path,{headers,signal:AbortSignal.timeout(5000)});
      assert.equal((await get('operations/'+evidence.completed.id)).status,401);
      const login=await fetch(url+'/api/v1/auth/login',{method:'POST',headers:{'Content-Type':'application/json',Origin:url},body:JSON.stringify({username:"admin",password:'synthetic-release-password',mode:'bearer'}),signal:AbortSignal.timeout(5000)});
      assert.equal(login.status,200);const headers={Authorization:'Bearer '+(await login.json()).data.session_token};
      const read=async(path,requestID)=>{
        const response=await get(path,headers);assert.equal(response.status,200);
        assert.equal(response.headers.get('cache-control'),'no-store');assert.equal(response.headers.get('x-request-id'),requestID);
        const body=await response.json();assert.equal(body.request_id,requestID);return body.data;
      };
      const completed=await read('operations/'+evidence.completed.id,evidence.completed.request_id);
      assert.deepEqual(completed,evidence.completed,'Current settings replaced the original receipt');
      assert.deepEqual(await read('operations/by-request/'+evidence.alias,evidence.alias),completed,'Alias did not return the original receipt');
      const pending=await read('operations/'+evidence.pending.id,evidence.pending.request_id);
      assert.deepEqual([pending.state,pending.code,pending.result,pending.events.length],['unknown','restart_unknown',evidence.pending.result,4]);
      assert.equal(pending.events.at(-1).phase,'recovery');assert.notEqual(pending.version,evidence.pending.version);
      assert.equal((await get('operations/'+evidence.foreign_id,headers)).status,404);
      assert.equal((await get('operations/by-request/'+'f'.repeat(32),headers)).status,404);
      const occupied=spawnSync(client,[],{input:JSON.stringify({data_dir:dataDir}),encoding:'utf8',timeout:5000});
      assert.equal(occupied.status,2,'Synthetic fixture ignored the live instance lock');
      return {completed,pending};
    };
    const first=await runtimeSmoke(binary,dataDir,identity,web,env,{inspect});
    const forced=await runtimeSmoke(binary,dataDir,identity,web,env,{inspect,forceStop:true});
    const restarted=await runtimeSmoke(binary,dataDir,identity,web,env,{inspect});
    assert.notEqual(forced.instance_id,restarted.instance_id);
    assert.deepEqual(first.operation_receipts,forced.operation_receipts);
    assert.deepEqual(forced.operation_receipts,restarted.operation_receipts,'Restart rewrote unknown evidence');
    const db=new DatabaseSync(join(dataDir,'data/panel.sqlite'),{readOnly:true});
    try {
      assert.equal(db.prepare('SELECT revision FROM settings').get().revision,evidence.current_revision,'Restart repeated a synthetic effect');
      const counts=db.prepare(`SELECT
        (SELECT count(*) FROM operations WHERE kind!='onboarding.skip') AS operations,
        (SELECT count(*) FROM operation_requests r JOIN operations o ON o.id=r.operation_id WHERE o.kind!='onboarding.skip') AS requests,
        (SELECT count(*) FROM operation_events e JOIN operations o ON o.id=e.operation_id WHERE o.kind!='onboarding.skip') AS events`).get();
      assert.deepEqual([counts.operations,counts.requests,counts.events],[3,4,12]);
    } finally {db.close();}
    return {original_snapshot:true,request_alias:true,principal_isolation:true,restart_unknown:true,no_reexecution:true};
  } finally {rmSync(scratch,{recursive:true,force:true});}
}
