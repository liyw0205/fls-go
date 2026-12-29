import assert from 'node:assert/strict';
import { mkdtempSync, mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { test } from 'node:test';
import { buildDockerArchive, inspectDockerArchive } from '../packaging/docker-archive.mjs';

const identity = {
  tag: 'v0.1.0-dev.25', version: '0.1.0-dev.25', commit: '1'.repeat(40),
  epoch: 1700000000, build_time: '2023-11-14T22:13:20.000Z',
};
const hash = data => createHash('sha256').update(data).digest('hex');
const files = ['fls-go', 'LICENSE', 'RUNNING.md', 'THIRD_PARTY_NOTICES'];

test('both Docker release archives are deterministic, tagged, and expose the standard package files', t => {
  const dir = mkdtempSync(join(tmpdir(), 'fls-docker-archive-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const staging = join(dir, 'staging');
  mkdirSync(staging);
  for (const name of files) writeFileSync(join(staging, name), `fixture ${name}\n`);

  for (const goarch of ['amd64', 'arm64']) {
    const target = { id: `docker_linux_${goarch}`, goos: 'linux', goarch, cgo: 0 };
    const archive = buildDockerArchive({ staging, target, identity });
    assert.deepEqual(archive, buildDockerArchive({ staging, target, identity }));
    const outDir = join(dir, goarch);
    mkdirSync(outDir);
    const file = join(dir, `${goarch}.tar.gz`);
    writeFileSync(file, archive);
    const { imageTag } = inspectDockerArchive({ archive: file, target, identity, outDir });
    assert.equal(imageTag, `fls-go:v0.1.0-dev.25-${goarch}`);
    for (const name of files) assert.equal(readFileSync(join(outDir, name), 'utf8'), `fixture ${name}\n`);

    const extract = (input, args) => {
      const result = spawnSync('tar', args, { input, maxBuffer: 32 * 1024 * 1024 });
      assert.ifError(result.error);
      assert.equal(result.status, 0, result.stderr.toString());
      return result.stdout;
    };
    const [manifest] = JSON.parse(extract(archive, ['-xOzf', '-', 'manifest.json']));
    assert.deepEqual(manifest.RepoTags, [imageTag]);
    assert.equal(manifest.Layers.length, 2);
    const configJSON = extract(archive, ['-xOzf', '-', manifest.Config]);
    assert.equal(manifest.Config, `${hash(configJSON)}.json`);
    const config = JSON.parse(configJSON);
    assert.deepEqual([config.os, config.architecture], ['linux', goarch]);
    assert.deepEqual(config.config.Entrypoint, ['/usr/local/libexec/fls-go/entrypoint']);
    assert.deepEqual(config.config.Cmd, ['serve']);
    assert.ok(config.config.Env.includes('FLS_GO_DATA_DIR=/data'));
    assert.ok(config.config.Env.includes('FLS_GO_LISTEN=0.0.0.0:5700'));
    assert.ok(config.config.Env.includes('FLS_GO_RUNTIME=docker'));
    assert.deepEqual(config.config.Volumes, { '/data': {} });
    assert.deepEqual(config.config.ExposedPorts, { '5700/tcp': {} });
    const [base, layer] = manifest.Layers.map(file => extract(archive, ['-xOzf', '-', file]));
    assert.deepEqual(config.rootfs.diff_ids, [`sha256:${hash(base)}`, `sha256:${hash(layer)}`]);
    const architecture = goarch === 'amd64' ? 'x86_64' : 'aarch64';
    assert.equal(extract(base, ['-xOf', '-', './etc/apk/arch']).toString().trim(), architecture);
    const apk = extract(base, ['-xOf', '-', './sbin/apk']);
    assert.equal(apk.subarray(1, 4).toString(), 'ELF');
    assert.equal(apk.readUInt16LE(18), goarch === 'amd64' ? 62 : 183);
    assert.ok(extract(base, ['-xOf', '-', './etc/ssl/certs/ca-certificates.crt']).includes('BEGIN CERTIFICATE'));
    assert.equal(extract(layer, ['-xOf', '-', 'usr/local/bin/fls-go']).toString(), 'fixture fls-go\n');
    const entries = extract(layer, ['-tvf', '-']).toString();
    assert.match(entries, /^-rwxr-xr-x.* usr\/local\/bin\/fls-go$/m);
    assert.match(entries, /^drwx------.* data\/$/m);
  }
});

test('Docker release verification never extracts an image with the wrong identity or platform', t => {
  const dir = mkdtempSync(join(tmpdir(), 'fls-docker-archive-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const staging = join(dir, 'staging');
  const outDir = join(dir, 'out');
  mkdirSync(staging);
  mkdirSync(outDir);
  for (const name of files) writeFileSync(join(staging, name), `fixture ${name}\n`);
  const target = { id: 'docker_linux_amd64', goos: 'linux', goarch: 'amd64', cgo: 0 };
  const archive = buildDockerArchive({ staging, identity, target });
  assert.throws(() => inspectDockerArchive({ archive, identity, outDir,
    target: { ...target, id: 'docker_linux_arm64', goarch: 'arm64' } }), /tag or descriptor digest mismatch/);
  assert.throws(() => inspectDockerArchive({ archive, outDir, target,
    identity: { ...identity, commit: '2'.repeat(40) } }), /image config mismatch/);
  assert.deepEqual(readdirSync(outDir), []);
});
