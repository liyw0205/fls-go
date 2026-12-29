import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { createHash, randomUUID } from 'node:crypto';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { parseArgs } from 'node:util';

const { values } = parseArgs({ options: {
  archive: { type: 'string' }, tag: { type: 'string' }, commit: { type: 'string' },
  arch: { type: 'string' }, qemu: { type: 'string' }, 'install-runtime': { type: 'boolean' },
}, allowPositionals: false });
const { archive, tag, commit, arch, qemu } = values;
assert.ok(archive && /^v[0-9]+\.[0-9]+\.[0-9]+(?:-(?:dev|rc)\.[0-9]+)?$/.test(tag)
  && /^[a-f0-9]{40}$/.test(commit) && ['amd64', 'arm64'].includes(arch),
'Usage: node tests/docker-runtime-smoke.mjs --archive FILE --tag vVERSION --commit SHA --arch amd64|arm64 [--qemu /absolute/path/to/static/qemu-aarch64 | --install-runtime]');
assert.ok(!qemu || (arch === 'arm64' && resolve(qemu) === qemu && !qemu.includes(',')), 'Invalid static QEMU bind-mount path');
assert.ok(!qemu || !values['install-runtime'], 'Direct QEMU invocation cannot run the native container entrypoint and its subprocesses');

const image = `fls-go:${tag}-${arch}`;
const platform = `linux/${arch}`;
const name = `flsgosmoke-${randomUUID()}`;
const scratch = mkdtempSync(join(tmpdir(), 'flsgosmoke-'));
const state = join(scratch, 'initial-credentials.json');
const label = `org.fls-go.test=${name}`;
const qemuPath = '/tmp/fls-qemu-aarch64';
const runtime = qemu ? ['--mount', `type=bind,source=${qemu},target=${qemuPath},readonly`, '--entrypoint', qemuPath] : [];
const program = qemu ? ['/usr/local/bin/fls-go'] : [];
const checks = [];

function invoke(args) {
  return spawnSync('docker', args, { encoding: 'utf8', timeout: 120000, maxBuffer: 4 * 1024 * 1024 });
}
function docker(...args) {
  const result = invoke(args);
  assert.equal(result.status, 0, `docker ${args[0]} ${args[1]} failed: ${result.error?.message ?? result.stderr.trim()}`);
  return result.stdout.trim();
}
function containerState() {
  return JSON.parse(docker('container', 'inspect', name))[0].State;
}
function credentialFingerprint() {
  docker('cp', `${name}:/data/initial-credentials.json`, state);
  const hash = createHash('sha256').update(readFileSync(state)).digest('hex');
  rmSync(state);
  return hash;
}
function get(url) {
  return execFileSync('curl', ['-q', '--noproxy', '*', '-fsS', '--max-time', '5', url],
    { encoding: 'utf8', stdio: 'pipe', timeout: 6000 });
}
async function ready() {
  const mapping = docker('port', name, '5700/tcp');
  assert.match(mapping, /^127\.0\.0\.1:\d+$/, 'Docker smoke port is not restricted to host loopback');
  const base = `http://${mapping}`;
  for (let retry = 0; retry < 40; retry++) {
    let body;
    try { body = get(`${base}/api/v1/health`); } catch (error) {
      if (![7, 28, 52, 56].includes(error.status)) throw error;
    }
    if (body) {
      const {ok, data} = JSON.parse(body);
      assert.ok(ok && data.status === 'ok' && data.instance_id);
      assert.deepEqual([data.version, data.commit, data.platform], [tag.slice(1), commit, `linux_${arch}`]);
      return { ...data, base };
    }
    const status = containerState();
    if (!status.Running) throw new Error(`Docker smoke container exited: ${status.ExitCode} ${status.Error}`);
    await delay(250);
  }
  throw new Error('Docker smoke health endpoint did not become ready');
}
function start() {
  docker('run', '--detach', '--pull=never', '--name', name, '--label', label, '--platform', platform,
    '--mount', `type=volume,source=${name},target=/data`, '--publish', '127.0.0.1::5700',
    ...runtime, image, ...(qemu ? [...program, 'serve'] : []));
}
function stop() {
  docker('stop', '--time', '10', name);
  const status = containerState();
  assert.equal(status.ExitCode, 0, 'Docker smoke container did not stop gracefully');
}

