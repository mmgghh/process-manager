# Security Model

This document describes the trust boundaries, handled data, privilege model,
and residual risks for `process-manager` v2.0.0. It matches the implementation
in `cmd/`, `internal/`, the helper/man documentation, and
[ADR 0001](adr/0001-capture-backend.md).

## Scope and guarantees

`process-manager` inspects one local Debian 13 host, used from a local terminal
or SSH. Inspection and collection remain read-only by default: browsing never
attaches with `ptrace`, writes to inspected processes, mutates Docker, or
captures packet payload bytes. Version 2 adds explicitly confirmed, one-shot
lifecycle actions from the `x` modal for allowlisted process signals, pinned
systemd service restarts, isolated Docker container restarts, and shell-free
unmanaged restarts; there are no actions outside that confirmed flow, no
automatic retry, and no automatic escalation. It has no persistent daemon,
listening socket, history database, action history, or persisted capture/action
data. The unprivileged TUI must remain usable without root, sudo, Docker, or
capture; elevated access is optional, separated into the
`process-manager-helper` package, administrator-approved, and scoped per view,
capture target, or one-shot action.

## Trust boundaries

1. **Unprivileged TUI process (ordinary user)**
   - Reads procfs, `NETLINK_SOCK_DIAG`, systemd D-Bus, and Docker Engine HTTP
     over local Unix sockets using the user's existing permissions.
   - Runs local-elevation actions as the operator account: same-UID process
     signals, user-manager service restarts, rootless Docker container
     restarts, and unmanaged restarts. It never automatically escalates a local
     action to the helper.
   - Unmanaged restart commands are parsed without a shell and launched
     directly under the operator account with the operator environment; a
     replacement process survives TUI exit and is not reaped or killed after
     launch (the app reaps it while the app runs).
   - Treats all process-, socket-, Docker-, proxy-, and operator-command-supplied
     strings as untrusted display data.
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
   - Users permitted to run the root helper can submit any allowlisted scope,
     including action scopes, directly through this sudoers rule (not only
     through the TUI). Sudoers membership is therefore the authorization
     boundary; TUI confirmations, including the separate SIGKILL confirmation,
     are accident prevention, not a security boundary.
   - Wire protocol v2 is the only accepted version; protocol v1 or any version
     mismatch fails closed. Action scopes are one-shot: 2-minute absolute TTL,
     15-second idle timeout, only `action.execute`, `ping`, and `close`, and a
     single helper-elevated managed action per scope.

3. **Root helper process**
   - Runs as UID 0 with umask 077, working directory `/`, proxy environment
     variables stripped, and stdin/stdout as the only protocol transport.
   - Owns one immutable typed scope per process: process (boot ID + PID + start
     ticks + pidfd), port (host network namespace inode + transport(s) + local
     port + bind address), container (non-symlink Unix engine socket identity +
     full 64-hex container ID + `StartedAt` + init process identity + cgroup ID
     + network namespace inode), or one-shot action (pinned process, systemd
     `.service` unit/main process, or pinned container target).
   - Re-resolves and revalidates pinned identities from trusted kernel/Docker
     state at open and before responses/actions. PID reuse, process exit,
     container restart/stop/removal, engine socket replacement, symlink
     sockets, cgroup or netns mismatch, unit/MainPID mismatch, and methods
     outside the scope allowlist are rejected.
   - Helper action requests must have helper elevation and a managed action kind
     (process signal, system-manager service restart, or container restart);
     local elevation and unmanaged restart commands are rejected before any
     lookup or mutation.

