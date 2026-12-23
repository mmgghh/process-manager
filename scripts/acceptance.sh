#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

fail() {
  echo "acceptance: FAIL: $*" >&2
  exit 1
}

note() {
  echo "acceptance: $*"
}

is_on() {
  local value="${!1:-}"
  [[ -n "$value" && "$value" != "0" ]]
}

go_bin="${GO:-go}"
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.26.0}"

abs_path() {
  case "$1" in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s/%s\n' "$PWD" "$1" ;;
  esac
}

json_out="${PM_ACCEPTANCE_JSON_OUT:-}"
metadata_out="${PM_ACCEPTANCE_METADATA_OUT:-}"
if [[ -n "$json_out" ]]; then
  json_out="$(abs_path "$json_out")"
fi
if [[ -n "$metadata_out" ]]; then
  metadata_out="$(abs_path "$metadata_out")"
fi

docker_mode="${PM_TEST_DOCKER_MODE:-}"
docker_host="${PM_TEST_DOCKER_HOST:-}"
helper_on=0
helper_actions_on=0
actions_on=0
capture_on=0
stress_on=0
host_on=0
is_on PM_TEST_HELPER && helper_on=1
is_on PM_TEST_HELPER_ACTIONS && helper_actions_on=1
is_on PM_TEST_ACTIONS && actions_on=1
is_on PM_TEST_CAPTURE && capture_on=1
is_on PM_TEST_STRESS && stress_on=1
is_on PM_TEST_HOST && host_on=1

live_modes=()
fixture_only=1

write_acceptance_metadata() {
  local status=$?
  trap - EXIT
  if [[ -n "$metadata_out" ]]; then
    mkdir -p "$(dirname "$metadata_out")" || true
    ACCEPTANCE_META_OUT="$metadata_out" \
    ACCEPTANCE_EXIT_STATUS="$status" \
    ACCEPTANCE_FIXTURE_ONLY="$fixture_only" \
    ACCEPTANCE_DOCKER_MODE="$docker_mode" \
    ACCEPTANCE_DOCKER_HOST="$docker_host" \
    ACCEPTANCE_HELPER="$helper_on" \
    ACCEPTANCE_HELPER_ACTIONS="$helper_actions_on" \
    ACCEPTANCE_ACTIONS="$actions_on" \
    ACCEPTANCE_CAPTURE="$capture_on" \
    ACCEPTANCE_STRESS="$stress_on" \
    ACCEPTANCE_HOST="$host_on" \
    ACCEPTANCE_JSON_OUT="$json_out" \
    ACCEPTANCE_REQUESTED="$(printf '%s\n' "${live_modes[@]}")" \
      python3 - <<'PY'
import json
import os

requested = [line for line in os.environ.get("ACCEPTANCE_REQUESTED", "").splitlines() if line]
data = {
    "schema_version": 1,
    "mode": "fixture" if os.environ.get("ACCEPTANCE_FIXTURE_ONLY") == "1" else "live",
    "fixture_only": os.environ.get("ACCEPTANCE_FIXTURE_ONLY") == "1",
    "exit_status": int(os.environ.get("ACCEPTANCE_EXIT_STATUS", "0")),
    "requested": requested,
    "docker_mode": os.environ.get("ACCEPTANCE_DOCKER_MODE", ""),
    "docker_host": os.environ.get("ACCEPTANCE_DOCKER_HOST", ""),
    "helper": os.environ.get("ACCEPTANCE_HELPER") == "1",
    "helper_actions": os.environ.get("ACCEPTANCE_HELPER_ACTIONS") == "1",
    "actions": os.environ.get("ACCEPTANCE_ACTIONS") == "1",
    "capture": os.environ.get("ACCEPTANCE_CAPTURE") == "1",
    "stress": os.environ.get("ACCEPTANCE_STRESS") == "1",
    "host": os.environ.get("ACCEPTANCE_HOST") == "1",
    "go_test_json": os.environ.get("ACCEPTANCE_JSON_OUT", ""),
}
with open(os.environ["ACCEPTANCE_META_OUT"], "w", encoding="utf-8") as fh:
    json.dump(data, fh, indent=2, sort_keys=True)
    fh.write("\n")
PY
  fi
  exit "$status"
}

