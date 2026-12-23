#!/usr/bin/env bash
# Uninstall process-manager from a per-user prefix using only its manifest.
set -euo pipefail

fail() {
  echo "uninstall-user: $*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: ./uninstall-user.sh [--prefix DIR]

Removes only regular files and symlinks listed in
DIR/share/doc/process-manager/install-manifest, the manifest itself, and empty
directories owned by that manifest. Default DIR is ${PREFIX:-$HOME/.local}.
Every manifest path is validated to stay inside DIR and paths containing
absolute components or ".." are rejected before anything is removed.
EOF
}

prefix="${PREFIX:-${HOME:-}/.local}"
if [[ -z "${PREFIX:-}" && -z "${HOME:-}" ]]; then
  fail "HOME or PREFIX must be set, or pass --prefix DIR"
fi
while [[ $# -gt 0 ]]; do
  case "$1" in
    --prefix)
      [[ $# -ge 2 ]] || {
        echo "uninstall-user: --prefix requires a directory" >&2
        exit 2
      }
      prefix="$2"
      shift 2
      ;;
    --prefix=*)
      prefix="${1#--prefix=}"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "uninstall-user: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done
[[ -n "$prefix" ]] || fail "prefix directory must not be empty"

if [[ ! -e "$prefix" ]]; then
  echo "uninstall-user: prefix does not exist; nothing to remove: $prefix"
  exit 0
fi
[[ -d "$prefix" ]] || fail "prefix is not a directory: $prefix"
prefix="$(cd -- "$prefix" && pwd -P)"
manifest_rel="share/doc/process-manager/install-manifest"
manifest="$prefix/$manifest_rel"
if [[ ! -e "$manifest" && ! -L "$manifest" ]]; then
  echo "uninstall-user: no install manifest at $manifest; nothing to remove"
  exit 0
fi
[[ ! -L "$manifest" && -f "$manifest" ]] || fail "install manifest is not a regular file: $manifest"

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

path_inside_prefix() {
  local rel="$1" target resolved
  target="$prefix/$rel"
  resolved="$(realpath -m -- "$target")"
  case "$prefix" in
    /)
      [[ "$resolved" == /?* ]] || return 1
      ;;
    *)
      [[ "$resolved" == "$prefix"/* ]] || return 1
      ;;
  esac
  return 0
}

declare -a entries=()
while IFS= read -r line || [[ -n "$line" ]]; do
  validate_rel_path "$line" || fail "rejecting invalid manifest path: $line"
  path_inside_prefix "$line" || fail "rejecting manifest path outside prefix: $line"
  target="$prefix/$line"
  if [[ -L "$target" ]]; then
    :
  elif [[ -e "$target" ]]; then
    [[ -f "$target" ]] || fail "refusing to remove non-regular manifest path: $line"
  fi
  entries+=("$line")
done <"$manifest"

if ! path_inside_prefix "$manifest_rel"; then
  fail "rejecting manifest path outside prefix: $manifest_rel"
fi

for rel in "${entries[@]}"; do
  target="$prefix/$rel"
  if [[ -L "$target" || -f "$target" ]]; then
    rm -f -- "$target"
  fi
done
rm -f -- "$manifest"

declare -A dirs=()
add_parent_dirs() {
  local rel="$1" dir
  dir="$(dirname -- "$rel")"
  while [[ "$dir" != "." && "$dir" != "/" && -n "$dir" ]]; do
    dirs["$dir"]=1
    dir="$(dirname -- "$dir")"
  done
}
for rel in "${entries[@]}"; do
  add_parent_dirs "$rel"
done
add_parent_dirs "$manifest_rel"

while IFS= read -r dir; do
  [[ -n "$dir" ]] || continue
  if path_inside_prefix "$dir"; then
    rmdir -- "$prefix/$dir" 2>/dev/null || true
  fi
done < <(printf '%s\n' "${!dirs[@]}" | awk -F/ '{print NF "\t" $0}' | LC_ALL=C sort -rn | cut -f2-)

echo "uninstall-user: removed process-manager from $prefix"
