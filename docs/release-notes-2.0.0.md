# process-manager 2.0.0 Release Notes

- **Release version:** `2.0.0`, published as GitHub release `v2.0.0` with Debian
  packages and per-user tarball attached (not a signed release)
- **Date:** 2026-12-24
- **Target:** Debian 13 (trixie), Linux 6.12 LTS, cgroup v2, one local host
- **Build toolchain:** Go `1.26.0+` minimum; release artifacts should use the
  patched Go `1.26.12` toolchain as in 1.0.0.
- **UI library:** `github.com/gdamore/tcell/v3 v3.6.0`
- **Helper wire protocol:** `v2` (matching `process-manager` and
  `process-manager-helper` packages required; version mismatches fail closed)
- **Capture backend:** `/usr/bin/bpftrace`, exact tested version
  `bpftrace v0.23.2` (Debian `0.23.2-1`), no `--unsafe`, fixed embedded
  scripts, metadata only, byte scope `socket_app_bytes`.

This release extends the read-only inspection tool with explicitly confirmed,
one-shot lifecycle actions. Inspection and collection remain read-only by
default; no action runs without the `x` action modal and explicit confirmation.
Release assets (the Debian `.deb` pair and per-user tarball) are built from the
final tagged commit and attached to GitHub release `v2.0.0`.
It is not a signed release. Local build artifacts are under ignored `dist/`.

## What is included

- **Confirmed lifecycle action modal (`x`):** available in the Processes lens
  and container detail overlay. It names the exact pinned target identity,
  offers only typed-plan actions, shows fixed elevation and warnings, blocks
  navigation while executing, and rejects target identity/state changes before
  execution without sending anything. Results are typed and retained in memory
  only.
- **Allowlisted process signals:** `TERM` (default), `HUP`, `INT`, and `KILL`
  only; numeric values and other names are rejected. Process identity is pinned
  by boot ID, PID, kernel start ticks, effective UID, and pidfd and revalidated
  before one signal is sent. `SIGKILL` requires a separate second explicit
  confirmation warning that it cannot be caught.
- **Local vs helper elevation:** same-UID process signals, user-manager service
  restarts, rootless Docker container restarts, and unmanaged restarts run
  locally under the operator account. Other-UID signals, system-manager service
  restarts, and standard/system Docker container restarts use helper elevation
  through a fresh one-shot action scope. There is no automatic retry and no
  automatic escalation from local to helper elevation.
- **Helper action scope and protocol v2:** immutable one-shot action scope with
  absolute 2-minute TTL, 15-second idle timeout, only `action.execute`, `ping`,
  and `close`, no action parameters, and session close/descriptor release after
  one typed result. Read/capture scopes reject `action.execute`; action scopes
  reject read/capture methods. Read/capture scopes retain 30-minute TTL,
  60-second idle timeout, 5-second heartbeat, 64 KiB request / 1 MiB response /
  16 KiB stream event limits, 4 concurrent requests, and 32 requests/s burst.
  Wire protocol v2 mismatches fail closed.
- **Systemd service restart:** offered only for a confirmed `.service` owner
  whose `MainPID` matches the pinned process. User-manager services restart
  locally; system-manager services restart through a helper scope pinned to the
  system manager, revalidating unit ownership and main process/pidfd and
  calling fixed `RestartUnit("replace")` with bounded replacement observation.
  Slices, scopes, non-owner members, and cgroup-fallback membership are not
  offered.
- **Isolated Docker container restart:** requires full 64-hex container ID,
  `StartedAt`, and init process identity over an exact non-symlink Unix engine
  socket (path/device/inode/mode revalidated), plus cgroup ID and network
  namespace inode. Local rootless restarts pin all fields in the operator
  session; standard/system helper restarts resolve unreadable root-only
  cgroup/netns fields from privileged procfs/Docker state at action-scope open,
  reject supplied mismatches, and revalidate before mutation. The isolated
  action client shares no state with the GET-only browsing client, refuses
  redirects and proxies, never reads Docker config/context files, validates
  fresh inspect, sends only fixed
  `POST /containers/<id>/restart?t=10` (fixed 10-second stop grace) with a
  restart timeout covering that grace plus margin, and polls bounded fresh
  inspect for a replacement. Rootless restarts locally; standard/system
  requires helper elevation. Warnings state that container
  restart stops all processes in the container and that affecting a container
  main process affects its container/PID namespace.
