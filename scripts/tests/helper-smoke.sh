#!/usr/bin/env bash
set -euo pipefail

# Local opt-in smoke test for the real root-only helper over protocol v2. It
# never runs sudo unless PM_TEST_HELPER=1 is explicitly set by the operator.
if [[ "${PM_TEST_HELPER:-}" != "1" ]]; then
  echo "helper-smoke: opt-in required; set PM_TEST_HELPER=1 to run real helper checks" >&2
  exit 0
fi

fail() {
  echo "helper-smoke: $*" >&2
  exit 1
}

[[ "$(id -u)" -ne 0 ]] ||
  fail "PM_TEST_HELPER=1 requires an ordinary non-root operator account with sudo"

helper_path="${PM_HELPER_PATH:-}"
[[ -n "$helper_path" ]] ||
  fail "PM_HELPER_PATH is required (set to built dist/process-manager-helper)"
[[ "$helper_path" == /* ]] || fail "PM_HELPER_PATH must be an absolute path"
[[ "$helper_path" != *$'\n'* && "$helper_path" != *$'\r'* ]] ||
  fail "PM_HELPER_PATH contains control newline characters"
[[ -f "$helper_path" && -x "$helper_path" ]] ||
  fail "helper not executable at $helper_path"

installed_helper_path="/usr/libexec/process-manager/helper"
[[ -f "$installed_helper_path" && -x "$installed_helper_path" ]] ||
  fail "installed helper package is missing $installed_helper_path"
[[ -x /usr/bin/sudo ]] || fail "/usr/bin/sudo is required"
[[ -f /etc/sudoers.d/process-manager ]] ||
  fail "/etc/sudoers.d/process-manager sudoers conffile is missing"
[[ "$(stat -c '%a %U:%G' /etc/sudoers.d/process-manager)" == "440 root:root" ]] ||
  fail "/etc/sudoers.d/process-manager must be mode 440 root:root"
if [[ -x /usr/sbin/visudo ]]; then
  sudo -n /usr/sbin/visudo -cf /etc/sudoers.d/process-manager >/dev/null ||
    fail "visudo -cf rejected /etc/sudoers.d/process-manager"
else
  fail "/usr/sbin/visudo is required to validate the sudoers rule"
fi
command -v python3 >/dev/null 2>&1 ||
  fail "python3 is required for the framed protocol smoke"
command -v cmp >/dev/null 2>&1 ||
  fail "cmp is required to verify PM_HELPER_PATH matches the installed helper"

# --version is local diagnostics only and must work without root.
helper_version="$("$helper_path" --version 2>/dev/null | head -n1 || true)"
[[ "$helper_version" == process-manager-helper* ]] ||
  fail "PM_HELPER_PATH --version did not identify process-manager-helper"
installed_helper_version="$("$installed_helper_path" --version 2>/dev/null | head -n1 || true)"
[[ "$installed_helper_version" == process-manager-helper* ]] ||
  fail "installed helper --version did not identify process-manager-helper"
if [[ "$(id -u)" != "0" ]]; then
  if "$helper_path" </dev/null >/dev/null 2>&1; then
    fail "unprivileged helper serving mode unexpectedly succeeded"
  fi
fi
if ! cmp -s "$helper_path" "$installed_helper_path"; then
  fail "PM_HELPER_PATH does not match installed $installed_helper_path"
fi

# The packaged sudoers rule authorizes only the exact no-argument installed
# helper path; the built PM_HELPER_PATH artifact was verified byte-identical.
if ! sudo -n -- "$installed_helper_path" </dev/null >/dev/null 2>&1; then
  fail "sudo -n -- $installed_helper_path failed; check helper package/sudoers"
fi

# Send a protocol v2 length-prefixed ping frame followed by stdin EOF through
# the exact sudoers-authorized helper path. The helper must exit 0 and emit
# exactly one valid v2 response frame on stdout.
python3 - "$installed_helper_path" <<'PY'
import json
import struct
import subprocess
import sys

HELPER_PATH = sys.argv[1]
PROTOCOL_VERSION = 2
payload = json.dumps(
    {"v": PROTOCOL_VERSION, "id": 1, "method": "ping"}, separators=(",", ":")
).encode("utf-8")
frame = struct.pack(">I", len(payload)) + payload
proc = subprocess.run(
    ["/usr/bin/sudo", "-n", "--", HELPER_PATH],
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
if (
    resp.get("v") != PROTOCOL_VERSION
    or resp.get("id") != 1
    or result.get("version") != PROTOCOL_VERSION
):
    sys.stderr.write("helper-smoke: unexpected ping response\n")
    sys.exit(1)
PY

echo "helper-smoke: PASS"
