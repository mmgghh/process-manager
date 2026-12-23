# process-manager 1.0.0 Release Notes

- **Release version:** `1.0.0`
- **Date:** 2026-12-23
- **Target:** Debian 13 (trixie), Linux 6.12 LTS, cgroup v2, one local host
- **Build toolchain:** Go `1.26.12` for the release artifacts; `go.mod`
  minimum remains `go 1.26.0` (required by tcell v3.6.0). Default tests also
  pass with Go 1.26.0.
- **UI library:** `github.com/gdamore/tcell/v3 v3.6.0`
- **Capture backend:** `/usr/bin/bpftrace`, exact tested version
  `bpftrace v0.23.2` (Debian `0.23.2-1`), no `--unsafe`, fixed embedded
  scripts, metadata only, byte scope `socket_app_bytes`.

## Artifacts

Release artifacts are in `dist/` with `dist/SHA256SUMS`:

- `process-manager_1.0.0_amd64.deb`
- `process-manager-helper_1.0.0_amd64.deb`
- `process-manager_1.0.0_linux_amd64.tar.gz` (per-user tarball; includes
  `SHA256SUMS`, installer, uninstaller, man page, README, LICENSE, and
  `THIRD_PARTY_NOTICES.md`)
- `process-manager_1.0.0_amd64.buildinfo` / `.changes` (Debian build metadata)
- `release-notes-1.0.0.md` (this file) and `release-report/release-report.md`
  plus `release-report/release-report.json` (local release-candidate report;
  its local evidence checks pass, while the report exits `1` solely because
  the two required remote CI environment cells `ubuntu-fixture` and
  `ubuntu-standard-docker` were not triggered from this workspace)

The `.deb` pair and tarball were built reproducibly with `SOURCE_DATE_EPOCH`
(`2026-12-23T00:00:00Z`, epoch `1797984000`) and Go `1.26.12`; repeated builds
produced byte-identical artifacts. Installed binaries report
`process-manager 1.0.0` / `process-manager-helper 1.0.0`, commit `c030d28`,
and `go: go1.26.12`.

## What is included

- Unprivileged static TUI for Processes and Ports lenses: procfs snapshots,
  search/sort/filter/tree, details, threads, sockets, TCP rates, Docker port
  mappings/attribution labels, and redacted proxy launch/observed evidence.
- Read-only Docker HTTP client over local Unix sockets only (GET `/version`,
  `/info`, `/containers/json`, `/containers/<id>/json`; no Docker SDK/CLI,
  config/context files, proxies, redirects, or TCP).
- Separately packaged root-only stdio helper at
  `/usr/libexec/process-manager/helper` with one immutable typed scope per
  session (process pidfd identity, host-netns local port, or pinned container),
  exact no-argument sudoers rule, 30-minute absolute TTL, 60-second idle
  timeout, 5-second heartbeat, method allowlist, frame caps, and cleanup on
  EOF/close/expiry/target exit.
- Optional bounded metadata-only traffic capture through the helper with fixed
  `bpftrace` scripts, numeric-only placeholders, `socket_app_bytes` semantics
  (no packet payload read, emitted, or stored), drop/unsupported/out-of-scope
  labels, and bounded process-group cleanup.
- Debian packages (no maintainer scripts, services, timers, or setuid bits) and
  per-user tarball installer/uninstaller; licenses and notices
  (`THIRD_PARTY_NOTICES.md`, `debian/copyright`).

## Verification summary

All locally executable Task 22 release-candidate gates passed from a clean
working-tree copy (tracked files only; excluding `dist/`, `vendor/`,
`docs/local_docs/`, and the pre-existing `AGENTS.md` modification):

- Default tests with Go `1.26.12` and minimum Go `1.26.0`; full `-race` suite
  with both toolchains; `go vet ./...`; `gofmt -l .` clean.
- `govulncheck ./...` with Go `1.26.12`: `No vulnerabilities found.`
- License check/tests, docs tests, shellcheck, offline vendored static build,
  build contract test, all 7 required fuzz targets (3 s each), performance
  budgets/benchmarks, and default fixture acceptance.
- Debian package build/lintian/install/PTY/remove/purge smoke and per-user
  installer tests from exact final artifacts; exact tarball checksum, install,
  PTY launch, and uninstall checks.