4. **Kernel, procfs, and Docker engine boundary**
   - The TUI depends on normal kernel permission checks (Unix mode, capabilities,
     procfs `hidepid`, Yama `ptrace_scope`, LSMs) and on Docker socket access
     granted by the administrator. It does not try to bypass them.
   - Docker browsing remains GET-only over Unix sockets (`/version`, `/info`,
     `/containers/json`, `/containers/<id>/json`); redirects are refused,
     proxies disabled, response sizes and concurrency bounded. Docker config
     and context files are never read.
   - Docker mutation isolation: the only Docker mutation is a confirmed
     container restart through a separate isolated action client pinned to the
     exact non-symlink Unix engine socket (path/device/inode/mode revalidated)
     that shares no state with the GET-only browsing client, refuses redirects
     and proxies, never reads Docker config/context files, validates fresh
     inspect against full 64-hex ID, `StartedAt`, init process identity,
     cgroup ID, and netns inode, and sends only fixed POST
     `/containers/<id>/restart?t=10` (fixed 10-second stop grace) before bounded
     replacement observation. Local rootless restarts require the operator to
     pin cgroup/netns; helper action scopes may omit cgroup/netns from the
     unprivileged request, and the root helper resolves and pins them from
     privileged procfs/Docker state at scope open, rejects supplied nonzero
     mismatches, fails concretely if unresolved, and revalidates before the
     fixed POST.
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
| Unmanaged restart executable, working directory, and arguments | TUI keyboard | Absolute paths required; control characters rejected; arguments parsed without a shell, variable expansion, globbing, pipes, redirection, or command substitution (quotes/backslash escapes are literal data); limits 64 args / 4096 bytes per arg / 32 KiB total; never sent to the helper; never logged or persisted. |
| Helper wire frames | TUI/client | Strict 4-byte length framing; UTF-8/strict JSON unknown-field and trailing-data rejection; size limits; protocol v2 is the only accepted version and any mismatch fails closed; methods allowlisted; forged target fields and action parameters rejected before lookup. |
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
- Action paths never send unmanaged arguments, environment values, proxy
  credentials, or untrusted labels to the helper or logs. Helper action
  requests carry only pinned typed target identities, an allowlisted signal
  name or fixed action kind, and no action parameters; unmanaged restarts never
  use the helper. A locally launched replacement inherits the operator
  environment only in its own process and is never logged or persisted.
- Docker's HTTP client sets `Proxy: nil` and never reads credential-bearing
  Docker config or context files; the isolated Docker action client also sets
  `Proxy: nil`, refuses redirects, and reads no Docker config/context files.
- sudo/PAM performs terminal authentication; the TUI does not handle or store
  passwords. The helper session TTL is independent from sudo's timestamp cache.
- No credential files or secret stores are read by product code. Tests use
  sentinel values to verify argv, environment, rendered cells, wire payloads,
  and error output do not leak secrets.

## Data retention

None. The tool creates no persistent logs, history database, action history,
or capture store and writes no files under the user's home or system
directories. Snapshots, process details, helper overlays, capture results,
action requests/results, unmanaged arguments, and target identities live only
in process memory. Capture results are retained in memory until cleared
(`Backspace`/`Delete`) or app exit and are discarded on quit; action results
and history are retained in memory until the modal closes or app exit and are
never logged or persisted. Action argv, environment values, proxy credentials,
labels, and request/result details are never logged or persisted. Capture uses
only temporary fixed scripts created with mode 0600 and removed on completion;
no pcap or payload files are produced. No shell history or command file is
written, and nothing is written to inspected processes except through an
explicitly confirmed allowlisted signal, fixed restart request, or replacement
launch. Terminal title, notification, and clipboard channels are not used.

## Lifecycle action model

- **Entry and confirmation.** Actions are offered only by `x` in the Processes
  lens or container detail overlay. The modal names the exact pinned target
  identity and typed plan; target or state changes before execution reject the
  action without sending anything. There is no action hotkey bypass, no
  background action, no automatic retry, and no automatic escalation.
- **Process signals and pidfd identity.** Only `TERM` (default), `HUP`, `INT`,
  and `KILL` are allowlisted; numeric signal values and other names are
  rejected. Process identity is boot ID + PID + kernel start ticks + pidfd,
  revalidated with effective UID before sending exactly one signal on the
  pidfd. `SIGKILL` (`KILL`) requires a separate second explicit confirmation in
  the TUI; that confirmation is accident prevention, not a security boundary.
- **Systemd unit pinning.** Only a `.service` unit whose `GetUnitByPID`
  resolves to that unit and whose `MainPID` equals the pinned `MainProcess` is
  offered. User-manager services restart locally; system-manager services use
  a helper action scope whose restarter is fixed to the system manager,
  revalidates pinned main process/pidfd, and calls fixed
  `RestartUnit("replace")` before bounded replacement observation. Slices,
  scopes, non-owner members, and cgroup-fallback membership are not offered.
