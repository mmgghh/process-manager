# process-manager 2.0.0 Release Notes

- **Release version:** `2.0.0` (pending release; no tag or publication yet)
- **Date:** 2026-12-23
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
No release artifacts, tag, or publication have been produced yet.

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

Default unprivileged verification run for this Task 12 documentation change
(Go `go1.26.0 linux/amd64`; no live sudo, Docker mutation, action mutation,
capture, or stress gate was run; no tag or publication):

- `gofmt -l .` — PASS (empty output).
- `go vet ./...` — PASS (clean exit 0).
- `make test` — PASS (all packages ok; `go test ./...`).
- `make race` — PASS (all packages ok; `go test -race ./...`).
- `bash scripts/tests/docs_test.sh` — PASS (`docs_test: ALL PASS`, including
  groff render check and built-binary consistency check after build test).
- `bash scripts/tests/licenses_test.sh` — PASS (`licenses_test: ALL PASS`,
  9 modules).
- `bash scripts/tests/build_test.sh` — PASS (static `dist/process-manager` and
  `dist/process-manager-helper` built with `CGO_ENABLED=0 -trimpath`; exit 0).
- `bash scripts/acceptance.sh` default fixture mode — PASS (`mode=fixture (no
  live opt-ins requested)`, all packages ok, no required skips).

### Explicitly unverified live gates and environments

The following are opt-in live gates and were **not** exercised in this
workspace verification; they remain unverified until an authorized live run
records them:

- `PM_TEST_HELPER_ACTIONS=1` with `PM_HELPER_PATH` and
  `scripts/tests/helper-actions-smoke.sh` (real root helper action scope over
  sudo; requires privileged/controlled-sudo authorization).
- `PM_TEST_ACTIONS=1` (ordinary-user live process stop and unmanaged restart).
- Docker container restart under `PM_TEST_DOCKER_MODE` and
  `PM_TEST_DOCKER_HOST` (live Docker mutation; rootless/standard modes).
- `PM_TEST_HELPER=1` with `PM_HELPER_PATH` (verified byte-for-byte against
  the installed `/usr/libexec/process-manager/helper`) and
  `scripts/tests/helper-smoke.sh` (real helper over protocol v2 through the
  installed sudoers-authorized path).
- `PM_TEST_CAPTURE=1` (live `bpftrace` capture through the helper).
- `PM_TEST_STRESS=1` and `PM_TEST_HOST=1`.
- Live helper-smoke/helper-actions-smoke privileged execution, Debian package
  build/smoke, per-user installer, and all remote GitHub/self-hosted CI
  workflow cells.

Default fixture tests and documentation checks cover the action planner,
confirmation flow (including separate SIGKILL confirmation), fake-launcher
protocol v2 one-shot action scope, fake helper/unit/container restarters, and
the shell-free unmanaged restart state machine without sudo, Docker mutation,
or root setup. Any live environment not exercised above is unverified and must
not be claimed as passed; see the release report template for recording rules.
