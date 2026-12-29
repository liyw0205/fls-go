#!/bin/sh
set -eu
umask 077

repo=liyw0205/fls-go
name=${FLS_CONTAINER:-fls-go}
volume=${FLS_VOLUME:-$name-data}
port=${FLS_PORT:-5700}
bind=0.0.0.0
action=install
archive=
version=latest
version_given=false
local_only=false
yes=false
work=
old_id=
old_renamed=false
old_stopped=false
candidate=

fail() { printf 'fls-go Docker: %s\n' "$*" >&2; exit 1; }
usage() {
  printf '%s\n' 'Usage: sh install-docker.sh install [--local] [--version vVERSION | --archive FILE]' \
    '       sh install-docker.sh update --yes [--version vVERSION | --archive FILE]' \
    '       sh install-docker.sh uninstall --yes' \
    '       sh install-docker.sh FILE [--local]  (older offline syntax)' \
    'Default: latest stable release, host port 5700 on all IPv4 interfaces.' \
    'FLS_CONTAINER selects the container; FLS_PORT and FLS_VOLUME customize a new install.' \
    'Updates retain the published address, port and data volume. Uninstall retains data and images.'
}
tag_valid() {
  case "$1" in ''|*[!0-9v.decr-]*) return 1 ;; esac
  [ "${#1}" -le 80 ] && printf '%s\n' "$1" | LC_ALL=C grep -Exq 'v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(dev|rc)\.[1-9][0-9]*)?'
}
valid_name() {
  case "$1" in ''|[!a-zA-Z0-9]*|*[!a-zA-Z0-9_.-]*) return 1 ;; esac
}
get() {
  curl -q --proto '=https' --proto-redir '=https' --fail --silent --show-error --location \
    --connect-timeout 10 --max-time 180 --retry 2 -o "$2" "$1"
}
health_once() {
  # A host port may lead to an unrelated panel (especially with remote Docker).
  # Only the legacy scratch image lacks an in-container HTTP client.
  [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = true ] || return 1
  if [ "$4" = scratch ]; then
    body=$(curl -q --noproxy '*' -fs --max-time 2 "http://$probe_host:$port/api/v1/health" 2>/dev/null) || return 1
  else
    body=$(docker exec "$1" /bin/busybox wget -Y off -q -T 2 -O - http://127.0.0.1:5700/api/v1/health 2>/dev/null) || return 1
  fi
  printf '%s\n' "$body" | jq -e --arg version "${2#v}" --arg platform "linux_$arch" --arg commit "$3" \
    '.ok == true and .data.status == "ok" and .data.version == $version and .data.platform == $platform and .data.commit == $commit' >/dev/null 2>&1
}
await_health() {
  attempt=0
  until health_once "$@"; do
    attempt=$((attempt+1))
    [ "$attempt" -lt 45 ] && [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = true ] || return 1
    sleep 1
  done
}
rollback() {
  if [ -n "$candidate" ]; then
    docker container rm --force "$candidate" >/dev/null || { echo "Could not remove failed container $candidate; old container: $old_id" >&2; return 1; }
  fi
  if [ "$old_renamed" = true ]; then
    docker rename "$old_id" "$name" || { echo "Could not restore name $name to $old_id." >&2; return 1; }
  fi
  if [ "$old_stopped" = true ] && [ "$was_running" = true ]; then
    docker start "$old_id" >/dev/null && await_health "$old_id" "$old_tag" "$old_commit" "$old_runtime" || {
      printf 'Previous container did not become healthy. Data was kept in %s. Check: docker logs %s\n' "$volume" "$name" >&2
      return 1
    }
    printf 'Previous container is healthy again: %s\n' "$name" >&2
  fi
}
cleanup() {
  rc=$?
  if [ "$rc" -ne 0 ]; then rollback || :; fi
  if [ -n "$work" ]; then rm -rf -- "$work"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

case "${1:-}" in install|update|uninstall) action=$1; shift ;; esac
while [ "$#" -gt 0 ]; do
  case "$1" in
    --version) [ "$#" -ge 2 ] || fail 'Missing version'; version=$2; version_given=true; shift 2 ;;
    --archive) [ "$#" -ge 2 ] && [ -n "$2" ] && [ -z "$archive" ] || fail 'Provide one archive path'; archive=$2; shift 2 ;;
    --local) bind=127.0.0.1; local_only=true; shift ;;
    --yes) yes=true; shift ;;
    --help|-h) usage; exit 0 ;;
    -*) fail "Unknown option: $1" ;;
    *) [ -z "$archive" ] || fail 'Provide one archive path'; archive=$1; shift ;;
  esac
