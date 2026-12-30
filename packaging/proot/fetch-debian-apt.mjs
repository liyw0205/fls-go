import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { lstatSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync, renameSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, posix, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

import { verifyRootfsSnapshot } from './fetch-debian-rootfs.mjs';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '../..');
const ROOTFS_LOCK_PATH = join(ROOT, 'packaging/proot/debian-rootfs.lock.json');
const APT_LOCK_PATH = join(ROOT, 'packaging/proot/debian-apt.lock.json');
const MAX_JSON = 2 * 1024 * 1024;
const MAX_INDEX = 128 * 1024 * 1024;
const MAX_PACKAGE = 64 * 1024 * 1024;
const MAX_KEYRING = 4 * 1024 * 1024;
const MAX_ARCHIVE_LIST = 2 * 1024 * 1024;
const DOWNLOAD_TIMEOUT_MS = 60000;

function sha256(data) {
  return createHash('sha256').update(data).digest('hex');
}

function command(name, args, options = {}) {
  const result = spawnSync(name, args, {
    ...options,
    encoding: options.encoding ?? null,
    maxBuffer: options.maxBuffer ?? MAX_ARCHIVE_LIST,
  });
  if (result.error) throw result.error;
  if (result.status !== 0) {
    const stderr = Buffer.isBuffer(result.stderr) ? result.stderr.toString('utf8') : (result.stderr ?? '');
    throw new Error(`${name} failed (${result.status}): ${stderr.trim()}`);
  }
  return result.stdout;
}

function fields(block, label) {
  const result = new Map();
  let current = '';
  for (const line of block.replaceAll('\r', '').split('\n')) {
    if (/^[ \t]/.test(line)) {
      assert.ok(current, `Invalid continuation line in ${label}`);
      result.set(current, `${result.get(current)}\n${line.trim()}`);
      continue;
    }
    if (!line) continue;
    const match = /^([A-Za-z0-9-]+): ?(.*)$/.exec(line);
    assert.ok(match, `Invalid field in ${label}`);
    assert.ok(!result.has(match[1]), `Duplicate ${label} field: ${match[1]}`);
    current = match[1];
    result.set(current, match[2]);
  }
  return result;
}

function releaseIndex(release, path) {
  const control = fields(release, 'Debian Release');
  const block = control.get('SHA256') ?? '';
  const entries = block.split('\n').filter(Boolean).map(line => {
    const match = /^([a-f0-9]{64})\s+(\d+)\s+(\S+)$/.exec(line);
    assert.ok(match, 'Invalid SHA256 entry in Debian Release');
    return { sha256: match[1], size: Number(match[2]), path: match[3] };
  }).filter(entry => entry.path === path);
  assert.equal(entries.length, 1, `Debian Release must identify ${path} exactly once`);
  return entries[0];
}

export function packageStanzas(index) {
  const records = new Map();
  for (const block of index.split(/\n\s*\n/)) {
    if (!block.trim()) continue;
    const record = fields(block, 'Debian Packages index');
    const name = record.get('Package');
    if (!name) continue;
    const architecture = record.get('Architecture');
    const version = record.get('Version');
    assert.ok(architecture && version, `Incomplete Debian package identity: ${name}`);
    const key = `${name}\0${architecture}\0${version}`;
    assert.ok(!records.has(key), `Duplicate Debian package record: ${name}`);
    records.set(key, record);
  }
  return records;
}

function verifyIndexDigest(lock, arch, release, indexBytes) {
  const target = lock.architectures[arch];
  assert.ok(target, `Unsupported Debian APT architecture: ${arch}`);
  const expectedIndex = target.packages_index;
  const releaseEntry = releaseIndex(release, expectedIndex.path);
  assert.equal(releaseEntry.sha256, expectedIndex.sha256, 'Debian APT index lock differs from signed Release');
  assert.equal(releaseEntry.size, expectedIndex.size, 'Debian APT index size lock differs from signed Release');
  assert.equal(indexBytes.length, releaseEntry.size, 'Debian APT index size mismatch');
  assert.equal(sha256(indexBytes), releaseEntry.sha256, 'Debian APT index digest mismatch');
}

