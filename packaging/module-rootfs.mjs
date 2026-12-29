// Ensures the locked Debian rootfs layer that the native Android module ZIP
// must carry. Verification is delegated to fetch-debian-rootfs.mjs (OCI
// index/manifest/config/layer digests); the result is cached by content hash.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { lstatSync, mkdirSync, readFileSync, renameSync, rmSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { ROOT, command } from './release-common.mjs';

export const MODULE_ROOTFS_LOCK = 'packaging/proot/debian-rootfs.lock.json';

function isRegularFile(path) {
  try { return lstatSync(path).isFile(); } catch { return false; }
}

function sha256Sync(path) {
  const hash = createHash('sha256');
  hash.update(readFileSync(path));
  return hash.digest('hex');
}

export function ensureModuleRootfs(root = ROOT, cacheDir = 'dist/cache/module-rootfs') {
  const lock = JSON.parse(readFileSync(join(root, MODULE_ROOTFS_LOCK), 'utf8'));
  const image = lock.architectures?.aarch64;
  assert.ok(image && Array.isArray(image.layers) && image.layers.length === 1, 'Module rootfs lock must pin exactly one aarch64 layer');
  const digest = String(image.layers[0].digest).replace(/^sha256:/, '');
  assert.match(digest, /^[a-f0-9]{64}$/, 'Module rootfs lock digest is malformed');
  // Operators may point at a previously fetched archive (for example a warm
  // CI cache). It is still fully digest-verified before use, never trusted.
  const preset = process.env.FLS_MODULE_ROOTFS_ARCHIVE;
  if (preset) {
    const provided = resolve(root, preset);
    assert.ok(isRegularFile(provided), 'FLS_MODULE_ROOTFS_ARCHIVE does not point at a regular file');
    assert.equal(sha256Sync(provided), digest, 'FLS_MODULE_ROOTFS_ARCHIVE does not match the release lock');
    return provided;
  }
  const cache = resolve(root, cacheDir);
  mkdirSync(cache, { recursive: true });
  const target = join(cache, `rootfs-aarch64-${digest.slice(0, 16)}.tar.gz`);
  if (isRegularFile(target) && sha256Sync(target) === digest) return target;
  const work = join(cache, `.download-${digest.slice(0, 16)}-${process.pid}`);
  rmSync(work, { recursive: true, force: true });
  // fetch-debian-rootfs verifies every OCI descriptor against the lock and
  // aborts on any mismatch before producing the layer file.
  command('node', ['packaging/proot/fetch-debian-rootfs.mjs', work, 'aarch64'], { cwd: root, timeout: 30 * 60 * 1000, maxBuffer: 64 * 1024 });
  const downloaded = join(work, 'rootfs-aarch64-layer-00.tar.gz');
  assert.ok(isRegularFile(downloaded), 'Rootfs fetch produced no layer archive');
  assert.equal(sha256Sync(downloaded), digest, 'Fetched rootfs layer does not match the release lock');
  renameSync(downloaded, target);
  rmSync(work, { recursive: true, force: true });
  return target;
}
