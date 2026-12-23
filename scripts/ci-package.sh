#!/usr/bin/env bash
# shellcheck disable=SC2317 # cleanup/report functions are called from EXIT/INT/TERM traps
# CI packaging helper: run offline vendored build check, build the .deb pair,
# lint it, run install/PTY/purge smoke and per-user installer tests, and always
# clean up installed packages/sudoers. Writes CI metadata for release-report.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

fail() {
  echo "ci-package: FAIL: $*" >&2
  exit 1
}

note() {
  echo "ci-package: $*"
}

metadata_out=""
env_id=""
version_override=""
arch_override=""
sudoers_path="${PM_CI_SUDOERS_PATH:-/etc/sudoers.d/process-manager}"
apt_get="${PM_CI_APT_GET:-apt-get}"
dpkg_query="${PM_CI_DPKG_QUERY:-dpkg-query}"
lintian_bin="${PM_CI_LINTIAN:-lintian}"
fake_root="${PM_CI_FAKE_ROOT:-0}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --metadata-out)
      [[ $# -ge 2 ]] || fail "--metadata-out requires a path"
      metadata_out="$2"
      shift 2
      ;;
    --env-id)
      [[ $# -ge 2 ]] || fail "--env-id requires an id"
      env_id="$2"
      shift 2
      ;;
    --version)
      [[ $# -ge 2 ]] || fail "--version requires a value"
      version_override="$2"
      shift 2
      ;;
    --arch)
      [[ $# -ge 2 ]] || fail "--arch requires a value"
      arch_override="$2"
      shift 2
      ;;
    --help)
      cat <<'USAGE'
usage: scripts/ci-package.sh [--metadata-out FILE] [--env-id ID] [--version VER] [--arch ARCH]
Runs offline vendored build check, .deb build/lint, Debian package smoke
(install/PTY/purge), and per-user installer tests. Cleans packages and sudoers
afterwards even on failure or signals. Exit status is nonzero if any required
check fails or cleanup leaves package/sudoers state behind.
USAGE
      exit 0
      ;;
    *)
      fail "unknown argument: $1"
      ;;
  esac
done

declare -A step_status=(
  [offline-build]="skipped"
  [build-deb]="skipped"
  [lintian]="skipped"
  [deb-smoke]="skipped"
  [user-install]="skipped"
  [cleanup]="skipped"
)
declare -A step_detail=()

run_privileged() {
  if [[ "$fake_root" == "1" ]] || [[ "$(id -u)" -eq 0 ]]; then
    "$@"
  elif [[ ${#SUDO[@]} -gt 0 ]]; then
    "${SUDO[@]}" "$@"
  else
    fail "root or sudo is required for: $*"
  fi
}

SUDO=()
if [[ "$fake_root" != "1" ]] && [[ "$(id -u)" -ne 0 ]]; then
  command -v sudo >/dev/null 2>&1 || fail "root or sudo is required"
  if ! sudo -n true 2>/dev/null; then
    fail "root or passwordless sudo is required"
  fi
  SUDO=(sudo -n)
fi

if [[ -n "$metadata_out" ]]; then
  command -v python3 >/dev/null 2>&1 || fail "python3 is required for --metadata-out"
fi
if [[ -z "$env_id" ]]; then
  if [[ -r /etc/os-release ]] && grep -Fq 'ID=debian' /etc/os-release &&
    grep -Eq 'VERSION_ID="?13(\.[0-9]+)?"?' /etc/os-release; then
    env_id="debian13-package"
  else
    env_id="package-ci"
  fi
fi

if [[ -z "$version_override" ]]; then
  command -v dpkg-parsechangelog >/dev/null 2>&1 ||
    fail "dpkg-parsechangelog is required (or pass --version)"
  version_override="$(dpkg-parsechangelog -S Version)"
fi
version="$version_override"
if [[ -z "$arch_override" ]]; then
  command -v dpkg >/dev/null 2>&1 || fail "dpkg is required (or pass --arch)"
  arch_override="$(dpkg --print-architecture)"
fi
arch="$arch_override"
[[ -n "$version" && -n "$arch" ]] || fail "could not determine package version/architecture"

main_deb="dist/process-manager_${version}_${arch}.deb"
helper_deb="dist/process-manager-helper_${version}_${arch}.deb"
export CI_PACKAGE_VERSION="$version"
export CI_PACKAGE_ARCH="$arch"

package_installed() {
  local pkg="$1" status=""
  if ! command -v "$dpkg_query" >/dev/null 2>&1 && [[ ! -x "$dpkg_query" ]]; then
    return 1
  fi
  status="$("$dpkg_query" -W -f "\${Status}" "$pkg" 2>/dev/null || true)"
  [[ "$status" == "install ok installed" ]]
}

cleanup_and_report() {
  local rc=$?
  trap - EXIT INT TERM
  set +e
  run_privileged "$apt_get" purge -y process-manager-helper >/dev/null 2>&1
  run_privileged "$apt_get" purge -y process-manager >/dev/null 2>&1
  if [[ -n "$sudoers_path" ]]; then
    run_privileged rm -f -- "$sudoers_path" >/dev/null 2>&1
  fi
  local cleanup_ok=1
  if [[ -n "$sudoers_path" && -e "$sudoers_path" ]]; then
    cleanup_ok=0
    step_detail[cleanup]="sudoers file remains: $sudoers_path"
  fi
  if package_installed process-manager-helper || package_installed process-manager; then
    cleanup_ok=0
    step_detail[cleanup]="${step_detail[cleanup]:-package still installed after purge}"
  fi
  if [[ "$cleanup_ok" -eq 1 ]]; then
    step_status[cleanup]="passed"
    step_detail[cleanup]="packages purged and sudoers removed"
  else
    step_status[cleanup]="failed"
    if [[ "$rc" -eq 0 ]]; then
      rc=1
    fi
  fi
  if [[ "$rc" -ne 0 && "${step_status[cleanup]}" == "passed" ]]; then
    note "cleanup completed after failure; preserving exit code $rc"
  fi

  if [[ -n "$metadata_out" ]]; then
    mkdir -p "$(dirname "$metadata_out")" || true
    local names="offline-build build-deb lintian deb-smoke user-install cleanup"
    local overall="passed"
    local name
    for name in $names; do
      [[ "${step_status[$name]}" == "passed" ]] || overall="failed"
    done
    if [[ "$rc" -ne 0 ]]; then
      overall="failed"
    fi
    if command -v python3 >/dev/null 2>&1; then
      CI_META_OUT="$metadata_out" \
      CI_ENV_ID="$env_id" \
      CI_OVERALL="$overall" \
      CI_RC="$rc" \
      CI_STEP_NAMES="$names" \
      CI_STEP_STATUS_OFFLINE="${step_status[offline-build]}" \
      CI_STEP_DETAIL_OFFLINE="${step_detail[offline-build]:-}" \
      CI_STEP_STATUS_BUILD="${step_status[build-deb]}" \
      CI_STEP_DETAIL_BUILD="${step_detail[build-deb]:-}" \
      CI_STEP_STATUS_LINTIAN="${step_status[lintian]}" \
      CI_STEP_DETAIL_LINTIAN="${step_detail[lintian]:-}" \
      CI_STEP_STATUS_SMOKE="${step_status[deb-smoke]}" \
      CI_STEP_DETAIL_SMOKE="${step_detail[deb-smoke]:-}" \
      CI_STEP_STATUS_USER="${step_status[user-install]}" \
      CI_STEP_DETAIL_USER="${step_detail[user-install]:-}" \
      CI_STEP_STATUS_CLEANUP="${step_status[cleanup]}" \
      CI_STEP_DETAIL_CLEANUP="${step_detail[cleanup]:-}" \
      CI_VERSION="$version" \
      CI_ARCH="$arch" \
        python3 - <<'PY'
import datetime
import json
import os

names = os.environ.get("CI_STEP_NAMES", "").split()
prefix = {
    "offline-build": "OFFLINE",
    "build-deb": "BUILD",
    "lintian": "LINTIAN",
    "deb-smoke": "SMOKE",
    "user-install": "USER",
    "cleanup": "CLEANUP",
}
steps = []
for name in names:
    key = prefix[name]
    steps.append({
        "name": name,
        "status": os.environ.get(f"CI_STEP_STATUS_{key}", "skipped"),
        "mode": "package",
        "required": True,
        "detail": os.environ.get(f"CI_STEP_DETAIL_{key}", ""),
        "source": "ci-package",
    })
data = {
    "schema_version": 1,
    "generated_at": datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z"),
    "job": "ci-package",
    "environment": {
        "job": "ci-package",
        "runner": os.environ.get("RUNNER_NAME", os.environ.get("PM_CI_RUNNER", "local")),
        "package_version": os.environ.get("CI_VERSION", ""),
        "package_arch": os.environ.get("CI_ARCH", ""),
    },
    "commands": steps,
    "environments": [{
        "id": os.environ["CI_ENV_ID"],
        "status": os.environ.get("CI_OVERALL", "failed"),
        "detail": f"offline build/lint/install/PTY/purge + per-user installer (exit {os.environ.get('CI_RC', 'unknown')})",
    }],
    "mode_assertions": [],
}
with open(os.environ["CI_META_OUT"], "w", encoding="utf-8") as fh:
    json.dump(data, fh, indent=2, sort_keys=True)
    fh.write("\n")
PY
    else
      echo "ci-package: warning: python3 unavailable; metadata not written" >&2
    fi
  fi
  exit "$rc"
}

trap cleanup_and_report EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

run_step() {
  local name="$1"
  shift
  local detail="$*"
  note "running $name: $detail"
  local rc=0
  "$@" || rc=$?
  if [[ "$rc" -eq 0 ]]; then
    step_status[$name]="passed"
    step_detail[$name]="$detail"
    return 0
  fi
  step_status[$name]="failed"
  step_detail[$name]="$detail (exit $rc)"
  return "$rc"
}

build_deb_step() {
  bash scripts/build-deb.sh || return $?
  if [[ ! -f "$main_deb" || ! -f "$helper_deb" ]]; then
    echo "ci-package: expected package artifacts missing: $main_deb $helper_deb" >&2
    return 1
  fi
  return 0
}

run_step offline-build bash scripts/check-offline-build.sh
run_step build-deb build_deb_step
run_step lintian "$lintian_bin" "$main_deb" "$helper_deb"
run_step deb-smoke bash scripts/tests/deb-smoke.sh "$main_deb" "$helper_deb"
run_step user-install bash scripts/tests/user-install_test.sh

note "all packaging checks passed; cleaning up"
exit 0
