import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { chmodSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { basename, join } from 'node:path';
import { packageStanzas } from './fetch-debian-apt.mjs';
import { PYTHON_PACKAGES, resolveAptClosure } from './resolve-debian-packages.mjs';

function guest(runtime, architecture, build, args) {
  const emulator = architecture === 'aarch64' ? 'aarch64' : 'arm';
  const native = architecture === 'aarch64' && process.arch === 'arm64' || architecture === 'arm' && process.arch === 'arm';
  const bundled = process.platform === 'android' && native;
  const executable = bundled ? join(runtime, 'bin/proot') : 'proot';
  const result = spawnSync(executable, [
    '--root-id', '--link2symlink', ...(!native ? ['-q', `qemu-${emulator}`] : []),
    '-r', join(runtime, 'rootfs'), '-b', '/dev', '-b', '/proc', '-b', `${build}:/fls-build`, '-w', '/',
    '/usr/bin/env', '-i', 'PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin',
    'HOME=/root', 'LANG=C.UTF-8', 'LC_ALL=C', 'DEBIAN_FRONTEND=noninteractive', 'TZ=Etc/UTC', ...args,
  ], {
    env: {
      PATH: process.env.PATH, TMPDIR: build, PROOT_TMP_DIR: build,
      ...(bundled ? { PROOT_LOADER: join(runtime, 'libexec/proot/loader'), LD_LIBRARY_PATH: join(runtime, 'lib') } : {}),
    },
    encoding: 'utf8', maxBuffer: 8 * 1024 * 1024, timeout: 600000,
  });
  if (result.error) throw result.error;
  assert.equal(result.status, 0, `Guest ${args[0]} failed: ${result.stderr}\n${result.stdout}`);
  return result.stdout;
}

export function verifyInstalledPackages(status, expected) {
  const records = packageStanzas(status);
  for (const [name, item] of Object.entries(expected)) {
    const record = records.get(`${name}\0${item.architecture}\0${item.version}`);
    assert.ok(record && record.get('Status') === 'install ok installed', `Debian package is not configured at the locked version: ${name}`);
  }
}

export function verifyPythonClosure(apt, status, architecture, rootfsManifest) {
  const target = apt.lock.architectures[architecture];
  assert.equal(target.rootfs_manifest, rootfsManifest, 'APT closure was resolved against a different rootfs');
  assert.deepEqual(apt.lock.profiles?.python?.requested, PYTHON_PACKAGES, 'Unexpected Python profile package requests');
  const closure = resolveAptClosure({ indexText: apt.indexText, status, architecture: target.debian_architecture, requested: PYTHON_PACKAGES });
  assert.deepEqual(closure, target.packages, 'APT package lock does not match the complete dependency closure');
}

export function installPythonProfile(runtime, architecture, apt, rootfsManifest) {
  const rootfs = join(runtime, 'rootfs');
  const statusPath = join(rootfs, 'var/lib/dpkg/status');
  verifyPythonClosure(apt, readFileSync(statusPath, 'utf8'), architecture, rootfsManifest);
  const target = apt.lock.architectures[architecture];
  const build = mkdtempSync(join(runtime, '.apt-build-'));
  const aptOptions = [
    '-o', 'Dir::Etc::sourcelist=/fls-build/sources.list', '-o', 'Dir::Etc::sourceparts=-',
    '-o', 'APT::Sandbox::User=root', '-o', 'Acquire::Languages=none', '-o', 'Acquire::Retries=0',
  ];
  try {
    chmodSync(build, 0o755);
    writeFileSync(join(build, 'sources.list'), 'deb [trusted=yes] file:/fls-build ./\n', { mode: 0o644 });
    const records = packageStanzas(apt.indexText);
    const stanzas = [];
    const archives = join(rootfs, 'var/cache/apt/archives');
    mkdirSync(archives, { recursive: true });
    for (const [name, item] of Object.entries(target.packages)) {
      const record = new Map(records.get(`${name}\0${item.architecture}\0${item.version}`));
      const filename = basename(item.filename);
      record.set('Filename', filename);
      stanzas.push([...record].map(([key, value]) => `${key}: ${value.replaceAll('\n', '\n ')}`).join('\n'));
    }
    writeFileSync(join(build, 'Packages'), `${stanzas.join('\n\n')}\n\n`, { mode: 0o644 });
    guest(runtime, architecture, build, ['/usr/bin/apt-get', ...aptOptions, 'update']);
    // The OCI image's docker-clean update hook removes cached archives.
    for (const [name, item] of Object.entries(target.packages)) {
      writeFileSync(join(archives, basename(item.filename)), apt.packageFiles[name], { mode: 0o644, flag: 'wx' });
    }
    guest(runtime, architecture, build, [
      '/usr/bin/apt-get', ...aptOptions, '--yes', '--no-download', '--no-remove', '--no-install-recommends',
      'install', ...Object.entries(target.packages).map(([name, item]) => `${name}=${item.version}`),
      ...PYTHON_PACKAGES.filter(name => !target.packages[name]),
    ]);
    const audit = guest(runtime, architecture, build, ['/usr/bin/dpkg', '--audit']);
    assert.equal(audit.trim(), '', `Debian package configuration is incomplete: ${audit}`);
    guest(runtime, architecture, build, ['/usr/bin/apt-get', ...aptOptions, 'check']);
    verifyInstalledPackages(readFileSync(statusPath, 'utf8'), target.packages);
    guest(runtime, architecture, build, ['/usr/bin/python3', '-m', 'venv', '/opt/fls-venv']);
    const bin = join(rootfs, 'usr/local/bin');
    mkdirSync(bin, { recursive: true });
    // An interpreter symlink outside the venv makes Python miss pyvenv.cfg.
    for (const name of ['python', 'python3', 'pip', 'pip3']) {
      writeFileSync(join(bin, name), `#!/bin/sh\nexec /opt/fls-venv/bin/${name} "$@"\n`, { flag: 'wx', mode: 0o755 });
    }
    guest(runtime, architecture, build, ['/usr/local/bin/python', '-c', 'import sys, ssl, venv, pip; assert sys.prefix == "/opt/fls-venv"; assert ssl.get_default_verify_paths().cafile; print(ssl.OPENSSL_VERSION)']);
    guest(runtime, architecture, build, ['/usr/local/bin/pip', '--version']);
    const bundle = readFileSync(join(rootfs, 'etc/ssl/certs/ca-certificates.crt'));
    assert.equal(createHash('sha256').update(bundle).digest('hex'), apt.caBundle.sha256, 'Installed CA bundle differs from pinned certificates');
    const statusInfo = lstatSync(statusPath);
    assert.ok(statusInfo.isFile() && !statusInfo.isSymbolicLink(), 'Installed dpkg status must be a regular file');
    const installed = {
      profile: 'python',
      packages: [...packageStanzas(readFileSync(statusPath, 'utf8')).values()]
        .filter(record => record.get('Status') === 'install ok installed')
        .map(record => ({ name: record.get('Package'), version: record.get('Version'), architecture: record.get('Architecture') }))
        .sort((a, b) => a.name.localeCompare(b.name, 'en')),
    };
    rmSync(join(rootfs, 'var/lib/apt/lists'), { recursive: true, force: true });
    mkdirSync(join(rootfs, 'var/lib/apt/lists'), { mode: 0o755 });
    rmSync(archives, { recursive: true, force: true });
    mkdirSync(archives, { mode: 0o755 });
    return installed;
  } finally {
    rmSync(build, { recursive: true, force: true });
  }
}
