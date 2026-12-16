import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { createGunzip } from 'node:zlib';
import { lstatSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { Readable } from 'node:stream';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '../..');
const LOCK_PATH = join(ROOT, 'packaging/proot/debian-rootfs.lock.json');
const MAX_JSON = 2 * 1024 * 1024;
const MAX_LAYER = 128 * 1024 * 1024;
const MAX_EXPANDED_LAYER = 512 * 1024 * 1024;
const DOWNLOAD_TIMEOUT_MS = 60000;
const ACCEPT = 'application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json';

function sha256(data) {
  return `sha256:${createHash('sha256').update(data).digest('hex')}`;
}

function descriptorMatches(actual, expected, label) {
  assert.ok(actual && expected, `Missing OCI ${label} descriptor`);
  assert.equal(actual.mediaType, expected.media_type, `Unexpected OCI ${label} media type`);
  assert.equal(actual.digest, expected.digest, `Unexpected OCI ${label} digest`);
  assert.equal(actual.size, expected.size, `Unexpected OCI ${label} size`);
  assert.match(expected.digest, /^sha256:[a-f0-9]{64}$/);
  assert.ok(Number.isSafeInteger(expected.size) && expected.size > 0, `Invalid OCI ${label} size`);
}

function decodeJSON(data, label) {
  let value;
  try {
    value = JSON.parse(data.toString('utf8'));
  } catch (error) {
    throw new Error(`Invalid OCI ${label} JSON: ${error.message}`);
  }
  assert.ok(value && typeof value === 'object' && !Array.isArray(value), `Invalid OCI ${label} object`);
  return value;
}

async function verifyLayerDiffID(data, expected, index) {
  const gunzip = createGunzip();
  const hash = createHash('sha256');
  let expandedSize = 0;
  for await (const chunk of Readable.from([data]).pipe(gunzip)) {
    expandedSize += chunk.length;
    assert.ok(expandedSize <= MAX_EXPANDED_LAYER, `OCI layer ${index} expands beyond the size limit`);
    hash.update(chunk);
  }
  assert.equal(`sha256:${hash.digest('hex')}`, expected, `OCI layer ${index} diff ID mismatch`);
}

export async function verifyRootfsSnapshot({ lock, arch, indexBytes, manifestBytes, configBytes, layerFiles }) {
  assert.equal(lock.format_version, 1, 'Unsupported Debian rootfs lock version');
  const image = lock.architectures[arch];
  assert.ok(image, `Unsupported Debian rootfs architecture: ${arch}`);
  assert.ok(indexBytes.length <= MAX_JSON, 'OCI image index exceeds the size limit');
  assert.equal(indexBytes.length, lock.index.size, 'OCI image index size mismatch');
  assert.equal(sha256(indexBytes), lock.index.digest, 'OCI image index digest mismatch');

  const index = decodeJSON(indexBytes, 'index');
  assert.equal(index.schemaVersion, 2, 'Unsupported OCI image index schema');
  assert.equal(index.mediaType, lock.index.media_type, 'Unexpected OCI image index media type');
  const platform = image.platform;
  const matches = index.manifests.filter(item => item.platform?.os === platform.os
    && item.platform?.architecture === platform.architecture
    && (item.platform?.variant ?? '') === (platform.variant ?? ''));
  assert.equal(matches.length, 1, `OCI index must identify ${arch} exactly once`);
  descriptorMatches(matches[0], image.manifest, `${arch} manifest`);
  assert.equal(matches[0].annotations?.['org.opencontainers.image.created'], image.created, 'OCI image creation date changed');
  assert.equal(matches[0].annotations?.['org.opencontainers.image.revision'], image.revision, 'OCI image source revision changed');
  assert.equal(matches[0].annotations?.['org.opencontainers.image.source'], lock.repository.source, 'OCI image source repository changed');
  assert.equal(matches[0].annotations?.['org.opencontainers.image.version'], lock.repository.release, 'OCI Debian release changed');

  assert.ok(manifestBytes.length <= MAX_JSON, 'OCI image manifest exceeds the size limit');
  assert.equal(manifestBytes.length, image.manifest.size, 'OCI image manifest size mismatch');
  assert.equal(sha256(manifestBytes), image.manifest.digest, 'OCI image manifest digest mismatch');
  const manifest = decodeJSON(manifestBytes, 'manifest');
  assert.equal(manifest.schemaVersion, 2, 'Unsupported OCI image manifest schema');
  assert.equal(manifest.mediaType, image.manifest.media_type, 'Unexpected OCI image manifest media type');
  descriptorMatches(manifest.config, image.config, 'config');
  assert.ok(Array.isArray(manifest.layers), 'OCI image layers are missing');
  assert.equal(manifest.layers.length, image.layers.length, 'OCI layer count changed');
  for (const [index, expected] of image.layers.entries()) descriptorMatches(manifest.layers[index], expected, `layer ${index}`);

  assert.ok(configBytes.length <= MAX_JSON, 'OCI image config exceeds the size limit');
  assert.equal(configBytes.length, image.config.size, 'OCI image config size mismatch');
  assert.equal(sha256(configBytes), image.config.digest, 'OCI image config digest mismatch');
  const config = decodeJSON(configBytes, 'config');
  assert.equal(config.os, platform.os, 'OCI image OS mismatch');
  assert.equal(config.architecture, platform.architecture, 'OCI image architecture mismatch');
  assert.equal(config.variant ?? '', platform.variant ?? '', 'OCI image architecture variant mismatch');
  assert.equal(config.rootfs?.type, 'layers', 'Unsupported OCI rootfs type');
  assert.ok(Array.isArray(config.rootfs.diff_ids), 'OCI diff IDs are missing');
  assert.equal(config.rootfs.diff_ids.length, image.layers.length, 'OCI diff ID count mismatch');
  assert.equal(layerFiles.length, image.layers.length, 'Downloaded OCI layer count mismatch');

  for (const [index, expected] of image.layers.entries()) {
    const data = layerFiles[index];
    assert.ok(data, `Downloaded OCI layer is missing: ${index}`);
    assert.equal(data.length, expected.size, `OCI layer ${index} size mismatch`);
    assert.equal(sha256(data), expected.digest, `OCI layer ${index} digest mismatch`);
    await verifyLayerDiffID(data, config.rootfs.diff_ids[index], index);
  }

  return { architecture: arch, manifest: image.manifest.digest, layers: image.layers.length };
}

