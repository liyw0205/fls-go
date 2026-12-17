import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { packageStanzas, readVerifiedAptIndex } from './fetch-debian-apt.mjs';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '../..');
export const PYTHON_PACKAGES = ['ca-certificates', 'tzdata', 'python3', 'python3-pip', 'python3-venv'];
export const PROFILE_PACKAGES = {
  python: PYTHON_PACKAGES,
  all: [...PYTHON_PACKAGES, 'bash', 'git', 'curl', 'wget', 'unzip', 'zip', 'xz-utils', 'tar', 'procps',
    'iproute2', 'dnsutils', 'build-essential', 'pkg-config', 'libffi-dev', 'libssl-dev',
    'nodejs', 'php-cli', 'ruby', 'perl', 'lua5.4', 'default-jre-headless'],
};

// APT owns dependency alternatives, virtual packages, version ordering and Pre-Depends.
export function resolveAptClosure({ indexText, status, architecture, requested, aptGet = 'apt-get' }) {
  assert.match(architecture, /^(arm64|armhf)$/);
  assert.ok(requested.length > 0);
  for (const name of requested) assert.match(name, /^[a-z0-9][a-z0-9+.-]+(?:=[A-Za-z0-9:.+~\-]+)?$/);
  const stage = mkdtempSync(join(tmpdir(), 'fls-apt-resolve-'));
  try {
    for (const part of ['lists/partial', 'archives/partial', 'empty']) mkdirSync(join(stage, part), { recursive: true });
    writeFileSync(join(stage, 'status'), status);
    writeFileSync(join(stage, 'sources.list'), 'deb [trusted=yes] https://fls.invalid/debian trixie main\n');
    writeFileSync(join(stage, 'lists', `fls.invalid_debian_dists_trixie_main_binary-${architecture}_Packages`), indexText);
    const config = join(stage, 'apt.conf');
    const quote = value => JSON.stringify(value);
    writeFileSync(config, [
      '#clear APT::Architectures;', '#clear DPkg::Pre-Install-Pkgs;', '#clear DPkg::Post-Invoke;',
      `APT::Architecture ${quote(architecture)};`, `APT::Architectures { ${quote(architecture)}; };`,
      `Dir::State ${quote(stage)};`, `Dir::State::status ${quote(join(stage, 'status'))};`,
      `Dir::State::lists ${quote(join(stage, 'lists'))};`, `Dir::State::extended_states ${quote(join(stage, 'extended_states'))};`,
      `Dir::Cache ${quote(stage)};`, `Dir::Cache::archives ${quote(join(stage, 'archives'))};`,
      'Dir::Cache::pkgcache "";', 'Dir::Cache::srcpkgcache "";',
      `Dir::Log ${quote(stage)};`, `Dir::Etc::sourcelist ${quote(join(stage, 'sources.list'))};`,
      ...['sourceparts', 'parts', 'preferencesparts'].map(key => `Dir::Etc::${key} ${quote(join(stage, 'empty'))};`),
      `Dir::Etc::main ${quote(join(stage, 'absent'))};`, `Dir::Etc::preferences ${quote(join(stage, 'absent'))};`,
      'Debug::NoLocking "true";', 'Acquire::Languages "none";', '',
    ].join('\n'));
    const result = spawnSync(aptGet, ['--print-uris', '--download-only', '--yes', '--no-install-recommends', '--no-remove', 'install', ...requested], {
      env: { PATH: process.env.PATH, HOME: stage, TMPDIR: stage, LC_ALL: 'C', APT_CONFIG: config },
      encoding: 'utf8', maxBuffer: 4 * 1024 * 1024, timeout: 120000,
    });
    if (result.error) throw result.error;
    assert.equal(result.status, 0, `APT dependency resolution failed: ${result.stderr}\n${result.stdout}`);
    const byFilename = new Map([...packageStanzas(indexText).values()].map(record => [record.get('Filename'), record]));
    const packages = {};
    for (const line of result.stdout.split('\n')) {
      if (!line.startsWith("'")) continue;
      const match = /^'https:\/\/fls\.invalid\/debian\/(pool\/[^']+)' \S+ \d+(?: \S+)?\s*$/.exec(line);
      assert.ok(match, `Unexpected APT package URI: ${line}`);
      const record = byFilename.get(decodeURIComponent(match[1]));
      assert.ok(record, `APT selected a package outside the verified index: ${match[1]}`);
      const name = record.get('Package');
      assert.ok(!packages[name], `APT selected multiple versions of ${name}`);
      packages[name] = Object.fromEntries([
        ['version', record.get('Version')], ['architecture', record.get('Architecture')],
        ['filename', record.get('Filename')], ['size', Number(record.get('Size'))], ['sha256', record.get('SHA256')],
        ['depends', record.get('Depends')], ['pre_depends', record.get('Pre-Depends')],
      ].filter(([, value]) => value !== undefined));
    }
    return Object.fromEntries(Object.entries(packages).sort(([a], [b]) => a.localeCompare(b, 'en')));
  } finally {
    rmSync(stage, { recursive: true, force: true });
  }
}

export async function lockRuntimeProfiles(output, sourceDirectories) {
  const lock = JSON.parse(readFileSync(join(ROOT, 'packaging/proot/debian-apt.lock.json'), 'utf8'));
  lock.profiles = Object.fromEntries(Object.entries(PROFILE_PACKAGES).map(([name, requested]) => [name, { requested }]));
  for (const arch of ['aarch64', 'arm']) {
    const [apt, rootfs] = sourceDirectories[arch];
    const verified = await readVerifiedAptIndex(apt, arch, rootfs, lock);
    const target = lock.architectures[arch];
    const packages = {};
    target.profile_packages = {};
    for (const [profile, requested] of Object.entries(PROFILE_PACKAGES)) {
      const closure = resolveAptClosure({ ...verified, architecture: target.debian_architecture, requested });
      assert.ok(closure['ca-certificates'] && closure['python3-venv'], `${profile} profile closure is incomplete`);
      target.profile_packages[profile] = Object.keys(closure);
      for (const [name, item] of Object.entries(closure)) {
        if (packages[name]) assert.deepEqual(packages[name], item, `Profiles selected incompatible versions of ${name}`);
        packages[name] = item;
      }
    }
    target.rootfs_manifest = verified.rootfsManifest;
    target.packages = Object.fromEntries(Object.entries(packages).sort(([a], [b]) => a.localeCompare(b, 'en')));
  }
  lock.format_version = 2;
  writeFileSync(resolve(output), `${JSON.stringify(lock, null, 2)}\n`, { flag: 'wx', mode: 0o600 });
  return { output: resolve(output), packages: Object.fromEntries(Object.entries(lock.architectures).map(([arch, target]) => [arch, Object.keys(target.packages).length])) };
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    assert.equal(process.argv.length, 7, 'Usage: node packaging/proot/resolve-debian-packages.mjs OUTPUT_LOCK APT_AARCH64 ROOTFS_AARCH64 APT_ARM ROOTFS_ARM');
    const [, , output, apt64, rootfs64, aptArm, rootfsArm] = process.argv;
    console.log(JSON.stringify(await lockRuntimeProfiles(output, { aarch64: [apt64, rootfs64], arm: [aptArm, rootfsArm] }), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
