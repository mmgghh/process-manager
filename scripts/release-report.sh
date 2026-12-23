#!/usr/bin/env bash
# Generate the release report (Markdown + JSON) from go test -json streams,
# acceptance report metadata, CI metadata, mode assertions, and command results.
# Exits nonzero when any required test/command/mode/environment is missing,
# skipped, unverified, or failed.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if ! command -v python3 >/dev/null 2>&1; then
  echo "release-report: python3 is required" >&2
  exit 2
fi

exec python3 - "$repo_root" "$@" <<'PY'
import datetime
import json
import os
import platform
import re
import shutil
import subprocess
import sys

REPO_ROOT = sys.argv[1]
ARGS = sys.argv[2:]

USAGE = """usage: scripts/release-report.sh [options]
  --out-dir DIR                  output directory (default: release-report)
  --profile NAME                 add required gates for a CI profile
                                 (fixture, fuzz, security, package, standard-docker,
                                  debian13-standard-docker, rootless-docker,
                                  live-helper, live-capture)
  --stream [LABEL=]FILE          go test -json stream (repeatable)
  --metadata FILE                CI metadata JSON (repeatable)
  --acceptance-report FILE       tests/acceptance/report.go-style JSON (repeatable)
  --environment KEY=VALUE        environment/version label override (repeatable)
  --command NAME=STATUS[:MODE]   command/check result (repeatable)
  --mode-assertion NAME=STATUS   mode assertion result (repeatable)
  --env-combo ID=STATUS[:DETAIL] environment combination result (repeatable)
  --require-test NAME            required test (repeatable)
  --require-command NAME         required command/check (repeatable)
  --require-mode NAME            required mode assertion (repeatable)
  --require-env-combo ID         required environment combination (repeatable)
  --help                         show this help

Exit status is 0 only when no required evidence is missing, skipped, unverified,
or failed; release-report.md and release-report.json are always written for a
valid invocation (including failed evidence).
"""


class ArgumentError(Exception):
    pass


def die_usage(message):
    print(f"release-report: {message}\n{USAGE}", file=sys.stderr)
    sys.exit(2)


out_dir = "release-report"
profiles = []
streams = []
metadata_files = []
acceptance_reports = []
env_overrides = {}
mode_assertions = []
env_combos = []
commands = []
required_tests_explicit = []
required_commands_explicit = []
required_modes_explicit = []
required_env_combos_explicit = []
problems = []


def parse_assignment(spec, option):
    if "=" not in spec:
        die_usage(f"{option} expects NAME=VALUE, got {spec!r}")
    name, value = spec.split("=", 1)
    name = name.strip()
    if not name:
        die_usage(f"{option} has an empty name")
    return name, value


def norm_status(raw):
    value = str(raw).strip().lower()
    mapping = {
        "success": "passed",
        "passed": "passed",
        "pass": "passed",
        "ok": "passed",
        "completed": "passed",
        "failure": "failed",
        "failed": "failed",
        "fail": "failed",
        "error": "failed",
        "cancelled": "failed",
        "canceled": "failed",
        "timed_out": "failed",
        "timeout": "failed",
        "skipped": "skipped",
        "skip": "skipped",
        "missing": "missing",
        "unverified": "unverified",
        "pending": "unverified",
        "not_run": "unverified",
    }
    return mapping.get(value, "failed")


VALID_MODES = {
    "fixture",
    "live_host",
    "live_docker",
    "live_helper",
    "live_capture",
    "live_stress",
    "package",
}


def norm_mode(raw, default="fixture"):
    value = str(raw or "").strip().lower()
    if not value:
        return default
    aliases = {
        "unit": "fixture",
        "fuzz": "fixture",
        "static": "fixture",
        "security": "fixture",
        "live": "live_docker",
        "elevated": "live_capture",
    }
    value = aliases.get(value, value)
    if value not in VALID_MODES:
        problems.append(f"unknown evidence mode {raw!r}; treated as fixture")
        return "fixture"
    return value


i = 0
while i < len(ARGS):
    arg = ARGS[i]
    if arg == "--help":
        print(USAGE)
        sys.exit(0)
    if not arg.startswith("--"):
        die_usage(f"unexpected argument {arg!r}")
    if i + 1 >= len(ARGS):
        die_usage(f"option {arg} requires a value")
    value = ARGS[i + 1]
    i += 2
    if arg == "--out-dir":
        out_dir = value
    elif arg == "--profile":
        profiles.append(value.strip())
    elif arg == "--stream":
        if "=" in value and not value.startswith("/") and "/" not in value.split("=", 1)[0]:
            label, path = value.split("=", 1)
            streams.append((label or f"stream-{len(streams) + 1}", path))
        else:
            streams.append((f"stream-{len(streams) + 1}", value))
    elif arg == "--metadata":
        metadata_files.append(value)
    elif arg == "--acceptance-report":
        acceptance_reports.append(value)
    elif arg == "--environment":
        key, val = parse_assignment(value, arg)
        env_overrides[key] = val
    elif arg == "--command":
        name, spec = parse_assignment(value, arg)
        parts = spec.split(":", 2)
        status = norm_status(parts[0])
        mode = norm_mode(parts[1] if len(parts) > 1 else "fixture")
        detail = parts[2] if len(parts) > 2 else ""
        commands.append({
            "name": name, "status": status, "mode": mode,
            "required": True, "detail": detail, "source": "cli",
        })
    elif arg == "--mode-assertion":
        name, spec = parse_assignment(value, arg)
        parts = spec.split(":", 1)
        mode_assertions.append({
            "name": name, "status": norm_status(parts[0]),
            "detail": parts[1] if len(parts) > 1 else "", "source": "cli",
        })
    elif arg == "--env-combo":
        name, spec = parse_assignment(value, arg)
        parts = spec.split(":", 1)
        env_combos.append({
            "id": name, "status": norm_status(parts[0]),
            "detail": parts[1] if len(parts) > 1 else "", "source": "cli",
        })
    elif arg == "--require-test":
        required_tests_explicit.append(value.strip())
    elif arg == "--require-command":
        required_commands_explicit.append(value.strip())
    elif arg == "--require-mode":
        required_modes_explicit.append(value.strip())
    elif arg == "--require-env-combo":
        required_env_combos_explicit.append(value.strip())
    else:
        die_usage(f"unknown option {arg}")