if [[ -n "$metadata_out" ]]; then
  command -v python3 >/dev/null 2>&1 || fail "python3 is required for PM_ACCEPTANCE_METADATA_OUT"
fi
trap write_acceptance_metadata EXIT

# --- Docker live gate preflight ---
if [[ -n "$docker_mode" || -n "$docker_host" ]]; then
  fixture_only=0
  if [[ -z "$docker_mode" ]]; then
    fail "PM_TEST_DOCKER_MODE is required when PM_TEST_DOCKER_HOST is set"
  fi
  if [[ -z "$docker_host" ]]; then
    fail "PM_TEST_DOCKER_HOST is required when PM_TEST_DOCKER_MODE is set"
  fi
  case "$docker_mode" in
    rootless|standard) ;;
    *) fail "PM_TEST_DOCKER_MODE must be rootless or standard (got '$docker_mode')" ;;
  esac
  docker_path="$docker_host"
  if [[ "$docker_path" == unix://* ]]; then
    docker_path="${docker_path#unix://}"
  fi
  if [[ "$docker_path" != /* ]]; then
    fail "PM_TEST_DOCKER_HOST must be unix:///absolute/path or an absolute Unix socket path"
  fi
  if [[ ! -S "$docker_path" ]]; then
    fail "Docker Unix socket not found at $docker_path"
  fi
  command -v docker >/dev/null 2>&1 || fail "independent docker CLI oracle is required"
  live_modes+=("docker=$docker_mode")
fi

# --- Helper live gate preflight ---
if (( helper_on || capture_on )); then
  fixture_only=0
  [[ -x /usr/libexec/process-manager/helper ]] || fail "/usr/libexec/process-manager/helper is not installed/executable"
  [[ -x /usr/bin/sudo ]] || fail "/usr/bin/sudo is required for the helper gate"
  [[ -f /etc/sudoers.d/process-manager ]] || fail "/etc/sudoers.d/process-manager sudoers conffile is missing"
  [[ "$(stat -c '%a %U:%G' /etc/sudoers.d/process-manager)" == "440 root:root" ]] ||
    fail "/etc/sudoers.d/process-manager must be mode 440 root:root"
  if [[ -x /usr/sbin/visudo ]]; then
    sudo -n /usr/sbin/visudo -cf /etc/sudoers.d/process-manager >/dev/null ||
      fail "visudo -cf rejected /etc/sudoers.d/process-manager"
  else
    fail "/usr/sbin/visudo is required to validate the sudoers rule"
  fi
  if (( helper_on )); then
    live_modes+=("helper")
  fi
fi

# --- Local action live gate preflight ---
if (( actions_on )); then
  fixture_only=0
  [[ "$(id -u)" -ne 0 ]] ||
    fail "PM_TEST_ACTIONS=1 requires an ordinary non-root operator account"
  [[ "$(uname -s)" == "Linux" ]] ||
    fail "PM_TEST_ACTIONS=1 requires Linux"
  [[ -r /proc/self/stat && -r /proc/sys/kernel/random/boot_id ]] ||
    fail "PM_TEST_ACTIONS=1 requires readable host procfs (stat and boot_id)"
  live_modes+=("actions-local")
fi

# --- Helper action live gate preflight ---
if (( helper_actions_on )); then
  fixture_only=0
  [[ "$(id -u)" -ne 0 ]] ||
    fail "PM_TEST_HELPER_ACTIONS=1 requires an ordinary non-root operator account with sudo"
  helper_actions_path="${PM_HELPER_PATH:-}"
  if [[ -z "$helper_actions_path" ]]; then
    fail "PM_HELPER_PATH is required for PM_TEST_HELPER_ACTIONS=1 (set to built dist/process-manager-helper)"
  fi
  if [[ "$helper_actions_path" != /* ]]; then
    fail "PM_HELPER_PATH must be an absolute path"
  fi
  if [[ "$helper_actions_path" == *$'\n'* || "$helper_actions_path" == *$'\r'* ]]; then
    fail "PM_HELPER_PATH contains control newline characters"
  fi
  if [[ ! -f "$helper_actions_path" || ! -x "$helper_actions_path" ]]; then
    fail "PM_HELPER_PATH is not an executable regular file: $helper_actions_path"
  fi
  helper_actions_installed="/usr/libexec/process-manager/helper"
  [[ -f "$helper_actions_installed" && -x "$helper_actions_installed" ]] ||
    fail "installed $helper_actions_installed is required for PM_TEST_HELPER_ACTIONS=1"
  [[ -x /usr/bin/sudo ]] || fail "/usr/bin/sudo is required for the helper action gate"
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
  helper_actions_version="$("$helper_actions_path" --version 2>/dev/null | head -n1 || true)"
  [[ "$helper_actions_version" == process-manager-helper* ]] ||
    fail "PM_HELPER_PATH --version did not identify process-manager-helper (got '$helper_actions_version')"
  installed_helper_version="$("$helper_actions_installed" --version 2>/dev/null | head -n1 || true)"
  [[ "$installed_helper_version" == process-manager-helper* ]] ||
    fail "installed helper --version did not identify process-manager-helper (got '$installed_helper_version')"
  command -v cmp >/dev/null 2>&1 || fail "cmp is required to verify PM_HELPER_PATH matches the installed helper"
  if ! cmp -s "$helper_actions_path" "$helper_actions_installed"; then
    fail "PM_HELPER_PATH does not match installed $helper_actions_installed"
  fi
  if ! sudo -n -- "$helper_actions_installed" </dev/null >/dev/null 2>&1; then
    fail "sudo -n -- $helper_actions_installed failed; check helper package/sudoers"
  fi
  live_modes+=("helper-actions")
fi

# --- Capture live gate preflight ---
if (( capture_on )); then
  fixture_only=0
  [[ -x /usr/bin/bpftrace ]] || fail "/usr/bin/bpftrace is required for the capture gate"
  bpftrace_version="$(/usr/bin/bpftrace --version 2>/dev/null | head -n1 || true)"
  [[ "$bpftrace_version" == "bpftrace v0.23.2" ]] ||
    fail "capture gate requires /usr/bin/bpftrace v0.23.2 (got '$bpftrace_version')"
  [[ -r /sys/kernel/btf/vmlinux && -s /sys/kernel/btf/vmlinux ]] ||
    fail "capture gate requires readable kernel BTF at /sys/kernel/btf/vmlinux"
  if [[ -r /sys/kernel/security/lockdown ]]; then
    if ! grep -q '\[none\]' /sys/kernel/security/lockdown; then
      fail "capture gate requires kernel lockdown [none]"
    fi
  fi
  [[ -r /sys/fs/cgroup/cgroup.controllers ]] || fail "capture gate requires cgroup v2"
  if [[ -z "$docker_mode" || -z "$docker_host" ]]; then
    fail "PM_TEST_CAPTURE live gate requires PM_TEST_DOCKER_MODE and PM_TEST_DOCKER_HOST for container-scope evidence"
  fi
  live_modes+=("capture")
fi

# --- Host live oracle preflight ---
if (( host_on )); then
  fixture_only=0
  command -v ps >/dev/null 2>&1 || fail "ps oracle required for PM_TEST_HOST=1"
  command -v ss >/dev/null 2>&1 || fail "ss oracle required for PM_TEST_HOST=1"
  live_modes+=("host")
fi

# --- Stress live gate preflight ---
if (( stress_on )); then
  fixture_only=0
  command -v cc >/dev/null 2>&1 || fail "C compiler (cc) required for PM_TEST_STRESS=1"
  live_modes+=("stress")
fi

run_go_tests() {
  local verbose="$1"
  shift
  if [[ -n "$json_out" ]]; then
    mkdir -p "$(dirname "$json_out")"
    "$go_bin" test -count=1 -json "$@" | tee "$json_out"
  elif [[ "$verbose" == 1 ]]; then
    "$go_bin" test -count=1 -v "$@"
  else
    "$go_bin" test -count=1 "$@"
  fi
}

if (( fixture_only )); then
  note "mode=fixture (no live opt-ins requested)"
  run_go_tests 0 ./...
  note "fixture acceptance PASS (no required skips; live Docker/helper/capture/stress/action gates not requested)"
  exit 0
fi

note "mode=live requested=${live_modes[*]}"
run_go_tests 1 ./tests/acceptance
note "live acceptance PASS for requested gates: ${live_modes[*]}"
note "unrequested live gates are reported as optional skips, not passes"
