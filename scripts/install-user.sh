#!/usr/bin/env bash
# Install process-manager into a per-user prefix without sudo or network.
set -euo pipefail

fail() {
  echo "install-user: $*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: ./install-user.sh [--prefix DIR] [--force]

Installs bin/process-manager, the manual page, documentation, and an
install-manifest under DIR (default: ${PREFIX:-$HOME/.local}). Existing files
that are not listed in an existing install-manifest are never overwritten
unless --force is given. No sudo or network access is used. Verify the archive
before installing with: sha256sum -c SHA256SUMS
EOF
}

prefix="${PREFIX:-${HOME:-}/.local}"
if [[ -z "${PREFIX:-}" && -z "${HOME:-}" ]]; then
  fail "HOME or PREFIX must be set, or pass --prefix DIR"
fi
force=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --prefix)
      [[ $# -ge 2 ]] || {
        echo "install-user: --prefix requires a directory" >&2
        exit 2
      }
      prefix="$2"
      shift 2
      ;;
    --prefix=*)
      prefix="${1#--prefix=}"
      shift
      ;;
    --force)
      force=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "install-user: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done
[[ -n "$prefix" ]] || fail "prefix directory must not be empty"

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
sources=(
  "bin/process-manager"
  "share/man/man1/process-manager.1"
  "share/doc/process-manager/README.md"
  "share/doc/process-manager/LICENSE"
  "share/doc/process-manager/THIRD_PARTY_NOTICES.md"
)
for rel in "${sources[@]}"; do
  [[ -f "$script_dir/$rel" ]] || fail "missing archive file: $script_dir/$rel"
done
[[ -x "$script_dir/bin/process-manager" ]] || fail "archive binary is not executable: $script_dir/bin/process-manager"

if [[ -e "$prefix" && ! -d "$prefix" ]]; then
  fail "prefix is not a directory: $prefix"
fi
mkdir -p -- "$prefix"
prefix="$(cd -- "$prefix" && pwd -P)"

validate_rel_path() {
  local path="$1" part
  local -a parts=()
  [[ -n "$path" ]] || return 1
  [[ "$path" != /* ]] || return 1
  IFS='/' read -r -a parts <<<"$path"
  for part in "${parts[@]}"; do
    [[ -n "$part" ]] || return 1
    case "$part" in
      .|..) return 1 ;;
    esac
  done
  return 0
}

check_parent_dirs() {
  local rel="$1" dir part cur="$prefix"
  local -a parts=()
  dir="$(dirname -- "$rel")"
  IFS='/' read -r -a parts <<<"$dir"
  for part in "${parts[@]}"; do
    [[ -n "$part" && "$part" != "." ]] || continue
    cur="$cur/$part"
    [[ ! -L "$cur" ]] || return 1
    [[ ! -e "$cur" || -d "$cur" ]] || return 1
  done
  return 0
}

manifest_rel="share/doc/process-manager/install-manifest"
manifest="$prefix/$manifest_rel"
declare -A listed=()
if [[ -L "$manifest" ]]; then
  fail "refusing to use symlink install manifest: $manifest"
fi
if [[ -e "$manifest" ]]; then
  [[ -f "$manifest" ]] || fail "install manifest is not a regular file: $manifest"
  while IFS= read -r line || [[ -n "$line" ]]; do
    validate_rel_path "$line" || fail "existing install manifest contains invalid path: $line"
    listed["$line"]=1
  done <"$manifest"
fi

declare -a conflicts=()
for rel in "${sources[@]}"; do
  check_parent_dirs "$rel" || fail "refusing to write through a symlink or non-directory parent under prefix: $rel"
  target="$prefix/$rel"
  if [[ -e "$target" || -L "$target" ]]; then
    if [[ -d "$target" && ! -L "$target" ]]; then
      fail "install target is a directory: $target"
    fi
    if [[ "$force" -ne 1 && -z "${listed[$rel]:-}" ]]; then
      conflicts+=("$rel")
    fi
  fi
done
if [[ ${#conflicts[@]} -gt 0 ]]; then
  fail "refusing to overwrite pre-existing unlisted file(s) (use --force): ${conflicts[*]}"
fi

for rel in "${sources[@]}"; do
  target="$prefix/$rel"
  parent="$(dirname -- "$target")"
  install -d -m 0755 -- "$parent"
  if [[ -e "$target" || -L "$target" ]]; then
    rm -f -- "$target"
  fi
  if [[ "$rel" == "bin/process-manager" ]]; then
    install -m 0755 -- "$script_dir/$rel" "$target"
  else
    install -m 0644 -- "$script_dir/$rel" "$target"
  fi
done

doc_dir="$prefix/share/doc/process-manager"
install -d -m 0755 -- "$doc_dir"
tmp_manifest="$doc_dir/.install-manifest.tmp.$$"
cleanup_tmp() {
  rm -f -- "$tmp_manifest"
}
trap cleanup_tmp EXIT
printf '%s\n' "${sources[@]}" | LC_ALL=C sort >"$tmp_manifest"
chmod 0644 "$tmp_manifest"
mv -f -- "$tmp_manifest" "$manifest"
trap - EXIT

echo "install-user: installed process-manager into $prefix"
