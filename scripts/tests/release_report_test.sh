#!/usr/bin/env bash
# Shell tests for release-report.sh, ci-package.sh, and ci-live-docker.sh.
# Uses synthetic go test -json streams and stubbed commands/fixtures only; no
# root, Docker daemon, or host package changes are performed.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$repo_root"

fail() {
  echo "release_report_test: FAIL: $*" >&2
  exit 1
}

pass() {
  echo "release_report_test: PASS: $*"
}

tmp_dir="$(mktemp -d)"
cleanup() {
  rm -rf -- "$tmp_dir"
}
trap cleanup EXIT

assert_contains() {
  local file="$1" needle="$2"
  if ! grep -Fq -- "$needle" "$file"; then
    fail "$file missing expected text: $needle"
  fi
}

assert_not_contains() {
  local file="$1" needle="$2"
  if grep -Fq -- "$needle" "$file"; then
    fail "$file unexpectedly contains: $needle"
  fi
}

assert_json() {
  local file="$1" expr="$2"
  python3 - "$file" "$expr" <<'PY'
import json
import sys

with open(sys.argv[1], "r", encoding="utf-8") as fh:
    data = json.load(fh)
expr = sys.argv[2]
if not eval(expr, {"data": data}):  # noqa: S307 - controlled test expression
    raise SystemExit(f"JSON assertion failed: {expr}\n{json.dumps(data, indent=2)[:4000]}")
PY
}

expect_success() {
  local desc="$1"
  shift
  if ! "$@"; then
    fail "expected success: $desc"
  fi
}

expect_failure() {
  local desc="$1"
  shift
  set +e
  "$@"
  local rc=$?
  set -e
  if [[ "$rc" -eq 0 ]]; then
    fail "expected failure: $desc"
  fi
}

# ---------------------------------------------------------------------------
# 1. Passing stream with optional live skip and environment/mode metadata
# ---------------------------------------------------------------------------
pass_stream="$tmp_dir/pass.json"
cat >"$pass_stream" <<'EOF'
{"Time":"2026-12-23T00:00:00Z","Action":"run","Package":"example/pkg","Test":"TestFixturePass"}
{"Time":"2026-12-23T00:00:00Z","Action":"pass","Package":"example/pkg","Test":"TestFixturePass","Elapsed":0.01}
{"Time":"2026-12-23T00:00:00Z","Action":"run","Package":"tests/acceptance","Test":"TestDockerLiveModeAssertionsWorkloadAndCleanup"}
{"Time":"2026-12-23T00:00:00Z","Action":"skip","Package":"tests/acceptance","Test":"TestDockerLiveModeAssertionsWorkloadAndCleanup"}
EOF

report_pass="$tmp_dir/report-pass"
expect_success "passing report" bash scripts/release-report.sh \
  --out-dir "$report_pass" \
  --stream "unit=$pass_stream" \
  --environment "kernel=test-kernel" \
  --environment "docker_mode=unavailable" \
  --environment "bpftrace=bpftrace v0.23.2-test" \
  --command "unit-tests=passed:fixture" \
  --mode-assertion "standard-docker=passed" \
  --env-combo "ubuntu-standard-docker=passed:fake ubuntu standard" \
  --require-test TestFixturePass \
  --require-command unit-tests \
  --require-mode standard-docker \
  --require-env-combo ubuntu-standard-docker
[[ -f "$report_pass/release-report.md" && -f "$report_pass/release-report.json" ]] ||
  fail "release report files not created"
pass_md="$report_pass/release-report.md"
pass_json="$report_pass/release-report.json"
assert_json "$pass_json" 'data["overall_status"] == "passed"'
assert_json "$pass_json" 'data["counts"]["passed"] == 1 and data["counts"]["skipped"] == 1'
assert_json "$pass_json" 'data["counts"]["fixture_passed"] >= 1 and data["counts"]["live_skipped"] == 1'
assert_json "$pass_json" 'data["counts"]["optional_skipped"] == 1 and data["counts"]["required_skipped"] == 0'
assert_json "$pass_json" 'any(r["test"] == "TestFixturePass" and r["status"] == "passed" and r["required"] for r in data["results"])'
assert_json "$pass_json" 'any(r["test"] == "TestDockerLiveModeAssertionsWorkloadAndCleanup" and r["optional"] and r["mode"] == "live_docker" for r in data["results"])'
assert_json "$pass_json" 'any(c["id"] == "ubuntu-standard-docker" and c["status"] == "passed" for c in data["environments"])'
assert_json "$pass_json" 'any(c["id"] == "debian13-standard-docker" and c["status"] == "unverified" for c in data["environments"])'
assert_json "$pass_json" 'any(m["name"] == "standard-docker" and m["status"] == "passed" for m in data["mode_assertions"])'
assert_json "$pass_json" 'data["environment"]["kernel"] == "test-kernel" and data["environment"]["bpftrace"] == "bpftrace v0.23.2-test"'
assert_json "$pass_json" 'data["environment"]["go_minimum"] == "go1.26.0"'
assert_json "$pass_json" 'any(c["name"] == "unit-tests" and c["status"] == "passed" and c["mode"] == "fixture" for c in data["commands"])'
assert_json "$pass_json" 'data["coverage"]["fixture"]["passed"] >= 1 and data["coverage"]["live"]["skipped"] == 1'
assert_json "$pass_json" 'data["coverage"]["elevated"]["skipped"] == 0'
assert_json "$pass_json" 'len(data["coverage"]["skipped"]) == 1'
assert_contains "$pass_md" "**Status:** PASS"
assert_contains "$pass_md" "## Fixture / live / elevated / package coverage"
assert_contains "$pass_md" "## Skipped evidence (no silent skips)"
assert_contains "$pass_md" "TestDockerLiveModeAssertionsWorkloadAndCleanup"
assert_contains "$pass_md" "debian13-standard-docker"
assert_contains "$pass_md" "unverified"
assert_contains "$pass_md" "test-kernel"
assert_contains "$pass_md" "bpftrace v0.23.2-test"
assert_contains "$pass_md" "standard-docker"
pass "passing stream, optional skip, counts, environment cells, and versions"

