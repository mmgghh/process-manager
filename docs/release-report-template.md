# Release Report Template and Contract

This document defines the release-report contract for AT20. CI jobs and local
release runs generate `release-report.md` and `release-report.json` with
`scripts/release-report.sh`; those files are uploaded as CI artifacts and
summarized in release notes. A report is never replaced by an implicit pass:
fixture, live, elevated, skipped, missing, failed, and unverified evidence are
reported separately, and any required test/check/mode/environment that is
missing, skipped, unverified, or failed makes the script exit nonzero.

## Usage

```sh
bash scripts/release-report.sh \
  --out-dir artifacts/release-report \
  --profile fixture \
  --stream "unit=artifacts/unit-tests.json" \
  --metadata "artifacts/live-docker/metadata.json" \
  --acceptance-report "acceptance-report.json" \
  --environment "job=quality" \
  --mode-assertion "standard-docker=passed" \
  --env-combo "ubuntu-standard-docker=passed" \
  --command "unit-tests=passed:fixture" \
  --require-test TestAcceptanceMatrixMapsAT01ToAT20 \
  --require-command unit-tests \
  --require-mode standard-docker \
  --require-env-combo ubuntu-standard-docker
```

`python3` is required to parse `go test -json` streams and metadata. The
script writes `release-report.md` and `release-report.json` for every valid
invocation, including failed evidence, and prints a short status line plus
problems on stderr. Exit status is `0` only when there are no problems; usage
or missing interpreter errors exit `2`.

### Options

| Option | Meaning |
| --- | --- |
| `--out-dir DIR` | Output directory for `release-report.md`/`release-report.json` (default `release-report`). |
| `--profile NAME` | Add required tests/commands/modes/environments for a CI profile; repeatable. |
| `--stream [LABEL=]FILE` | Read a `go test -json` stream; repeatable. Missing/malformed/empty streams are reported as problems. |
| `--metadata FILE` | Read CI metadata JSON (see below); repeatable. |
| `--acceptance-report FILE` | Read `tests/acceptance/report.go`-style report JSON (`generated_at`, `matrix`, `results`, `counts`); repeatable. |
| `--environment KEY=VALUE` | Override/add a tool-version or environment label. |
| `--command NAME=STATUS[:MODE]` | Record a command/check result (`passed`, `failed`, `skipped`, GitHub `success`/`failure` accepted); `MODE` defaults to `fixture`. |
| `--mode-assertion NAME=STATUS[:DETAIL]` | Record an engine/privilege mode assertion. Any non-passed assertion fails the report. |
| `--env-combo ID=STATUS[:DETAIL]` | Record an environment combination status. Failed combinations fail; unverified/skipped cells remain visible. |
| `--require-test NAME` | Require a Go test name (top-level or `package/test`) to be present and passed; repeatable. |
| `--require-command NAME` | Require a command/check to be present and passed; repeatable. |
| `--require-mode NAME` | Require a mode assertion to be present and passed; repeatable. |
| `--require-env-combo ID` | Require an environment combination to be present and passed; repeatable. |

### Profiles

Profiles add required gates without changing the underlying evidence:

| Profile | Required evidence |
| --- | --- |
| `fixture` | All fixture-mode primary tests from `tests/acceptance/report.go` AT01–AT20 matrix. |
| `fuzz` | `FuzzProcStat`, `FuzzProcCmdline`, `FuzzNetlinkParse`, `FuzzRedactURL`, `FuzzEnvelope`, `FuzzCaptureParser`, `FuzzSanitizeDisplay` tests and matching `fuzz-*` commands. |
| `security` | `govulncheck` command. |
| `package` | Commands `offline-build`, `build-deb`, `lintian`, `deb-smoke`, `user-install`, `cleanup`; environment `debian13-package`. |
| `standard-docker` | Test `TestDockerLiveModeAssertionsWorkloadAndCleanup`; commands `mode-assertion`, `docker-image`, `acceptance`, `container-cleanup`; mode `standard-docker`; environment `ubuntu-standard-docker`. |
| `debian13-standard-docker` | Same live Docker tests/commands/mode, requiring environment `debian13-standard-docker`. |
| `rootless-docker` | Test `TestDockerLiveModeAssertionsWorkloadAndCleanup`; commands `mode-assertion`, `docker-image`, `acceptance`, `container-cleanup`; mode `rootless-docker`; environment `debian13-rootless-docker`. |
| `live-helper` | Tests `TestLiveHelperPackageSudoersAndDenial` and `TestLiveHelperApprovalRefreshRejectionAndCleanup`; command `acceptance`; environment `debian13-helper-live`. |
| `live-capture` | Tests `TestLiveCaptureScopesShortFlowsAndFilters`, `TestLiveCaptureDefaultEarlyStopTimeoutAndTargetExit`, `TestLiveCaptureDeniedAndDropsDistinction`; command `acceptance`; environment `debian13-live-capture`. |

