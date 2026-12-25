import assert from 'node:assert/strict';
import { test } from 'node:test';
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { ROOT } from '../packaging/release-common.mjs';
import { testOverlay } from '../scripts/go-tests.mjs';

function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), 'fls test layout '));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const put = (path, data) => {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), data);
  };
  put('tests/go/go.mod', 'module test-inputs\n');
  return { root, put };
}

test('Go overlay retains package paths, private tests and platform suffixes', t => {
  const { root, put } = fixture(t);
  put('internal/sample/sample.go', 'package sample\n');
  put('tests/go/internal/sample/sample_test.go', 'package sample\n');
  put('tests/go/internal/sample/sample_windows_test.go', 'package sample\n');
  const { Replace } = testOverlay(root);
  assert.deepEqual(Replace, {
    [join(root, 'internal/sample/sample_test.go')]: join(root, 'tests/go/internal/sample/sample_test.go'),
    [join(root, 'internal/sample/sample_windows_test.go')]: join(root, 'tests/go/internal/sample/sample_windows_test.go'),
  });
  assert.ok(!existsSync(join(root, 'internal/sample/sample_test.go')));
});

test('Go overlay rejects empty, orphaned and leftover test inputs', t => {
  const { root, put } = fixture(t);
  assert.throws(() => testOverlay(root), /No Go test inputs/);
  put('tests/go/internal/sample/sample_test.go', 'package sample\n');
  assert.throws(() => testOverlay(root), /no source package/);
  put('internal/sample/sample.go', 'package sample\n');
  put('internal/sample/leftover_test.go', 'package sample\n');
  assert.throws(() => testOverlay(root), /must live in tests\/go/);
});

test('Go test command cannot succeed with missing test inputs', t => {
  const { root } = fixture(t);
  mkdirSync(join(root, 'scripts'));
  copyFileSync(join(ROOT, 'scripts/go-tests.mjs'), join(root, 'scripts/go-tests.mjs'));
  const result = spawnSync(process.execPath, ['scripts/go-tests.mjs', 'test', './...'], { cwd: root, encoding: 'utf8' });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /No Go test inputs/);
});

test('Repository test inputs stay outside production sources with all checks wired', () => {
  assert.ok(Object.keys(testOverlay().Replace).length);
  const walk = path => readdirSync(path, { withFileTypes: true }).flatMap(entry => {
    if (['node_modules', 'dist'].includes(entry.name)) return [];
    return entry.isDirectory() ? walk(join(path, entry.name)) : [join(path, entry.name)];
  });
  assert.deepEqual(walk(join(ROOT, 'web/src')).filter(path => /\.(test|spec)\./.test(path)), []);
  assert.ok(!existsSync(join(ROOT, 'web/src/test')));
  assert.ok(!existsSync(join(ROOT, 'web/e2e')));
  assert.match(readFileSync(join(ROOT, 'tests/go/go.mod'), 'utf8'), /^module /m);
  const unitTests = walk(join(ROOT, 'tests/web/unit')).filter(path => path.endsWith('.test.ts'));
  assert.ok(unitTests.length > 0, 'Unit tests must live under tests/web/unit');
  const e2eSpecs = readdirSync(join(ROOT, 'tests/web/e2e')).filter(name => name.endsWith('.spec.ts'));
  assert.ok(e2eSpecs.length > 0, 'E2E specs must live under tests/web/e2e');
  assert.ok(JSON.parse(readFileSync(join(ROOT, 'web/package.json'), 'utf8')).scripts.typecheck.includes('tests/web/tsconfig.json'));
  assert.match(readFileSync(join(ROOT, 'scripts/check.sh'), 'utf8'), /scripts\/go-tests\.mjs vet/);
});
