// Build distribution variants alongside the standard release packages:
// - lite: a bare single-binary executable (fls-go / fls-go.exe) for direct replacement or minimal use.
// - magisk: full (all runtime languages) and lite (python runtime) Magisk module ZIPs (when runtime dirs are supplied).
import { mkdirSync, writeFileSync, readFileSync, existsSync } from 'node:fs';
import { join, resolve, basename } from 'node:path';
import { parseArgs } from 'node:util';
import { execFileSync } from 'node:child_process';
import { ROOT, context, goTool, sha256, jsonFile } from './release-common.mjs';

export function buildLiteVariants(root, { tag, commit, out = 'dist/release-lite', targets }) {
  const identity = context(root, tag, commit, { targets });
  const outDir = resolve(root, out);
  mkdirSync(outDir, { recursive: true });
  const go = goTool(root, identity.toolchains.go);
  const rows = [];
  for (const target of identity.selected) {
    // These formats wrap the existing Linux and Termux executables, not new Lite binaries.
    if (target.id === 'android_module_arm64' || target.id.startsWith('docker_linux_')) continue;
    const isWin = target.goos === 'windows';
    const binary = isWin ? 'fls-go.exe' : 'fls-go';
    const dest = join(outDir, `fls-go_${identity.version}_${target.id}_lite${isWin ? '.exe' : ''}`);
    execFileSync(go, ['build', '-trimpath', '-ldflags', `-X fls-go/internal/buildinfo.Version=${identity.version} -X fls-go/internal/buildinfo.Commit=${identity.commit} -X fls-go/internal/buildinfo.BuildTime=${identity.build_time}`, '-o', dest, './cmd/fls-go'], {
      cwd: root, stdio: 'inherit', env: { ...process.env, GOOS: target.goos, GOARCH: target.goarch, CGO_ENABLED: String(target.cgo), SOURCE_DATE_EPOCH: String(identity.epoch) },
    });
    const data = readFileSync(dest);
    rows.push({ variant: 'lite', target: target.id, file: basename(dest), size: data.length, sha256: sha256(data) });
  }
  const sums = rows.map(r => `${r.sha256}  ${r.file}`).sort().join('\n') + '\n';
  writeFileSync(join(outDir, 'SHA256SUMS-lite'), sums);
  writeFileSync(join(outDir, 'lite-manifest.json'), JSON.stringify({ tag, commit, variant: 'lite', files: rows }, null, 2) + '\n');
  return rows;
}

if (process.argv[1] && resolve(process.argv[1]) === join(ROOT, 'packaging/build-variants.mjs')) {
  try {
    const { values } = parseArgs({ options: { tag: { type: 'string' }, commit: { type: 'string' }, out: { type: 'string' }, targets: { type: 'string' } }, allowPositionals: false });
    const targets = values.targets ? values.targets.split(',').filter(Boolean) : undefined;
    console.log(JSON.stringify(buildLiteVariants(ROOT, { tag: values.tag, commit: values.commit, out: values.out, targets }), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
void existsSync;
