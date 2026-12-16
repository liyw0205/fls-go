import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { createInterface } from 'node:readline';
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, writeFileSync, rmSync, existsSync, lstatSync, realpathSync, chmodSync } from 'node:fs';
import { join, resolve, relative, sep, isAbsolute } from 'node:path';
import { tmpdir } from 'node:os';
import { parseArgs } from 'node:util';
import { DatabaseSync } from 'node:sqlite';
import { ROOT, context, webSnapshot, goTool, goModules, dependencies, inspectArchive, command, readRegular, releaseDirectory, writeExclusive, sha256, schemaCompatibility, assertSchemaUpgrade } from './release-common.mjs';
import { verifyArchive, SMOKE_CHECKS } from './verify-release.mjs';
import { buildSmokeCandidate } from './smoke-candidate.mjs';
import { collectNativeHost, assertNativeHost } from './native-host.mjs';
import { mfaSmoke } from './mfa-smoke.mjs';
import { notificationSmoke } from './notification-smoke.mjs';
import { operationSmoke } from './operation-smoke.mjs';
import { taskSmoke } from './task-smoke.mjs';

export const nativePlatform=()=>`${process.platform==='win32'?'windows':process.platform}_${process.arch==='x64'?'amd64':process.arch}`;
function restoreScratchPermissions(path) {
  const stat=lstatSync(path);
  if(!stat.isDirectory())return;
  // Go module caches are read-only; never follow links outside this fixture.
  if((stat.mode&0o700)!==0o700)chmodSync(path,(stat.mode&0o777)|0o700);
  for(const name of readdirSync(path))restoreScratchPermissions(join(path,name));
}
export async function withSmokeScratch(inspect) {
  const scratch=mkdtempSync(join(tmpdir(),'fls-release-smoke-'));
  let failed=false,failure;
  try {return await inspect(scratch);}
  catch(error){failed=true;failure=error;throw error;}
  finally {
    try {restoreScratchPermissions(scratch);rmSync(scratch,{recursive:true,force:true});}
    catch(error) {
      if(failed)throw new AggregateError([failure,error],`Release smoke failed: ${failure?.message??failure}; isolated scratch cleanup also failed: ${error.message}`,{cause:failure});
      throw error;
    }
  }
}
export function assertNative(target) {
  assert.equal(target.goos+'_'+target.goarch,nativePlatform(),'Native smoke requires the actual target host');
  assert.ok(target.native_smoke,'This target has no native smoke runner');
  return assertNativeHost(target,collectNativeHost());
}
const within=(parent,path)=>{
  const child=relative(realpathSync(parent),realpathSync(path));
  assert.ok(child!=='' && child!=='..' && !child.startsWith('..'+sep) && !isAbsolute(child),'Lifecycle path escaped the isolated test root');
};
export function runJSON(binary,args,env) {
  const result=spawnSync(binary,args,{encoding:'utf8',env,timeout:30000,maxBuffer:1024*1024});
  let diagnostic=result.stderr?.trim()||result.error?.message||'';
  if(result.status!==0 && !diagnostic) {
    try {const error=JSON.parse(result.stdout).error;if(typeof error==='string')diagnostic=error;} catch {}
  }
  assert.equal(result.status,0,`Lifecycle command ${args[0]} exited ${result.status}: ${diagnostic.slice(0,12*1024)}`);
  return JSON.parse(result.stdout);
}
function assertVersion(version,identity,web) {
  const schema=identity.schema??schemaCompatibility();
  assert.deepEqual([version.version,version.commit,version.build_time,version.web_sha256,version.platform,version.schema_min,version.schema_max],[identity.version,identity.commit,identity.build_time,web.sha256,nativePlatform(),schema.min,schema.max],'Runtime binary identity mismatch');
}
async function stop(child,closed,force=false) {
  if(!child.pid || child.exitCode!==null || child.signalCode!==null)return;
  const wait=async ms=>{let timer;try{return await Promise.race([closed.then(()=>true),new Promise(resolve=>{timer=setTimeout(()=>resolve(false),ms);})]);}finally{clearTimeout(timer);}};
  child.kill(force?'SIGKILL':'SIGTERM');
  if(await wait(5000))return;
  child.kill('SIGKILL');assert.ok(await wait(5000),'Smoke child did not terminate');
}
async function authenticationSmoke(url,dataDir,schemaMax) {
  const request=(path,options={})=>fetch(url+path,{...options,signal:AbortSignal.timeout(5000)});
  const post=(path,body,headers={})=>request(path,{method:'POST',headers:{'Content-Type':'application/json',Origin:url,...headers},body:JSON.stringify(body)});
  const status=await request('/api/v1/auth/setup');assert.equal(status.status,200);
  assert.equal(status.headers.get('cache-control'),'no-store');
  const setup=(await status.json()).data;const admin=schemaMax>=9?'synthetic-release-password':'synthetic-release-admin-credential';
  const account=schemaMax>=9?{username:'admin',password:admin}:{admin_token:admin};
  if(setup.required) {
    let body=account;
    if(schemaMax>=9){
      assert.equal(setup.bootstrap_ready,false);assert.equal(setup.credentials_version,2);assert.equal(setup.flow_version,2);
      assert.equal(existsSync(join(dataDir,'secrets/bootstrap.token')),false);
    } else {
      assert.equal(setup.bootstrap_ready,true);
      const bootstrap=readRegular(join(dataDir,'secrets/bootstrap.token')).toString('utf8').trim();
      assert.match(bootstrap,/^[a-f0-9]{64}$/);body={bootstrap_token:bootstrap,admin_token:admin};
    }
    assert.equal((await post('/api/v1/auth/setup',body)).status,201);
    assert.equal((await post('/api/v1/auth/setup',body)).status,409);
  }
  assert.equal((await request('/api/v1/tasks')).status,401);
  const login=await post('/api/v1/auth/login',account);assert.equal(login.status,200);
  const cookieHeader=login.headers.get('set-cookie');assert.match(cookieHeader,/HttpOnly/);assert.match(cookieHeader,/SameSite=Lax/);
  const cookie=cookieHeader.split(';')[0];const data=(await login.json()).data;
  assert.equal(data.session_token,undefined);assert.match(data.session.csrf_token,/^[a-f0-9]{64}$/);
  assert.equal((await request('/api/v1/auth/session',{headers:{Cookie:cookie}})).status,200);
  assert.equal((await request('/api/v1/tasks',{headers:{Cookie:cookie}})).status,schemaMax>=7?200:404);
  if(schemaMax>=11) {
    const initial=await request('/api/v1/onboarding',{headers:{Cookie:cookie}});assert.equal(initial.status,200);
    let onboarding=(await initial.json()).data;
    if(onboarding.next_step==='') {
      assert.equal(onboarding.complete,true);assert.equal(onboarding.next_step,'');
      for(const step of ['notification','bots']) {
        assert.ok(['not_required','skipped'].includes(onboarding[step].status));
        assert.equal(onboarding[step].configuration_available,false);
      }
    } else {
      assert.equal(onboarding.revision,1);assert.equal(onboarding.next_step,'notification');
      assert.equal(onboarding.notification.configuration_available,false);assert.equal(onboarding.bots.configuration_available,false);
      for(const [index,step] of ['notification','bots'].entries()) {
        const requestId=(index+1).toString(16).padStart(32,'0');const key=(index+101).toString(16).padStart(32,'0');
        const result=await request('/api/v1/onboarding',{method:'PUT',headers:{'Content-Type':'application/json',Origin:url,Cookie:cookie,'X-CSRF-Token':data.session.csrf_token,'X-Request-ID':requestId,'Idempotency-Key':key},body:JSON.stringify({step,action:'skip',revision:onboarding.revision})});
        assert.equal(result.status,200);const receipt=(await result.json()).data;assert.equal(receipt.state,'succeeded');onboarding=receipt.result.onboarding;assert.equal(onboarding.revision,index+2);
        const original=await request('/api/v1/operations/by-request/'+requestId,{headers:{Cookie:cookie}});assert.equal(original.status,200);assert.equal((await original.json()).data.id,receipt.id);
      }
      assert.equal(onboarding.complete,true);assert.equal(onboarding.next_step,'');
    }
  }
  assert.equal((await post('/api/v1/auth/logout',{}, {Cookie:cookie})).status,403);
  assert.equal((await post('/api/v1/auth/logout',{}, {Cookie:cookie,'X-CSRF-Token':data.session.csrf_token})).status,200);
  assert.equal((await request('/api/v1/auth/session',{headers:{Cookie:cookie}})).status,401);
  const bearer=await post('/api/v1/auth/login',{...account,mode:'bearer'});assert.equal(bearer.status,200);
  assert.equal(bearer.headers.get('set-cookie'),null);
  const token=(await bearer.json()).data.session_token;assert.match(token,/^[a-f0-9]{64}$/);
  assert.equal((await request('/api/v1/auth/session',{headers:{Authorization:'Bearer '+token}})).status,200);
  assert.equal((await post('/api/v1/auth/logout',{}, {Authorization:'Bearer '+token})).status,200);
  assert.equal((await request('/api/v1/auth/session',{headers:{Authorization:'Bearer '+token}})).status,401);
}
export async function runtimeSmoke(binary,dataDir,identity,web,env=process.env,{verifyMFA=false,verifyVideo=false,inspect,forceStop=false}={}) {
  const version=runJSON(binary,['version','--json'],env);assertVersion(version,identity,web);
  const child=spawn(binary,['serve','--listen','127.0.0.1:0','--data-dir',dataDir],{env,stdio:['ignore','ignore','pipe']});
  let closedResolve;const closed=new Promise(resolve=>{closedResolve=resolve;});
  child.once('close',closedResolve);
  const lines=createInterface({input:child.stderr});
  let timer;
  try {
    const address=await new Promise((resolve,reject)=>{
      timer=setTimeout(()=>reject(new Error('Smoke startup timeout')),10000);
      child.once('error',reject);child.once('exit',code=>reject(new Error('Smoke startup exited: '+code)));
      lines.on('line',line=>{let record;try{record=JSON.parse(line);}catch{return;}if(record.address)resolve(record.address);});
    });
    clearTimeout(timer);
    assert.ok(/^127\.0\.0\.1:[1-9][0-9]*$/.test(address),'Smoke service did not bind loopback');
    const url='http://'+address;
    const response=await fetch(url+'/healthz',{signal:AbortSignal.timeout(3000)});assert.equal(response.status,200);
    const health=(await response.json()).data;
    assert.deepEqual([health.version,health.commit,health.web_sha256],[identity.version,identity.commit,web.sha256],'Health identity mismatch');
    assert.ok(/^[a-f0-9]{32}$/.test(health.instance_id),'Invalid service instance identity');
    const database=readRegular(join(dataDir,'data','panel.sqlite'));
    assert.ok(database.length>=100 && database.subarray(0,16).equals(Buffer.from('SQLite format 3\0')),'Service did not create a SQLite database');
    assert.equal(database.readUInt32BE(60),version.schema_max,'Database schema differs from binary compatibility');
    // build.json is embedded metadata, not a public route. Its bytes are
    // covered by the binary inspection and the runtime Web digest above.
    for(const file of web.files.filter(file=>file.path==='index.html' || file.path.startsWith('assets/') || ['favicon.svg','favicon.png','FLS-ICON-LICENSE.txt'].includes(file.path))) {
      const asset=await fetch(url+'/'+(file.path==='index.html'?'':file.path),{signal:AbortSignal.timeout(3000)});assert.equal(asset.status,200);
      const data=Buffer.from(await asset.arrayBuffer());assert.equal(data.length,file.size);assert.equal(sha256(data),file.sha256,'Served Web content mismatch');
    }
    const duplicate=spawnSync(binary,['serve','--listen','127.0.0.1:0','--data-dir',dataDir],{env,timeout:3000,encoding:'utf8'});
    assert.equal(duplicate.status,6,'Installed instance lock was not exclusive');
    if(version.schema_max>=3)await authenticationSmoke(url,dataDir,version.schema_max);
    if(verifyVideo) {
      assert.ok(version.schema_max>=10,'Video smoke requires the implemented schema');
      await (await import('./video-smoke.mjs')).videoSmoke(url,'synthetic-release-password');
    }
    if(verifyMFA) {
      assert.ok(version.schema_max>=4,'MFA smoke requires the implemented schema');
      await mfaSmoke(url,'synthetic-release-password');
      assert.ok(version.schema_max>=5,'Notification smoke requires the implemented schema');
      await notificationSmoke(url,'synthetic-release-password');
    }
    return {version,instance_id:health.instance_id,...(inspect?{operation_receipts:await inspect(url)}:{})};
  } finally {clearTimeout(timer);lines.close();await stop(child,closed,forceStop);}
}
function unpack(root,archive,directory,go) {
  mkdirSync(directory,{recursive:true});
  const result=JSON.parse(command(go,['run','./packaging/archive','extract','--archive',archive,'--out',directory],{cwd:root}));
  return join(directory,result.root);
}
function validatePackage(root,archive,identity,target,go) {
  const web=webSnapshot(root,join(root,'web/dist'),identity);
  const manifest=verifyArchive(root,identity,target,web,dependencies(root,goModules(root,go)),inspectArchive(root,archive,join(root,'web/dist'),go));
  return {web,manifest};
}
async function releasedSchemaUpgrade(root,scratch,packageDir,identity,target,web,go) {
  const baseline=JSON.parse(readRegular(join(root,'packaging/schema-baseline.json')));
  const asset=baseline.assets[target.id];assert.ok(asset,'No released schema baseline for this target');
  const response=await fetch(`https://github.com/liyw0205/fls-go/releases/download/${baseline.tag}/${asset.name}`,{signal:AbortSignal.timeout(60000)});
  assert.equal(response.status,200,'Released schema baseline download failed');
  const chunks=[];let size=0;
  for await(const chunk of response.body) {size+=chunk.length;assert.ok(size<=asset.size,'Oversized released schema baseline');chunks.push(chunk);}
  const content=Buffer.concat(chunks);assert.equal(content.length,asset.size);assert.equal(sha256(content),asset.sha256,'Released schema baseline digest changed');
  const archive=join(scratch,asset.name);writeFileSync(archive,content,{flag:'wx',mode:0o600});
  const oldPackage=unpack(root,archive,join(scratch,'schema-baseline'),go);
  const oldManifest=JSON.parse(readRegular(join(oldPackage,'manifest.json')));
  assert.deepEqual([oldManifest.tag,oldManifest.commit,oldManifest.schema],[baseline.tag,baseline.commit,baseline.schema]);
  const oldIdentity={...oldManifest,schema:baseline.schema};const oldWeb={sha256:oldManifest.web_sha256,files:oldManifest.web_files};
  const home=join(scratch,'schema-upgrade-home');mkdirSync(home);
  const env={...process.env,HOME:home,USERPROFILE:home,LOCALAPPDATA:join(home,'AppData/Local'),APPDATA:join(home,'AppData/Roaming'),XDG_DATA_HOME:join(home,'.local/share'),XDG_BIN_HOME:join(home,'.local/bin')};
  mkdirSync(env.LOCALAPPDATA,{recursive:true});mkdirSync(env.APPDATA,{recursive:true});
  const suffix=target.goos==='windows'?'.exe':'';const dataDir=join(home,'runtime');
  const installed=runJSON(join(oldPackage,'fls-goctl'+suffix),['install','--user','--package-dir',oldPackage,'--data-dir',dataDir,'--no-start','--yes','--json'],env);
  within(home,installed.program_dir);within(home,dataDir);
  await runtimeSmoke(join(installed.program_dir,'fls-go'+suffix),dataDir,oldIdentity,oldWeb,env);
  const originalKey=readRegular(join(dataDir,'secrets/instance.key'));assert.equal(originalKey.length,32);
  const path=join(dataDir,'data/panel.sqlite');const settings='{"synthetic_upgrade_setting":true}';
  const db=new DatabaseSync(path);
  try {db.prepare('UPDATE settings SET revision=7,value_json=? WHERE singleton=1').run(settings);} finally {db.close();}
  const updated=runJSON(join(packageDir,'fls-goctl'+suffix),['update','--user','--package-dir',packageDir,'--data-dir',dataDir,'--no-start','--yes','--json'],env);
  assert.deepEqual([updated.version,updated.previous_version],[identity.version,oldManifest.version]);
  const current=join(updated.program_dir,'fls-go'+suffix);
  if(schemaCompatibility(root).max>=9) {
    const migration=spawnSync(current,['auth','migrate','--data-dir',dataDir,'--input-stdin'],{
      env,encoding:'utf8',timeout:30000,input:JSON.stringify({current_admin_token:'synthetic-release-admin-credential',username:'admin',password:'synthetic-release-password',password_confirm:'synthetic-release-password'}),
    });
    assert.equal(migration.status,0,migration.stderr||migration.error?.message);
    assert.ok(!migration.stdout.includes('synthetic-release'),'Migration printed credentials');
  }
  await runtimeSmoke(current,dataDir,identity,web,env);
  const key=readRegular(join(dataDir,'secrets/instance.key'));assert.equal(key.length,32);
  assert.deepEqual(key,originalKey,'Schema upgrade replaced the released instance key');
  await runtimeSmoke(current,dataDir,identity,web,env);
  assert.deepEqual(readRegular(join(dataDir,'secrets/instance.key')),key,'Restart replaced the instance key');
  const inspected=new DatabaseSync(path,{readOnly:true});
  try {
    const row=inspected.prepare('SELECT revision,value_json FROM settings WHERE singleton=1').get();
    assert.deepEqual([row.revision,row.value_json],[7,settings],'Released schema upgrade lost settings');
    assert.equal(inspected.prepare('PRAGMA user_version').get().user_version,schemaCompatibility(root).max);
    assert.equal(inspected.prepare('SELECT count(*) AS n FROM schema_migrations').get().n,schemaCompatibility(root).max);
  } finally {inspected.close();}
  const checkpointBase=join(dataDir,'data/migration-checkpoints');
  const checkpoints=readdirSync(checkpointBase);assert.equal(checkpoints.length,1,'Upgrade/restart did not retain exactly one checkpoint');
  const checkpointID=checkpoints[0];assert.match(checkpointID,/^[a-f0-9]{32}$/);
  const checkpointPath=join(checkpointBase,checkpointID);
  const checkpoint=JSON.parse(readRegular(join(checkpointPath,'manifest.json')));
  const snapshot=readRegular(join(checkpointPath,'panel.sqlite'));
  assert.deepEqual([checkpoint.id,checkpoint.source_root,checkpoint.from_schema,checkpoint.to_schema,checkpoint.database_size,checkpoint.database_sha256],[checkpointID,dataDir,baseline.schema.max,schemaCompatibility(root).max,snapshot.length,sha256(snapshot)]);
  const rollback=new DatabaseSync(join(checkpointPath,'panel.sqlite'),{readOnly:true});
  try {
    assert.equal(rollback.prepare('PRAGMA user_version').get().user_version,baseline.schema.max);
    const row=rollback.prepare('SELECT revision,value_json FROM settings WHERE singleton=1').get();
    assert.deepEqual([row.revision,row.value_json],[7,settings],'Checkpoint lost pre-upgrade settings');
  } finally {rollback.close();}
  const manager=join(packageDir,'fls-goctl'+suffix);
  const verified=runJSON(manager,['database','verify','--data-dir',dataDir,'--checkpoint',checkpointID,'--json'],env);
  assert.deepEqual([verified.action,verified.state,verified.checkpoint],['database_verify','success',checkpoint]);
  const before=sha256(readRegular(path));const recoveredRoot=join(home,'recovered-schema');
  const recovered=runJSON(manager,['database','recover','--data-dir',dataDir,'--checkpoint',checkpointID,'--target-dir',recoveredRoot,'--yes','--json'],env);
  assert.deepEqual([recovered.action,recovered.state,recovered.target_dir,recovered.checkpoint],['database_recover','success',recoveredRoot,checkpoint]);
  assert.equal(sha256(readRegular(join(recoveredRoot,'data/panel.sqlite'))),checkpoint.database_sha256,'Recovery changed snapshot bytes');
  assert.ok(!existsSync(join(recoveredRoot,'.fls-go-recovery.pending')) && existsSync(join(recoveredRoot,'.fls-go-recovery.json')),'Recovery did not commit its readiness marker');
  await runtimeSmoke(join(oldPackage,'fls-go'+suffix),recoveredRoot,oldIdentity,oldWeb,env);
  assert.equal(sha256(readRegular(path)),before,'Isolated recovery changed the original database');
  assert.deepEqual(readRegular(join(dataDir,'secrets/instance.key')),key,'Recovery changed the original key');
  runJSON(join(packageDir,'fls-goctl'+suffix),['uninstall','--user','--yes','--json'],env);
  assert.deepEqual(readRegular(join(dataDir,'secrets/instance.key')),key,'Uninstall changed retained secrets');
  const report={from_tag:baseline.tag,from_commit:baseline.commit,archive_sha256:asset.sha256,from_schema:baseline.schema.max,to_schema:schemaCompatibility(root).max,account_credentials_migrated:true,settings_preserved:true,key_preserved:true,checkpoint:{id:checkpointID,database_sha256:checkpoint.database_sha256,from_schema:checkpoint.from_schema,verified:true,recovered:true,original_preserved:true}};
  assertSchemaUpgrade(report,target,schemaCompatibility(root));return report;
}
export async function smokeRelease(root,options) {
  const identity=context(root,options.tag,options.commit);
  const target=identity.selected.find(target=>target.id===options.target);assert.ok(target,'Smoke target is not selected');const host=assertNative(target);
  const go=goTool(root,identity.toolchains.go);const archive=resolve(root,options.archive);
  const digest=sha256(readRegular(archive));const {web,manifest}=validatePackage(root,archive,identity,target,go);
  return withSmokeScratch(async scratch=>{
    const home=join(scratch,'home');mkdirSync(home);
    const env={...process.env,HOME:home,USERPROFILE:home,LOCALAPPDATA:join(home,'AppData/Local'),APPDATA:join(home,'AppData/Roaming'),XDG_DATA_HOME:join(home,'.local/share'),XDG_CONFIG_HOME:join(home,'.config'),XDG_STATE_HOME:join(home,'.local/state'),XDG_CACHE_HOME:join(home,'.cache'),XDG_BIN_HOME:join(home,'.local/bin')};
    mkdirSync(env.LOCALAPPDATA,{recursive:true});mkdirSync(env.APPDATA,{recursive:true});
    const packageDir=unpack(root,archive,join(scratch,'current'),go);const suffix=target.goos==='windows'?'.exe':'';
    const manager=join(packageDir,'fls-goctl'+suffix);assertVersion(runJSON(manager,['version','--json'],env),identity,web);
    const schemaUpgrade=await releasedSchemaUpgrade(root,scratch,packageDir,identity,target,web,go);
    await runtimeSmoke(join(packageDir,'fls-go'+suffix),join(scratch,'direct-runtime'),identity,web,env,{verifyMFA:true});
    await runtimeSmoke(join(packageDir,'fls-go'+suffix),join(scratch,'video-runtime'),identity,web,env,{verifyVideo:true});
    await operationSmoke(join(packageDir,'fls-go'+suffix),join(scratch,'operation-runtime'),identity,web,env);
    await taskSmoke(join(packageDir,'fls-go'+suffix),join(scratch,'task-runtime'),identity,web,env);
    const dataDir=join(home,'runtime');
    const installed=runJSON(manager,['install','--user','--package-dir',packageDir,'--data-dir',dataDir,'--no-start','--yes','--json'],env);
    assert.deepEqual([installed.action,installed.state,installed.version,installed.data_dir],['install','success',identity.version,dataDir]);
    within(home,installed.program_dir);assert.ok(lstatSync(dataDir).isDirectory() && !lstatSync(dataDir).isSymbolicLink());within(home,dataDir);
    for(const name of ['fls-go'+suffix,'fls-goctl'+suffix])assert.equal(sha256(readRegular(join(installed.program_dir,name))),manifest.files[name].sha256,'Installed binary differs from archive');
    await runtimeSmoke(join(installed.program_dir,'fls-go'+suffix),dataDir,identity,web,env);
    const sentinel=join(dataDir,'smoke-sentinel.json');const retained=Buffer.from(JSON.stringify({value:'synthetic data',version:identity.version}));writeFileSync(sentinel,retained,{mode:0o600});
    const candidate=buildSmokeCandidate(root,identity,target);const next=context(candidate.root,candidate.tag,candidate.commit);
    const candidateTarget=next.selected.find(row=>row.id===target.id);const candidatePackage=validatePackage(candidate.root,candidate.archive,next,candidateTarget,go);
    const updateManager=target.goos==='windows'?join(installed.program_dir,'fls-goctl.exe'):manager;
    let updated=runJSON(updateManager,['update','--user','--archive',candidate.archive,'--checksums',candidate.checksums,'--data-dir',dataDir,'--no-start','--yes','--json'],env);
    if(target.goos==='windows') {
      assert.equal(updated.state,'scheduled','Installed Windows manager did not delegate replacement');
      const operation=updated.operation_id;assert.match(operation,/^[a-f0-9]{32}$/);
      const deadline=Date.now()+60000;
      for(;;) {
        const query=spawnSync(manager,['update-status','--operation',operation,'--user','--json'],{env,encoding:'utf8',timeout:10000});
        assert.ok(!query.error,query.error?.message);
        updated=JSON.parse(query.stdout);
        if(query.status===0)break;
        assert.equal(query.status,6,JSON.stringify(updated));
        assert.equal(updated.state,'scheduled',JSON.stringify(updated));
        assert.ok(Date.now()<deadline,'Delegated Windows update did not complete');
        await new Promise(resolve=>setTimeout(resolve,100));
      }
      assert.equal(updated.operation_id,operation,'Status returned a different update operation');
    }
    assert.deepEqual([updated.action,updated.state,updated.version,updated.previous_version,updated.program_dir,updated.data_dir],['update','success',next.version,identity.version,installed.program_dir,dataDir]);
    assert.deepEqual(readFileSync(sentinel),retained,'Update changed retained data');
    for(const name of ['fls-go'+suffix,'fls-goctl'+suffix])assert.equal(sha256(readRegular(join(installed.program_dir,name))),candidatePackage.manifest.files[name].sha256,'Update did not switch the actual binary');
    await runtimeSmoke(join(installed.program_dir,'fls-go'+suffix),dataDir,next,candidatePackage.web,env);
    const removed=runJSON(manager,['uninstall','--user','--data-dir',dataDir,'--yes','--json'],env);
    assert.deepEqual([removed.action,removed.state,removed.data_dir,removed.retained_data],['uninstall','success',dataDir,true]);
    for(const name of ['fls-go'+suffix,'fls-goctl'+suffix])assert.ok(!existsSync(join(installed.program_dir,name)),'Uninstall retained the program');
    assert.deepEqual(readFileSync(sentinel),retained,'Uninstall removed or changed retained data');
    const report={format_version:1,target:target.id,tag:identity.tag,commit:identity.commit,archive_sha256:digest,goos:target.goos,goarch:target.goarch,result:'passed',checks:SMOKE_CHECKS,native_host:host,schema_upgrade:schemaUpgrade,update_fixture:{version:next.version,commit:next.commit,archive_sha256:sha256(readRegular(candidate.archive))}};
    const reports=releaseDirectory(root,options.reports??'dist/smoke-reports',true);mkdirSync(reports,{recursive:true});
    writeExclusive(join(reports,target.id+'.json'),JSON.stringify(report,null,2)+'\n');return report;
  });
}
if(process.argv[1] && resolve(process.argv[1])===join(ROOT,'packaging/smoke-release.mjs')) {
  try {const {values}=parseArgs({options:{tag:{type:'string'},commit:{type:'string'},target:{type:'string'},archive:{type:'string'},reports:{type:'string'}},allowPositionals:false});console.log(JSON.stringify(await smokeRelease(ROOT,values),null,2));}
  catch(error){console.error(error.message);process.exitCode=1;}
}