- **Shell-free unmanaged restart:** offered only for an operator-owned process
  that is neither a confirmed systemd service owner nor a container main
  process, and always local under the operator account/environment (never the
  helper, never a shell). Requires absolute executable and working directory;
  arguments are parsed without expansion, globbing, pipes, redirection, command
  substitution, or shell interpolation (quotes and backslash escapes are
  literal data; limits 64 args / 4096 bytes per arg / 32 KiB total). Sends only
  `SIGTERM` (no KILL escalation), cancellation before stop sends nothing,
  cancellation after stop prevents launch, and launch occurs only after the
  original process is confirmed exited. The replacement runs directly in its
  own session with null stdio and **survives TUI exit**; it is not reaped or
  killed by the app after launch (reaped while the app runs and its observed
  identity stored in memory).
- **Security boundary documentation:** users permitted to run the root helper
  can submit any allowlisted scope, including action scopes, directly through
  the exact no-argument sudoers rule; sudoers membership is the
  authorization boundary. TUI confirmations, including the separate SIGKILL confirmation,
  are accident prevention, not a security boundary. Action requests, results,
  unmanaged arguments, target identities, argv, environment values, proxy
  credentials, labels, and action history are never logged or persisted;
  results/history are memory-only and there is no action history file, audit
  log, or export.
- **Troubleshooting:** README documents action failure labels/guidance for
  `helper unavailable`, `denied`, `process already exited`, `identity changed`,
  `replacement not observed`, and `original still running; replacement not
  started`; no failure is retried or escalated automatically.

## Upgrade and compatibility notes

- **Protocol bump:** helper wire protocol is now v2. Install matching versions
  of `process-manager` and `process-manager-helper`; mismatched versions fail
  closed with a protocol mismatch error. The installed sudoers rule
  (`/etc/sudoers.d/process-manager`) is unchanged and still authorizes only the
  exact no-argument helper path.
- **Scope change from 1.0.0:** README, security model, and man pages no longer
  state the v1 "never sends signals / no stop/restart" invariant as current
  behavior. v1 documentation is superseded by the v2 explicit-confirmation
  model; read-only inspection and the GET-only Docker browsing client are
  unchanged.
- **No persistence:** there is no action history file, export, log entry, or
  shell history write. Closing the action modal or app discards results;
  unmanaged replacement processes are the only launched children that outlive
  the TUI.

## Verification summary

Workspace verification recorded on 2026-12-24 on Debian 13 (trixie), Linux
`6.12.121+deb13-amd64`, Go `go1.26.0 linux/amd64`, as ordinary unprivileged
user `mohammad` (uid 1000).

Default and deterministic checks (no live sudo, helper, capture, or stress gate):

- `gofmt -l .` — PASS (empty output).
- `go vet ./...` — PASS (clean exit 0).
- `go test ./...` — PASS (all packages ok).
- `bash scripts/tests/docs_test.sh` — PASS (`docs_test: ALL PASS`).
- `go test -count=1 ./tests/acceptance -run TestAction -v` — PASS (all
  deterministic action planner/confirmation/result/helper-protocol fixtures and
  local/helper/Docker gate validation checks; opt-in live tests took only their
  fixture path because `PM_TEST_ACTIONS`, `PM_TEST_DOCKER_MODE`/`PM_TEST_DOCKER_HOST`,
  and `PM_TEST_HELPER_ACTIONS` were unset).

Live action gates exercised in this workspace (test-created disposable
resources only; no unrelated containers or processes were mutated):

- Local action gate:
  `PM_TEST_ACTIONS=1 go test -count=1 ./tests/acceptance -run '^TestActionLiveLocalStopAndUnmanagedRestart$' -v`
  — PASS (0.17s). Same-UID `TERM` stop of a disposable child and shell-free
  unmanaged restart with literal argv/cwd and no shell metacharacter execution
  passed; no leftover child processes remained after cleanup.
- Local action gate via acceptance script:
  `PM_TEST_ACTIONS=1 PM_ACCEPTANCE_METADATA_OUT=/tmp/opencode/task2/acceptance-actions-metadata.json bash scripts/acceptance.sh`
  — PASS (`mode=live requested=actions-local`; the temporary metadata file
  `/tmp/opencode/task2/acceptance-actions-metadata.json` recorded `actions:
  true`, `exit_status: 0`; unrequested live gates were reported as optional
  skips, not passes).
