#!/usr/bin/env bash
# shellcheck disable=SC2317 # cleanup/metadata functions are called from EXIT/INT/TERM traps
# Live Docker CI orchestrator: assert the requested Docker engine mode before
# testing, run the explicit acceptance gate with a unique run ID/container log,
# and clean up only containers created by this run (tracked IDs + exact run-ID
# label verification). Traps EXIT/INT/TERM, fails if leftovers remain, and
# writes metadata for scripts/release-report.sh.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

fail() {
  echo "ci-live-docker: FAIL: $*" >&2
  exit 1
}

note() {
  echo "ci-live-docker: $*"
}

mode=""
socket=""
run_id=""
image="${PM_TEST_DOCKER_IMAGE:-python:3.12-slim}"
out_dir="artifacts/live-docker"
metadata_out=""
json_out=""
env_id=""
capture=0
helper=0
docker_bin="${PM_CI_DOCKER_BIN:-docker}"
acceptance_sh="${PM_CI_ACCEPTANCE_SH:-$repo_root/scripts/acceptance.sh}"
acceptance_label="com.mmgghh.process-manager.acceptance"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --mode)
      [[ $# -ge 2 ]] || fail "--mode requires standard or rootless"
      mode="$2"
      shift 2
      ;;
    --socket)
      [[ $# -ge 2 ]] || fail "--socket requires a Unix socket path"
      socket="$2"
      shift 2
      ;;
    --run-id)
      [[ $# -ge 2 ]] || fail "--run-id requires a value"
      run_id="$2"
      shift 2
      ;;
    --image)
      [[ $# -ge 2 ]] || fail "--image requires a value"
      image="$2"
      shift 2
      ;;
    --out-dir)
      [[ $# -ge 2 ]] || fail "--out-dir requires a directory"
      out_dir="$2"
      shift 2
      ;;
    --metadata-out)
      [[ $# -ge 2 ]] || fail "--metadata-out requires a file"
      metadata_out="$2"
      shift 2
      ;;
    --json-out)
      [[ $# -ge 2 ]] || fail "--json-out requires a file"
      json_out="$2"
      shift 2
      ;;
    --env-id)
      [[ $# -ge 2 ]] || fail "--env-id requires an id"
      env_id="$2"
      shift 2
      ;;
    --capture)
      capture=1
      shift
      ;;
    --helper)
      helper=1
      shift
      ;;
    --help)
      cat <<'USAGE'
usage: scripts/ci-live-docker.sh --mode standard|rootless [--socket PATH]
       [--image IMAGE] [--run-id ID] [--out-dir DIR] [--metadata-out FILE]
       [--json-out FILE] [--env-id ID] [--capture] [--helper]
Asserts the independent Docker CLI mode against SecurityOptions before running
scripts/acceptance.sh, labels every workload with a unique run ID, tracks
created container IDs, traps EXIT/INT/TERM, removes only exact tracked/labelled
IDs, fails if leftovers remain, and writes release-report metadata.
USAGE
      exit 0
      ;;
    *)
      fail "unknown argument: $1"
      ;;
  esac
done

case "$mode" in
  standard|rootless) ;;
  "") fail "--mode standard or --mode rootless is required" ;;
  *) fail "--mode must be standard or rootless (got '$mode')" ;;
esac

if [[ -z "$socket" ]]; then
  if [[ -n "${PM_TEST_DOCKER_HOST:-}" ]]; then
    socket="${PM_TEST_DOCKER_HOST#unix://}"
  elif [[ -n "${DOCKER_HOST:-}" ]]; then
    case "$DOCKER_HOST" in
      unix://*) socket="${DOCKER_HOST#unix://}" ;;
      *) fail "only Unix Docker sockets are supported (DOCKER_HOST='$DOCKER_HOST')" ;;
    esac
  elif [[ "$mode" == "rootless" ]]; then
    socket="/run/user/$(id -u)/docker.sock"
  else
    socket="/var/run/docker.sock"
  fi
fi
socket="${socket#unix://}"
[[ "$socket" == /* ]] || fail "Docker socket must be an absolute path (got '$socket')"
if [[ "$socket" == *$'\n'* || "$socket" == *$'\r'* ]]; then
  fail "Docker socket path contains a control newline"
fi
[[ -S "$socket" ]] || fail "Docker Unix socket not found at $socket"

if [[ -z "$run_id" ]]; then
  run_id="${PM_CI_RUN_ID:-}"
fi
if [[ -z "$run_id" ]]; then
  run_id="ci-$(date -u +%Y%m%d%H%M%S)-$$-$RANDOM"
fi
if [[ ! "$run_id" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ ]]; then
  fail "run ID '$run_id' must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}"
fi

if [[ -z "$env_id" ]]; then
  if [[ "$mode" == "rootless" ]]; then
    env_id="debian13-rootless-docker"
  else
    env_id="ubuntu-standard-docker"
  fi
fi
abs_path() {
  case "$1" in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s/%s\n' "$PWD" "$1" ;;
  esac
}

out_dir="$(abs_path "$out_dir")"
metadata_out="${metadata_out:-$out_dir/metadata.json}"
metadata_out="$(abs_path "$metadata_out")"
json_out="${json_out:-$out_dir/acceptance.json}"
json_out="$(abs_path "$json_out")"
if [[ -n "${PM_CI_CONTAINER_LOG:-}" ]]; then
  tracking_file="$(abs_path "$PM_CI_CONTAINER_LOG")"
else
  tracking_file="$out_dir/containers-${run_id}.tsv"
fi
mkdir -p "$out_dir" "$(dirname "$metadata_out")" "$(dirname "$json_out")" "$(dirname "$tracking_file")"

command -v "$docker_bin" >/dev/null 2>&1 || fail "Docker CLI '$docker_bin' not found"
[[ -f "$acceptance_sh" ]] || fail "acceptance script not found: $acceptance_sh"
command -v python3 >/dev/null 2>&1 || fail "python3 is required for CI metadata"

run_docker() {
  DOCKER_HOST="unix://$socket" "$docker_bin" "$@"
}

mode_assertion_status="skipped"
mode_assertion_detail="not evaluated"
image_status="skipped"
image_detail="not evaluated"
acceptance_status="skipped"
acceptance_detail="not run"
acceptance_rc=""
cleanup_status="skipped"
cleanup_detail="not run"
resources_possible=0
acceptance_pid=""
acceptance_started=0

write_metadata() {
  local overall="$1"
  CI_META_OUT="$metadata_out" \
  CI_MODE="$mode" \
  CI_SOCKET="$socket" \
  CI_RUN_ID="$run_id" \
  CI_IMAGE="$image" \
  CI_ENV_ID="$env_id" \
  CI_OVERALL="$overall" \
  CI_MODE_STATUS="$mode_assertion_status" \
  CI_MODE_DETAIL="$mode_assertion_detail" \
  CI_IMAGE_STATUS="$image_status" \
  CI_IMAGE_DETAIL="$image_detail" \
  CI_ACCEPT_STATUS="$acceptance_status" \
  CI_ACCEPT_DETAIL="$acceptance_detail" \
  CI_ACCEPT_RC="$acceptance_rc" \
  CI_CLEANUP_STATUS="$cleanup_status" \
  CI_CLEANUP_DETAIL="$cleanup_detail" \
  CI_CAPTURE="$capture" \
  CI_HELPER="$helper" \
  CI_JSON_OUT="$json_out" \
  CI_TRACKING_FILE="$tracking_file" \
  CI_RUNNER="${RUNNER_NAME:-${PM_CI_RUNNER:-local}}" \
  CI_JOB="${GITHUB_JOB:-live-docker}" \
    python3 - <<'PY'
import datetime
import json
import os
import platform

mode = os.environ["CI_MODE"]
socket = os.environ["CI_SOCKET"]
run_id = os.environ["CI_RUN_ID"]
env_id = os.environ["CI_ENV_ID"]
overall = os.environ["CI_OVERALL"]

def kv(key):
    return os.environ.get(key, "")

commands = [
    {
        "name": "mode-assertion",
        "status": kv("CI_MODE_STATUS"),
        "mode": "live_docker",
        "required": True,
        "detail": kv("CI_MODE_DETAIL"),
        "source": "ci-live-docker",
    },
    {
        "name": "docker-image",
        "status": kv("CI_IMAGE_STATUS"),
        "mode": "live_docker",
        "required": True,
        "detail": kv("CI_IMAGE_DETAIL"),
        "source": "ci-live-docker",
    },
    {
        "name": "acceptance",
        "status": kv("CI_ACCEPT_STATUS"),
        "mode": "live_docker",
        "required": True,
        "detail": kv("CI_ACCEPT_DETAIL"),
        "source": "ci-live-docker",
    },
    {
        "name": "container-cleanup",
        "status": kv("CI_CLEANUP_STATUS"),
        "mode": "live_docker",
        "required": True,
        "detail": kv("CI_CLEANUP_DETAIL"),
        "source": "ci-live-docker",
    },
]
environments = [{
    "id": env_id,
    "status": overall,
    "detail": (
        f"mode={mode} asserted={kv('CI_MODE_STATUS')}; image={kv('CI_IMAGE')}; "
        f"acceptance={kv('CI_ACCEPT_STATUS')}; cleanup={kv('CI_CLEANUP_STATUS')}; "
        f"run_id={run_id}"
    ),
}]
if kv("CI_HELPER") == "1":
    environments.append({
        "id": "debian13-helper-live",
        "status": overall,
        "detail": f"PM_TEST_HELPER=1 in live acceptance; run_id={run_id}",
    })
if kv("CI_CAPTURE") == "1":
    environments.append({
        "id": "debian13-live-capture",
        "status": overall,
        "detail": f"PM_TEST_CAPTURE=1 in live acceptance; run_id={run_id}",
    })

data = {
    "schema_version": 1,
    "generated_at": datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z"),
    "job": kv("CI_JOB") or "live-docker",
    "run_id": run_id,
    "docker_mode": mode,
    "docker_host": "unix://" + socket,
    "environment": {
        "job": kv("CI_JOB") or "live-docker",
        "runner": kv("CI_RUNNER") or "local",
        "docker_mode": mode,
        "docker_socket": socket,
        "docker_host": "unix://" + socket,
        "go_test_json": kv("CI_JSON_OUT"),
        "container_log": kv("CI_TRACKING_FILE"),
        "kernel": f"{platform.system()} {platform.release()} {platform.machine()}",
    },
    "mode_assertions": [{
        "name": f"{mode}-docker",
        "status": kv("CI_MODE_STATUS"),
        "detail": kv("CI_MODE_DETAIL"),
        "source": "ci-live-docker",
    }],
    "commands": commands,
    "environments": environments,
}
with open(os.environ["CI_META_OUT"], "w", encoding="utf-8") as fh:
    json.dump(data, fh, indent=2, sort_keys=True)
    fh.write("\n")
PY
}

cleanup_resources() {
  local cleanup_ok=1
  local detail=""
  local id label llabel lid final_ids
  local -a reported=()

  if (( acceptance_started )) && [[ -n "$acceptance_pid" ]] && kill -0 "$acceptance_pid" 2>/dev/null; then
    if ! kill -TERM -- "-$acceptance_pid" 2>/dev/null; then
      kill -TERM "$acceptance_pid" 2>/dev/null || true
    fi
    local attempt=0
    while [[ "$attempt" -lt 50 ]]; do
      kill -0 "$acceptance_pid" 2>/dev/null || break
      sleep 0.1
      attempt=$((attempt + 1))
    done
    if kill -0 "$acceptance_pid" 2>/dev/null; then
      if ! kill -KILL -- "-$acceptance_pid" 2>/dev/null; then
        kill -KILL "$acceptance_pid" 2>/dev/null || true
      fi
    fi
    wait "$acceptance_pid" 2>/dev/null || true
    if [[ "$acceptance_status" == "running" || "$acceptance_status" == "skipped" ]]; then
      acceptance_status="failed"
      acceptance_detail="acceptance interrupted by signal; child terminated"
    fi
  fi

  if [[ -f "$tracking_file" ]]; then
    while IFS=$'\t' read -r field1 id field2 rid _; do
      [[ "$field1" == "id" && -n "$id" ]] || continue
      if [[ "$field2" != "run_id" ]]; then
        cleanup_ok=0
        detail+="malformed tracked container record; "
        continue
      fi
      if [[ ! "$id" =~ ^[0-9a-f]{64}$ ]]; then
        cleanup_ok=0
        detail+="invalid tracked container id; "
        continue
      fi
      if [[ "$rid" != "$run_id" ]]; then
        cleanup_ok=0
        detail+="tracked container id run ID mismatch; "
        continue
      fi
      label="$(run_docker inspect -f '{{index .Config.Labels "com.mmgghh.process-manager.acceptance"}}' "$id" 2>/dev/null || true)"
      if [[ -z "$label" ]]; then
        if run_docker inspect "$id" >/dev/null 2>&1; then
          cleanup_ok=0
          detail+="refusing to remove $id with missing label; "
        fi
        continue
      fi
      if [[ "$label" != "$run_id" ]]; then
        cleanup_ok=0
        detail+="refusing to remove unowned container $id; "
        continue
      fi
      if ! run_docker rm -f "$id" >/dev/null 2>&1; then
        if run_docker inspect "$id" >/dev/null 2>&1; then
          cleanup_ok=0
          detail+="failed to remove tracked container $id; "
        fi
      fi
    done < "$tracking_file"
  fi

  if ! final_ids="$(run_docker ps -aq --no-trunc --filter "label=$acceptance_label=$run_id" 2>/dev/null)"; then
    cleanup_ok=0
    detail+="leftover container query failed; "
    final_ids=""
  elif [[ -n "$final_ids" ]]; then
    while IFS= read -r lid; do
      [[ -n "$lid" ]] || continue
      if [[ ! "$lid" =~ ^[0-9a-f]{64}$ ]]; then
        cleanup_ok=0
        detail+="invalid leftover container id; "
        continue
      fi
      llabel="$(run_docker inspect -f '{{index .Config.Labels "com.mmgghh.process-manager.acceptance"}}' "$lid" 2>/dev/null || true)"
      if [[ "$llabel" != "$run_id" ]]; then
        cleanup_ok=0
        detail+="refusing to remove unowned leftover $lid; "
        continue
      fi
      reported+=("$lid")
      if ! run_docker rm -f "$lid" >/dev/null 2>&1; then
        if run_docker inspect "$lid" >/dev/null 2>&1; then
          cleanup_ok=0
          detail+="failed to remove leftover container $lid; "
        fi
      fi
    done <<< "$final_ids"
  fi

  if ! final_ids="$(run_docker ps -aq --no-trunc --filter "label=$acceptance_label=$run_id" 2>/dev/null)"; then
    cleanup_ok=0
    detail+="final leftover container query failed; "
    final_ids=""
  elif [[ -n "$final_ids" ]]; then
    cleanup_ok=0
    detail+="leftover containers remain: $(printf '%s' "$final_ids" | tr '\n' ' '); "
  fi

  if [[ "$cleanup_ok" -eq 1 ]]; then
    cleanup_status="passed"
    if [[ ${#reported[@]} -gt 0 ]]; then
      cleanup_detail="removed ${#reported[@]} leftover container(s) by exact ID"
    else
      cleanup_detail="no tracked containers remain"
    fi
  else
    cleanup_status="failed"
    cleanup_detail="${detail% }"
  fi
}

cleanup_and_report() {
  local rc=$?
  trap - EXIT INT TERM
  set +e
  if (( resources_possible )); then
    cleanup_resources
  else
    cleanup_status="passed"
    cleanup_detail="no resources created"
  fi
  if [[ "$cleanup_status" != "passed" && "$rc" -eq 0 ]]; then
    rc=1
  fi
  local overall="passed"
  if [[ "$rc" -ne 0 || "$mode_assertion_status" != "passed" ||
    "$image_status" != "passed" || "$acceptance_status" != "passed" ||
    "$cleanup_status" != "passed" ]]; then
    overall="failed"
  fi
  write_metadata "$overall"
  exit "$rc"
}

trap cleanup_and_report EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# --- Mode assertion before any test resource or mutation ---
if [[ "$mode" == "standard" && "$socket" == /run/user/*/docker.sock ]]; then
  mode_assertion_status="failed"
  mode_assertion_detail="standard mode requested but socket path is a rootless /run/user socket: $socket"
elif [[ "$mode" == "rootless" && "$socket" == "/var/run/docker.sock" ]]; then
  mode_assertion_status="failed"
  mode_assertion_detail="rootless mode requested but socket is /var/run/docker.sock"
else
  if security_options="$(run_docker info --format '{{json .SecurityOptions}}' 2>&1)"; then
    lower="$(printf '%s' "$security_options" | tr '[:upper:]' '[:lower:]')"
    if [[ "$mode" == "rootless" ]]; then
      if [[ "$lower" == *rootless* ]]; then
        mode_assertion_status="passed"
        mode_assertion_detail="docker info SecurityOptions indicates rootless"
      else
        mode_assertion_status="failed"
        mode_assertion_detail="rootless mode requested but docker info SecurityOptions lacks rootless"
      fi
    else
      if [[ "$lower" == *rootless* ]]; then
        mode_assertion_status="failed"
        mode_assertion_detail="standard mode requested but docker info SecurityOptions indicates rootless"
      else
        mode_assertion_status="passed"
        mode_assertion_detail="docker info SecurityOptions indicates standard"
      fi
    fi
  else
    mode_assertion_status="failed"
    mode_assertion_detail="docker info mode assertion failed: $(printf '%s' "$security_options" | tr '\n' ' ' | cut -c1-200)"
  fi
fi

if [[ "$mode_assertion_status" != "passed" ]]; then
  fail "mode assertion failed: $mode_assertion_detail"
fi
note "mode assertion passed: ${mode} (${mode_assertion_detail})"

# --- Image must be locally available (no implicit pull by acceptance tests) ---
if run_docker image inspect "$image" >/dev/null 2>&1; then
  image_status="passed"
  image_detail="local image present: $image"
else
  image_status="failed"
  image_detail="local image not available: $image (pre-pull in CI workflow)"
  fail "$image_detail"
fi

if existing="$(run_docker ps -aq --filter "label=$acceptance_label=$run_id" 2>/dev/null)"; then
  if [[ -n "$existing" ]]; then
    fail "pre-existing containers already use run ID label $acceptance_label=$run_id; refusing to touch them"
  fi
else
  fail "failed to check for pre-existing containers with run ID $run_id"
fi

: > "$tracking_file"
resources_possible=1
acceptance_started=1
acceptance_status="running"
note "running live acceptance: mode=$mode socket=$socket image=$image run_id=$run_id capture=$capture helper=$helper"
(
  export PM_TEST_DOCKER_MODE="$mode"
  export PM_TEST_DOCKER_HOST="unix://$socket"
  export PM_TEST_RUN_ID="$run_id"
  export PM_TEST_CONTAINER_LOG="$tracking_file"
  export PM_TEST_DOCKER_IMAGE="$image"
  export PM_ACCEPTANCE_JSON_OUT="$json_out"
  unset PM_TEST_CAPTURE PM_TEST_HELPER PM_TEST_STRESS PM_TEST_HOST || true
  if (( capture )); then
    export PM_TEST_CAPTURE=1
  fi
  if (( helper )); then
    export PM_TEST_HELPER=1
  fi
  if command -v setsid >/dev/null 2>&1; then
    exec setsid "$acceptance_sh"
  else
    exec "$acceptance_sh"
  fi
) &
acceptance_pid=$!
set +e
wait "$acceptance_pid"
acceptance_rc=$?
set -e
if [[ "$acceptance_rc" -eq 0 ]]; then
  acceptance_status="passed"
  acceptance_detail="scripts/acceptance.sh exit 0"
else
  acceptance_status="failed"
  acceptance_detail="scripts/acceptance.sh exit $acceptance_rc"
fi
acceptance_pid=""
if [[ "$acceptance_status" != "passed" ]]; then
  exit "$acceptance_rc"
fi
note "live acceptance passed; verifying cleanup"
exit 0