### Skip and missing discipline

- Any failed test or command is a problem, even if it was not explicitly
  listed as required.
- A required test/command/mode/environment missing from the supplied evidence
  is recorded as `missing` and fails the report.
- A required test skipped/not passed fails the report.
- The eight known optional live gates (`TestLiveHostProcessAndSocketOracle`,
  `TestDockerLiveModeAssertionsWorkloadAndCleanup`,
  `TestLiveHelperPackageSudoersAndDenial`,
  `TestLiveHelperApprovalRefreshRejectionAndCleanup`,
  `TestLiveCaptureScopesShortFlowsAndFilters`,
  `TestLiveCaptureDefaultEarlyStopTimeoutAndTargetExit`,
  `TestLiveCaptureDeniedAndDropsDistinction`,
  `TestLiveStress5000ProcessesAndThreads`) may skip when not requested. They
  are still listed under skipped/optional coverage and never counted as
  passed. Any unexpected non-live skip fails the report.
- Any mode assertion whose status is not `passed` fails the report.
- Any environment combination marked `failed` fails the report. Unverified cells
  are always listed; a cell becomes a problem only when required, except
  explicit failures.
- Lifecycle action live gates are explicit opt-ins:
  `PM_TEST_ACTIONS=1` (ordinary-user local process stop and unmanaged restart),
  `PM_TEST_HELPER_ACTIONS=1` with `PM_HELPER_PATH` pointing at the built helper
  (verified to identify `process-manager-helper` and match the installed
  `/usr/libexec/process-manager/helper` byte-for-byte; one-shot helper action
  scope checks invoke the installed path through the exact no-argument sudoers
  rule and are also exercised by `scripts/tests/helper-actions-smoke.sh`), and
  the Docker container restart
  check under `PM_TEST_DOCKER_MODE`/`PM_TEST_DOCKER_HOST`. When a gate is
  requested and its prerequisites are missing or mismatched, it fails with a
  concrete prerequisite error instead of skipping. Standard Docker helper
  container restart does not require the unprivileged operator session to read
  root-owned container cgroup/netns entries: the root helper resolves and pins
  those fields from its privileged procfs/Docker state at action-scope open
  (rejecting supplied mismatches and failing concretely if unresolved), and
  revalidates them before the fixed restart POST. Default fixture runs never
  invoke live action mutations, sudo, or Docker mutation.

## CI metadata schema

`scripts/ci-live-docker.sh` and `scripts/ci-package.sh` write metadata JSON
consumed with `--metadata`. `scripts/acceptance.sh` metadata
(`PM_ACCEPTANCE_METADATA_OUT`) is also accepted for environment labeling and
records the `actions` (`PM_TEST_ACTIONS=1`) and `helper_actions`
(`PM_TEST_HELPER_ACTIONS=1`) gate flags.

```json
{
  "schema_version": 1,
  "generated_at": "2026-12-23T00:00:00Z",
  "job": "ci-live-docker",
  "run_id": "ci-...",
  "docker_mode": "standard",
  "docker_host": "unix:///var/run/docker.sock",
  "environment": {
    "runner": "ubuntu-latest",
    "docker_mode": "standard",
    "docker_socket": "/var/run/docker.sock"
  },
  "mode_assertions": [
    {"name": "standard-docker", "status": "passed", "detail": "SecurityOptions indicates standard"}
  ],
  "commands": [
    {"name": "acceptance", "status": "passed", "mode": "live_docker", "required": true, "detail": "scripts/acceptance.sh exit 0"}
  ],
  "environments": [
    {"id": "ubuntu-standard-docker", "status": "passed", "detail": "mode=standard asserted=passed; ..."}
  ]
}
```