# ---------------------------------------------------------------------------
# 2. Failed test, required skip, missing test, optional skip discipline
# ---------------------------------------------------------------------------
fail_stream="$tmp_dir/fail.json"
cat >"$fail_stream" <<'EOF'
{"Action":"run","Package":"example/pkg","Test":"TestFixtureFail"}
{"Action":"output","Package":"example/pkg","Test":"TestFixtureFail","Output":"    fixture_test.go:1: boom\n"}
{"Action":"fail","Package":"example/pkg","Test":"TestFixtureFail","Elapsed":0.02}
EOF
expect_failure "failing required test" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-fail" \
  --stream "unit=$fail_stream" \
  --require-test TestFixtureFail
assert_json "$tmp_dir/report-fail/release-report.json" 'data["overall_status"] == "failed" and data["counts"]["failed"] == 1'
assert_json "$tmp_dir/report-fail/release-report.json" 'any("TestFixtureFail" in p for p in data["problems"])'
assert_contains "$tmp_dir/report-fail/release-report.md" "**Status:** FAIL"
assert_contains "$tmp_dir/report-fail/release-report.md" "TestFixtureFail"

skip_stream="$tmp_dir/skip-required.json"
cat >"$skip_stream" <<'EOF'
{"Action":"run","Package":"example/pkg","Test":"TestRequiredSkipped"}
{"Action":"output","Package":"example/pkg","Test":"TestRequiredSkipped","Output":"    req_test.go:1: gate not available\n"}
{"Action":"skip","Package":"example/pkg","Test":"TestRequiredSkipped"}
EOF
expect_failure "required skipped test" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-skip" \
  --stream "unit=$skip_stream" \
  --require-test TestRequiredSkipped
assert_json "$tmp_dir/report-skip/release-report.json" 'data["counts"]["required_skipped"] >= 1 and data["counts"]["skipped"] == 1'
assert_json "$tmp_dir/report-skip/release-report.json" 'any(p.startswith("required test skipped: TestRequiredSkipped") for p in data["problems"])'
assert_contains "$tmp_dir/report-skip/release-report.md" "required test skipped: TestRequiredSkipped"

missing_stream="$tmp_dir/other.json"
cat >"$missing_stream" <<'EOF'
{"Action":"run","Package":"example/pkg","Test":"TestOther"}
{"Action":"pass","Package":"example/pkg","Test":"TestOther"}
EOF
expect_failure "missing required test" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-missing" \
  --stream "unit=$missing_stream" \
  --require-test TestMissingRequired
assert_json "$tmp_dir/report-missing/release-report.json" 'data["counts"]["missing"] == 1 and "TestMissingRequired" in data["required"]["missing_tests"]'
assert_json "$tmp_dir/report-missing/release-report.json" 'any(r["test"] == "TestMissingRequired" and r["status"] == "missing" and r["required"] for r in data["results"])'
assert_contains "$tmp_dir/report-missing/release-report.md" "required test missing: TestMissingRequired"

optional_stream="$tmp_dir/optional.json"
cat >"$optional_stream" <<'EOF'
{"Action":"run","Package":"tests/acceptance","Test":"TestLiveHelperApprovalRefreshRejectionAndCleanup"}
{"Action":"skip","Package":"tests/acceptance","Test":"TestLiveHelperApprovalRefreshRejectionAndCleanup"}
EOF
expect_success "optional live skip allowed" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-optional" \
  --stream "acceptance=$optional_stream"
assert_json "$tmp_dir/report-optional/release-report.json" 'data["counts"]["optional_skipped"] == 1 and data["counts"]["elevated_skipped"] == 1'
assert_json "$tmp_dir/report-optional/release-report.json" 'len(data["coverage"]["skipped"]) == 1 and data["coverage"]["skipped"][0]["optional"]'
assert_contains "$tmp_dir/report-optional/release-report.md" "TestLiveHelperApprovalRefreshRejectionAndCleanup"

multi_pass_stream="$tmp_dir/multi-pass.json"
cat >"$multi_pass_stream" <<'EOF'
{"Action":"run","Package":"tests/acceptance","Test":"TestLiveCaptureScopesShortFlowsAndFilters"}
{"Action":"pass","Package":"tests/acceptance","Test":"TestLiveCaptureScopesShortFlowsAndFilters"}
EOF
multi_skip_stream="$tmp_dir/multi-skip.json"
cat >"$multi_skip_stream" <<'EOF'
{"Action":"run","Package":"tests/acceptance","Test":"TestLiveCaptureScopesShortFlowsAndFilters"}
{"Action":"output","Package":"tests/acceptance","Test":"TestLiveCaptureScopesShortFlowsAndFilters","Output":"unrequested gate in this stream\n"}
{"Action":"skip","Package":"tests/acceptance","Test":"TestLiveCaptureScopesShortFlowsAndFilters"}
EOF
expect_success "aggregate stream keeps cross-stream optional skip visible" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-multi" \
  --stream "pass=$multi_pass_stream" \
  --stream "skip=$multi_skip_stream" \
  --require-test TestLiveCaptureScopesShortFlowsAndFilters
assert_json "$tmp_dir/report-multi/release-report.json" 'data["overall_status"] == "passed" and data["counts"]["required_passed"] == 1 and data["counts"]["required_skipped"] == 0 and data["counts"]["optional_skipped"] == 1'
assert_json "$tmp_dir/report-multi/release-report.json" 'any(s["name"] == "TestLiveCaptureScopesShortFlowsAndFilters" and s["optional"] and not s["required"] for s in data["coverage"]["skipped"])'
pass "aggregate multi-stream required pass with other-stream optional skip stays visible"

nonlive_skip="$tmp_dir/nonlive-skip.json"
cat >"$nonlive_skip" <<'EOF'
{"Action":"run","Package":"example/pkg","Test":"TestFixtureSkipped"}
{"Action":"skip","Package":"example/pkg","Test":"TestFixtureSkipped"}
EOF
expect_failure "unexpected non-live skip" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-nonlive-skip" \
  --stream "unit=$nonlive_skip"
