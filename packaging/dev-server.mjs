import { spawn, spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync, openSync, closeSync, mkdirSync, readFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { resolve, join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const detached = process.argv.includes('--detach');
const listen = process.env.FLS_GO_LISTEN ?? '127.0.0.1:15700';
if (detached) mkdirSync(join(root, '.test-fls-go'), { recursive: true, mode: 0o700 });
const configured = process.env.FLS_GO_TEST_DATA_DIR ? resolve(process.env.FLS_GO_TEST_DATA_DIR) : null;
if (configured && !configured.startsWith(join(root, 'doc/verification/G05/'))) throw new Error('Test data must stay under doc/verification/G05');
const working = configured ?? (detached ? mkdtempSync(join(root, '.test-fls-go', 'preview-')) : mkdtempSync(join(tmpdir(), 'fls-go-web-')));
mkdirSync(working, { recursive: true, mode: 0o700 });
const binary = join(working, process.platform === 'win32' ? 'fls-go.exe' : 'fls-go');
const build = spawnSync(process.env.GO ?? 'go', ['build', '-trimpath', '-o', binary, './cmd/fls-go'], { cwd: root, stdio: 'inherit' });
if (build.status !== 0) { if (!detached) rmSync(working, { recursive: true, force: true }); process.exit(build.status ?? 1); }
const log = detached ? openSync(join(working, 'service.log'), 'a', 0o600) : null;
const child = spawn(binary, ['serve', '--listen', listen, '--data-dir', join(working, 'runtime')], { cwd: root, detached, stdio: detached ? ['ignore', log, log] : 'inherit' });
child.on('error', error => { console.error(error.message); process.exitCode = 1; });
if (detached) {
  closeSync(log);
  let address;
  for (let attempt = 0; attempt < 100; attempt++) {
    if (child.exitCode !== null) break;
    const records = readFileSync(join(working, 'service.log'), 'utf8').trim().split('\n');
    for (const line of records) { try { const record = JSON.parse(line); if (record.address) address = record.address; } catch {} }
    if (address) break;
    await new Promise(resolve => setTimeout(resolve, 50));
  }
  if (!address) { child.kill(); console.error('Preview failed to start; see ' + join(working, 'service.log')); process.exitCode = 1; }
  else {
    const response = await fetch(`http://${address}/healthz`, { signal: AbortSignal.timeout(3000) });
    if (!response.ok) { child.kill(); throw new Error('Preview health check failed'); }
    console.log(JSON.stringify({ pid: child.pid, url: `http://${address}`, data_dir: join(working, 'runtime'), log: join(working, 'service.log') }));
  }
  child.unref();
} else {
  for (const signal of ['SIGINT', 'SIGTERM']) process.on(signal, () => child.kill(signal));
  child.on('exit', code => { rmSync(working, { recursive: true, force: true }); process.exitCode = code ?? 1; });
}
