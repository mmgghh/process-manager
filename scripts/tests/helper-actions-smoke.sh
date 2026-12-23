#!/usr/bin/env bash
set -euo pipefail

# Local opt-in smoke test for the real root-only helper's protocol v2
# one-shot action scope. It never runs sudo unless PM_TEST_HELPER_ACTIONS=1 is
# explicitly set by the operator.
if [[ "${PM_TEST_HELPER_ACTIONS:-}" != "1" ]]; then
  echo "helper-actions-smoke: opt-in required; set PM_TEST_HELPER_ACTIONS=1 to run real helper action checks" >&2
  exit 0
fi

fail() {
  echo "helper-actions-smoke: $*" >&2
  exit 1
}

[[ "$(id -u)" -ne 0 ]] ||
  fail "PM_TEST_HELPER_ACTIONS=1 requires an ordinary non-root operator account with sudo"

helper_path="${PM_HELPER_PATH:-}"
if [[ -z "$helper_path" ]]; then
  fail "PM_HELPER_PATH is required (set to built dist/process-manager-helper)"
fi
if [[ "$helper_path" != /* ]]; then
  fail "PM_HELPER_PATH must be an absolute path"
fi
if [[ "$helper_path" == *$'\n'* || "$helper_path" == *$'\r'* ]]; then
  fail "PM_HELPER_PATH contains control newline characters"
fi
if [[ ! -f "$helper_path" || ! -x "$helper_path" ]]; then
  fail "helper not executable at $helper_path"
fi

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
  fail "python3 is required for the framed action protocol smoke"

helper_version="$("$helper_path" --version 2>/dev/null | head -n1 || true)"
[[ "$helper_version" == process-manager-helper* ]] ||
  fail "PM_HELPER_PATH --version did not identify process-manager-helper"
installed_helper_version="$("$installed_helper_path" --version 2>/dev/null | head -n1 || true)"
[[ "$installed_helper_version" == process-manager-helper* ]] ||
  fail "installed helper --version did not identify process-manager-helper"
command -v cmp >/dev/null 2>&1 ||
  fail "cmp is required to verify PM_HELPER_PATH matches the installed helper"
if ! cmp -s "$helper_path" "$installed_helper_path"; then
  fail "PM_HELPER_PATH does not match installed $installed_helper_path"
fi

# The packaged sudoers rule authorizes only the exact no-argument installed
# helper path; the built PM_HELPER_PATH artifact was verified byte-identical.
# Serving mode must be permitted through that rule and refuse an unprivileged
# caller.
if "$installed_helper_path" </dev/null >/dev/null 2>&1; then
  fail "unprivileged helper serving mode unexpectedly succeeded"
fi
if ! sudo -n -- "$installed_helper_path" </dev/null >/dev/null 2>&1; then
  fail "sudo -n -- $installed_helper_path failed; check helper package/sudoers"
fi

# Drive two live helper sessions using only a disposable test-created child:
# 1) a process read scope must reject action.execute;
# 2) a one-shot action scope must reject reads, then signal TERM exactly once.
python3 - "$installed_helper_path" <<'PY'
import json
import os
import select
import struct
import subprocess
import sys
import threading

HELPER_PATH = sys.argv[1]
PROTOCOL_VERSION = 2
MAX_RESPONSE_BYTES = 1 << 20


def boot_id():
    with open("/proc/sys/kernel/random/boot_id", "r", encoding="utf-8") as fh:
        return fh.read().strip()


def start_ticks(pid):
    with open(f"/proc/{pid}/stat", "rb") as fh:
        data = fh.read()
    close_idx = data.rfind(b")")
    if close_idx < 0:
        raise ValueError("malformed proc stat")
    fields = data[close_idx + 2 :].split()
    if len(fields) < 20:
        raise ValueError("short proc stat")
    return int(fields[19])


def effective_uid(pid):
    with open(f"/proc/{pid}/status", "r", encoding="utf-8") as fh:
        for line in fh:
            if line.startswith("Uid:"):
                fields = line.split()
                if len(fields) >= 3:
                    return int(fields[2])
    raise ValueError("proc status uid missing")


def encode_frame(payload):
    data = json.dumps(payload, separators=(",", ":")).encode("utf-8")
    return struct.pack(">I", len(data)) + data


def read_exact(stream, length):
    chunks = []
    remaining = length
    while remaining > 0:
        chunk = stream.read(remaining)
        if not chunk:
            raise EOFError("helper closed stdout")
        chunks.append(chunk)
        remaining -= len(chunk)
    return b"".join(chunks)


def read_response(stream, timeout=10.0):
    ready, _, _ = select.select([stream], [], [], timeout)
    if not ready:
        raise TimeoutError("timed out waiting for helper response")
    header = read_exact(stream, 4)
    length = struct.unpack(">I", header)[0]
    if length == 0 or length > MAX_RESPONSE_BYTES:
        raise ValueError("invalid helper response frame length")
    payload = read_exact(stream, length)
    resp = json.loads(payload.decode("utf-8"))
    if resp.get("v") != PROTOCOL_VERSION:
        raise ValueError("unexpected helper protocol version")
    return resp


class HelperSession:
    def __init__(self):
        self.proc = subprocess.Popen(
            ["/usr/bin/sudo", "-n", "--", HELPER_PATH],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        self.next_id = 1

    def request(self, method, session=None, params=None):
        frame = {"v": PROTOCOL_VERSION, "id": self.next_id, "method": method}
        if session is not None:
            frame["session"] = session
        if params is not None:
            frame["params"] = params
        self.next_id += 1
        self.proc.stdin.write(encode_frame(frame))
        self.proc.stdin.flush()
        return read_response(self.proc.stdout)

    def close_and_wait(self):
        try:
            self.proc.stdin.close()
        except Exception:
            pass
        rc = self.proc.wait(timeout=10)
        stderr = self.proc.stderr.read().decode("utf-8", "replace")
        return rc, stderr

    def stop_on_error(self):
        if self.proc.poll() is None:
            self.proc.kill()
            self.proc.wait(timeout=5)


def expect_ok(resp, label):
    if resp.get("error") is not None:
        raise AssertionError(f"{label}: unexpected error {resp['error']!r}")
    return resp.get("result")


def expect_error_code(resp, label, allowed_codes):
    err = resp.get("error")
    if not err:
        raise AssertionError(f"{label}: expected error, got {resp!r}")
    code = err.get("code")
    if code not in allowed_codes:
        raise AssertionError(f"{label}: error code {code!r}, want {allowed_codes!r}")
    return code


child = subprocess.Popen(
    [sys.executable, "-c", "import time; time.sleep(60)"],
    stdin=subprocess.DEVNULL,
    stdout=subprocess.DEVNULL,
    stderr=subprocess.DEVNULL,
)
reaped = {}
reap_thread = threading.Thread(target=lambda: reaped.setdefault("rc", child.wait()), daemon=True)
reap_thread.start()

try:
    pid = child.pid
    proc_id = {"boot_id": boot_id(), "pid": pid, "start_ticks": start_ticks(pid)}
    uid = effective_uid(pid)

    # Session 1: read scope rejects action.execute without ending the scope.
    read_session = HelperSession()
    try:
        ping = expect_ok(read_session.request("ping"), "ping read scope")
        if ping.get("version") != PROTOCOL_VERSION:
            raise AssertionError(f"ping version = {ping!r}")
        grant = expect_ok(
            read_session.request("open", params={"kind": "process", "process": proc_id}),
            "open process scope",
        )
        if grant.get("kind") != "process" or "action.execute" in grant.get("operations", []):
            raise AssertionError(f"process scope grant = {grant!r}")
        rejected = read_session.request(
            "action.execute", session=grant.get("session")
        )
        expect_error_code(rejected, "action.execute on read scope", {"out_of_scope"})
        detail = expect_ok(
            read_session.request("detail", session=grant.get("session")),
            "detail after rejected action.execute",
        )
        if not isinstance(detail, dict):
            raise AssertionError("detail result is not an object")
        expect_ok(
            read_session.request("close", session=grant.get("session")),
            "close process scope",
        )
        rc, stderr = read_session.close_and_wait()
        if rc != 0 or stderr:
            raise AssertionError(f"read helper session exit={rc} stderr={stderr!r}")
    except Exception:
        read_session.stop_on_error()
        raise

    # Session 2: action scope rejects reads and executes one signal exactly once.
    action_req = {
        "Kind": "signal_process",
        "Elevation": "helper",
        "Process": {
            "Process": proc_id,
            "UID": uid,
            "Signal": "TERM",
        },
    }
    action_session = HelperSession()
    try:
        expect_ok(action_session.request("ping"), "ping action scope")
        grant = expect_ok(
            action_session.request(
                "open", params={"kind": "action", "action": action_req}
            ),
            "open action scope",
        )
        if grant.get("kind") != "action":
            raise AssertionError(f"action scope grant kind = {grant.get('kind')!r}")
        if set(grant.get("operations", [])) != {
            "action.execute",
            "ping",
            "close",
        }:
            raise AssertionError(f"action scope operations = {grant.get('operations')!r}")
        rejected = action_session.request("detail", session=grant.get("session"))
        expect_error_code(
            rejected, "detail on action scope", {"out_of_scope", "unknown_method"}
        )
        result = expect_ok(
            action_session.request("action.execute", session=grant.get("session")),
            "action.execute",
        )
        if (
            result.get("Kind") != "signal_process"
            or result.get("State") != 0
            or result.get("Accepted") is not True
            or result.get("Sent") is not True
        ):
            raise AssertionError(f"action result = {result!r}")
        presence = result.get("Presence") or {}
        if presence.get("State") != 0 or presence.get("Present") is not None:
            raise AssertionError(f"action presence = {presence!r}")
        reap_thread.join(timeout=5)
        if reap_thread.is_alive() or child.returncode is None:
            raise AssertionError("disposable child did not exit after helper signal")
        rc, stderr = action_session.close_and_wait()
        if rc != 0 or stderr:
            raise AssertionError(f"action helper session exit={rc} stderr={stderr!r}")
    except Exception:
        action_session.stop_on_error()
        raise
finally:
    if child.returncode is None:
        child.terminate()
        try:
            child.wait(timeout=3)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait(timeout=3)
    reap_thread.join(timeout=1)
PY

echo "helper-actions-smoke: PASS"