assert_json "$tmp_dir/report-nonlive-skip/release-report.json" 'data["counts"]["unexpected_skipped"] == 1'
assert_json "$tmp_dir/report-nonlive-skip/release-report.json" 'any("unexpected non-live test skipped" in p for p in data["problems"])'
pass "failed, required skip, missing test, and optional skip discipline"

# ---------------------------------------------------------------------------
# 3. Mode assertion failure
# ---------------------------------------------------------------------------
expect_failure "mode assertion failure" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-mode-fail" \
  --stream "unit=$pass_stream" \
  --mode-assertion "standard-docker=failed:SecurityOptions reports rootless" \
  --require-test TestFixturePass \
  --require-mode standard-docker
assert_json "$tmp_dir/report-mode-fail/release-report.json" 'data["counts"]["mode_assertions_failed"] == 1'
assert_json "$tmp_dir/report-mode-fail/release-report.json" 'any(m["name"] == "standard-docker" and m["status"] == "failed" for m in data["mode_assertions"])'
assert_json "$tmp_dir/report-mode-fail/release-report.json" 'any("mode assertion failed: standard-docker" in p for p in data["problems"])'
assert_contains "$tmp_dir/report-mode-fail/release-report.md" "SecurityOptions reports rootless"
pass "mode assertion failure exits nonzero and is reported"

# ---------------------------------------------------------------------------
# 4. Acceptance report metadata (tests/acceptance/report.go schema)
# ---------------------------------------------------------------------------
acceptance_json="$tmp_dir/acceptance.json"
cat >"$acceptance_json" <<'EOF'
{
  "generated_at": "2026-12-23T05:00:00Z",
  "matrix": [
    {"at": "AT02", "scenario": "search", "primary_tests": ["TestSearch"], "modes": ["fixture"]},
    {"at": "AT14", "scenario": "helper", "primary_tests": ["TestLiveHelper"], "modes": ["fixture", "live_helper"]}
  ],
  "results": [
    {"at": "AT02", "test": "search fixture", "mode": "fixture", "status": "passed", "required": true},
    {"at": "AT11", "test": "docker live", "mode": "live_docker", "status": "passed", "required": true},
    {"at": "AT14", "test": "helper live", "mode": "live_helper", "status": "passed", "required": true},
    {"at": "AT18", "test": "package smoke", "mode": "package", "status": "passed", "required": true},
    {"at": "AT09", "test": "stress optional", "mode": "live_stress", "status": "skipped", "required": false, "reason": "opt-in not requested"}
  ],
  "counts": {"passed": 4, "failed": 0, "skipped": 1, "unverified": 0, "missing": 0, "fixture_passed": 1, "live_passed": 2, "live_skipped": 1, "required_skipped": 0}
}
EOF
expect_success "acceptance report metadata" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-acceptance" \
  --acceptance-report "$acceptance_json"
assert_json "$tmp_dir/report-acceptance/release-report.json" 'len(data["acceptance"]["reports"]) == 1'
assert_json "$tmp_dir/report-acceptance/release-report.json" 'data["acceptance"]["reports"][0]["result_count"] == 5'
assert_json "$tmp_dir/report-acceptance/release-report.json" 'data["counts"]["passed"] >= 4 and data["counts"]["live_passed"] >= 2'
assert_json "$tmp_dir/report-acceptance/release-report.json" 'data["counts"]["fixture_passed"] >= 1 and data["counts"]["package_passed"] >= 1'
assert_json "$tmp_dir/report-acceptance/release-report.json" 'data["counts"]["elevated_passed"] >= 1 and data["counts"]["optional_skipped"] >= 1'
assert_json "$tmp_dir/report-acceptance/release-report.json" 'any(r["ats"] == ["AT14"] and r["status"] == "passed" for r in data["results"])'
assert_contains "$tmp_dir/report-acceptance/release-report.md" "AT14"
assert_contains "$tmp_dir/report-acceptance/release-report.md" "## Acceptance report metadata"

bad_acceptance_json="$tmp_dir/acceptance-bad.json"
python3 - "$acceptance_json" "$bad_acceptance_json" <<'PY'
import json
import sys

with open(sys.argv[1], "r", encoding="utf-8") as fh:
    data = json.load(fh)
for item in data["results"]:
    if item["at"] == "AT14":
        item["status"] = "skipped"
        item["reason"] = "controlled sudo unavailable"
with open(sys.argv[2], "w", encoding="utf-8") as fh:
    json.dump(data, fh)
PY
expect_failure "acceptance required skip" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-acceptance-bad" \
  --acceptance-report "$bad_acceptance_json"
assert_json "$tmp_dir/report-acceptance-bad/release-report.json" 'any("AT14" in p and "required" in p for p in data["problems"])'
pass "acceptance/report.go metadata ingestion and required discipline"

# ---------------------------------------------------------------------------
# 5. Metadata files, profiles, missing stream evidence
# ---------------------------------------------------------------------------
package_meta="$tmp_dir/package-metadata.json"
python3 - "$package_meta" <<'PY'
import json
import sys

commands = []
for name in ["offline-build", "build-deb", "lintian", "deb-smoke", "user-install", "cleanup"]:
    commands.append({
        "name": name, "status": "passed", "mode": "package",
        "required": True, "detail": "stub", "source": "test",
    })
data = {
    "schema_version": 1,
    "job": "ci-package",
    "environment": {"runner": "debian13-container"},
    "commands": commands,
    "environments": [{"id": "debian13-package", "status": "passed", "detail": "stub"}],
    "mode_assertions": [],
}
with open(sys.argv[1], "w", encoding="utf-8") as fh:
    json.dump(data, fh)
PY
expect_success "package profile metadata" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-package" \
  --profile package \
  --metadata "$package_meta"