done
[ "$action" = install ] || [ "$yes" = true ] || fail 'Use --yes to confirm update or uninstall.'
[ "$action" = install ] || [ "$local_only" = false ] || fail '--local only applies to a new installation; existing bindings are kept.'
[ -z "$archive" ] || [ "$version_given" = false ] || fail 'Choose either --archive or --version.'
[ "$action" != uninstall ] || { [ -z "$archive" ] && [ "$version_given" = false ]; } || fail 'Uninstall does not use a release archive or version.'
if [ "$version" != latest ]; then
  case "$version" in v*) ;; *) version=v$version ;; esac
  tag_valid "$version" || fail 'Expected a release tag, such as v1.2.3 or v1.2.3-rc.1.'
fi
valid_name "$name" || fail 'FLS_CONTAINER must be a Docker container name.'
for program in docker jq; do command -v "$program" >/dev/null || fail "Install $program before running this script."; done
daemon=$(docker info --format '{{.OSType}}/{{.Architecture}}') || fail 'Cannot connect to Docker. Check that the selected Docker daemon is running and you can use it.'
case "$daemon" in
  linux/x86_64|linux/amd64) arch=amd64 ;;
  linux/aarch64|linux/arm64) arch=arm64 ;;
  *) fail 'A Linux amd64 or arm64 Docker daemon is required.' ;;
esac

exists=false
if current=$(docker container inspect "$name" 2>/dev/null); then exists=true; fi
if [ "$action" = install ]; then
  [ "$exists" = false ] || fail "Container $name already exists. Use update for an existing fls-go container."
  valid_name "$volume" || fail 'FLS_VOLUME must be a Docker volume name.'
  if docker volume inspect "$volume" >/dev/null 2>&1; then
    # A user-named volume is explicit; otherwise avoid adopting an unrelated
    # same-name volume. Older installer-created volumes have no labels, so
    # reinstalling those requires explicitly naming the existing volume.
    if [ -z "${FLS_VOLUME:-}" ]; then
      owner=$(docker volume inspect -f '{{index .Labels "org.fls-go.container"}}' "$volume") || fail "Cannot identify volume $volume."
      [ "$owner" = "$name" ] || fail "Volume $volume already exists. Set FLS_VOLUME explicitly if it contains your fls-go data."
    fi
  else
    create_volume=true
  fi
else
  if [ "$exists" = false ]; then
    [ "$action" != uninstall ] || { printf 'Container %s is already absent; data and images were not touched.\n' "$name"; exit 0; }
    fail "No container named $name. Run install to create it."
  fi
  old_id=$(printf '%s' "$current" | jq -er --arg name "/$name" '.[0] | select(.Name == $name) | .Id | strings | select(length > 0)') || fail 'Use the exact Docker container name, not an ID or alias.'
  prior_image=$(printf '%s' "$current" | jq -er '.[0].Image') || fail 'Cannot identify the existing container image.'
  old_image=$(docker image inspect "$prior_image") || fail 'Cannot read the existing image.'
  old_tag=$(printf '%s' "$old_image" | jq -er --arg arch "$arch" '.[0] | select(.Os == "linux" and .Architecture == $arch) | .Config.Labels["org.opencontainers.image.version"]') || fail "Container $name is not a fls-go release container."
  tag_valid "$old_tag" || fail "Container $name is not a fls-go release container."
  printf '%s' "$current" | jq -e --arg image "fls-go:$old_tag-$arch" \
    '.[0] | (.Config.Labels["org.fls-go.installer"] == "true" or
      (.Config.Image == $image and .Config.Cmd == ["serve"] and
       (.Config.Entrypoint == ["/usr/local/bin/fls-go"] or .Config.Entrypoint == ["/usr/local/libexec/fls-go/entrypoint"])))' >/dev/null ||
    fail "Container $name is not managed by this installer."
  volume=$(printf '%s' "$current" | jq -er '.[0].Mounts | map(select(.Destination == "/data" and .Type == "volume" and .RW)) | select(length == 1) | .[0].Name') || fail 'Expected an existing writable named volume mounted at /data; custom containers must be maintained separately.'
  valid_name "$volume" || fail 'The existing data volume name is invalid.'
  was_running=$(printf '%s' "$current" | jq -er '.[0].State.Running | tostring') || fail 'Cannot determine whether the existing container is running.'
  if [ "$action" = uninstall ]; then
    if [ "$was_running" = true ]; then docker stop "$old_id" >/dev/null || fail "Could not stop $name."; fi
    docker container rm "$old_id" >/dev/null || fail "Could not remove $name."
    printf 'Removed %s. Data volume %s and Docker images were kept.\n' "$name" "$volume"
    exit 0
  fi
  old_commit=$(printf '%s' "$old_image" | jq -er '.[0].Config.Labels["org.opencontainers.image.revision"] | strings | select(test("^[0-9a-f]{40}$"))') || fail 'Cannot verify the previous image revision.'
  old_runtime=alpine
  if printf '%s' "$old_image" | jq -e '.[0].Config.Entrypoint == ["/usr/local/bin/fls-go"]' >/dev/null; then old_runtime=scratch; fi
  mapping=$(printf '%s' "$current" | jq -er '.[0].HostConfig.PortBindings | select(length == 1) | .["5700/tcp"] | select(length == 1) | .[0] | [(.HostIp // ""), .HostPort] | join("|")') ||
    fail 'Expected one published host address for container port 5700; custom containers must be maintained separately.'
  bind=${mapping%|*}
  bind=${bind:-0.0.0.0}
  port=${mapping#*|}
fi
case "$port" in ''|*[!0-9]*) fail 'The host port must be a number.' ;; esac
printf '%s\n' "$port" | LC_ALL=C grep -Exq '[1-9][0-9]{0,4}' && [ "$port" -le 65535 ] || fail 'The host port must be between 1 and 65535.'
case "$bind" in
  0.0.0.0) probe_host=127.0.0.1; publish=$bind ;;
  ::) probe_host='[::1]'; publish="[$bind]" ;;
  *[!0-9A-Fa-f:.]*) fail 'Invalid existing publish address.' ;;
  *:*) probe_host="[$bind]"; publish=$probe_host ;;
  *) probe_host=$bind; publish=$bind ;;
