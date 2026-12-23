#!/usr/bin/env bash
# Build the self-published process-manager Debian binary package pair offline.
# Outputs: dist/process-manager_<version>_<arch>.deb
#          dist/process-manager-helper_<version>_<arch>.deb
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

fail() {
  echo "build-deb: $*" >&2
  exit 1
}

find_go() {
  local candidate version num major rest minor
  local -a candidates=()
  if [[ -n "${GO:-}" ]]; then
    candidates+=("$GO")
  fi
  if command -v go >/dev/null 2>&1; then
    candidates+=("$(command -v go)")
  fi
  candidates+=(/usr/local/go/bin/go /usr/lib/go-1.26/bin/go /opt/go/bin/go)
  shopt -s nullglob
  candidates+=("$HOME"/go/pkg/mod/golang.org/toolchain@*/bin/go)
  candidates+=("$HOME"/sdk/go1.26*/bin/go)
  shopt -u nullglob
  for candidate in "${candidates[@]}"; do
    [[ -x "$candidate" ]] || continue
    version="$(GOTOOLCHAIN=local "$candidate" env GOVERSION 2>/dev/null || true)"
    [[ "$version" == go1.* ]] || continue
    num="${version#go}"
    major="${num%%.*}"
    rest="${num#*.}"
    minor="${rest%%.*}"
    minor="${minor%%[!0-9]*}"
    if [[ "$major" =~ ^[0-9]+$ && "$minor" =~ ^[0-9]+$ ]] &&
      { [[ "$major" -gt 1 ]] || { [[ "$major" -eq 1 ]] && [[ "$minor" -ge 26 ]]; }; }; then
      printf '%s\n' "$candidate"
      return 0
    fi
  done
  return 1
}

GO_BIN="$(find_go || true)"
[[ -n "$GO_BIN" ]] || fail "Go >= 1.26 is required (set GO to a Go 1.26+ binary or install one)"
export GO="$GO_BIN"
go_dir="$(dirname "$GO_BIN")"
export PATH="$go_dir:$PATH"
export GOTOOLCHAIN=local
export GOFLAGS=-mod=vendor
export GOPROXY=off
export CGO_ENABLED=0

for tool in dpkg-buildpackage dpkg-parsechangelog dpkg-deb; do
  command -v "$tool" >/dev/null 2>&1 || fail "required tool not found: $tool"
done
if [[ ! -x /usr/sbin/visudo ]] && ! command -v visudo >/dev/null 2>&1; then
  fail "visudo is required (install sudo)"
fi
if ! command -v dh >/dev/null 2>&1; then
  fail "debhelper is required (install debhelper)"
fi

version="$(dpkg-parsechangelog -S Version)"
arch="$(dpkg --print-architecture)"
[[ -n "$version" && -n "$arch" ]] || fail "could not determine package version/architecture"

created_vendor=0
clean_build_tree() {
  if [[ -x debian/rules ]]; then
    debian/rules clean >/dev/null 2>&1 || true
  fi
}
cleanup() {
  clean_build_tree
  if [[ "$created_vendor" -eq 1 ]]; then
    rm -rf vendor
  fi
}
trap cleanup EXIT

if [[ ! -f vendor/modules.txt ]]; then
  echo "build-deb: vendor/ missing; creating vendored module tree offline"
  GOFLAGS='' GOTOOLCHAIN=local GOPROXY=off "$GO_BIN" mod vendor
  created_vendor=1
fi

if [[ -n "${SOURCE_DATE_EPOCH:-}" ]]; then
  export SOURCE_DATE_EPOCH
else
  changelog_date="$(dpkg-parsechangelog -S Date 2>/dev/null || true)"
  if [[ -n "$changelog_date" ]]; then
    SOURCE_DATE_EPOCH="$(date -u -d "$changelog_date" +%s 2>/dev/null || date +%s)"
  else
    SOURCE_DATE_EPOCH="$(date +%s)"
  fi
  export SOURCE_DATE_EPOCH
fi

echo "build-deb: building version $version for $arch with $("$GO_BIN" version) offline"
# Stock Debian 13 main cannot satisfy Build-Depends golang-go (>= 2:1.26~);
# debian/rules explicitly verifies Go >= 1.26 and other build prerequisites
# are checked above. -d skips only dpkg-checkbuilddeps.
build_opts=(-us -uc -b -d)
DPKG_COLORS=never dpkg-buildpackage "${build_opts[@]}"

mkdir -p "$repo_root/dist"
parent_dir="$(cd "$repo_root/.." && pwd -P)"
shopt -s nullglob
artifacts=(
  "$parent_dir/process-manager_${version}_${arch}.deb"
  "$parent_dir/process-manager-helper_${version}_${arch}.deb"
  "$parent_dir/process-manager_${version}_${arch}.buildinfo"
  "$parent_dir/process-manager_${version}_${arch}.changes"
)
shopt -u nullglob
moved_deb=0
for artifact in "${artifacts[@]}"; do
  [[ -f "$artifact" ]] || continue
  base="$(basename "$artifact")"
  mv -f "$artifact" "$repo_root/dist/$base"
  case "$base" in
    *.deb) moved_deb=$((moved_deb + 1)) ;;
  esac
done
[[ "$moved_deb" -eq 2 ]] || fail "expected two .deb artifacts after build, found $moved_deb"
echo "build-deb: $repo_root/dist/process-manager_${version}_${arch}.deb"
echo "build-deb: $repo_root/dist/process-manager-helper_${version}_${arch}.deb"