assert_json "$tmp_dir/report-package/release-report.json" 'data["counts"]["package_passed"] >= 6'
assert_json "$tmp_dir/report-package/release-report.json" 'data["counts"]["commands_passed"] == 6'
assert_json "$tmp_dir/report-package/release-report.json" 'any(c["id"] == "debian13-package" and c["status"] == "passed" for c in data["environments"])'
assert_contains "$tmp_dir/report-package/release-report.md" "offline-build"
assert_contains "$tmp_dir/report-package/release-report.md" "debian13-package"

package_meta_missing="$tmp_dir/package-metadata-missing.json"
python3 - "$package_meta" "$package_meta_missing" <<'PY'
import json
import sys

with open(sys.argv[1], "r", encoding="utf-8") as fh:
    data = json.load(fh)
data["commands"] = [c for c in data["commands"] if c["name"] != "cleanup"]
with open(sys.argv[2], "w", encoding="utf-8") as fh:
    json.dump(data, fh)
PY
expect_failure "missing required cleanup command" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-package-missing" \
  --profile package \
  --metadata "$package_meta_missing"
assert_json "$tmp_dir/report-package-missing/release-report.json" 'any("required command missing: cleanup" in p for p in data["problems"])'
assert_json "$tmp_dir/report-package-missing/release-report.json" 'any(c["name"] == "cleanup" and c["status"] == "missing" for c in data["commands"])'

expect_failure "fixture profile missing required tests" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-fixture-missing" \
  --profile fixture \
  --stream "unit=$pass_stream"
assert_json "$tmp_dir/report-fixture-missing/release-report.json" 'len(data["required"]["missing_tests"]) > 0'
assert_json "$tmp_dir/report-fixture-missing/release-report.json" 'any("required test missing:" in p for p in data["problems"])'

expect_failure "missing stream file still writes report" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-missing-stream" \
  --stream "unit=$tmp_dir/does-not-exist.json" \
  --require-test TestMissingStream
[[ -f "$tmp_dir/report-missing-stream/release-report.md" && -f "$tmp_dir/report-missing-stream/release-report.json" ]] ||
  fail "missing stream did not write report artifacts"
assert_json "$tmp_dir/report-missing-stream/release-report.json" 'any("test stream missing" in p for p in data["problems"])'
# Acceptance metadata gate flags (actions/helper_actions) are recorded.
action_meta="$tmp_dir/action-metadata.json"
cat >"$action_meta" <<'EOF'
{"schema_version":1,"mode":"live","helper":false,"helper_actions":true,"actions":true,"capture":false,"stress":false,"host":false,"requested":["actions-local","helper-actions"]}
EOF
expect_success "action gate metadata flags" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-action-meta" \
  --metadata "$action_meta"
assert_json "$tmp_dir/report-action-meta/release-report.json" 'data["environment"]["acceptance_actions"] == "true"'
assert_json "$tmp_dir/report-action-meta/release-report.json" 'data["environment"]["acceptance_helper_actions"] == "true"'
assert_json "$tmp_dir/report-action-meta/release-report.json" 'data["environment"]["acceptance_helper"] == "false"'
assert_json "$tmp_dir/report-action-meta/release-report.json" 'data["environment"]["acceptance_capture"] == "false"'
assert_contains "$tmp_dir/report-action-meta/release-report.md" "acceptance_action"
pass "metadata profiles, missing required command, missing stream/report discipline"

# ---------------------------------------------------------------------------
# 6. ci-package.sh clean/failure/cleanup paths with stubbed commands
# ---------------------------------------------------------------------------
pkg_fx="$tmp_dir/pkgrepo"
mkdir -p "$pkg_fx/scripts/tests" "$pkg_fx/fakebin" "$pkg_fx/state" "$pkg_fx/sudoers" "$pkg_fx/dist"
cp scripts/ci-package.sh "$pkg_fx/scripts/ci-package.sh"
chmod +x "$pkg_fx/scripts/ci-package.sh"

cat >"$pkg_fx/scripts/check-offline-build.sh" <<'SH'
#!/usr/bin/env bash
printf 'offline-build\n' >>"$STUB_LOG"
exit "${STUB_OFFLINE_RC:-0}"
SH
cat >"$pkg_fx/scripts/build-deb.sh" <<'SH'
#!/usr/bin/env bash
printf 'build-deb\n' >>"$STUB_LOG"
mkdir -p dist
: >"dist/process-manager_${CI_PACKAGE_VERSION}_${CI_PACKAGE_ARCH}.deb"
: >"dist/process-manager-helper_${CI_PACKAGE_VERSION}_${CI_PACKAGE_ARCH}.deb"
exit "${STUB_BUILD_RC:-0}"
SH
cat >"$pkg_fx/scripts/tests/deb-smoke.sh" <<'SH'
#!/usr/bin/env bash
printf 'deb-smoke %s\n' "$*" >>"$STUB_LOG"
exit "${STUB_SMOKE_RC:-0}"
SH
cat >"$pkg_fx/scripts/tests/user-install_test.sh" <<'SH'
#!/usr/bin/env bash
printf 'user-install\n' >>"$STUB_LOG"
exit "${STUB_USER_RC:-0}"
SH
cat >"$pkg_fx/fakebin/lintian" <<'SH'
#!/usr/bin/env bash
printf 'lintian %s\n' "$*" >>"$STUB_LOG"
exit "${STUB_LINTIAN_RC:-0}"
SH
cat >"$pkg_fx/fakebin/apt-get" <<'SH'
#!/usr/bin/env bash
printf 'apt-get %s\n' "$*" >>"$STUB_LOG"
if [[ "${1:-}" == "purge" ]]; then
  pkg="${!#}"
  if [[ "${STUB_PURGE_STUCK:-0}" == "1" && "$pkg" == "process-manager-helper" ]]; then
    exit 0
  fi
  rm -f -- "$STUB_STATE_DIR/${pkg}.installed"
fi
exit 0
SH
cat >"$pkg_fx/fakebin/dpkg-query" <<'SH'
#!/usr/bin/env bash
pkg="${!#}"
if [[ -f "$STUB_STATE_DIR/${pkg}.installed" ]]; then
  printf 'install ok installed\n'
  exit 0