export function verifyAptPackageIndex({ lock, arch, release, indexBytes, indexText, packageFiles }) {
  verifyIndexDigest(lock, arch, release, indexBytes);
  const target = lock.architectures[arch];

  const records = packageStanzas(indexText);
  const verified = {};
  for (const [name, item] of Object.entries(target.packages)) {
    const record = records.get(`${name}\0${item.architecture}\0${item.version}`);
    assert.ok(record, `Signed Debian APT index is missing ${name}`);
    for (const [key, expected] of Object.entries({
      Architecture: item.architecture,
      Version: item.version,
      Filename: item.filename,
      Size: String(item.size),
      SHA256: item.sha256,
      Depends: item.depends,
      'Pre-Depends': item.pre_depends,
    })) {
      if (expected === undefined) continue;
      assert.equal(record.get(key), expected, `Debian APT package lock mismatch: ${name} (${key})`);
    }
    assert.match(item.filename, /^pool\/[A-Za-z0-9_./+~-]+\.deb$/);
    assert.ok(!item.filename.split('/').some(part => part === '.' || part === '..'), `Unsafe Debian package path: ${name}`);
    const data = packageFiles[name];
    assert.ok(data, `Debian package is missing: ${name}`);
    assert.equal(data.length, item.size, `Debian package size mismatch: ${name}`);
    assert.equal(sha256(data), item.sha256, `Debian package digest mismatch: ${name}`);
    verified[name] = { filename: item.filename, size: item.size, sha256: item.sha256, version: item.version };
  }
  return verified;
}

// Layers arrive in OCI order (base first). For pinned anchor files such as the
// archive keyring or the dpkg status, the topmost layer containing the member
// is the merged view's copy. Layer digests are lock-pinned upstream, so this
// probe cannot be steered by network content.
export function extractLayerMember(layers, member, { maxBuffer = MAX_KEYRING, label } = {}) {
  const list = Array.isArray(layers) ? layers : [layers];
  // OCI tarballs store bare paths; hand-built archives often prefix "./".
  const candidates = [member, `./${member}`];
  for (let index = list.length - 1; index >= 0; index -= 1) {
    for (const name of candidates) {
      const result = spawnSync('tar', ['--extract', '--to-stdout', '--gzip', '--file', '-', name], {
        input: list[index], maxBuffer,
      });
      if (result.error) throw result.error;
      if (result.status === 0 && result.stdout.length > 0) return result.stdout;
      // A zero status with empty output is a directory member hit; any other
      // non-2 status is a broken archive rather than a missing member.
      if (result.status !== 0) assert.equal(result.status, 2, `tar failed to probe ${label ?? member} in layer ${index}: ${result.stderr?.toString('utf8')?.trim() ?? ''}`);
    }
  }
  throw new Error(`Debian rootfs layers contain no ${label ?? member}`);
}