- Live gates on Debian 13.8 host: host oracle (`PM_TEST_HOST=1`), rootless
  Docker 29.10.1 (`PM_TEST_DOCKER_MODE=rootless`), real helper
  (`PM_TEST_HELPER=1`), live bpftrace capture (`PM_TEST_CAPTURE=1`), stress
  (`PM_TEST_STRESS=1`), and standard Docker 29.10.1 using an isolated
  temporary rootful daemon (private data/exec roots and socket,
  `--iptables=false --ip6tables=false --ip-forward=false --ip-masq=false`,
  loopback userland-proxy publishing, locally loaded image; mode asserted,
  workload/mapping/PID translation/cleanup passed, host network state restored).
- Security/data audit: no credential/argv/env sentinel values in logs, wire
  fixtures, golden files, or release outputs; sentinel-only security tests
  assert sanitization and redaction; rendered content has no raw C0/C1/ESC/bidi
  controls; capture script reads header metadata and byte counts only; no
  persistent capture/history files; helper has no args/sudoers bypass and no
  setuid/daemon/listening socket; no residual helper, bpftrace, container, or
  temporary script after cleanup.

### Manual terminal matrix

| Cell | Result | Method / notes |
| --- | --- | --- |
| xterm-compatible PTY (80x24) | Verified | PTY with `TERM=xterm-256color`; header, PID/COMMAND, Processes/Ports, help overlay, `q` exit; raw mode active while running and termios restored. |
| xterm-compatible PTY (160x50) | Verified | Wide master-detail layout (`Details ·`); Ctrl-C exit 0; alt-screen leave escape; raw mode active and termios restored. |
| Actual X11 xterm window | Unverified | No X server/`Xvfb` in this environment; `xterm` binary present but no display; no host X packages installed. |
| tmux | Verified | Isolated tmux server/socket; 80x24 render, Ports lens, resize to 160x50 wide layout, Ctrl-C exit 0, server cleanup. |
| SSH session | Verified | Existing local sshd/key/config (no sshd/key changes; temporary known-hosts file); `ssh -tt localhost` PTY rendered header/PID/process rows/footer, Ports lens, `q` exit 0. |
| Resize 80x24 -> 160x50 -> 80x24 | Verified | PTY window-size changes/SIGWINCH; narrow list -> wide details -> narrow redraw; Ctrl-C exit 0; termios restored. |
| `NO_COLOR` | Verified | `NO_COLOR=1` PTY render; no foreground/background SGR color sequences; exit/termios restore clean. |
| Missing Docker socket | Verified | TUI run as `nobody` (uid 65534; no Docker socket paths); Docker detail tab showed `Docker Unavailable: engine socket not found`; Processes/Ports usable; exit clean. |
| Denied Docker socket | Verified | TUI as `nobody` with `DOCKER_HOST` pointing at mode-000 socket; detail showed `Restricted — denied: engine socket permission denied`; exit clean. |
| Missing `bpftrace` | Verified | Private mount namespace hiding `/usr/bin/bpftrace` (overlay whiteout; host `/usr/bin/bpftrace` unchanged); TUI capture modal returned `Capture unavailable — missing executable` (not zero traffic); no residual helper/script. |
| Denied sudo | Verified | Private mount namespace with failing fake `/usr/bin/sudo`; approval attempted suspend/resume, showed `Approval failed: Authorization denied — check sudo access and retry`; terminal restored; host sudo untouched. |
| Real helper approval/revoke | Verified | Interactive PTY via tmux in private mount namespace with temporary in-namespace sudoers (`!authenticate` for automated `sudo -v`; host `/etc/sudoers.d` untouched): approval showed active session, `R` revoked (`Restricted — press a (revoked)`), new approval modal opened after revoke; no residual helper. |
| Real helper rejection/expiry/revoke/navigation/selection | Verified | Live acceptance against installed 1.0.0 package/helper: forged/incomplete scopes rejected, approval refresh, proxy redaction, navigation/selection/revoke rejection, simulated expiry tick, target exit rejection, cleanup; fake-clock unit tests cover 30-minute TTL. |
| Interactive `sudo -v` password prompt | Unverified | Not automatable non-interactively; launcher argv/env/suspend-resume covered by unit tests and live runner; host's exact NOPASSWD helper drop-in was temporary for automated live tests. |
| 30-minute TTL real wait | Unverified | Not waited live; simulated expiry tick and fake-clock helper/TUI tests cover expiry/cleanup. |
| Rootless Docker live | Verified | Mode asserted against `/info` SecurityOptions + independent `docker info`; loopback TCP/UDP workload, mapping, PID translation, attribution labels, exact-ID cleanup. |
| Standard Docker live | Verified locally (isolated) | Debian 13 temporary rootful Docker 29.10.1 daemon described above; mode asserted, workload, PID translation, bindings, container cleanup, host state comparison passed. Hosted GitHub Ubuntu standard Docker CI remains unverified externally. |