async function requestBytes(url, { token, limit, accept }) {
  const response = await fetch(url, {
    headers: { accept, ...(token ? { authorization: `Bearer ${token}` } : {}) },
    signal: AbortSignal.timeout(DOWNLOAD_TIMEOUT_MS),
    redirect: 'follow',
  });
  assert.ok(response.ok, `OCI download failed (${response.status}): ${url}`);
  assert.ok(response.url.startsWith('https://'), `OCI download redirected away from HTTPS: ${url}`);
  const length = Number(response.headers.get('content-length'));
  assert.ok(!Number.isFinite(length) || length <= limit, `OCI download exceeds size limit: ${url}`);
  const data = Buffer.from(await response.arrayBuffer());
  assert.ok(data.length <= limit, `OCI download exceeds size limit: ${url}`);
  return data;
}

async function registryToken(lock) {
  const tokenBytes = await requestBytes(lock.repository.token_url, {
    limit: 64 * 1024,
    accept: 'application/json',
  });
  const body = decodeJSON(tokenBytes, 'registry token');
  const token = body.token ?? body.access_token;
  assert.ok(typeof token === 'string' && token.length > 0 && token.length <= 8192, 'Docker registry returned an invalid token');
  return token;
}

export async function fetchDebianRootfs(outputPath, arch, lock = JSON.parse(readFileSync(LOCK_PATH, 'utf8'))) {
  const image = lock.architectures[arch];
  assert.ok(image, `Unsupported Debian rootfs architecture: ${arch}`);
  const output = resolve(outputPath);
  try {
    lstatSync(output);
    throw new Error(`Output directory already exists: ${output}`);
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  }

  const token = await registryToken(lock);
  const indexBytes = await requestBytes(`${lock.repository.registry_url}/manifests/${lock.index.digest}`, {
    token, limit: MAX_JSON, accept: ACCEPT,
  });
  const manifestBytes = await requestBytes(`${lock.repository.registry_url}/manifests/${image.manifest.digest}`, {
    token, limit: MAX_JSON, accept: 'application/vnd.oci.image.manifest.v1+json',
  });
  const configBytes = await requestBytes(`${lock.repository.registry_url}/blobs/${image.config.digest}`, {
    token, limit: MAX_JSON, accept: image.config.media_type,
  });
  const layerFiles = [];
  for (const layer of image.layers) {
    layerFiles.push(await requestBytes(`${lock.repository.registry_url}/blobs/${layer.digest}`, {
      token, limit: MAX_LAYER, accept: layer.media_type,
    }));
  }
  const verified = await verifyRootfsSnapshot({ lock, arch, indexBytes, manifestBytes, configBytes, layerFiles });

  let outputCreated = false;
  try {
    mkdirSync(output, { recursive: false, mode: 0o700 });
    outputCreated = true;
    const files = [
      ['index.json', indexBytes], [`manifest-${arch}.json`, manifestBytes],
      [`config-${arch}.json`, configBytes],
      ...layerFiles.map((data, index) => [`rootfs-${arch}-layer-${String(index).padStart(2, '0')}.tar.gz`, data]),
    ];
    for (const [name, data] of files) writeFileSync(join(output, name), data, { flag: 'wx', mode: 0o600 });
    return { ...verified, output, index: lock.index.digest };
  } catch (error) {
    if (outputCreated) rmSync(output, { recursive: true, force: true });
    throw error;
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    const output = process.argv[2];
    const arch = process.argv[3];
    assert.ok(output && ['aarch64', 'arm'].includes(arch) && process.argv.length === 4, 'Usage: node packaging/proot/fetch-debian-rootfs.mjs OUTPUT_DIRECTORY aarch64|arm');
    console.log(JSON.stringify(await fetchDebianRootfs(output, arch), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