# ---------------------------------------------------------------------------
# Acceptance matrix loaded from tests/acceptance/report.go (single source)
# ---------------------------------------------------------------------------

matrix = []
test_to_ats = {}
known_ats = {f"AT{n:02d}" for n in range(1, 21)}
report_go = os.path.join(REPO_ROOT, "tests", "acceptance", "report.go")
try:
    with open(report_go, "r", encoding="utf-8") as fh:
        for line in fh:
            m = re.search(
                r'\{"(AT\d+)",\s*"(.*?)",\s*\[\]string\{(.*?)\},\s*\[\]EvidenceMode\{(.*?)\}\},',
                line,
            )
            if not m:
                continue
            at, scenario, tests_raw, modes_raw = m.groups()
            tests = re.findall(r'"([^"]+)"', tests_raw)
            modes = []
            mode_map = {
                "ModeFixture": "fixture",
                "ModeLiveHost": "live_host",
                "ModeLiveDocker": "live_docker",
                "ModeLiveHelper": "live_helper",
                "ModeLiveCapture": "live_capture",
                "ModeLiveStress": "live_stress",
                "ModePackage": "package",
            }
            for token in re.findall(r"Mode[A-Za-z]+", modes_raw):
                if token in mode_map:
                    modes.append(mode_map[token])
            entry = {"at": at, "scenario": scenario, "primary_tests": tests, "modes": modes}
            matrix.append(entry)
            known_ats.add(at)
            for test in tests:
                test_to_ats.setdefault(test, set()).add(at)
except OSError:
    matrix = []


def is_live_test_name(test):
    base = test.split("/", 1)[0]
    return base.startswith("TestLive") or base.startswith("TestDockerLive")


def classify_test(test):
    base = test.split("/", 1)[0]
    if base.startswith("TestLiveHost"):
        return "live_host"
    if base.startswith("TestDockerLive"):
        return "live_docker"
    if base.startswith("TestLiveHelper"):
        return "live_helper"
    if base.startswith("TestLiveCapture"):
        return "live_capture"
    if base.startswith("TestLiveStress"):
        return "live_stress"
    return "fixture"


def optional_live_test(test):
    base = test.split("/", 1)[0]
    return base in {
        "TestLiveHostProcessAndSocketOracle",
        "TestDockerLiveModeAssertionsWorkloadAndCleanup",
        "TestLiveHelperPackageSudoersAndDenial",
        "TestLiveHelperApprovalRefreshRejectionAndCleanup",
        "TestLiveCaptureScopesShortFlowsAndFilters",
        "TestLiveCaptureDefaultEarlyStopTimeoutAndTargetExit",
        "TestLiveCaptureDeniedAndDropsDistinction",
        "TestLiveStress5000ProcessesAndThreads",
    }


fixture_primary_tests = []
for entry in matrix:
    if "fixture" not in entry["modes"]:
        continue
    for test in entry["primary_tests"]:
        if test.endswith(".sh") or is_live_test_name(test):
            continue
        if test not in fixture_primary_tests:
            fixture_primary_tests.append(test)

FUZZ_TARGETS = [
    "FuzzProcStat",
    "FuzzProcCmdline",
    "FuzzNetlinkParse",
    "FuzzRedactURL",
    "FuzzEnvelope",
    "FuzzCaptureParser",
    "FuzzSanitizeDisplay",
]

PROFILE_TESTS = {
    "fixture": fixture_primary_tests,
    "fuzz": FUZZ_TARGETS,
    "standard-docker": ["TestDockerLiveModeAssertionsWorkloadAndCleanup"],
    "debian13-standard-docker": ["TestDockerLiveModeAssertionsWorkloadAndCleanup"],
    "rootless-docker": ["TestDockerLiveModeAssertionsWorkloadAndCleanup"],
    "live-helper": [
        "TestLiveHelperPackageSudoersAndDenial",
        "TestLiveHelperApprovalRefreshRejectionAndCleanup",
    ],
    "live-capture": [
        "TestLiveCaptureScopesShortFlowsAndFilters",
        "TestLiveCaptureDefaultEarlyStopTimeoutAndTargetExit",
        "TestLiveCaptureDeniedAndDropsDistinction",
    ],
}
PROFILE_COMMANDS = {
    "fuzz": [f"fuzz-{name}" for name in FUZZ_TARGETS],
    "standard-docker": ["mode-assertion", "docker-image", "acceptance", "container-cleanup"],
    "debian13-standard-docker": ["mode-assertion", "docker-image", "acceptance", "container-cleanup"],
    "rootless-docker": ["mode-assertion", "docker-image", "acceptance", "container-cleanup"],
    "live-helper": ["acceptance"],
    "live-capture": ["acceptance"],
    "package": ["offline-build", "build-deb", "lintian", "deb-smoke", "user-install", "cleanup"],
    "security": ["govulncheck"],
}
PROFILE_MODES = {
    "standard-docker": ["standard-docker"],
    "debian13-standard-docker": ["standard-docker"],
    "rootless-docker": ["rootless-docker"],
}
PROFILE_ENVS = {
    "standard-docker": ["ubuntu-standard-docker"],
    "debian13-standard-docker": ["debian13-standard-docker"],
    "rootless-docker": ["debian13-rootless-docker"],
    "live-helper": ["debian13-helper-live"],
    "live-capture": ["debian13-live-capture"],
    "package": ["debian13-package"],
}

