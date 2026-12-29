import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, lstatSync, mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { gzipSync, gunzipSync } from 'node:zlib';

const BLOCK = 512;
const MAX_ARCHIVE = 128 * 1024 * 1024;
const empty = Buffer.alloc(0);
const end = Buffer.alloc(2 * BLOCK);
const payload = [
  ['fls-go', 'usr/local/bin/fls-go', 0o755],
  ['LICENSE', 'usr/local/share/doc/fls-go/LICENSE', 0o644],
  ['RUNNING.md', 'usr/local/share/doc/fls-go/RUNNING.md', 0o644],
  ['THIRD_PARTY_NOTICES', 'usr/local/share/doc/fls-go/THIRD_PARTY_NOTICES', 0o644],
];
const runtimeFiles = [
  ['entrypoint.sh', 'usr/local/libexec/fls-go/entrypoint', 0o755],
  ['restore.sh', 'usr/local/libexec/fls-go/restore-runtime', 0o755],
  ['python-env.sh', 'usr/local/libexec/fls-go/python-env', 0o755],
  ['apk.sh', 'usr/local/bin/apk', 0o755],
  ['path.sh', 'etc/profile.d/90-fls-go-path.sh', 0o644],
];
const directories = [
  ['data/', 0o700], ['usr/local/share/doc/', 0o755], ['usr/local/share/doc/fls-go/', 0o755],
  ['usr/local/libexec/', 0o755], ['usr/local/libexec/fls-go/', 0o755],
];
const sha256 = data => createHash('sha256').update(data).digest('hex');
const json = data => Buffer.from(JSON.stringify(data));
const base = JSON.parse(readFileSync(new URL('./docker-base.json', import.meta.url), 'utf8'));
const baseDirectory = fileURLToPath(new URL('../dist/docker-base/', import.meta.url));
const runtimeDirectory = fileURLToPath(new URL('./docker-runtime/', import.meta.url));
const path = '/usr/local/sbin:/usr/local/bin:/data/runtime/python/bin:/data/runtime/npm/bin:/usr/sbin:/usr/bin:/sbin:/bin';

function baseLayer(goarch) {
  const { architecture, sha256: compressedHash, diff_id: diffID } = base[goarch];
  const name = `alpine-minirootfs-${base.version}-${architecture}.tar.gz`;
  const cache = process.env.FLS_DOCKER_BASE_DIR || baseDirectory;
  const file = join(cache, name);
  let compressed;
  if (existsSync(file)) {
    compressed = readFile(file);
  } else {
    assert.ok(!process.env.FLS_DOCKER_BASE_DIR, `Missing offline Docker runtime base: ${file}`);
    compressed = execFileSync('curl', ['-q', '--fail', '--silent', '--show-error', '--location', '--proto', '=https',
      '--proto-redir', '=https', '--connect-timeout', '10', '--max-time', '90',
      `${base.repository}/${architecture}/${name}`], { maxBuffer: 16 * 1024 * 1024 });
  }
  assert.equal(sha256(compressed), compressedHash, `Pinned Alpine runtime checksum mismatch: ${name}`);
  const layer = gunzipSync(compressed, { maxOutputLength: 32 * 1024 * 1024 });
  assert.equal(sha256(layer), diffID, `Pinned Alpine runtime layer checksum mismatch: ${name}`);
  if (!existsSync(file)) {
    mkdirSync(cache, { recursive: true });
    try { writeFileSync(file, compressed, { flag: 'wx', mode: 0o644 }); }
    catch (error) { if (error.code !== 'EEXIST') throw error; }
  }
  return layer;
}

