import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { gunzipSync } from 'node:zlib';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync, lstatSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '../..');
const LOCK_PATH = join(ROOT, 'packaging/proot/termux-packages.lock.json');
const MAX_RELEASE = 1024 * 1024;
const MAX_INDEX = 12 * 1024 * 1024;
const MAX_EXPANDED_INDEX = 48 * 1024 * 1024;
const MAX_PACKAGE = 4 * 1024 * 1024;
const DOWNLOAD_TIMEOUT_MS = 30000;

function sha256(data) {
  return createHash('sha256').update(data).digest('hex');
}

function downloadLimit(url, limit) {
  return fetch(url, { signal: AbortSignal.timeout(DOWNLOAD_TIMEOUT_MS), redirect: 'follow' }).then(async response => {
    assert.ok(response.ok, `Download failed (${response.status}): ${url}`);
    assert.ok(response.url.startsWith('https://'), `Download redirected away from HTTPS: ${url}`);
    const length = Number(response.headers.get('content-length'));
    assert.ok(!Number.isFinite(length) || length <= limit, `Download exceeds size limit: ${url}`);
    const data = Buffer.from(await response.arrayBuffer());
    assert.ok(data.length <= limit, `Download exceeds size limit: ${url}`);
    return data;
  });
}

function fields(block) {
  const result = new Map();
  let current = '';
  for (const line of block.replaceAll('\r', '').split('\n')) {
    if (/^[ \t]/.test(line)) {
      assert.ok(current, 'Invalid continuation line in package metadata');
      result.set(current, result.get(current) + '\n' + line.trim());
      continue;
    }
    if (!line) continue;
    const match = /^([A-Za-z0-9-]+): ?(.*)$/.exec(line);
    assert.ok(match, 'Invalid package metadata field');
    assert.ok(!result.has(match[1]), `Duplicate package metadata field: ${match[1]}`);
    current = match[1];
    result.set(current, match[2]);
  }
  return result;
}

function releaseIndex(release, path, lock) {
  const control = fields(release);
  assert.equal(control.get('Origin'), lock.repository.origin, 'Unexpected Termux repository origin');
  assert.equal(control.get('Suite'), lock.repository.distribution, 'Unexpected Termux repository suite');
  assert.equal(control.get('Codename'), lock.repository.codename, 'Unexpected Termux repository codename');
  assert.ok(control.get('Components')?.split(/\s+/).includes(lock.repository.component), 'Termux main component is missing');
  assert.ok(control.get('Architectures')?.split(/\s+/).includes(path.match(/binary-([^/]+)/)?.[1]), 'Termux architecture is missing');
  const entries = (control.get('SHA256') ?? '').split('\n').filter(Boolean).map(line => {
    const match = /^([a-f0-9]{64})\s+(\d+)\s+(\S+)$/.exec(line);
    assert.ok(match, 'Invalid SHA256 entry in signed Termux Release');
    return { sha256: match[1], size: Number(match[2]), path: match[3] };
  }).filter(row => row.path === path);
  assert.equal(entries.length, 1, `Signed Termux Release does not identify ${path} exactly once`);
  return entries[0];
}

function packageStanzas(index) {
  const result = new Map();
  for (const block of index.toString('utf8').split(/\n\s*\n/)) {
    if (!block.trim()) continue;
    const record = fields(block);
    const name = record.get('Package');
    if (!name) continue;
    const architecture = record.get('Architecture');
    const version = record.get('Version');
    assert.ok(architecture, `Package is missing architecture: ${name}`);
    assert.ok(version, `Package is missing version: ${name} (${architecture})`);
    const key = `${name}\0${architecture}\0${version}`;
    assert.ok(!result.has(key), `Duplicate package version in signed Termux index: ${name} (${architecture}, ${version})`);
    result.set(key, record);
  }
  return result;
}

export function assertValidSignature(status, fingerprint) {
  const valid = status.split('\n').some(line => {
    if (!line.startsWith('[GNUPG:] VALIDSIG ')) return false;
    const values = line.slice('[GNUPG:] VALIDSIG '.length).trim().split(/\s+/);
    return values[0] === fingerprint || values.at(-1) === fingerprint;
  });
  assert.ok(valid, 'Termux InRelease is not signed by the pinned Termux release key');
}

