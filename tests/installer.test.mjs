import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createHash } from 'node:crypto';
import { spawnSync, execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const script = fileURLToPath(new URL('../scripts/install.sh', import.meta.url));
const psScript = fileURLToPath(new URL('../scripts/install.ps1', import.meta.url));
const linux = (name, fn) => test(name, { skip: process.platform === 'win32' && 'Linux shell installer' }, fn);
const quote = value => `'${value.replaceAll("'", "'\\''")}'`;
const commit = '0123456789abcdef0123456789abcdef01234567';
const instance = '123456789abcdeff123456789abcdeff';
const first = '1.2.3', second = '1.2.4';
const read = path => readFileSync(path, 'utf8');
const json = path => JSON.parse(read(path));
const sha = path => createHash('sha256').update(readFileSync(path)).digest('hex');

function fixture(t, { cpu = 'x86_64', termux = false, systemd = false } = {}) {
  const root = mkdtempSync(join(tmpdir(), 'fls-installer-test-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const home = join(root, 'home with spaces'), tools = join(root, 'tools'), downloads = join(root, 'downloads');
  for (const dir of [home, tools, downloads]) mkdirSync(dir);
  const prefix = join(root, 'termux'), data = join(home, 'fls-data'), rootDir = join(home, '.local/lib/fls-go');
  const bin = termux ? join(prefix, 'bin') : join(home, '.local/bin');
  if (termux) mkdirSync(bin, { recursive: true });
  const target = termux ? 'termux_arm64' : cpu === 'aarch64' ? 'linux_arm64' : 'linux_amd64';
  const platform = termux ? 'android_arm64' : target;
  function shim(name, text) { writeFileSync(join(tools, name), '#!/bin/sh\n'+text, { mode: 0o700 }); }
  function nodeShim(name, text) {
    const path = join(root, name+'.mjs'); writeFileSync(path, text);
    shim(name, `exec ${quote(process.execPath)} ${quote(path)} "$@"\n`);
  }
  shim('uname', 'case "$1" in -s) printf "%s\\n" "$FAKE_OS" ;; -m) printf "%s\\n" "$FAKE_CPU" ;; -o) printf "%s\\n" "$FAKE_ENV" ;; *) exit 1 ;; esac\n');
  shim('id', 'printf "%s\\n" "$FAKE_UID"\n');
  shim('sleep', 'exit 0\n'); // Make readiness timeouts deterministic in the systemd fixture.
  nodeShim('curl', `
    import { appendFileSync, copyFileSync, readFileSync, writeFileSync } from 'node:fs';
    import { join } from 'node:path';
    const args=process.argv.slice(2), url=args.at(-1), home=process.env.FIXTURE;
    appendFileSync(join(home,'requests'),(args.includes('--range')?'PROBE ':'')+url+'\\n');
    if (url.endsWith('/healthz')) {
      if (process.env.HEALTH_URL && url !== process.env.HEALTH_URL) process.exit(22);
      const state=JSON.parse(readFileSync(join(home,'active.json'),'utf8'));
      const bad = state.version===process.env.UNHEALTHY;
      console.log(JSON.stringify({ok:true,data:{status:'ok',version:bad?'0.0.0':state.version,commit:'${commit}',instance_id:'${instance}'}}));
    } else {
      if(!args.includes('--fail')||!args.includes('--proto')||!args.includes('=https'))process.exit(90);
      if(process.env.DOWNLOAD_EXIT)process.exit(Number(process.env.DOWNLOAD_EXIT));
      const out = args[args.indexOf('--output')+1];
      const host = url.slice(8).split('/')[0];
      const direct = ['github.com','raw.githubusercontent.com','api.github.com','objects.githubusercontent.com','codeload.github.com'].includes(host);
      if (process.env.FL_CONTAINER_HANG && url.includes(process.env.FL_CONTAINER_HANG)) process.exit(28);
      if (!direct) {
        if ((process.env.FL_FAIL_MIRRORS||'').split(' ').includes(host)) process.exit(22);
        if ((process.env.FL_CORRUPT_MIRRORS||'').split(' ').includes(host)) { writeFileSync(out,'corrupted mirror payload'); process.exit(0); }
      }
      const name = url.endsWith('/releases/latest')?'release.json':url.split('/').slice(-2).join('/');
      copyFileSync(join(home,name),out);
    }
  `);
  const manager = join(root, 'manager.mjs');
  writeFileSync(manager, `
    import { appendFileSync, existsSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
    import { dirname, join } from 'node:path';
    const [version, variant, platform, source, command, ...args] = process.argv.slice(2);
    const id={version,platform,commit:'${commit}'};
    if(command==='version'){console.log(args.includes('--json')?JSON.stringify(id):version);process.exit()}
    if(command==='proot'){
      const action=args[0];
      if(action==='runtime-status'){console.log(JSON.stringify({state:process.env.PROOT_STATE||'missing'}));process.exit()}
      if(action==='unpack-runtime'){const destination=args[args.indexOf('--destination')+1];mkdirSync(join(destination,'bin'),{recursive:true});writeFileSync(join(destination,'manifest.json'),JSON.stringify({format_version:2,architecture:args[args.indexOf('--architecture')+1]}));console.log(JSON.stringify({state:'unpacked'}));process.exit()}
      if(action==='install-runtime'){const source=args[args.indexOf('--source-dir')+1];appendFileSync(join(process.env.FIXTURE,'calls'),JSON.stringify({command:'proot-install',args,version,platform,source:!!source&&existsSync(join(source,'manifest.json'))})+'\\n');if(!existsSync(join(source,'manifest.json')))process.exit(5);console.log(JSON.stringify({state:'installed'}));process.exit()}
      process.exit(7)
    }
    if(command==='help'){console.log('fls-go serve [--local]');process.exit()}
    if(command==='serve'){process.exit(1)}
    const root = join(process.env.HOME,'.local/lib/fls-go'), path = join(root,'installation.json'), current = join(root,'current');
    const old = existsSync(path)?JSON.parse(readFileSync(path,'utf8')):null;
    const data = args.includes('--data-dir')?args[args.indexOf('--data-dir')+1]:(old?.data_dir??join(process.env.HOME,'fls-data'));
    const bin=process.env.FLS_GO_BIN_DIR, entry=join(bin,'fls-go'), image=join(current,'fls-go');
    appendFileSync(join(process.env.FIXTURE,'calls'),JSON.stringify({command,args,version,data,bin})+'\\n');
    if (process.env.MANAGER_EXIT && !args.includes('--dry-run')) process.exit(Number(process.env.MANAGER_EXIT));
    if (command==='update' && (!old?.current || version===old.current.version)) process.exit(3);
    if (!args.includes('--dry-run')) {
      if (command==='uninstall') { rmSync(entry,{force:true}); rmSync(current,{recursive:true,force:true}); old.current=null; writeFileSync(path,JSON.stringify(old)); }
      else {
        mkdirSync(data,{recursive:true}); mkdirSync(current,{recursive:true}); mkdirSync(bin,{recursive:true});
        writeFileSync(image,readFileSync(source),{mode:0o755});
        if (!existsSync(entry)) symlinkSync(image,entry);
        writeFileSync(path,JSON.stringify({bin_dir:bin,data_dir:data,current:{version}}));
      }
    }
    console.log(JSON.stringify({state:'success',version,data_dir:data,retained_data:true}));
  `);
  if (systemd) nodeShim('systemctl', `
    import { execFileSync } from 'node:child_process';
    import { appendFileSync, existsSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
    import { join } from 'node:path';
    const [cmd, arg]=process.argv.slice(2), root=process.env.FIXTURE;
    const active=join(root,'active.json'), unit=join(process.env.FLS_GO_SYSTEMD_DIR,'fls-go.service');
    appendFileSync(join(root,'systemctl.log'),[cmd,arg].join(' ')+'\\n');
    if(cmd==='is-active')process.exit(existsSync(active)?0:3);
    if(cmd==='show'){
      if(arg==='--property=LoadState')console.log(existsSync(unit)?'loaded':'not-found');
      if(arg==='--property=MainPID')console.log('0');
      if(arg==='--property=FragmentPath' && existsSync(unit))console.log(process.env.OVERRIDE_FRAGMENT || unit);
      if(arg==='--property=ExecStart' && existsSync(unit)) {
        const cmd=readFileSync(unit,'utf8').split('\\n').find(l=>l.startsWith('ExecStart=')).slice(10);
        const [image,rest]=cmd.split(' serve '), escape=s=>s.replaceAll('"','').replaceAll(' ','\\\\x20');
        const argv=rest.replace(/"[^"\\n]+"/g,escape);
        console.log(process.env.OVERRIDE_EXEC || '{ path='+escape(image)+' ; argv[]='+escape(image)+' serve '+argv+' ; ignore_errors=no ; }');
      }
      if(arg==='--property=Environment')console.log(process.env.OVERRIDE_ENV || '');
    }
    if(cmd==='stop')rmSync(active,{force:true});
    if(cmd==='start'){
      const match=readFileSync(unit,'utf8').match(/^ExecStart=(?:"([^"]+)"|(.+?)) serve /m);
      const result=JSON.parse(execFileSync(match[1]||match[2],['version','--json'],{encoding:'utf8'}));
      writeFileSync(active,JSON.stringify(result));
      if (process.env.TEST_SECRET) writeFileSync(join(process.env.TEST_DATA,'initial-credentials.json'),JSON.stringify({username:'admin',['pass'+'word']:process.env.TEST_SECRET}));
    }
  `);
  const unitDir = join(root, 'etc-systemd'), runtimeDir = join(root, 'run-systemd');
  if (systemd) mkdirSync(runtimeDir);
  const env = { ...process.env, HOME: home, TMPDIR: downloads, PREFIX: termux ? prefix : '', TERMUX_HOME: '', TERMUX_PREFIX: '',
    TERMUX_VERSION: '', FLS_GO_LISTEN: '', FLS_GO_BIN_DIR: bin, FLS_GO_SYSTEMD_DIR: unitDir, FLS_GO_SYSTEMD_RUNTIME_DIR: runtimeDir,
    FAKE_OS: 'Linux', FAKE_ENV: termux ? 'Android' : 'GNU/Linux', FAKE_CPU: cpu, FAKE_UID: systemd ? '0' : '1000',
    PATH: `${tools}:${termux ? bin+':' : ''}${process.env.PATH}`, FIXTURE: root, TEST_DATA: data };
  function release(version, { linked = false, lite = false, badPlatform = false } = {}) {
    const packageName = `fls-go_${version}_${target}`;
    const releasePath = join(root, `v${version}`), packageDir = join(releasePath, packageName);
    mkdirSync(packageDir, { recursive: true });
    const installedImage = join(packageDir, 'fls-go');
    const identity = badPlatform ? 'other' : platform;
    const shell = `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(manager)} ${version} ${lite?'lite':'full'} ${identity} ${quote(installedImage)} "$@"\n`;
    const name = packageName + (lite ? '_lite' : '.tar.gz');
    const path = join(releasePath,name), sums = join(releasePath, lite?'SHA256SUMS-lite':'SHA256SUMS');
    if (lite) writeFileSync(path, shell, { mode: 0o755 });
    else {
      if (linked) symlinkSync(join(root, 'outside'), installedImage); else writeFileSync(installedImage, shell, { mode: 0o755 });
      execFileSync('tar', ['-czf', path, '-C', releasePath, `${packageName}/fls-go`]);
    }
    writeFileSync(sums, `${sha(path)}  ${name}\n`);
    return { path, name, sums };
  }
  function container(tag = 'runtime-v1', { manifest = true, asset = 'fls-go-proot_python_arm64.tar.gz', bytes = 'synthetic python runtime archive' } = {}) {
    const dir = join(root, tag); mkdirSync(dir, { recursive: true });
    const payload = Buffer.from(asset.includes('chroot') ? bytes : 'synthetic ' + asset);
    writeFileSync(join(dir, asset), payload);
    if (manifest) writeFileSync(join(dir, 'container-manifest.json'), JSON.stringify({ format_version: 1, tag, assets: [{ name: asset, sha256: createHash('sha256').update(payload).digest('hex') }] }));
    return { dir, sha256: createHash('sha256').update(payload).digest('hex') };
  }
  function latest(version, { draft=false, prerelease=false } = {}) { writeFileSync(join(root,'release.json'), JSON.stringify({draft,prerelease,tag_name:`v${version}`})); }
  const run = (...args) => spawnSync('sh', [script, ...args], { env, encoding:'utf8', timeout: 30000 });
  const requests = () => existsSync(join(root,'requests')) ? read(join(root,'requests')).trim().split('\n') : [];
  const calls = () => existsSync(join(root,'calls')) ? read(join(root,'calls')).trim().split('\n').map(JSON.parse) : [];
  const services = () => existsSync(join(root,'systemctl.log')) ? read(join(root,'systemctl.log')).trim().split('\n') : [];
  const clean = () => assert.deepEqual(readdirSync(downloads), [], 'Private downloads cleaned');
  return { root, home, data, rootDir, bin, tools, prefix, env, release, container, latest, run, requests, calls, services, clean,
    unit:join(unitDir,'fls-go.service'), image:join(rootDir,'current/fls-go'), listen:join(data,'listen-address') };
}

linux('Default install uses the stable endpoint, verifies a native package, and persists all-interface mode', t => {
  const f=fixture(t,{cpu:'aarch64'}); f.release(first); f.latest(first);
  const result=f.run('install');
  assert.equal(result.status,0,result.stderr);
  assert.equal(read(f.listen),'0.0.0.0:5700\n');
  assert.match(result.stdout,/Service remains stopped/);
  assert.match(result.stdout,/initial-credentials\.json/);
  assert.deepEqual(f.calls().map(r=>[r.command,r.args.includes('--dry-run')]),[['install',true],['install',false]]);
  assert.ok(f.calls()[1].args.includes('--no-start') && f.calls()[1].args.includes('--user'));
  assert.match(f.requests().filter(line=>!line.startsWith('PROBE ')).join('\n'),/releases\/latest[\s\S]*SHA256SUMS[\s\S]*linux_arm64\.tar\.gz/);
  assert.equal(f.run('install').status,1,'Repeated install must not overwrite the program');
  f.clean();
});

linux('Latest refuses prereleases; a versioned prerelease install supports a custom data path and loopback port', t => {
  const f=fixture(t); f.release('1.2.4-rc.7'); f.latest('1.2.4-rc.7',{prerelease:true});
  assert.notEqual(f.run('install').status,0);
  assert.deepEqual(f.calls(),[]);
  const custom=join(f.home,'custom data');
  f.env.FLS_GO_LISTEN='0.0.0.0:5810';
  const result=f.run('install','--version','v1.2.4-rc.7','--local','--data-dir',custom);
  assert.equal(result.status,0,result.stderr);
  assert.equal(read(join(custom,'listen-address')),'127.0.0.1:5810\n');
  assert.equal(f.calls().at(-1).data,custom);
  assert.doesNotMatch(result.stdout,/serve .*--listen/,'New program reads the persisted address');
  f.clean();
});

linux('Bound data, binary path and configured listener survive an update and retained-data uninstall', t => {
  const f=fixture(t); f.release(first); f.release(second); f.latest(second);
  const data=join(f.home,'data with spaces');
  const install=f.run('install','--version',first,'--listen','127.0.0.1:5800','--data-dir',data);
  assert.equal(install.status,0,install.stderr);
  const durable=join(data,'user-data'); writeFileSync(durable,'preserve');
  const denied=f.run('update'); assert.notEqual(denied.status,0);
  const change=f.run('update','--yes','--data-dir',f.data); assert.notEqual(change.status,0);
  const update=f.run('update','--yes'); assert.equal(update.status,0,update.stderr);
  assert.equal(read(join(data,'listen-address')),'127.0.0.1:5800\n');
  assert.equal(f.calls().at(-1).command,'update');
  assert.equal(f.calls().at(-1).data,data);
  const requests=f.requests().length;
  const uninstall=f.run('uninstall','--yes'); assert.equal(uninstall.status,0,uninstall.stderr);
  assert.equal(f.requests().length,requests,'Uninstall must not download any releases');
  assert.equal(read(durable),'preserve');
  assert.equal(existsSync(f.image),false);
  assert.doesNotMatch(f.calls().at(-1).args.join(' '),/purge/);
  f.clean();
});

linux('Lite installs, updates by default as Lite, retains local configuration, and uninstalls offline', t => {
  const f=fixture(t,{termux:true,cpu:'aarch64'}); f.release(first,{lite:true}); f.release(second,{lite:true}); f.latest(second);
  const install=f.run('install','--variant','lite','--local','--version',first);
  assert.equal(install.status,0,install.stderr);
  assert.equal(read(f.listen),'127.0.0.1:5700\n');
  assert.ok(existsSync(join(f.bin,'fls-go')));
  assert.equal(existsSync(join(f.home,'.profile')),false,'Termux PREFIX/bin is already on PATH');
  const marker=join(f.data,'user-data'); writeFileSync(marker,'keep');
  const update=f.run('update','--yes'); assert.equal(update.status,0,update.stderr);
  assert.equal(execFileSync(join(f.bin,'fls-go'),['version'],{encoding:'utf8'}).trim(),second);
  assert.equal(read(f.listen),'127.0.0.1:5700\n');
  assert.match(f.requests().join('\n'),/termux_arm64_lite/);
  assert.doesNotMatch(f.requests().join('\n'),/linux_arm64|\.tar\.gz/);
  const requests=f.requests().length;
  const remove=f.run('uninstall','--yes'); assert.equal(remove.status,0,remove.stderr);
  assert.equal(f.requests().length,requests);
  assert.equal(existsSync(join(f.bin,'fls-go')),false);
  assert.equal(existsSync(f.rootDir),false,'Empty Lite program directories must not block a full install');
  assert.equal(read(marker),'keep');
  assert.equal(read(f.listen),'127.0.0.1:5700\n');
  f.clean();
});

linux('Wrong, missing, duplicate, and path-traversal checksums cannot install a binary', t => {
  for (const invalid of [p=>`${'0'.repeat(64)}  ${p.name}\n`, ()=>'', p=>`${sha(p.path)}  ${p.name}\n`.repeat(2), p=>`${sha(p.path)}  ../${p.name}\n`, p=>`bad  ${p.name}\n`]) {
    const f=fixture(t); const pkg=f.release(first);
    writeFileSync(pkg.sums,invalid(pkg));
    assert.notEqual(f.run('install','--version',first).status,0);
    assert.deepEqual(f.calls(),[]);
    assert.equal(existsSync(f.image),false);
    f.clean();
  }
});

linux('Reject a linked manager, download failure, and wrong binary platform', t => {
  for (const options of [{linked:true},{badPlatform:true},{}]) {
    const f=fixture(t); f.release(first,options);
    if (!Object.keys(options).length) f.env.DOWNLOAD_EXIT='22';
    const result=f.run('install','--version',first);
    assert.notEqual(result.status,0);
    assert.deepEqual(f.calls(),[]);
    f.clean();
  }
});

linux('Argument and platform errors prevent release downloads', t => {
  const f=fixture(t); f.release(first);
  for (const args of [['--version','../bad'],['--version','1.2.3\nv1.2.4'],['--version',''],['--data-dir','relative'],['--listen',':0'],['--listen','0.0.0.0:5700','--local'],['--start','--no-start'],['--purge-data'],['--system'],['unknown']]) {
    assert.notEqual(f.run(...args).status,0,args.join(' '));
  }
  f.env.FAKE_ENV='Android'; assert.notEqual(f.run('install','--version',first).status,0);
  f.env.FAKE_ENV='GNU/Linux'; f.env.FAKE_CPU='armv7l'; assert.notEqual(f.run('install','--version',first).status,0);
  assert.deepEqual(f.requests(),[]);
  f.clean();
});

linux('Linux PATH fallback quotes shell metacharacters, and installer refuses linked profile writes', t => {
  const f=fixture(t); f.release(first); f.release(second);
  f.env.FLS_GO_BIN_DIR=join(f.home,"path ' $(false)");
  const outside=join(f.root,'other-profile'); writeFileSync(outside,'preserve');
  const profile=join(f.home,'.profile'); symlinkSync(outside,profile);
  assert.notEqual(f.run('install','--version',first).status,0);
  assert.equal(read(outside),'preserve'); assert.deepEqual(f.requests(),[]); rmSync(profile);
  const install=f.run('install','--version',first); assert.equal(install.status,0,install.stderr);
  const update=f.run('update','--yes','--version',second); assert.equal(update.status,0,update.stderr);
  const actual=execFileSync('sh',['-c','. "$HOME/.profile"; printf "%s" "$PATH"'],{env:f.env,encoding:'utf8'});
  assert.ok(actual.startsWith(f.env.FLS_GO_BIN_DIR+':'));
  assert.equal(read(profile).match(/# fls-go PATH/g).length,1);
});

linux('Root starts and verifies a systemd service without sharing credentials or a wildcard browser URL', t => {
  const f=fixture(t,{systemd:true});f.release(first);
  f.env.TEST_SECRET='fixture-secret-never-print';
  f.env.HEALTH_URL='http://127.0.0.1:5700/healthz';
  const result=f.run('install','--version',first);
  assert.equal(result.status,0,result.stderr);
  const unit=read(f.unit);
  assert.ok(unit.includes(`ExecStart="${f.image}" serve --data-dir "${f.data}"`));
  assert.ok(unit.includes(`Environment="HOME=${f.home}"`));
  assert.ok(unit.includes(`WorkingDirectory=${f.rootDir}\n`));
  if(spawnSync('systemd-analyze',['--version']).status===0) {
    const verify=spawnSync('systemd-analyze',['verify',f.unit],{encoding:'utf8'});
    assert.equal(verify.status,0,verify.stderr);
  }
  assert.match(result.stdout,/healthy.*http:\/\/127\.0\.0\.1:5700/);
  assert.doesNotMatch(result.stdout+result.stderr,/fixture-secret-never-print|http:\/\/0\.0\.0\.0/);
  assert.equal(json(join(f.data,'initial-credentials.json')).password,f.env.TEST_SECRET);
  assert.ok(f.services().some(line=>line.startsWith('enable')));
  assert.ok(f.requests().includes(f.env.HEALTH_URL));
  f.clean();
});

linux('Update keeps the existing systemd unit and effective drop-in port untouched', t => {
  const f=fixture(t,{systemd:true});f.release(first);f.release(second);
  assert.equal(f.run('install','--version',first).status,0);
  const original=read(f.unit);
  const dropIn=join(dirname(f.unit),'fls-go.service.d','custom.conf'); mkdirSync(dirname(dropIn));
  writeFileSync(dropIn,'[Service]\nEnvironment=FLS_GO_LISTEN=127.0.0.1:5911\n');
  f.env.OVERRIDE_ENV='FLS_GO_LISTEN=127.0.0.1:5911'; f.env.HEALTH_URL='http://127.0.0.1:5911/healthz';
  const result=f.run('update','--yes','--version',second);
  assert.equal(result.status,0,result.stderr);
  assert.match(result.stdout,/http:\/\/127\.0\.0\.1:5911/);
  assert.equal(read(f.unit),original);
  assert.equal(read(dropIn),'[Service]\nEnvironment=FLS_GO_LISTEN=127.0.0.1:5911\n');
  assert.equal(f.services().filter(line=>line.startsWith('enable')).length,1,'Updating does not rewrite the service');
  f.clean();
});

linux('A legacy systemd unit with only --data-dir keeps its former loopback default', t => {
  const f=fixture(t,{systemd:true}); f.release(first); f.release(second);
  assert.equal(f.run('install','--version',first).status,0);
  rmSync(f.listen);
  const result=f.run('update','--yes','--version',second);
  assert.equal(result.status,0,result.stderr);
  assert.equal(read(f.listen),'127.0.0.1:5700\n');
});

linux('An old unit with --listen inside ExecStart is kept and its address persisted', t => {
  const f=fixture(t,{systemd:true}); f.release(first); f.release(second);
  assert.equal(f.run('install','--version',first).status,0);
  rmSync(f.listen);
  writeFileSync(f.unit,read(f.unit).replace(' serve --data-dir ',` serve --listen 127.0.0.1:5812 --data-dir `));
  const original=read(f.unit);
  f.env.HEALTH_URL='http://127.0.0.1:5812/healthz';
  const result=f.run('update','--yes','--version',second);
  assert.equal(result.status,0,result.stderr);
  assert.equal(read(f.unit),original,'Update never rewrites the managed unit');
  assert.equal(read(f.listen),'127.0.0.1:5812\n');
  assert.match(result.stdout,/http:\/\/127\.0\.0\.1:5812/);
  f.clean();
});

linux('Do not stop or remove a service whose loaded fragment, executable or data was replaced', t => {
  const f=fixture(t,{systemd:true}); f.release(first); f.release(second);
  assert.equal(f.run('install','--version',first).status,0);
  const prior=f.services().length;
  f.env.OVERRIDE_FRAGMENT=join(f.root,'other.service');
  assert.notEqual(f.run('uninstall','--yes').status,0);
  delete f.env.OVERRIDE_FRAGMENT;
  f.env.OVERRIDE_EXEC=`{ path=/bin/false ; argv[]=${f.image} serve --data-dir ${f.data} ; }`;
  assert.notEqual(f.run('update','--version',second,'--yes').status,0);
  f.env.OVERRIDE_EXEC=`{ path=${f.image} ; argv[]=${f.image} serve --data-dir ${f.data}-other ; }`;
  assert.notEqual(f.run('uninstall','--yes').status,0);
  assert.equal(f.services().slice(prior).some(line=>line.startsWith('stop')),false);
  assert.equal(existsSync(f.image),true);
  assert.equal(existsSync(f.unit),true);
});

linux('Health failure rolls back both the program and explicit listen change, then starts the old unit', t => {
  const f=fixture(t,{systemd:true});f.release(first);f.release(second);
  assert.equal(f.run('install','--version',first,'--local').status,0);
  const original=read(f.unit), data=join(f.data,'user-data');writeFileSync(data,'preserve');
  f.env.UNHEALTHY=second;
  const update=f.run('update','--yes','--version',second,'--listen','127.0.0.1:5909');
  assert.equal(update.status,1,update.stderr);
  assert.match(update.stderr,/did not pass its health check/);
  assert.match(update.stderr,/Previous program\/configuration restored/);
  assert.equal(read(f.unit),original);
  assert.equal(read(f.listen),'127.0.0.1:5700\n');
  assert.equal(read(data),'preserve');
  assert.equal(json(join(f.root,'active.json')).version,first);
  assert.equal(json(join(f.rootDir,'installation.json')).current.version,first);
  assert.equal(execFileSync(f.image,['version'],{encoding:'utf8'}).trim(),first);
  assert.doesNotMatch(update.stdout,/update complete/);
  f.clean();
});

linux('No-start does not start on systemd, and bad downloads never interrupt an existing unit', t => {
  const f=fixture(t,{systemd:true});f.release(first);const pkg=f.release(second);
  assert.equal(f.run('install','--version',first,'--no-start').status,0);
  assert.equal(existsSync(f.unit),false);
  assert.equal(f.services().some(line=>line.startsWith('start')),false);
  const g=fixture(t,{systemd:true});g.release(first); const invalid=g.release(second);
  assert.equal(g.run('install','--version',first).status,0);
  writeFileSync(invalid.sums,read(pkg.sums).replace(sha(pkg.path),'f'.repeat(64)));
  const before=g.services().length;
  assert.notEqual(g.run('update','--yes','--version',second).status,0);
  assert.equal(g.services().slice(before).some(line=>line.startsWith('stop')),false);
  assert.equal(json(join(g.root,'active.json')).version,first);
});

const ps = process.env.FLS_GO_TEST_POWERSHELL ?? (process.platform === 'win32' ? 'powershell.exe' : 'pwsh');
const psAvailable = spawnSync(ps,['-NoLogo','-NoProfile','-Command','exit 0'],{encoding:'utf8',timeout:5000}).status === 0;

// ===== GitHub 加速源与容器下载 =====
const accelLib = fileURLToPath(new URL('../scripts/lib/github-accel.sh', import.meta.url));
const customizeScript = fileURLToPath(new URL('../packaging/android-module/files/customize.sh', import.meta.url));

linux('embedded acceleration library copies stay byte-identical with the canonical file', () => {
  const canonical = read(accelLib).replace(/\n$/, '');
  for (const file of [script, customizeScript]) {
    const match = read(file).match(/# BEGIN github-accel[^\n]*\n([\s\S]*?)\n# END github-accel/);
    assert.ok(match, `missing accel block in ${file}`);
    assert.equal(match[1], canonical, 'embedded github-accel copy drifted');
  }
});

linux('the mirror chain falls back in order for failing sources, rejects corrupted content, and stops at the first good source', t => {
  const f=fixture(t,{cpu:'aarch64'}); f.release(first); f.latest(first);
  f.env.FL_FAIL_MIRRORS='gh.monlor.com gh-proxy.com';
  f.env.FL_CORRUPT_MIRRORS='edgeone.gh-proxy.org';
  const result=f.run('install');
  assert.equal(result.status,0,result.stderr+result.stdout);
  const real=f.requests().filter(line=>!line.startsWith('PROBE '));
  assert.ok(real.some(line=>line.startsWith('https://gh-proxy.org/https://github.com/')&&line.endsWith('linux_arm64.tar.gz')), 'the clean mirror served the package');
  assert.ok(!real.some(line=>line.startsWith('https://ghproxy.net/https://github.com/')&&line.endsWith('linux_arm64.tar.gz')), 'no further sources after success');
  // sums 被 edgeone 污染后必须直连重取再解析成功。
  assert.ok(real.some(line=>line==='https://github.com/liyw0205/fls-go/releases/download/v1.2.3/SHA256SUMS'), 'direct retry for the checksums file');
  f.clean();
});

linux('FLS_GO_ACCEL=off keeps every request on the direct endpoints', t => {
  const f=fixture(t,{cpu:'aarch64'}); f.release(first); f.latest(first); f.env.FLS_GO_ACCEL='off';
  const result=f.run('install');
  assert.equal(result.status,0,result.stderr);
  const stray=f.requests().filter(line=>!line.startsWith('PROBE ')&&!/^(https:\/\/github\.com|https:\/\/api\.github\.com)/.test(line));
  assert.deepEqual(stray, [], 'accelerator prefixes must not appear when disabled');
});

linux('a first Termux install downloads the python container through the mirror chain', t => {
  const f=fixture(t,{termux:true,cpu:'aarch64'}); f.release(first,{lite:true}); f.latest(first);
  f.container();
  const result=f.run('install','--variant','lite','--local','--version',first);
  assert.equal(result.status,0,result.stderr+result.stdout);
  const real=f.requests().filter(line=>!line.startsWith('PROBE '));
  assert.ok(real.some(line=>line.includes('runtime-v1/container-manifest.json')));
  assert.ok(real.some(line=>line.includes('runtime-v1/fls-go-proot_python_arm64.tar.gz')));
  const installs=f.calls().filter(row=>row.command==='proot-install');
  assert.equal(installs.length,1);
  assert.equal(installs[0].source,true,'install-runtime must receive the verified unpacked source');
  assert.match(result.stdout,/proot 运行环境已安装（python 档）/);
});

linux('a ready Termux container is never downloaded again', t => {
  const f=fixture(t,{termux:true,cpu:'aarch64'}); f.release(first,{lite:true}); f.latest(first);
  f.env.PROOT_STATE='ready';
  const result=f.run('install','--variant','lite','--local','--version',first);
  assert.equal(result.status,0,result.stderr);
  assert.ok(!f.requests().some(line=>line.includes('runtime-v1')), 'container release untouched');
  assert.match(result.stdout,/已就绪/);
});

linux('FLS_GO_CONTAINER=skip leaves the container release untouched', t => {
  const f=fixture(t,{termux:true,cpu:'aarch64'}); f.release(first,{lite:true}); f.latest(first);
  f.env.FLS_GO_CONTAINER='skip';
  const result=f.run('install','--variant','lite','--local','--version',first);
  assert.equal(result.status,0,result.stderr);
  assert.ok(!f.requests().some(line=>line.includes('runtime-v1')));
});

linux('a failed container download keeps the installed binary working', t => {
  const f=fixture(t,{termux:true,cpu:'aarch64'}); f.release(first,{lite:true}); f.latest(first);
  f.container();
  f.env.FL_CONTAINER_HANG='runtime-v1';
  const result=f.run('install','--variant','lite','--local','--version',first);
  assert.equal(result.status,0,result.stderr);
  assert.match(result.stdout,/fls-go 1\.2\.3 .* install complete\./);
  assert.match(result.stderr,/容器下载或安装未完成/);
});