required_tests = set(required_tests_explicit)
required_commands = set(required_commands_explicit)
required_modes = set(required_modes_explicit)
required_env_combos = set(required_env_combos_explicit)

for profile in profiles:
    if profile not in {
        "fixture", "fuzz", "security", "package", "standard-docker",
        "debian13-standard-docker", "rootless-docker", "live-helper", "live-capture",
    }:
        problems.append(f"unknown profile {profile!r}")
        continue
    required_tests.update(PROFILE_TESTS.get(profile, []))
    required_commands.update(PROFILE_COMMANDS.get(profile, []))
    required_modes.update(PROFILE_MODES.get(profile, []))
    required_env_combos.update(PROFILE_ENVS.get(profile, []))


# ---------------------------------------------------------------------------
# Metadata and acceptance report inputs
# ---------------------------------------------------------------------------

metadata_env = {}


def merge_env_dict(src):
    if not isinstance(src, dict):
        return
    for key, value in src.items():
        if value is None:
            continue
        metadata_env[str(key)] = str(value)


for path in metadata_files:
    if not os.path.isfile(path):
        problems.append(f"metadata file missing: {path}")
        continue
    try:
        with open(path, "r", encoding="utf-8") as fh:
            data = json.load(fh)
    except (OSError, json.JSONDecodeError) as exc:
        problems.append(f"metadata file invalid JSON ({path}): {exc}")
        continue
    if not isinstance(data, dict):
        problems.append(f"metadata file must contain a JSON object: {path}")
        continue
    merge_env_dict(data.get("environment"))
    for key in ("job", "runner", "docker_mode", "docker_host", "docker_socket", "run_id"):
        if key in data and isinstance(data[key], (str, int, float, bool)):
            metadata_env.setdefault(key, str(data[key]))
    # acceptance.sh metadata compatibility
    if "mode" in data:
        metadata_env.setdefault("acceptance_mode", str(data["mode"]))
    if isinstance(data.get("requested"), list):
        metadata_env.setdefault(
            "acceptance_requested",
            ",".join(str(x) for x in data["requested"]) or "none",
        )
    if "docker_mode" in data and data["docker_mode"]:
        metadata_env.setdefault("docker_mode", str(data["docker_mode"]))
    for flag in ("helper", "helper_actions", "actions", "capture", "stress", "host"):
        if flag in data:
            metadata_env.setdefault(f"acceptance_{flag}", str(bool(data[flag])).lower())
    for item in data.get("mode_assertions", []) or []:
        if not isinstance(item, dict) or not item.get("name"):
            problems.append(f"malformed mode_assertion in metadata {path}")
            continue
        mode_assertions.append({
            "name": str(item["name"]),
            "status": norm_status(item.get("status", "failed")),
            "detail": str(item.get("detail", "")),
            "source": path,
        })
    for item in data.get("commands", []) or []:
        if not isinstance(item, dict) or not item.get("name"):
            problems.append(f"malformed command in metadata {path}")
            continue
        commands.append({
            "name": str(item["name"]),
            "status": norm_status(item.get("status", "failed")),
            "mode": norm_mode(item.get("mode", "fixture")),
            "required": bool(item.get("required", True)),
            "detail": str(item.get("detail", "")),
            "source": path,
        })
    for item in data.get("environments", []) or []:
        if not isinstance(item, dict) or not item.get("id"):
            problems.append(f"malformed environment combination in metadata {path}")
            continue
        env_combos.append({
            "id": str(item["id"]),
            "status": norm_status(item.get("status", "unverified")),
            "detail": str(item.get("detail", "")),
            "label": str(item.get("label", "")),
            "source": path,
        })
    for item in data.get("acceptance_results", []) or []:
        if isinstance(item, dict):
            # Optional inline Task 20-style results.
            acceptance_payload = {"results": [item], "matrix": []}
            acceptance_reports.append(json.dumps(acceptance_payload))


# ---------------------------------------------------------------------------
# go test -json streams
# ---------------------------------------------------------------------------

results = []


def clean_reason(lines):
    candidates = []
    for raw in lines[-80:]:
        line = raw.strip()
        if not line:
            continue
        if line.startswith(("=== RUN", "=== PAUSE", "=== CONT", "--- PASS", "--- FAIL", "--- SKIP", "PASS", "FAIL")):
            continue
        candidates.append(line)
    if not candidates:
        return ""
    return candidates[-1][:240]


