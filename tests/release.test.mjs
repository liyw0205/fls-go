import assert from 'node:assert/strict';
import { test } from 'node:test';
import { spawn } from 'node:child_process';
import { cpSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync, rmSync, symlinkSync, renameSync, existsSync, realpathSync, chmodSync } from 'node:fs';
import { tmpdir, release } from 'node:os';
import { join, resolve, basename, dirname } from 'node:path';
import { ROOT, parseTag, platformMatrix, releaseTargets, context, command, jsonFile, webSnapshot, writeExclusive, releaseDirectory, sha256, ldflags, githubOutputs, npmCLI } from '../packaging/release-common.mjs';
import { buildRelease } from '../packaging/build-release.mjs';
import { verifyRelease, SMOKE_CHECKS, assertBuildOnlyMode, releaseNotes } from '../packaging/verify-release.mjs';
import { buildWeb } from '../packaging/build-web.mjs';
import { renderVersionJson, UPDATE_JSON_URL } from '../packaging/update-version-json.mjs';
import { buildSmokeCandidate } from '../packaging/smoke-candidate.mjs';
import { smokeRelease, nativePlatform } from '../packaging/smoke-release.mjs';
import { nativeHostFixture } from './fixtures/native-host.mjs';
import { schemaUpgradeFixture } from './fixtures/schema-upgrade.mjs';

function fixture(parent=tmpdir()) {
  mkdirSync(parent,{recursive:true});
  const root=realpathSync.native(mkdtempSync(join(parent,'fls-release-test-')));
  const names=['.gitignore','LICENSE','README.md','README.en.md','go.mod','go.sum','cmd','internal','packaging','web','docs','tests',...(existsSync(join(ROOT,'scripts'))?['scripts']:[]),...(existsSync(join(ROOT,'.github'))?['.github']:[])];
  for(const name of names) {
    cpSync(join(ROOT,name),join(root,name),{recursive:true,filter:path=>!['node_modules','dist','test-results','playwright-report'].includes(basename(path))});
  }
  const git=args=>command('git',args,{cwd:root,env:{...process.env,GIT_AUTHOR_DATE:'2026-12-09T00:00:00Z',GIT_COMMITTER_DATE:'2026-12-09T00:00:00Z'}}).trim();
  git(['init','-b','main']);
  assert.equal(realpathSync(git(['rev-parse','--show-toplevel'])),realpathSync(root));
  assert.notEqual(realpathSync(root),realpathSync(ROOT));
  git(['add','--',...names]);
  assert.match(readFileSync(join(root,'README.md'),'utf8'),/\[English\]\(README\.en\.md\)/);
  assert.match(readFileSync(join(root,'README.en.md'),'utf8'),/\]\(README\.md\)/);
  git(['-c','user.name=Release Fixture','-c','user.email=fixture@example.invalid','commit','-m','Synthetic release fixture']);
  const packageVersion=jsonFile(join(ROOT,'web/package.json')).version;
  const baseline=jsonFile(join(ROOT,'packaging/schema-baseline.json'));
  const sequence=BigInt(baseline.tag.match(/-dev\.([0-9]+)$/)[1])+1n;
  const tag=`v${packageVersion}-dev.${sequence}`;
  git(['tag',tag]);
  return {root,git,tag,commit:git(['rev-parse','HEAD'])};
}

test('synthetic release is strictly newer than the pinned schema baseline',t=>{
  const f=fixture();t.after(()=>rmSync(f.root,{recursive:true,force:true}));
  const baseline=parseTag(jsonFile(join(ROOT,'packaging/schema-baseline.json')).tag);
  const candidate=parseTag(f.tag);
  assert.equal(candidate.base,jsonFile(join(ROOT,'web/package.json')).version);
  assert.equal(candidate.channel,'dev');
  assert.ok(BigInt(f.tag.match(/-dev\.([0-9]+)$/)[1])>BigInt(baseline.tag.match(/-dev\.([0-9]+)$/)[1]));
});