- Rootless Docker action gate:
  `PM_TEST_DOCKER_MODE=rootless PM_TEST_DOCKER_HOST=unix:///run/user/1000/docker.sock go test -count=1 ./tests/acceptance -run '^TestActionLiveDockerRestart$' -v`
  — PASS (11.39s). Docker CLI `29.10.1` rootless engine at
  `unix:///run/user/1000/docker.sock` (`SecurityOptions` included
  `name=rootless`) asserted mode through both Docker CLI and product client;
  local rootless restart of the test-created `python:3.12-slim` container
  produced a typed measured result with a new `StartedAt` and replacement init
  identity. The test used the pre-existing local `python:3.12-slim` image with
  `--pull=never` (no image pull occurred). The temporary container was removed
  and no leftover labelled containers or `pm-action-*` containers remained.
- Rootless Docker gate via acceptance script:
  `PM_TEST_DOCKER_MODE=rootless PM_TEST_DOCKER_HOST=unix:///run/user/1000/docker.sock PM_ACCEPTANCE_METADATA_OUT=/tmp/opencode/task2/acceptance-rootless-metadata.json bash scripts/acceptance.sh`
  — PASS (`mode=live requested=docker=rootless`; the temporary metadata file
  `/tmp/opencode/task2/acceptance-rootless-metadata.json` recorded
  `docker_mode: rootless`, `actions: false`, `exit_status: 0`).
  `TestDockerLiveModeAssertionsWorkloadAndCleanup` and
  `TestActionLiveDockerRestart` passed using the pre-existing local
  `python:3.12-slim` image with `--pull=never` (no image pull occurred);
  capture/helper/host/stress gates were reported as optional skips, never as
  passes, and that run left no leftover labelled containers.

### Debian package and per-user release artifact verification

Release packages and tarball are rebuilt from the final tagged `v2.0.0` commit.
Package checks recorded on 2026-12-24 (no system package installation or
`/etc/sudoers.d` change; only a read-only `sudo -n true` availability probe was
run and returned 0, with no state-changing or package-installing sudo command):

- `GO=/home/mohammad/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.linux-amd64/bin/go bash scripts/build-deb.sh`
  — PASS. Offline vendored static build (`GOFLAGS=-mod=vendor`,
  `GOTOOLCHAIN=local`, `GOPROXY=off`, `CGO_ENABLED=0`) produced
  `dist/process-manager_2.0.0_amd64.deb` and
  `dist/process-manager-helper_2.0.0_amd64.deb` (plus `.buildinfo` and
  `.changes`); temporary `vendor/` was removed and no parent-directory
  artifacts remained. Extracted binaries report `process-manager 2.0.0`,
  `process-manager-helper 2.0.0`, and `go: go1.26.12`.
- `lintian dist/process-manager_2.0.0_amd64.deb dist/process-manager-helper_2.0.0_amd64.deb`
  — PASS (no tags, exit 0). Fixed packaging defect found during verification:
  the initial 2.0.0 `debian/changelog` entry reused 1.0.0's date and triggered
  `E: latest-changelog-entry-without-new-date`; the 2.0.0 entry date is now
  2026-12-24 and `scripts/tests/docs_test.sh` asserts strictly increasing
  changelog dates.
- `dpkg-deb --info`, `--field`, `--contents`, and control extraction — PASS:
  both packages are version `2.0.0`, architecture `amd64`; main Recommends
  `process-manager-helper`; helper Depends `sudo`, Recommends
  `bpftrace (>= 0.23.2~)` and `process-manager`, and Suggests `docker.io` and
  `systemd`; no forbidden dependencies (`bpfcc-tools`, `nethogs`, `tcpdump`,
  `iproute2`, `procps`), maintainer scripts, setuid/setgid/sticky files,
  service/timer/socket units, or main-package conffiles; helper conffile is
  only `/etc/sudoers.d/process-manager` at mode `440 root:root`, and helper
  binary mode is `755 root:root`.
- Unprivileged extracted-package smoke (the non-install checks from
  `scripts/tests/deb-smoke.sh`) — PASS: `visudo -cf` validated the packaged
  sudoers conffile and it matches `debian/process-manager-helper.sudoers`
  byte-for-byte; main `--version`/`--help`, non-TTY exit `2` with terminal
  diagnostic, PTY launch/header/list/`q` exit; helper `--version` and
  non-root serving refusal (`requires root`).
