# AGENTS.md

## Project
- `process-manager` is a read-only Debian 13 terminal inspector for local processes, TCP/UDP sockets, Docker port mappings, and proxy indicators. v1 covers one local host via local terminal or SSH; no remote hosts, Kubernetes APIs, persistent daemon, or persisted capture/history data.
- The TUI must remain usable unprivileged. Elevated access is optional, administrator-approved, scoped per view, and limited to restricted reads and bounded metadata-only capture.

## Stack and architecture
- Go 1.26.0+ and upstream `github.com/gdamore/tcell/v3 v3.6.0` (no tcell v2). Target Debian 13 (trixie), Linux 6.12 LTS, cgroup v2. Debian 13 main's Go 1.24 and tcell v2.7.4 do not meet this stack; source builds and CI need Go 1.26+ from backports or the official toolchain.
- `cmd/process-manager` is the unprivileged TUI. `cmd/process-manager-helper` is the separately packaged root-only helper, installed at `/usr/libexec/process-manager/helper` and launched with no arguments over stdin/stdout. It is not setuid, has no daemon or listening socket, and owns one immutable typed scope per session.
- Package boundaries: `internal/model` for shared domain types, typed outcomes, and identities; collectors in `internal/procfs`, `internal/systemd`, `internal/sockets`, `internal/docker`, `internal/proxy`; async coordination in `internal/collector`; UI in `internal/tui`; protocol/client/launcher in `internal/access`; root server and capture supervisor in `internal/helper`; provider contract in `internal/capture`; acceptance in `tests/acceptance`; packaging in `debian/`, `packaging/`, `scripts/`.
- TUI collectors read procfs directly, query `NETLINK_SOCK_DIAG` via `golang.org/x/sys/unix`, systemd over D-Bus, and Docker through GET-only Engine HTTP over Unix sockets (no Docker SDK/CLI, config/context files, or TCP). Never shell out to `ps`, `procs`, `ss`, `systemctl`, `docker`, or `iproute2` in product code; they are test oracles only.
- Capture is gated by Task 3 and `docs/adr/0001-capture-backend.md`. `bpftrace` is the primary candidate; do not productize capture until the live contract passes or a fallback design is explicitly approved. Product capture uses fixed scripts with validated numeric parameters, `/usr/bin/bpftrace` (not `PATH`), no `--unsafe`, and bounded, reaped process groups.

## Commands
Run from the repository root. Go 1.26+ is required; default commands must work as an ordinary user without sudo, Docker, or root-only setup. These targets are planned and will be added as implementation lands.

- Build: `make build` produces static `dist/process-manager`. Make targets: `build`, `test`, `race`, `lint`, `vendor`, `package`, `clean`.
- Default suite: `make test` or `go test ./...`. Focused package: `go test ./internal/procfs`. Single test: `go test ./internal/procfs -run TestFirstCPUSampleIsWaiting`.
- Race suite: `make race` or `go test -race ./...`; run it for collector, TUI, access, and helper concurrency changes.
- Static checks: `gofmt -l .`, `go vet ./...`, `make lint`; release gate also runs `govulncheck ./...`.
- Fuzz example: `go test -fuzz=FuzzNetlinkParse -run=^$ ./internal/sockets`. Required targets: `FuzzProcStat`, `FuzzProcCmdline`, `FuzzNetlinkParse`, `FuzzRedactURL`, `FuzzEnvelope`, `FuzzCaptureParser`, `FuzzSanitizeDisplay`.
- Acceptance: `scripts/acceptance.sh` runs default fixture mode; live opt-ins use `PM_TEST_DOCKER_MODE`, `PM_TEST_DOCKER_HOST`, `PM_TEST_HELPER`, `PM_TEST_CAPTURE`, `PM_TEST_STRESS`. Required live gates fail on missing or mismatched environments, never skip.
- Packaging: `scripts/build-deb.sh`, `scripts/tests/deb-smoke.sh`, `scripts/tests/user-install_test.sh`, `make package-user`. Release packaging uses vendored modules and offline flags (`GOFLAGS=-mod=vendor`, `GOTOOLCHAIN=local`, `GOPROXY=off`).
- Definition of done for implementation tasks: add failing tests first, verify the focused failure, implement minimally, then rerun focused tests, the default suite, relevant `-race` tests, and clean `gofmt`/`vet` before handoff.