function verifyInRelease({ lock, rootfsLayer, inRelease }) {
  const repository = lock.repository;
  assert.ok([1, 2].includes(lock.format_version), 'Unsupported Debian APT lock version');
  assert.equal(inRelease.length, repository.inrelease.size, 'Debian InRelease size mismatch');
  assert.equal(sha256(inRelease), repository.inrelease.sha256, 'Debian InRelease digest mismatch');

  const keyring = extractLayerMember(rootfsLayer, repository.keyring, { maxBuffer: MAX_KEYRING, label: 'archive keyring' });
  assert.ok(keyring.length > 0 && keyring.length <= MAX_KEYRING, 'Invalid Debian archive keyring');
  const staging = mkdtempSync(join(tmpdir(), 'fls-debian-apt-signature-'));
  try {
    const keyringPath = join(staging, 'keyring.pgp');
    const inReleasePath = join(staging, 'InRelease');
    const releasePath = join(staging, 'Release');
    writeFileSync(keyringPath, keyring, { flag: 'wx', mode: 0o600 });
    writeFileSync(inReleasePath, inRelease, { flag: 'wx', mode: 0o600 });
    const result = spawnSync('gpgv', ['--status-fd', '1', '--keyring', keyringPath, '--output', releasePath, inReleasePath], { encoding: 'utf8' });
    if (result.error) throw result.error;
    assert.equal(result.status, 0, `Debian InRelease signature verification failed: ${(result.stderr ?? '').trim()}`);
    const accepted = new Set(repository.signing_fingerprints);
    const valid = (result.stdout ?? '').split('\n').some(line => {
      if (!line.startsWith('[GNUPG:] VALIDSIG ')) return false;
      const values = line.slice('[GNUPG:] VALIDSIG '.length).trim().split(/\s+/);
      return accepted.has(values[0]) || accepted.has(values.at(-1));
    });
    assert.ok(valid, 'Debian InRelease signer is not pinned');
    return readFileSync(releasePath);
  } finally {
    rmSync(staging, { recursive: true, force: true });
  }
}

function verifyDebianAptFiles({ lock, arch, releaseBytes, indexBytes, indexText, packageFiles }) {
  const release = releaseBytes.toString('utf8');
  const control = fields(release, 'Debian Release');
  for (const [key, value] of Object.entries({
    Origin: 'Debian',
    Suite: lock.repository.suite,
    Codename: lock.repository.codename,
    Version: lock.repository.version,
    Date: lock.repository.date,
  })) {
    assert.equal(control.get(key), value, `Unexpected Debian Release ${key}`);
  }
  const packages = verifyAptPackageIndex({ lock, arch, release, indexBytes, indexText, packageFiles });
  return { releaseBytes, packages };
}

export function verifyDebianAptSnapshot({ lock, arch, rootfsLayer, inRelease, indexBytes, indexText, packageFiles }) {
  const releaseBytes = verifyInRelease({ lock, rootfsLayer, inRelease });
  return verifyDebianAptFiles({ lock, arch, releaseBytes, indexBytes, indexText, packageFiles });
}

async function downloadLimit(url, limit) {
  for (let attempt = 0; ; attempt++) {
    try {
      const response = await fetch(url, { signal: AbortSignal.timeout(DOWNLOAD_TIMEOUT_MS), redirect: 'follow' });
      assert.ok(response.ok, `Debian APT download failed (${response.status}): ${url}`);
      assert.ok(response.url.startsWith('https://'), `Debian APT download redirected away from HTTPS: ${url}`);
      const length = Number(response.headers.get('content-length'));
      assert.ok(!Number.isFinite(length) || length <= limit, `Debian APT download exceeds size limit: ${url}`);
      const data = Buffer.from(await response.arrayBuffer());
      assert.ok(data.length <= limit, `Debian APT download exceeds size limit: ${url}`);
      return data;
    } catch (error) {
      if (error.code === 'ERR_ASSERTION') throw error;
      if (attempt === 2) throw new Error(`Debian APT download failed: ${url}: ${error.cause?.code ?? error.message}`, { cause: error });
      await new Promise(resolve => setTimeout(resolve, (attempt + 1) * 1000));
    }
  }
}

export async function cachedAptDownload(url, expected, cache, limit, download = downloadLimit) {
  assert.match(expected.sha256, /^[a-f0-9]{64}$/);
  assert.ok(Number.isSafeInteger(expected.size) && expected.size > 0 && expected.size <= limit, 'Invalid locked download size');
  const path = join(cache, expected.sha256);
  const verify = data => {
    assert.equal(data.length, expected.size, `Debian APT cached/downloaded size mismatch: ${url}`);
    assert.equal(sha256(data), expected.sha256, `Debian APT cached/downloaded digest mismatch: ${url}`);
    return data;
  };
  let info;
  try {
    info = lstatSync(path);
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  }
  if (info) {
    assert.ok(info.isFile() && !info.isSymbolicLink() && info.size === expected.size, `Invalid Debian APT cache file: ${path}`);
    return verify(readFileSync(path));
  }
  const data = verify(await download(url, limit));
  const stage = mkdtempSync(join(cache, '.download-'));
  try {
    writeFileSync(join(stage, 'asset'), data, { mode: 0o600, flag: 'wx' });
    renameSync(join(stage, 'asset'), path);
  } finally {
    rmSync(stage, { recursive: true, force: true });
  }
  return data;
}

