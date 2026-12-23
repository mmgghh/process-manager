# Security Model

This document describes the trust boundaries, handled data, privilege model,
and residual risks for `process-manager` v1 (Phase 6 Task 17). It matches the
implementation in `cmd/`, `internal/`, the helper/man documentation, and
[ADR 0001](adr/0001-capture-backend.md).

## Scope and guarantees

`process-manager` is a strictly read-only inspector for one local Debian 13
host, used from a local terminal or SSH. It never sends signals, attaches with
`ptrace`, writes to inspected processes, mutates Docker, or captures packet
payload bytes. It has no persistent daemon, listening socket, history database,
or persisted capture data. The unprivileged TUI must remain usable without
root, sudo, Docker, or capture; elevated access is optional, separated into the
`process-manager-helper` package, administrator-approved, and scoped per view
or capture target.

## Trust boundaries

1. **Unprivileged TUI process (ordinary user)**
   - Reads procfs, `NETLINK_SOCK_DIAG`, systemd D-Bus, and Docker Engine HTTP
     over local Unix sockets using the user's existing permissions.
   - Treats all process-, socket-, Docker-, and proxy-supplied strings as
     untrusted display data.
   - Uses no shell and no product dependency on `ps`, `procs`, `ss`,
     `systemctl`, `docker`, or `iproute2`.
   - Sends no untrusted strings to terminal title, notifications, or clipboard.

2. **Helper protocol and sudo boundary**
   - The TUI launches `/usr/bin/sudo -v` while the screen is suspended, then
     `/usr/bin/sudo -n -- /usr/libexec/process-manager/helper` with empty argv
     and stdin/stdout pipes only. It never uses a shell.
   - The helper is root-only, not setuid, has no daemon or listening socket, and
     accepts only no arguments (serving mode) or `--version` (local
     diagnostics, no privileged setup).
   - The sudoers conffile is administrator-installed and pinned to the exact
     no-argument helper command:
     ```sudoers
     Defaults!/usr/libexec/process-manager/helper !use_pty
     %sudo ALL=(root) /usr/libexec/process-manager/helper ""
     ```
   - `!use_pty` applies only to this command so sudo does not wrap the stdio
     protocol in a pseudo-terminal. The rule still requires the invoking user's
     sudo authentication unless an administrator separately configures
     otherwise.

3. **Root helper process**
   - Runs as UID 0 with umask 077, working directory `/`, proxy environment
     variables stripped, and stdin/stdout as the only protocol transport.
   - Owns one immutable typed scope per process: process (boot ID + PID + start
     ticks + pidfd), port (host network namespace inode + transport(s) + local
     port + bind address), or container (non-symlink Unix engine socket
     identity + full 64-hex container ID + `StartedAt` + init process identity +
     cgroup ID + network namespace inode).
   - Re-resolves and revalidates pinned identities from trusted kernel/Docker
     state at open and before responses. PID reuse, process exit, container
     restart/stop/removal, engine socket replacement, symlink sockets, cgroup
     or netns mismatch, and methods outside the scope allowlist are rejected.

4. **Kernel, procfs, and Docker engine boundary**
   - The TUI depends on normal kernel permission checks (Unix mode, capabilities,
     procfs `hidepid`, Yama `ptrace_scope`, LSMs) and on Docker socket access
     granted by the administrator. It does not try to bypass them.
   - Docker access is GET-only over Unix sockets (`/version`, `/info`,
     `/containers/json`, `/containers/<id>/json`); redirects are refused,
     proxies disabled, response sizes and concurrency bounded. Docker config
     and context files are never read.
   - The helper's container scope validates the engine socket by `lstat`
     (must be a Unix socket, not a symlink) and pins its device/inode/mode.

5. **Capture backend boundary**
   - Capture runs only inside the root helper through `capture.start` on an
     already approved session, with target identity supplied by the pinned
     session rather than the client.
   - The backend is the fixed root-owned executable `/usr/bin/bpftrace` (never
     `PATH`), tested only at `bpftrace v0.23.2` (Debian 13 `0.23.2-1`), never
     with `--unsafe`.
   - Embedded fixed scripts are MIT-licensed project code rendered with
     validated numeric placeholders only; no user/process/container text or
     shell interpolation enters the script or argv. Only metadata and byte
     counts are emitted (`socket_app_bytes`); no payload bytes are read.
   - The backend runs in its own process group with `PR_SET_PDEATHSIG=SIGTERM`;
     the helper kills SIGTERM then SIGKILL after a grace period, reaps the
     process group, bounds output/records/flows/lines/elapsed time, and removes
     temporary 0600 scripts.

## Untrusted inputs

