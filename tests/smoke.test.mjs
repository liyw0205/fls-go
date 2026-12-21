import assert from 'node:assert/strict';
import { test } from 'node:test';
import fs, { mkdtempSync, rmSync, existsSync, mkdirSync, copyFileSync, writeFileSync, chmodSync, symlinkSync, statSync } from 'node:fs';
import { syncBuiltinESMExports } from 'node:module';
import { spawnSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { ROOT, command, goTool, jsonFile, webSnapshot, assertSchemaUpgrade, schemaCompatibility } from '../packaging/release-common.mjs';
import { assertNative, nativePlatform, runtimeSmoke, runJSON, withSmokeScratch } from '../packaging/smoke-release.mjs';
import { assertNativeHost, collectNativeHost, inspectHostExecutable } from '../packaging/native-host.mjs';
import { nativeHostFixture } from './fixtures/native-host.mjs';
import { schemaUpgradeFixture } from './fixtures/schema-upgrade.mjs';
import { operationSmoke } from '../packaging/operation-smoke.mjs';
import { taskSmoke } from '../packaging/task-smoke.mjs';

test('release scratch cleanup removes read-only directories and preserves the original failure',async()=>{
  let scratch,cache,nested;
  const failure=new Error('synthetic lifecycle assertion failed');
  try {
    await assert.rejects(withSmokeScratch(async root=>{
      scratch=root;cache=join(root,'go/pkg/mod/module@v1');nested=join(cache,'nested');
      mkdirSync(nested,{recursive:true});writeFileSync(join(nested,'source.go'),'synthetic source');
      chmodSync(nested,0o500);chmodSync(cache,0o555);
      throw failure;
    }),error=>error===failure);
    assert.equal(existsSync(scratch),false,'Read-only fixture remained after cleanup');
  } finally {
    if(scratch && existsSync(scratch)) {
      chmodSync(cache,0o700);chmodSync(nested,0o700);rmSync(scratch,{recursive:true,force:true});
    }
  }
});

test('release scratch cleanup returns successful results without touching linked directories',{skip:process.platform==='win32'},async t=>{
  const outside=mkdtempSync(join(tmpdir(),'fls-smoke-link-target-'));t.after(()=>{chmodSync(outside,0o700);rmSync(outside,{recursive:true,force:true});});
  const path=join(outside,'retained');writeFileSync(path,'retained');chmodSync(outside,0o500);
  const mode=statSync(outside).mode;let scratch;
  const result=await withSmokeScratch(async root=>{scratch=root;symlinkSync(outside,join(root,'linked'),'dir');return {result:'passed'};});
  assert.deepEqual(result,{result:'passed'});assert.equal(existsSync(scratch),false);
  assert.equal(statSync(outside).mode,mode);assert.equal(existsSync(path),true);
});

test('release scratch cleanup never hides either error or returns success after cleanup fails',async t=>{
  const remove=rmSync;const cleanup=new Error('synthetic scratch removal failure');const failure=new Error('synthetic lifecycle failure');const roots=[];
  t.mock.method(fs,'rmSync',()=>{throw cleanup;});syncBuiltinESMExports();
  try {
    for(const failed of [true,false]) {
      await assert.rejects(withSmokeScratch(async root=>{roots.push(root);if(failed)throw failure;return 'passed';}),error=>{
        if(!failed)return error===cleanup;
        assert.ok(error instanceof AggregateError);assert.deepEqual(error.errors,[failure,cleanup]);assert.equal(error.cause,failure);
        assert.ok(error.message.includes(failure.message));assert.ok(error.message.includes(cleanup.message));return true;
      });
    }
  } finally {t.mock.restoreAll();syncBuiltinESMExports();for(const root of roots)remove(root,{recursive:true,force:true});}
});

test('lifecycle JSON failures retain bounded diagnostics without echoing unknown stdout',()=>{
  assert.throws(()=>runJSON(process.execPath,['-e',`process.stdout.write(JSON.stringify({error:'synthetic archive validation failed'}));process.exit(3)`],process.env),/synthetic archive validation failed/);
  assert.throws(()=>runJSON(process.execPath,['-e',`process.stdout.write('unrecognized response body');process.exit(3)`],process.env),error=>error.message.includes('exited 3') && !error.message.includes('unrecognized response body'));
  assert.throws(()=>runJSON(process.execPath,['-e',`process.stdout.write(JSON.stringify({error:{private:'unexpected object'}}));process.exit(3)`],process.env),error=>error.message.includes('exited 3') && !error.message.includes('unexpected object'));
});

test('released schema upgrade evidence requires the pinned baseline and preserved data',()=>{
  for(const id of ['linux_amd64','linux_arm64','windows_amd64']) {
    const target={id};const report=schemaUpgradeFixture(target);
    assertSchemaUpgrade(report,target,schemaCompatibility());
    for(const mutate of [r=>r.from_tag='v0.1.0-dev.3',r=>r.from_commit='0'.repeat(40),r=>r.archive_sha256='0'.repeat(64),r=>r.from_schema=0,r=>r.to_schema++,r=>r.settings_preserved=false,r=>delete r.key_preserved,r=>delete r.checkpoint,r=>r.checkpoint.id='../invalid',r=>r.checkpoint.database_sha256='invalid',r=>r.checkpoint.from_schema++,r=>r.checkpoint.verified=false,r=>r.checkpoint.recovered=false,r=>r.checkpoint.original_preserved=false]) {
      const bad=structuredClone(report);mutate(bad);assert.throws(()=>assertSchemaUpgrade(bad,target,schemaCompatibility()));
    }
    assert.throws(()=>assertSchemaUpgrade(null,target,schemaCompatibility()));
    const missing=structuredClone(report);delete missing.account_credentials_migrated;
    assert.throws(()=>assertSchemaUpgrade(missing,target,schemaCompatibility()),/account migration evidence/);
  }
});

test('Android relabeled as Linux is not a native release runner',{skip:process.platform!=='android'},()=>{
  const original=process.platform;
  try {
    Object.defineProperty(process,'platform',{value:'linux'});
    assert.throws(()=>assertNative({goos:'linux',goarch:process.arch==='x64'?'amd64':process.arch,native_smoke:true}),/Android|Bionic|kernel|evidence/);
  } finally {Object.defineProperty(process,'platform',{value:original});}
});

test('cross compilation and disabled native smoke cannot be passed as host verification',()=>{
  const platform=nativePlatform();const [goos,goarch]=platform.split('_');
  if(['linux','windows'].includes(goos)) {
    const target={goos,goarch,native_smoke:true};const host=collectNativeHost();
    // Node inside proot reports linux/arm64, but the independent kernel/tracer
    // observations must still reject it. A platform label alone is not evidence.
    let native=true;try {assertNativeHost(target,host);}catch {native=false;}
    if(native)assertNative(target);
    else assert.throws(()=>assertNative(target),/Android|Bionic|kernel|Traced|evidence|CPU|loader/i);
  }
  else assert.throws(()=>assertNative({goos,goarch,native_smoke:true}),/Unsupported native smoke/);
  assert.throws(()=>assertNative({goos,goarch,native_smoke:false}),/no native smoke/);
  assert.throws(()=>assertNative({goos:goos==='linux'?'windows':'linux',goarch,native_smoke:true}),/actual target host/);
  assert.throws(()=>assertNative({goos,goarch:goarch==='arm64'?'amd64':'arm64',native_smoke:true}),/actual target host/);
});

test('native host gate checks kernel, executable and CPU rather than platform labels',()=>{
  for(const goos of ['linux','windows'])for(const goarch of ['amd64','arm64']) {
    const target={goos,goarch};const host=nativeHostFixture(goos,goarch);
    assert.equal(assertNativeHost(target,host),host);
    for(const mutate of [h=>h.format_version=2,h=>h.platform='android',h=>h.arch='ia32',h=>h.os_type='Darwin',h=>h.os_release='',h=>h.os_release='6.6.118-android15',h=>h.os_machine='unknown',h=>h.os_machine=goarch==='amd64'?'aarch64':'x86_64',h=>delete h.executable,h=>h.executable.format=goos==='linux'?'pe':'elf',h=>h.executable.arch=goarch==='amd64'?'arm64':'amd64']) {
      const bad=structuredClone(host);mutate(bad);assert.throws(()=>assertNativeHost(target,bad));
    }
    assert.throws(()=>assertNativeHost(target,null),/Missing native host evidence/);
    const mutations=goos==='linux'?[h=>delete h.kernel,h=>h.kernel.type={error:'EACCES'},h=>h.kernel.release='different',h=>h.kernel.tracer_pid=42,h=>h.kernel.tracer_pid='0',h=>h.kernel.tracer_pid={error:'ENOENT'},h=>h.executable.interpreter='/system/bin/linker64',h=>h.executable.interpreter='/lib64/bionic-loader',h=>h.executable.interpreter=null]:[h=>delete h.windows,h=>h.windows={error:'ENOENT'},h=>h.windows.caption='Wine',h=>h.windows.version='10.0.1',h=>h.windows.cpu_arch=[],h=>h.windows.cpu_arch=[goarch==='amd64'?12:9]];
    for(const mutate of mutations){const bad=structuredClone(host);mutate(bad);assert.throws(()=>assertNativeHost(target,bad));}
  }
});

test('Node ELF/PE observations are bounded and malformed headers fail closed',t=>{
  const directory=mkdtempSync(join(tmpdir(),'fls-node-header-test-'));t.after(()=>rmSync(directory,{recursive:true,force:true}));
  const path=join(directory,'node-header');
  const elf=()=>{const data=Buffer.alloc(512);Buffer.from([0x7f,0x45,0x4c,0x46,2,1]).copy(data);data.writeUInt16LE(183,18);data.writeBigUInt64LE(64n,32);data.writeUInt16LE(56,54);data.writeUInt16LE(1,56);data.writeUInt32LE(3,64);data.writeBigUInt64LE(256n,72);const loader=Buffer.from('/lib/ld-linux-aarch64.so.1\0');data.writeBigUInt64LE(BigInt(loader.length),96);loader.copy(data,256);return data;};
  writeFileSync(path,elf());assert.deepEqual(inspectHostExecutable(path),{format:'elf',arch:'arm64',interpreter:'/lib/ld-linux-aarch64.so.1'});
  for(const mutate of [d=>d[4]=1,d=>d[5]=2,d=>d.writeUInt16LE(3,18),d=>d.writeBigUInt64LE(2n**63n,32),d=>d.writeUInt16LE(0,56),d=>d.writeUInt16LE(129,56),d=>d.writeUInt16LE(55,54),d=>d.writeBigUInt64LE(2n**63n,72),d=>d.writeBigUInt64LE(5000n,96),d=>d.writeBigUInt64LE(0n,96),d=>d[281]=1,d=>d[257]=0]) {
    const bad=elf();mutate(bad);writeFileSync(path,bad);assert.throws(()=>inspectHostExecutable(path));
  }
  const duplicate=elf();duplicate.writeUInt16LE(2,56);duplicate.copy(duplicate,120,64,120);writeFileSync(path,duplicate);assert.throws(()=>inspectHostExecutable(path),/Duplicate/);
  const pe=Buffer.alloc(256);pe.write('MZ');pe.writeUInt32LE(128,60);Buffer.from([0x50,0x45,0,0]).copy(pe,128);
  for(const [value,arch] of [[0x8664,'amd64'],[0xaa64,'arm64']]) {pe.writeUInt16LE(value,132);writeFileSync(path,pe);assert.deepEqual(inspectHostExecutable(path),{format:'pe',arch});}
  for(const bad of [Buffer.alloc(0),Buffer.from('MZ'),Buffer.from('invalid'),Buffer.from(pe)]) {
    if(bad.length===pe.length)bad.writeUInt32LE(0xffffffff,60);
    writeFileSync(path,bad);assert.throws(()=>inspectHostExecutable(path));
  }
  pe.writeUInt16LE(0x14c,132);writeFileSync(path,pe);assert.throws(()=>inspectHostExecutable(path),/Unknown Node PE/);
  assert.throws(()=>inspectHostExecutable(join(directory,'missing')),/ENOENT/);
  const observations=collectNativeHost();assert.deepEqual(observations.executable,inspectHostExecutable(process.execPath));
  assert.ok(['elf','pe'].includes(observations.executable.format));
});

test('real native health, embedded bytes and cleanup after a failed check', {skip:process.env.FLS_NATIVE_SMOKE_TESTS!=='1',timeout:120000},async t=>{
  const scratch=mkdtempSync(join(tmpdir(),'fls-native-smoke-test-'));t.after(()=>rmSync(scratch,{recursive:true,force:true}));
  const toolchains=jsonFile(join(ROOT,'packaging/toolchains.json'));const go=goTool(ROOT,toolchains.go);
  const suffix=process.platform==='win32'?'.exe':'';const binary=join(scratch,'fls-go'+suffix);const manager=join(scratch,'fls-goctl'+suffix);
  for(const [path,entry] of [[binary,'./cmd/fls-go'],[manager,'./cmd/fls-goctl']])command(go,['build','-trimpath','-o',path,entry]);
  const version=runJSON(binary,['version','--json']);const metadata=jsonFile(join(ROOT,'web/dist/build.json'));
  const web=webSnapshot(ROOT,join(ROOT,'web/dist'),{version:metadata.version,commit:metadata.commit,toolchains});
  const identity={version:version.version,commit:version.commit,build_time:version.build_time};
  const dataDir=join(scratch,'runtime');
  const first=await runtimeSmoke(binary,dataDir,identity,web,process.env);assert.equal(first.version.platform,nativePlatform());
  await operationSmoke(binary,join(scratch,'operation-runtime'),identity,web);
  const home=join(scratch,'isolated-task-home');mkdirSync(home);
  const runtimeEnv={...process.env,HOME:home,USERPROFILE:home,LOCALAPPDATA:join(home,'AppData/Local'),GOPATH:join(home,'go'),GOMODCACHE:join(home,'go/pkg/mod'),GOCACHE:join(home,'go-build'),GOPROXY:'off',GOSUMDB:'off'};
  await taskSmoke(binary,join(scratch,'task-runtime'),identity,web,runtimeEnv);
  assert.equal(existsSync(runtimeEnv.GOMODCACHE),false,'Fixture build used the isolated runtime module cache');
  assert.equal(existsSync(runtimeEnv.GOCACHE),false,'Fixture build used the isolated runtime build cache');
  assert.ok(web.files.some(file=>file.path==='index.html'));
  const badWeb={...web,files:web.files.map(file=>file.path==='index.html'?{...file,sha256:'0'.repeat(64)}:file)};
  await assert.rejects(runtimeSmoke(binary,dataDir,identity,badWeb),/Served Web content mismatch/);
  const second=await runtimeSmoke(binary,dataDir,identity,web);assert.notEqual(second.instance_id,first.instance_id);
  const notCreated=join(scratch,'install-runtime');
  const rejected=spawnSync(manager,['install','--user','--data-dir',notCreated,'--json'],{encoding:'utf8',timeout:3000});
  assert.equal(rejected.status,2);assert.equal(JSON.parse(rejected.stdout).state,'failed');
  assert.ok(!existsSync(notCreated),'Invalid installer input changed the data root');
  assert.throws(()=>runJSON(manager,['install','--repo','fixture/fls-go','--json']),/exited 4/);
  const installation=join(scratch,'managed');const current=join(installation,'current');mkdirSync(current,{recursive:true});
  const boundBinary=join(current,'fls-go'+suffix);copyFileSync(binary,boundBinary);
  const boundData=join(scratch,'bound-runtime');writeFileSync(join(current,'.fls-go-runtime.json'),JSON.stringify({instance_id:'a'.repeat(32),installation_root:installation,data_dir:boundData}),{mode:0o600});
  await runtimeSmoke(boundBinary,boundData,identity,web);
  const wrong=spawnSync(boundBinary,['serve','--data-dir',join(scratch,'other-runtime')],{encoding:'utf8',timeout:3000});
  assert.equal(wrong.status,2);assert.match(wrong.stderr,/bound data-dir/);assert.ok(!existsSync(join(scratch,'other-runtime')));
  writeFileSync(join(installation,'journal.json'),'pending transaction',{mode:0o600});
  const pending=spawnSync(boundBinary,['serve','--listen','127.0.0.1:0'],{encoding:'utf8',timeout:3000});assert.equal(pending.status,6);
  rmSync(join(installation,'journal.json'));await runtimeSmoke(boundBinary,boundData,identity,web);
});
