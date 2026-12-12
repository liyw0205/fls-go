import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { ROOT, sha256 } from './release-common.mjs';
import { assertNativeHost, collectNativeHost, inspectHostExecutable } from './native-host.mjs';

export const requiredNativeFileTests = [
  'TestWindowsDirectoryReopenUsesThePinnedObject',
  'TestWindowsFileReplacementPreservesOriginalBackupAndKnownCleanup',
  'TestWindowsReplacementRejectsBackupCollisionAndSharedTarget',
  'TestWindowsReplacementLocksAncestorNamesAndPrivateDACL',
  'TestWindowsReplacementPreservesTargetDACL',
  'TestWindowsReplacementRejectsUnprotectedStagingDirectory',
  'TestWindowsReplacementRetainsAmbiguousEvidenceWithoutCleanup',
  'TestWindowsWriterOriginalBindingRecoversFromPublicationBoundaries',
];

export function verifyNativeFileEvents(events) {
  assert.ok(Array.isArray(events) && events.length > 0, 'Missing native test events');
  const passed = new Map(requiredNativeFileTests.map(name => [name, 0]));
  let packagePassed = 0;
  for (const event of events) {
    assert.equal(event.Package, 'fls-go/internal/files', 'Unexpected native test package');
    assert.ok(!['fail', 'skip'].includes(event.Action), 'Failed or skipped native file test');
    if (event.Action === 'pass') {
      if (!event.Test) packagePassed++;
      if (passed.has(event.Test)) passed.set(event.Test, passed.get(event.Test) + 1);
    }
  }
  assert.equal(packagePassed, 1, 'Native test package did not complete');
  for (const [name, count] of passed) assert.equal(count, 3, `Missing complete native repetitions: ${name}`);
  return { package: 'fls-go/internal/files', repetitions: 3, required_tests: [...passed.keys()], skipped: 0 };
}

function execute(program, args, output) {
  const result = spawnSync(program, args, {
    cwd: ROOT, encoding: 'utf8', maxBuffer: 64 << 20, timeout: 18 * 60 * 1000,
    env: { ...process.env, GOMAXPROCS: '4', CGO_ENABLED: '0' },
  });
  writeFileSync(output, `${result.stdout || ''}${result.stderr || ''}`);
  assert.equal(result.status, 0, `${program}: ${result.error || result.stderr || result.stdout}`);
  return result.stdout;
}

export function runNativeFileUpdates() {
  const directory = join(ROOT, 'coverage/native-files');
  mkdirSync(directory, { recursive: true });
  const report = { scope: 'native_windows_amd64_files', result: 'running' };
  try {
    report.native_host = collectNativeHost();
    assertNativeHost({ goos: 'windows', goarch: 'amd64' }, report.native_host);
    const head = spawnSync('git', ['rev-parse', 'HEAD'], { cwd: ROOT, encoding: 'utf8' });
    assert.equal(head.status, 0);
    report.commit = head.stdout.trim();
    assert.match(report.commit, /^[a-f0-9]{40}$/);
    assert.equal(report.commit, process.env.SOURCE_COMMIT, 'Native source identity changed');
    writeFileSync(join(directory, 'native-files.json'), `${JSON.stringify(report, null, 2)}\n`);
    const go = process.env.GO || 'go';
    const binary = join(directory, 'files.test.exe');
    execute(process.execPath, ['scripts/go-tests.mjs', 'test', '-c', '-p', '1', '-o', binary, './internal/files'], join(directory, 'build.log'));
    assert.deepEqual(inspectHostExecutable(binary), { format: 'pe', arch: 'amd64' });
    report.binary_sha256 = sha256(readFileSync(binary));
    const json = execute(go, ['tool', 'test2json', '-t', '-p', 'fls-go/internal/files', binary, '-test.v=test2json', '-test.count=3', '-test.timeout=15m'], join(directory, 'tests.jsonl'));
    report.tests = verifyNativeFileEvents(json.split(/\r?\n/).filter(Boolean).map(line => JSON.parse(line)));
    report.result = 'passed';
    writeFileSync(join(directory, 'native-files.json'), `${JSON.stringify(report, null, 2)}\n`);
    console.log(JSON.stringify(report));
    return report;
  } catch (error) {
    report.result = 'failed';
    report.message = error.message;
    writeFileSync(join(directory, 'native-files.json'), `${JSON.stringify(report, null, 2)}\n`);
    throw error;
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try { runNativeFileUpdates(); }
  catch (error) { console.error(error.message); process.exitCode = 1; }
}