| Input | Source | Handling |
| --- | --- | --- |
| Process name/comm, state, user/UID, executable path, argv, thread names | procfs + kernel | Sanitized before rendering; C0/C1 controls, ESC, newlines, bidi overrides, and invalid UTF-8 rendered inert. Argv hidden until `v` and reset on target change. Never logged or put in error messages. |
| systemd unit names and membership | D-Bus / cgroup fallback | Sanitized display data; membership vs service-owner labeled only with MainPID evidence. |
| Socket endpoints, states, protocols, owner PIDs, inodes | `NETLINK_SOCK_DIAG` + procfs FDs | Numeric parsing/validation; unowned/shared/stale/denied states kept explicit; no shell parsing. |
| Docker names, IDs, images, labels, states, network modes, port mappings | Docker Engine JSON | Strict bounded JSON; full-hex ID validation; sanitized display; labels/strings never logged or echoed in errors. |
| Proxy environment values | target `/proc/<pid>/environ` | Only allowlisted proxy keys read; URL userinfo/query/fragment stripped; invalid values replaced with placeholder; raw environment never stored, displayed, logged, or returned by the helper. |
| Operator proxy endpoint input (`e`) | TUI keyboard | Validated as `host:port` without credentials/whitespace/control bytes; display redacts `@` input; explicit DNS resolution bounded (`2s`) and never implicit. |
| Helper wire frames | TUI/client | Strict 4-byte length framing; UTF-8/strict JSON unknown-field and trailing-data rejection; size limits; protocol v1 mismatch fails closed; methods allowlisted; forged target fields rejected before lookup. |
| Capture backend lines | `bpftrace` stdout | Strict grammar, bounded line length/records/output, monotonic timestamps, numeric endpoint parsing, temporary script path only; malformed/out-of-order/late records end capture with a provider error. |
| Terminal environment and terminal responses | environment / terminal | `NO_COLOR`/`TERM`/tcell settings influence rendering only; tcell inbound control-string payloads are bounded (64 KiB default) and application never writes title/clipboard/notification escapes. |

Sanitization is enforced in the UI layer (`internal/tui`) and tcell v3 content
sanitization is enabled (`tcell.OptSanitizeContent(true)`). The TUI screen
interface intentionally excludes title, clipboard, and notification methods.

## Credential handling

- Proxy credentials in launch environment values never reach the screen, helper
  wire response, or logs. `proxy.RedactURL` parses without DNS resolution,
  accepts only HTTP/HTTPS/SOCKS schemes, removes userinfo, query, and fragment,
  and substitutes a placeholder for invalid or sensitive input.
- The helper's process-scope `proxy` method returns only redacted allowlisted
  proxy settings, not raw environment bytes. The helper strips proxy variables
  from its own serving environment.
- The launcher passes a sanitized environment allowlist to sudo/helper; no
  proxy credentials or target data appear in argv or environment.
- Docker's HTTP client sets `Proxy: nil` and never reads credential-bearing
  Docker config or context files.
- sudo/PAM performs terminal authentication; the TUI does not handle or store
  passwords. The helper session TTL is independent from sudo's timestamp cache.
- No credential files or secret stores are read by product code. Tests use
  sentinel values to verify argv, environment, rendered cells, wire payloads,
  and error output do not leak secrets.

## Data retention

None. The tool creates no persistent logs, history database, or capture store
and writes no files under the user's home or system directories. Snapshots,
process details, helper overlays, and capture results live only in process
memory. Capture results are retained in memory until cleared (`Backspace`/
`Delete`) or app exit and are discarded on quit. Capture uses only temporary
fixed scripts created with mode 0600 and removed on completion; no pcap or
payload files are produced. Nothing is written to inspected processes or
Docker. Terminal title, notification, and clipboard channels are not used.

## Helper scope and authority limits

- `open` creates the only state and requires exactly one complete target.
  Subsequent methods accept no target identifier; the server rejects unknown
  fields and mismatched session IDs before dispatch.
- Allowlisted methods are `open`, `detail`, `threads`, `sockets`, `proxy`,
  `container`, `capture.start`, `capture.stop`, `ping`, `close`. There is no
  shell, arbitrary file read, arbitrary path, signal, write, or Docker mutation
  method.
- Per-scope operations:
  - Process: `detail`, `threads`, `sockets`, `proxy`, `capture.start`,
    `capture.stop`, `ping`, `close`. Sockets are filtered to the pinned process
    ownership; proxy is redacted only.
  - Port: `sockets`, `capture.start`, `capture.stop`, `ping`, `close`.
    Host-network-namespace only; no process detail/threads/proxy; container
    internal ports require container scope.
  - Container: `container`, `sockets`, `capture.start`, `capture.stop`, `ping`,
    `close`. Sockets are read inside the pinned container netns; container
    identity/cgroup/netns/engine socket are revalidated.
- Session limits: absolute 30-minute TTL, 60-second idle timeout, 5-second TUI
  ping heartbeat, one session per helper process, max 4 concurrent requests,
  32 requests/second burst limit, 64 KiB request / 1 MiB response / 16 KiB
  stream event frame limits. Navigation, selection change, `R` revoke, expiry,
  heartbeat loss, helper death, app exit, stdin EOF, stdout failure, or signal
  closes the session, descriptors, and any capture process group synchronously.