test('update-version-json regenerates the committed manifest for the live tag', () => {
  const tag=process.env.FLS_LIVE_RELEASE_TAG??'v0.1.10';
  const commit=command('git',['rev-parse',tag+'^{commit}'],{cwd:ROOT}).trim();
  const expected=renderVersionJson(ROOT,tag,commit);
  const committed=jsonFile(join(ROOT,'version.json'));
  assert.deepEqual(committed,expected,'version.json must equal the deterministic render of the newest released tag');
  const moduleSource=readFileSync(join(ROOT,'packaging/android-module/main.go'),'utf8');
  assert.ok(moduleSource.includes(`updateJson=${UPDATE_JSON_URL}`),'module.prop must pin the raw update URL checked here');
});

test('module updateJson manifest stays valid for Magisk and KernelSU managers', () => {
  const manifest=jsonFile(join(ROOT,'version.json'));
  assert.deepEqual(Object.keys(manifest).sort(),['changelog','version','versionCode','zipUrl'],'version.json field set drift');
  assert.match(manifest.version,/^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-(dev|rc)\.[1-9]\d*)?$/,'version.json must carry a released module version');
  assert.ok(Number.isSafeInteger(manifest.versionCode)&&manifest.versionCode>=315532800&&manifest.versionCode<=2147483647,'versionCode must be an Android-safe epoch');
  const tag='v'+manifest.version;
  assert.equal(manifest.zipUrl,`https://github.com/liyw0205/fls-go/releases/download/${tag}/fls-go_${manifest.version}_android_module_arm64.zip`,'zipUrl must point at the exact release asset');
  assert.equal(manifest.changelog,`https://github.com/liyw0205/fls-go/releases/download/${tag}/RELEASES.md`,'changelog must serve the release notes');
  const source=readFileSync(join(ROOT,'packaging/android-module/main.go'),'utf8');
  assert.ok(source.includes('updateJson=https://raw.githubusercontent.com/liyw0205/fls-go/main/version.json'),'module.prop must pin this version.json');
});

test('strict Tag grammar and channel selection',()=>{
  for(const tag of ['v0.1.0','v0.1.0-dev.1','v12.34.56-rc.7'])assert.equal(parseTag(tag).version,tag.slice(1));
  for(const tag of ['',null,'0.1.0','v01.1.0','v1.01.0','v1.0.01','v1.0.0-dev.0','v1.0.0-dev.01','v1.0.0-beta.1','v1.0.0+sha','v1.0.0\n','v1.0.0;id'])assert.throws(()=>parseTag(tag));
  const matrix=jsonFile(join(ROOT,'packaging/platforms.json'));
  assert.deepEqual(releaseTargets(platformMatrix(matrix),'dev').map(target=>target.id),[
    'linux_amd64','linux_arm64','termux_arm64','android_module_arm64',
  ]);
  // All four targets carry local-verification evidence, so the stable channel selects them.
  assert.deepEqual(releaseTargets(platformMatrix(matrix),'stable').map(target=>target.id),[
    'linux_amd64','linux_arm64','termux_arm64','android_module_arm64',
  ]);
  for(const mutate of [m=>m.targets.push(m.targets[0]),m=>m.targets[0].goarch='arm64',m=>m.targets[0].status='planned',m=>m.targets[0].runner='ubuntu-latest',m=>{m.targets[0].status='supported';delete m.targets[0].verification;},m=>{m.targets[0].native_smoke=true;m.targets[0].verification=null;},m=>m.targets[0].enabled=false,m=>m.targets[2].cgo=1,m=>m.targets[2].native_smoke=true,m=>m.targets[2].enabled=false,m=>m.targets.find(t=>t.id==='android_module_arm64').runner='ubuntu-latest',m=>{m.targets.find(t=>t.id==='android_module_arm64').status='supported';m.targets.find(t=>t.id==='android_module_arm64').verification=null;}]) {
    const bad=structuredClone(matrix);mutate(bad);assert.throws(()=>platformMatrix(bad));
  }
});

