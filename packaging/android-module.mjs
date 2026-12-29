import { dirname, join, resolve } from 'node:path';
import assert from 'node:assert/strict';
import { ROOT, command } from './release-common.mjs';

export function buildAndroidModule({ root = ROOT, go = 'go', binaryPath, outputPath, version, epoch }) {
  assert.equal(resolve(binaryPath), join(dirname(resolve(binaryPath)), 'fls-go'));
  command(go, ['run', './packaging/android-module', 'pack', '--from', dirname(resolve(binaryPath)),
    '--archive', resolve(outputPath), '--version', version, '--epoch', String(epoch)], { cwd: root });
}

export function verifyAndroidModule({ root = ROOT, go = 'go', archivePath, version, epoch, outDir }) {
  const output = outDir === undefined ? [] : ['--out', resolve(outDir)];
  command(go, ['run', './packaging/android-module', 'verify', '--archive', resolve(archivePath),
    '--version', version, '--epoch', String(epoch), ...output], { cwd: root });
  return outDir === undefined ? undefined : { binaryPath: resolve(outDir, 'fls-go') };
}
