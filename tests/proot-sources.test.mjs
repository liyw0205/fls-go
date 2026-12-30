import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createHash } from 'node:crypto';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { gzipSync } from 'node:zlib';
import { assertValidSignature, verifySnapshot } from '../packaging/proot/fetch-termux-sources.mjs';
import { verifyRootfsSnapshot } from '../packaging/proot/fetch-debian-rootfs.mjs';
import { aptProfileLock, cachedAptDownload, buildCertificateBundleFromDirectory, verifyAptPackageIndex } from '../packaging/proot/fetch-debian-apt.mjs';
import { PYTHON_PACKAGES, resolveAptClosure } from '../packaging/proot/resolve-debian-packages.mjs';
import { aptCacheFilename, verifyInstalledPackages, verifyProfileClosure } from '../packaging/proot/install-debian-packages.mjs';

const digest = data => createHash('sha256').update(data).digest('hex');

test('Termux source lock rejects a wrong signer, changed index, or substituted package', () => {
  const fingerprint = 'CC72CF8BA7DBFA0182877D045A897D96E57CF20C';
  const status = `[GNUPG:] VALIDSIG ${fingerprint} 2026-12-16 1797437409 0 4 0 1 8 01 ${fingerprint}`;
  assertValidSignature(status, fingerprint);
  assert.throws(() => assertValidSignature(status, '0'.repeat(40)), /pinned Termux release key/);

  const archive = Buffer.from('locked proot package');
  const item = {
    name: 'proot', version: '5.1.107.105', filename: 'pool/main/p/proot/proot_5.1.107.105_arm.deb',
    size: archive.length, sha256: digest(archive), depends: ['libandroid-shmem', 'libtalloc'],
  };
  const indexGzip = gzipSync(Buffer.from([
    'Package: proot', 'Architecture: all', 'Version: 1.0', '',
    'Package: proot', 'Architecture: arm', 'Version: 5.1.107.104', '',
    'Package: proot', 'Architecture: arm', `Version: ${item.version}`, `Filename: ${item.filename}`,
    `Size: ${item.size}`, `SHA256: ${item.sha256}`, 'Depends: libandroid-shmem, libtalloc', '',
  ].join('\n')));
  const lock = {
    repository: { origin: 'termux-main stable', distribution: 'stable', codename: 'stable', component: 'main' },
    architectures: { arm: [item] },
  };
  const release = [
    'Origin: termux-main stable', 'Suite: stable', 'Codename: stable', 'Components: main', 'Architectures: aarch64 arm',
    'SHA256:', ` ${digest(indexGzip)} ${indexGzip.length} main/binary-arm/Packages.gz`, '',
  ].join('\n');
  assert.deepEqual(verifySnapshot({ lock, arch: 'arm', release, indexGzip, packageFiles: { proot: archive } }), [
    { name: 'proot', filename: item.filename, size: item.size, sha256: item.sha256 },
  ]);
  const substituted = Buffer.alloc(archive.length, 0x78);
  assert.throws(() => verifySnapshot({ lock, arch: 'arm', release, indexGzip, packageFiles: { proot: substituted } }), /digest mismatch/);
  assert.throws(() => verifySnapshot({ lock, arch: 'arm', release: release.replace('termux-main stable', 'other-origin'), indexGzip, packageFiles: { proot: archive } }), /repository origin/);
});