for label, path in streams:
    if not os.path.isfile(path):
        problems.append(f"test stream missing: {label} ({path})")
        continue
    try:
        with open(path, "r", encoding="utf-8", errors="replace") as fh:
            lines = fh.readlines()
    except OSError as exc:
        problems.append(f"cannot read test stream {label} ({path}): {exc}")
        continue
    events = 0
    outputs = {}
    stream_results = {}
    for lineno, line in enumerate(lines, start=1):
        stripped = line.strip()
        if not stripped:
            continue
        try:
            event = json.loads(stripped)
        except json.JSONDecodeError:
            problems.append(f"malformed JSON in stream {label} line {lineno}")
            continue
        if not isinstance(event, dict):
            problems.append(f"non-object JSON event in stream {label} line {lineno}")
            continue
        events += 1
        action = str(event.get("Action", ""))
        package = str(event.get("Package", ""))
        test = str(event.get("Test", ""))
        if action == "output":
            if test:
                outputs.setdefault((package, test), []).append(str(event.get("Output", "")))
            continue
        if action in ("pass", "fail", "skip"):
            if test:
                status = {"pass": "passed", "fail": "failed", "skip": "skipped"}[action]
                key = (package, test)
                prior = stream_results.get(key)
                if prior is not None and prior["status"] == "failed":
                    status = "failed"
                stream_results[key] = {
                    "package": package,
                    "test": test,
                    "mode": classify_test(test),
                    "status": status,
                    "required": False,
                    "optional": False,
                    "reason": clean_reason(outputs.get(key, [])),
                    "ats": sorted(test_to_ats.get(test.split("/", 1)[0], set()) | test_to_ats.get(test, set())),
                    "stream": label,
                    "source": "go-test-json",
                }
            elif action == "fail" or action == "build-fail":
                status = "failed"
                key = (package, "")
                stream_results[key] = {
                    "package": package,
                    "test": "",
                    "mode": "fixture",
                    "status": status,
                    "required": True,
                    "optional": False,
                    "reason": f"package {action}",
                    "ats": [],
                    "stream": label,
                    "source": "go-test-json",
                }
        elif action == "build-fail":
            key = (package, "")
            stream_results[key] = {
                "package": package,
                "test": "",
                "mode": "fixture",
                "status": "failed",
                "required": True,
                "optional": False,
                "reason": "package build failed",
                "ats": [],
                "stream": label,
                "source": "go-test-json",
            }
    if events == 0:
        problems.append(f"test stream has no events: {label} ({path})")
        continue
    results.extend(stream_results.values())


# ---------------------------------------------------------------------------
# Acceptance report metadata (tests/acceptance/report.go schema)
# ---------------------------------------------------------------------------

acceptance_report_summaries = []


def load_acceptance_reports():
    global acceptance_reports
    items = []
    for entry in acceptance_reports:
        if isinstance(entry, str) and entry.lstrip().startswith("{"):
            if os.path.isfile(entry):
                path = entry
                try:
                    with open(path, "r", encoding="utf-8") as fh:
                        data = json.load(fh)
                except (OSError, json.JSONDecodeError) as exc:
                    problems.append(f"acceptance report invalid JSON ({path}): {exc}")
                    continue
            else:
                try:
                    data = json.loads(entry)
                except json.JSONDecodeError as exc:
                    problems.append(f"inline acceptance metadata invalid JSON: {exc}")
                    continue
                path = "inline"
        else:
            path = entry
            if not os.path.isfile(path):
                problems.append(f"acceptance report missing: {path}")
                continue
            try:
                with open(path, "r", encoding="utf-8") as fh:
                    data = json.load(fh)
            except (OSError, json.JSONDecodeError) as exc:
                problems.append(f"acceptance report invalid JSON ({path}): {exc}")
                continue
        if not isinstance(data, dict):
            problems.append(f"acceptance report must be a JSON object: {path}")
            continue
        report_results = data.get("results")
        if not isinstance(report_results, list):
            problems.append(f"acceptance report missing results list: {path}")
            continue
        report_matrix = data.get("matrix", [])
        if report_matrix is not None and not isinstance(report_matrix, list):
            problems.append(f"acceptance report matrix is not a list: {path}")
            report_matrix = []
        summary = {
            "path": path,
            "generated_at": data.get("generated_at", ""),
            "matrix_size": len(report_matrix or []),
            "result_count": len(report_results),
            "counts": data.get("counts", {}),
        }
        acceptance_report_summaries.append(summary)
        for raw in report_results:
            if not isinstance(raw, dict):
                problems.append(f"acceptance report result is not an object: {path}")
                continue
            at = str(raw.get("at", ""))
            test_name = str(raw.get("test", ""))
            mode_raw = str(raw.get("mode", "fixture"))
            status = norm_status(raw.get("status", "failed"))
            required = bool(raw.get("required", False))
            reason = str(raw.get("reason", ""))
            if at not in known_ats:
                problems.append(f"acceptance report {path}: unknown AT {at!r}")
            if mode_raw not in VALID_MODES:
                problems.append(f"acceptance report {path}: unknown mode {mode_raw!r}")
            if status == "passed" and at in known_ats and mode_raw in VALID_MODES:
                pass
            elif required:
                problems.append(
                    f"acceptance report {path}: required {at} {test_name} ({mode_raw}) is {status}: {reason or 'no reason'}"
                )
            items.append({
                "package": "",
                "test": test_name or at or "acceptance-result",
                "mode": norm_mode(mode_raw),
                "status": status,
                "required": required,
                "optional": not required,
                "reason": reason,
                "ats": [at] if at else [],
                "stream": path,
                "source": "acceptance-report",
            })
    return items


results.extend(load_acceptance_reports())


# ---------------------------------------------------------------------------
# Required test evaluation
# ---------------------------------------------------------------------------

def test_matches(result, required):
    if "/" in required and not required.startswith("Test") and not required.startswith("Fuzz"):
        full = f"{result['package']}/{result['test']}"
        if full == required:
            return True
    if result["test"] == required:
        return True
    if result["package"] and f"{result['package']}/{result['test']}" == required:
        return True
    return False


missing_tests = []
required_failed_tests = []
required_skipped_tests = []


def any_required_passed(result):
    return any(
        test_matches(result, req) and req in required_passed_somewhere
        for req in required_tests
    )


for result in results:
    for req in required_tests:
        if test_matches(result, req):
            result["required"] = True

required_passed_somewhere = set()
for req in required_tests:
    if any(test_matches(r, req) and r["status"] == "passed" for r in results):
        required_passed_somewhere.add(req)