## Known limitations

- **Rootless Docker visibility/attribution:** Rootless host-network listeners
  live in the RootlessKit namespace and are not visible to host socket
  enumeration; published rootless ports may be owned by a host forwarder
  (`rootlesskit`) and are labeled restricted/forwarder rather than attributed
  to the container backend unless an approved container scope is used.
- **Standard Docker container scope:** Standard rootful container processes are
  root-owned; an unprivileged TUI user normally cannot read
  `/proc/<hostpid>/ns/net`, so `NetNSInode` is explicitly unavailable (`0`) and
  container-scope approval/capture reports an incomplete container scope.
  Mappings, cgroup ID, host/container PID translation, and bindings remain
  available. Rootless Docker container scope is verified.
- **Shared/unowned/rate/short-lived sockets:** Shared sockets aggregate TCP
  counter deltas across owners; unowned sockets remain visible without
  attribution; UDP has no sampled TCP rate; short-lived sockets can disappear
  between one-second samples; first TCP samples are `Waiting`.
- **Capture limits:** `bpftrace` compile/attach is ~1.3–1.5 s, teardown
  ~1.0–1.3 s, and backend RSS ~135–145 MiB because of clang/LLVM/libbpfcc.
  Perf-ring drops under micro-syscall bursts are surfaced as dropped/incomplete
  coverage (never successful zero). Zero-copy sendfile/sendpage variants,
  kernel TLS, and io_uring socket paths are not separately probed.
- **Capture combinations:** IPv6 TCP/UDP process-scope capture is live-verified
  (including exact bytes and decoy exclusion); container IPv6 capture and
  standard Docker container-scope capture were not live-verified.
  `network_bytes` exists in the provider contract but is not claimed by the
  `bpftrace` backend.
- **Proxy semantics:** Proxy launch values reflect visible initial environment
  and may be stale/restricted; endpoint evidence does not prove per-request
  routing or protocol on port 443 alone. Credentials are stripped; raw
  environment values are never displayed, logged, or returned by the helper.
- **Root helper trust:** A compromised root helper or backend is root.
  `!use_pty` applies only to the exact helper command; administrators must keep
  the conffile mode `0440 root:root`, helper `0755 root:root` non-setuid, and
  validate with `visudo -cf` after edits. Procfs hidepid, Yama ptrace_scope,
  capabilities, LSMs, and sudo policy may still deny approved reads.
- **Verification environment:** Measurements and live results were observed on
  the documented Debian 13.8 host/kernel 6.12.121, bpftrace 0.23.2, and Docker
  29.10.1; other hardware/kernels/Docker/BTF versions require retesting.

## Unverified combinations and release gate status

- All GitHub-hosted CI jobs (`ubuntu-fixture`, per-user, race, fuzz, security,
  Debian 13 container package job) and hosted `ubuntu-standard-docker` remain
  **unverified** because this workspace did not push branches or trigger remote
  workflows.
- The exact Debian 13 + standard Docker optional remote CI cell
  (`debian13-standard-docker`) is locally verified with the isolated temporary
  daemon, but the remote self-hosted workflow artifact remains unverified.
- Debian 13 self-hosted/VM remote CI cells for rootless Docker/helper/capture
  were locally executed on the Debian 13 host; their remote workflow artifacts
  remain unverified.
- The final local release report (`dist/release-report/release-report.{md,json}`)
  recorded **59/59 required tests passed, 0 failed, 55 commands passed, 31
  optional skips listed (0 required/unexpected skips), 5 environment cells
  passed, and 5 environment cells unverified** (the two remote CI cells
  `ubuntu-fixture`/`ubuntu-standard-docker`, plus terminal-matrix cells
  `matrix-xterm-x11-gui`, `matrix-sudo-v-interactive`, and
  `matrix-ttl-30m-live-wait`). It exited `1` solely because the required remote
  CI cells were not verified locally, rather than marking them passed
  implicitly. Formal release tagging/publication remains blocked on remote CI
  artifacts (and the coordinator's commit/push/tag policy). Next steps for the
  maintainer:
  commit/push the branch, trigger `.github/workflows/ci.yml`,
  `live-docker.yml` (`standard-docker` and self-hosted Debian 13 jobs), and
  `package.yml`, upload the resulting release-report artifacts, then rerun
  `scripts/release-report.sh` and tag `v1.0.0`. No tag was created by Task 22.
