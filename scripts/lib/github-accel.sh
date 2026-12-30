# fls-go GitHub 下载加速（POSIX sh 库，被 scripts/install.sh 与模块 customize.sh 内嵌使用）
# 内置 2026-12-30 本机实测可用且吞吐最优的 5 个前缀型加速源（候选 16 个，实测筛选，
# 默认排序 = 当日实测吞吐降序；见 docs/RUNNING.md「容器下载与加速源」）。
# 仅用于脚本内部的 GitHub 下载；拉取本脚本自身的外层命令不套加速。
# FLS_GO_ACCEL=off 跳过镜像直接回源；FLS_GO_ACCEL_MIRRORS 可临时覆盖镜像清单。

FLS_GO_ACCEL_MIRRORS_DEFAULT='https://gh.monlor.com/ https://gh-proxy.com/ https://edgeone.gh-proxy.org/ https://gh-proxy.org/ https://ghproxy.net/'

fls_accel_is_github() {
  case "$1" in
    https://github.com/*|https://raw.githubusercontent.com/*|https://codeload.github.com/*) return 0 ;;
    *) return 1 ;;
  esac
}

fls_accel_sha() {
  sha256sum "$1" 2>/dev/null | LC_ALL=C awk 'NR==1{print $1}'
}

# 单次真实下载：$1=url $2=dest $3=timeout 秒
fls_accel_curl() {
  curl -q --fail --show-error --silent --location --proto '=https' --proto-redir '=https' \
    --connect-timeout 15 --max-time "$3" --retry 2 --output "$2" "$1"
}

# 测延迟排序：对目标 URL 取 16KiB 探测，成功的镜像按 time_total 升序逐行输出；
# 探测拿不到数字（自定义 curl 包装）时原序输出，探测失败不影响主流程。
fls_accel_ranked() {
  _fr_url=$1; _fr_probe=$2; _fr_ranked=
  for _fr_mirror in $FLS_GO_ACCEL_MIRRORS; do
    _fr_stats=$(curl -q --fail --silent --location --proto '=https' --proto-redir '=https' \
      --range 0-16383 --connect-timeout 4 --max-time 10 \
      --output "$_fr_probe" --write-out '%{time_total} %{size_download}' "$_fr_mirror$_fr_url" 2>/dev/null) || continue
    set -- $_fr_stats
    [ "${2:-0}" -gt 0 ] 2>/dev/null || continue
    _fr_ranked="$_fr_ranked${1:-9999} $_fr_mirror
"
  done
  rm -f "$_fr_probe"
  if [ -n "$_fr_ranked" ]; then
    printf '%s' "$_fr_ranked" | LC_ALL=C sort -g -k1,1 | LC_ALL=C awk 'NF>1{$1="";print substr($0,2)}'
  else
    printf '%s\n' $FLS_GO_ACCEL_MIRRORS
  fi
}

# $1 github url $2 dest $3 期望 sha256（可空） $4 单源超时秒（默认 180）
fls_accel_download() {
  _fd_url=$1; _fd_dest=$2; _fd_expected=${3:-}; _fd_limit=${4:-180}
  FLS_GO_ACCEL_MIRRORS=${FLS_GO_ACCEL_MIRRORS:-$FLS_GO_ACCEL_MIRRORS_DEFAULT}
  if [ "${FLS_GO_ACCEL:-on}" = off ] || ! fls_accel_is_github "$_fd_url"; then
    fls_accel_curl "$_fd_url" "$_fd_dest" "$_fd_limit" || return 1
    [ -s "$_fd_dest" ] || return 1
    [ -z "$_fd_expected" ] || [ "$(fls_accel_sha "$_fd_dest")" = "$_fd_expected" ] || return 1
    return 0
  fi
  _fd_tmp=${_fd_dest}.accel
  rm -f "$_fd_tmp"
  for _fd_mirror in $(fls_accel_ranked "$_fd_url" "${_fd_dest}.probe"); do
    fls_accel_curl "$_fd_mirror$_fd_url" "$_fd_tmp" "$_fd_limit" || continue
    [ -s "$_fd_tmp" ] || continue
    if [ -z "$_fd_expected" ] || [ "$(fls_accel_sha "$_fd_tmp")" = "$_fd_expected" ]; then
      rm -f "$_fd_tmp.probe" 2>/dev/null
      mv -- "$_fd_tmp" "$_fd_dest"
      return 0
    fi
  done
  # 全部镜像失败或被校验拒绝：回退直连（保持旧行为）。
  if fls_accel_curl "$_fd_url" "$_fd_tmp" "$_fd_limit" && [ -s "$_fd_tmp" ] &&
    { [ -z "$_fd_expected" ] || [ "$(fls_accel_sha "$_fd_tmp")" = "$_fd_expected" ]; }; then
    mv -- "$_fd_tmp" "$_fd_dest"
    return 0
  fi
  rm -f "$_fd_tmp"
  return 1
}