function runtimeAvailable() {
  assert.equal(docker('exec', name, 'bash', '-c', 'printf ready'), 'ready');
  assert.equal(docker('exec', name, 'python3', '-c', 'import six,sys; print(sys.prefix, six.__version__)'),
    '/data/runtime/python 1.17.0');
}

let imageMayExist = false;
let volumeExists = false;
let containerMayExist = false;
try {
  docker('info', '--format', '{{.OSType}}/{{.Architecture}}');
  assert.ok(invoke(['image', 'inspect', image]).status !== 0, `Refusing to overwrite an existing image: ${image}`);
  imageMayExist = true;
  docker('load', '--input', resolve(archive));
  const loaded = JSON.parse(docker('image', 'inspect', image))[0];
  assert.deepEqual([loaded.Os, loaded.Architecture], ['linux', arch]);
  assert.deepEqual([loaded.Config.Labels['org.opencontainers.image.version'], loaded.Config.Labels['org.opencontainers.image.revision']], [tag, commit]);
  const firstCLIVersion = JSON.parse(docker('run', '--rm', '--pull=never', '--name', name, '--label', label,
    '--platform', platform, ...runtime, image, ...program, 'version', '--json'));
  assert.deepEqual([firstCLIVersion.version, firstCLIVersion.commit, firstCLIVersion.platform], [tag.slice(1), commit, `linux_${arch}`]);
  docker('volume', 'create', '--label', label, name);
  volumeExists = true;
  containerMayExist = true;
  start();
  const first = await ready();
  assert.deepEqual([first.version, first.commit, first.platform, first.web_sha256],
    [firstCLIVersion.version, commit, firstCLIVersion.platform, firstCLIVersion.web_sha256]);
  assert.match(get(first.base), /<script[^>]+src="\/assets\/[^" ]+\.js"/);
  const credentials = credentialFingerprint();
  if (!qemu) {
    assert.equal(docker('exec', name, 'sh', '-lc', 'test -s /etc/ssl/certs/ca-certificates.crt && apk --print-arch'),
      arch === 'amd64' ? 'x86_64' : 'aarch64');
    checks.push('native_shell_package_manager_ca');
    if (values['install-runtime']) {
      docker('exec', name, 'apk', 'add', '--no-cache', 'bash', 'python3', 'py3-pip', 'py3-virtualenv');
      docker('exec', name, 'python3', '-m', 'pip', 'install', '--disable-pip-version-check', 'six==1.17.0');
      runtimeAvailable();
      checks.push('apk_and_pip_install');
    }
  }
  stop();

  docker('start', name);
  const restart = await ready();
  assert.notEqual(restart.instance_id, first.instance_id);
  assert.equal(credentialFingerprint(), credentials);
  if (values['install-runtime']) { runtimeAvailable(); checks.push('runtime_restart'); }
  stop();
  docker('container', 'rm', name);

  start();
  const replacement = await ready();
  assert.notEqual(replacement.instance_id, restart.instance_id);
  assert.equal(credentialFingerprint(), credentials);
  if (values['install-runtime']) { runtimeAvailable(); checks.push('runtime_replacement'); }
  stop();
  docker('container', 'rm', name);
  containerMayExist = false;
  docker('volume', 'rm', name);
  volumeExists = false;
  docker('image', 'rm', image);
  imageMayExist = false;
  const archiveSHA = createHash('sha256').update(readFileSync(resolve(archive))).digest('hex');
  console.log(JSON.stringify({ result: 'passed', archive_sha256: archiveSHA, image, platform, commit,
    runtime: qemu ? 'qemu-bind-mount' : 'engine-default',
    checks: ['docker_load', 'image_identity', 'version', 'health', 'embedded_web', ...checks, 'graceful_stop', 'restart_persistence', 'replacement_persistence', 'cleanup'] }));
} finally {
  if (containerMayExist && invoke(['container', 'inspect', name]).status === 0) invoke(['container', 'rm', '--force', name]);
  if (volumeExists) invoke(['volume', 'rm', name]);
  if (imageMayExist && invoke(['image', 'inspect', image]).status === 0) invoke(['image', 'rm', image]);
  rmSync(scratch, { recursive: true, force: true });
}
