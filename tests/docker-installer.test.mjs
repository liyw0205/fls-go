import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { test } from 'node:test';

const script = resolve('scripts/install-docker.sh');
const hash = data => createHash('sha256').update(data).digest('hex');

// Exercise the actual CLI and checksum/tar/jq pipeline without Docker or a
// network connection. A file-backed engine implements only Docker's JSON/CLI
// boundary; the real image and daemon are covered by docker-runtime-smoke.
const engine = `#!/bin/sh
set -eu
case "$1 $2" in
  'info --format') echo linux/x86_64 ;;
  'ps --quiet') if [ -e "$STATE/fls-go.json" ]; then jq -r '.[0] | select(.State.Running) | .Id' "$STATE/fls-go.json"; fi ;;
  'container inspect') [ -e "$STATE/$3.json" ] && cat "$STATE/$3.json" || exit 1 ;;
  'image inspect')
    if [ "$3" = -f ]; then
      [ -f "$STATE/$5.id" ] || exit 1
      cat "$STATE/$5.id"
    else cat "$STATE/$3.image"; fi ;;
  'volume inspect') [ -f "$STATE/volume" ] || exit 1; cat "$STATE/volume" ;;
  'volume create') echo "$4" | cut -d= -f2 > "$STATE/volume" ;;
  'load --input')
    manifest=$(tar -xOzf "$3" manifest.json)
    image=$(echo "$manifest" | jq -r '.[0].RepoTags[0]')
    config=$(echo "$manifest" | jq -r '.[0].Config')
    id=sha256:$(echo "$config" | cut -d. -f1)
    echo "$id" > "$STATE/$image.id"
    tar -xOzf "$3" "$config" | jq '[{Architecture:.architecture,Os:.os,Config:.config}]' > "$STATE/$id.image" ;;
  'create --pull=never')
    shift
    while [ $# -gt 1 ]; do
      case "$1" in
        --name) name=$2; shift 2 ;;
        --publish) publish=$2; shift 2 ;;
        --mount) volume=$(echo "$2" | cut -d, -f2 | cut -d= -f2); shift 2 ;;
        --label) label=$2; shift 2 ;;
        --restart) restart=$2; shift 2 ;;
        *) shift ;;
      esac
    done
    [ ! -f "$STATE/$name.json" ] || exit 1
    id=container-$(echo "$1" | cut -c8-20)
    jq -n --arg id "$id" --arg image "$1" --arg volume "$volume" --arg publish "$publish" --arg label "$label" --arg restart "$restart" \
      '[{Name:"/fls-go",Id:$id,Image:$image,State:{Running:false},Mounts:[{Destination:"/data",Type:"volume",RW:true,Name:$volume}],
        Config:{Labels:{($label|split("=")[0]):($label|split("=")[1])},Env:[]},
        HostConfig:{RestartPolicy:{Name:$restart},PortBindings:{"5700/tcp":[{HostIp:($publish|split(":")[0]),HostPort:($publish|split(":")[1])}]}}}]' > "$STATE/$name.json"
    echo "$id" ;;
  'container rm'|'rename '*|'stop '*|'start '*)
    for path in "$STATE"/*.json; do
      [ -f "$path" ] || continue
      case "$1" in container) for arg in "$@"; do id=$arg; done ;; *) id=$2 ;; esac
      if [ "$(jq -r '.[0].Id' "$path")" = "$id" ]; then
        case "$1" in
          start|stop)
            value=false
            if [ "$1" = start ]; then value=true; fi
            jq --argjson value "$value" '.[0].State.Running=$value' "$path" > "$path.tmp"
            mv "$path.tmp" "$path" ;;
          rename) mv "$path" "$STATE/$3.json" ;;
          container) rm -- "$path" ;;
        esac
        exit 0
      fi
    done
    exit 1 ;;
  'inspect -f') jq -r --arg id "$4" '.[0] | select(.Id == $id) | .State.Running' "$STATE/fls-go.json" ;;
  'exec '*)
    image=$(jq -er --arg id "$2" '.[0] | select(.Id == $id) | .Image' "$STATE/fls-go.json")
    tag=$(jq -r '.[0].Config.Labels["org.opencontainers.image.version"]' "$STATE/$image.image")
    commit=$(jq -r '.[0].Config.Labels["org.opencontainers.image.revision"]' "$STATE/$image.image")
    if [ "$tag" = "\${FAIL_TAG:-}" ]; then commit=wrong; fi
    jq -n --arg tag "$tag" --arg commit "$commit" '{ok:true,data:{version:($tag|ltrimstr("v")),commit:$commit,platform:"linux_amd64",status:"ok"}}' ;;

  *) echo "unexpected Docker command: $1 $2" >&2; exit 2 ;;
esac
`;

