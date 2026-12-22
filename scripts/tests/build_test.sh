#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$repo_root"

make build

binary="dist/process-manager"
if [[ ! -x "$binary" ]]; then
  echo "build_test: $binary was not created or is not executable" >&2
  exit 1
fi

version_output="$("$binary" --version)"
if [[ -z "$version_output" ]]; then
  echo "build_test: --version produced no output" >&2
  exit 1
fi
if [[ "$version_output" != *"process-manager"* ]]; then
  echo "build_test: --version output did not identify process-manager" >&2
  exit 1
fi

help_output="$("$binary" --help)"
if [[ "$help_output" != *"--version"* || "$help_output" != *"--help"* ]]; then
  echo "build_test: --help output did not document --version and --help" >&2
  exit 1
fi

tmp_err="$(mktemp)"
trap 'rm -f "$tmp_err"' EXIT
if "$binary" </dev/null >/dev/null 2>"$tmp_err"; then
  echo "build_test: running without a TTY unexpectedly succeeded" >&2
  exit 1
fi
if ! grep -qi "terminal" "$tmp_err"; then
  echo "build_test: non-TTY error did not explain that a terminal is required" >&2
  exit 1
fi