fi
exit 1
SH
chmod +x "$pkg_fx/scripts/check-offline-build.sh" "$pkg_fx/scripts/build-deb.sh" \
  "$pkg_fx/scripts/tests/deb-smoke.sh" "$pkg_fx/scripts/tests/user-install_test.sh" \
  "$pkg_fx/fakebin/lintian" "$pkg_fx/fakebin/apt-get" "$pkg_fx/fakebin/dpkg-query"

pkg_run() {
  local name="$1"
  shift
  local log="$tmp_dir/pkg-${name}.log"
  local meta="$tmp_dir/pkg-${name}-metadata.json"
  : >"$log"
  : >"$pkg_fx/state/process-manager.installed"
  : >"$pkg_fx/state/process-manager-helper.installed"
  : >"$pkg_fx/sudoers/process-manager"
  set +e
  env PATH="$pkg_fx/fakebin:$PATH" \
    PM_CI_FAKE_ROOT=1 \
    PM_CI_SUDOERS_PATH="$pkg_fx/sudoers/process-manager" \
    PM_CI_APT_GET=apt-get \
    PM_CI_DPKG_QUERY=dpkg-query \
    PM_CI_LINTIAN=lintian \
    STUB_LOG="$log" \
    STUB_STATE_DIR="$pkg_fx/state" \
    "$@" \
    bash "$pkg_fx/scripts/ci-package.sh" \
    --metadata-out "$meta" \
    --env-id debian13-package \
    --version 1.0.0~ci \
    --arch amd64 \
    >"$tmp_dir/pkg-${name}.out" 2>&1
  pkg_rc=$?
  set -e
  pkg_log="$log"
  pkg_meta="$meta"
}

pkg_run success
[[ "$pkg_rc" -eq 0 ]] || fail "ci-package success path exited $pkg_rc: $(cat "$tmp_dir/pkg-success.out")"
assert_contains "$pkg_log" "offline-build"
assert_contains "$pkg_log" "build-deb"
assert_contains "$pkg_log" "lintian"
assert_contains "$pkg_log" "deb-smoke"
assert_contains "$pkg_log" "user-install"
assert_contains "$pkg_log" "apt-get purge -y process-manager-helper"
assert_contains "$pkg_log" "apt-get purge -y process-manager"
[[ ! -e "$pkg_fx/sudoers/process-manager" ]] || fail "ci-package did not remove sudoers"
[[ ! -e "$pkg_fx/state/process-manager.installed" && ! -e "$pkg_fx/state/process-manager-helper.installed" ]] ||
  fail "ci-package did not purge package state"
assert_json "$pkg_meta" 'all(c["status"] == "passed" for c in data["commands"])'
assert_json "$pkg_meta" 'any(c["id"] == "debian13-package" and c["status"] == "passed" for c in data["environments"])'

pkg_run offline-fail STUB_OFFLINE_RC=7
[[ "$pkg_rc" -ne 0 ]] || fail "ci-package offline build failure was accepted"
assert_json "$pkg_meta" 'any(c["name"] == "offline-build" and c["status"] == "failed" for c in data["commands"])'
assert_json "$pkg_meta" 'any(c["name"] == "cleanup" and c["status"] == "passed" for c in data["commands"])'
assert_contains "$pkg_log" "apt-get purge -y process-manager-helper"
[[ ! -e "$pkg_fx/sudoers/process-manager" ]] || fail "ci-package failure did not remove sudoers"

pkg_run smoke-fail STUB_SMOKE_RC=9
[[ "$pkg_rc" -ne 0 ]] || fail "ci-package deb-smoke failure was accepted"
assert_json "$pkg_meta" 'any(c["name"] == "deb-smoke" and c["status"] == "failed" for c in data["commands"])'
assert_json "$pkg_meta" 'any(c["name"] == "user-install" and c["status"] == "skipped" for c in data["commands"])'
assert_contains "$pkg_log" "apt-get purge -y process-manager-helper"
[[ ! -e "$pkg_fx/sudoers/process-manager" ]] || fail "ci-package deb-smoke failure did not remove sudoers"

pkg_run user-fail STUB_USER_RC=13
[[ "$pkg_rc" -ne 0 ]] || fail "ci-package user installer failure was accepted"
assert_json "$pkg_meta" 'any(c["name"] == "user-install" and c["status"] == "failed" for c in data["commands"])'
assert_contains "$pkg_log" "apt-get purge -y process-manager-helper"

pkg_run cleanup-fail STUB_PURGE_STUCK=1
[[ "$pkg_rc" -ne 0 ]] || fail "ci-package cleanup leftover state was accepted"
assert_json "$pkg_meta" 'any(c["name"] == "cleanup" and c["status"] == "failed" for c in data["commands"])'
assert_json "$pkg_meta" 'any(c["id"] == "debian13-package" and c["status"] == "failed" for c in data["environments"])'
pass "ci-package success/failure/cleanup paths"

# ---------------------------------------------------------------------------
# 7. ci-live-docker.sh cleanup/mode/signal paths with stubbed docker/acceptance
# ---------------------------------------------------------------------------
live_fx="$tmp_dir/liverepo"
mkdir -p "$live_fx/scripts" "$live_fx/fakebin" "$live_fx/state"
cp scripts/ci-live-docker.sh "$live_fx/scripts/ci-live-docker.sh"
chmod +x "$live_fx/scripts/ci-live-docker.sh"
python3 - "$live_fx/docker.sock" <<'PY'
import socket
import sys

sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
sock.bind(sys.argv[1])
sock.close()
PY

