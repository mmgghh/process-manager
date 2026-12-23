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

docker_mode="${PM_TEST_DOCKER_MODE:-}"
docker_host="${PM_TEST_DOCKER_HOST:-}"
helper_on=0
capture_on=0
stress_on=0
host_on=0
is_on PM_TEST_HELPER && helper_on=1
is_on PM_TEST_CAPTURE && capture_on=1
is_on PM_TEST_STRESS && stress_on=1
is_on PM_TEST_HOST && host_on=1

live_modes=()
fixture_only=1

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

if (( fixture_only )); then
  note "mode=fixture (no live opt-ins requested)"
  "$go_bin" test -count=1 ./...
  note "fixture acceptance PASS (no required skips; live Docker/helper/capture/stress gates not requested)"
  exit 0
fi

note "mode=live requested=${live_modes[*]}"
"$go_bin" test -count=1 -v ./tests/acceptance
note "live acceptance PASS for requested gates: ${live_modes[*]}"
note "unrequested live gates are reported as optional skips, not passes"
