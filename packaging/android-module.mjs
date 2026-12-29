import { dirname, join, resolve } from 'node:path';
import assert from 'node:assert/strict';
import { ROOT, command } from './release-common.mjs';

// buildAndroidModule packs the native panel ZIP. The chroot runtime archive
// and its release lock are mandatory members bound by pinned SHA-256.
export function buildAndroidModule({ root = ROOT, go = 'go', binaryPath, outputPath, version, epoch, rootfsPath, rootfsLock = 'packaging/proot/debian-rootfs.lock.json' }) {
  assert.equal(resolve(binaryPath), join(dirname(resolve(binaryPath)), 'fls-go'));
  assert.ok(rootfsPath, 'The native module build must supply the locked rootfs archive');
  command(go, ['run', './packaging/android-module', 'pack', '--from', dirname(resolve(binaryPath)),
    '--archive', resolve(outputPath), '--version', version, '--epoch', String(epoch),
    '--rootfs', resolve(rootfsPath), '--rootfs-lock', rootfsLock], { cwd: root });
}

export function verifyAndroidModule({ root = ROOT, go = 'go', archivePath, version, epoch, outDir, rootfsLock = 'packaging/proot/debian-rootfs.lock.json' }) {
  const output = outDir === undefined ? [] : ['--out', resolve(outDir)];
  command(go, ['run', './packaging/android-module', 'verify', '--archive', resolve(archivePath),
    '--version', version, '--epoch', String(epoch), '--rootfs-lock', resolve(rootfsLock), ...output], { cwd: root });
  return outDir === undefined ? undefined : { binaryPath: resolve(outDir, 'fls-go') };
}
