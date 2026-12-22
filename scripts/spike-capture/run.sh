#!/usr/bin/env bash
# Capture-backend feasibility spike runner (Task 3). Must run as root, in the
# root-helper context: sudo -n ./scripts/spike-capture/run.sh [--out DIR]
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [[ "${EUID}" -ne 0 ]]; then
  echo "run.sh must run as root (try: sudo -n ${HERE}/run.sh)" >&2
  exit 2
fi

BPFTRACE_PATH="/usr/bin/bpftrace"
if [[ ! -x "${BPFTRACE_PATH}" ]]; then
  echo "missing required fixed backend path: ${BPFTRACE_PATH}" >&2
  exit 2
fi
# Version check happens in run.py (exact tested version bpftrace v0.23.2).
if [[ -x /usr/bin/python3 ]]; then
  PYTHON="/usr/bin/python3"
elif command -v python3 >/dev/null 2>&1; then
  PYTHON="$(command -v python3)"
else
  echo "python3 is required to run the spike harness" >&2
  exit 2
fi

exec "${PYTHON}" "${HERE}/run.py" "$@"
