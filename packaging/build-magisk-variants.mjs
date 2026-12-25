// Build Magisk module variants for release: `full` (all languages) and `lite` (python runtime).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync, lstatSync } from 'node:fs';
import { join, resolve, relative } from 'node:path';
import { parseArgs } from 'node:util';
import { pathToFileURL } from 'node:url';

import { ROOT, command, goTool, githubOutputs, parseTag, sha256 } from './release-common.mjs';
import { buildReleasePackages } from './build-release.mjs';
import { buildWeb } from './build-web.mjs';
import { PROFILE_PACKAGES } from './proot/resolve-debian-packages.mjs';
import { assembleRuntime } from './proot/assemble-runtime.mjs';
import { fetchTermuxSources } from './proot/fetch-termux-sources.mjs';
import { fetchDebianRootfs } from './proot/fetch-debian-rootfs.mjs';
import { fetchDebianAptSources } from './proot/fetch-debian-apt.mjs';

export async function buildMagiskVariant(root, { tag, commit, runtimeProfile = 'all', workDir = 'dist/magisk-build', out = 'dist/magisk-release' }) {
  const version = tag.replace(/^v/, '');
  const epoch = Number(command('git', ['show', '-s', '--format=%ct', commit], { cwd: root }).trim());
  const toolchains = JSON.parse(readFileSync(join(root, 'packaging/toolchains.json'), 'utf8'));
  const build = resolve(root, workDir, runtimeProfile);
  const outDir = resolve(root, out);
  mkdirSync(build, { recursive: true });
  mkdirSync(outDir, { recursive: true });

  const termuxDir = join(build, 'termux');
  const rootfsDir = join(build, 'rootfs');
  const aptDir = join(build, `apt-${runtimeProfile}`);
  const runtimeDir = join(build, `runtime-${runtimeProfile}`);

  if (!lstatSync(join(termuxDir, 'manifest.json'), { throwIfNoEntry: false })?.isFile()) {
    await fetchTermuxSources(termuxDir, 'aarch64');
  }
  if (!lstatSync(join(rootfsDir, 'manifest.json'), { throwIfNoEntry: false })?.isFile()) {
    await fetchDebianRootfs(rootfsDir, 'aarch64');
  }
  if (!lstatSync(join(aptDir, 'manifest.json'), { throwIfNoEntry: false })?.isFile()) {
    await fetchDebianAptSources(aptDir, 'aarch64', rootfsDir, runtimeProfile);
  }
  if (!lstatSync(join(runtimeDir, 'manifest.json'), { throwIfNoEntry: false })?.isFile()) {
    await assembleRuntime(runtimeDir, 'aarch64', { termuxSources: termuxDir, debianRootfs: rootfsDir, aptSources: aptDir, profile: runtimeProfile });
  }

  const variantLabel = runtimeProfile === 'all' ? 'full' : 'lite';
  const parsed = parseTag(tag);
  const identity = {
    tag: `v${version}`, version, channel: parsed.channel, commit, epoch,
    build_time: new Date(epoch * 1000).toISOString(), toolchains,
    selected: [
      { id: 'termux_arm64', goos: 'android', goarch: 'arm64', format: 'tar.gz', cgo: 0 },
      { id: 'linux_arm64', goos: 'linux', goarch: 'arm64', format: 'tar.gz', cgo: 0 },
    ],
  };
  if (parsed.channel === 'stable') buildWeb(root, { tag, commit, targets: identity.selected.map(t => t.id) });
  else buildWeb(root, { ci: true, commit, version });
  const packagesOut = `dist/magisk-build/${runtimeProfile}/packages`;
  const rows = buildReleasePackages(root, { out: packagesOut, target: 'termux_arm64' }, identity);
  rows.push(...buildReleasePackages(root, { out: packagesOut, target: 'linux_arm64' }, identity));

  const runtimeArchive = join(build, `runtime-${variantLabel}.tar.gz`);
  const go = goTool(root, toolchains.go);
  const cli = join(build, 'fls-go');
  command(go, ['build', '-trimpath', '-o', cli, './cmd/fls-go'], { cwd: root, env: { ...process.env, GOOS: 'linux', GOARCH: 'arm64', CGO_ENABLED: '0' } });
  const packedRuntime = JSON.parse(command(cli, ['proot', 'pack-runtime', '--source-dir', runtimeDir, '--archive', runtimeArchive, '--architecture', 'aarch64', '--json'], { cwd: root, timeout: 30 * 60 * 1000, maxBuffer: 1024 * 1024 }));
  assert.equal(packedRuntime.state, 'packed');

  const unpacked = join(build, `unpacked-${variantLabel}`);
  mkdirSync(unpacked, { recursive: true });
  const dirs = {};
  for (const target of identity.selected) {
    const row = rows.find(r => r.target === target.id) || { asset: `fls-go_${version}_${target.id}.tar.gz` };
    const dest = join(unpacked, target.id);
    mkdirSync(dest, { recursive: true });
    const extracted = JSON.parse(command(go, ['run', './packaging/archive', 'extract', '--archive', join(root, packagesOut, row.asset), '--out', dest], { cwd: root }));
    dirs[target.id] = join(dest, extracted.root);
  }

  const moduleArchive = join(outDir, `fls-go_${version}_android_module_arm64_${variantLabel}.zip`);
  const packed = JSON.parse(command(cli, [
    'proot', 'pack-module', '--native-package-dir', dirs.termux_arm64, '--package-dir', dirs.linux_arm64,
    '--archive', runtimeArchive, '--archive-sha256', packedRuntime.sha256, '--destination', moduleArchive, '--json',
  ], { cwd: root, timeout: 30 * 60 * 1000, maxBuffer: 1024 * 1024 }));
  assert.equal(packed.state, 'packed');
  return { variant: variantLabel, profile: runtimeProfile, asset: relative(root, moduleArchive), size: sha256Size(moduleArchive), sha256: packed.sha256 };
}

function sha256Size(path) { return readFileSync(path).length; }

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    const { values } = parseArgs({ options: { tag: { type: 'string' }, commit: { type: 'string' }, profile: { type: 'string', default: 'all' }, out: { type: 'string', default: 'dist/magisk-release' }, 'work-dir': { type: 'string', default: 'dist/magisk-build' } }, allowPositionals: false });
    const profiles = values.profile === 'both' ? ['all', 'python'] : [values.profile];
    const results = [];
    for (const p of profiles) results.push(await buildMagiskVariant(ROOT, { tag: values.tag, commit: values.commit, runtimeProfile: p, out: values.out, workDir: values['work-dir'] }));
    console.log(JSON.stringify(results, null, 2));
    githubOutputs({ asset_paths: results.map(r => r.asset).join('\n') });
  } catch (error) {
    console.error(error);
    process.exitCode = 1;
  }
}
