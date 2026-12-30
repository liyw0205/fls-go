// Container release builder: turns pre-assembled runtime archives into the
// detached `runtime-vN` release material (SHA256SUMS + container-manifest.json).
// Deliberately NOT wired into the CI/release workflow: container environments
// version independently of the binaries; binary updates never rebuild them.
// Regenerating the python/full archives:
//   node packaging/proot/assemble-runtime.mjs <runtime-dir> aarch64 <termux-src> <rootfs-src> <apt-src> python|all
//   fls-go proot pack-runtime --source-dir <runtime-dir> --archive <out>.tar.gz --architecture aarch64
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { lstatSync, readFileSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { parseArgs } from 'node:util';
import { ROOT } from './release-common.mjs';

const ASSETS = [
  { file: 'fls-go-proot_python_arm64.tar.gz', key: 'proot_python', kind: 'proot', profile: 'python', architecture: 'aarch64' },
  { file: 'fls-go-proot_full_arm64.tar.gz', key: 'proot_full', kind: 'proot', profile: 'full', architecture: 'aarch64' },
  { file: 'fls-go-chroot_rootfs_arm64.tar.gz', key: 'chroot_rootfs', kind: 'chroot', profile: null, architecture: 'aarch64' },
];

async function sha256File(path) {
  const hash = createHash('sha256');
  await new Promise((resolveStream, reject) => {
    createReadStream(path).on('error', reject).on('data', chunk => hash.update(chunk)).on('end', resolveStream);
  });
  return hash.digest('hex');
}

function regular(path, label) {
  const info = lstatSync(path);
  assert.ok(info.isFile() && info.size > 0, `${label} must be a non-empty regular file: ${path}`);
  return info;
}

export async function buildContainerRelease({ directory, tag, minimumVersion = '0.1.2' }) {
  assert.match(tag, /^runtime-v[1-9][0-9]*$/, 'Container tag must look like runtime-vN');
  const lock = JSON.parse(readFileSync(join(ROOT, 'packaging/proot/debian-rootfs.lock.json'), 'utf8'));
  const pinnedLayer = String(lock.architectures.aarch64.layers[0].digest).replace(/^sha256:/, '');
  const aptLock = JSON.parse(readFileSync(join(ROOT, 'packaging/proot/debian-apt.lock.json'), 'utf8'));
  const assets = [];
  for (const item of ASSETS) {
    const path = join(directory, item.file);
    const info = regular(path, item.file);
    const sha256 = await sha256File(path);
    if (item.kind === 'chroot') assert.equal(sha256, pinnedLayer, `${item.file} differs from the pinned Debian rootfs layer`);
    assets.push({ name: item.file, kind: item.kind, profile: item.profile, architecture: item.architecture, size: info.size, sha256 });
  }
  const manifest = {
    format_version: 1,
    tag,
    repository: 'liyw0205/fls-go',
    minimum_fls_go_version: minimumVersion,
    sources: {
      rootfs_lock: 'packaging/proot/debian-rootfs.lock.json',
      rootfs_layer: `sha256:${pinnedLayer}`,
      apt_snapshot: aptLock.repository?.snapshot ?? null,
    },
    assets,
  };
  const sums = assets.map(asset => `${asset.sha256}  ${asset.name}\n`).sort().join('');
  writeFileSync(join(directory, 'SHA256SUMS'), sums);
  writeFileSync(join(directory, 'container-manifest.json'), JSON.stringify(manifest, null, 2) + '\n');
  return manifest;
}

if (process.argv[1] && resolve(process.argv[1]) === join(ROOT, 'packaging/build-container-release.mjs')) {
  try {
    const { values } = parseArgs({ options: { directory: { type: 'string' }, tag: { type: 'string' }, 'minimum-version': { type: 'string' } }, allowPositionals: false });
    assert.ok(values.directory && values.tag, 'Usage: node packaging/build-container-release.mjs --directory DIR --tag runtime-vN [--minimum-version X.Y.Z]');
    console.log(JSON.stringify(await buildContainerRelease({ directory: resolve(ROOT, values.directory), tag: values.tag, minimumVersion: values['minimum-version'] ?? '0.1.2' }), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
