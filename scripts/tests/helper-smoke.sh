#!/usr/bin/env bash
set -euo pipefail

# Local opt-in smoke test for the real root-only helper. It never runs sudo
# unless PM_TEST_HELPER=1 is explicitly set by the operator.
if [[ "${PM_TEST_HELPER:-}" != "1" ]]; then
  echo "helper-smoke: opt-in required; set PM_TEST_HELPER=1 to run real helper checks" >&2
  exit 0
fi

helper_path="${PM_HELPER_PATH:-/usr/libexec/process-manager/helper}"
if [[ "$helper_path" != /* ]]; then
  echo "helper-smoke: PM_HELPER_PATH must be an absolute path" >&2
  exit 1
fi
if [[ ! -x "$helper_path" ]]; then
  echo "helper-smoke: helper not executable at $helper_path" >&2
  exit 1
fi

# --version is local diagnostics only and must work without root.
"$helper_path" --version

# Serving mode must refuse an unprivileged caller.
if [[ "$(id -u)" != "0" ]]; then
  if "$helper_path" </dev/null >/dev/null 2>&1; then
    echo "helper-smoke: unprivileged serving mode unexpectedly succeeded" >&2
    exit 1
  fi
fi

if [[ ! -x /usr/bin/sudo ]]; then
  echo "helper-smoke: /usr/bin/sudo is required" >&2
  exit 1
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "helper-smoke: python3 is required for the framed protocol smoke" >&2
  exit 1
fi

# Run the real helper through sudo with exact no-argument argv and send a
# length-prefixed ping frame followed by stdin EOF. The helper must exit 0
# and emit only a valid protocol frame on stdout.
python3 - "$helper_path" <<'PY'
import json
import struct
import subprocess
import sys

path = sys.argv[1]
payload = json.dumps({"v": 1, "id": 1, "method": "ping"}, separators=(",", ":")).encode()
frame = struct.pack(">I", len(payload)) + payload
proc = subprocess.run(
    ["/usr/bin/sudo", "-n", "--", path],
    input=frame,
    stdout=subprocess.PIPE,
    stderr=subprocess.PIPE,
    timeout=15,
)
if proc.returncode != 0:
    sys.stderr.write("helper-smoke: helper exited nonzero\n")
    sys.exit(1)
out = proc.stdout
if len(out) < 4:
    sys.stderr.write("helper-smoke: missing protocol response\n")
    sys.exit(1)
length = struct.unpack(">I", out[:4])[0]
if length == 0 or length > 64 * 1024 or len(out) != 4 + length:
    sys.stderr.write("helper-smoke: invalid protocol framing\n")
    sys.exit(1)
try:
    resp = json.loads(out[4:].decode("utf-8"))
except Exception:
    sys.stderr.write("helper-smoke: invalid protocol JSON\n")
    sys.exit(1)
result = resp.get("result") or {}
if resp.get("v") != 1 or resp.get("id") != 1 or result.get("version") != 1:
    sys.stderr.write("helper-smoke: unexpected ping response\n")
    sys.exit(1)
PY

echo "helper-smoke: PASS"