for result in results:
    if result["status"] == "failed":
        problems.append(
            f"test failed: {result['package']} {result['test']}".strip()
            + (" (required)" if result["required"] else "")
        )
    elif result["status"] == "skipped":
        if result["required"] and any_required_passed(result):
            # Aggregating independent evidence streams can include an optional
            # unrequested-gate skip in one stream while another stream passes
            # the required test. Keep the skip visible/optional instead of
            # misreporting it as a required skip.
            result["required"] = False
            result["optional"] = True
        elif result["required"]:
            result["optional"] = False
            problems.append(f"required test skipped: {result['test']}")
        elif result["source"] == "acceptance-report":
            result["optional"] = not result["required"]
        elif optional_live_test(result["test"]):
            result["optional"] = True
        else:
            result["optional"] = False
            problems.append(f"unexpected non-live test skipped: {result['package']} {result['test']}".strip())

for req in sorted(required_tests):
    matching = [r for r in results if test_matches(r, req)]
    if not matching:
        missing_tests.append(req)
        problems.append(f"required test missing: {req}")
        results.append({
            "package": "",
            "test": req,
            "mode": classify_test(req),
            "status": "missing",
            "required": True,
            "optional": False,
            "reason": "required test not present in supplied evidence",
            "ats": sorted(test_to_ats.get(req, set())),
            "stream": "",
            "source": "required",
        })
        continue
    statuses = {r["status"] for r in matching}
    if "failed" in statuses:
        required_failed_tests.append(req)
    if "skipped" in statuses:
        required_skipped_tests.append(req)
    if "missing" in statuses:
        missing_tests.append(req)
    if "unverified" in statuses:
        required_skipped_tests.append(req)


# ---------------------------------------------------------------------------
# Commands, mode assertions, environment combinations
# ---------------------------------------------------------------------------

for c in commands:
    if c["name"] in required_commands:
        c["required"] = True

command_names = {c["name"] for c in commands}
for req in sorted(required_commands):
    if req not in command_names:
        problems.append(f"required command missing: {req}")
        commands.append({
            "name": req,
            "status": "missing",
            "mode": "fixture",
            "required": True,
            "detail": "required command/check not reported",
            "source": "required",
        })

for c in commands:
    if c["status"] == "failed":
        problems.append(f"command failed: {c['name']}" + (f" ({c['detail']})" if c["detail"] else ""))
    elif c["status"] != "passed":
        if c["required"]:
            problems.append(f"required command not passed: {c['name']} ({c['status']})")
        elif c["status"] == "skipped":
            pass

asserted_modes = {m["name"] for m in mode_assertions}
for req in sorted(required_modes):
    if req not in asserted_modes:
        problems.append(f"required mode assertion missing: {req}")
        mode_assertions.append({
            "name": req,
            "status": "missing",
            "detail": "required mode assertion not reported",
            "source": "required",
        })

for m in mode_assertions:
    if m["status"] != "passed":
        detail = f": {m['detail']}" if m["detail"] else ""
        problems.append(f"mode assertion failed: {m['name']} ({m['status']}){detail}")


BASE_ENVIRONMENTS = [
    ("ubuntu-fixture", "Ubuntu GitHub-hosted default/fixture/race/fuzz/security CI"),
    ("debian13-package", "Debian 13 package build + install/PTY/purge + per-user installer"),
    ("ubuntu-standard-docker", "Ubuntu GitHub-hosted + standard Docker live mode assertion and lookup"),
    ("debian13-rootless-docker", "Debian 13 VM/self-hosted + rootless Docker live mode assertion, lookup, and capture"),
    ("debian13-helper-live", "Debian 13 VM + real helper via controlled sudo (elevated)"),
    ("debian13-live-capture", "Debian 13 VM + live bpftrace capture via real helper (elevated)"),
    ("debian13-standard-docker", "Debian 13 + standard Docker (optional runner; unverified unless enabled)"),
]

env_cell_map = {}
for cell_id, label in BASE_ENVIRONMENTS:
    env_cell_map[cell_id] = {
        "id": cell_id,
        "label": label,
        "status": "unverified",
        "detail": "not run in this evidence set",
        "source": "default",
    }

for cell in env_combos:
    existing = env_cell_map.get(cell["id"])
    label = cell.get("label") or (existing["label"] if existing else cell["id"])
    env_cell_map[cell["id"]] = {
        "id": cell["id"],
        "label": label,
        "status": cell["status"],
        "detail": cell.get("detail", ""),
        "source": cell.get("source", "cli"),
    }

for req in sorted(required_env_combos):
    if req not in env_cell_map:
        problems.append(f"required environment combination missing: {req}")
        env_cell_map[req] = {
            "id": req,
            "label": req,
            "status": "missing",
            "detail": "required environment combination not reported",
            "source": "required",
        }

for cell in env_cell_map.values():
    if cell["status"] == "failed":
        problems.append(f"environment combination failed: {cell['id']}")

for req in sorted(required_env_combos):
    cell = env_cell_map.get(req)
    if cell and cell["status"] != "passed":
        problems.append(
            f"required environment combination not verified: {req} ({cell['status']})"
        )


# ---------------------------------------------------------------------------
# Version/environment detection and overrides
# ---------------------------------------------------------------------------


def run_capture(argv, timeout=5):
    if not argv:
        return ""
    exe = argv[0]
    if "/" not in exe and shutil.which(exe) is None:
        return "unavailable"
    if "/" in exe and not (os.path.isfile(exe) and os.access(exe, os.X_OK)):
        return "unavailable"
    try:
        proc = subprocess.run(
            argv, capture_output=True, text=True, timeout=timeout, check=False
        )
    except (OSError, subprocess.TimeoutExpired):
        return "unavailable"
    text = (proc.stdout or proc.stderr or "").strip()
    if proc.returncode != 0 and not text:
        return "unavailable"
    return text or "unavailable"