const http = `#!/bin/sh
set -eu
for url in "$@"; do :; done
case "$url" in
  http://*/api/v1/health)
    image=$(jq -r '.[0].Image' "$STATE/fls-go.json")
    tag=$(jq -r '.[0].Config.Labels["org.opencontainers.image.version"]' "$STATE/$image.image")
    echo host-probe >> "$STATE/host-probes"
    jq -n --arg tag "$tag" --arg commit "$(jq -r '.[0].Config.Labels["org.opencontainers.image.revision"]' "$STATE/$image.image")" '{ok:true,data:{version:($tag|ltrimstr("v")),commit:$commit,platform:"linux_amd64",status:"ok"}}' ;;
  https://*)
    while [ "$1" != -o ]; do shift; done
    case "$url" in
      */releases/latest) cp "$REPO/stable" "$2" ;;
      */releases/tags/*) cp "$REPO/$(basename "$url")" "$2" ;;
      */releases/download/*) cp "$REPO/$(basename "$url")" "$2" ;;
      *) exit 2 ;;
    esac ;;
  *) exit 2 ;;
esac
`;

function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), 'fls docker lifecycle '));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const repo = join(root, 'archives');
  const state = join(root, 'state');
  mkdirSync(repo); mkdirSync(state);
  writeFileSync(join(root, 'sleep'), '#!/bin/sh\nexit 0\n', { mode: 0o755 });
  writeFileSync(join(root, 'docker'), engine, { mode: 0o755 });
  writeFileSync(join(root, 'curl'), http, { mode: 0o755 });
  const sums = [];
  const asset = tag => {
    const config = JSON.stringify({ architecture: 'amd64', os: 'linux', config: { Labels: { 'org.opencontainers.image.version': tag, 'org.opencontainers.image.revision': hash(tag).slice(0, 40) }, Entrypoint: ['/usr/local/libexec/fls-go/entrypoint'] } });
    const configName = `${hash(config)}.json`;
    const file = `fls-go_${tag.slice(1)}_docker_linux_amd64.tar.gz`;
    const archive = join(repo, file);
    writeFileSync(join(repo, configName), config);
    writeFileSync(join(repo, 'manifest.json'), JSON.stringify([{ RepoTags: [`fls-go:${tag}-amd64`], Config: configName }]));
    assert.equal(spawnSync('tar', ['-czf', archive, 'manifest.json', configName], { cwd: repo }).status, 0);
    sums.push(`${hash(readFileSync(archive))}  ${file}\n`);
    writeFileSync(join(repo, 'SHA256SUMS'), sums.join(''));
    const release = JSON.stringify({ tag_name: tag, draft: false, prerelease: tag.includes('-'),
      assets: [file, 'SHA256SUMS'].map(name => ({ name, state: 'uploaded', browser_download_url: `https://github.com/liyw0205/fls-go/releases/download/${tag}/${name}` })) });
    writeFileSync(join(repo, tag), release);
    if (!tag.includes('-')) writeFileSync(join(repo, 'stable'), release);
    return archive;
  };
  const run = (args, options = {}, success = true) => {
    const result = spawnSync('sh', [script, ...args], { cwd: root, encoding: 'utf8', timeout: 20000,
      env: { ...process.env, PATH: `${root}:${process.env.PATH}`, STATE: state, REPO: repo, ...options } });
    assert.ifError(result.error);
    assert.equal(result.status === 0, success, result.stderr || result.stdout);
    return result;
  };
  const installed = () => JSON.parse(readFileSync(join(state, 'fls-go.json'), 'utf8'))[0];
  return { asset, installed, run, state };
}

