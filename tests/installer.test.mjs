import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createHash } from 'node:crypto';
import { spawnSync, execFileSync } from 'node:child_process';
import { accessSync, constants, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const script = fileURLToPath(new URL('../scripts/install.sh', import.meta.url));
const linux = (name, fn) => test(name, { skip: process.platform === 'win32' ? 'Linux shell installer' : false }, fn);
const quote = value => `'${value.replaceAll("'", "'\\''")}'`;

function fixture(t, { version = '0.1.0-dev.15', cpu = 'x86_64', linked = false, termux = false } = {}) {
  const root = mkdtempSync(join(tmpdir(), 'fls-installer-test-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const home = join(root, 'home with spaces'), bin = join(root, 'tools'), downloads = join(root, 'downloads');
  for (const dir of [home, bin, downloads]) mkdirSync(dir);
  const target = termux ? 'termux_arm64' : cpu === 'aarch64' ? 'linux_arm64' : 'linux_amd64';
  const packageName = `fls-go_${version}_${target}`, archive = `${packageName}.tar.gz`;
  const packageDir = join(root, packageName);
  mkdirSync(packageDir);
  const managerSource = `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(root, 'manager.mjs'))} "$@"\n`;
  writeFileSync(join(root, 'manager.mjs'), `import { writeFileSync } from 'node:fs';\nwriteFileSync(process.env.CALLS, JSON.stringify({args:process.argv.slice(2),cwd:process.cwd(),bin:process.env.FLS_GO_BIN_DIR}));\nconsole.log(JSON.stringify({state:'succeeded',retained_data:true}));\nprocess.exit(Number(process.env.MANAGER_EXIT ?? 0));\n`);
  const manager = join(packageDir, 'fls-goctl');
  if (linked) symlinkSync(join(root, 'outside'), manager);
  else writeFileSync(manager, managerSource, { mode: 0o700 });
  execFileSync('tar', ['-czf', join(root, archive), '-C', root, `${packageName}/fls-goctl`]);
  const digest = createHash('sha256').update(readFileSync(join(root, archive))).digest('hex');
  writeFileSync(join(root, 'SHA256SUMS'), `${digest}  ${archive}\n`);
  writeFileSync(join(root, 'release.json'), JSON.stringify([{ draft: false, prerelease: true, tag_name: `v${version}` }]));
  writeFileSync(join(bin, 'uname'), '#!/bin/sh\ncase "$1" in -s) printf "%s\\n" "${FAKE_OS:-Linux}" ;; -m) printf "%s\\n" "$FAKE_CPU" ;; -o) printf "%s\\n" "${FAKE_ENV:-GNU/Linux}" ;; *) exit 1 ;; esac\n', { mode: 0o700 });
  writeFileSync(join(bin, 'id'), '#!/bin/sh\nprintf "%s\\n" "${FAKE_UID:-1000}"\n', { mode: 0o700 });
  writeFileSync(join(root, 'curl.mjs'), `import { appendFileSync, copyFileSync } from 'node:fs';\nimport { join } from 'node:path';\nconst args=process.argv.slice(2), url=args.at(-1);\nappendFileSync(process.env.DOWNLOADS,url+'\\n');\nif(!args.includes('--fail')||!args.includes('--proto')||!args.includes('=https'))process.exit(90);\nif(process.env.DOWNLOAD_EXIT)process.exit(Number(process.env.DOWNLOAD_EXIT));\nconst name=url.includes('/releases?')?'release.json':url.split('/').at(-1);\ncopyFileSync(join(process.env.FIXTURE,name),args[args.indexOf('--output')+1]);\n`);
  writeFileSync(join(bin, 'curl'), `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(root, 'curl.mjs'))} "$@"\n`, { mode: 0o700 });
  writeFileSync(join(root, 'jq.mjs'), "import { readFileSync } from 'node:fs';\nconst value=JSON.parse(readFileSync(process.argv.at(-1),'utf8'));\nif(process.argv.some(arg=>arg.includes('bin_dir'))) { if(typeof value.bin_dir==='string' && value.bin_dir.startsWith('/')) console.log(value.bin_dir); else process.exit(1); }\nelse { const release=Array.isArray(value)?value.find(item=>item.draft===false):null; if(typeof release?.tag_name==='string') console.log(release.tag_name); else process.exit(1); }\n");
  writeFileSync(join(bin, 'jq'), `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(root, 'jq.mjs'))} "$@"\n`, { mode: 0o700 });
  writeFileSync(join(bin, 'pkg'), '#!/bin/sh\nexit 0\n', { mode: 0o700 });
  const calls = join(root, 'calls.json'), requests = join(root, 'requests');
  const prefix = join(root, 'prefix');
  mkdirSync(join(prefix, 'bin'), { recursive: true });
  const env = { ...process.env, TERMUX_VERSION: '', FLS_GO_BIN_DIR: '', HOME: home, TMPDIR: downloads, PREFIX: termux ? prefix : '', FAKE_ENV: termux ? 'Android' : 'GNU/Linux', PATH: `${bin}:${termux ? prefix + '/bin:' : ''}${process.env.PATH}`, FIXTURE: root, FAKE_CPU: cpu, CALLS: calls, DOWNLOADS: requests };
  const shell = execFileSync('sh', ['-c', 'command -v sh'], { encoding: 'utf8' }).trim();
  const run = (...args) => spawnSync(shell, [script, ...args], { env, encoding: 'utf8', timeout: 10000 });
  const recorded = () => JSON.parse(readFileSync(calls, 'utf8'));
  const clean = () => assert.deepEqual(readdirSync(downloads), [], 'Private download directory must be cleaned');
  return { root, home, bin, prefix, shell, env, calls, requests, archive, digest, run, recorded, clean, managerSource };
}

linux('fixed-version install verifies archive, uses user/no-start and preserves quoted paths', t => {
  const f = fixture(t), data = join(f.home, 'custom data');
  const result = f.run('install', '--version', 'v0.1.0-dev.15', '--data-dir', data);
  assert.equal(result.status, 0, result.stderr);
  const { args, cwd } = f.recorded();
  assert.equal(args[0], 'install');
  for (const flag of ['--user', '--archive', '--checksums', '--no-start', '--json']) assert.ok(args.includes(flag));
  assert.equal(args[args.indexOf('--data-dir') + 1], data);
  assert.ok(cwd.startsWith(join(f.root, 'downloads')));
  assert.ok(!args.includes('--yes'));
  assert.equal(readFileSync(f.requests, 'utf8').trim().split('\n').length, 2);
  assert.match(result.stdout, /Service remains stopped/);
  f.clean();
});

linux('arm64 and latest include public prereleases without using releases/latest', t => {
  const f = fixture(t, { cpu: 'aarch64' });
  const result = f.run('install');
  assert.equal(result.status, 0, result.stderr);
  assert.match(readFileSync(f.requests, 'utf8'), /releases\?per_page=100/);
  assert.match(f.recorded().args.join(' '), /linux_arm64/);
  f.clean();
});

linux('update requires confirmation and propagates manager failure without a success message', t => {
  const f = fixture(t);
  assert.notEqual(f.run('update', '--version', '0.1.0-dev.15').status, 0);
  f.env.MANAGER_EXIT = '6';
  const result = f.run('update', '--yes', '--version', '0.1.0-dev.15');
  assert.equal(result.status, 6);
  assert.equal(f.recorded().args[0], 'update');
  assert.ok(f.recorded().args.includes('--yes'));
  assert.doesNotMatch(result.stdout, /Service remains stopped/);
  f.clean();
});

linux('uninstall is offline, confirmed, outside installation root and does not purge data', t => {
  const f = fixture(t), installed = join(f.home, '.local/bin/fls-goctl');
  mkdirSync(dirname(installed), { recursive: true });
  writeFileSync(installed, f.managerSource, { mode: 0o700 });
  assert.notEqual(f.run('uninstall').status, 0);
  const result = f.run('uninstall', '--yes', '--data-dir', join(f.home, 'data'));
  assert.equal(result.status, 0, result.stderr);
  const args = f.recorded().args;
  assert.equal(args[0], 'uninstall');
  assert.ok(args.includes('--yes') && args.includes('--no-start'));
  assert.ok(!args.includes('--purge-data') && !args.includes('--archive'));
  assert.ok(!readdirSync(f.root).includes('requests'));
  f.clean();
});

linux('bad, missing, duplicate or path-traversal checksum entries never execute the manager', t => {
  for (const sums of [f => `${'0'.repeat(64)}  ${f.archive}\n`, () => '', f => `${f.digest}  ${f.archive}\n${f.digest}  ${f.archive}\n`, f => `${f.digest}  ../${f.archive}\n`, f => `bad  ${f.archive}\n`]) {
    const f = fixture(t);
    writeFileSync(join(f.root, 'SHA256SUMS'), sums(f));
    assert.notEqual(f.run('install', '--version', '0.1.0-dev.15').status, 0);
    assert.ok(!readdirSync(f.root).includes('calls.json'));
    f.clean();
  }
});

linux('download failure and linked manager are rejected and cleaned', t => {
  const f = fixture(t);
  f.env.DOWNLOAD_EXIT = '22';
  assert.equal(f.run('install', '--version', '0.1.0-dev.15').status, 22);
  assert.ok(!readdirSync(f.root).includes('calls.json'));
  f.clean();
  const linked = fixture(t, { linked: true });
  assert.notEqual(linked.run('install', '--version', '0.1.0-dev.15').status, 0);
  assert.ok(!readdirSync(linked.root).includes('calls.json'));
  linked.clean();
});

linux('invalid versions, options and relative data directories are rejected before downloading', t => {
  const f = fixture(t);
  for (const args of [['--version', '../bad'], ['--version', '1.2.3\nv1.2.4'], ['--version'], ['--version', ''], ['--data-dir', 'relative'], ['--purge-data'], ['--system'], ['unknown']]) {
    assert.notEqual(f.run(...args).status, 0, args.join(' '));
    f.clean();
  }
  assert.ok(!readdirSync(f.root).includes('requests'));
  assert.equal(f.run('--help').status, 0);
});

linux('Android without Termux PREFIX, unsupported OS and CPU never execute a Linux package', t => {
  const f = fixture(t);
  for (const variables of [{ FAKE_ENV: 'Android' }, { FAKE_OS: 'Darwin' }, { FAKE_CPU: 'armv7l' }]) {
    const result = spawnSync('sh', [script, 'install', '--version', '0.1.0-dev.15'], { env: { ...f.env, ...variables }, encoding: 'utf8' });
    assert.notEqual(result.status, 0);
  }
  assert.ok(!readdirSync(f.root).includes('requests') && !readdirSync(f.root).includes('calls.json'));
  f.clean();
});

linux('Termux downloads only the native Android package and installs fls-go in PREFIX/bin', t => {
  const f = fixture(t, { termux: true, cpu: 'aarch64' });
  const result = f.run('install');
  assert.equal(result.status, 0, result.stderr);
  assert.equal(f.recorded().bin, join(f.prefix, 'bin'));
  assert.match(readFileSync(f.requests, 'utf8'), /termux_arm64\.tar\.gz/);
  assert.doesNotMatch(readFileSync(f.requests, 'utf8'), /linux_arm64/);
  assert.ok(!readdirSync(f.home).includes('.profile'));
  f.clean();
});

linux('legacy root-shell Termux_HOME and TERMUX_PREFIX are accepted', t => {
  const f = fixture(t, { termux: true, cpu: 'aarch64' });
  const rootHome = join(f.root, 'root-shell-home');
  const rootPrefix = join(f.root, 'root-shell-prefix');
  mkdirSync(rootHome, { recursive: true });
  mkdirSync(join(rootPrefix, 'bin'), { recursive: true });
  const env = { ...f.env, HOME: '/data/adb', PREFIX: '', TERMUX_HOME: rootHome, TERMUX_PREFIX: rootPrefix };
  const result = spawnSync(f.shell, [script, 'install', '--version', '0.1.0-dev.15'], { env, encoding: 'utf8', timeout: 10000 });
  assert.equal(result.status, 0, result.stderr);
  assert.equal(JSON.parse(readFileSync(f.calls, 'utf8')).bin, join(rootPrefix, 'bin'));
  assert.match(readFileSync(f.requests, 'utf8'), /termux_arm64\.tar\.gz/);
  f.clean();
});

linux('Linux user PATH fallback is safe, effective and idempotent in new shells', t => {
  const f = fixture(t);
  for (let i = 0; i < 2; i++) assert.equal(f.run('install', '--version', '0.1.0-dev.15').status, 0);
  assert.equal(f.recorded().bin, join(f.home, '.local/bin'));
  for (const name of ['.profile', '.bashrc', '.zshrc']) {
    const profile = readFileSync(join(f.home, name), 'utf8');
    assert.equal(profile.match(/# fls-go PATH/g)?.length, 1);
    const result = spawnSync(f.shell, ['-c', '. "$HOME/' + name + '"; printf "%s" "$PATH"'], { env: f.env, encoding: 'utf8' });
    assert.equal(result.status, 0, result.stderr);
    assert.ok(result.stdout.startsWith(join(f.home, '.local/bin') + ':'));
  }
  const userBin = join(f.home, 'bin'); mkdirSync(userBin);
  f.env.PATH = `${userBin}:${f.env.PATH}`;
  assert.equal(f.run('install', '--version', '0.1.0-dev.15').status, 0);
  assert.equal(f.recorded().bin, userBin);
  f.clean();
});

linux('Linux root prefers a writable /usr/local/bin and configures it when absent from PATH', t => {
  try { accessSync('/usr/local/bin', constants.W_OK); } catch (error) {
    if (process.env.FLS_REQUIRE_ROOT_PATH_TEST === '1') throw error;
    t.skip('No writable /usr/local/bin on this host'); return;
  }
  const f = fixture(t);f.env.FAKE_UID = '0';
  f.env.PATH = f.env.PATH.split(':').filter(path => path !== '/usr/local/bin').join(':');
  const result = f.run('install', '--version', '0.1.0-dev.15');
  assert.equal(result.status, 0, result.stderr);assert.equal(f.recorded().bin, '/usr/local/bin');
  const profile = spawnSync(f.shell, ['-c', '. "$HOME/.profile"; printf "%s" "$PATH"'], { env: f.env, encoding: 'utf8' });
  assert.equal(profile.status, 0, profile.stderr);assert.ok(profile.stdout.startsWith('/usr/local/bin:'));
  f.clean();
});

linux('latest skips drafts and rejects empty release metadata without executing a package', t => {
  const f = fixture(t);
  writeFileSync(join(f.root, 'release.json'), JSON.stringify([{draft:true,tag_name:'v9.0.0'}, {draft:false,tag_name:'v0.1.0-dev.15'}]));
  assert.equal(f.run('install').status, 0);f.clean();
  rmSync(f.calls);writeFileSync(join(f.root, 'release.json'), '[]');
  assert.notEqual(f.run('update', '--yes').status, 0);assert.ok(!readdirSync(f.root).includes('calls.json'));f.clean();
});

linux('update without a version resolves latest and preserves the recorded bin/data binding', t => {
  const f = fixture(t), installedBin = join(f.home, 'old bin'); mkdirSync(installedBin);
  const stateDir = join(f.home, '.local/lib/fls-go'); mkdirSync(stateDir, { recursive: true });
  writeFileSync(join(stateDir, 'installation.json'), JSON.stringify({ bin_dir: installedBin, data_dir: join(f.home, 'old data') }));
  f.env.PATH = `${installedBin}:${f.env.PATH}`;
  const result = f.run('update', '--yes');
  assert.equal(result.status, 0, result.stderr);
  assert.equal(f.recorded().bin, installedBin);
  assert.ok(!f.recorded().args.includes('--data-dir'), 'Manager must retain its recorded data path');
  assert.match(readFileSync(f.requests, 'utf8'), /releases\?per_page=100/);
  f.env.FLS_GO_BIN_DIR = join(f.home, 'new bin');
  assert.notEqual(f.run('update', '--yes').status, 0);
  f.clean();
});

function missingTools(f, missing, packageManager) {
  for (const name of ['sh', 'tar', 'gzip', 'sha256sum', 'awk', 'jq', 'mktemp', 'chmod', 'rm', 'env']) {
    const actual = execFileSync('sh', ['-c', `command -v ${name}`], { encoding: 'utf8' }).trim();
    if (!missing.includes(name)) symlinkSync(actual, join(f.bin, name));
  }
  if (missing.includes('curl')) rmSync(join(f.bin, 'curl'));
  if (missing.includes('jq')) rmSync(join(f.bin, 'jq'));
  writeFileSync(join(f.root, 'packages.mjs'), `import {appendFileSync,symlinkSync,writeFileSync} from 'node:fs';\nappendFileSync(process.env.PACKAGE_CALLS,JSON.stringify(process.argv.slice(2))+'\\n');\nif(process.env.PACKAGE_EXIT)process.exit(Number(process.env.PACKAGE_EXIT));\nif(process.argv.includes('install')||process.argv.includes('add')||process.argv.includes('-S'))for(const [name,actual] of Object.entries(JSON.parse(process.env.MISSING_TOOLS))) {if(name==='curl')writeFileSync(process.env.TOOLS+'/'+name,process.env.CURL_SHIM,{mode:448});else symlinkSync(actual,process.env.TOOLS+'/'+name);}\n`);
  writeFileSync(join(f.bin, packageManager), `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(f.root, 'packages.mjs'))} "$@"\n`, { mode: 0o700 });
  Object.assign(f.env, { PATH: f.bin, FAKE_UID: '0', TOOLS: f.bin, PACKAGE_CALLS: join(f.root, 'packages.log'), MISSING_TOOLS: JSON.stringify(Object.fromEntries(missing.map(name => [name, name === 'curl' ? '' : execFileSync('sh', ['-c', `command -v ${name}`], { encoding: 'utf8' }).trim()]))), CURL_SHIM: `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(f.root, 'curl.mjs'))} "$@"\n` });
  if (f.env.FAKE_ENV === 'Android') f.env.PATH += ':' + join(f.prefix, 'bin');
  else f.env.FLS_GO_BIN_DIR = f.bin;
}

linux('missing dependencies are detected and installed for apt, dnf, yum, apk, pacman, zypper and Termux', t => {
  for (const manager of ['apt-get', 'dnf', 'yum', 'apk', 'pacman', 'zypper', 'pkg']) {
    const f = fixture(t, manager === 'pkg' ? { termux: true, cpu: 'aarch64' } : {});
    missingTools(f, ['curl', 'tar', 'gzip', 'sha256sum', 'awk', 'jq'], manager);
    const result = f.run('install');
    assert.equal(result.status, 0, manager + ': ' + result.stderr);
    const calls = readFileSync(f.env.PACKAGE_CALLS, 'utf8');
    for (const name of ['curl', 'ca-certificates', 'tar', 'gzip', 'coreutils', 'gawk', 'jq']) assert.ok(calls.includes(name), name);
    assert.ok(!calls.includes('upgrade'));
    f.clean();
  }
});

linux('a recorded path outside current PATH is restored without shell injection', t => {
  const f = fixture(t), installedBin = join(f.home, "old ' bin $(false)"); mkdirSync(installedBin);
  const stateDir = join(f.home, '.local/lib/fls-go'); mkdirSync(stateDir, { recursive: true });
  writeFileSync(join(stateDir, 'installation.json'), JSON.stringify({ bin_dir: installedBin }));
  const result = f.run('update', '--yes');
  assert.equal(result.status, 0, result.stderr);
  assert.equal(f.recorded().bin, installedBin);
  const profile = spawnSync(f.shell, ['-c', '. "$HOME/.profile"; printf "%s" "$PATH"'], { env: f.env, encoding: 'utf8' });
  assert.equal(profile.status, 0, profile.stderr);
  assert.ok(profile.stdout.startsWith(installedBin + ':'), profile.stdout);
  f.clean();
});

linux('linked shell profiles are rejected before downloading or changing an installation', t => {
  const f = fixture(t), outside = join(f.root, 'outside-profile');
  writeFileSync(outside, 'original configuration\n');symlinkSync(outside, join(f.home, '.profile'));
  assert.notEqual(f.run('install').status, 0);
  assert.equal(readFileSync(outside, 'utf8'), 'original configuration\n');
  assert.ok(!readdirSync(f.root).includes('requests') && !readdirSync(f.root).includes('calls.json'));
  f.clean();
});

linux('dependency installation failure prevents downloads and non-root Linux uses sudo', t => {
  const f = fixture(t); missingTools(f, ['jq'], 'apt-get');
  f.env.PACKAGE_EXIT = '1';
  assert.notEqual(f.run('install').status, 0);
  assert.ok(!readdirSync(f.root).includes('requests'));
  delete f.env.PACKAGE_EXIT;
  f.env.FAKE_UID = '1000';
  assert.notEqual(f.run('install').status, 0);
  writeFileSync(join(f.bin, 'sudo'), '#!/bin/sh\nexec "$@"\n', { mode: 0o700 });
  assert.equal(f.run('install').status, 0);
  f.clean();
});

linux('root install on systemd auto-starts service with random initial password and prints credentials', t => {
  const f = fixture(t)
  f.env.FAKE_UID = '0'
  const runtimeDir = join(f.root, 'run-systemd')
  const unitDir = join(f.root, 'etc-systemd')
  const binReal = join(f.home, '.local/bin')
  mkdirSync(runtimeDir, { recursive: true })
  // Mock systemctl calls
  writeFileSync(join(f.bin, 'systemctl'), `#!/bin/sh\nprintf '%s\\n' "$@" >> ${quote(join(f.root, 'systemctl.log'))}\nif [ "$1" = restart ] || [ "$1" = start ]; then\n  mkdir -p ${quote(join(f.home, 'fls-data'))}\n  printf '{"username":"admin","password":"GeneratedPass12345"}\\n' > ${quote(join(f.home, 'fls-data/initial-credentials.json'))}\nfi\nexit 0\n`, { mode: 0o700 })
  Object.assign(f.env, {
    FLS_GO_SYSTEMD_DIR: unitDir,
    FLS_GO_SYSTEMD_RUNTIME_DIR: runtimeDir,
    FLS_GO_BIN_DIR: binReal,
  })
  const result = f.run('install', '--version', 'v0.1.0-dev.15', '--listen', '0.0.0.0:5700')
  assert.equal(result.status, 0, result.stderr)
  const unit = readFileSync(join(unitDir, 'fls-go.service'), 'utf8')
  assert.match(unit, /--listen 0\.0\.0\.0:5700/)
  assert.ok(unit.includes(`ExecStart=${f.home}/.local/lib/fls-go/current/fls-go serve`))
  assert.match(result.stdout, /fls-go service is running/)
  assert.match(result.stdout, /Username: admin/)
  assert.match(result.stdout, /Password: GeneratedPass12345/)
  const calls = readFileSync(join(f.root, 'systemctl.log'), 'utf8')
  assert.ok(calls.includes('enable'))
  assert.ok(calls.includes('restart'))
  f.clean()
})

linux('install --no-start keeps service stopped even on root systemd', t => {
  const f = fixture(t)
  f.env.FAKE_UID = '0'
  const runtimeDir = join(f.root, 'run-systemd')
  const unitDir = join(f.root, 'etc-systemd')
  mkdirSync(runtimeDir, { recursive: true })
  writeFileSync(join(f.bin, 'systemctl'), '#!/bin/sh\nexit 99\n', { mode: 0o700 })
  Object.assign(f.env, { FLS_GO_SYSTEMD_DIR: unitDir, FLS_GO_SYSTEMD_RUNTIME_DIR: runtimeDir })
  const result = f.run('install', '--version', 'v0.1.0-dev.15', '--no-start')
  assert.equal(result.status, 0, result.stderr)
  assert.match(result.stdout, /Service remains stopped/)
})