def os_pretty_name():
    try:
        with open("/etc/os-release", "r", encoding="utf-8") as fh:
            for line in fh:
                if line.startswith("PRETTY_NAME="):
                    return line.split("=", 1)[1].strip().strip('"')
    except OSError:
        pass
    return platform.platform()


def detect_docker_mode():
    docker = shutil.which("docker")
    if not docker:
        return "unavailable", "unavailable"
    socket_env = os.environ.get("DOCKER_HOST", "")
    if not socket_env:
        # Only inspect default sockets that actually exist as Unix sockets.
        candidates = ["/var/run/docker.sock", f"/run/user/{os.getuid()}/docker.sock"]
        for candidate in candidates:
            if os.path.exists(candidate):
                socket_env = "unix://" + candidate
                break
    if not socket_env:
        return "unavailable", "unavailable"
    env = dict(os.environ)
    env["DOCKER_HOST"] = socket_env
    try:
        info = subprocess.run(
            [docker, "info", "--format", "{{json .SecurityOptions}}"],
            capture_output=True, text=True, timeout=5, check=False, env=env,
        )
        version = subprocess.run(
            [docker, "version", "--format", "{{.Server.Version}}"],
            capture_output=True, text=True, timeout=5, check=False, env=env,
        )
    except (OSError, subprocess.TimeoutExpired):
        return "unavailable", "unavailable"
    if info.returncode != 0:
        return "unavailable", "unavailable"
    mode = "rootless" if "rootless" in (info.stdout or "").lower() else "standard"
    version_text = (version.stdout or "").strip() if version.returncode == 0 else "unavailable"
    return mode, version_text or "unavailable"


go_mod_minimum = "unknown"
try:
    with open(os.path.join(REPO_ROOT, "go.mod"), "r", encoding="utf-8") as fh:
        for line in fh:
            if line.startswith("go "):
                go_mod_minimum = "go" + line.split()[1]
                break
except OSError:
    pass

docker_mode_detected, docker_version_detected = detect_docker_mode()
environment = {
    "generated_at": datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z"),
    "os": os_pretty_name(),
    "kernel": f"{platform.system()} {platform.release()} {platform.machine()}",
    "go_minimum": go_mod_minimum,
    "go": run_capture(["go", "version"]),
    "bpftrace": run_capture(["/usr/bin/bpftrace", "--version"]),
    "docker_mode": docker_mode_detected,
    "docker_version": docker_version_detected,
    "docker_host": os.environ.get("DOCKER_HOST", ""),
    "govulncheck": run_capture(["govulncheck", "-version"]),
    "shellcheck": run_capture(["shellcheck", "--version"]).splitlines()[0] if run_capture(["shellcheck", "--version"]) != "unavailable" else "unavailable",
    "git_commit": run_capture(["git", "-C", REPO_ROOT, "rev-parse", "HEAD"]),
    "git_dirty": "yes" if run_capture(["git", "-C", REPO_ROOT, "status", "--porcelain"]) not in ("unavailable", "") else "no",
}
environment.update(metadata_env)
environment.update(env_overrides)


# ---------------------------------------------------------------------------
# Counts, coverage, and output
# ---------------------------------------------------------------------------

counts = {
    "passed": 0,
    "failed": 0,
    "skipped": 0,
    "unverified": 0,
    "missing": 0,
    "fixture_passed": 0,
    "fixture_failed": 0,
    "fixture_skipped": 0,
    "live_passed": 0,
    "live_failed": 0,
    "live_skipped": 0,
    "elevated_passed": 0,
    "elevated_failed": 0,
    "elevated_skipped": 0,
    "package_passed": 0,
    "package_failed": 0,
    "package_skipped": 0,
    "required_skipped": 0,
    "required_total": len(required_tests),
    "required_passed": 0,
    "required_failed": len(set(required_failed_tests)),
    "required_missing": len(set(missing_tests)),
    "optional_skipped": 0,
    "unexpected_skipped": 0,
    "commands_passed": 0,
    "commands_failed": 0,
    "commands_skipped": 0,
    "commands_missing": 0,
    "mode_assertions_passed": 0,
    "mode_assertions_failed": 0,
    "environments_passed": 0,
    "environments_failed": 0,
    "environments_unverified": 0,
    "environments_skipped": 0,
    "environments_missing": 0,
}

for r in results:
    status = r["status"]
    mode = r["mode"]
    if status in counts:
        counts[status] += 1
    else:
        counts["failed"] += 1
    if mode == "fixture":
        if f"fixture_{status}" in counts:
            counts[f"fixture_{status}"] += 1
    elif mode.startswith("live_"):
        if f"live_{status}" in counts:
            counts[f"live_{status}"] += 1
        if mode in ("live_helper", "live_capture") and f"elevated_{status}" in counts:
            counts[f"elevated_{status}"] += 1
    elif mode == "package":
        if f"package_{status}" in counts:
            counts[f"package_{status}"] += 1
    if r["required"] and status != "passed":
        counts["required_skipped"] += 1
    elif status == "skipped" and not r.get("optional", False):
        counts["required_skipped"] += 1
    if status == "skipped":
        if r.get("optional"):
            counts["optional_skipped"] += 1
        else:
            counts["unexpected_skipped"] += 1

passed_required = 0
for req in sorted(required_tests):
    matching = [r for r in results if test_matches(r, req)]
    if (
        matching
        and any(r["status"] == "passed" for r in matching)
        and not any(r["status"] in ("failed", "missing", "unverified") for r in matching)
    ):
        passed_required += 1
counts["required_passed"] = passed_required