test('Debian rootfs lock binds the OCI platform, manifest, config, and layer', async () => {
  const digestOCI = data => `sha256:${digest(data)}`;
  const platform = { os: 'linux', architecture: 'arm64', variant: 'v8' };
  const layerBytes = Buffer.from('synthetic rootfs layer');
  const layer = gzipSync(layerBytes);
  const configBytes = Buffer.from(JSON.stringify({
    os: platform.os, architecture: platform.architecture, variant: platform.variant,
    rootfs: { type: 'layers', diff_ids: [digestOCI(layerBytes)] },
  }));
  const config = { media_type: 'application/vnd.oci.image.config.v1+json', digest: digestOCI(configBytes), size: configBytes.length };
  const layerDescriptor = { media_type: 'application/vnd.oci.image.layer.v1.tar+gzip', digest: digestOCI(layer), size: layer.length };
  const manifestMediaType = 'application/vnd.oci.image.manifest.v1+json';
  const manifestBytes = Buffer.from(JSON.stringify({
    schemaVersion: 2, mediaType: manifestMediaType,
    config: { mediaType: config.media_type, digest: config.digest, size: config.size },
    layers: [{ mediaType: layerDescriptor.media_type, digest: layerDescriptor.digest, size: layerDescriptor.size }],
  }));
  const manifest = { media_type: manifestMediaType, digest: digestOCI(manifestBytes), size: manifestBytes.length };
  const indexBytes = Buffer.from(JSON.stringify({
    schemaVersion: 2, mediaType: 'application/vnd.oci.image.index.v1+json',
    manifests: [{
      mediaType: manifestMediaType, digest: manifest.digest, size: manifest.size,
      platform,
      annotations: {
        'org.opencontainers.image.created': '2026-11-23T00:00:00Z',
        'org.opencontainers.image.revision': 'synthetic-source-revision',
        'org.opencontainers.image.source': 'https://github.com/debuerreotype/docker-debian-artifacts.git',
        'org.opencontainers.image.version': 'trixie-slim',
      },
    }],
  }));
  const lock = {
    format_version: 1,
    index: { media_type: 'application/vnd.oci.image.index.v1+json', digest: digestOCI(indexBytes), size: indexBytes.length },
    repository: { source: 'https://github.com/debuerreotype/docker-debian-artifacts.git', release: 'trixie-slim' },
    architectures: { aarch64: { platform, created: '2026-11-23T00:00:00Z', revision: 'synthetic-source-revision', manifest, config, layers: [layerDescriptor] } },
  };
  assert.deepEqual(await verifyRootfsSnapshot({ lock, arch: 'aarch64', indexBytes, manifestBytes, configBytes, layerFiles: [layer] }), {
    architecture: 'aarch64', manifest: manifest.digest, layers: 1,
  });
  const substituted = Buffer.alloc(layer.length, 0x78);
  await assert.rejects(verifyRootfsSnapshot({ lock, arch: 'aarch64', indexBytes, manifestBytes, configBytes, layerFiles: [substituted] }), /layer 0 digest mismatch/);
});

test('Debian APT lock binds the signed index package record and archive digest', () => {
  const indexBytes = Buffer.from('locked Packages.xz fixture');
  const packageBytes = Buffer.from('locked ca-certificates package');
  const item = {
    version: '20250419+deb13u1', architecture: 'all',
    filename: 'pool/main/c/ca-certificates/ca-certificates_20250419+deb13u1_all.deb',
    size: packageBytes.length, sha256: digest(packageBytes),
    depends: 'openssl (>= 1.1.1), debconf (>= 0.5) | debconf-2.0',
  };
  const lock = {
    architectures: {
      aarch64: {
        packages_index: { path: 'main/binary-arm64/Packages.xz', size: indexBytes.length, sha256: digest(indexBytes) },
        packages: { 'ca-certificates': item },
      },
    },
  };
  const release = [
    'Origin: Debian', 'SHA256:', ` ${digest(indexBytes)} ${indexBytes.length} main/binary-arm64/Packages.xz`, '',
  ].join('\n');
  const indexText = [
    'Package: ca-certificates', `Version: ${item.version}`, 'Architecture: all',
    `Filename: ${item.filename}`, `Size: ${item.size}`, `SHA256: ${item.sha256}`,
    `Depends: ${item.depends}`, '',
  ].join('\n');
  assert.deepEqual(verifyAptPackageIndex({
    lock, arch: 'aarch64', release, indexBytes, indexText,
    packageFiles: { 'ca-certificates': packageBytes },
  }), {
    'ca-certificates': { filename: item.filename, size: item.size, sha256: item.sha256, version: item.version },
  });
  assert.throws(() => verifyAptPackageIndex({
    lock, arch: 'aarch64', release, indexBytes, indexText,
    packageFiles: { 'ca-certificates': Buffer.from('substituted package') },
  }), /package size mismatch|package digest mismatch/);
});