// Use a single USTAR header form with fixed POSIX ownership and no path
// prefixes or extension metadata, so verification and Docker see the same file.
function tarHeader({ name, mode, type, size }, epoch) {
  const header = Buffer.alloc(BLOCK);
  const number = (value, offset, length) => {
    const octal = value.toString(8);
    assert.ok(octal.length < length, 'Docker archive USTAR field overflow');
    header.write(octal.padStart(length - 1, '0'), offset, 'ascii');
  };
  assert.ok(Buffer.byteLength(name) <= 100, 'Docker archive path is too long');
  header.write(name);
  number(mode, 100, 8);
  number(0, 108, 8);
  number(0, 116, 8);
  number(size, 124, 12);
  number(epoch, 136, 12);
  header.fill(0x20, 148, 156);
  header.write(type, 156, 'ascii');
  header.write('ustar\x0000', 257, 'ascii');
  const checksum = header.reduce((sum, byte) => sum + byte, 0);
  header.write(checksum.toString(8).padStart(6, '0') + '\0 ', 148, 'ascii');
  return header;
}

function tar(entries, epoch) {
  const parts = [];
  for (const { name, data = empty, mode = 0o644, type = '0' } of entries) {
    parts.push(tarHeader({ name, mode, type, size: data.length }, epoch), data,
      Buffer.alloc((BLOCK - data.length % BLOCK) % BLOCK));
  }
  return Buffer.concat([...parts, end]);
}

function readTar(tarBytes, epoch) {
  const entries = new Map();
  const text = (header, start, end) => header.subarray(start, end).toString('ascii').split('\0', 1)[0].trim();
  const number = (header, start, end) => {
    const value = text(header, start, end);
    assert.match(value, /^[0-7]+$/, 'Invalid Docker archive USTAR number');
    return Number.parseInt(value, 8);
  };
  let offset = 0;
  while (offset + 2 * BLOCK <= tarBytes.length) {
    const header = tarBytes.subarray(offset, offset + BLOCK);
    if (header.equals(end.subarray(0, BLOCK))) {
      assert.ok(tarBytes.subarray(offset).equals(end), 'Invalid Docker archive end marker');
      return entries;
    }
    const name = text(header, 0, 100);
    const size = number(header, 124, 136);
    const mode = number(header, 100, 108);
    const type = text(header, 156, 157);
    assert.ok(name && !entries.has(name), 'Invalid or duplicate Docker archive path');
    assert.ok(type === '0' || (type === '5' && size === 0), 'Invalid Docker archive entry type');
    assert.ok(header.equals(tarHeader({ name, mode, type, size }, epoch)), 'Invalid Docker archive USTAR header');
    offset += BLOCK;
    assert.ok(offset + size <= tarBytes.length, 'Truncated Docker archive entry');
    entries.set(name, { data: tarBytes.subarray(offset, offset + size), mode, type });
    offset += Math.ceil(size / BLOCK) * BLOCK;
  }
  throw new Error('Missing Docker archive end marker');
}

function imageConfig(identity, target, digest) {
  return {
    created: new Date(identity.epoch * 1000).toISOString(),
    architecture: target.goarch,
    os: 'linux',
    config: {
      Entrypoint: ['/usr/local/libexec/fls-go/entrypoint'],
      Cmd: ['serve'],
      Env: ['HOME=/root', `PATH=${path}`, 'FLS_GO_DATA_DIR=/data', 'FLS_GO_LISTEN=0.0.0.0:5700',
        'FLS_GO_RUNTIME=docker', 'FLS_GO_RUNTIME_PREFIX=/data/runtime', 'NPM_CONFIG_PREFIX=/data/runtime/npm'],
      Volumes: { '/data': {} },
      ExposedPorts: { '5700/tcp': {} },
      Labels: {
        'org.opencontainers.image.version': identity.tag,
        'org.opencontainers.image.revision': identity.commit,
        'org.opencontainers.image.base.name': `alpinelinux.org/alpine-minirootfs:${base.version}`,
        'org.opencontainers.image.base.digest': `sha256:${base[target.goarch].sha256}`,
      },
    },
    rootfs: { type: 'layers', diff_ids: [`sha256:${base[target.goarch].diff_id}`, `sha256:${digest}`] },
  };
}

export function dockerImageTag(identity, target) {
  assert.ok(target.goos === 'linux' && ['amd64', 'arm64'].includes(target.goarch) && target.cgo === 0,
    'Docker images require static linux/amd64 or linux/arm64 release targets');
  return `fls-go:${identity.tag}-${target.goarch}`;
}