`tests/acceptance/report.go` metadata accepted by `--acceptance-report` uses
its existing fields (`generated_at`, `matrix`, `results`, `counts`). Each
result requires `at`, `test`, `mode`, `status`, and `required`; a required
result whose status is not `passed` fails the release report.

## JSON output schema

`release-report.json` contains:

- `schema_version`, `generated_at`, `overall_status`
  (`passed`/`failed`), `out_dir`, `profiles`, `problems`.
- `counts`: test result counts (`passed`, `failed`, `skipped`, `missing`,
  `unverified`), mode coverage counts (`fixture_*`, `live_*`, `elevated_*`,
  `package_*`), required counts (`required_total`, `required_passed`,
  `required_failed`, `required_missing`, `required_skipped`,
  `optional_skipped`, `unexpected_skipped`), command counts
  (`commands_*`), mode assertion counts (`mode_assertions_*`), and environment
  counts (`environments_passed`, `environments_failed`,
  `environments_unverified`, `environments_skipped`, `environments_missing`).
- `coverage`: fixture/live/elevated/package status buckets plus a `skipped`
  list with required/optional flags and reasons.
- `results`: per-test evidence with `package`, `test`, `mode`, `status`,
  `required`, `optional`, `reason`, `ats`, `stream`, and `source`.
- `commands`, `mode_assertions`, `environments`: structured check results.
  Environment cells include built-in known combinations with `unverified`
  defaults when not run.
- `environment`: detected/overridden versions and labels (kernel, OS, Go,
  `go_minimum` from `go.mod`, `/usr/bin/bpftrace`, Docker mode/version/socket,
  govulncheck, shellcheck, git commit/dirty, plus CI labels).
- `required`: required test/command/mode/environment lists and missing tests.
- `acceptance`: parsed `tests/acceptance/report.go` matrix plus summaries of
  supplied acceptance report files.

`release-report.md` mirrors this with summary counts, problems, fixture/live/
elevated/package coverage, skipped evidence, environment combinations, mode
assertions, commands, tool versions, acceptance metadata, test results, and
unverified environment cells.

## Environment combinations

Built-in cells are always listed; cells not supplied by the current evidence
set are marked `unverified`:

| Cell ID | Combination | Verification source |
| --- | --- | --- |
| `ubuntu-fixture` | Ubuntu GitHub-hosted default/fixture/race/fuzz/security CI | `ci.yml` quality/race/fuzz/security jobs |
| `debian13-package` | Debian 13 package build + install/PTY/purge + per-user installer | `ci.yml`/`package.yml` Debian 13 container job, `scripts/ci-package.sh` |
| `ubuntu-standard-docker` | Ubuntu GitHub-hosted + standard Docker live mode assertion/lookup/restart action | `live-docker.yml` `standard-docker` |
| `debian13-rootless-docker` | Debian 13 VM/self-hosted + rootless Docker mode assertion, lookup, local restart action, capture | `live-docker.yml` `rootless-docker` |
| `debian13-helper-live` | Debian 13 VM + real helper via controlled sudo and helper action scope smoke | `live-docker.yml` `debian13-helper-live` / rootless job, `scripts/tests/helper-actions-smoke.sh` |
| `debian13-live-capture` | Debian 13 VM + live bpftrace capture via real helper | `live-docker.yml` `rootless-docker` |
| `debian13-standard-docker` | Exact Debian 13 + standard Docker | Optional `live-docker.yml` job when `vars.ENABLE_DEBIAN13_STANDARD_DOCKER == 'true'` and a matching runner exists |

Two additional opt-in action cells are recorded when evidence is supplied
(for example with `--env-combo` or metadata); they remain unverified otherwise:

- `debian13-actions-local`: Debian 13 ordinary-user local action gate
  (`PM_TEST_ACTIONS=1`), from opt-in `scripts/acceptance.sh` local action gate
  evidence.
- `debian13-helper-actions`: Debian 13 built helper (`PM_HELPER_PATH` verified
  identical to installed `/usr/libexec/process-manager/helper`) with controlled
  sudo (`PM_TEST_HELPER_ACTIONS=1`), from opt-in `scripts/acceptance.sh` or
  `scripts/tests/helper-actions-smoke.sh` evidence.

The exact Debian 13 + standard Docker combination remains **unverified** unless
that optional runner is enabled and the job record is present in the release
evidence. Standard Docker on GitHub-hosted Ubuntu and Debian 13 rootless Docker
are separate cells and must not be used to imply the other combination passed.

