import { spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..');

function files(directory) {
  return readdirSync(directory, { withFileTypes: true }).filter(entry => !['node_modules', 'dist'].includes(entry.name)).flatMap(entry => {
    const path = join(directory, entry.name);
    return entry.isDirectory() ? files(path) : [path];
  });
}

export function testOverlay(root = ROOT) {
  const input = join(root, 'tests/go');
  const tests = files(input).filter(path => path.endsWith('_test.go')).sort();
  if (!tests.length) throw new Error('No Go test inputs found in tests/go');
  const Replace = {};
  for (const path of tests) {
    const source = join(root, relative(input, path));
    const packageDir = dirname(source);
    if (!existsSync(packageDir) || !readdirSync(packageDir).some(name => name.endsWith('.go') && !name.endsWith('_test.go'))) {
      throw new Error(`Go test input has no source package: ${relative(root, path)}`);
    }
    Replace[source] = path;
  }
  for (const directory of ['cmd', 'internal', 'web']) {
    if (!existsSync(join(root, directory))) continue;
    const leftovers = files(join(root, directory)).filter(path => path.endsWith('_test.go'));
    if (leftovers.length) throw new Error(`Go tests must live in tests/go: ${relative(root, leftovers[0])}`);
  }
  return { Replace };
}

export function runGo(args, root = ROOT) {
  const [command, ...flags] = args;
  if (!['test', 'vet', 'list'].includes(command)) throw new Error('Usage: node scripts/go-tests.mjs <test|vet|list> [Go arguments]');
  const overlay = testOverlay(root);
  const temporary = mkdtempSync(join(tmpdir(), 'fls-go-tests-'));
  const go = process.env.GO || 'go';
  try {
    const path = join(temporary, 'overlay.json');
    writeFileSync(path, JSON.stringify(overlay));
    console.error(`Go overlay: ${Object.keys(overlay.Replace).length} test files`);
    const result = spawnSync(go, [command, '-overlay', path, ...flags], {
      cwd: root, env: { ...process.env, GO: go }, stdio: 'inherit',
    });
    if (result.error) throw result.error;
    return result.status ?? 1;
  } finally {
    rmSync(temporary, { recursive: true, force: true });
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try { process.exitCode = runGo(process.argv.slice(2)); }
  catch (error) { console.error(error.message); process.exitCode = 1; }
}
