#!/usr/bin/env bash
# Build a reproducible per-user tarball:
#   dist/process-manager_<version>_linux_<arch>.tar.gz
# containing bin/process-manager, docs, man page, install/uninstall scripts,
# and SHA256SUMS. No sudo or network access is used.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

fail() {
  echo "package-user: $*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: scripts/package-user.sh [--version VERSION]

Builds dist/process-manager_<version>_linux_<arch>.tar.gz.
VERSION defaults to $VERSION or "dev". The archive uses normalized timestamps
from SOURCE_DATE_EPOCH (defaulting to the debian/changelog date) and includes
SHA256SUMS; verify after extraction with: sha256sum -c SHA256SUMS
EOF
}

version="${VERSION:-dev}"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)
      [[ $# -ge 2 ]] || {
        echo "package-user: --version requires a value" >&2
        exit 2
      }
      version="$2"
      shift 2
      ;;
    --version=*)
      version="${1#--version=}"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "package-user: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done
[[ -n "$version" ]] || fail "version must not be empty"
[[ "$version" =~ ^[A-Za-z0-9][A-Za-z0-9.+~_-]*$ ]] || fail "unsafe version for archive name: $version"

find_go() {
  local candidate go_version num major rest minor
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
    go_version="$(GOTOOLCHAIN=local "$candidate" env GOVERSION 2>/dev/null || true)"
    [[ "$go_version" == go1.* ]] || continue
    num="${go_version#go}"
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
export GOTOOLCHAIN=local
export CGO_ENABLED=0
if [[ -f vendor/modules.txt ]]; then
  export GOFLAGS=-mod=vendor
  export GOPROXY=off
  export GOSUMDB=off
fi

arch="$(GOTOOLCHAIN=local "$GO_BIN" env GOARCH)"
[[ "$arch" =~ ^[a-z0-9_]+$ ]] || fail "unsupported GOARCH: $arch"

commit="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}"
module="github.com/mmgghh/process-manager"
ldflags="-s -w -X ${module}/internal/buildinfo.Version=${version} -X ${module}/internal/buildinfo.Commit=${commit}"

if [[ -n "${SOURCE_DATE_EPOCH:-}" ]]; then
  epoch="$SOURCE_DATE_EPOCH"
else
  changelog_date=""
  if [[ -f debian/changelog ]] && command -v dpkg-parsechangelog >/dev/null 2>&1; then
    changelog_date="$(dpkg-parsechangelog -S Date 2>/dev/null || true)"
  fi
  if [[ -n "$changelog_date" ]]; then
    epoch="$(date -u -d "$changelog_date" +%s 2>/dev/null || true)"
  fi
  if [[ -z "${epoch:-}" ]]; then
    epoch="$(git log -1 --format=%ct 2>/dev/null || date +%s)"
  fi
fi
[[ "$epoch" =~ ^[0-9]+$ ]] || fail "invalid SOURCE_DATE_EPOCH: $epoch"

for required in README.md LICENSE THIRD_PARTY_NOTICES.md packaging/process-manager.1 scripts/install-user.sh scripts/uninstall-user.sh; do
  [[ -f "$required" ]] || fail "missing required source file: $required"
done

tmp_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$tmp_dir"
}
trap cleanup EXIT

top="process-manager_${version}_linux_${arch}"
stage="$tmp_dir/$top"
mkdir -p \
  "$stage/bin" \
  "$stage/share/man/man1" \
  "$stage/share/doc/process-manager"

"$GO_BIN" build -trimpath -buildvcs=false -ldflags "$ldflags" \
  -o "$stage/bin/process-manager" ./cmd/process-manager
chmod 0755 "$stage/bin/process-manager"

cp packaging/process-manager.1 "$stage/share/man/man1/process-manager.1"
cp README.md LICENSE THIRD_PARTY_NOTICES.md "$stage/share/doc/process-manager/"
cp scripts/install-user.sh scripts/uninstall-user.sh "$stage/"
chmod 0755 "$stage/install-user.sh" "$stage/uninstall-user.sh"
chmod 0644 \
  "$stage/share/man/man1/process-manager.1" \
  "$stage/share/doc/process-manager/README.md" \
  "$stage/share/doc/process-manager/LICENSE" \
  "$stage/share/doc/process-manager/THIRD_PARTY_NOTICES.md"

(
  cd "$stage"
  sums_tmp="$tmp_dir/SHA256SUMS"
  find . -type f -print0 |
    LC_ALL=C sort -z |
    xargs -0 sha256sum >"$sums_tmp"
  chmod 0644 "$sums_tmp"
  mv "$sums_tmp" SHA256SUMS
)

# Normalize all archive timestamps and ownership. gzip -n omits the gzip
# header timestamp so repeated builds with the same SOURCE_DATE_EPOCH match.
mkdir -p dist
output="$repo_root/dist/${top}.tar.gz"
tmp_archive="$tmp_dir/${top}.tar.gz"
tar --sort=name --mtime="@${epoch}" --owner=0 --group=0 --numeric-owner \
  --format=gnu -C "$tmp_dir" -cf - "$top" | gzip -n -9 >"$tmp_archive"
mv -f "$tmp_archive" "$output"
echo "package-user: $output"