function rootfsSnapshotFiles(directory, arch) {
  const directoryInfo = lstatSync(directory);
  assert.ok(directoryInfo.isDirectory() && !directoryInfo.isSymbolicLink(), 'Debian rootfs source must be a real directory');
  const rootfsLock = JSON.parse(readFileSync(ROOTFS_LOCK_PATH, 'utf8'));
  const image = rootfsLock.architectures[arch];
  assert.ok(image, `Unsupported Debian rootfs architecture: ${arch}`);
  return {
    lock: rootfsLock,
    indexBytes: readFileSync(join(directory, 'index.json')),
    manifestBytes: readFileSync(join(directory, `manifest-${arch}.json`)),
    configBytes: readFileSync(join(directory, `config-${arch}.json`)),
    layerFiles: image.layers.map((_, index) => readFileSync(join(directory, `rootfs-${arch}-layer-${String(index).padStart(2, '0')}.tar.gz`))),
  };
}

export async function readVerifiedAptIndex(directory, arch, rootfsDirectory, lock = JSON.parse(readFileSync(APT_LOCK_PATH, 'utf8'))) {
  const rootfs = rootfsSnapshotFiles(resolve(rootfsDirectory), arch);
  await verifyRootfsSnapshot({ lock: rootfs.lock, arch, indexBytes: rootfs.indexBytes, manifestBytes: rootfs.manifestBytes, configBytes: rootfs.configBytes, layerFiles: rootfs.layerFiles });
  const release = verifyInRelease({ lock, rootfsLayer: rootfs.layerFiles, inRelease: readFileSync(join(directory, 'InRelease')) }).toString('utf8');
  const indexBytes = readFileSync(join(directory, `Packages-${lock.architectures[arch].debian_architecture}.xz`));
  verifyIndexDigest(lock, arch, release, indexBytes);
  return {
    indexText: command('xz', ['-dc'], { input: indexBytes, maxBuffer: MAX_INDEX }).toString('utf8'),
    status: extractLayerMember(rootfs.layerFiles, 'var/lib/dpkg/status', { maxBuffer: MAX_INDEX, label: 'dpkg status' }).toString('utf8'),
    rootfsManifest: rootfs.lock.architectures[arch].manifest.digest,
  };
}

export function aptProfileLock(lock, arch, profile) {
  assert.ok(Object.hasOwn(lock.profiles ?? {}, profile), `Unsupported runtime profile: ${profile}`);
  const target = lock.architectures[arch];
  assert.ok(target, `Unsupported Debian APT architecture: ${arch}`);
  const names = target.profile_packages?.[profile];
  assert.ok(Array.isArray(names) && names.length > 0 && new Set(names).size === names.length, 'Invalid APT profile package selection');
  const packages = Object.fromEntries(names.map(name => {
    assert.ok(Object.hasOwn(target.packages, name), `APT profile package is missing from lock: ${name}`);
    return [name, target.packages[name]];
  }));
  return { ...lock, architectures: { ...lock.architectures, [arch]: { ...target, packages } } };
}

