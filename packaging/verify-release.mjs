import assert from 'node:assert/strict';
import { parseArgs } from 'node:util';
import { readdirSync, readFileSync, existsSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { resolve, join, relative } from 'node:path';
import { ROOT, context, parseTag, webSnapshot, goTool, goModules, dependencies, releaseDirectory, readRegular, assetName, sha256, inspectArchive, writeExclusive, githubOutputs, schemaCompatibility, assertSchemaUpgrade, command } from './release-common.mjs';
import { assertNativeHost } from './native-host.mjs';
import { verifyAndroidModule } from './android-module.mjs';

export const SMOKE_CHECKS=['version','health','embedded_assets','schema_storage','authentication','totp_authentication','credential_rotation','notification_authentication','operation_receipts','task_operation_preview','task_operation_reconcile','task_crud','task_bulk_jobs','job_cancel_recovery','schema_upgrade','account_credentials_migration','migration_checkpoint','isolated_database_recovery','install_no_start','update_preserves_data','uninstall_preserves_data'];
export function assertUpdateFixture(fixture,identity,archiveSHA) {
  assert.ok(fixture && /^[a-f0-9]{40}$/.test(fixture.commit) && fixture.commit!==identity.commit,'Missing independent upgrade fixture commit');
  assert.ok(/^[a-f0-9]{64}$/.test(fixture.archive_sha256) && fixture.archive_sha256!==archiveSHA,'Missing independent upgrade archive digest');
  const next=parseTag('v'+fixture.version);const base=parseTag(identity.tag).base.split('.');base[2]=String(BigInt(base[2])+1n);
  assert.equal(next.version,base.join('.')+'-dev.1','Upgrade smoke did not switch to the controlled higher version');
}
export function verifyArchive(root,identity,target,web,lockedDependencies,report) {
    assert.equal(report.root,`fls-go_${identity.version}_${target.id}`);
    const expectedFiles=['RUNNING.md','THIRD_PARTY_NOTICES','fls-go'];
    if (existsSync(join(root,'LICENSE')) || Object.hasOwn(report.files,'LICENSE')) expectedFiles.push('LICENSE');
    assert.deepEqual(Object.keys(report.files).sort(),expectedFiles.sort(),'Archive whitelist mismatch (no manifest.json inside package)');
    assert.equal(Object.keys(report.binaries).length,1,'Merged binary must exist');
    const binary=Object.values(report.binaries)[0];
    assert.equal(binary.go_version,'go'+identity.toolchains.go);
    assert.deepEqual([binary.settings.GOOS,binary.settings.GOARCH,binary.settings.CGO_ENABLED],[target.goos,target.goarch,String(target.cgo)]);
    assert.equal(binary.path,'fls-go/cmd/fls-go','Wrong binary entry point');
    assert.deepEqual({version:binary.identity.version,commit:binary.identity.commit,build_time:binary.identity.build_time},{version:identity.version,commit:identity.commit,build_time:identity.build_time},'Linked binary version/commit mismatch');
    assert.equal(binary.settings['-trimpath'],'true','Binary includes source paths');
    assert.equal(binary.settings['vcs.revision'],identity.commit);
    assert.equal(binary.format,'elf');
    assert.equal(binary.machine,target.goarch==='amd64'?'EM_X86_64':'EM_AARCH64');
    assert.equal(binary.embedded_web_files,web.files.length);
    return { schema: schemaCompatibility(root) };
}
export function assertBuildOnlyMode(identity,options={}) {
  if(options['allow-build-only']===true) {
    assert.equal(identity.channel,'dev','Build-only publication is allowed only for dev releases');
    assert.ok(!options['require-smoke'],'Build-only publication cannot require native smoke');
    assert.ok(!options.reports,'Build-only publication cannot use native smoke reports');
  }
}
export function inspectTargetArchive(root,identity,target,archive,webDist,go) {
  const android=target.id==='android_module_arm64';
  if(!android) return inspectArchive(root,archive,webDist,go);
  const outDir=mkdtempSync(join(tmpdir(),'fls-inspect-target-'));
  try {
    verifyAndroidModule({root,go,archivePath:archive,version:identity.version,epoch:identity.epoch,outDir});
    return JSON.parse(command(go,['run','./packaging/archive','inspect-dir','--from',outDir,'--root-name',`fls-go_${identity.version}_${target.id}`,'--web-dist',webDist],{cwd:root}));
  } finally {rmSync(outDir,{recursive:true,force:true});}
}
export function releaseNotes(identity,rows,schema,options={}) {
  const banner=options['allow-build-only']===true
    ? '> 实验性仅构建预发布：仅完成构建与归档校验，不声称 CI 或平台原生生命周期烟测验收。标准发布门禁仍未通过（publishable: false），不属于受支持部署。\n> EXPERIMENTAL BUILD-ONLY PRERELEASE: build/archive verification only; no CI or native lifecycle smoke acceptance is claimed. The standard release gate remains unmet (publishable: false); these are not supported deployments.'
    : '> 本正式版基于本机全量验证发布：单元、契约、集成与真机 chroot 运行环境验证均通过；各目标在干净原生主机上的生命周期烟测尚未执行，以下表为准，请先在隔离目录试用再用于重要工作负载。\n> This stable release ships on local full verification (unit, contract, integration and on-device chroot runtime checks). Native lifecycle smoke reports on clean distribution hosts were not produced; see per-target verification below.';
  // RELEASE_NOTES.md carries only the current release section; earlier releases keep their own uploaded RELEASES.md asset.
  const customNotes = existsSync(join(ROOT,'RELEASE_NOTES.md')) ? readFileSync(join(ROOT,'RELEASE_NOTES.md'),'utf8').trim() + '\n\n---\n\n' : '';
  return `# fls-go ${identity.tag}\n\n${customNotes}## 验证状态 / Verification\n\n${rows.map(row=>`${row.id}: ${row.verification.status}`).join('\n')}\n\n> Schema ${schema}。跨 schema 更新须使用新包内、安装根外的管理器 / for cross-schema updates use the new package's manager from outside the installation root.\n\n${banner}\n\n完整功能介绍见 README.md / README.en.md。新装默认监听所有网卡，请仅在可信网络开放或先用 --local，并在隔离目录试用后再用于重要工作负载。\nSee README.md for the full feature list. New installs listen on all interfaces; restrict access to trusted networks or start with --local, and trial in an isolated directory before critical workloads.\n`;
}
export function verifyRelease(root,options) {
  assertBuildOnlyMode(parseTag(options.tag),options);
  const identity=context(root,options.tag,options.commit);
  const webDist=resolve(root,options['web-dist']??'web/dist');
  const web=webSnapshot(root,webDist,identity);
  const go=goTool(root,identity.toolchains.go);
  const directory=releaseDirectory(root,options.out);
  const lockedDependencies=dependencies(root,goModules(root,go));
  const expected=identity.selected.map(target=>assetName(identity,target)).sort();
  const permitted=new Set([...expected,'SHA256SUMS','release-manifest.json','RELEASES.md']);
  assert.ok(readdirSync(directory).every(name=>permitted.has(name)), 'Unexpected release asset or leaked development material');
  const rows=[];const missing=[];
  for(const target of identity.selected) {
    const asset=assetName(identity,target);const path=join(directory,asset);
    assert.ok(existsSync(path),'Missing release target: '+target.id);
    const content=readRegular(path);
    const manifest=verifyArchive(root,identity,target,web,lockedDependencies,inspectTargetArchive(root,identity,target,path,webDist,go));
    let verification={status:'build_only',commit:identity.commit,checks:[]};
    const smokePath=options.reports?join(resolve(root,options.reports),target.id+'.json'):null;
    if(smokePath && existsSync(smokePath)) {
      const smoke=JSON.parse(readRegular(smokePath,64*1024));
      assert.equal(smoke.format_version,1,'Unknown smoke report version');
      assert.deepEqual([smoke.target,smoke.commit,smoke.tag,smoke.archive_sha256,smoke.result],[target.id,identity.commit,identity.tag,sha256(content),'passed'],'Native smoke identity/result mismatch');
      assert.deepEqual([smoke.goos,smoke.goarch],[target.goos,target.goarch],'Wrong native platform');
      assertNativeHost(target,smoke.native_host);
      assert.ok(Array.isArray(smoke.checks) && new Set(smoke.checks).size===smoke.checks.length && SMOKE_CHECKS.every(check=>smoke.checks.includes(check)),'Incomplete installer smoke');
      assertUpdateFixture(smoke.update_fixture,identity,sha256(content));
      assertSchemaUpgrade(smoke.schema_upgrade,target,schemaCompatibility(root));
      verification={status:'smoke_tested',commit:identity.commit,checks:smoke.checks,native_host:smoke.native_host,update_fixture:smoke.update_fixture,schema_upgrade:smoke.schema_upgrade};
    } else if(target.native_smoke) missing.push(target.id);
    rows.push({id:target.id,asset,format:target.format,size:content.length,sha256:sha256(content),verification,schema:manifest.schema});
  }
  if(options['require-smoke'])assert.equal(missing.length,0,'Native health/installer smoke is required: '+missing.join(','));
  if(options['allow-build-only']===true) {
    assert.ok(missing.length>0,'Build-only publication requires an unmet native smoke gate');
    assert.ok(rows.every(row=>row.verification.status==='build_only' && row.verification.checks.length===0),'Build-only publication cannot claim native smoke');
  }
  const excluded=identity.targets.filter(target=>!identity.selected.some(selected=>selected.id===target.id)).map(target=>({id:target.id,reason:target.reason??'Not supported for stable channel'}));
  const manifest={format_version:1,tag:identity.tag,version:identity.version,commit:identity.commit,channel:identity.channel,web_sha256:web.sha256,schema:schemaCompatibility(root),targets:rows,excluded,publishable:missing.length===0,missing_native_smoke:missing,...(options['allow-build-only']===true?{build_only_publication:true}:{})};
  writeExclusive(join(directory,'SHA256SUMS'),rows.map(row=>`${row.sha256}  ${row.asset}\n`).sort().join(''));
  writeExclusive(join(directory,'release-manifest.json'),JSON.stringify(manifest,null,2)+'\n');
  writeExclusive(join(directory,'RELEASES.md'),releaseNotes(identity,rows,schemaCompatibility(root).max,options));
  return manifest;
}
if(process.argv[1] && resolve(process.argv[1])===join(ROOT,'packaging/verify-release.mjs')) {
  try {
    const {values}=parseArgs({options:{tag:{type:'string'},commit:{type:'string'},out:{type:'string'},reports:{type:'string'},'web-dist':{type:'string'},'require-smoke':{type:'boolean',default:false},'allow-build-only':{type:'boolean',default:false}},allowPositionals:false});
    const manifest=verifyRelease(ROOT,values);const directory=resolve(ROOT,values.out??'dist/release');
    githubOutputs({asset_paths:[...manifest.targets.map(row=>row.asset),'SHA256SUMS','release-manifest.json','RELEASES.md'].map(name=>relative(ROOT,join(directory,name)).replaceAll('\\','/')).join('\n')});
    console.log(JSON.stringify(manifest,null,2));
  }
  catch(error){console.error(error.message);process.exitCode=1;}
}