esac
for program in curl tar sha256sum awk; do command -v "$program" >/dev/null || fail "Install $program before running this script."; done
work=$(mktemp -d "${TMPDIR:-/tmp}/fls-go-docker.XXXXXXXX") || fail 'Could not create a private download directory.'
if [ -n "$archive" ]; then
  file=${archive##*/}
  selected=${file#fls-go_}
  selected=${selected%_docker_linux_"$arch".tar.gz}
  [ "$file" = "fls-go_${selected}_docker_linux_${arch}.tar.gz" ] && tag_valid "v$selected" || fail "Expected a fls-go Docker archive for $arch."
  tag=v$selected
  cp -- "$archive" "$work/$file" && cp -- "$(dirname -- "$archive")/SHA256SUMS" "$work/SHA256SUMS" ||
    fail 'Put the archive and its matching SHA256SUMS file in the same directory.'
else
  case "$version" in latest) endpoint=latest ;; *) endpoint=tags/$version ;; esac
  get "https://api.github.com/repos/$repo/releases/$endpoint" "$work/release.json" || fail 'Could not look up the release. Try an explicitly published version or an offline archive.'
  tag=$(jq -er --arg version "$version" 'select(.draft == false) | select(if $version == "latest" then .prerelease == false else .tag_name == $version end) | .tag_name' "$work/release.json") || fail 'No matching published release was found.'
  tag_valid "$tag" || fail 'The release returned an invalid version.'
  if [ "$version" = latest ]; then case "$tag" in *-*) fail 'Use --version to select a prerelease.' ;; esac; fi
  file="fls-go_${tag#v}_docker_linux_${arch}.tar.gz"
  url="https://github.com/$repo/releases/download/$tag"
  for asset in "$file" SHA256SUMS; do
    jq -e --arg asset "$asset" --arg url "$url/$asset" '[.assets[] | select(.name == $asset and .state == "uploaded" and .browser_download_url == $url)] | length == 1' "$work/release.json" >/dev/null ||
      fail "Release $tag does not offer $asset. Use --version for a release with Docker assets, or --archive FILE."
    get "$url/$asset" "$work/$asset" || fail "Could not download $asset."
  done
fi
checksum=$(awk -v f="$file" '$2==f {n++; if(NF==2 && length($1)==64 && $1 !~ /[^a-fA-F0-9]/) h=$1} END {if(n!=1 || !h) exit 1; print h "  " f}' "$work/SHA256SUMS") || fail 'No unique SHA-256 checksum was found for the archive.'
(cd "$work" && printf '%s\n' "$checksum" | sha256sum -c -) || fail 'The downloaded archive does not match its SHA-256 checksum.'
image="fls-go:$tag-$arch"
tar -xOzf "$work/$file" manifest.json > "$work/image-manifest.json" || fail 'The archive has no Docker image manifest.'
config=$(jq -er --arg image "$image" 'select(length == 1) | .[0] | select(.RepoTags == [$image]) | .Config | select(test("^[a-f0-9]{64}\\.json$"))' "$work/image-manifest.json") || fail "The archive must contain only image $image."
tar -xOzf "$work/$file" "$config" > "$work/image-config.json" || fail 'The archive has no Docker image configuration.'
printf '%s  image-config.json\n' "${config%.json}" > "$work/image-config.sha256"
(cd "$work" && sha256sum -c image-config.sha256 >/dev/null) || fail 'The archive image configuration checksum does not match.'
jq -e --arg arch "$arch" --arg tag "$tag" '.os == "linux" and .architecture == $arch and .config.Labels["org.opencontainers.image.version"] == $tag' "$work/image-config.json" >/dev/null || fail 'The archive image version or architecture does not match.'
commit=$(jq -er '.config.Labels["org.opencontainers.image.revision"] | strings | select(test("^[0-9a-f]{40}$"))' "$work/image-config.json") || fail 'Cannot verify the candidate image revision.'
image_id="sha256:${config%.json}"
if installed_id=$(docker image inspect -f '{{.Id}}' "$image" 2>/dev/null); then
  [ "$installed_id" = "$image_id" ] || fail "Image tag $image already refers to different content. It was not overwritten."
