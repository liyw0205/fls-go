import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync, lstatSync } from 'node:fs';
import { parseArgs } from 'node:util';
import { join, resolve, relative } from 'node:path';

import { ROOT, command, goTool, githubOutputs, jsonFile, platformMatrix, sha256 } from './release-common.mjs';
import { buildReleasePackages } from './build-release.mjs';
import { buildWeb } from './build-web.mjs';
import { PROFILE_PACKAGES } from './proot/resolve-debian-packages.mjs';

function absent(path) {
  try {
    lstatSync(path);
    throw new Error(`Refusing to reuse candidate output: ${path}`);
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  }
}

function git(root, args) {
  return command('git', args, { cwd: root }).trim();
}

export function buildModuleCandidate(root, { commit, runId, runtimeDir, profile = 'all' }) {
  assert.match(commit ?? '', /^[a-f0-9]{40}$/, 'Candidate commit must be a full Git object ID');
  assert.match(runId ?? '', /^[1-9][0-9]*$/, 'Candidate run ID must be positive');
  assert.equal(git(root, ['rev-parse', 'HEAD']), commit, 'Candidate checkout differs from its source commit');
  assert.equal(git(root, ['status', '--porcelain']), '', 'Candidate source tree must be clean');
  assert.equal(git(root, ['rev-parse', 'refs/remotes/origin/main']), commit, 'Candidate must use the current main tip');

  const output = join(root, 'dist/android-module-candidate');
  const build = join(output, 'build');
  const artifact = join(output, 'artifact');
  absent(output);
  const runtimeInfo = lstatSync(runtimeDir);
  assert.ok(runtimeInfo.isDirectory() && !runtimeInfo.isSymbolicLink(), 'Assembled runtime must be a real directory');
  const packageJSON = jsonFile(join(root, 'web/package.json'));
  const version = `${packageJSON.version}-dev.${runId}`;
  assert.match(version, /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-dev\.[1-9][0-9]*$/);
  const toolchains = jsonFile(join(root, 'packaging/toolchains.json'));
  const epoch = Number(git(root, ['show', '-s', '--format=%ct', commit]));
  assert.ok(Number.isSafeInteger(epoch) && epoch >= 315532800, 'Invalid candidate source epoch');
  const targets = platformMatrix(jsonFile(join(root, 'packaging/platforms.json')))
    .filter(target => ['termux_arm64', 'linux_arm64'].includes(target.id));
  assert.equal(targets.length, 2, 'Candidate requires the existing Android and Linux arm64 packages');

  const identity = {
    tag: '',
    version,
    channel: 'dev',
    commit,
    epoch,
    build_time: new Date(epoch * 1000).toISOString(),
    toolchains,
    selected: targets,
  };
  buildWeb(root, { ci: true, commit, version });
  const go = goTool(root, toolchains.go);
  const rows = buildReleasePackages(root, { out: 'dist/android-module-candidate/build/packages' }, identity);
  assert.deepEqual(rows.map(row => row.target).sort(), ['linux_arm64', 'termux_arm64']);

  const runtimeManifest = jsonFile(join(runtimeDir, 'manifest.json'));
  assert.equal(runtimeManifest.architecture, 'aarch64');
  const installed = new Set(runtimeManifest.sources?.debian_apt?.installed?.packages?.map(item => item.name));
  const profilePackages = profile === 'all' ? PROFILE_PACKAGES.all : PROFILE_PACKAGES[profile];
  assert.ok(profilePackages?.length > 0, 'Unknown runtime profile');
  assert.ok(profilePackages.every(name => installed.has(name)), 'Runtime does not contain the locked ' + profile + ' profile');

  const runtimeArchive = join(build, 'runtime.tar.gz');
  const cli = join(build, 'fls-go');
  mkdirSync(build, { recursive: true });
  mkdirSync(artifact, { recursive: true });
  command(go, ['build', '-trimpath', '-o', cli, './cmd/fls-go'], {
    cwd: root,
    env: { ...process.env, GOOS: 'linux', GOARCH: 'arm64', CGO_ENABLED: '0', SOURCE_DATE_EPOCH: String(epoch) },
  });
  const runtimeResult = JSON.parse(command(cli, [
    'proot', 'pack-runtime', '--source-dir', runtimeDir, '--archive', runtimeArchive,
    '--architecture', 'aarch64', '--json',
  ], { timeout: 30 * 60 * 1000, maxBuffer: 1024 * 1024 }));
  assert.equal(runtimeResult.state, 'packed');
  assert.match(runtimeResult.sha256, /^[a-f0-9]{64}$/);

  const unpacked = join(build, 'unpacked');
  const packageDirectories = {};
  mkdirSync(unpacked, { recursive: true });
  for (const row of rows) {
    const archive = join(root, 'dist/android-module-candidate/build/packages', row.asset);
    const destination = join(unpacked, row.target);
    mkdirSync(destination);
    const extracted = JSON.parse(command(go, ['run', './packaging/archive', 'extract', '--archive', archive, '--out', destination]));
    packageDirectories[row.target] = join(destination, extracted.root);
  }
  const moduleArchive = join(artifact, `fls-go_${version}_android_module_arm64_${profile}.zip`);
  const packed = JSON.parse(command(cli, [
    'proot', 'pack-module', '--native-package-dir', packageDirectories.termux_arm64,
    '--package-dir', packageDirectories.linux_arm64, '--archive', runtimeArchive,
    '--archive-sha256', runtimeResult.sha256, '--destination', moduleArchive, '--json',
  ], { timeout: 30 * 60 * 1000, maxBuffer: 1024 * 1024 }));
  assert.equal(packed.state, 'packed');
  assert.equal(packed.version, version);
  assert.equal(packed.sha256, sha256(readFileSync(moduleArchive)));
  const inspected = JSON.parse(command(cli, ['proot', 'inspect-module', '--archive', moduleArchive, '--json'], {
    timeout: 30 * 60 * 1000,
    maxBuffer: 1024 * 1024,
  }));
  assert.deepEqual([inspected.state, inspected.version, inspected.sha256], ['verified', version, packed.sha256]);

  const metadata = {
    format_version: 1,
    kind: 'android_module_candidate',
    version,
    commit,
    source_date_epoch: epoch,
    workflow_run_id: Number(runId),
    runtime_profile: profile,
    runtime_manifest_sha256: sha256(readFileSync(join(runtimeDir, 'manifest.json'))),
    module_sha256: packed.sha256,
    packages: rows.map(row => ({ target: row.target, sha256: row.sha256 })),
    inspection: 'passed',
  };
  writeFileSync(join(artifact, 'candidate.json'), `${JSON.stringify(metadata, null, 2)}\n`, { flag: 'wx', mode: 0o644 });
  writeFileSync(join(artifact, 'SHA256SUMS'), `${packed.sha256}  ${relative(artifact, moduleArchive)}\n`, { flag: 'wx', mode: 0o644 });
  const artifactName = `android-module-${runId}-${commit.slice(0, 12)}`;
  githubOutputs({ artifact_name: artifactName, version });
  return { artifact: relative(root, moduleArchive), artifact_name: artifactName, version, commit, sha256: packed.sha256 };
}

if (process.argv[1] && resolve(process.argv[1]) === join(ROOT, 'packaging/build-module-candidate.mjs')) {
  try {
    const { values } = parseArgs({ options: { commit: { type: 'string' }, 'run-id': { type: 'string' }, 'runtime-dir': { type: 'string' }, profile: { type: 'string', default: 'all' } }, allowPositionals: false });
    assert.ok(values.commit && values['run-id'] && values['runtime-dir'], 'Commit, run ID and assembled runtime directory are required');
    console.log(JSON.stringify(buildModuleCandidate(ROOT, { commit: values.commit, runId: values['run-id'], runtimeDir: resolve(ROOT, values['runtime-dir']), profile: values.profile }), null, 2));
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }
}