for c in commands:
    key = f"commands_{c['status']}"
    if key in counts:
        counts[key] += 1
    elif c["status"] == "failed":
        counts["commands_failed"] += 1
    elif c["status"] == "missing":
        counts["commands_missing"] += 1
    elif c["status"] == "skipped":
        counts["commands_skipped"] += 1
    mode = c["mode"]
    status = c["status"]
    if mode == "fixture" and f"fixture_{status}" in counts:
        counts[f"fixture_{status}"] += 1
    elif mode.startswith("live_"):
        if f"live_{status}" in counts:
            counts[f"live_{status}"] += 1
        if mode in ("live_helper", "live_capture") and f"elevated_{status}" in counts:
            counts[f"elevated_{status}"] += 1
    elif mode == "package" and f"package_{status}" in counts:
        counts[f"package_{status}"] += 1

for m in mode_assertions:
    if m["status"] == "passed":
        counts["mode_assertions_passed"] += 1
    else:
        counts["mode_assertions_failed"] += 1

for cell in env_cell_map.values():
    status = cell["status"]
    if status == "passed":
        counts["environments_passed"] += 1
    elif status == "failed":
        counts["environments_failed"] += 1
    elif status == "skipped":
        counts["environments_skipped"] += 1
    elif status == "missing":
        counts["environments_missing"] += 1
    else:
        counts["environments_unverified"] += 1


def empty_cov():
    return {"passed": 0, "failed": 0, "skipped": 0, "missing": 0, "unverified": 0}


coverage = {
    "fixture": empty_cov(),
    "live": empty_cov(),
    "elevated": empty_cov(),
    "package": empty_cov(),
    "skipped": [],
}


def add_coverage(mode, status, item):
    def bump(kind):
        if status in coverage[kind]:
            coverage[kind][status] += 1

    if mode == "fixture":
        bump("fixture")
    elif mode.startswith("live_"):
        bump("live")
        if mode in ("live_helper", "live_capture"):
            bump("elevated")
    elif mode == "package":
        bump("package")
    if status == "skipped":
        coverage["skipped"].append({
            "name": item.get("test") or item.get("name", ""),
            "package": item.get("package", ""),
            "mode": mode,
            "required": bool(item.get("required", False)),
            "optional": bool(item.get("optional", False)),
            "source": item.get("source", ""),
            "reason": item.get("reason") or item.get("detail", ""),
        })


for r in results:
    add_coverage(r["mode"], r["status"], r)
for c in commands:
    add_coverage(c["mode"], c["status"], c)

if not streams and not metadata_files and not acceptance_reports and not commands and not mode_assertions and not env_combos:
    problems.append("no evidence supplied (need go test -json streams, metadata, commands, or assertions)")

overall_status = "passed" if not problems else "failed"
now = environment["generated_at"]

results_sorted = sorted(
    results,
    key=lambda r: (r.get("stream", ""), r.get("package", ""), r.get("test", ""), r["status"]),
)
commands_sorted = sorted(commands, key=lambda c: (c["name"], c["source"]))
mode_assertions_sorted = sorted(mode_assertions, key=lambda m: (m["name"], m["source"]))
env_cells_sorted = sorted(env_cell_map.values(), key=lambda c: (c["id"]))
skipped_sorted = sorted(
    coverage["skipped"],
    key=lambda s: (s["mode"], s["name"], s["package"], s["source"]),
)
coverage["skipped"] = skipped_sorted

report = {
    "schema_version": 1,
    "generated_at": now,
    "overall_status": overall_status,
    "out_dir": out_dir,
    "profiles": profiles,
    "counts": counts,
    "coverage": coverage,
    "results": results_sorted,
    "commands": commands_sorted,
    "mode_assertions": mode_assertions_sorted,
    "environments": env_cells_sorted,
    "environment": {k: environment[k] for k in sorted(environment)},
    "required": {
        "tests": sorted(required_tests),
        "commands": sorted(required_commands),
        "mode_assertions": sorted(required_modes),
        "environments": sorted(required_env_combos),
        "missing_tests": sorted(set(missing_tests)),
    },
    "acceptance": {
        "matrix": matrix,
        "reports": acceptance_report_summaries,
    },
    "problems": problems,
}


def md_cell(value):
    text = str(value).replace("\n", " ").replace("|", "\\|")
    return text


md = []
md.append("# Release Report")
md.append("")
md.append(f"**Status:** {'PASS' if overall_status == 'passed' else 'FAIL'}")
md.append(f"**Generated:** {now}")
md.append(f"**Profiles:** {', '.join(profiles) if profiles else '(none)'}")
md.append("")
md.append("## Summary")
md.append("")
md.append("| Metric | Count |")
md.append("| --- | ---: |")
for key in [
    "passed", "failed", "skipped", "missing", "unverified",
    "fixture_passed", "fixture_failed", "fixture_skipped",
    "live_passed", "live_failed", "live_skipped",
    "elevated_passed", "elevated_failed", "elevated_skipped",
    "package_passed", "package_failed", "package_skipped",
    "required_total", "required_passed", "required_failed", "required_missing",
    "required_skipped", "optional_skipped", "unexpected_skipped",
    "commands_passed", "commands_failed", "commands_skipped", "commands_missing",
    "mode_assertions_passed", "mode_assertions_failed",
    "environments_passed", "environments_failed", "environments_unverified",
    "environments_skipped", "environments_missing",
]:
    md.append(f"| {key} | {counts.get(key, 0)} |")
md.append("")
md.append("## Problems")
md.append("")
if problems:
    for problem in problems:
        md.append(f"- {md_cell(problem)}")
else:
    md.append("- None")