function lockedPackages(lock, arch, release, indexGzip) {
  const expected = lock.architectures[arch];
  assert.ok(expected, `Unsupported Termux architecture: ${arch}`);
  const relativeIndex = `${lock.repository.component}/binary-${arch}/Packages.gz`;
  const indexed = releaseIndex(release, relativeIndex, lock);
  assert.equal(indexGzip.length, indexed.size, `Termux package index size mismatch (${arch})`);
  assert.equal(sha256(indexGzip), indexed.sha256, `Termux package index digest mismatch (${arch})`);
  const records = packageStanzas(gunzipSync(indexGzip, { maxOutputLength: MAX_EXPANDED_INDEX }));
  for (const item of expected) {
    const record = records.get(`${item.name}\0${arch}\0${item.version}`);
    assert.ok(record, `Signed Termux index is missing ${item.name} (${arch})`);
    assert.deepEqual([
      record.get('Architecture'), record.get('Version'), record.get('Filename'),
      Number(record.get('Size')), record.get('SHA256'),
    ], [arch, item.version, item.filename, item.size, item.sha256], `Termux package lock mismatch: ${item.name} (${arch})`);
    assert.match(item.filename, /^pool\/[A-Za-z0-9_./+-]+\.deb$/);
    assert.ok(!item.filename.split('/').some(part => part === '.' || part === '..'), 'Unsafe locked Termux package path');
    if (item.depends) {
      const dependencies = (record.get('Depends') ?? '').split(',').map(value => value.trim().split(/[ (]/)[0]).filter(Boolean).sort();
      assert.deepEqual(dependencies, [...item.depends].sort(), `Termux dependency closure changed: ${item.name} (${arch})`);
    }
  }
  return expected;
}

function verifyPackageBytes(expected, arch, packageFiles) {
  for (const item of expected) {
    const data = packageFiles[item.name];
    assert.ok(data, `Downloaded Termux package is missing: ${item.name} (${arch})`);
    assert.equal(data.length, item.size, `Downloaded Termux package size mismatch: ${item.name} (${arch})`);
    assert.equal(sha256(data), item.sha256, `Downloaded Termux package digest mismatch: ${item.name} (${arch})`);
  }
}

export function verifySnapshot({ lock, arch, release, indexGzip, packageFiles }) {
  const expected = lockedPackages(lock, arch, release, indexGzip);
  verifyPackageBytes(expected, arch, packageFiles);
  return expected.map(item => ({ name: item.name, filename: item.filename, size: item.size, sha256: item.sha256 }));
}

function verifyInRelease(lock, key, inRelease, directory) {
  assert.equal(sha256(key), lock.repository.key.sha256, 'Pinned Termux repository key digest mismatch');
  const keyPath = join(directory, 'termux-autobuilds.gpg');
  const inReleasePath = join(directory, 'InRelease');
  const releasePath = join(directory, 'Release');
  writeFileSync(keyPath, key, { flag: 'wx', mode: 0o600 });
  writeFileSync(inReleasePath, inRelease, { flag: 'wx', mode: 0o600 });
  const result = spawnSync('gpgv', ['--status-fd', '1', '--keyring', keyPath, '--output', releasePath, inReleasePath], { encoding: 'utf8' });
  if (result.error) throw result.error;
  assert.equal(result.status, 0, `Termux InRelease signature verification failed: ${(result.stderr ?? '').trim()}`);
  assertValidSignature(result.stdout ?? '', lock.repository.key.fingerprint);
  return readFileSync(releasePath);
}

export function verifyTermuxInRelease(lock, key, inRelease) {
  const staging = mkdtempSync(join(tmpdir(), 'fls-termux-release-'));
  try {
    return verifyInRelease(lock, key, inRelease, staging);
  } finally {
    rmSync(staging, { recursive: true, force: true });
  }
}

export async function fetchTermuxSources(outputPath, arch, lock = JSON.parse(readFileSync(LOCK_PATH, 'utf8'))) {
  assert.equal(lock.format_version, 1, 'Unsupported Termux source lock version');
  assert.ok(Object.hasOwn(lock.architectures, arch), `Unsupported Termux architecture: ${arch}`);
  const output = resolve(outputPath);
  try {
    lstatSync(output);
    throw new Error(`Output directory already exists: ${output}`);
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  }
  const repository = lock.repository;
  assert.ok(repository.base_url.startsWith('https://') && repository.key.url.startsWith('https://'), 'Termux source URLs must use HTTPS');
  const inReleasePromise = downloadLimit(`${repository.base_url}/dists/${repository.distribution}/InRelease`, MAX_RELEASE);
  const key = readFileSync(join(ROOT, 'packaging/proot/termux-autobuilds.gpg'));
  const inRelease = await inReleasePromise;
  const staging = mkdtempSync(join(tmpdir(), 'fls-termux-sources-'));
  let outputCreated = false;
  try {
    const releaseData = verifyInRelease(lock, key, inRelease, staging);
    const release = releaseData.toString('utf8');
    const indexPath = `${repository.component}/binary-${arch}/Packages.gz`;
    const indexGzip = await downloadLimit(`${repository.base_url}/dists/${repository.distribution}/${indexPath}`, MAX_INDEX);
    const expected = lockedPackages(lock, arch, release, indexGzip);
    const packageFiles = {};
    for (const item of expected) {
      packageFiles[item.name] = await downloadLimit(`${repository.base_url}/${item.filename}`, MAX_PACKAGE);
    }
    verifyPackageBytes(expected, arch, packageFiles);

    mkdirSync(output, { recursive: false, mode: 0o700 });
    outputCreated = true;
    const files = [
      ['termux-autobuilds.gpg', key], ['InRelease', inRelease], ['Release', releaseData],
    ];
    files.push([`Packages-${arch}.gz`, indexGzip]);
    for (const [name, data] of Object.entries(packageFiles)) files.push([`${name}.deb`, data]);
    for (const [name, data] of files) writeFileSync(join(output, name), data, { flag: 'wx', mode: 0o600 });
    return { output, signer: repository.key.fingerprint, architecture: arch };
  } catch (error) {
    if (outputCreated) rmSync(output, { recursive: true, force: true });
    throw error;
  } finally {
    rmSync(staging, { recursive: true, force: true });
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    const output = process.argv[2];
    const arch = process.argv[3];
    assert.ok(output && ['aarch64', 'arm'].includes(arch) && process.argv.length === 4, 'Usage: node packaging/proot/fetch-termux-sources.mjs OUTPUT_DIRECTORY aarch64|arm');
    const result = await fetchTermuxSources(output, arch);
    console.log(JSON.stringify(result, null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
