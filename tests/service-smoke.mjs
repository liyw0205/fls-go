import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';

const root = mkdtempSync(join(tmpdir(), 'fls-go-smoke-'));
const binary = join(root, process.platform === 'win32' ? 'fls-go.exe' : 'fls-go');
const manager = join(root, process.platform === 'win32' ? 'fls-goctl.exe' : 'fls-goctl');
const children = new Set();
function run(command, args) {
  const result = spawnSync(command, args, { encoding: 'utf8', timeout: 120000 });
  assert.equal(result.status, 0, result.stderr || result.error?.message);
  return result.stdout;
}
async function start(dataDir) {
  const child = spawn(binary, ['serve', '--listen', '127.0.0.1:0', '--data-dir', dataDir], { stdio: ['ignore', 'ignore', 'pipe'] });
  children.add(child);
  child.on('error', () => {});
  const lines = createInterface({ input: child.stderr });
  const ready = new Promise((resolve, reject) => {
    lines.on('line', line => { try { const message = JSON.parse(line); if (message.address) resolve(message.address); } catch {} });
    child.once('error', reject);
    child.once('exit', code => reject(new Error('startup exited: ' + code)));
  });
  let timer;
  try {
    const address = await Promise.race([ready, new Promise((_, reject) => { timer = setTimeout(() => reject(new Error('startup timeout')), 10000); })]);
    const response = await fetch('http://' + address + '/healthz', { signal: AbortSignal.timeout(3000) });
    assert.equal(response.status, 200);
    return { child, url: 'http://' + address, health: (await response.json()).data };
  } finally { clearTimeout(timer); }
}
async function stop(child, signal) {
  if (child.exitCode === null && child.signalCode === null) {
    const exited = once(child, 'exit');
    assert.ok(child.kill(signal));
    await exited;
  }
  children.delete(child);
}

try {
  for (const [path, entry] of [[binary, './cmd/fls-go'], [manager, './cmd/fls-goctl']]) run(process.env.GO ?? 'go', ['build', '-trimpath', '-o', path, entry]);
  const version = JSON.parse(run(binary, ['version', '--json']));
  assert.deepEqual(JSON.parse(run(manager, ['version', '--json'])), version);
  const dataDir = join(root, 'runtime');
  const first = await start(dataDir);
  assert.equal(first.health.web_sha256, version.web_sha256);
  assert.equal(first.health.version, version.version);
  assert.equal(first.health.commit, version.commit);
  const index = await (await fetch(first.url)).text();
  const assets = [...index.matchAll(/(?:src|href)="(\/assets\/[^" ]+)"/g)].map(match => match[1]);
  assert.ok(assets.some(path => path.endsWith('.js')) && assets.some(path => path.endsWith('.css')));
  for (const asset of assets) {
    const response = await fetch(first.url + asset);
    assert.equal(response.status, 200);
    assert.ok((await response.arrayBuffer()).byteLength > 0);
  }
  const missing = await fetch(first.url + '/api/v1/tasks');
  assert.equal(missing.status, 404);
  assert.equal((await missing.json()).error.code, 'not_found');
  const duplicate = spawnSync(binary, ['serve', '--listen', '127.0.0.1:0', '--data-dir', dataDir], { timeout: 3000, encoding: 'utf8' });
  assert.equal(duplicate.status, 6);
  assert.equal((await (await fetch(first.url + '/healthz')).json()).data.instance_id, first.health.instance_id);
  await stop(first.child, 'SIGTERM');
  const second = await start(dataDir);
  assert.notEqual(second.health.instance_id, first.health.instance_id);
  await stop(second.child, 'SIGKILL');
  const third = await start(dataDir);
  assert.notEqual(third.health.instance_id, second.health.instance_id);
  await stop(third.child, 'SIGTERM');
  console.log(JSON.stringify({ result: 'passed', version, checks: ['both CLI versions agree', 'real health', 'embedded JS/CSS nonempty', 'missing business API returns JSON 404', 'duplicate process exits 6', 'graceful shutdown releases lock', 'forced shutdown releases lock', 'restart uses new instance identity'] }, null, 2));
} finally {
  await Promise.all([...children].map(child => stop(child, 'SIGKILL')));
  rmSync(root, { recursive: true, force: true });
}