test('Debian CA bundle includes only pinned regular PEM certificates', () => {
  const directory = mkdtempSync(join(tmpdir(), 'fls-ca-fixture-'));
  const certificates = [
    Buffer.from('-----BEGIN CERTIFICATE-----\nfirst\n-----END CERTIFICATE-----\n'),
    Buffer.from('-----BEGIN CERTIFICATE-----\nsecond\n-----END CERTIFICATE-----\n'),
  ];
  const bundle = Buffer.concat(certificates);
  try {
    mkdirSync(join(directory, 'mozilla'));
    writeFileSync(join(directory, 'mozilla', 'a.crt'), certificates[0]);
    writeFileSync(join(directory, 'mozilla', 'b.crt'), certificates[1]);
    const expected = { file_count: 2, size: bundle.length, sha256: digest(bundle) };
    assert.deepEqual(buildCertificateBundleFromDirectory(join(directory, 'mozilla'), expected), bundle);
    rmSync(join(directory, 'mozilla', 'b.crt'));
    symlinkSync('a.crt', join(directory, 'mozilla', 'b.crt'));
    assert.throws(() => buildCertificateBundleFromDirectory(join(directory, 'mozilla'), expected), /regular file/);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('APT download resumes only from digest-verified regular cache files', async () => {
  const cache = mkdtempSync(join(tmpdir(), 'fls-apt-cache-'));
  const data = Buffer.from('verified Debian artifact');
  const expected = { size: data.length, sha256: digest(data) };
  let calls = 0;
  const download = async () => { calls++; return data; };
  try {
    assert.deepEqual(await cachedAptDownload('https://fls.invalid/asset', expected, cache, 1024, download), data);
    const offline = async () => { throw new Error('offline'); };
    assert.deepEqual(await cachedAptDownload('https://fls.invalid/asset', expected, cache, 1024, offline), data);
    assert.equal(calls, 1);
    writeFileSync(join(cache, expected.sha256), Buffer.alloc(data.length));
    await assert.rejects(cachedAptDownload('https://fls.invalid/asset', expected, cache, 1024, download), /digest mismatch/);
    rmSync(join(cache, expected.sha256));
    symlinkSync('elsewhere', join(cache, expected.sha256));
    await assert.rejects(cachedAptDownload('https://fls.invalid/asset', expected, cache, 1024, download), /Invalid Debian APT cache file/);
    rmSync(join(cache, expected.sha256));
    await assert.rejects(cachedAptDownload('https://fls.invalid/asset', expected, cache, 1024, offline), /offline/);
    assert.deepEqual(await cachedAptDownload('https://fls.invalid/asset', expected, cache, 1024, download), data);
  } finally {
    rmSync(cache, { recursive: true, force: true });
  }
});

test('APT closure includes virtual alternatives and Pre-Depends, and rejects missing or unconfigured packages', {
  skip: !['linux', 'android'].includes(process.platform) && 'APT resolver requires Linux or Android',
}, () => {
  const record = (name, extra = '', version = '1') => [
    `Package: ${name}`, 'Architecture: arm64', `Version: ${version}`, `Filename: pool/main/f/${name}_${version}_arm64.deb`,
    'Size: 100', `SHA256: ${'a'.repeat(64)}`, extra, '', '',
  ].join('\n');
  const status = 'Package: fls-base\nArchitecture: arm64\nVersion: 2\nStatus: install ok installed\n\n';
  const indexText = PYTHON_PACKAGES.map(name => record(name, name === 'python3-venv'
    ? 'Pre-Depends: fls-pre (= 1)\nDepends: nonexistent | fls-virtual (>= 2), fls-base (>= 2)' : '')).join('')
    + record('fls-pre') + record('fls-provider', 'Provides: fls-virtual (= 2)', '2+deb1');
  const packages = resolveAptClosure({ indexText, status, architecture: 'arm64', requested: PYTHON_PACKAGES });
  assert.deepEqual(Object.keys(packages).sort(), [...PYTHON_PACKAGES, 'fls-pre', 'fls-provider'].sort());
  assert.equal(packages['fls-provider'].version, '2+deb1');
  const apt = {
    indexText,
    profile: 'python',
    lock: {
      profiles: { python: { requested: PYTHON_PACKAGES } },
      architectures: { aarch64: { rootfs_manifest: 'sha256:fixture', debian_architecture: 'arm64', packages } },
    },
  };
  verifyProfileClosure(apt, status, 'aarch64', 'sha256:fixture');
  assert.throws(() => verifyProfileClosure(apt, status, 'aarch64', 'sha256:other'), /different rootfs/);
  assert.equal(aptCacheFilename('fls-provider', { version: '1:2+deb1', architecture: 'arm64' }), 'fls-provider_1%3a2+deb1_arm64.deb');
  apt.lock.architectures.aarch64.profile_packages = { python: ['fls-pre'] };
  assert.deepEqual(Object.keys(aptProfileLock(apt.lock, 'aarch64', 'python').architectures.aarch64.packages), ['fls-pre']);
  assert.throws(() => aptProfileLock(apt.lock, 'aarch64', 'unknown'), /Unsupported runtime profile/);
  delete packages['fls-pre'];
  assert.throws(() => aptProfileLock(apt.lock, 'aarch64', 'python'), /package is missing from lock/);
  assert.throws(() => verifyProfileClosure(apt, status, 'aarch64', 'sha256:fixture'), /complete dependency closure/);
  assert.throws(() => resolveAptClosure({
    indexText: indexText.replace('Pre-Depends: fls-pre (= 1)', 'Pre-Depends: fls-pre (>= 2)'),
    status, architecture: 'arm64', requested: PYTHON_PACKAGES,
  }), /APT dependency resolution failed/);
  verifyInstalledPackages(status, { 'fls-base': { architecture: 'arm64', version: '2' } });
  for (const invalid of [status.replace('installed', 'unpacked'), status.replace('Version: 2', 'Version: 1'), '']) {
    assert.throws(() => verifyInstalledPackages(invalid, { 'fls-base': { architecture: 'arm64', version: '2' } }), /not configured at the locked version/);
  }
});

test('OCI layer whiteouts plan, apply, and strip with top-layer-wins ordering', async () => {
  const { applyLayerWhiteouts, planLayerWhiteouts, stripLayerWhiteoutMarkers } = await import('../packaging/proot/assemble-runtime.mjs');
  const { extractLayerMember } = await import('../packaging/proot/fetch-debian-apt.mjs');

  assert.deepEqual(planLayerWhiteouts([
    'gone.txt', '.wh.gone.txt', 'dir/.wh.old', 'dir/.wh..wh..opq', 'usr/share/.wh.X', '.wh.', 'doomed/.wh.child',
  ]), { clearDirectories: ['dir'], removePaths: ['gone.txt', 'dir/old', 'usr/share/X', 'doomed/child'] });

  const root = mkdtempSync(join(tmpdir(), 'fls whiteout '));
  try {
    const rootfs = join(root, 'rootfs');
    mkdirSync(join(rootfs, 'dir/deep'), { recursive: true });
    mkdirSync(join(rootfs, 'doomed/child'), { recursive: true });
    writeFileSync(join(rootfs, 'gone.txt'), 'old');
    writeFileSync(join(rootfs, 'dir/old'), 'stale');
    writeFileSync(join(rootfs, 'dir/keep'), 'kept');
    writeFileSync(join(rootfs, 'dir/deep/nested'), 'inside cleared directory');
    writeFileSync(join(rootfs, 'doomed/child/file'), 'directory whiteout victim');
    writeFileSync(join(rootfs, 'untouched.txt'), 'intact');

    // The second layer replaces dir contents via an opaque marker, deletes a
    // root file and a nested subtree, and re-adds one path after deletion.
    const entries = ['.wh.gone.txt', 'doomed/.wh.child', 'dir/.wh..wh..opq', 'dir/.wh.old', 'dir/fresh', 'dir/plain.keep'];
    applyLayerWhiteouts(rootfs, entries);
    assert.ok(!existsSync(join(rootfs, 'gone.txt')));
    assert.ok(!existsSync(join(rootfs, 'doomed/child')));
    // The opaque marker wipes the merged dir/; the layer re-adds what it keeps.
    assert.ok(!existsSync(join(rootfs, 'dir/old')));
    assert.ok(!existsSync(join(rootfs, 'dir/keep')));
    assert.ok(!existsSync(join(rootfs, 'dir/deep')));
    assert.ok(existsSync(join(rootfs, 'dir')));
    // Simulated extraction: tar materializes the layer payload plus markers.
    writeFileSync(join(rootfs, 'dir/fresh'), 'new layer file');
    writeFileSync(join(rootfs, 'dir/keep'), 'kept by the layer');
    writeFileSync(join(rootfs, 'dir/.wh..wh..opq'), '');
    writeFileSync(join(rootfs, 'dir/.wh.old'), '');
    stripLayerWhiteoutMarkers(rootfs, entries);
    assert.ok(!existsSync(join(rootfs, 'dir/.wh..wh..opq')));
    assert.ok(!existsSync(join(rootfs, 'dir/.wh.old')));
    assert.equal(readFileSync(join(rootfs, 'dir/fresh'), 'utf8'), 'new layer file');
    assert.equal(readFileSync(join(rootfs, 'dir/keep'), 'utf8'), 'kept by the layer');
    // The layer keeps everything outside the touched directories untouched.
    assert.equal(readFileSync(join(rootfs, 'untouched.txt'), 'utf8'), 'intact');

    // Layer member probes pick the topmost layer that provides the file.
    const mkLayer = (name, files) => {
      const source = join(root, `${name}-files`);
      for (const [path, data] of Object.entries(files)) {
        mkdirSync(dirname(join(source, path)), { recursive: true });
        writeFileSync(join(source, path), data);
      }
      const archive = join(root, `${name}.tar.gz`);
      assert.equal(spawnSync('tar', ['-czf', archive, '-C', source, '.']).status, 0);
      return readFileSync(archive);
    };
    const base = mkLayer('base', { 'usr/share/keyrings/k.gpg': 'base-key', 'only-base': 'b' });
    const upper = mkLayer('upper', { 'usr/share/keyrings/k.gpg': 'top-key' });
    assert.equal(extractLayerMember([base, upper], 'usr/share/keyrings/k.gpg').toString(), 'top-key');
    assert.equal(extractLayerMember([base, upper], 'only-base').toString(), 'b');
    assert.throws(() => extractLayerMember([base, upper], 'missing/file'), /contain no missing\/file/);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