- **Docker mutation isolation.** Rootless container restart runs locally;
  standard/system engine restart uses helper elevation. Either path requires
  full 64-hex container ID, `StartedAt`, init process identity, cgroup ID, and
  netns inode, an exact non-symlink Unix engine socket (path/device/inode/mode
  revalidated before and after inspect), fresh inspect matching the pinned
  target, and only fixed POST `/containers/<id>/restart?t=10` with a fixed
  10-second stop grace; the isolated action client shares no state with the
  GET-only browsing client. Local rootless requests pin all fields in the
  operator session; helper action scopes may omit unreadable root-only
  cgroup/netns fields, which the root helper resolves and pins from privileged
  procfs/Docker state at scope open, rejecting any supplied nonzero mismatch and
  revalidating before mutation; failure to resolve is a concrete rejection. No
  images, networks, volumes, or other Docker endpoints can be mutated.
- **Unmanaged restart.** Offered only for operator-owned processes that are not
  confirmed systemd service owners or container main processes, and always runs
  with local elevation under the operator account/environment, never the
  helper and never a shell. Executable and working directory must be absolute;
  arguments are parsed without expansion, globbing, pipes, redirection, command
  substitution, or shell interpolation (quotes/backslash escapes are literal
  data), with limits of 64 arguments, 4096 bytes per argument, and 32 KiB
  total. Cancellation before SIGTERM sends nothing; cancellation after SIGTERM
  prevents launch. Only SIGTERM is sent (no KILL escalation), and the
  replacement launches only after the original is confirmed exited. After
  launch the replacement has its own session and null stdio and survives TUI
  exit; the app does not reap or kill it after launch, though it is reaped while the app runs and the observed replacement identity is recorded in
  memory.
- **Elevation policy and boundary.** Same-UID process signals, user-manager
  service restarts, rootless Docker container restarts, and unmanaged restarts
  are local. Other-UID process signals, system-manager service restarts, and
  standard/system Docker container restarts require helper elevation through a
  fresh one-shot action scope. There is no automatic escalation from local to
  helper, and an action scope is never reused or retried. Because any user
  permitted to run the root helper can submit allowlisted action scopes
  directly, sudoers membership is the authorization boundary; TUI confirmations
  and the SIGKILL second confirmation are accident prevention, not a security
  boundary.
- **No logging or persistence.** Action requests, results, unmanaged arguments,
  target identities, argv, environment values, proxy credentials, labels, and
  action history are memory-only for the current session and are never logged
  or persisted. There is no action history file, audit log, or export. Standard
  sudo/PAM authentication remains the host's audit facility.

## Helper scope and authority limits

- `open` creates the only state and requires exactly one complete target.
  Subsequent methods accept no target identifier; the server rejects unknown
  fields and mismatched session IDs before dispatch.
- Allowlisted methods are `open`, `detail`, `threads`, `sockets`, `proxy`,
  `container`, `capture.start`, `capture.stop`, `action.execute`, `ping`,
  `close`. There is no shell, arbitrary file read, arbitrary path, arbitrary
  signal/write, or arbitrary Docker mutation method; the only mutation method
  is `action.execute` inside a one-shot action scope, with fixed signal
  allowlist, fixed `RestartUnit("replace")`, or fixed container restart POST.
- Wire protocol v2 is the only accepted version and version mismatches fail
  closed. Frame limits are 64 KiB request / 1 MiB response / 16 KiB stream
  event, max 4 concurrent requests, and a 32 requests/second burst limit;
  unknown fields, trailing data, forged target overrides, and action parameters
  are rejected before dispatch.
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
  - Action: `action.execute`, `ping`, `close` only. One-shot helper-elevated
    managed action (process signal, system-manager service restart, or
    container restart); local elevation and unmanaged targets are rejected.
    One `action.execute` takes no parameters, returns one typed result, then
    the helper closes the session and releases pinned descriptors; read and
    capture scopes cannot call `action.execute` and action scopes cannot call
    read/capture methods.