function imageManifest(imageTag, configName, layerNames) {
  return [{ Config: configName, RepoTags: [imageTag], Layers: layerNames }];
}

function readFile(path) {
  const stat = lstatSync(path);
  assert.ok(stat.isFile() && stat.size > 0 && stat.size <= MAX_ARCHIVE, `Invalid Docker release file: ${path}`);
  return readFileSync(path);
}

export function buildDockerArchive({ staging, identity, target }) {
  const imageTag = dockerImageTag(identity, target);
  const layer = tar([
    ...directories.map(([name, mode]) => ({ name, mode, type: '5' })),
    ...payload.map(([source, name, mode]) => ({ name, mode, data: readFile(join(staging, source)) })),
    ...runtimeFiles.map(([source, name, mode]) => ({ name, mode, data: readFile(join(runtimeDirectory, source)) })),
  ], identity.epoch);
  const digest = sha256(layer);
  const config = json(imageConfig(identity, target, digest));
  const configName = `${sha256(config)}.json`;
  const layerName = `${digest}/layer.tar`;
  const baseName = `${base[target.goarch].diff_id}/layer.tar`;
  const archive = tar([
    { name: 'manifest.json', data: json(imageManifest(imageTag, configName, [baseName, layerName])) },
    { name: configName, data: config },
    { name: baseName, data: baseLayer(target.goarch) },
    { name: layerName, data: layer },
  ], identity.epoch);
  return gzipSync(archive, { level: 9 });
}

export function inspectDockerArchive({ archive, identity, target, outDir }) {
  const imageTag = dockerImageTag(identity, target);
  const bytes = Buffer.isBuffer(archive) ? archive : readFile(archive);
  const files = readTar(gunzipSync(bytes, { maxOutputLength: MAX_ARCHIVE }), identity.epoch);
  const manifest = JSON.parse(files.get('manifest.json')?.data ?? 'null');
  assert.ok(Array.isArray(manifest) && manifest.length === 1, 'Invalid Docker archive image manifest');
  const [{ Config: configName, Layers: [baseName, layerName] = [] }] = manifest;
  const config = files.get(configName);
  const rootfs = files.get(baseName);
  const layer = files.get(layerName);
  assert.ok(files.size === 4 && config?.type === '0' && rootfs?.type === '0' && layer?.type === '0' && files.get('manifest.json').type === '0',
    'Invalid Docker archive config or layer');
  const digest = sha256(layer.data);
  const diffID = base[target.goarch].diff_id;
  assert.deepEqual(manifest, imageManifest(imageTag, `${sha256(config.data)}.json`, [`${diffID}/layer.tar`, `${digest}/layer.tar`]),
    'Docker archive image tag or descriptor digest mismatch');
  assert.equal(sha256(rootfs.data), diffID, 'Docker archive pinned Alpine layer mismatch');
  assert.deepEqual(JSON.parse(config.data), imageConfig(identity, target, digest), 'Docker archive image config mismatch');

  const contents = readTar(layer.data, identity.epoch);
  assert.equal(contents.size, payload.length + directories.length + runtimeFiles.length, 'Unexpected Docker layer contents');
  for (const [path, mode] of directories) {
    const entry = contents.get(path);
    assert.ok(entry?.type === '5' && entry.mode === mode, `Invalid Docker layer directory: ${path}`);
  }
  for (const [, path, mode] of payload) {
    const entry = contents.get(path);
    assert.ok(entry?.type === '0' && entry.mode === mode && entry.data.length > 0, `Invalid Docker layer file: ${path}`);
  }
  for (const [source, path, mode] of runtimeFiles) {
    const entry = contents.get(path);
    assert.ok(entry?.type === '0' && entry.mode === mode && entry.data.equals(readFile(join(runtimeDirectory, source))),
      `Invalid Docker runtime file: ${path}`);
  }
  assert.ok(lstatSync(outDir).isDirectory() && readdirSync(outDir).length === 0, 'Docker inspection output must be an empty directory');
  for (const [name, path, mode] of payload) writeFileSync(join(outDir, name), contents.get(path).data, { flag: 'wx', mode });
  return { imageTag };
}
