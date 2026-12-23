#!/usr/bin/env bash
# Verify that a vendored, network-disabled, static build succeeds without
# using the Go module cache. No sudo or network access is required.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

fail() {
  echo "check-offline-build: $*" >&2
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
[[ -n "$GO_BIN" ]] || fail "Go >= 1.26 is required"

tmp_dir="$(mktemp -d)"
cleanup() {
  rm -rf "$tmp_dir"
}
trap cleanup EXIT

copy_tree() {
  local dest="$1"
  mkdir -p "$dest"
  # Copy tracked source files and required metadata without .git/dist/docs/local_docs.
  tar -C "$repo_root" \
    --exclude='.git' --exclude='dist' --exclude='docs/local_docs' \
    --exclude='vendor' --exclude='.github' \
    -cf - . | tar -C "$dest" -xf -
}

work="$tmp_dir/src"
copy_tree "$work"
if [[ -f "$repo_root/vendor/modules.txt" ]]; then
  cp -a "$repo_root/vendor" "$work/vendor"
else
  echo "check-offline-build: creating vendor tree in temporary copy"
  (cd "$work" && GOFLAGS='' GOTOOLCHAIN=local GOPROXY=off "$GO_BIN" mod vendor)
fi
[[ -f "$work/vendor/modules.txt" ]] || fail "vendor/modules.txt missing after vendoring"

empty_cache="$tmp_dir/empty-modcache"
empty_gocache="$tmp_dir/gocache"
mkdir -p "$empty_cache" "$empty_gocache"
export GOTOOLCHAIN=local
export GOFLAGS=-mod=vendor
export GOPROXY=off
export GOSUMDB=off
export GOMODCACHE="$empty_cache"
export GOCACHE="$empty_gocache"
export CGO_ENABLED=0
export HTTPS_PROXY=http://127.0.0.1:1
export HTTP_PROXY=http://127.0.0.1:1
export ALL_PROXY=http://127.0.0.1:1
export NO_PROXY=
export GO="$GO_BIN"
go_dir="$(dirname "$GO_BIN")"
export PATH="$go_dir:$PATH"

make -C "$work" build >/dev/null
for binary in "$work/dist/process-manager" "$work/dist/process-manager-helper"; do
  [[ -x "$binary" ]] || fail "missing built binary: $binary"
  if command -v ldd >/dev/null 2>&1; then
    if ldd "$binary" 2>&1 | grep -vq 'not a dynamic executable\|statically linked'; then
      ldd "$binary" >&2 || true
      fail "binary is not static: $binary"
    fi
  fi
done
"$work/dist/process-manager" --version >/dev/null
"$work/dist/process-manager-helper" --version >/dev/null
echo "check-offline-build: PASS (vendored offline static build with empty module cache)"