- `bash scripts/tests/user-install_test.sh` — PASS (`user-install_test: ALL
  PASS`): shellcheck clean; `make package-user` tarball layout, normalized
  timestamps, `SHA256SUMS`, default-prefix install, PTY launch, idempotent
  reinstall, overwrite refusal/`--force`, `PREFIX` env, safe uninstall, and
  manifest traversal/absolute-path rejection. The Python PTY deadlines in
  `user-install_test.sh`, `deb-smoke.sh`, and `debian/tests/smoke` were raised
  from 12 s to 30 s after timeouts under concurrent host load (first snapshot
  observed at 1.6-5.3 s).
- `GO=/home/mohammad/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.12.linux-amd64/bin/go make package-user VERSION=2.0.0`
  — PASS; extracted tarball verified with `sha256sum -c SHA256SUMS` and its
  binary reports `process-manager 2.0.0` / `go: go1.26.12`.
- `bash scripts/tests/docs_test.sh` — PASS; `bash scripts/tests/licenses_test.sh`
  — PASS; `bash scripts/tests/build_test.sh` — PASS;
  `bash scripts/check-offline-build.sh` — PASS (vendored static build with
  empty module cache); `bash scripts/tests/release_report_test.sh` — PASS.
- `gofmt -l .` — PASS (empty); `go vet ./...` — PASS;
  `go test -count=1 ./...` — PASS with both Go `1.26.0` and Go `1.26.12`;
  `bash scripts/acceptance.sh` — PASS (`acceptance: mode=fixture`, no
  required skips; live gates not requested).

### Explicitly unverified live gates and environments

The following gates were **not** exercised in this workspace verification;
they remain unverified until an authorized live run records them:

- `PM_TEST_HELPER_ACTIONS=1` with `PM_HELPER_PATH` and
  `scripts/tests/helper-actions-smoke.sh` (real root helper one-shot action
  scope over sudo): unverified because
  `/usr/libexec/process-manager/helper` and `/etc/sudoers.d/process-manager`
  are absent here; no helper installation or sudoers change was performed.
- Standard/rootful Docker container restart
  (`PM_TEST_DOCKER_MODE=standard` with a standard Unix engine socket): unverified;
  only rootless Docker 29.10.1 over `unix:///run/user/1000/docker.sock` was
  exercised, and rootless results must not be used to claim standard/rootful
  Docker or root-only cgroup/netns helper identity resolution passed.
- `PM_TEST_HELPER=1` with `PM_HELPER_PATH` (verified byte-for-byte against
  the installed `/usr/libexec/process-manager/helper`) and
  `scripts/tests/helper-smoke.sh` (real helper over protocol v2 through the
  installed sudoers-authorized path).
- `PM_TEST_CAPTURE=1` (live `bpftrace` capture through the helper).
- `PM_TEST_STRESS=1` and `PM_TEST_HOST=1`.
- Privileged Debian package installation/smoke: `scripts/tests/deb-smoke.sh`
  (system `apt-get install` of both packages, installed PTY launch, root
  conffile checks, remove/reinstall/purge) and `debian/tests/smoke` against
  installed files were **not** run; only a read-only `sudo -n true`
  availability probe was run (returned 0), with no state-changing or
  package-installing sudo command and no `/etc/sudoers.d` changes. Required
  prerequisites for an authorized disposable-environment run: root or approved
  passwordless sudo, no existing or residual
  `process-manager`/`process-manager-helper` dpkg state, no existing
  `/etc/sudoers.d/process-manager`, and `apt-get`/`visudo`/`python3` available.
- Live helper-smoke/helper-actions-smoke privileged execution (installed root
  helper and sudoers-authorized path), and all remote GitHub/self-hosted CI
  workflow cells.

Default fixture tests and documentation checks cover the action planner,
confirmation flow (including separate SIGKILL confirmation), fake-launcher
protocol v2 one-shot action scope, fake helper/unit/container restarters, and
the shell-free unmanaged restart state machine without sudo, Docker mutation,
or root setup. Any live environment not exercised above is unverified and must
not be claimed as passed; see the release report template for recording rules.
