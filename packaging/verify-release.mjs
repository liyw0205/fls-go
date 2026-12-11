import assert from 'node:assert/strict';
import { parseArgs } from 'node:util';
import { readdirSync, readFileSync, existsSync } from 'node:fs';
import { resolve, join, relative } from 'node:path';
import { ROOT, context, parseTag, webSnapshot, goTool, goModules, dependencies, releaseDirectory, readRegular, assetName, sha256, inspectArchive, writeExclusive, githubOutputs, schemaCompatibility, assertSchemaUpgrade } from './release-common.mjs';
import { assertNativeHost } from './native-host.mjs';

export const SMOKE_CHECKS=['version','health','embedded_assets','schema_storage','authentication','totp_authentication','credential_rotation','notification_authentication','operation_receipts','task_operation_preview','task_operation_reconcile','task_crud','task_bulk_jobs','job_cancel_recovery','schema_upgrade','account_credentials_migration','migration_checkpoint','isolated_database_recovery','install_no_start','update_preserves_data','uninstall_preserves_data','video_panel_favorites'];
export function assertUpdateFixture(fixture,identity,archiveSHA) {
  assert.ok(fixture && /^[a-f0-9]{40}$/.test(fixture.commit) && fixture.commit!==identity.commit,'Missing independent upgrade fixture commit');
  assert.ok(/^[a-f0-9]{64}$/.test(fixture.archive_sha256) && fixture.archive_sha256!==archiveSHA,'Missing independent upgrade archive digest');
  const next=parseTag('v'+fixture.version);const base=parseTag(identity.tag).base.split('.');base[2]=String(BigInt(base[2])+1n);
  assert.equal(next.version,base.join('.')+'-dev.1','Upgrade smoke did not switch to the controlled higher version');
}
export function verifyArchive(root,identity,target,web,lockedDependencies,report) {
    const manifest=report.manifest;
    assert.equal(report.root,`fls-go_${identity.version}_${target.id}`);
    assert.equal(manifest.format_version,1,'Unknown archive manifest version');
    assert.deepEqual(manifest.schema,schemaCompatibility(root),'Invalid schema compatibility');
    assert.deepEqual(manifest.dependencies,lockedDependencies,'Dependency list differs from locked source');
    assert.deepEqual([manifest.tag,manifest.version,manifest.commit,manifest.channel,manifest.build_time],[identity.tag,identity.version,identity.commit,identity.channel,identity.build_time],'Archive identity mismatch');
    assert.deepEqual(manifest.platform,{id:target.id,goos:target.goos,goarch:target.goarch,cgo:target.cgo});
    assert.equal(manifest.web_sha256,web.sha256,'Embedded Web digest mismatch');assert.deepEqual(manifest.web_files,web.files);
    assert.deepEqual(manifest.toolchains,identity.toolchains);
    assert.deepEqual(Object.keys(manifest.lockfiles).sort(),['go.mod','go.sum','web/package-lock.json']);
    for(const [name,digest] of Object.entries(manifest.lockfiles))assert.equal(digest,sha256(readFileSync(join(root,name))),'Lockfile mismatch');
    assert.deepEqual(Object.keys(report.files).sort(),[...Object.keys(manifest.files),'manifest.json'].sort(),'Archive whitelist mismatch');
    for(const [name,file] of Object.entries(manifest.files))assert.deepEqual(report.files[name],file,'File hash/size/mode mismatch: '+name);
    for(const [name,binary] of Object.entries(report.binaries)) {
      assert.equal(binary.go_version,'go'+identity.toolchains.go);
      assert.deepEqual([binary.settings.GOOS,binary.settings.GOARCH,binary.settings.CGO_ENABLED],[target.goos,target.goarch,String(target.cgo)]);
      assert.equal(binary.path,name.startsWith('fls-goctl')?'fls-go/cmd/fls-goctl':'fls-go/cmd/fls-go','Wrong binary entry point');
      assert.deepEqual(binary.identity,{version:identity.version,commit:identity.commit,build_time:identity.build_time},'Linked binary version/commit mismatch');
      assert.equal(binary.settings['-trimpath'],'true','Binary includes source paths');
      assert.equal(binary.settings['vcs.revision'],identity.commit);assert.equal(binary.settings['vcs.modified'],'false');
      assert.equal(binary.format,target.goos==='windows'?'pe':'elf');
      assert.equal(binary.machine,target.goos==='windows'?target.goarch:target.goarch==='amd64'?'EM_X86_64':'EM_AARCH64');
      assert.equal(binary.embedded_web_files,web.files.length);
    }
    assert.equal(Object.keys(report.binaries).length,2,'Both service and manager must exist');
    return manifest;
}
function releaseNotes(identity,rows,schema) {
  const chinese=`# fls-go ${identity.tag}\n\n当前预发布提供健康诊断、SQLite 迁移与隔离恢复、加密秘密、用户名/密码本机初始化、Cookie/Bearer 会话、TOTP、凭证轮换和 Telegram 通知验证码。操作回执支持精确幂等、原请求查询和主体隔离；任务基础 CRUD、确认预览、加密环境变量、有界批量作业与显式取消已接入。中文 Web 提供初始化、登录、服务状态、原操作、任务和视频源页面。内置 MissAV 官网入口与面板本地收藏；官网账号登录、收藏同步、视频抓取和播放尚未实现。Linux/Termux 一键安装、更新、卸载会校验资产并配置依赖与 PATH；新安装默认使用 HOME/fls-data。schema ${schema}；跨 schema 更新须使用新包内、安装根外的管理器。调度、脚本执行、通知向导与其他 Bot 渠道、在线管理器更新和服务控制尚未交付。保持本机监听，不用于生产工作负载。\n\nThis prerelease provides health diagnostics, SQLite migrations and isolated recovery, encrypted secrets, local username/password setup, Cookie/Bearer sessions, TOTP, credential rotation, and Telegram verification codes. Operation receipts support exact idempotency, original request lookup, and principal isolation. Basic task CRUD, confirmation previews, encrypted environment values, bounded bulk jobs, and explicit cancellation are available. The Chinese web interface includes setup, login, service status, operations, tasks, and video sources. MissAV is an external link with panel-local favorites; upstream account login, favorite synchronization, video scraping, and playback are not implemented. The Linux/Termux installer verifies assets and configures dependencies and PATH; new installations default to HOME/fls-data. Schema ${schema}; cross-schema updates require the manager from the new package, outside the installation root. Scheduling, script execution, the notification wizard and other bot channels, online manager updates, and service control are not available. Keep the service on loopback; this prerelease is not for production workloads.\n\n${rows.map(row=>`${row.id}: ${row.verification.status}`).join('\n')}\n\nBuild-only assets are experimental, not supported deployments.\n`;
  return chinese;
}
export function verifyRelease(root,options) {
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
    const manifest=verifyArchive(root,identity,target,web,lockedDependencies,inspectArchive(root,path,webDist,go));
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
      assertSchemaUpgrade(smoke.schema_upgrade,target,manifest.schema);
      verification={status:'smoke_tested',commit:identity.commit,checks:smoke.checks,native_host:smoke.native_host,update_fixture:smoke.update_fixture,schema_upgrade:smoke.schema_upgrade};
    } else if(target.native_smoke || identity.channel==='stable') missing.push(target.id);
    rows.push({id:target.id,asset,format:target.format,size:content.length,sha256:sha256(content),verification,schema:manifest.schema});
  }
  if(options['require-smoke'])assert.equal(missing.length,0,'Native health/installer smoke is required: '+missing.join(','));
  const excluded=identity.targets.filter(target=>!identity.selected.some(selected=>selected.id===target.id)).map(target=>({id:target.id,reason:target.reason??'Not supported for stable channel'}));
  const manifest={format_version:1,tag:identity.tag,version:identity.version,commit:identity.commit,channel:identity.channel,web_sha256:web.sha256,schema:schemaCompatibility(root),targets:rows,excluded,publishable:missing.length===0,missing_native_smoke:missing};
  writeExclusive(join(directory,'SHA256SUMS'),rows.map(row=>`${row.sha256}  ${row.asset}\n`).sort().join(''));
  writeExclusive(join(directory,'release-manifest.json'),JSON.stringify(manifest,null,2)+'\n');
  writeExclusive(join(directory,'RELEASES.md'),releaseNotes(identity,rows,schemaCompatibility(root).max));
  return manifest;
}
if(process.argv[1] && resolve(process.argv[1])===join(ROOT,'packaging/verify-release.mjs')) {
  try {
    const {values}=parseArgs({options:{tag:{type:'string'},commit:{type:'string'},out:{type:'string'},reports:{type:'string'},'web-dist':{type:'string'},'require-smoke':{type:'boolean',default:false}},allowPositionals:false});
    const manifest=verifyRelease(ROOT,values);const directory=resolve(ROOT,values.out??'dist/release');
    githubOutputs({asset_paths:[...manifest.targets.map(row=>row.asset),'SHA256SUMS','release-manifest.json','RELEASES.md'].map(name=>relative(ROOT,join(directory,name)).replaceAll('\\','/')).join('\n')});
    console.log(JSON.stringify(manifest,null,2));
  }
  catch(error){console.error(error.message);process.exitCode=1;}
}