## Conventions and invariants
- Suggestions to improve AGENTS.md are always welcome.
- `debian-process-inspector-implementation-plan.md` is authoritative for current stack, architecture, contracts, task order, and release gates. The draft remains normative for scope R1–R13, field semantics, AT01–AT20, and later-release design; its "Proposed stack", "Planned components", and "Implementation tasks" are superseded.
- v1 is strictly read-only: no signals/stop/restart, ptrace attach, writes to inspected processes, Docker mutations, or packet-payload capture.
- Every collector returns a value plus typed state/reason (`Measured`, `Waiting`, `Stale`, `Denied`, `Unavailable`, `Exited`, `Incomplete`). A zero/empty result never represents missing, denied, stale, or failed data. `ProcessID{BootID, PID, StartTicks}` is the continuity key; stale process/view/generation results must never update current rows.
- Treat process-, socket-, Docker-, and proxy-supplied strings as untrusted display data. Sanitize C0/C1 controls, ESC, newlines, and bidi overrides before rendering. Never log, persist, or put raw argv, environment values, labels, or terminal bytes in error messages; proxy credentials never reach the screen, helper wire response, or logs.
- Keep argv hidden in details until `v`; re-hide it on target change. Never pass untrusted strings to terminal title, notifications, or clipboard. Missing/restricted/stale fields keep explicit text labels; respect `NO_COLOR`.
- Helper launcher suspends the TUI, runs `sudo -v`, then `sudo -n -- /usr/libexec/process-manager/helper` with empty argv. Wire protocol is stdin/stdout only; limits are 64 KiB request, 1 MiB response, 16 KiB stream event; unknown fields are rejected; only allowlisted methods are accepted; session TTL is 30 minutes with a 60-second idle timeout and cleanup on EOF/close/expiry. Never add shell, arbitrary-path, signal, or write methods.
- Default tests require no sudo, network fetches, Docker mutation, or root setup. Live Docker, real-helper, live-capture, and stress checks are explicit opt-ins, and required gates fail rather than skip.
- Builds are static (`CGO_ENABLED=0`, `-trimpath`) with no runtime dependency on Go, Docker CLI, procps, or iproute2. Release builds use Go 1.26+ and vendored modules.
- Keep `dist/` and `vendor/` out of normal commits. Original code is MIT; review dependency and BPF licenses before adding them, and ship `THIRD_PARTY_NOTICES.md` plus Debian `copyright` when packaging.

## Gotchas
- Task numbers differ between documents: current plan Task 1 covers repository bootstrap and Task 3 is capture feasibility; draft Task 1 was capture feasibility. Check which document a task reference comes from.
- Debian 13's packaged Go 1.24 and tcell v2.7.4 cannot build this project; do not downgrade tcell or add a v2 compatibility path.
- Rootless Docker host networking uses the RootlessKit namespace, not the host namespace; host socket enumeration will not show those listeners. Published rootless ports may be owned by a host forwarder, so show mappings and attribution limits rather than inferring ownership.

## References
Local-only reference documents (ignored by Git and not part of the published repository):

- `docs/local_docs/debian-process-inspector-implementation-plan.md` — authoritative implementation plan: constraints, architecture/contracts, helper protocol, TUI/keymap, phase tasks, acceptance traceability, and release gates. Read before changing scope or implementation.
- `docs/local_docs/debian-process-inspector-implementation-plan-draft.md` — normative product requirements R1–R13, field semantics, AT01–AT20 acceptance matrix, and deferred stop/restart design.