export async function fetchDebianAptSources(outputPath, arch, rootfsDirectory, profile = 'python', lock = JSON.parse(readFileSync(APT_LOCK_PATH, 'utf8'))) {
  lock = aptProfileLock(lock, arch, profile);
  const output = resolve(outputPath);
  const parent = dirname(output);
  const parentInfo = lstatSync(parent);
  assert.ok(parentInfo.isDirectory() && !parentInfo.isSymbolicLink(), 'APT source output parent must be a real directory');
  try {
    lstatSync(output);
    throw new Error(`APT source output already exists: ${output}`);
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  }
  const cache = join(parent, `.${posix.basename(output)}.download-cache`);
  try {
    mkdirSync(cache, { mode: 0o700 });
  } catch (error) {
    if (error.code !== 'EEXIST') throw error;
  }
  const cacheInfo = lstatSync(cache);
  assert.ok(cacheInfo.isDirectory() && !cacheInfo.isSymbolicLink() && (cacheInfo.mode & 0o077) === 0 && cacheInfo.uid === process.getuid(), 'APT download cache must be a private owned directory');
  const target = lock.architectures[arch];
  assert.ok(target, `Unsupported Debian APT architecture: ${arch}`);
  const rootfs = rootfsSnapshotFiles(resolve(rootfsDirectory), arch);
  await verifyRootfsSnapshot({ lock: rootfs.lock, arch, indexBytes: rootfs.indexBytes, manifestBytes: rootfs.manifestBytes, configBytes: rootfs.configBytes, layerFiles: rootfs.layerFiles });

  const repository = lock.repository;
  assert.ok(repository.base_url.startsWith('https://'), 'Debian APT snapshot URL must use HTTPS');
  const inRelease = await cachedAptDownload(`${repository.base_url}/dists/trixie/InRelease`, repository.inrelease, cache, MAX_JSON);
  const releaseBytes = verifyInRelease({ lock, rootfsLayer: rootfs.layerFiles, inRelease });
  const release = releaseBytes.toString('utf8');
  const indexBytes = await cachedAptDownload(`${repository.base_url}/dists/trixie/${target.packages_index.path}`, target.packages_index, cache, MAX_INDEX);
  verifyIndexDigest(lock, arch, release, indexBytes);
  const indexText = command('xz', ['-dc'], { input: indexBytes, maxBuffer: MAX_INDEX }).toString('utf8');
  const packageFiles = {};
  for (const [name, item] of Object.entries(target.packages)) {
    packageFiles[name] = await cachedAptDownload(`${repository.base_url}/${item.filename}`, item, cache, MAX_PACKAGE);
  }
  const verified = verifyDebianAptFiles({ lock, arch, releaseBytes, indexBytes, indexText, packageFiles });

  const stage = mkdtempSync(join(parent, `.${posix.basename(output)}.stage-`));
  let published = false;
  try {
    const files = [
      ['InRelease', inRelease],
      ['Release', verified.releaseBytes],
      [`Packages-${target.debian_architecture}.xz`, indexBytes],
      ...Object.entries(packageFiles).map(([name, data]) => [`${name}.deb`, data]),
    ];
    for (const [name, data] of files) writeFileSync(join(stage, name), data, { flag: 'wx', mode: 0o600 });
    renameSync(stage, output);
    published = true;
    return { output, architecture: arch, profile, packages: verified.packages };
  } finally {
    if (!published) rmSync(stage, { recursive: true, force: true });
  }
}

function archiveEntries(data, compression, label) {
  const args = ['--list', '--file', '-'];
  if (compression) args.splice(1, 0, compression);
  const output = command('tar', args, { input: data, maxBuffer: MAX_ARCHIVE_LIST }).toString('utf8');
  const entries = output.split('\n').filter(Boolean);
  for (const rawName of entries) {
    const name = rawName.replace(/\/$/, '');
    if (!name || name === '.') continue;
    assert.ok(!name.includes('\0') && !name.startsWith('/'), `Unsafe ${label} archive path: ${rawName}`);
    const normalized = posix.normalize(name);
    assert.ok(normalized !== '..' && !normalized.startsWith('../'), `Unsafe ${label} archive path: ${rawName}`);
  }
  return entries;
}