## Release-report template

Use this scaffold when publishing a release summary; fill values from
`release-report.json`/`.md` and uploaded CI artifacts:

```markdown
# Release Report — process-manager <version>

- Generated: <generated_at>
- Overall status: PASS | FAIL
- Source reports: <workflow run URLs or artifact names>

## Required gates
- Fixture/unit/race/fuzz/security CI: <counts/status>
- Debian 13 package + per-user installer (AT18): <status/counts>
- Standard Docker live CI (AT19): <status/counts>
- Debian 13 rootless Docker live CI (AT19): <status/counts>
- Real helper via controlled sudo (AT14): <passed/skipped/unverified counts>
- Local action gate (`PM_TEST_ACTIONS=1`): <passed/failed/unverified counts>
- Helper action gate (`PM_TEST_HELPER_ACTIONS=1`, `helper-actions-smoke.sh`): <passed/failed/unverified counts>
- Live capture (AT15–AT17): <passed/skipped/unverified counts>
- Missing/skipped required evidence: <none | list; any non-none must fail>

## Coverage counts
- Fixture: <passed>/<failed>/<skipped>/<missing>
- Live: <passed>/<failed>/<skipped>
- Elevated: <passed>/<failed>/<skipped>
- Package: <passed>/<failed>/<skipped>
- Optional skips (listed, never counted as passes): <list>

## Environment combinations
| Combination | Status | Detail |
| --- | --- | --- |
| ubuntu-fixture | ... | ... |
| debian13-package | ... | ... |
| ubuntu-standard-docker | ... | ... |
| debian13-rootless-docker | ... | ... |
| debian13-helper-live | ... | ... |
| debian13-actions-local | unverified/passed/failed | ... |
| debian13-helper-actions | unverified/passed/failed | ... |
| debian13-live-capture | ... | ... |
| debian13-standard-docker | unverified/passed/failed | ... |

## Versions
- Kernel/OS: <kernel; os>
- Go: <detected Go; go.mod minimum>
- bpftrace: <version or unavailable>
- Docker: <mode; version; socket>
- Other tools/commit: <govulncheck; shellcheck; git commit/dirty>

## Unverified combinations and limitations
- <list every cell not passed, including exact Debian 13 + standard Docker if no
  matching runner was available>
- <manual terminal matrix cells if not yet verified for this release>

## Problems
- <none | exact release-report problems; a non-empty list blocks release>
```

## Unverified environments in this workspace

The local Task 22 validation environment could not push branches or trigger
remote GitHub Actions. Therefore the following CI environments are implemented
and locally validated by workflow parsing/stubbed scripts, but are **unverified**
until actually run:

- GitHub-hosted Ubuntu standard Docker job (`ubuntu-standard-docker`, AT19
  standard Docker lookup). An isolated standard Docker 29.10.1 engine was
  verified locally on Debian 13 during Task 22 and is reported separately as
  `debian13-standard-docker`; it does not replace the hosted Ubuntu cell.
- Any GitHub-hosted runner job (`ubuntu-fixture`, per-user, race, fuzz,
  security, Debian 13 container package job) as an actual remote run.
- Debian 13 self-hosted/VM rootless Docker job (`debian13-rootless-docker`),
  including live rootless capture and helper checks, as a remote CI run (the
  equivalent local Debian 13 host evidence is recorded separately in the Task
  22 report).
- Debian 13 self-hosted/VM controlled-sudo real helper job
  (`debian13-helper-live`), as a remote CI run.
- Exact Debian 13 + standard Docker combination
  (`debian13-standard-docker`), since the optional remote job requires a
  matching runner and repository variable. Task 22 executed this combination
  locally with an isolated temporary rootful daemon and records the local cell
  detail; remote CI remains unverified until the workflow artifact exists.
- Exact Debian 13 + standard Docker unprivileged container-scope approval/capture
  was not verified: standard rootful container processes are root-owned and
  their `/proc/<pid>/ns/net` is normally unreadable to an ordinary user.

Local evidence from Task 20/Task 22 (Debian 13 host rootless Docker, isolated
standard Docker, real helper, capture, stress, fixture/package suites) is
recorded in `docs/local_docs/` and release artifacts; it is not a substitute
for remote CI cells above. Do not mark any remote CI cell passed without a
corresponding CI report artifact.
