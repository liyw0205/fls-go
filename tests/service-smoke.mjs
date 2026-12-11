import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { existsSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import { mfaSmoke } from '../packaging/mfa-smoke.mjs';
import { notificationSmoke } from '../packaging/notification-smoke.mjs';
import { operationSmoke } from '../packaging/operation-smoke.mjs';
import { taskSmoke } from '../packaging/task-smoke.mjs';
import { videoSmoke } from '../packaging/video-smoke.mjs';
import { ROOT, jsonFile, webSnapshot } from '../packaging/release-common.mjs';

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
  assert.equal(missing.status, 401);
  assert.equal((await missing.json()).error.code, 'unauthenticated');
  const admin='synthetic-smoke-password';
  const account={username:'admin',password:admin};
  assert.equal(existsSync(join(dataDir,'secrets/bootstrap.token')),false);
  const post=(url,path,body,headers={})=>fetch(url+path,{method:'POST',headers:{'Content-Type':'application/json','Origin':url,...headers},body:JSON.stringify(body),signal:AbortSignal.timeout(5000)});
  assert.equal((await post(first.url,'/api/v1/auth/setup',account)).status,201);
  const login=await post(first.url,'/api/v1/auth/login',account);assert.equal(login.status,200);
  const cookie=login.headers.get('set-cookie').split(';')[0];const csrf=(await login.json()).data.session.csrf_token;
  const bearerLogin=await post(first.url,'/api/v1/auth/login',{...account,mode:'bearer'});assert.equal(bearerLogin.status,200);
  const bearer=(await bearerLogin.json()).data.session_token;
  const session=(url,headers)=>fetch(url+'/api/v1/auth/session',{headers,signal:AbortSignal.timeout(3000)});
  assert.equal((await session(first.url,{Cookie:cookie})).status,200);
  assert.equal((await post(first.url,'/api/v1/auth/logout',{}, {Cookie:cookie})).status,403);
  const duplicate = spawnSync(binary, ['serve', '--listen', '127.0.0.1:0', '--data-dir', dataDir], { timeout: 3000, encoding: 'utf8' });
  assert.equal(duplicate.status, 6);
  assert.equal((await (await fetch(first.url + '/healthz')).json()).data.instance_id, first.health.instance_id);
  await stop(first.child, 'SIGTERM');
  const second = await start(dataDir);
  assert.notEqual(second.health.instance_id, first.health.instance_id);
  assert.equal((await session(second.url,{Cookie:cookie})).status,200);
  assert.equal((await post(second.url,'/api/v1/auth/logout',{}, {Cookie:cookie,'X-CSRF-Token':csrf})).status,200);
  assert.equal((await session(second.url,{Cookie:cookie})).status,401);
  await stop(second.child, 'SIGKILL');
  const third = await start(dataDir);
  assert.notEqual(third.health.instance_id, second.health.instance_id);
  assert.equal((await session(third.url,{Authorization:'Bearer '+bearer})).status,200);
  assert.equal((await post(third.url,'/api/v1/auth/logout',{}, {Authorization:'Bearer '+bearer})).status,200);
  assert.equal((await session(third.url,{Authorization:'Bearer '+bearer})).status,401);
  let active=third;
  await mfaSmoke(active.url,admin,{restart:async()=>{await stop(active.child,'SIGKILL');active=await start(dataDir);return active.url;}});
  await notificationSmoke(active.url,admin,{restart:async()=>{await stop(active.child,'SIGKILL');active=await start(dataDir);return active.url;}});
  await videoSmoke(active.url,admin);
  await stop(active.child, 'SIGTERM');
  const metadata=jsonFile(join(ROOT,'web/dist/build.json'));
  const web=webSnapshot(ROOT,join(ROOT,'web/dist'),{version:metadata.version,commit:metadata.commit,toolchains:jsonFile(join(ROOT,'packaging/toolchains.json'))});
  await operationSmoke(binary,join(root,'operation-runtime'),{version:version.version,commit:version.commit,build_time:version.build_time},web);
  await taskSmoke(binary,join(root,'task-runtime'),{version:version.version,commit:version.commit,build_time:version.build_time},web);
  console.log(JSON.stringify({ result: 'passed', version, checks: ['both CLI versions agree', 'real health', 'embedded JS/CSS nonempty', 'unauthenticated business API returns JSON 401', 'one-time setup', 'Cookie login and CSRF', 'Cookie session survives graceful restart', 'Bearer session survives forced restart', 'logout revokes both transports', 'duplicate process exits 6', 'graceful shutdown releases lock', 'forced shutdown releases lock', 'restart uses new instance identity','TOTP enrollment and pending challenge','TOTP challenge survives forced restart','TOTP one-time verification and disable','credential rotation revokes all sessions','Telegram enrollment and received-code confirmation','unknown notification challenge survives forced restart without resend','explicit resend invalidates old code and notification disable revokes sessions','video source capabilities and panel favorite CRUD/idempotency/revision recovery','operation query preserves original snapshot and request alias','operation queries isolate authenticated subjects','incomplete operation becomes unknown after restart','forced restart neither reexecutes nor rewrites unknown evidence','operation fixture respects the active instance lock'] }, null, 2));
} finally {
  await Promise.all([...children].map(child => stop(child, 'SIGKILL')));
  rmSync(root, { recursive: true, force: true });
}