export function buildCertificateBundleFromDirectory(certificateDirectory, expected) {
  const info = lstatSync(certificateDirectory);
  assert.ok(info.isDirectory() && !info.isSymbolicLink(), 'CA certificate directory must be a real directory');
  const names = readdirSync(certificateDirectory).filter(name => name.endsWith('.crt')).sort();
  assert.equal(names.length, expected.file_count, 'Debian CA certificate count changed');
  const certificates = names.map(name => {
    assert.ok(!name.includes('/') && name !== '.' && name !== '..', 'Invalid CA certificate filename');
    const path = join(certificateDirectory, name);
    const fileInfo = lstatSync(path);
    assert.ok(fileInfo.isFile() && !fileInfo.isSymbolicLink(), `CA certificate must be a regular file: ${name}`);
    const data = readFileSync(path);
    assert.ok(data.includes(Buffer.from('-----BEGIN CERTIFICATE-----')), `Invalid CA certificate: ${name}`);
    return data;
  });
  const bundle = Buffer.concat(certificates.flatMap(data => [data, Buffer.from(data.at(-1) === 10 ? '' : '\n')]));
  assert.equal(bundle.length, expected.size, 'Debian CA bundle size changed');
  assert.equal(sha256(bundle), expected.sha256, 'Debian CA bundle digest changed');
  return bundle;
}

export function buildCertificateBundleFromPackage(packageBytes, expected) {
  const staging = mkdtempSync(join(tmpdir(), 'fls-debian-ca-'));
  try {
    const packagePath = join(staging, 'ca-certificates.deb');
    const archivePath = join(staging, 'data.tar.xz');
    writeFileSync(packagePath, packageBytes, { flag: 'wx', mode: 0o600 });
    const archive = command('ar', ['p', packagePath, 'data.tar.xz'], { maxBuffer: MAX_PACKAGE });
    writeFileSync(archivePath, archive, { flag: 'wx', mode: 0o600 });
    archiveEntries(archive, '--xz', 'Debian CA package');
    command('tar', ['--extract', '--file', archivePath, '--directory', staging, '--no-same-owner', '--same-permissions', '--numeric-owner', '--keep-directory-symlink']);
    return buildCertificateBundleFromDirectory(join(staging, 'usr/share/ca-certificates/mozilla'), expected);
  } finally {
    rmSync(staging, { recursive: true, force: true });
  }
}

export function verifyDebianAptDirectory(directory, arch, rootfsLayer, profile = 'python', lock = JSON.parse(readFileSync(APT_LOCK_PATH, 'utf8'))) {
  lock = aptProfileLock(lock, arch, profile);
  const target = lock.architectures[arch];
  assert.ok(target, `Unsupported Debian APT architecture: ${arch}`);
  const packageFiles = Object.fromEntries(Object.keys(target.packages).map(name => [name, readFileSync(join(directory, `${name}.deb`))]));
  const inRelease = readFileSync(join(directory, 'InRelease'));
  const indexBytes = readFileSync(join(directory, `Packages-${target.debian_architecture}.xz`));
  const indexText = command('xz', ['-dc'], { input: indexBytes, maxBuffer: MAX_INDEX }).toString('utf8');
  const verified = verifyDebianAptSnapshot({ lock, arch, rootfsLayer, inRelease, indexBytes, indexText, packageFiles });
  return {
    repository: {
      snapshot: lock.repository.snapshot,
      inrelease_sha256: lock.repository.inrelease.sha256,
    },
    packages: verified.packages,
    profile,
    indexText,
    lock,
    releaseBytes: verified.releaseBytes,
    packageFiles,
    caBundle: lock.ca_bundle,
    certificateBundle: buildCertificateBundleFromPackage(packageFiles['ca-certificates'], lock.ca_bundle),
  };
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    assert.ok([5, 6].includes(process.argv.length), 'Usage: node packaging/proot/fetch-debian-apt.mjs OUTPUT_DIRECTORY aarch64|arm ROOTFS_SOURCE_DIRECTORY [python|all]');
    const [, , output, arch, rootfsDirectory, profile = 'python'] = process.argv;
    console.log(JSON.stringify(await fetchDebianAptSources(output, arch, rootfsDirectory, profile), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