cat >"$live_fx/fakebin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'docker %s\n' "$*" >>"$FAKE_DOCKER_LOG"
state="$FAKE_DOCKER_STATE"
case "${1:-}" in
  info)
    if [[ "$*" == *SecurityOptions* ]]; then
      printf '%s\n' "${FAKE_DOCKER_SECURITY:-[\"name=seccomp\"]}"
    else
      printf 'fake docker\n'
    fi
    ;;
  image)
    if [[ "${2:-}" == "inspect" ]]; then
      exit 0
    fi
    exit 2
    ;;
  ps)
    filter=""
    no_trunc=0
    for arg in "$@"; do
      case "$arg" in
        label=*) filter="${arg#label=}" ;;
        --no-trunc) no_trunc=1 ;;
      esac
    done
    rid="${filter#*=}"
    if [[ -f "$state" ]]; then
      while read -r id lrid; do
        [[ -n "$id" ]] || continue
        if [[ "$lrid" == "$rid" ]]; then
          if [[ "$no_trunc" == "1" ]]; then
            printf '%s\n' "$id"
          else
            printf '%s\n' "${id:0:12}"
          fi
        fi
      done <"$state"
    fi
    ;;
  inspect)
    fmt=""
    id=""
    shift
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -f)
          fmt="$2"
          shift 2
          ;;
        *)
          id="$1"
          shift
          ;;
      esac
    done
    rid=""
    if [[ -f "$state" ]]; then
      rid="$(awk -v id="$id" '$1 == id { print $2; found = 1; exit } END { if (!found) exit 1 }' "$state" 2>/dev/null || true)"
    fi
    if [[ -z "$rid" ]]; then
      exit 1
    fi
    if [[ -n "$fmt" ]]; then
      printf '%s\n' "$rid"
    else
      printf '[{"Id":"%s"}]\n' "$id"
    fi
    ;;
  rm)
    id="${!#}"
    if [[ "${FAKE_DOCKER_RM_STUCK:-0}" == "1" ]]; then
      exit 0
    fi
    if [[ -f "$state" ]]; then
      tmpf="$state.tmp.$$"
      awk -v id="$id" '$1 != id' "$state" >"$tmpf"
      mv "$tmpf" "$state"
    fi
    ;;
  *)
    printf 'unexpected docker args: %s\n' "$*" >&2
    exit 2
    ;;
esac
SH
chmod +x "$live_fx/fakebin/docker"

cat >"$live_fx/scripts/acceptance.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'acceptance mode=%s host=%s run=%s capture=%s helper=%s image=%s json=%s container_log=%s\n' \
  "${PM_TEST_DOCKER_MODE:-}" "${PM_TEST_DOCKER_HOST:-}" "${PM_TEST_RUN_ID:-}" \
  "${PM_TEST_CAPTURE:-0}" "${PM_TEST_HELPER:-0}" "${PM_TEST_DOCKER_IMAGE:-}" \
  "${PM_ACCEPTANCE_JSON_OUT:-}" "${PM_TEST_CONTAINER_LOG:-}" >>"$FAKE_ACCEPT_LOG"
mkdir -p "$(dirname "$PM_ACCEPTANCE_JSON_OUT")"
cat >"$PM_ACCEPTANCE_JSON_OUT" <<'JSON'
{"Action":"run","Package":"tests/acceptance","Test":"TestDockerLiveModeAssertionsWorkloadAndCleanup"}
{"Action":"pass","Package":"tests/acceptance","Test":"TestDockerLiveModeAssertionsWorkloadAndCleanup"}
JSON
id="${FAKE_CONTAINER_ID:-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa}"
if [[ "${FAKE_ACCEPTANCE_TRACK_REMOVED:-0}" == "1" ]]; then
  printf 'id\t%s\trun_id\t%s\tsocket\t%s\n' "$id" "$PM_TEST_RUN_ID" "${PM_TEST_DOCKER_HOST#unix://}" >>"$PM_TEST_CONTAINER_LOG"
fi
if [[ "${FAKE_ACCEPTANCE_LEAVE:-0}" == "1" ]]; then
  printf 'id\t%s\trun_id\t%s\tsocket\t%s\n' "$id" "$PM_TEST_RUN_ID" "${PM_TEST_DOCKER_HOST#unix://}" >>"$PM_TEST_CONTAINER_LOG"
  printf '%s %s\n' "$id" "$PM_TEST_RUN_ID" >>"$FAKE_DOCKER_STATE"
fi
if [[ "${FAKE_ACCEPTANCE_LEAVE_UNTRACKED:-0}" == "1" ]]; then
  printf '%s %s\n' "$id" "$PM_TEST_RUN_ID" >>"$FAKE_DOCKER_STATE"
fi
if [[ "${FAKE_ACCEPTANCE_SLEEP:-0}" == "1" ]]; then
  touch "$FAKE_ACCEPTANCE_READY"
  sleep 10
fi
exit "${FAKE_ACCEPTANCE_RC:-0}"
SH
chmod +x "$live_fx/scripts/acceptance.sh"