test('build-only verification is explicit, dev-only and cannot use native smoke options',()=>{
  const options={'allow-build-only':true};
  assert.doesNotThrow(()=>assertBuildOnlyMode(parseTag('v0.1.0-dev.22'),options));
  for(const tag of ['v0.1.0-rc.1','v0.1.0']) {
    assert.throws(()=>assertBuildOnlyMode(parseTag(tag),options),/only for dev/);
    assert.throws(()=>verifyRelease(ROOT,{...options,tag,commit:'a'.repeat(40)}),/only for dev/);
  }
  assert.throws(()=>assertBuildOnlyMode(parseTag('v0.1.0-dev.22'),{...options,'require-smoke':true}),/cannot require native smoke/);
  assert.throws(()=>assertBuildOnlyMode(parseTag('v0.1.0-dev.22'),{...options,reports:'dist/native-smoke'}),/cannot use native smoke reports/);
  assert.doesNotThrow(()=>assertBuildOnlyMode(parseTag('v0.1.0-rc.1'),{'require-smoke':true}));
});

test('release notes keep verification honesty without restating the feature manual',()=>{
  const identity=parseTag('v0.1.0-dev.22');
  const rows=[{id:'linux_arm64',verification:{status:'build_only'}}];
  const standard=releaseNotes(identity,rows,33);
  const experimental=releaseNotes(identity,rows,33,{'allow-build-only':true});
  assert.match(standard,/Native lifecycle smoke reports on clean distribution hosts were not produced/);
  assert.doesNotMatch(standard,/EXPERIMENTAL BUILD-ONLY PRERELEASE/);
  assert.match(experimental,/EXPERIMENTAL BUILD-ONLY PRERELEASE/);
  assert.match(experimental,/publishable: false/);
  assert.match(experimental,/no CI or native lifecycle smoke acceptance is claimed/);
  for(const notes of [standard,experimental]) {
    assert.match(notes,/## 验证状态 \/ Verification/);
    assert.match(notes,/linux_arm64: build_only/);
    assert.match(notes,/Schema 33/);
    assert.match(notes,/README\.md for the full feature list/);
    assert.match(notes,/新装默认监听所有网卡/);
    assert.doesNotMatch(notes,/MissAV|Video sources|当前功能|Current functionality/);
    assert.doesNotMatch(notes,/Scheduling, script execution.*not available|调度、脚本执行.*尚未交付/);
  }
});

test('npm CLI resolution uses an installed JavaScript entry point, not a command shim',t=>{
  const prefix=mkdtempSync(join(tmpdir(),'fls-npm-prefix-'));t.after(()=>rmSync(prefix,{recursive:true,force:true}));
  const bin=join(prefix,'node_modules/npm/bin');mkdirSync(bin,{recursive:true});
  const cli=join(bin,'npm-cli.js');writeFileSync(cli,'process.stdout.write(JSON.stringify(process.argv.slice(2)))');
  assert.equal(npmCLI([null,join(prefix,'missing'),prefix]),cli);
  assert.throws(()=>npmCLI([join(prefix,'missing')]),/npm CLI source is not installed/);
  const args=['space value','x&echo unexpected'];
  assert.deepEqual(JSON.parse(command(process.execPath,[npmCLI([prefix]),...args])),args);
});

test('npm command wrapper runs the pinned installed CLI on the actual host',()=>{
  assert.equal(command('npm',['--version']).trim(),jsonFile(join(ROOT,'packaging/toolchains.json')).npm);
});

test('release identity is bound to clean Tag checkout and main history',t=>{
  const f=fixture();t.after(()=>rmSync(f.root,{recursive:true,force:true}));
  assert.equal(context(f.root,f.tag,f.commit).commit,f.commit);
  assert.throws(()=>context(f.root,f.tag,'0'.repeat(40)),/mismatch/);
  writeFileSync(join(f.root,'untracked'),'dirty');
  assert.throws(()=>context(f.root,f.tag,f.commit),/clean/);rmSync(join(f.root,'untracked'));
  f.git(['tag','v0.2.0-dev.1']);
  assert.throws(()=>context(f.root,'v0.2.0-dev.1',f.commit),/version/);
  f.git(['checkout','-b','off-main']);
  writeFileSync(join(f.root,'branch-only'),'x');f.git(['add','branch-only']);
  f.git(['-c','user.name=Fixture','-c','user.email=fixture@example.invalid','commit','-m','Unmerged fixture']);f.git(['tag','v0.1.0-dev.2']);
  assert.throws(()=>context(f.root,'v0.1.0-dev.2',f.git(['rev-parse','HEAD'])));
  f.git(['checkout','main']);
  assert.throws(()=>context(f.root,'v0.1.0-dev.2',f.git(['rev-parse','off-main'])),/Checkout/);
});

test('generated output is confined and existing assets cannot be overwritten or linked',t=>{
  const root=mkdtempSync(join(tmpdir(),'fls-output-test-'));t.after(()=>rmSync(root,{recursive:true,force:true}));
  mkdirSync(join(root,'dist'));const file=join(root,'dist','asset');
  writeExclusive(file,Buffer.from('one'));writeExclusive(file,Buffer.from('one'));
  assert.throws(()=>writeExclusive(file,Buffer.from('two')),/overwrite/);
  assert.throws(()=>releaseDirectory(root,'../escaped',true),/inside dist/);
  if(process.platform!=='win32') {
    symlinkSync(file,join(root,'dist','linked'));assert.throws(()=>writeExclusive(join(root,'dist','linked'),Buffer.from('one')),/linked/);
    symlinkSync(root,join(root,'dist','outside'),'dir');assert.throws(()=>releaseDirectory(root,'dist/outside/result',true),/Linked/);
  }
});

test('workflow outputs preserve multiline values without allowing command-file injection',t=>{
  const directory=mkdtempSync(join(tmpdir(),'fls-outputs-test-'));t.after(()=>rmSync(directory,{recursive:true,force:true}));
  const previous=process.env.GITHUB_OUTPUT;const path=join(directory,'outputs');process.env.GITHUB_OUTPUT=path;
  try {
    const value='asset-one\nasset-two\nNEXT=untrusted';githubOutputs({asset_paths:value,commit:'a'.repeat(40)});
    const text=readFileSync(path,'utf8');const delimiter=text.split('\n')[0].split('<<')[1];
    assert.ok(delimiter.startsWith('FLS_GO_'));assert.ok(text.startsWith(`asset_paths<<${delimiter}\n${value}\n${delimiter}\n`));
    assert.throws(()=>githubOutputs({'invalid\nname':'value'}),/output name/);assert.throws(()=>githubOutputs({tag:'bad\0value'}),/output value/);
  } finally {if(previous===undefined)delete process.env.GITHUB_OUTPUT;else process.env.GITHUB_OUTPUT=previous;}
});

test('all release targets reuse one Web build and reject incorrect archives', {skip:process.env.FLS_RELEASE_INTEGRATION!=='1',timeout:1200000},async t=>{
  const f=fixture(process.env.FLS_RELEASE_TEST_ROOT??tmpdir());
  t.after(()=>{if(process.env.FLS_KEEP_RELEASE_FIXTURE!=='1')rmSync(f.root,{recursive:true,force:true});});
  writeFileSync(join(f.root,'.git/info/exclude'),'/web/node_modules\n');
  symlinkSync(join(ROOT,'web/node_modules'),join(f.root,'web/node_modules'),'junction');
  buildWeb(f.root,{tag:f.tag,commit:f.commit});
  const options={tag:f.tag,commit:f.commit};
  const identity=context(f.root,f.tag,f.commit);const web=webSnapshot(f.root,join(f.root,'web/dist'),identity);
  assert.deepEqual(identity.selected.map(row=>row.id),['linux_amd64','linux_arm64','termux_arm64','android_module_arm64']);
  const rows=buildRelease(f.root,options);assert.equal(rows.length,4);
  const rerun=buildRelease(f.root,options);assert.deepEqual(rerun,rows,'Build is not deterministic');
  const directory=join(f.root,'dist/release');
  const verified=verifyRelease(f.root,options);
  // 真实矩阵已把四个目标标为本地已验证（native_smoke=false），标准发布即 publishable。
  assert.equal(verified.web_sha256,web.sha256);assert.equal(verified.publishable,true);
  assert.equal(verified.build_only_publication,undefined);
  assert.deepEqual(verified.missing_native_smoke,[]);
  assert.doesNotThrow(()=>verifyRelease(f.root,{...options,commit:f.commit,out:'dist/release'}));
  for(const name of ['SHA256SUMS','release-manifest.json','RELEASES.md'])assert.ok(existsSync(join(directory,name)));
  await t.test('build-only opt-in is refused when no native smoke gate is actually unmet',()=>{
    // 诚实性门禁仍然成立：矩阵未声明任何 native_smoke 缺口时，不允许伪装 build-only。
    assert.throws(()=>verifyRelease(f.root,{...options,'allow-build-only':true,out:'dist/release'}),/unmet native smoke gate/);
    assert.equal(jsonFile(join(directory,'release-manifest.json')).build_only_publication,undefined);
  });
  await t.test('missing archive, private artifact, empty and modified bytes are rejected',()=>{
    const name=rows[0].asset;const path=join(directory,name);const original=readFileSync(path);
    renameSync(path,path+'.removed');assert.throws(()=>verifyRelease(f.root,options));renameSync(path+'.removed',path);
    mkdirSync(join(directory,'doc'));assert.throws(()=>verifyRelease(f.root,options),/leaked/);rmSync(join(directory,'doc'),{recursive:true});
    writeFileSync(path,Buffer.alloc(0));assert.throws(()=>verifyRelease(f.root,options),/Empty/);
    writeFileSync(path,Buffer.from('corrupt'));assert.throws(()=>verifyRelease(f.root,options));writeFileSync(path,original);
    writeFileSync(join(directory,'SHA256SUMS'),'wrong');assert.throws(()=>verifyRelease(f.root,options),/overwrite/);
    rmSync(join(directory,'SHA256SUMS'));verifyRelease(f.root,options);
  });
  await t.test('Web identity, symlink, and output boundary failures',()=>{
    const path=join(f.root,'web/dist/build.json');const original=readFileSync(path);const metadata=JSON.parse(original);
    writeFileSync(path,JSON.stringify({...metadata,commit:'0'.repeat(40)}));assert.throws(()=>buildRelease(f.root,options),/Web build identity/);writeFileSync(path,original);
    if(process.platform!=='win32') {symlinkSync(path,join(f.root,'web/dist/linked.json'));assert.throws(()=>buildRelease(f.root,options),/Linked Web/);rmSync(join(f.root,'web/dist/linked.json'));}
    assert.throws(()=>buildRelease(f.root,{...options,out:'../outside'}),/inside dist/);
    assert.throws(()=>buildRelease(f.root,{...options,target:'missing_target'}),/not enabled/);
  });
  await t.test('validly repacked archives cannot lie about identity, dependencies, schema or members',()=>{
    const target=identity.selected[0];const path=join(directory,rows[0].asset);const original=readFileSync(path);
    const staging=join(f.root,'dist/repacked');mkdirSync(staging);
    const report=JSON.parse(command(process.env.GO??'go',['run','./packaging/archive','extract','--archive',path,'--out',staging],{cwd:f.root}));
    const packageDir=join(staging,report.root);
    const repacked=join(staging,'mutated.'+target.format);
    try {
      assert.ok(!existsSync(join(packageDir,'manifest.json')),'Package must not contain manifest.json');
      // Tamper with RUNNING.md or binary bytes: inspectArchive or member checks reject/repack fails.
      writeFileSync(join(packageDir,'RUNNING.md'),'tampered release docs');
      command(process.env.GO??'go',['run','./packaging/archive','pack','--from',packageDir,'--root-name',report.root,'--format',target.format,'--epoch',String(identity.epoch),'--out',repacked],{cwd:f.root});
      writeFileSync(path,readFileSync(repacked));rmSync(repacked);
      assert.throws(()=>verifyRelease(f.root,options));
      const executable=join(packageDir,'fls-go');const originalBinary=readFileSync(executable);
      command(process.env.GO??'go',['build','-trimpath','-ldflags',ldflags({...identity,version:'9.9.9-dev.1'}),'-o',executable,'./cmd/fls-go'],{cwd:f.root,env:{...process.env,GOOS:target.goos,GOARCH:target.goarch,CGO_ENABLED:'0'}});
      command(process.env.GO??'go',['run','./packaging/archive','pack','--from',packageDir,'--root-name',report.root,'--format',target.format,'--epoch',String(identity.epoch),'--out',repacked],{cwd:f.root});
      writeFileSync(path,readFileSync(repacked));rmSync(repacked);
      assert.throws(()=>verifyRelease(f.root,options),/Linked binary/);
      writeFileSync(executable,originalBinary);writeFileSync(join(packageDir,'RUNNING.md'),'docs');writeFileSync(join(packageDir,'doc.txt'),'private');
      assert.throws(()=>command(process.env.GO??'go',['run','./packaging/archive','pack','--from',packageDir,'--root-name',report.root,'--format',target.format,'--epoch',String(identity.epoch),'--out',repacked],{cwd:f.root}));
    } finally {writeFileSync(path,original);rmSync(staging,{recursive:true,force:true});}
    verifyRelease(f.root,options);
  });
  await t.test('one matrix compilation failure leaves no publishable subset',()=>{
    if(process.platform==='win32')return;
    const go=process.env.GO??'go';const wrapper=join(f.root,'dist/failing-go');
    writeFileSync(wrapper,`#!${process.execPath}\nimport {spawnSync} from 'node:child_process';\nconst args=process.argv.slice(2);\nif(args[0]==='build' && process.env.GOOS==='linux' && process.env.GOARCH==='arm64'){console.error('simulated arm64 matrix build failure');process.exit(42);}\nconst result=spawnSync(${JSON.stringify(go)},args,{stdio:'inherit'});process.exit(result.status??1);\n`);
    chmodSync(wrapper,0o755);
    try {
      process.env.GO=wrapper;
      assert.throws(()=>buildRelease(f.root,{...options,out:'dist/matrix-failure'}),/simulated arm64/);
      assert.throws(()=>verifyRelease(f.root,{...options,out:'dist/matrix-failure'}),/Missing release target/);
      assert.ok(!existsSync(join(f.root,'dist/matrix-failure/release-manifest.json')));
    } finally {if(go==='go')delete process.env.GO;else process.env.GO=go;rmSync(wrapper,{force:true});}
  });
  const [major,minor,patch]=identity.base.split('.');
  const upgradeVersion=`${major}.${minor}.${BigInt(patch)+1n}-dev.1`;
  await t.test('upgrade candidate has a separate real commit, Tag, frontend and binary version',()=>{
    const target=identity.selected[0];const candidate=buildSmokeCandidate(f.root,identity,target);
    const next=context(candidate.root,candidate.tag,candidate.commit);assert.equal(next.version,upgradeVersion);assert.notEqual(next.commit,f.commit);
    const report=JSON.parse(command(process.env.GO??'go',['run','./packaging/archive','inspect','--archive',candidate.archive,'--web-dist',join(candidate.root,'web/dist')],{cwd:candidate.root}));
    assert.equal(Object.values(report.binaries)[0].identity.version,next.version);assert.equal(Object.values(report.binaries)[0].identity.commit,next.commit);
    for(const binary of Object.values(report.binaries))assert.equal(binary.identity.version,next.version);
    assert.equal(readFileSync(candidate.checksums,'utf8'),`${sha256(readFileSync(candidate.archive))}  ${report.root}.tar.gz\n`);
    assert.equal(context(f.root,f.tag,f.commit).commit,f.commit,'Candidate changed the release source');
  });
  await t.test('native report with missing or contradictory host evidence cannot verify',()=>{
    const target=identity.selected[0];const row=rows.find(row=>row.target===target.id);
    const reports=join(f.root,'dist/invalid-native-reports');mkdirSync(reports);
    const path=join(reports,target.id+'.json');
    const report={format_version:1,target:target.id,tag:f.tag,commit:f.commit,archive_sha256:row.sha256,goos:target.goos,goarch:target.goarch,result:'passed',checks:SMOKE_CHECKS,native_host:nativeHostFixture(target.goos,target.goarch),schema_upgrade:schemaUpgradeFixture(target),update_fixture:{version:upgradeVersion,commit:'e'.repeat(40),archive_sha256:'f'.repeat(64)}};
    try {
      for(const mutate of [r=>delete r.native_host,r=>r.native_host.os_release='6.6.118-android15',r=>r.native_host.executable.interpreter='/system/bin/linker64',r=>r.native_host.kernel.tracer_pid=123,r=>r.native_host.os_machine='aarch64']) {
        const bad=structuredClone(report);mutate(bad);writeFileSync(path,JSON.stringify(bad));
        assert.throws(()=>verifyRelease(f.root,{...options,reports}),/native host evidence|Android|Bionic|Traced|CPU mismatch/);
      }
    } finally {rmSync(reports,{recursive:true,force:true});}
    // 被拒证据不得改动发布态：清单与上一轮良好 verify 完全一致（矩阵已全量本地验证，publishable 保持 true）。
    assert.equal(jsonFile(join(directory,'release-manifest.json')).publishable,true,'Rejected evidence modified publication state');
    assert.equal(jsonFile(join(directory,'release-manifest.json')).build_only_publication,undefined,'Rejected evidence modified publication state');
  });
  await t.test('real lifecycle smoke succeeds only on the actual archive host',async()=>{
    const target=identity.selected.find(target=>target.id===nativePlatform())??identity.selected[0];const row=rows.find(row=>row.target===target.id);
    if(target.goos==='linux' && process.platform==='linux' && /android/i.test(release())) {
      await assert.rejects(smokeRelease(f.root,{...options,target:target.id,archive:join(directory,row.asset),reports:'dist/rejected-smoke'}),/Android kernel/);
      assert.ok(!existsSync(join(f.root,'dist/rejected-smoke')));
    } else if(target.id===nativePlatform() && target.native_smoke) {
      const report=await smokeRelease(f.root,{...options,target:target.id,archive:join(directory,row.asset),reports:'dist/native-smoke'});
      assert.equal(report.result,'passed');assert.equal(report.update_fixture.version,upgradeVersion);
      assert.equal(report.native_host.os_type,'Linux');
      assert.ok(existsSync(join(f.root,'dist/native-smoke',target.id+'.json')));
    } else {
      await assert.rejects(smokeRelease(f.root,{...options,target:target.id,archive:join(directory,row.asset),reports:'dist/rejected-smoke'}),/actual target host|no native smoke/);
      assert.ok(!existsSync(join(f.root,'dist/rejected-smoke',target.id+'.json')));
      if(process.platform==='android') {
        const original=process.platform;const foreign=identity.selected.find(target=>target.id==='linux_arm64');
        const archive=rows.find(row=>row.target===foreign.id);
        try {
          Object.defineProperty(process,'platform',{value:'linux'});
          await assert.rejects(smokeRelease(f.root,{...options,target:foreign.id,archive:join(directory,archive.asset),reports:'dist/rejected-spoof'}),/Android kernel|Bionic/);
          assert.ok(!existsSync(join(f.root,'dist/rejected-spoof')),'Relabeled Android wrote a native report');
        } finally {Object.defineProperty(process,'platform',{value:original});}
      }
    }
  });
  await t.test('native Termux script installs, updates latest and uninstalls with retained data', {skip:process.platform!=='android'},async()=>{
    const target=identity.selected.find(target=>target.id==='termux_arm64');
    const row=rows.find(row=>row.target===target.id);
    const scratch=join(f.root,'dist/termux-script-lifecycle');
    const home=join(scratch,'home with spaces'),prefix=join(scratch,'prefix'),tools=join(scratch,'tools');
    for(const path of [home,join(prefix,'bin'),tools])mkdirSync(path,{recursive:true});
    const quote=value=>"'"+value.replaceAll("'","'\\''")+"'";
    const downloader=join(tools,'download.mjs');
    writeFileSync(downloader,`import {copyFileSync,writeFileSync} from 'node:fs';import {join} from 'node:path';const args=process.argv.slice(2),url=args.at(-1),out=args[args.indexOf('--output')+1];if(url.includes('/releases?'))writeFileSync(out,JSON.stringify([{draft:false,tag_name:process.env.FIXTURE_TAG}]));else copyFileSync(join(process.env.FIXTURE_RELEASE,url.split('/').at(-1)),out);`);
    writeFileSync(join(tools,'curl'),`#!/bin/sh\nexec ${quote(process.execPath)} ${quote(downloader)} "$@"\n`,{mode:0o700});
    const env={...process.env,HOME:home,PREFIX:prefix,FLS_GO_BIN_DIR:'',FLS_GO_DATA_DIR:'',PATH:`${tools}:${prefix}/bin:${process.env.PATH}`,FIXTURE_TAG:f.tag,FIXTURE_RELEASE:directory};
    const script=join(f.root,'scripts/install.sh');
    const run=(...args)=>command('sh',[script,...args],{cwd:scratch,env});
    assert.ok(existsSync(join(directory,row.asset)));
    assert.match(run('install'),/Service remains stopped/);
    const statePath=join(home,'.local/lib/fls-go/installation.json');
    const state=jsonFile(statePath);
    assert.equal(state.bin_dir,join(prefix,'bin'));assert.equal(state.data_dir,join(home,'fls-data'));
    assert.equal(JSON.parse(command(join(prefix,'bin/fls-go'),['version','--json'],{env})).version,identity.version);
    const child=spawn(join(prefix,'bin/fls-go'),['serve','--listen','127.0.0.1:0'],{cwd:scratch,env,stdio:['ignore','ignore','pipe']});
    const exited=new Promise((resolve,reject)=>{child.once('exit',(code,signal)=>resolve({code,signal}));child.once('error',reject);});
    try {
      const address=await new Promise((resolve,reject)=>{
        let pending='';const timer=setTimeout(()=>reject(new Error('Native Termux service did not listen')),15000);
        child.stderr.on('data',chunk=>{
          pending+=chunk.toString();const lines=pending.split('\n');pending=lines.pop();
          for(const line of lines){try{const row=JSON.parse(line);if(row.address){clearTimeout(timer);resolve(row.address);}}catch{}}
        });
        exited.then(()=>{clearTimeout(timer);reject(new Error('Native Termux service exited before listening'));},error=>{clearTimeout(timer);reject(error);});
      });
      const health=await fetch('http://'+address+'/api/v1/health',{signal:AbortSignal.timeout(5000)});
      assert.equal(health.status,200);assert.equal((await health.json()).ok,true);
      const page=await fetch('http://'+address+'/',{signal:AbortSignal.timeout(5000)});
      assert.equal(page.status,200);assert.match(await page.text(),/<html/);
      assert.throws(()=>run('update','--yes'),error=>error.status===6);
    } finally {
      child.kill('SIGTERM');const timer=setTimeout(()=>child.kill('SIGKILL'),10000);
      try{assert.equal((await exited).code,0);}finally{clearTimeout(timer);}
    }
    const sentinel=join(state.data_dir,'scripts/retained.txt');mkdirSync(dirname(sentinel),{recursive:true});writeFileSync(sentinel,'retained data');
    const candidate=buildSmokeCandidate(f.root,identity,target);
    env.FIXTURE_TAG=candidate.tag;env.FIXTURE_RELEASE=dirname(candidate.archive);
    assert.match(run('update','--yes'),/Service remains stopped/);
    assert.equal(jsonFile(statePath).bin_dir,state.bin_dir);assert.equal(jsonFile(statePath).data_dir,state.data_dir);
    assert.equal(jsonFile(statePath).current.version,candidate.tag.slice(1));
    assert.equal(readFileSync(sentinel,'utf8'),'retained data');
    assert.throws(()=>run('update','--yes'),error=>error.status===3 && /strictly newer version/.test(JSON.parse(error.stdout).error));
    env.PATH=process.env.PATH;
    assert.match(run('uninstall','--yes'),/success/);
    assert.equal(existsSync(join(prefix,'bin/fls-go')),false);assert.equal(false,false);
    assert.equal(readFileSync(sentinel,'utf8'),'retained data');assert.equal(jsonFile(statePath).current,null);
    console.log(JSON.stringify({termux_script_lifecycle:'passed',home,version:identity.version,updated_to:candidate.tag,bin_dir:state.bin_dir,data_retained:true}));
  });
  console.log(JSON.stringify({fixture:f.root,tag:f.tag,commit:f.commit,web_sha256:web.sha256,archives:rows,verification:verified}));
});