test('legacy offline install, stable update, failed candidate rollback and uninstall preserve existing resources', t => {
  const { asset, installed, run, state } = fixture(t);
  const old = asset('v1.0.0');
  asset('v1.1.0');
  asset('v1.2.0-rc.1');
  run([old, '--local'], { FLS_VOLUME: 'my-volume', FLS_PORT: '15700' });
  const first = installed();
  assert.deepEqual(first.HostConfig.PortBindings['5700/tcp'], [{ HostIp: '127.0.0.1', HostPort: '15700' }]);
  run(['update', '--yes'], { FLS_VOLUME: 'other-volume', FLS_PORT: '5700' });
  const updated = installed();
  assert.notEqual(updated.Image, first.Image);
  assert.deepEqual(updated.HostConfig, first.HostConfig);
  assert.equal(updated.Mounts[0].Name, 'my-volume');
  const failure = run(['update', '--yes', '--version', 'v1.2.0-rc.1'], { FAIL_TAG: 'v1.2.0-rc.1' }, false);
  assert.match(failure.stderr, /healthy again/);
  assert.deepEqual(installed(), updated);
  assert.throws(() => readFileSync(join(state, 'host-probes')), { code: 'ENOENT' });
  run(['uninstall', '--yes']);
  assert.throws(installed, { code: 'ENOENT' });
  assert.equal(readFileSync(join(state, 'volume'), 'utf8').trim(), 'fls-go');
  run(['uninstall', '--yes']);
});

test('default install publishes all IPv4 addresses and refuses to replace a different container', t => {
  const { asset, installed, run, state } = fixture(t);
  asset('v2.0.0');
  run(['install']);
  const current = installed();
  assert.deepEqual(current.HostConfig.PortBindings['5700/tcp'], [{ HostIp: '0.0.0.0', HostPort: '5700' }]);
  current.Config = { Image: 'other' };
  writeFileSync(join(state, 'fls-go.json'), JSON.stringify([current]));
  for (const action of ['install', 'update', 'uninstall']) {
    run([action, '--yes'], {}, false);
    assert.deepEqual(installed(), current);
  }
});

test('invalid checksums and wrong platform fail before stopping the healthy container', t => {
  const { asset, installed, run } = fixture(t);
  const archive = asset('v3.0.0');
  run(['install', '--archive', archive]);
  const before = installed();
  writeFileSync(archive, 'truncated download');
  run(['update', '--yes', '--archive', archive], {}, false);
  run(['update', '--yes', '--archive', archive.replace('amd64', 'arm64')], {}, false);
  assert.deepEqual(installed(), before);
});


test('a previous scratch image can still be checked on the host during rollback', t => {
  const { asset, installed, run, state } = fixture(t);
  const old = asset('v2.0.0');
  asset('v2.1.0');
  run([old, '--local']);
  const previous = installed();
  const imageFile = join(state, `${previous.Image}.image`);
  const image = JSON.parse(readFileSync(imageFile));
  image[0].Config.Entrypoint = ['/usr/local/bin/fls-go'];
  writeFileSync(imageFile, JSON.stringify(image));
  const failure = run(['update', '--yes'], { FAIL_TAG: 'v2.1.0' }, false);
  assert.match(failure.stderr, /healthy again/);
  assert.deepEqual(installed(), previous);
  assert.equal(readFileSync(join(state, 'host-probes'), 'utf8').trim(), 'host-probe');
});