- The helper package installs no service, timer, maintainer scripts, or setuid
  bit. Removing the helper package removes the executable; the conffile remains
  inert until purge.

## Residual risks

- **Root helper reads kernel data and is root.** The helper and capture backend
  run with full root authority. A memory-safety, parser, or logic vulnerability
  in the helper, Go runtime, kernel BPF subsystem, or `bpftrace` could lead to
  privilege escalation. Mitigations (one immutable scope, allowlisted methods,
  no daemon/socket, strict bounds, fixed scripts, reaped process groups) reduce
  but do not eliminate this risk. Compromised root helper is equivalent to
  compromised root.
- **Capture backend privileges and dependency.** `bpftrace` runs as root and
  loads fixed BPF programs into the kernel; Debian's package pulls in
  clang/LLVM/libbpfcc (~135–145 MiB RSS in ADR measurements). The helper pins
  the exact version `v0.23.2` and fixed scripts, but kernel/BTF/version coupling
  and any vulnerability in the backend or kernel remain risks. Do not add
  user-controlled script text, `--unsafe`, PATH lookup, or unreviewed BPF
  objects; changing the tested version or adopting the ADR 0001 `cilium/ebpf`
  fallback requires review and license/object assessment.
- **Terminal emulator trust.** Rendered output is sanitized, but the terminal
  emulator or multiplexer itself is trusted to interpret the application's
  legitimate escape sequences and to restore terminal state after suspend/
  resume and exit. A compromised terminal, SSH client, or screen viewer can
  observe displayed data (including argv when revealed via `v` and proxy
  endpoints) and influence input. Avoid revealing arguments on untrusted or
  shared screens. Inbound terminal control strings are bounded by tcell, and
  the application does not emit OSC 52/title/notification data from untrusted
  strings.
- **procfs restrictions.** `hidepid=1/2`, Yama `ptrace_scope`, capabilities,
  LSMs, or container restrictions may deny or hide other users' fields or
  block even the approved helper. Missing/restricted data is labeled and never
  zero; the tool does not attempt bypasses. Approved scopes may still fail and
  return a safe reason.
- **sudo configuration.** The installed rule grants `%sudo` members the ability
  to run the no-argument helper as root after sudo authentication. Site sudo
  policy may add `NOPASSWD`, broader rules, or other overrides; `!use_pty` is a
  command-specific default that weakens pseudo-terminal isolation for this
  binary. The conffile must remain root-owned mode 0440, the helper root-owned
  mode 0755 non-setuid, and `visudo -cf` must validate edits; a writable helper
  path or incorrect sudoers syntax could enable escalation. Removing the helper
  package leaves the conffile inert until purge.
- **Docker socket authority.** A readable Docker Unix socket can expose container
  metadata; Docker group membership is highly privileged on typical hosts. The
  client is GET-only, refuses redirects, ignores proxies/config files, and
  bounds responses, but administrators should treat socket access as
  privileged and grant it only through normal existing permissions or approved
  container scope.
- **Visibility and attribution limits.** Host socket enumeration may not see
  rootless Docker host-network listeners that live in the RootlessKit namespace
  (as in the tested Debian 13 configuration; engine versions/modes differ), so
  those mappings are labeled restricted/not visible; published rootless ports
  may be owned by a rootless port forwarder, so backend attribution is
  restricted unless container scope is approved. With standard rootful Docker,
  container init processes are root-owned and an unprivileged TUI user normally
  cannot stat `/proc/<hostpid>/ns/net` (Linux ptrace access check), so
  `NetNSInode` remains explicitly unavailable (`0`) and container-scope
  approval/capture is rejected as incomplete unless site permissions allow
  reading it; mappings, host/container PID translation, cgroup ID, and host
  socket bindings remain available. Shared sockets
  aggregate counters across owners; unowned sockets remain unattributed;
  short-lived flows can be missed between 1-second samples; capture is lossy
  under floods with drops labeled; some zero-copy socket paths are not
  separately probed; proxy launch environment reflects visible initial values
  and does not prove request routing; port 443 alone leaves protocol unknown.
- **Coverage and verification status.** Default tests are unprivileged and
  deterministic. Live Docker, real-helper, capture, IPv6, stress, and standard
  Docker/debian combinations are explicit Phase 7 opt-in gates; until recorded
  in the release report those combinations are unverified. The 1.0.0
  release-candidate audit verified Debian 13 rootless Docker, an isolated
  temporary standard Docker 29.10.1 engine, real helper, live capture
  (including IPv6 process scope), stress, and packaging locally; GitHub-hosted
  CI jobs and remote CI cells remained unverified because this audit did not
  push branches or trigger remote workflows. Report residual risks and
  unverified combinations honestly rather than treating skips as passing
  evidence.
