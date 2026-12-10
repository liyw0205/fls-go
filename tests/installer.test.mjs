import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createHash } from 'node:crypto';
import { spawnSync, execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const script = fileURLToPath(new URL('../scripts/install.sh', import.meta.url));
const linux = (name, fn) => test(name, { skip: process.platform === 'win32' ? 'Linux shell installer' : false }, fn);
const quote = value => `'${value.replaceAll("'", "'\\''")}'`;

function fixture(t, { version = '0.1.0-dev.15', cpu = 'x86_64', linked = false } = {}) {
  const root = mkdtempSync(join(tmpdir(), 'fls-installer-test-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const home = join(root, 'home with spaces'), bin = join(root, 'tools'), downloads = join(root, 'downloads');
  for (const dir of [home, bin, downloads]) mkdirSync(dir);
  const target = cpu === 'aarch64' ? 'linux_arm64' : 'linux_amd64';
  const packageName = `fls-go_${version}_${target}`, archive = `${packageName}.tar.gz`;
  const packageDir = join(root, packageName);
  mkdirSync(packageDir);
  const managerSource = `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(root, 'manager.mjs'))} "$@"\n`;
  writeFileSync(join(root, 'manager.mjs'), `import { writeFileSync } from 'node:fs';\nwriteFileSync(process.env.CALLS, JSON.stringify({args:process.argv.slice(2),cwd:process.cwd()}));\nconsole.log(JSON.stringify({state:'succeeded',retained_data:true}));\nprocess.exit(Number(process.env.MANAGER_EXIT ?? 0));\n`);
  const manager = join(packageDir, 'fls-goctl');
  if (linked) symlinkSync(join(root, 'outside'), manager);
  else writeFileSync(manager, managerSource, { mode: 0o700 });
  execFileSync('tar', ['-czf', join(root, archive), '-C', root, `${packageName}/fls-goctl`]);
  const digest = createHash('sha256').update(readFileSync(join(root, archive))).digest('hex');
  writeFileSync(join(root, 'SHA256SUMS'), `${digest}  ${archive}\n`);
  writeFileSync(join(root, 'release.json'), JSON.stringify([{ draft: false, prerelease: true, tag_name: `v${version}` }]));
  writeFileSync(join(bin, 'uname'), '#!/bin/sh\ncase "$1" in -s) printf "%s\\n" "${FAKE_OS:-Linux}" ;; -m) printf "%s\\n" "$FAKE_CPU" ;; -o) printf "%s\\n" "${FAKE_ENV:-GNU/Linux}" ;; *) exit 1 ;; esac\n', { mode: 0o700 });
  writeFileSync(join(root, 'curl.mjs'), `import { appendFileSync, copyFileSync } from 'node:fs';\nimport { join } from 'node:path';\nconst args=process.argv.slice(2), url=args.at(-1);\nappendFileSync(process.env.DOWNLOADS,url+'\\n');\nif(!args.includes('--fail')||!args.includes('--proto')||!args.includes('=https'))process.exit(90);\nif(process.env.DOWNLOAD_EXIT)process.exit(Number(process.env.DOWNLOAD_EXIT));\nconst name=url.includes('/releases?')?'release.json':url.split('/').at(-1);\ncopyFileSync(join(process.env.FIXTURE,name),args[args.indexOf('--output')+1]);\n`);
  writeFileSync(join(bin, 'curl'), `#!/bin/sh\nexec ${quote(process.execPath)} ${quote(join(root, 'curl.mjs'))} "$@"\n`, { mode: 0o700 });
  const calls = join(root, 'calls.json'), requests = join(root, 'requests');
  const env = { ...process.env, HOME: home, TMPDIR: downloads, PATH: `${bin}:${process.env.PATH}`, FIXTURE: root, FAKE_CPU: cpu, CALLS: calls, DOWNLOADS: requests };
  const run = (...args) => spawnSync('sh', [script, ...args], { env, encoding: 'utf8', timeout: 10000 });
  const recorded = () => JSON.parse(readFileSync(calls, 'utf8'));
  const clean = () => assert.deepEqual(readdirSync(downloads), [], 'Private download directory must be cleaned');
  return { root, home, env, calls, requests, archive, digest, run, recorded, clean, managerSource };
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
  assert.match(readFileSync(f.requests, 'utf8'), /releases\?per_page=1/);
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

linux('Android, unsupported OS and CPU never download or execute a Linux package', t => {
  const f = fixture(t);
  for (const variables of [{ FAKE_ENV: 'Android' }, { FAKE_OS: 'Darwin' }, { FAKE_CPU: 'armv7l' }]) {
    const result = spawnSync('sh', [script, 'install', '--version', '0.1.0-dev.15'], { env: { ...f.env, ...variables }, encoding: 'utf8' });
    assert.notEqual(result.status, 0);
  }
  assert.ok(!readdirSync(f.root).includes('requests') && !readdirSync(f.root).includes('calls.json'));
  f.clean();
});