- Session limits: read/capture scopes have an absolute 30-minute TTL,
  60-second idle timeout, and 5-second TUI ping heartbeat; action scopes are
  one-shot with a 2-minute absolute TTL and 15-second idle timeout. There is
  one session per helper process, max 4 concurrent requests, 32 requests/second
  burst limit, and 64 KiB request / 1 MiB response / 16 KiB stream event frame
  limits. Navigation, selection change, `R` revoke, expiry, action result,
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
  to run the no-argument helper as root after sudo authentication, and any such
  member can submit allowlisted read, capture, or one-shot action scopes.
  Site sudo policy may add `NOPASSWD`, broader rules, or other overrides;
  `!use_pty` is a command-specific default that weakens pseudo-terminal
  isolation for this binary. The conffile must remain root-owned mode 0440, the
  helper root-owned mode 0755 non-setuid, and `visudo -cf` must validate edits;
  a writable helper path or incorrect sudoers syntax could enable escalation.
  Removing the helper package leaves the conffile inert until purge.
- **Docker socket authority.** A readable Docker Unix socket can expose container
  metadata; Docker group membership is highly privileged on typical hosts. The
  browsing client is GET-only, refuses redirects, ignores proxies/config files,
  and bounds responses. Local rootless container restart uses a separate
  isolated action client limited to the fixed restart POST, but socket holders
  can already control the engine directly; administrators should treat socket
  access as privileged and grant it only through normal existing permissions or
  approved container scope.
- **Action authorization and unmanaged commands.** Users permitted to run the
  root helper can submit allowlisted action scopes directly, so sudoers
  membership is the authorization boundary; TUI confirmations and the separate
  SIGKILL confirmation only prevent accidents and can be bypassed by a direct
  helper client or by a user with equivalent signal/D-Bus/Docker privileges.
  Any permitted user can request allowlisted signals, system service restarts,
  or container restarts within a pinned helper scope, and no automatic
  escalation or retry is performed. Unmanaged restarts always run as the
  operator account with operator-provided absolute executable/directory/args
  and the inherited operator environment; the operator can choose any runnable
  absolute executable. After launch the replacement survives TUI exit and is
  not reaped or killed by the app (it is reaped by the app while the app runs);
  operators are responsible for the command they confirm.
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
  socket bindings remain available. Confirmed helper-elevated lifecycle
  container restarts are separate from capture: the unprivileged modal may
  offer them from ID/StartedAt/init identity, and the root helper resolves and
  pins the root-only cgroup/netns identity at action-scope open. Shared sockets
  aggregate counters across owners; unowned sockets remain unattributed;
  short-lived flows can be missed between 1-second samples; capture is lossy
  under floods with drops labeled; some zero-copy socket paths are not
  separately probed; proxy launch environment reflects visible initial values
  and does not prove request routing; port 443 alone leaves protocol unknown.
- **Coverage and verification status.** Default tests are unprivileged and
  deterministic; default fixture acceptance never invokes live action
  mutations, sudo, or Docker mutation. Live action gates are explicit opt-ins:
  `PM_TEST_ACTIONS=1` (ordinary-user local process stop and unmanaged
  restart), `PM_TEST_HELPER_ACTIONS=1` with `PM_HELPER_PATH` pointing at the
  built helper (verified to identify `process-manager-helper` and match the
  installed helper byte-for-byte before exercising the exact no-argument
  sudoers rule), and Docker container restart under `PM_TEST_DOCKER_MODE` and
  `PM_TEST_DOCKER_HOST` with an explicit Unix socket. Live Docker, real-helper,
  capture, IPv6, stress, and standard Docker/Debian combinations are likewise
  explicit opt-in gates; until recorded in the release report those
  combinations, including any unrun action gate, are unverified. The 1.0.0
  release-candidate audit verified Debian 13 rootless Docker, an isolated
  temporary standard Docker 29.10.1 engine, real helper, live capture
  (including IPv6 process scope), stress, and packaging locally; those v1
  results do not automatically verify v2 action gates. GitHub-hosted CI jobs
  and remote CI cells remain unverified until run and recorded. Report residual
  risks and unverified combinations honestly rather than treating skips as
  passing evidence.
