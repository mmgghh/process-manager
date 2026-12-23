# Performance and Hardening Evidence

This is the final Phase 7 (Tasks 20 and 22) evidence record. It separates
deterministic fixture/synthetic measurements from opt-in live-host,
live-capture/helper, and real-workload stress results; synthetic data is never
presented as real-host stress. Task 20 recorded the primary measurements; the
Task 22 release-candidate audit reran the gates on the final code/artifacts and
added an isolated standard-Docker live result; both are recorded below.

## Machine and toolchain

- Host: `mg1`, Debian GNU/Linux 13 (trixie) 13.8, kernel
  `6.12.121+deb13-amd64` (2026-12-06), x86_64
- CPU: Intel(R) Core(TM) i7-6500U CPU @ 2.50GHz, 4 logical CPUs (2 cores × 2 threads)
- Memory: 15 GiB RAM, no swap
- Go: `go1.26.0 linux/amd64` for Task 20 default/race/fuzz/benchmark/acceptance
  commands (`GOTOOLCHAIN=go1.26.0`); Task 22 re-verified the full gate set with
  both the minimum Go 1.26.0 and the patched Go 1.26.12 toolchain and built the
  final 1.0.0 release artifacts with Go 1.26.12 while keeping `go 1.26.0` as the
  `go.mod` minimum. `govulncheck` was run with `go1.26.12`; see
  [Vulnerability scan](#vulnerability-scan).
- UI library: `github.com/gdamore/tcell/v3 v3.6.0`
- Backend/tools: `/usr/bin/bpftrace` `bpftrace v0.23.2` (Debian `0.23.2-1`),
  rootless Docker `29.10.1` at `/run/user/1000/docker.sock`, `ps`/`ss` host
  oracles, `tcpdump 4.99.5` ground-truth oracle (ADR 0001 references), `cc` for
  live stress helpers
- Date measured: 2026-12-23

## Fixture and synthetic evidence

All commands below were rerun on the final code as an ordinary unprivileged user
without sudo, Docker, or root-only setup.

### Input-to-render budget (5,000 synthetic process rows)

Test: `TestNavigation5000RowsWithinBudget` in `internal/tui/perf_test.go`.
It synthesizes 5,000 process rows and drives 200 navigation key events
(up/down, `j`/`k`, PageUp/PageDown, Home/End), timing `App.Update` plus
`App.Render` into a 120×40 `Surface` for each event.

```sh
GOTOOLCHAIN=go1.26.0 go test -count=1 -run TestNavigation5000RowsWithinBudget -v ./internal/tui
GOTOOLCHAIN=go1.26.0 go test -count=1 -run TestNavigation5000RowsWithinBudget -count=5 ./internal/tui
```

Five runs passed:

- p95 event-to-rendered-frame: **0.59–1.01 ms** (best 0.590 ms, worst 1.010 ms)
- max over 200 events: **0.69–7.67 ms**
- budget: p95 ≤ 100 ms — **PASS** (>100× headroom)

### Benchmarks (5,000 rows / 5,000 threads)

```sh
GOTOOLCHAIN=go1.26.0 go test -run=^$ \
  -bench 'BenchmarkProcessListRender5000|BenchmarkSearch5000|BenchmarkThreadList5000' \
  -benchmem -benchtime=2s ./internal/tui
```

Measured on the machine above (`-4` logical CPUs):

| Benchmark | Time/op | Memory/op | Allocs/op |
| --- | --- | --- | --- |
| `BenchmarkProcessListRender5000` | 357,122 ns (~0.36 ms) | 15,961 B | 1,162 |
| `BenchmarkSearch5000` | 2,770,757 ns (~2.77 ms) | 4,725,984 B | 5,005 |
| `BenchmarkThreadList5000` | 170,443 ns (~0.17 ms) | 6,616 B | 522 |

- `BenchmarkProcessListRender5000` renders a 120×40 frame from a 5,000-row
  snapshot; only visible rows are formatted (virtualized).
- `BenchmarkSearch5000` runs `search.Apply` over 5,000 processes; allocations
  come from the ranked `Result` slice and per-result matching.
- `BenchmarkThreadList5000` renders the details Threads tab for one process
  with 5,000 threads; only the visible thread window is formatted.

### Synthetic memory budget (5,000 rows)

Test: `TestSynthetic5000RowsRSSWithinBudget` in `internal/tui/perf_test.go`.
It builds a 5,000-process snapshot and `App`, renders a 120×40 frame, and reads
`/proc/self/status`:

```sh
GOTOOLCHAIN=go1.26.0 go test -count=1 -run TestSynthetic5000RowsRSSWithinBudget -v ./internal/tui
```

- `VmRSS`: **34,112 KiB (~33.3 MiB)**
- `VmHWM`: **34,112 KiB (~33.3 MiB)**
- budget: RSS ≤ 128 MiB — **PASS** (~4× headroom)
- This is the fixture/synthetic path only; live stress RSS is recorded
  separately below.

### First-frame budgets

Two tests cover the two first-frame requirements:

1. **After screen initialization (fixture, ≤ 500 ms):**
   `TestFirstFrameBudgetOnceScreenInitialized` in `internal/tui/screen_test.go`
   measures from fake `Screen.Init` completion to the first `Show`:
   ```sh
   GOTOOLCHAIN=go1.26.0 go test -count=1 -run TestFirstFrameBudgetOnceScreenInitialized -v ./internal/tui
   ```
   - measured: **2.51 ms** — PASS (budget 500 ms).

2. **Cold start including terminal negotiation (PTY, ≤ 1.5 s):**
   `TestPTYSmokeStartsRendersHeaderListsProcessesQuitsAndRestoresTerminal` in
   `cmd/process-manager/main_test.go` launches the app on a real `/dev/ptmx`
   PTY, sets raw mode/negotiation, waits for the meaningful process frame, then
   quits with `q` and asserts termios restoration:
   ```sh
   GOTOOLCHAIN=go1.26.0 go test -count=1 -run TestPTYSmokeStartsRendersHeaderListsProcessesQuitsAndRestoresTerminal -v ./cmd/process-manager
   ```
   - header visible: **13.4 ms**
   - first meaningful frame (`PID`/`COMMAND`/`systemd`/process rows):
     **181.2 ms** — PASS (budget 1.5 s).

## Live host evidence (`PM_TEST_HOST=1`)

Command:

```sh
PM_TEST_HOST=1 bash scripts/acceptance.sh
```

`TestLiveHostProcessAndSocketOracle` compares real procfs snapshots against
`ps`/procfs and `sockets.Dump` against `ss -H -tunap` on equivalent windows,
validates argv boundaries/argv safety, verifies the live `systemd` resolver
membership (typed scope membership, no false service ownership), and checks an
operator-supplied loopback proxy endpoint against a real local listener and
observed peer (no credentials in evidence). Result: **PASS**.

- Live list refresh (300 visible host processes, 10 samples):
  median **94.3 ms**, p95 **114.6 ms**
- Live host oracle comparison: PID/PPID/user/state/threads/start time/uptime/
  exe/argv/RSS/PSS/swap matched within the documented tolerances.
- Live proxy loopback endpoint association: listener and observed peer matched
  with protocol `protocol unknown`; no credential sentinels in JSON evidence.
- This live host measurement is separate from the synthetic 5,000-row numbers.

## Live stress evidence (`PM_TEST_STRESS=1`)

Command (`scripts/acceptance.sh` requires `cc` and performs resource checks for
process/thread limits and available memory before running):

```sh
PM_TEST_STRESS=1 bash scripts/acceptance.sh
```

The stress test compiles and runs bounded C helpers that are cleaned up by
process group/descendant monitoring. Result: **PASS**.

### 5,000 real processes

- spawned real child processes: **5,000** (fork setup/settle: **405.9 ms**)
- live procfs snapshot rows: **5,304** (includes existing host processes)
- initial live snapshot scan: **1.612 s**
- live snapshot refresh p95 (5 samples): **1.432 s**
  - This exceeds the 1 s watch target for ~5,300 live processes; the async
    coordinator never overlaps scans and input remains responsive, showing data
    age while a slow scan is in flight.
- navigation/rendering p95 over 200 events with that live snapshot:
  **7.03 ms**, max **15.66 ms** (budget p95 ≤ 100 ms — PASS)
- test process memory during live stress: `VmRSS` **61,920 KiB (~60.5 MiB)**,
  `VmHWM` **65,200 KiB (~63.7 MiB)** (≤ 128 MiB — PASS)
- cleanup: all 5,000 children gone; no residual helper processes.

### 5,000 real threads in one process

- actual `/proc/<pid>/task` entries: **5,000** (main + 4,999 worker pthreads)
- `procfs.Reader.Threads` scan: **133.9 ms**, state `Measured`, 5,000 entries,
  not truncated
- TUI Threads-tab navigation/render p95 over 100 events: **201 µs**
- test process memory: `VmRSS` **20,892 KiB (~20.4 MiB)**
- cleanup: helper process and all threads gone.

## Live capture, real helper, and Docker evidence

Commands (helper package temporarily installed for the run; see progress report
for cleanup):

```sh
PM_TEST_DOCKER_MODE=rootless PM_TEST_DOCKER_HOST=unix:///run/user/1000/docker.sock bash scripts/acceptance.sh
PM_TEST_HELPER=1 bash scripts/acceptance.sh
PM_TEST_CAPTURE=1 PM_TEST_DOCKER_MODE=rootless PM_TEST_DOCKER_HOST=unix:///run/user/1000/docker.sock bash scripts/acceptance.sh
```

All passed. Capture backend evidence recorded from the live run:

- backend: `/usr/bin/bpftrace`, exact version **`bpftrace v0.23.2`**, Debian
  `0.23.2-1`; declared byte scope **`socket_app_bytes`**
- elevated context: ordinary user UID 1000 → real `/usr/bin/sudo -n -- /usr/libexec/process-manager/helper`
  (root helper); package files `755 root:root` / sudoers conffile
  `440 root:root`, `visudo -cf` parsed OK. Automated non-interactive run used a
  temporary host NOPASSWD drop-in for the exact helper because the installed
  conffile intentionally requires sudo authentication and host
  `/etc/sudoers.d/99-passwordless` sorts before it; interactive `sudo -v`
  prompt is not automatable and was skipped in the launcher test runner
  (launcher argv/env sequencing verified by unit tests). Temporary helper
  package/rule were purged/removed after evidence collection.
- process scope (IPv4+IPv6 TCP+UDP exchanges; each exchange 0.11–0.25 ms, all
  well under 1 s): 4 flows, exact bytes sent/received
  (TCP 800/1200, UDP 400/600 per family), observed_in_scope 8, dropped 0,
  out-of-scope 0; unrelated decoy traffic excluded; stop teardown 1.13 s.
- local-port scope (host netns, TCP+UDP on same port): 2 flows exact bytes,
  dropped 0; closed scope-specific API calls rejected out-of-scope.
- container scope (rootless `python:3.12-slim`, published loopback TCP/UDP):
  2 flows exact bytes (local port 18080), observed_in_scope 4, dropped 0,
  out-of-scope 0, attributed to container cgroup/netns; cgroup ID/netns inode
  and container PID 1 reconciled from kernel state.
- rootless published-port scope (host forwarder): 2 flows exact bytes,
  dropped 0, host-forwarder attribution split from container backend.
- remote filters: matching remote address+port captured exactly one matching
  TCP flow; wrong remote port returned cancelled with 0 observations/flows/drops
  (not provider error).
- lifecycle: default duration 10 s, early stop cancelled with stop teardown
  1.17 s; silent-frontend 1 s capture expired with no frontend stop (observed
  window 3.63 s wall incl. attach/teardown; reason `expired`); target exit
  produced `target_exited`; frontend disconnect removed the backend process and
  temporary script and helper exited with no residual processes.
- denied vs zero/drops: unprivileged capability probe returned
  `available=false`, state `Denied`, reason `root required for BPF probe`
  (not a zero capture). Live 20,000 one-byte UDP burst produced
  11,262 observations, 8,738 dropped, 1 flow, 0 unsupported, 0 out-of-scope;
  drops were surfaced separately and not presented as clean zero traffic.
- temporary scripts `/tmp/process-manager-capture-*.bt` and helper/bpftrace
  process groups were verified absent after every terminal condition.
- Docker live (`rootless` mode asserted against engine `/info`
  `SecurityOptions` by both product client and independent `docker info`):
  loopback-published TCP/UDP traffic matched mapping/container port 18080,
  PID translation showed the container host PID from inspect and container PID 1 from NSpid,
  rootless binding attribution was `rootless_forwarder` (restricted backend),
  and unique container cleanup removed only the created ID after verification.

## Verification summary

```sh
GOTOOLCHAIN=go1.26.0 go test -count=1 ./...
GOTOOLCHAIN=go1.26.0 go test -race -count=1 ./...
GOTOOLCHAIN=go1.26.0 go test -race -count=100 ./internal/collector
GOTOOLCHAIN=go1.26.0 go test -count=1 -run=^$ -fuzz=^FuzzProcStat$ -fuzztime=3s ./internal/procfs
GOTOOLCHAIN=go1.26.0 go test -count=1 -run=^$ -fuzz=^FuzzProcCmdline$ -fuzztime=3s ./internal/procfs
GOTOOLCHAIN=go1.26.0 go test -count=1 -run=^$ -fuzz=^FuzzNetlinkParse$ -fuzztime=3s ./internal/sockets
GOTOOLCHAIN=go1.26.0 go test -count=1 -run=^$ -fuzz=^FuzzRedactURL$ -fuzztime=3s ./internal/proxy
GOTOOLCHAIN=go1.26.0 go test -count=1 -run=^$ -fuzz=^FuzzEnvelope$ -fuzztime=3s ./internal/access
GOTOOLCHAIN=go1.26.0 go test -count=1 -run=^$ -fuzz=^FuzzCaptureParser$ -fuzztime=3s ./internal/helper
GOTOOLCHAIN=go1.26.0 go test -count=1 -run=^$ -fuzz=^FuzzSanitizeDisplay$ -fuzztime=3s ./internal/tui
gofmt -l .
GOTOOLCHAIN=go1.26.0 go vet ./...
make build
bash scripts/acceptance.sh
bash scripts/tests/docs_test.sh
bash scripts/tests/licenses_test.sh
shellcheck scripts/acceptance.sh scripts/*.sh scripts/tests/*.sh
```

- Default suite: **PASS** (all packages including `tests/acceptance`).
- Race suite: **PASS**; repeated collector race run (`-race -count=100`)
  passed after fixing the `NewCoordinator` unlocked `startLocked` race.
- Fuzz smoke passes: all 7 required targets passed 3 s each:
  - `FuzzProcStat`: 126,819 execs, 32 new interesting
  - `FuzzProcCmdline`: 79,915 execs
  - `FuzzNetlinkParse`: 74,813 execs, 9 new interesting
  - `FuzzRedactURL`: 188,519 execs, 31 new interesting
  - `FuzzEnvelope`: 63,717 execs, 24 new interesting
  - `FuzzCaptureParser`: 44,112 execs, 2 new interesting
  - `FuzzSanitizeDisplay`: 3,144 execs
- `gofmt -l .` clean; `go vet ./...` clean; `make build` static binaries
  produced.

## Vulnerability scan

```sh
PATH="/tmp/opencode/bin:$PATH" GOTOOLCHAIN=go1.26.0 govulncheck ./...
PATH="/tmp/opencode/bin:$PATH" GOTOOLCHAIN=go1.26.12 govulncheck ./...
```

- With the minimum/default local Go **1.26.0** toolchain, `govulncheck` exited
  3 reporting 30 standard-library vulnerabilities (e.g. `crypto/x509`,
  `net/http`, `net/url`, `net/textproto`, `crypto/tls`) fixed in Go
  1.26.1–1.26.12; it reported no called vulnerability in third-party module
  code (11 advisory entries in imported packages and 12 in required modules
  were not reachable).
- With the patched **Go 1.26.12** toolchain: `No vulnerabilities found.` (exit
  0).
- Release builds and CI should pin a patched Go 1.26.x toolchain (1.26.12 or
  later at the time of this run) while keeping the `go 1.26.0` minimum declared
  in `go.mod`. Default test commands remain green with `GOTOOLCHAIN=go1.26.0`.

## Unverified combinations and limits

- Task 22 verified standard Docker 29.10.1 locally on Debian 13 using an
  isolated temporary rootful daemon (`--data-root`/`--exec-root`/`--pidfile`
  under `/tmp`, private Unix socket, `--iptables=false --ip6tables=false
  --ip-forward=false --ip-masq=false`, loopback userland-proxy publishing,
  image loaded from the existing local image). Mode assertion
  (`SecurityOptions` standard), loopback TCP/UDP workload, mapping/PID
  translation, container cleanup, and host-state comparison passed; the daemon,
  temp data, bridge, and image copy were removed. GitHub-hosted Ubuntu standard
  Docker CI and the optional exact Debian 13 + standard Docker self-hosted job
  remain unverified until triggered remotely. Unprivileged standard Docker
  container netns inode access is unavailable on this host (explicit `0`), so
  container-scope approval/capture is not usable for standard rootful Docker
  without readable container netns permissions; rootless container scope is
  verified.
- Real interactive `sudo -v` password prompt could not be automated
  non-interactively; the exact launcher argv/environment/suspend-resume flow is
  covered by unit tests and the live helper run exercised real
  `sudo -n -- /usr/libexec/process-manager/helper` through a temporary
  NOPASSWD drop-in for the exact helper path.
- The 30-minute helper absolute TTL was not waited out live; expiry/close
  behavior is covered by fake-clock helper/TUI tests plus live simulated expiry
  tick and live navigation/selection/revoke rejection.
- Live host/stress measurements reflect the documented Debian 13.8 runner
  above; other hardware, kernels, or Docker versions were not measured.
- Known capture backend limits (documented in ADR 0001/README): large
  `bpftrace` startup/teardown (~1.1–1.3 s), ~135–145 MiB backend RSS, lossy
  perf ring under micro-syscall bursts (drops surfaced), IPv6 TCP/UDP flows are
  validated live through process scope in the product script, and
  zero-copy/kernel-TLS/io_uring paths are not separately probed. Container IPv6
  and standard Docker container-scope capture were not live-verified.

## Task 22 release-candidate rerun

On 2026-12-23, from a clean working-tree copy (tracked files only, excluding
`dist/`, `vendor/`, `docs/local_docs/`, and the pre-existing `AGENTS.md`
modification), the release-candidate gates were rerun with Go 1.26.0 and
Go 1.26.12:

- Default suite (`go test -count=1 ./...`), race suite (`go test -race
  -count=1 ./...`), vet, gofmt, licenses/docs/shellcheck checks, offline
  vendored build, build contract, package smoke, and per-user installer tests
  all passed.
- `govulncheck ./...` with Go 1.26.12: exit 0, `No vulnerabilities found.`
- All 7 fuzz targets passed 3 s each in the final clean-copy run:
  `FuzzProcStat` 179,580 execs; `FuzzProcCmdline` 197,038;
  `FuzzNetlinkParse` 85,343; `FuzzRedactURL` 192,872; `FuzzEnvelope` 116,400;
  `FuzzCaptureParser` 50,813; `FuzzSanitizeDisplay` 35,994.
- Fixture performance rerun: 5,000-row navigation test PASS; benchmarks
  `BenchmarkProcessListRender5000` 352,122 ns/op (15,961 B, 1,162 allocs),
  `BenchmarkSearch5000` 2,727,061 ns/op (4,725,984 B, 5,005 allocs),
  `BenchmarkThreadList5000` 170,297 ns/op (6,616 B, 522 allocs); synthetic
  5,000-row RSS `VmRSS=VmHWM=32,508 KiB`; PTY cold-start header 10.2 ms and
  first meaningful frame 176.2 ms.
- Final 1.0.0 `.deb` pair and per-user tarball were reproducible with
  `SOURCE_DATE_EPOCH=1797984000` and Go 1.26.12 (repeated builds byte-identical),
  and the exact artifacts passed install/PTY/remove/purge and tarball
  checksum/install/PTY/uninstall checks. Final `release-report.md`/`.json`
  recorded 59/59 required tests passed, 0 failed, 55 commands passed, 31
  optional skips listed (no unexpected/required skips), 5 environment cells
  passed, and exited 1 solely because the two remote CI cells
  (`ubuntu-fixture`, `ubuntu-standard-docker`) were not triggered locally.
- Live gates passed: host oracle, rootless Docker, isolated standard Docker
  (mode asserted, workload, cleanup), real helper, live capture (process IPv4 +
  IPv6, remote filters, local-port, container, rootless published port,
  lifecycle/disconnect, denied/drops), and stress. No required skip or leaked
  container/helper/bpftrace process remained.
- Post-gate cleanup left no helper package, no `/etc/sudoers.d/process-manager`
  or temporary acceptance drop-in, no residual container/process/temp script,
  no `vendor/`, and no tracked `dist/` or `docs/local_docs/`. The pre-existing
  host `/etc/sudoers.d/99-passwordless` was untouched.
