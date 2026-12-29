import assert from 'node:assert/strict';
import { createHash, randomBytes } from 'node:crypto';
import { execFileSync, spawnSync } from 'node:child_process';
import { readFileSync, readdirSync, lstatSync, realpathSync, writeFileSync, appendFileSync, copyFileSync, constants, unlinkSync, existsSync, openSync, fsyncSync, closeSync } from 'node:fs';
import { resolve, join, relative, dirname, sep, delimiter } from 'node:path';
import { fileURLToPath } from 'node:url';

export const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..');
export const sha256 = data => createHash('sha256').update(data).digest('hex');
export const jsonFile = path => JSON.parse(readFileSync(path, 'utf8'));
export function schemaCompatibility(root=ROOT) {
  const value=jsonFile(join(root,'internal/schema/compatibility.json'));
  assert.deepEqual(Object.keys(value).sort(),['max','min'],'Invalid schema definition');
  assert.ok(Number.isSafeInteger(value.min) && Number.isSafeInteger(value.max) && value.min>=0 && value.max>=value.min,'Invalid schema range');
  return value;
}
export function assertSchemaUpgrade(report,target,schema) {
  const baseline=jsonFile(join(ROOT,'packaging/schema-baseline.json'));
  const asset=baseline.assets[target.id];
  assert.ok(asset && report,'Missing released schema upgrade evidence');
  assert.deepEqual([report.from_tag,report.from_commit,report.archive_sha256,report.from_schema,report.to_schema,report.settings_preserved,report.key_preserved],[baseline.tag,baseline.commit,asset.sha256,baseline.schema.max,schema.max,true,true],'Released schema upgrade evidence mismatch');
  if(schema.max>=9)assert.equal(report.account_credentials_migrated,true,'Missing explicit legacy account migration evidence');
  const checkpoint=report.checkpoint;
  assert.ok(checkpoint && /^[a-f0-9]{32}$/.test(checkpoint.id) && /^[a-f0-9]{64}$/.test(checkpoint.database_sha256),'Missing migration checkpoint evidence');
  assert.deepEqual([checkpoint.from_schema,checkpoint.verified,checkpoint.recovered,checkpoint.original_preserved],[baseline.schema.max,true,true,true],'Isolated checkpoint recovery evidence mismatch');
}
export function command(program, args, options = {}) {
  if(program==='npm' && process.platform==='win32') {
    const cli=npmCLI([process.env.npm_config_prefix,process.env.APPDATA && join(process.env.APPDATA,'npm'),...(process.env.PATH??'').split(delimiter),dirname(process.execPath)]);
    program=process.execPath;args=[cli,...args];
  }
  return execFileSync(program, args, { encoding: 'utf8', stdio:['pipe','pipe','pipe'], timeout: 180000, maxBuffer: 4*1024*1024, cwd: ROOT, ...options });
}
export function npmCLI(prefixes) {
  for(const prefix of prefixes.filter(Boolean)) {
    const cli=join(prefix,'node_modules/npm/bin/npm-cli.js');
    if(existsSync(cli) && lstatSync(cli).isFile())return cli;
  }
  throw new Error('npm CLI source is not installed; install the pinned npm toolchain');
}
export function parseTag(tag) {
  assert.equal(typeof tag, 'string', 'Tag is required');
  const match = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(dev|rc)\.([1-9]\d*))?$/.exec(tag);
  assert.ok(match && match[0]===tag && tag.length <= 80, 'Invalid release Tag');
  return { tag, version: tag.slice(1), base: `${match[1]}.${match[2]}.${match[3]}`, channel: match[4] ?? 'stable' };
}
export function platformMatrix(matrix) {
  assert.equal(matrix.format_version, 1, 'Unknown platform matrix version');
  assert.ok(Array.isArray(matrix.targets) && matrix.targets.length === 8, 'Expected eight platform definitions');
  const expected = new Map([
    ['linux_amd64',['linux','amd64','tar.gz']],['linux_arm64',['linux','arm64','tar.gz']],
    ['windows_amd64',['windows','amd64','zip']],['windows_arm64',['windows','arm64','zip']],
    ['termux_arm64',['android','arm64','tar.gz']],['android_module_arm64',['android','arm64','zip']],
    ['docker_linux_amd64',['linux','amd64','tar.gz']],['docker_linux_arm64',['linux','arm64','tar.gz']],
  ]);
  const seen = new Set();
  for (const target of matrix.targets) {
    assert.ok(expected.has(target.id) && !seen.has(target.id), 'Unknown or duplicate platform');
    seen.add(target.id);
    assert.deepEqual([target.goos,target.goarch,target.format],expected.get(target.id),'Platform or format mismatch');
    assert.ok([0,1].includes(target.cgo) && typeof target.enabled === 'boolean' && typeof target.native_smoke === 'boolean');
    assert.ok(['planned','build_only','smoke_tested','supported'].includes(target.status), 'Invalid platform status');
    assert.ok(!target.enabled || target.status !== 'planned', 'Planned target cannot be enabled');
    if(['linux_amd64','linux_arm64','windows_amd64','windows_arm64'].includes(target.id)) {
      assert.ok(target.enabled && target.cgo===0,'All four core release targets must be enabled');
      assert.equal(target.native_smoke,target.id!=='windows_arm64','Core native smoke cannot be disabled');
    }
    if(target.id==='termux_arm64')assert.ok(target.enabled && target.cgo===0 && !target.native_smoke && target.status==='build_only' && target.runner==='ubuntu-24.04','Termux is an experimental Android build, not Linux native evidence');
    if(target.id==='android_module_arm64' || target.id.startsWith('docker_linux_')) {
      assert.ok(target.cgo===0 && !target.native_smoke && target.status==='build_only','Special archives use build-only verification, not the host installer smoke');
    }
    if (target.enabled) assert.ok(['ubuntu-24.04','ubuntu-24.04-arm','windows-2022'].includes(target.runner), 'Unpinned runner');
    else assert.ok(typeof target.reason === 'string' && target.reason.length > 0, 'Disabled target needs a reason');
    if (target.status === 'supported') assert.ok(/^[a-f0-9]{40}$/.test(target.verification?.commit) && target.verification.scope?.length > 0, 'Supported target lacks evidence');
  }
  return matrix.targets;
}
export function releaseTargets(targets, channel) {
  const selected = targets.filter(target => target.enabled && (channel !== 'stable' || target.status === 'supported'));
  assert.ok(selected.length > 0, 'No verified targets for this channel');
  return selected;
}
export function context(root, tag, commit, options = {}) {
  const identity = parseTag(tag);
  assert.ok(/^[a-f0-9]{40}$/.test(commit), 'Invalid commit SHA');
  const git = args => command('git', args, { cwd: root }).trim();
  assert.equal(git(['rev-parse','--verify',`refs/tags/${tag}^{commit}`]),commit,'Tag commit mismatch');
  assert.equal(git(['rev-parse','HEAD']),commit,'Checkout is not the Tag commit');
  const remoteName = process.env.FLS_RELEASE_REMOTE;
  if(remoteName !== undefined) assert.match(remoteName,/^[A-Za-z0-9][A-Za-z0-9_.-]*$/,'Invalid release remote');
  const remoteMain = `refs/remotes/${remoteName ?? 'origin'}/main`;
  const remote = spawnSync('git',['rev-parse','--verify',remoteMain],{cwd:root,encoding:'utf8'});
  assert.ok(remoteName === undefined || remote.status === 0,'Fetch the selected release remote main first');
  const main = remote.status === 0 ? remoteMain : 'refs/heads/main';
  git(['merge-base','--is-ancestor',commit,main]);
  assert.equal(git(['status','--porcelain']), '', 'Release source tree must be clean');
  const entries=command('git',['ls-files','--stage','-z'],{cwd:root}).split('\0').filter(Boolean);
  assert.ok(entries.length>0 && entries.every(entry=>/^100(?:644|755) [a-f0-9]{40} 0\t/.test(entry)),'Release source contains links or submodules');
  assert.ok(entries.every(entry=>!['doc/','.ai-memory/'].some(prefix=>entry.split('\t')[1].startsWith(prefix))),'Development material is tracked');
  assert.equal(jsonFile(join(root,'web/package.json')).version,identity.base,'Package version does not match Tag');
  const toolchains = jsonFile(join(root,'packaging/toolchains.json'));
  assert.equal(process.versions.node,toolchains.node,'Unpinned Node toolchain');
  const targets = platformMatrix(jsonFile(join(root,'packaging/platforms.json')));
  const selected = options.targets
    ? targets.filter(target => options.targets.includes(target.id) && target.enabled)
    : releaseTargets(targets,identity.channel);
  assert.ok(selected.length > 0, 'No selected release targets');
  if (identity.channel === 'stable') assert.ok(existsSync(join(root,'LICENSE')), 'Project LICENSE is required for stable releases');
  const epoch = Number(git(['show','-s','--format=%ct',commit]));
  assert.ok(Number.isSafeInteger(epoch) && epoch >= 315532800, 'Invalid source epoch');
  return { ...identity, commit, epoch, build_time:new Date(epoch*1000).toISOString(),toolchains,targets,selected };
}
export function webSnapshot(root, directory, identity) {
  assert.ok(lstatSync(join(root,'web')).isDirectory() && !lstatSync(join(root,'web')).isSymbolicLink() && lstatSync(directory).isDirectory() && !lstatSync(directory).isSymbolicLink(),'Linked Web dist is forbidden');
  assert.equal(realpathSync(directory),realpathSync(join(root,'web/dist')),'Only this checkout web/dist may be embedded');
  const files = [];
  const walk = path => {
    for (const entry of readdirSync(path,{withFileTypes:true})) {
      assert.ok(!entry.name.startsWith('.') && !entry.name.startsWith('_') && /^[A-Za-z0-9_.-]+$/.test(entry.name), 'Unsafe embedded asset name');
      const full=join(path,entry.name);
      const stat=lstatSync(full);
      assert.ok(!stat.isSymbolicLink(), 'Linked Web assets are forbidden');
      if (stat.isDirectory()) walk(full);
      else { assert.ok(stat.isFile() && stat.size>0 && stat.size <= 16*1024*1024,'Empty or oversized Web asset'); files.push({path:relative(directory,full).replaceAll('\\','/'),data:readFileSync(full)}); }
    }
  };
  walk(directory);
  assert.ok(files.length>2 && files.length<=256 && files.some(file=>file.path==='index.html') && files.some(file=>file.path.endsWith('.js')) && files.some(file=>file.path.endsWith('.css')), 'Incomplete embedded Web build');
  files.sort((a,b)=>a.path<b.path?-1:a.path>b.path?1:0);
  const metadata=jsonFile(join(directory,'build.json'));
  assert.deepEqual([metadata.version,metadata.commit,metadata.node,metadata.npm],[identity.version,identity.commit,identity.toolchains.node,identity.toolchains.npm],'Web build identity or toolchain mismatch');
  const hash=createHash('sha256');
  for (const file of files) hash.update(file.path).update('\0').update(file.data).update('\0');
  return { sha256:hash.digest('hex'), files:files.map(file=>({path:file.path,size:file.data.length,sha256:sha256(file.data)})) };
}
export function goTool(root, required) {
  const go=process.env.GO ?? 'go';
  assert.ok(command(go,['version'],{cwd:root}).startsWith(`go version go${required} `),'Unpinned Go toolchain');
  return go;
}
export function goModules(root, go) {
  const locks=['go.mod','go.sum'].map(name=>sha256(readFileSync(join(root,name))));
  command(go,['mod','download','all'],{cwd:root});
  assert.deepEqual(['go.mod','go.sum'].map(name=>sha256(readFileSync(join(root,name)))),locks,'Dependency download changed release lockfiles');
  const stream=command(go,['list','-m','-json','all'],{cwd:root});
  const modules=JSON.parse(command(go,['run','./packaging/archive','modules'],{cwd:root,input:stream}));
  assert.ok(modules.length>0 && modules.filter(module=>module.Main).length===1,'Invalid Go module list');
  assert.ok(modules.every(module=>!module.Replace),'Replacement modules are not permitted in releases');
  assert.ok(modules.every(module=>module.Main || typeof module.Dir==='string' && typeof module.Sum==='string'),'Release dependency sources or checksums are missing');
  return modules;
}
export function dependencies(root, modules) {
  const lock=jsonFile(join(root,'web/package-lock.json'));
  return {go:modules.filter(module=>!module.Main).map(module=>({path:module.Path,version:module.Version,sum:module.Sum??null})),web:Object.entries(lock.packages).filter(([path])=>path).map(([path,pkg])=>({path,version:pkg.version,license:pkg.license??null}))};
}
export function releaseDirectory(root, input='dist/release', create=false) {
  const directory=resolve(root,input);const generated=join(resolve(root),'dist');
  assert.ok(directory===generated || directory.startsWith(generated+sep),'Release output must be inside dist');
  for(let path=directory;path!==resolve(root);path=dirname(path)) {
    if(existsSync(path))assert.ok(lstatSync(path).isDirectory() && !lstatSync(path).isSymbolicLink(),'Linked or invalid release directory');
  }
  if(!create)assert.ok(existsSync(directory),'Release directory is missing');
  return directory;
}
export function readRegular(path, maximum=128*1024*1024) {
  const stat=lstatSync(path);
  assert.ok(stat.isFile() && !stat.isSymbolicLink() && stat.size>0 && stat.size<=maximum,'Empty, linked or oversized release file');
  return readFileSync(path);
}
export function assetName(identity,target) { return `fls-go_${identity.version}_${target.id}.${target.format}`; }
export function ldflags(identity) { return `-X fls-go/internal/buildinfo.Version=${identity.version} -X fls-go/internal/buildinfo.Commit=${identity.commit} -X fls-go/internal/buildinfo.BuildTime=${identity.build_time}`; }
export function writeExclusive(path, data) {
  if (existsSync(path)) { assert.equal(sha256(readRegular(path)),sha256(data),'Refusing to overwrite different release asset: '+path); return; }
  const temporary=path+`.tmp-${process.pid}`;
  writeFileSync(temporary,data,{flag:'wx',mode:0o644});
  try {
    const file=openSync(temporary,'r+'); try { fsyncSync(file); } finally { closeSync(file); }
    // COPYFILE_EXCL also works on hosts that disallow hard links. Interrupted
    // output cannot pass verification and is never overwritten on a retry.
    copyFileSync(temporary,path,constants.COPYFILE_EXCL);
    const output=openSync(path,'r+'); try { fsyncSync(output); } finally { closeSync(output); }
  } finally { unlinkSync(temporary); }
}
export function inspectArchive(root, archive, webDist, go) {
  return JSON.parse(command(go,['run','./packaging/archive','inspect','--archive',archive,'--web-dist',webDist],{cwd:root}));
}
export function githubOutputs(values) {
  if(!process.env.GITHUB_OUTPUT)return;
  let output='';
  for(const [key,value] of Object.entries(values)) {
    assert.ok(/^[a-z_]+$/.test(key),'Unsafe workflow output name');
    const text=String(value);assert.ok(!text.includes('\0'),'Unsafe workflow output value');
    const delimiter='FLS_GO_'+randomBytes(16).toString('hex');
    output+=`${key}<<${delimiter}\n${text}\n${delimiter}\n`;
  }
  appendFileSync(process.env.GITHUB_OUTPUT,output);
}