live_run() {
  local name="$1"
  shift
  local -a extra_env=()
  while [[ $# -gt 0 && "$1" != "--" ]]; do
    extra_env+=("$1")
    shift
  done
  if [[ "${1:-}" == "--" ]]; then
    shift
  fi
  local out="$tmp_dir/live-${name}"
  local log="$tmp_dir/live-${name}-docker.log"
  local accept_log="$tmp_dir/live-${name}-acceptance.log"
  local state="$tmp_dir/live-${name}-state.txt"
  : >"$log"
  : >"$accept_log"
  printf 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb unrelated-run\n' >"$state"
  set +e
  env PATH="$live_fx/fakebin:$PATH" \
    PM_CI_ACCEPTANCE_SH="$live_fx/scripts/acceptance.sh" \
    FAKE_DOCKER_LOG="$log" \
    FAKE_DOCKER_STATE="$state" \
    FAKE_ACCEPT_LOG="$accept_log" \
    "${extra_env[@]}" \
    bash "$live_fx/scripts/ci-live-docker.sh" \
    --socket "$live_fx/docker.sock" \
    --out-dir "$out" \
    --metadata-out "$out/metadata.json" \
    --image python:3.12-slim \
    "$@" \
    >"$tmp_dir/live-${name}.out" 2>&1
  live_rc=$?
  set -e
  live_out="$out"
  live_log="$log"
  live_accept_log="$accept_log"
  live_state="$state"
}

live_run standard FAKE_ACCEPTANCE_TRACK_REMOVED=1 -- --mode standard --env-id ubuntu-standard-docker
[[ "$live_rc" -eq 0 ]] || fail "ci-live-docker standard success exited $live_rc: $(cat "$tmp_dir/live-standard.out")"
assert_contains "$live_accept_log" "mode=standard"
assert_contains "$live_accept_log" "host=unix://$live_fx/docker.sock"
assert_contains "$live_log" "docker info --format"
assert_not_contains "$live_log" "docker rm"
assert_not_contains "$live_log" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
assert_contains "$live_state" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb unrelated-run"
assert_json "$live_out/metadata.json" 'any(m["name"] == "standard-docker" and m["status"] == "passed" for m in data["mode_assertions"])'
assert_json "$live_out/metadata.json" 'all(c["status"] == "passed" for c in data["commands"])'
assert_json "$live_out/metadata.json" 'any(c["id"] == "ubuntu-standard-docker" and c["status"] == "passed" for c in data["environments"])'
expect_success "release report ingests ci-live-docker metadata" bash scripts/release-report.sh \
  --out-dir "$tmp_dir/report-standard-live" \
  --profile standard-docker \
  --stream "standard-docker=$live_out/acceptance.json" \
  --metadata "$live_out/metadata.json"
assert_json "$tmp_dir/report-standard-live/release-report.json" 'data["overall_status"] == "passed"'
assert_json "$tmp_dir/report-standard-live/release-report.json" 'any(c["id"] == "ubuntu-standard-docker" and c["status"] == "passed" for c in data["environments"])'

live_run leftover-removed FAKE_ACCEPTANCE_LEAVE=1 FAKE_ACCEPTANCE_RC=42 -- --mode standard --env-id ubuntu-standard-docker
[[ "$live_rc" -ne 0 ]] || fail "ci-live-docker acceptance failure was accepted"
assert_json "$live_out/metadata.json" 'any(c["name"] == "acceptance" and c["status"] == "failed" for c in data["commands"])'
assert_json "$live_out/metadata.json" 'any(c["name"] == "container-cleanup" and c["status"] == "passed" for c in data["commands"])'
assert_contains "$live_log" "docker rm -f aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
assert_not_contains "$live_log" "docker rm -f bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
assert_not_contains "$live_state" "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
assert_contains "$live_state" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb unrelated-run"

live_run leftover-untracked FAKE_ACCEPTANCE_LEAVE_UNTRACKED=1 -- --mode standard --env-id ubuntu-standard-docker
[[ "$live_rc" -eq 0 ]] || fail "ci-live-docker untracked leftover sweep exited $live_rc: $(cat "$tmp_dir/live-leftover-untracked.out")"
assert_contains "$live_log" "docker ps -aq --no-trunc --filter"
assert_contains "$live_log" "docker rm -f aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
assert_not_contains "$live_state" "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
assert_contains "$live_state" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb unrelated-run"
assert_json "$live_out/metadata.json" 'any(c["name"] == "container-cleanup" and c["status"] == "passed" for c in data["commands"])'

live_run leftovers-remain FAKE_ACCEPTANCE_LEAVE=1 FAKE_DOCKER_RM_STUCK=1 -- --mode standard --env-id ubuntu-standard-docker
[[ "$live_rc" -ne 0 ]] || fail "ci-live-docker leftover container was accepted"
assert_json "$live_out/metadata.json" 'any(c["name"] == "container-cleanup" and c["status"] == "failed" for c in data["commands"])'
assert_json "$live_out/metadata.json" 'any(c["id"] == "ubuntu-standard-docker" and c["status"] == "failed" for c in data["environments"])'
assert_contains "$live_state" "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

live_run mode-mismatch 'FAKE_DOCKER_SECURITY=["name=seccomp","name=rootless"]' -- --mode standard --env-id ubuntu-standard-docker
[[ "$live_rc" -ne 0 ]] || fail "ci-live-docker mode mismatch was accepted"
[[ ! -e "$live_accept_log" || ! -s "$live_accept_log" ]] || fail "acceptance ran despite mode assertion failure"
assert_json "$live_out/metadata.json" 'any(m["name"] == "standard-docker" and m["status"] == "failed" for m in data["mode_assertions"])'
assert_json "$live_out/metadata.json" 'any(c["name"] == "container-cleanup" and c["status"] == "passed" for c in data["commands"])'
assert_not_contains "$live_log" "docker rm"

live_run rootless 'FAKE_DOCKER_SECURITY=["name=seccomp","name=rootless"]' -- --mode rootless --env-id debian13-rootless-docker --capture --helper
[[ "$live_rc" -eq 0 ]] || fail "ci-live-docker rootless success exited $live_rc: $(cat "$tmp_dir/live-rootless.out")"
assert_contains "$live_accept_log" "mode=rootless"
assert_contains "$live_accept_log" "capture=1 helper=1"
assert_json "$live_out/metadata.json" 'any(c["id"] == "debian13-rootless-docker" and c["status"] == "passed" for c in data["environments"])'
assert_json "$live_out/metadata.json" 'any(c["id"] == "debian13-helper-live" and c["status"] == "passed" for c in data["environments"])'
assert_json "$live_out/metadata.json" 'any(c["id"] == "debian13-live-capture" and c["status"] == "passed" for c in data["environments"])'

# Relative --out-dir must be converted to absolute paths before exporting them
# to acceptance tests (go test runs with the package directory as its cwd).
relative_live_dir="$live_fx/relative-out"
relative_accept_log="$tmp_dir/live-relative-acceptance.log"
relative_docker_log="$tmp_dir/live-relative-docker.log"
relative_state="$tmp_dir/live-relative-state.txt"
mkdir -p "$tmp_dir"
: >"$relative_accept_log"
: >"$relative_docker_log"
printf 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb unrelated-run\n' >"$relative_state"
set +e
(
  cd "$live_fx"
  env PATH="$live_fx/fakebin:$PATH" \
    PM_CI_ACCEPTANCE_SH="$live_fx/scripts/acceptance.sh" \
    PM_CI_RUN_ID="relative-out-run" \
    FAKE_DOCKER_LOG="$relative_docker_log" \
    FAKE_DOCKER_STATE="$relative_state" \
    FAKE_ACCEPT_LOG="$relative_accept_log" \
    bash "$live_fx/scripts/ci-live-docker.sh" \
    --socket "$live_fx/docker.sock" \
    --out-dir relative-out \
    --image python:3.12-slim \
    --mode standard \
    --env-id ubuntu-standard-docker >"$tmp_dir/live-relative.out" 2>&1
)
relative_live_rc=$?
set -e
[[ "$relative_live_rc" -eq 0 ]] || fail "ci-live-docker relative out-dir exited $relative_live_rc: $(cat "$tmp_dir/live-relative.out")"
assert_contains "$relative_accept_log" "json=$relative_live_dir/acceptance.json"
assert_contains "$relative_accept_log" "container_log=$relative_live_dir/containers-relative-out-run.tsv"
[[ -f "$relative_live_dir/metadata.json" ]] || fail "ci-live-docker relative out-dir did not write metadata"
[[ -f "$relative_live_dir/acceptance.json" ]] || fail "ci-live-docker relative out-dir did not write acceptance JSON"
pass "ci-live-docker normalizes relative output paths to absolute"

# Signal path: TERM must terminate acceptance, remove the tracked exact ID, and
# still write metadata.
signal_out="$tmp_dir/live-signal"
signal_log="$tmp_dir/live-signal-docker.log"
signal_accept_log="$tmp_dir/live-signal-acceptance.log"
signal_state="$tmp_dir/live-signal-state.txt"
signal_ready="$tmp_dir/live-signal-ready"
: >"$signal_log"
: >"$signal_accept_log"
printf 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb unrelated-run\n' >"$signal_state"
env PATH="$live_fx/fakebin:$PATH" \
  PM_CI_ACCEPTANCE_SH="$live_fx/scripts/acceptance.sh" \
  FAKE_DOCKER_LOG="$signal_log" \
  FAKE_DOCKER_STATE="$signal_state" \
  FAKE_ACCEPT_LOG="$signal_accept_log" \
  FAKE_ACCEPTANCE_LEAVE=1 \
  FAKE_ACCEPTANCE_SLEEP=1 \
  FAKE_ACCEPTANCE_READY="$signal_ready" \
  bash "$live_fx/scripts/ci-live-docker.sh" \
  --mode standard \
  --socket "$live_fx/docker.sock" \
  --out-dir "$signal_out" \
  --metadata-out "$signal_out/metadata.json" \
  --image python:3.12-slim \
  >"$tmp_dir/live-signal.out" 2>&1 &
signal_pid=$!
for _ in $(seq 1 100); do
  if [[ -f "$signal_ready" ]]; then
    break
  fi
  sleep 0.05
done
[[ -f "$signal_ready" ]] || fail "ci-live-docker signal test did not start acceptance"
kill -TERM "$signal_pid"
for _ in $(seq 1 100); do
  if ! kill -0 "$signal_pid" 2>/dev/null; then
    break
  fi
  sleep 0.05
done
if kill -0 "$signal_pid" 2>/dev/null; then
  kill -KILL "$signal_pid" 2>/dev/null || true
  fail "ci-live-docker did not exit promptly on TERM"
fi
set +e
wait "$signal_pid"
signal_rc=$?
set -e
[[ "$signal_rc" -ne 0 ]] || fail "ci-live-docker signal exit was 0"
[[ -f "$signal_out/metadata.json" ]] || fail "ci-live-docker signal did not write metadata"
assert_not_contains "$signal_state" "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
assert_contains "$signal_state" "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb unrelated-run"
assert_json "$signal_out/metadata.json" 'any(c["name"] == "acceptance" and c["status"] == "failed" for c in data["commands"])'
assert_json "$signal_out/metadata.json" 'any(c["name"] == "container-cleanup" and c["status"] == "passed" for c in data["commands"])'
pass "ci-live-docker mode assertions, cleanup, leftover failure, rootless flags, and signal cleanup"

# ---------------------------------------------------------------------------
# 8. Workflow YAML validation (when PyYAML is available locally)
# ---------------------------------------------------------------------------
if python3 -c 'import yaml' >/dev/null 2>&1; then
  python3 - "$repo_root" <<'PY'
import os
import pathlib
import re
import sys
import yaml

root = pathlib.Path(sys.argv[1])
workflows = {
    "ci.yml": {"quality", "race", "fuzz", "security", "debian-package"},
    "package.yml": {"debian-package"},
    "live-docker.yml": {"standard-docker", "rootless-docker", "debian13-helper-live"},
}
refs = set()
for name, expected_jobs in workflows.items():
    path = root / ".github" / "workflows" / name
    text = path.read_text(encoding="utf-8")
    parsed = yaml.safe_load(text)
    if not isinstance(parsed, dict) or not isinstance(parsed.get("jobs"), dict):
        raise SystemExit(f"{name}: missing jobs mapping")
    jobs = set(parsed["jobs"])
    missing_jobs = expected_jobs - jobs
    if missing_jobs:
        raise SystemExit(f"{name}: missing jobs {sorted(missing_jobs)}")
    if "scripts/release-report.sh" not in text:
        raise SystemExit(f"{name}: does not invoke scripts/release-report.sh")
    if "actions/upload-artifact" not in text:
        raise SystemExit(f"{name}: does not upload release report artifact")
    for ref in re.findall(r"scripts/[A-Za-z0-9_./-]+\.sh", text):
        refs.add(ref)
for ref in sorted(refs):
    path = root / ref
    if not path.is_file():
        raise SystemExit(f"workflow references missing script: {ref}")
    if not os.access(path, os.X_OK):
        raise SystemExit(f"workflow references non-executable script: {ref}")
if "scripts/ci-package.sh" not in refs or "scripts/ci-live-docker.sh" not in refs:
    raise SystemExit("workflows do not reference ci-package.sh/ci-live-docker.sh")
print("release_report_test: workflow YAML and script references valid")
PY
else
  echo "release_report_test: note: PyYAML unavailable; workflow YAML parse skipped"
fi

echo "release_report_test: ALL PASS"