md.append("")
md.append("## Fixture / live / elevated / package coverage")
md.append("")
md.append("| Coverage | Passed | Failed | Skipped | Missing | Unverified |")
md.append("| --- | ---: | ---: | ---: | ---: | ---: |")
for name in ("fixture", "live", "elevated", "package"):
    cov = coverage[name]
    md.append(
        f"| {name} | {cov.get('passed', 0)} | {cov.get('failed', 0)} | "
        f"{cov.get('skipped', 0)} | {cov.get('missing', 0)} | {cov.get('unverified', 0)} |"
    )
md.append("")
md.append("## Skipped evidence (no silent skips)")
md.append("")
if skipped_sorted:
    md.append("| Name | Package | Mode | Required | Optional | Reason |")
    md.append("| --- | --- | --- | --- | --- | --- |")
    for item in skipped_sorted:
        md.append(
            f"| {md_cell(item['name'])} | {md_cell(item['package'])} | {md_cell(item['mode'])} | "
            f"{'yes' if item['required'] else 'no'} | {'yes' if item['optional'] else 'no'} | "
            f"{md_cell(item['reason'])} |"
        )
else:
    md.append("- None")
md.append("")
md.append("## Environment combinations")
md.append("")
md.append("| ID | Combination | Status | Detail |")
md.append("| --- | --- | --- | --- |")
for cell in env_cells_sorted:
    md.append(
        f"| {md_cell(cell['id'])} | {md_cell(cell['label'])} | "
        f"{md_cell(cell['status'])} | {md_cell(cell['detail'])} |"
    )
md.append("")
md.append("## Mode assertions")
md.append("")
if mode_assertions_sorted:
    md.append("| Name | Status | Detail | Source |")
    md.append("| --- | --- | --- | --- |")
    for m in mode_assertions_sorted:
        md.append(
            f"| {md_cell(m['name'])} | {md_cell(m['status'])} | "
            f"{md_cell(m.get('detail', ''))} | {md_cell(m.get('source', ''))} |"
        )
else:
    md.append("- None")
md.append("")
md.append("## Commands and checks")
md.append("")
if commands_sorted:
    md.append("| Name | Mode | Status | Required | Detail |")
    md.append("| --- | --- | --- | --- | --- |")
    for c in commands_sorted:
        md.append(
            f"| {md_cell(c['name'])} | {md_cell(c['mode'])} | {md_cell(c['status'])} | "
            f"{'yes' if c['required'] else 'no'} | {md_cell(c.get('detail', ''))} |"
        )
else:
    md.append("- None")
md.append("")
md.append("## Tool versions and environment")
md.append("")
md.append("| Key | Value |")
md.append("| --- | --- |")
for key in sorted(environment):
    value = environment[key]
    if isinstance(value, list):
        value = ", ".join(str(x) for x in value)
    md.append(f"| {md_cell(key)} | {md_cell(value if value != '' else '(unset)')} |")
md.append("")
md.append("## Acceptance report metadata")
md.append("")
if acceptance_report_summaries:
    md.append("| Report | Generated | Matrix entries | Results |")
    md.append("| --- | --- | ---: | ---: |")
    for summary in acceptance_report_summaries:
        md.append(
            f"| {md_cell(summary['path'])} | {md_cell(summary['generated_at'])} | "
            f"{summary['matrix_size']} | {summary['result_count']} |"
        )
else:
    md.append("- None supplied")
md.append("")
if matrix:
    at_rows = {}
    for r in results_sorted:
        for at in r.get("ats", []):
            bucket = at_rows.setdefault(at, {})
            bucket[r["status"]] = bucket.get(r["status"], 0) + 1
    md.append("### Acceptance traceability coverage")
    md.append("")
    md.append("| AT | Scenario | Result status summary |")
    md.append("| --- | --- | --- |")
    for entry in matrix:
        bucket = at_rows.get(entry["at"], {})
        summary = ", ".join(f"{k}={bucket[k]}" for k in sorted(bucket)) or "not present"
        md.append(f"| {entry['at']} | {md_cell(entry['scenario'])} | {md_cell(summary)} |")
    md.append("")
md.append("## Test results")
md.append("")
if results_sorted:
    md.append("| Stream | Package | Test | Mode | AT | Status | Required | Optional | Reason |")
    md.append("| --- | --- | --- | --- | --- | --- | --- | --- | --- |")
    for r in results_sorted:
        md.append(
            f"| {md_cell(r.get('stream', ''))} | {md_cell(r.get('package', ''))} | "
            f"{md_cell(r.get('test', ''))} | {md_cell(r['mode'])} | "
            f"{md_cell(','.join(r.get('ats', [])))} | {md_cell(r['status'])} | "
            f"{'yes' if r.get('required') else 'no'} | {'yes' if r.get('optional') else 'no'} | "
            f"{md_cell(r.get('reason', ''))} |"
        )
else:
    md.append("- None supplied")
md.append("")
md.append("## Unverified environment cells")
md.append("")
unverified = [c for c in env_cells_sorted if c["status"] != "passed"]
if unverified:
    for cell in unverified:
        md.append(f"- {cell['id']}: {cell['status']} ({cell['detail'] or 'not verified'})")
else:
    md.append("- None")
md.append("")

os.makedirs(out_dir, exist_ok=True)
json_path = os.path.join(out_dir, "release-report.json")
md_path = os.path.join(out_dir, "release-report.md")
with open(json_path, "w", encoding="utf-8") as fh:
    json.dump(report, fh, indent=2, sort_keys=True)
    fh.write("\n")
with open(md_path, "w", encoding="utf-8") as fh:
    fh.write("\n".join(md))

print(f"release-report: {overall_status.upper()} ({md_path}, {json_path})")
if problems:
    for problem in problems:
        print(f"release-report: problem: {problem}", file=sys.stderr)
    sys.exit(1)
sys.exit(0)
PY