else
  docker load --input "$work/$file" || fail 'Docker could not import the verified archive.'
  [ "$(docker image inspect -f '{{.Id}}' "$image")" = "$image_id" ] || fail 'The loaded image does not match the verified archive.'
fi

users=$(docker ps --quiet --no-trunc --filter "volume=$volume") || fail 'Could not check whether another container is using the data volume.'
[ -z "$users" ] || [ "$users" = "$old_id" ] || fail "A different running container is using $volume. Stop it before sharing this data."
set -- --publish "$publish:$port:5700" --mount "type=volume,source=$volume,target=/data" --label org.fls-go.installer=true
if [ "$action" = install ]; then
  if [ "${create_volume:-false}" = true ]; then
    docker volume create --label "org.fls-go.container=$name" "$volume" >/dev/null || fail 'Could not create the data volume.'
  fi
  restart=unless-stopped
else
  if [ "$prior_image" = "$image_id" ] && [ "$was_running" = true ] && await_health "$old_id" "$tag" "$commit" "$old_runtime"; then
    printf 'Container %s is already running %s.\n' "$name" "$tag"
    exit 0
  fi
  restart=$(printf '%s' "$current" | jq -r '.[0].HostConfig.RestartPolicy | if .Name == "on-failure" and .MaximumRetryCount > 0 then "on-failure:\(.MaximumRetryCount)" else .Name // "no" end')
  restart=${restart:-no}
  # Preserve the old installer's optional CA mount and proxy environment.
  ca=$(printf '%s' "$current" | jq -r '.[0].Mounts[] | select(.Type == "bind" and .Destination == "/ca-certificates.crt" and .RW == false) | .Source')
  if [ -n "$ca" ]; then set -- "$@" --mount "type=bind,source=$ca,target=/ca-certificates.crt,readonly" -e SSL_CERT_FILE=/ca-certificates.crt; fi
  for variable in HTTP_PROXY HTTPS_PROXY NO_PROXY ALL_PROXY http_proxy https_proxy no_proxy all_proxy; do
    setting=$(printf '%s' "$current" | jq -r --arg key "$variable" '.[0].Config.Env[] | select(startswith($key+"="))')
    if [ -n "$setting" ]; then set -- "$@" -e "$setting"; fi
  done
  if [ "$was_running" = true ]; then
    docker stop "$old_id" >/dev/null || fail "Could not stop $name."
    old_stopped=true
  fi
  docker rename "$old_id" "$name-before-$(basename -- "$work")" || fail 'Could not save the previous container.'
  old_renamed=true
fi

candidate=$(docker create --pull=never --name "$name" --restart "$restart" "$@" "$image_id") || fail 'Could not create the container.'
docker start "$candidate" >/dev/null || fail 'Could not start the container. Check that the published port is free.'
await_health "$candidate" "$tag" "$commit" alpine || fail 'The new panel did not report healthy; stopping the failed container.'
if [ "$old_renamed" = true ]; then
  if [ "$was_running" = false ]; then
    docker stop "$candidate" >/dev/null || fail 'Could not restore the previous stopped state.'
  fi
  # The new service has proven healthy. A cleanup failure must not roll it back.
  candidate= old_renamed=false old_stopped=false
  docker container rm "$old_id" >/dev/null || printf 'New panel is healthy. The stopped previous container remains: %s\n' "$old_id" >&2
fi
candidate=
if [ "${was_running:-true}" = false ]; then
  printf 'Updated %s and left it stopped. Start it with: docker start %s\n' "$name" "$name"
  exit 0
fi
printf 'Panel on the Docker host: http://%s:%s/\n' "$probe_host" "$port"
case "$bind" in 127.*|::1) ;; *) printf 'Other devices: use this Docker host’s IP and port %s. Allow only trusted networks.\n' "$port" ;; esac
printf 'To read the initial password privately: docker exec %s cat /data/initial-credentials.json\n' "$name"
