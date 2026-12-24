import assert from 'node:assert/strict';
import { parseArgs } from 'node:util';
import { readdirSync, readFileSync, existsSync } from 'node:fs';
import { resolve, join, relative } from 'node:path';
import { ROOT, context, parseTag, webSnapshot, goTool, goModules, dependencies, releaseDirectory, readRegular, assetName, sha256, inspectArchive, writeExclusive, githubOutputs, schemaCompatibility, assertSchemaUpgrade } from './release-common.mjs';
import { assertNativeHost } from './native-host.mjs';

export const SMOKE_CHECKS=['version','health','embedded_assets','schema_storage','authentication','totp_authentication','credential_rotation','notification_authentication','operation_receipts','task_operation_preview','task_operation_reconcile','task_crud','task_bulk_jobs','job_cancel_recovery','schema_upgrade','account_credentials_migration','migration_checkpoint','isolated_database_recovery','install_no_start','update_preserves_data','uninstall_preserves_data'];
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
      assert.equal(binary.path,'fls-go/cmd/fls-go','Wrong binary entry point');
      assert.deepEqual(binary.identity,{version:identity.version,commit:identity.commit,build_time:identity.build_time},'Linked binary version/commit mismatch');
      assert.equal(binary.settings['-trimpath'],'true','Binary includes source paths');
      assert.equal(binary.settings['vcs.revision'],identity.commit);assert.equal(binary.settings['vcs.modified'],'false');
      assert.equal(binary.format,target.goos==='windows'?'pe':'elf');
      assert.equal(binary.machine,target.goos==='windows'?target.goarch:target.goarch==='amd64'?'EM_X86_64':'EM_AARCH64');
      assert.equal(binary.embedded_web_files,web.files.length);
    }
    assert.equal(Object.keys(report.binaries).length,1,'Merged binary must exist');
    return manifest;
}
export function assertBuildOnlyMode(identity,options={}) {
  if(options['allow-build-only']===true) {
    assert.equal(identity.channel,'dev','Build-only publication is allowed only for dev releases');
    assert.ok(!options['require-smoke'],'Build-only publication cannot require native smoke');
    assert.ok(!options.reports,'Build-only publication cannot use native smoke reports');
  }
}
export function releaseNotes(identity,rows,schema,options={}) {
  const banner=options['allow-build-only']===true
    ? '> 实验性仅构建预发布：仅完成构建与归档校验，不声称 CI 或平台原生生命周期烟测验收。标准发布门禁仍未通过（publishable: false），不属于受支持部署。\n> EXPERIMENTAL BUILD-ONLY PRERELEASE: build/archive verification only; no CI or native lifecycle smoke acceptance is claimed. The standard release gate remains unmet (publishable: false); these are not supported deployments.'
    : '> 标准发布门禁仍适用；平台验证状态见下文。仅构建资产仍是实验性资产，不属于受支持部署。\n> Standard release gates apply; see per-target verification below. Build-only assets remain experimental, not supported deployments.';
  const customNotes = existsSync(join(ROOT,'RELEASE_NOTES.md')) ? readFileSync(join(ROOT,'RELEASE_NOTES.md'),'utf8').trim() + '\n\n---\n\n' : '';
  return `# fls-go ${identity.tag}\n\n${customNotes}\n## 验证与发布说明 / Release & Verification Notes\n\n${banner}\n\n## 当前功能 / Current functionality\n\n- 中文响应式 Web、本机用户名/密码初始化、Cookie/Bearer 会话、TOTP、凭证轮换、Telegram 通知验证码及主体隔离的原操作回执。\n- 任务与合集管理、加密环境变量、确认预览、有界批量作业和取消；手动与 Cron 执行、停止、排队、延迟、超时和失败重试；运行历史、详情、CSV、日志下载及保留策略。\n- 脚本浏览与版本化编辑、重命名/删除、配置引用映射、文件/归档导入、Git 拉取和调试；在线脚本目录、显式刷新/安装/任务导入，以及按主体隔离的分页刷新/安装历史和原请求恢复。\n- 代理与依赖管理、面板设置、逐任务类型 enabled_types 运行策略；显式旧数据迁移支持任务、合集、环境、运行历史及可选设置/脚本/引用日志，task_types 设置可迁移为 enabled_types，不搬用旧作业或伪造新版回执。\n- 13 种普通通知渠道、任务/系统投递、业务历史及显式重试；Telegram、QQ、OneBot v11 基础 Bot 与通知目标、首次配置成功证据确认。\n- 离线 CLI 业务备份；Web 只读归档预览与明确确认后的新隔离目录恢复，归档及展开载荷各最多 64 MiB，不创建在线备份、不覆盖当前实例、不自动启动或激活。备份包含秘密且 ZIP 本身未加密，须私有保存。\n- Linux/Termux 一键安装、更新与卸载；管理器在线安装/更新，以及受支持主机上的 systemd/Windows SCM 服务控制。新安装默认使用 HOME/fls-data（Windows 使用 LOCALAPPDATA/fls-go）；schema ${schema}，跨 schema 更新须使用新包内、安装根外的管理器。\n- 视频源、MissAV 入口、本地收藏及 /api/v1/video/*、/videos 已移除；不可变迁移历史中的旧收藏表仍保留，没有产品访问入口。\n\nThe source provides a responsive Chinese web interface; local password setup, Cookie/Bearer sessions, TOTP, credential rotation, Telegram verification codes and principal-isolated original operation receipts. Tasks and collections include encrypted environments, previews, bounded bulk jobs and cancellation. Manual/Cron execution supports stop, queuing, delays, timeouts and failure retries, with run history/details, CSV, log downloads and retention. Script management includes versioned editing, rename/delete, configuration reference mapping, file/archive imports, Git pulls and debugging. Online scripts provide a catalog, explicit refresh/install/task import, subject-isolated paginated refresh/install history and original-request recovery.\n\nProxy/dependency management and panel settings include per-task-type enabled_types admission policy. Explicit legacy migration covers tasks, collections, environments and run history, with optional settings/scripts/referenced logs; legacy task_types can migrate to enabled_types. Old jobs are not adopted or rewritten as native receipts. Notifications include 13 ordinary channels, task/system delivery history, explicit retries, basic Telegram/QQ/OneBot v11 bots and notification targets, and confirmed onboarding evidence.\n\nBusiness backups are created offline with the CLI. The web interface offers read-only archive preview and explicitly confirmed restore to a new isolated directory: archive and expanded payload are each limited to 64 MiB. It does not create online backups, overwrite the active instance, start or activate the restore. Backup ZIPs contain secrets and are not encrypted; keep them private. Linux/Termux installation scripts verify downloads and preserve data; the manager also supports online install/update and systemd/Windows SCM control on applicable hosts. Schema ${schema}; use the new package's manager outside the installation root for cross-schema updates. Video sources, the MissAV link, local favorites and the /api/v1/video/* and /videos routes have been removed. Historical favorite tables remain only as immutable migration history, without product access.\n\n## 验证状态 / Verification\n\n${rows.map(row=>`${row.id}: ${row.verification.status}`).join('\n')}\n\n功能实现不等于各平台原生验收。保持本机监听、使用隔离目录，不用于生产工作负载。\nImplemented functionality is not native platform acceptance. Keep the service on loopback, use isolated directories, and do not use this release for production workloads.\n`;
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
