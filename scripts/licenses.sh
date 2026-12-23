#!/usr/bin/env bash
# Check dependency licenses and generate THIRD_PARTY_NOTICES.md.
#
# Usage:
#   scripts/licenses.sh [--check] [--root DIR] [--output FILE] [--modcache DIR]
#   scripts/licenses.sh --write [--root DIR] [--output FILE] [--modcache DIR]
#
# Every module listed in go.mod (and every module in vendor/ when a vendor
# tree is present) must have a recognizable license from the allowlist:
# MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, or ISC. The notice file includes
# the project's own MIT license, each dependency's license text, and the BPF
# capture note from ADR 0001. Default mode checks that the committed notice file
# matches; --write regenerates it. No network access is performed.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/licenses.sh [--check|--write] [--root DIR] [--output FILE] [--modcache DIR]

  --check      verify THIRD_PARTY_NOTICES.md matches generated output (default)
  --write      regenerate THIRD_PARTY_NOTICES.md
  --root DIR   repository root containing go.mod and LICENSE (default: repo root)
  --output     notice file path (default: ROOT/THIRD_PARTY_NOTICES.md)
  --modcache   Go module cache directory (default: go env GOMODCACHE)
EOF
}

mode="check"
root=""
output=""
modcache=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --check)
      mode="check"
      shift
      ;;
    --write)
      mode="write"
      shift
      ;;
    --root)
      if [[ $# -lt 2 ]]; then
        echo "licenses: --root requires a directory" >&2
        exit 2
      fi
      root="$2"
      shift 2
      ;;
    --output)
      if [[ $# -lt 2 ]]; then
        echo "licenses: --output requires a file" >&2
        exit 2
      fi
      output="$2"
      shift 2
      ;;
    --modcache)
      if [[ $# -lt 2 ]]; then
        echo "licenses: --modcache requires a directory" >&2
        exit 2
      fi
      modcache="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "licenses: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ -z "$root" ]]; then
  script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  root="$(cd "$script_dir/.." && pwd)"
fi
if [[ ! -d "$root" ]]; then
  echo "licenses: root is not a directory: $root" >&2
  exit 1
fi
if [[ ! -f "$root/go.mod" ]]; then
  echo "licenses: missing $root/go.mod" >&2
  exit 1
fi
if [[ ! -f "$root/LICENSE" ]]; then
  echo "licenses: missing $root/LICENSE" >&2
  exit 1
fi
if [[ -z "$output" ]]; then
  output="$root/THIRD_PARTY_NOTICES.md"
fi

declare -a go_modules=()
while IFS= read -r raw_line || [[ -n "$raw_line" ]]; do
  line="${raw_line%%//*}"
  # Trim leading and trailing whitespace.
  line="${line#"${line%%[![:space:]]*}"}"
  line="${line%"${line##*[![:space:]]}"}"
  [[ -z "$line" ]] && continue

  if [[ "$line" =~ ^require[[:space:]]*\($ ]]; then
    while IFS= read -r raw_entry || [[ -n "$raw_entry" ]]; do
      entry="${raw_entry%%//*}"
      entry="${entry#"${entry%%[![:space:]]*}"}"
      entry="${entry%"${entry##*[![:space:]]}"}"
      [[ -z "$entry" ]] && continue
      if [[ "$entry" == ")" ]]; then
        break
      fi
      read -r mod ver _ <<<"$entry"
      if [[ -n "${mod:-}" && -n "${ver:-}" ]]; then
        go_modules+=("$mod|$ver")
      fi
    done
  elif [[ "$line" =~ ^require[[:space:]]+(.+)$ ]]; then
    entry="${BASH_REMATCH[1]}"
    read -r mod ver _ <<<"$entry"
    if [[ -n "${mod:-}" && -n "${ver:-}" ]]; then
      go_modules+=("$mod|$ver")
    fi
  fi
done <"$root/go.mod"

if [[ ${#go_modules[@]} -eq 0 ]]; then
  echo "licenses: no require entries found in $root/go.mod" >&2
  exit 1
fi

vendor_dir="$root/vendor"
declare -A all_modules=()
declare -A vendor_modules=()

if [[ -d "$vendor_dir" ]]; then
  if [[ ! -f "$vendor_dir/modules.txt" ]]; then
    echo "licenses: vendor directory exists without vendor/modules.txt" >&2
    exit 1
  fi
  while IFS= read -r raw_line || [[ -n "$raw_line" ]]; do
    if [[ "$raw_line" == "# "* ]]; then
      rest="${raw_line#\# }"
      read -r mod ver _ <<<"$rest"
      if [[ -n "${mod:-}" && -n "${ver:-}" && "$mod" != "explicit" ]]; then
        vendor_modules["$mod"]="$ver"
      fi
    fi
  done <"$vendor_dir/modules.txt"
  for entry in "${go_modules[@]}"; do
    mod="${entry%%|*}"
    ver="${entry##*|}"
    if [[ -z "${vendor_modules[$mod]:-}" ]]; then
      echo "licenses: vendored tree is missing go.mod module $mod" >&2
      exit 1
    fi
    if [[ "${vendor_modules[$mod]}" != "$ver" ]]; then
      echo "licenses: vendor version mismatch for $mod: go.mod=$ver vendor=${vendor_modules[$mod]}" >&2
      exit 1
    fi
    all_modules["$mod|$ver"]=1
  done
  for mod in "${!vendor_modules[@]}"; do
    ver="${vendor_modules[$mod]}"
    all_modules["$mod|$ver"]=1
  done
else
  go_bin="${GO:-go}"
  if [[ -z "$modcache" ]]; then
    if ! modcache="$("$go_bin" env GOMODCACHE 2>/dev/null)" || [[ -z "$modcache" ]]; then
      if [[ -n "${GOMODCACHE:-}" ]]; then
        modcache="$GOMODCACHE"
      else
        modcache="${GOPATH:-$HOME/go}/pkg/mod"
      fi
    fi
  fi
  if [[ ! -d "$modcache" ]]; then
    echo "licenses: module cache directory not found: $modcache" >&2
    exit 1
  fi
  for entry in "${go_modules[@]}"; do
    all_modules["$entry"]=1
  done
fi

escape_module_path() {
  local input="$1" output="" ch
  local i
  for ((i = 0; i < ${#input}; i++)); do
    ch="${input:i:1}"
    if [[ "$ch" =~ [A-Z] ]]; then
      output+="!${ch,,}"
    else
      output+="$ch"
    fi
  done
  printf '%s' "$output"
}

find_license_file() {
  local dir="$1" candidate
  for candidate in LICENSE LICENSE.txt LICENSE.md LICENSE.rst COPYING COPYING.txt COPYING.md COPYRIGHT UNLICENSE; do
    if [[ -f "$dir/$candidate" ]]; then
      printf '%s\n' "$dir/$candidate"
      return 0
    fi
  done
  local matches=()
  shopt -s nullglob
  matches=("$dir"/LICENSE* "$dir"/COPYING* "$dir"/UNLICENSE*)
  shopt -u nullglob
  if [[ ${#matches[@]} -eq 1 && -f "${matches[0]}" ]]; then
    printf '%s\n' "${matches[0]}"
    return 0
  fi
  return 1
}

classify_license() {
  local file="$1" text flat
  text="$(tr -d '\r' <"$file")"
  flat="$(printf '%s' "$text" | tr '\n\t' '  ' | tr -s '[:space:]' ' ')"
  if [[ "$flat" == *"Apache License"* && "$flat" == *"Version 2.0"* ]]; then
    printf '%s' "Apache-2.0"
    return 0
  fi
  if [[ "$flat" == *"MIT License"* ]] ||
    [[ "$flat" == *"Permission is hereby granted, free of charge"* && "$flat" == *'THE SOFTWARE IS PROVIDED "AS IS"'* ]]; then
    printf '%s' "MIT"
    return 0
  fi
  if [[ "$flat" == *"Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee"* ]]; then
    printf '%s' "ISC"
    return 0
  fi
  if [[ "$flat" == *"Redistribution and use in source and binary forms"* ]]; then
    if [[ "$flat" == *"Neither the name of"* ]]; then
      printf '%s' "BSD-3-Clause"
      return 0
    fi
    if [[ "$flat" == *"Redistributions of source code must retain"* && "$flat" == *"Redistributions in binary form must reproduce"* ]]; then
      printf '%s' "BSD-2-Clause"
      return 0
    fi
  fi
  return 1
}

is_allowed_license() {
  case "$1" in
    MIT|BSD-2-Clause|BSD-3-Clause|Apache-2.0|ISC) return 0 ;;
    *) return 1 ;;
  esac
}

declare -a module_keys=()
declare -A notice_license=()
declare -A notice_text=()

for entry in "${!all_modules[@]}"; do
  mod="${entry%%|*}"
  ver="${entry##*|}"
  if [[ -d "$vendor_dir" ]]; then
    mod_dir="$vendor_dir/$mod"
    if [[ ! -d "$mod_dir" ]]; then
      echo "licenses: vendored module directory missing: $mod" >&2
      exit 1
    fi
  else
    mod_dir="$modcache/$(escape_module_path "$mod")@$ver"
    if [[ ! -d "$mod_dir" ]]; then
      echo "licenses: module not found in vendor or module cache: $mod $ver ($mod_dir)" >&2
      exit 1
    fi
  fi
  license_file="$(find_license_file "$mod_dir")" || {
    echo "licenses: missing license file for $mod $ver in $mod_dir" >&2
    exit 1
  }
  license_id="$(classify_license "$license_file")" || {
    echo "licenses: unknown or disallowed license for $mod $ver ($license_file)" >&2
    exit 1
  }
  if ! is_allowed_license "$license_id"; then
    echo "licenses: license $license_id for $mod $ver is not in the allowlist" >&2
    exit 1
  fi
  key="$mod|$ver"
  module_keys+=("$key")
  notice_license["$key"]="$license_id"
  notice_text["$key"]="$(tr -d '\r' <"$license_file")"
done

mapfile -t sorted_keys < <(printf '%s\n' "${module_keys[@]}" | LC_ALL=C sort)

generate_notices() {
  cat <<'EOF'
# Third-Party Notices

This file is generated by `scripts/licenses.sh --write` from `go.mod` and the
license files in `vendor/` (or the Go module cache for source checkouts). Do
not edit it by hand. Dependency licenses are restricted to the allowlist:
MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, and ISC.

## Original project license

Process Manager original code and embedded fixed capture scripts are licensed
under the MIT License:

```text
EOF
  tr -d '\r' <"$root/LICENSE"
  printf '\n```\n'
  printf '\n## Third-party Go modules (%d)\n' "${#sorted_keys[@]}"
  local key mod ver license_id
  for key in "${sorted_keys[@]}"; do
    mod="${key%%|*}"
    ver="${key##*|}"
    license_id="${notice_license[$key]}"
    printf '\n### %s %s\n\n' "$mod" "$ver"
    printf 'License: %s\n\n' "\`$license_id\`"
    printf '```text\n'
    printf '%s\n' "${notice_text[$key]}"
    printf '```\n'
  done
  cat <<'EOF'

## BPF capture scripts and external tools

Process capture uses fixed, embedded bpftrace probe scripts that were authored
for this project and are distributed under the MIT License. They read only
socket metadata and byte counters; no packet payload is read, and no
third-party BPF object is embedded or linked. At runtime the root helper invokes
the separately installed Debian package `bpftrace` at `/usr/bin/bpftrace`
(tested version `v0.23.2`) as an external tool; it is not bundled in this
repository or in the binaries. See `docs/adr/0001-capture-backend.md`.

If the ADR 0001 fallback (embedded CO-RE eBPF via `cilium/ebpf`) is ever
adopted, its module license and BPF object license declaration must be
reviewed, added to the allowlist and notices, and verified before merge.
EOF
}

tmp_file="$(mktemp)"
trap 'rm -f "$tmp_file"' EXIT
generate_notices >"$tmp_file"

if [[ "$mode" == "write" ]]; then
  cp "$tmp_file" "$output"
  echo "licenses: wrote $output (${#sorted_keys[@]} modules)"
else
  if [[ ! -f "$output" ]]; then
    echo "licenses: missing notice file $output (run scripts/licenses.sh --write)" >&2
    exit 1
  fi
  if ! diff -u "$output" "$tmp_file"; then
    echo "licenses: $output is out of date (run scripts/licenses.sh --write)" >&2
    exit 1
  fi
  echo "licenses: OK ($output; ${#sorted_keys[@]} modules)"
fi
