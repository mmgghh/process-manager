# process-manager

A fast terminal inspector for local processes, TCP/UDP sockets, Docker port
mappings, and proxy indicators on one Debian 13 (trixie) host, with
explicitly confirmed, one-shot lifecycle actions. Inspection and collection
remain read-only by default. Use it from a local terminal or an SSH session.

**Release status:** Version 2.0.0 is published as GitHub release `v2.0.0` with
the Debian package pair (`.deb`) and per-user tarball attached.
It is not a signed release. Release notes are in
[docs/release-notes-2.0.0.md](docs/release-notes-2.0.0.md); the 1.0.0 release
notes remain in [docs/release-notes-1.0.0.md](docs/release-notes-1.0.0.md).
Live action/helper/Docker/capture gates not run in this workspace are recorded
as unverified in the 2.0.0 notes.

## What it does and does not do

**It does:**

- Browse local processes with PID, CPU%, RSS, user, Linux state, systemd unit or
  container label, and command; search, filter, sort, reverse, switch between a
  flat list and parent-child tree, and toggle kernel threads.
- Inspect process details on demand: overview, threads, sockets, Docker
  container labels/mappings, and proxy launch/observed endpoint evidence.
- Enumerate local IPv4/IPv6 TCP and UDP sockets with visible process ownership,
  shared/unowned states, TCP rate estimates, and Docker port bindings.
- Discover local Docker engines over Unix sockets with GET-only requests and
  label standard vs rootless engines, host-network containers, and rootless
  forwarder attribution without guessing backend ownership.
- Optionally request administrator-approved, scoped restricted reads through
  the separately packaged root-only helper.
- Optionally run bounded, metadata-only timed traffic capture for a process,
  local port, or container through the helper and fixed `bpftrace` scripts.
- Execute explicitly confirmed, one-shot lifecycle actions from `x` in the
  Processes lens or container detail overlay: allowlisted process signals
  (`TERM` default, `HUP`, `INT`, `KILL` with a separate SIGKILL second
  confirmation), pinned systemd service restarts, isolated Docker container
  restarts, and shell-free local unmanaged restarts.

**It does not:**

- Run lifecycle actions without explicit confirmation, retry or escalate an
  action automatically, or log/persist action history, argv, environment
  values, credentials, or labels.
- Attach with `ptrace`, write otherwise to inspected processes, mutate Docker
  beyond the single confirmed container restart POST, or capture packet
  payloads. Capture records endpoints, timestamps, byte counts, and coverage
  metadata only.
- Run a daemon, listen on a socket, set a setuid bit, persist history, or save
  capture/action results to disk.
- Connect to remote hosts or Kubernetes APIs, read Docker config/context files,
  or shell out to `ps`, `procs`, `ss`, `systemctl`, `docker`, or `iproute2`.
- Automatically re-authorize an expired/closed helper scope, grant Docker group
  membership, or escalate a local action to the root helper.

## Terminal example

Illustrative 120x40 layout from synthetic fixture data; host, PIDs, and values
vary. The footer includes helper/capture shortcuts because the shipped TUI
wires the optional sudo launcher; without the helper package those actions show
an actionable error and ordinary browsing still works.

```text
 Process Inspector · debian13 · watch 1s · data 0.3s old · sort cpu% desc                                            2/2
[1 Processes] [2 Ports]  / nginx  [ ] Match case  [ ] Exact name  match: name
 Target: process 101 nginx
------------------------------------------------------------------------------------------------------------------------
     PID     CPU%     RSS USER     STATE UNIT / CONTAINER     COMMAND           | Details · 101 nginx · nginx.service
>    101    12.5%    184M www      S     nginx.service        nginx             |[Overview] Threads Sockets Docker Proxy
    1180     0.0%     12M root     S     ssh.service          sshd              |State S
    ...                                                                       |RSS 184 MiB · PSS loading...
                                                                              |Swap 4.0 MiB · PSSSwap loading... · SmapsSwap loading...
                                                                              |Threads 4
                                                                              |PID 101 · PPID 0 · user www · started 2026-12-21 07:49 · uptime 2d 04:11
                                                                              |Executable /usr/sbin/nginx
                                                                              |Arguments hidden — press v to reveal (may contain secrets)
                                                                              |Unit nginx.service (service owner)
------------------------------------------------------------------------------------------------------------------------
 1/2  / search  f filter  x Stop/restart (confirmed)  Enter detail  a approve  c capture  R revoke  ? help  q quit
```

Layouts at 110 columns or wider use a master table plus right detail pane;
narrower terminals switch between the list and a full-screen detail pane with
`Enter` and `Esc`. Color is never the only meaning: missing, restricted, stale,
and denied values always carry text labels, and `NO_COLOR` selects the
monochrome theme.

## Requirements

- **Host OS:** Debian 13 (trixie), Linux 6.12 LTS, cgroup v2, x86_64/arm64
  static binary. One local host per session; local terminal or SSH only.
- **Unprivileged basic use:** an ordinary user account, procfs, and
  `NETLINK_SOCK_DIAG`. No root, sudo, Docker, or helper is required. No runtime
  dependency on Go, Docker CLI, procps, or iproute2.
- **Docker (optional):** a local Docker Engine Unix socket readable by your
  user: rootless `/run/user/<uid>/docker.sock` or system
  `/var/run/docker.sock`, or an absolute `DOCKER_HOST=unix:///path` (TCP and
  other schemes are rejected). `docker.io` is optional (`Suggests` in the helper
  package).
- **systemd (optional):** system/user D-Bus managers for unit membership;
  cgroup fallback is labeled when D-Bus is unavailable.
- **Helper (optional):** the separately packaged root-only
  `process-manager-helper` binary at `/usr/libexec/process-manager/helper`, plus
  `/usr/bin/sudo` and an administrator-installed sudoers rule. It enables
  restricted details and is required for capture.
- **Capture (optional, opt-in):** the helper, `/usr/bin/bpftrace` at exact
  tested version `v0.23.2` (Debian 13 `bpftrace 0.23.2-1`), readable kernel BTF
  at `/sys/kernel/btf/vmlinux`, no kernel lockdown, cgroup v2, and root helper
  context. The helper package `Recommends: bpftrace (>= 0.23.2~)`.
- **Building from source:** Go 1.26.0 or newer (required by
  `github.com/gdamore/tcell/v3 v3.6.0`; Debian 13 main's Go 1.24 is too old —
  use `trixie-backports` or the official Go toolchain). Users of packages/tarballs
  never need Go installed.

## Quick start

The packaging scripts and artifacts are included in this checkout:
`scripts/build-deb.sh` builds the `.deb` pair,
`scripts/check-offline-build.sh` verifies the offline vendored build, and
`make package-user` / `scripts/package-user.sh`, `scripts/install-user.sh`,
and `scripts/uninstall-user.sh` build and manage the per-user tarball. The
command contracts below match those scripts; you can also build from source
with `make build`.

### Build and run from source

```sh
make build
./dist/process-manager --version
./dist/process-manager
```

`make build` produces static `dist/process-manager` and
`dist/process-manager-helper`. `process-manager` requires an interactive TTY
on stdin and stdout; `--version` and `--help` work anywhere. Run
`./dist/process-manager-helper --version` to check the helper binary without
root.

### Per-user install and uninstall

`make package-user` builds `dist/process-manager_<version>_linux_<arch>.tar.gz`
with `bin/process-manager`, docs, the man page, install/uninstall scripts, and
`SHA256SUMS`. The installer needs no sudo or network and defaults to
`${PREFIX:-$HOME/.local}`; `--force` permits overwriting a pre-existing
unlisted file. It installs `bin/process-manager`,
`share/man/man1/process-manager.1`, docs under `share/doc/process-manager/`,
and an `install-manifest`; the uninstaller removes only manifest-listed files
under the prefix.

```sh
make package-user
tar -xzf dist/process-manager_<version>_linux_<arch>.tar.gz
cd process-manager_<version>_linux_<arch>
sha256sum -c SHA256SUMS
./install-user.sh --prefix "$HOME/.local"
"$HOME/.local/bin/process-manager"
./uninstall-user.sh --prefix "$HOME/.local"
```

`./install-user.sh` with no arguments uses `${PREFIX:-$HOME/.local}`. `--force`
is available for explicit overwrite; `PREFIX` may be set instead of `--prefix`.
Basic inspection works immediately after install without helper, sudo, or
Docker. The tarball is built by `scripts/package-user.sh`; its
`install-user.sh`/`uninstall-user.sh` and `scripts/tests/user-install_test.sh`
are maintained in `scripts/`. The tarball includes normalized timestamps
(`SOURCE_DATE_EPOCH`), `SHA256SUMS`, and checksum verification instructions.

### Debian package install, remove, and purge

`scripts/build-deb.sh` builds the `.deb` pair `process-manager_<version>_<arch>.deb`
and `process-manager-helper_<version>_<arch>.deb` from a vendored tree with
offline flags (`GOFLAGS=-mod=vendor`, `GOTOOLCHAIN=local`, `GOPROXY=off`). The
main package installs `/usr/bin/process-manager`, `process-manager(1)`, docs,
and `THIRD_PARTY_NOTICES.md`, and `Recommends: process-manager-helper`. The
helper package installs `/usr/libexec/process-manager/helper`,
`process-manager-helper(8)`, `/etc/sudoers.d/process-manager` (mode `0440`
`root:root`, validated with `visudo -cf`), and docs/notices; it `Depends: sudo`
and `Recommends: bpftrace (>= 0.23.2~), process-manager`, `Suggests: docker.io,
systemd`. There are no maintainer scripts, services, timers, or setuid bits.

```sh
sudo apt install ./process-manager_<version>_<arch>.deb
sudo apt install ./process-manager-helper_<version>_<arch>.deb
process-manager --version
process-manager
sudo apt remove process-manager
sudo apt remove process-manager-helper
sudo apt purge process-manager-helper
```

The self-published source package uses Debian source format `3.0 (native)`
with the vendored Go module tree included in the packaging source; archive
sponsorship would require a non-native format with an upstream orig tarball.
Stock Debian 13 main's Go 1.24 cannot build tcell v3.6.0, so packaging needs
Go 1.26+ (for example `trixie-backports` or the official toolchain);
`scripts/build-deb.sh` locates and verifies Go >= 1.26 and builds offline with
`GOFLAGS=-mod=vendor GOTOOLCHAIN=local GOPROXY=off CGO_ENABLED=0`.
Installing the helper package is the administrator's opt-in; the main package
never pulls it in automatically. `apt remove process-manager-helper` removes
the binary and leaves `/etc/sudoers.d/process-manager` as a conffile (inert
while the binary is absent); `apt purge process-manager-helper` removes the
conffile too. Removing the main package leaves helper behavior unchanged.
Validate the rule after installing or editing with:

```sh
sudo visudo -cf /etc/sudoers.d/process-manager
stat -c '%a %U:%G' /etc/sudoers.d/process-manager
/usr/libexec/process-manager/helper --version
```

Verification scripts for this contract are `scripts/tests/deb-smoke.sh` and
`debian/tests/smoke` (Task 18).

## Keyboard reference and lenses

Two top-level lenses keep search unambiguous: **Processes** and **Ports**.

### Global and lens keys

| Key | Action |
| --- | --- |
| `1`, `2` | Switch to Processes or Ports lens. |
| `/` | Search active lens. Tab/Shift-Tab move between text, Match case, and Exact name; Space/Enter toggles a selected checkbox; Enter on text closes input; Esc clears and closes. |
| `f` | Filters. Processes: owner, unit, state, recent CPU, container. Ports: protocol, state, owner, container. Tab/Shift-Tab fields, typing edits, Space/x/Enter/arrows toggle or cycle, Enter closes, Esc clears and closes. |
| `s` | Cycle Processes quick sort: CPU, RAM, swap. |
| `S` | Reverse Processes sort. |
| `t` | Processes parent-child tree. Matching rows with nonmatching ancestors show dimmed, nonselectable context rows that are not counted in match totals. |
| `k` | Move up; if kernel threads exist or are shown, toggle kernel-thread visibility instead. In Ports or detail Threads/Sockets tabs it moves up. |
| `K` | Toggle kernel threads in Processes. |
| Up/Down, `j`, PgUp/PgDn, Home/End | Navigate rows, threads, or socket detail entries. `j` moves down; `k` moves up when not toggling kernel threads. |
| Tab / Shift-Tab | Cycle detail tabs (Overview, Threads, Sockets, Docker, Proxy) when detail is focused; move search/filter fields while entering input. |
| Enter | Focus/inspect details; in Ports, inspect selected owner or open its container; in detail Sockets, jump to Ports for that socket; in detail Docker, open container details. |
| Esc | Clear search/filters, leave detail focus, close picker/modal, return to previous navigation target, or return to Processes. |
| `v` | Reveal/hide full arguments in Overview; hidden again on target change or leaving detail. |
| `C` | Open container details for selected process, or open searchable container picker (type filter, arrows/PgUp/PgDn/Home/End move, Enter select, Esc close). |
| `e` | Proxy tab: enter an operator-supplied endpoint `host:port`. |
| `d` | Proxy tab: explicitly resolve hostnames for known endpoints (bounded, never implicit). |
| Space | Pause/resume watch polling. Pause keeps an approved helper session and heartbeat alive. |
| `r` | Refresh now. |
| `?` | Help overlay; Esc or `?` closes. |
| `a` | Approve a read-only helper session for the current target. |
| `c` | Open timed metadata-only capture (explicit Start required). |
| `R` | Revoke the active helper session. |
| `x` | Lifecycle actions: open the confirmed action modal in the Processes lens or container detail overlay. Choose an action/signal and confirm; `SIGKILL` requires a separate second confirmation. |
| Container detail overlay | Esc back; `1`, `2`, `a`, `c`, `R`, `x`, `q`. |
| `q`, Ctrl-C | Quit and restore terminal; Ctrl-C works in modals. |

### Approval and capture modal keys

- **Approval confirmation:** `y`/`Y`/`Enter` confirm (or retry after failure);
  `n`/`N`/`Esc` cancel when not waiting for sudo/helper opening.
- **Capture configuration:** Tab/Shift-Tab fields; Left/Right or `t` cycles
  target kind process / local port / container; `1`, `2`, `3` select kind
  directly; container search field types to filter, arrows/PgUp/PgDn/Home/End
  move, Enter selects; TCP/UDP toggles with Enter/Space/`x`/`t`/`u`; remote
  address (numeric IPv4/IPv6), remote port (numeric), and duration (seconds
  `1`–`60`, default `10`) are typed; on Start, Enter/Space/`s`/`S` starts.
  Esc cancels configuration; `q`/Ctrl-C quits.
- **Capture running:** `x`/`X` stops early; Esc toggles the stop prompt (x
  confirms stop, Esc keeps running); arrows/PgUp/PgDn/Home/End scroll flows.
- **Capture finished/unavailable:** Esc closes while retaining results in
  memory; Backspace/Delete clears retained results and closes; arrows scroll.
  Results last only for the terminal session and are cleared on app exit.
- **Lifecycle action modal:** action list navigation via Tab/Shift-Tab,
  Up/Down, `j`/`k`, or `1`-`9` select offered actions; Left/Right or `s`
  cycle a signal when a process signal action is selected (when the process
  signal action is the only offered action, `1`-`4` also select a signal
  directly); Enter/`y` chooses or confirms; Esc/`n` cancels. In unmanaged configuration, Tab/arrows
  select executable, working directory, or arguments; typing edits,
  Backspace/Delete erases, Enter reviews the request, and Esc cancels. The
  confirmation shows target identity, elevation, and warnings; `SIGKILL`
  requires a separate second explicit confirmation. While running, navigation
  is blocked and `q`/Ctrl-C quits. On results, Esc closes; results and history
  are memory-only.

### Processes lens

Rows show PID, CPU%, RSS, swap (when the terminal is wide enough), user, Linux
state, systemd unit/container, and command. Kernel threads are hidden by
default (`PF_KTHREAD` detection); individual threads are on the Threads tab.
Sorting is stable by CPU, RSS, or the quick swap estimate; search matches
reported name, executable filename, and arguments, ranks exact/best matches
first, and shows the matched field. Filters combine owner, unit, state, recent
CPU use (measurable CPU time in the previous interval, even if currently
sleeping), and container. The first sample of a new process is `waiting`, never
0%.

Process identity is `(boot ID, PID, kernel start ticks)`. Snapshots and
on-demand details revalidate identity; stale results from an old generation
never paint a new row. A selected process that exits keeps its last reading
labeled `Exited`; a reused PID starts fresh. Details also show RSS, PSS,
PSSSwap, SmapsSwap, threads, PPID, user, start time, uptime, executable, and
hidden-by-default arguments; PSS/swap fields are on-demand and may be
restricted. systemd resolves system and user managers over D-Bus; a unit is
"service owner" only when it is a `.service` whose `MainPID` equals the
process, otherwise membership is labeled, with cgroup fallback labeled when
D-Bus is unavailable.

### Ports lens

Rows show local endpoint, TCP/UDP, IPv4/IPv6 family, socket state, visible
owners, Docker mapping, and TCP rate. Rows are ordered by local port; within a
port, listeners and unconnected sockets sort before other states. Search covers
local port, protocol, family, address, owners, and container/binding fields.
Detail shows remote endpoint, owners, rate evidence, and Docker bindings.
TCP rates are sampled deltas of acknowledged/received byte counters; first
samples, counter resets, unavailable counters, shared sockets (counters cover
all owners), and UDP (no sampled rate) have explicit labels. Owners come from
readable `/proc/<pid>/fd` socket links; shared owners are all retained and
unowned sockets remain visible rather than dropped.

### Docker semantics and rootless vs standard caveats

Engine discovery tries `DOCKER_HOST` (only absolute `unix://` path; TCP/other
schemes produce a typed rejection), then `/run/user/<uid>/docker.sock`, then
`/var/run/docker.sock`. Each candidate is probed with GET `/version` and
labeled rootless/system/unknown from `/info`/socket path; the first available
engine supplies the snapshot and all statuses remain visible for degraded
reporting. The client uses only GET `/version`, `/info`, `/containers/json`,
and `/containers/<id>/json`, refuses redirects, sets `Proxy: nil`, bounds
responses and concurrent inspects, and never reads `~/.docker/config.json` or
context files. A stopped container is labeled `Exited`; unknown/shared `none`
or `container:` network modes and malformed records are labeled incomplete or
unknown; stale snapshots are labeled stale. Processes match containers by
container ID or host PID, not by name. A process's Docker tab shows host PID and
reconciled container PID when available (Docker inspect/NSpid evidence; missing
is labeled unavailable).

- **Standard Docker:** bridge-published host ports are joined to containers by
  transport/port/host-address compatibility and labeled `observed`; host-network
  containers share the host network namespace, so host socket enumeration is the
  source and is labeled `host network`. The 1.0.0 release-candidate audit
  verified an isolated standard Docker 29.10.1 engine locally on Debian 13
  (mode assertion, loopback TCP/UDP workload, mapping/PID translation, and
  container cleanup all passed); GitHub-hosted Ubuntu standard Docker CI remains
  an external CI cell recorded in the release report. With standard rootful
  Docker, an ordinary unprivileged user normally cannot stat a root-owned
  container's `/proc/<pid>/ns/net` (ptrace access check), so the container
  network-namespace inode is explicitly unavailable and container-scope
  approval/capture reports an incomplete container scope unless site
  permissions allow reading it; host/container PID translation, cgroup ID,
  mappings, and bindings remain available. Confirmed lifecycle container
  restarts are separate: an unprivileged TUI session may offer helper-elevated
  standard Docker restart from the known full container ID, `StartedAt`, and
  init process identity even when root-only cgroup/netns fields are unreadable;
  the root helper resolves and pins them from privileged procfs/Docker state at
  action-scope open, rejects any supplied nonzero mismatch, revalidates
  immediately before the fixed POST, and fails concretely if it cannot resolve
  them. Rootless Docker exposes the netns inode to its owner and supports
  approved container scope.
- **Rootless Docker:** host networking can use the RootlessKit namespace rather
  than the host network namespace (as in the tested Debian 13 rootless
  configuration; Docker versions/modes differ), so host socket enumeration will
  not show those listeners. Rootless host-network containers are labeled
  `Host network: Restricted — rootless host network namespace not visible on
  host` rather than assumed to be host sockets; engine version/mode from
  `/version` and `/info` are shown. Published rootless ports are often owned on
  the host by a port forwarder such as `rootlesskit`; the mapping is shown, but
  the backend process is labeled `rootless forwarder — Restricted` rather than
  attributed to the container. Approving a container scope lets the helper enter
  the pinned container netns and attribute container-namespace endpoints and
  backend process; the UI never claims container ownership from a host listener
  alone. Unsupported or unverified rootless variants surface
  unavailable/incomplete/unknown/restricted labels instead of inferred
  ownership.

### Proxy semantics

The Proxy tab reads only allowlisted keys from the selected process's
`/proc/<pid>/environ` (`HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `NO_PROXY`, and
lowercase forms), labeled as **launch settings**. `NO_PROXY` is shown as plain
text; proxy URLs have userinfo, query, and fragment stripped and invalid values
are replaced with `<invalid proxy value>`. Raw environment values never reach
the screen, helper wire response, or logs. Credentials are never stored. For
other users' processes the environment is usually `Restricted` until a process
scope is approved; even then the helper returns only redacted allowlisted
settings. Observed endpoint evidence is separate: enter a known proxy endpoint
with `e` (`host:port`); visible local listeners and established peers/endpoints
matching it are associated as evidence. `d` performs explicit bounded hostname
resolution (`2s`); polling never performs DNS. Port 443 alone leaves protocol
`protocol unknown`. There is no per-request route verification; routing is
reported unknown.

## Lifecycle actions and confirmation

Version 2 adds optional, explicitly confirmed, one-shot lifecycle actions in
addition to inspection. Inspection and collection remain read-only by default;
no action runs without the `x` action modal and an explicit confirmation. Press `x` in the Processes lens or the container detail overlay (Ports lens and
process detail tabs do not offer actions). The modal names the exact pinned
target identity and offers only actions allowed by its typed plan; unavailable
actions show a fixed reason. Target identity or state changes before execution
reject the action without sending anything.

### Actions, signals, and elevation

- **Stop process (signal):** `x` offers allowlisted signals `TERM` (default),
  `HUP`, `INT`, and `KILL`; numeric signal values and other signal names are
  rejected. Left/Right or `s` cycle signals when the process signal action is
  selected; when the process signal action is the only offered action, `1`-`4`
  also select a signal directly. SIGKILL requires a separate second explicit confirmation
  warning that it cannot be caught and kills the pinned process immediately.
  Targets are pinned by boot ID, PID, start ticks, effective UID, and pidfd; the
  process is revalidated before one signal is sent and there is no automatic
  retry or escalation.
- **Local vs helper elevation:** Actions for the operator's own UID (process
  signal, user systemd service restart, rootless Docker container restart, and
  unmanaged restart) run locally under the operator account (local elevation).
  Process signals for another UID, system systemd service restarts, and
  standard/system Docker container restarts use helper elevation through a
  fresh one-shot action scope opened by the same sudo/helper launcher. There is
  no automatic escalation from local to helper elevation; a helper-elevated
  action is never retried automatically and its helper connection closes when
  the single result arrives. Helper action scopes use protocol v2 and are
  one-shot: grant only `action.execute`, `ping`, and `close`, absolute
  2-minute TTL, 15-second idle timeout, and close after one `action.execute`
  result. Read/capture scopes reject `action.execute`, and action scopes reject
  read/capture methods. Wire version mismatches fail closed, so install
  matching `process-manager` and `process-manager-helper` versions.
- **Restart service:** Restarts only a confirmed `.service` owner whose systemd
  `MainPID` matches the pinned process. User-manager services restart locally;
  system-manager services restart through a helper-pinned system scope using
  fixed `RestartUnit("replace")`, after re-verifying unit ownership and main
  PID. Slices, scopes, non-owner members, and cgroup-fallback membership are
  not offered.
- **Restart container:** Restarts only a complete pinned container target
  (full 64-hex container ID, `StartedAt`, init process identity, and exact
  non-symlink Unix engine socket whose path/device/inode/mode are revalidated)
  plus cgroup ID and network namespace inode. Local rootless restarts require
  the operator session to read and pin all those fields. Standard/system
  containers require helper elevation; when the unprivileged session cannot
  read root-owned cgroup/netns entries, it may still offer helper restart from
  ID/`StartedAt`/init identity and the helper resolves and pins the missing
  cgroup/netns identity from privileged procfs/Docker state at scope open,
  rejecting supplied nonzero mismatches and revalidating before mutation.
  The isolated Docker action client shares no state with the GET-only browsing
  client, refuses redirects and proxies, never reads Docker config/context
  files, validates fresh inspect, and sends only the fixed
  `POST /containers/<id>/restart?t=10` (fixed 10-second stop grace) with a
  restart timeout covering that grace plus margin. It then polls bounded fresh
  inspect for a replacement instance. Rootless containers restart locally;
  standard/system containers require helper elevation.
- **Restart unmanaged command:** Offered only for an operator-owned process
  that is neither a confirmed systemd service owner nor a container main
  process, and always runs with local elevation under the operator account and
  operator environment; it never invokes a shell and never escalates to the
  helper. The modal requires an absolute executable path,
  absolute working directory, and arguments parsed without a shell: quotes and backslash escapes
  are literal data; unquoted pipes, redirection, globbing, command
  substitution, and other shell metacharacters are rejected; there is no
  variable expansion, glob expansion, or shell interpolation. The original
  process is sent only `SIGTERM` (no `SIGKILL` escalation); cancellation before
  the signal sends nothing, and cancellation after the signal or a non-exited
  original prevents launch. The replacement is started only after the original
  process is confirmed exited, directly with the executable and parsed argv,
  no shell, null standard streams, and its own session. Once launched, the
  replacement survives TUI exit and is not reaped or killed by the app after
  launch; it is reaped by the app while the app runs.

Every action modal shows warnings where relevant: stopping/restarting a
container main process affects all processes in the container/PID namespace;
container restart stops all processes in the container with the fixed 10s
grace; helper elevation runs exactly one action through a fresh one-shot action
scope and is never retried automatically; helper unavailability is shown inline;
and unmanaged restart depends on operator-provided executable, directory, and
parsed arguments without a shell or helper escalation.

Helper action scopes are one-shot with an absolute 2-minute TTL and 15-second
idle timeout. Users permitted to run the root helper can submit any allowlisted
scope, including action scopes, directly through the sudoers rule; sudoers
membership is the authorization boundary. TUI confirmations, including the
separate SIGKILL second explicit confirmation, are accident prevention, not a
security boundary.

Every action result, confirmation, unmanaged argument, and target identity is
shown in memory only for the current session. Action history, argv,
environment values, proxy credentials, labels, and request/result details are
never logged or persisted; results are refreshed from fresh state after an
action. There is no automatic retry, no action history file, and no export.

## Approval, helper setup, and security model

The helper is a separately packaged, root-only stdio binary; it is not setuid,
has no daemon or listening socket, and launches only through an exact sudoers
rule. Administrator setup is opt-in (package installation validates the rule):

```sh
sudo apt install ./process-manager-helper_<version>_<arch>.deb
sudo visudo -cf /etc/sudoers.d/process-manager
sudo stat -c '%a %U:%G' /etc/sudoers.d/process-manager   # expect: 440 root:root
```

The installed `/etc/sudoers.d/process-manager` rule is:

```sudoers
Defaults!/usr/libexec/process-manager/helper !use_pty
%sudo ALL=(root) /usr/libexec/process-manager/helper ""
```

Adjust `%sudo` if the site uses another administrator group. The empty quoted
argument permits only the no-argument helper and does not disable the user's
sudo authentication unless an administrator separately configures that.
`!use_pty` is scoped to this command so sudo does not wrap the stdio protocol
in a pseudo-terminal; do not apply it globally. For a manual installation,
place a root-owned 0755 helper at `/usr/libexec/process-manager/helper`, create
the mode `0440` root:root sudoers file with that exact content, and validate it
with `sudo visudo -cf /etc/sudoers.d/process-manager`. Verify the helper works
with `/usr/libexec/process-manager/helper --version`; serving mode requires
root and refuses ordinary callers. Helper smoke test (explicit opt-in):

```sh
PM_TEST_HELPER=1 PM_HELPER_PATH="$PWD/dist/process-manager-helper" bash scripts/tests/helper-smoke.sh
```

`helper-smoke.sh` validates `PM_HELPER_PATH`, verifies it identifies
`process-manager-helper` and matches the installed
`/usr/libexec/process-manager/helper` byte-for-byte, then invokes only that
installed path through the exact no-argument sudoers rule using protocol v2
frames (version 1 frames are rejected by the helper).

Pressing `a` (or starting capture with `c`) opens a confirmation naming the
exact target identity (process boot/PID/start ticks, local port+netns+bind or
protocols, or container ID/engine/init PID/cgroup/netns), allowed operations,
read-only/metadata-only statement, and 30-minute TTL. On confirm the TUI
suspends the terminal, runs `/usr/bin/sudo -v`, then `/usr/bin/sudo -n -- /usr/libexec/process-manager/helper`
with empty argv and pipes only; resume is paired on success and failure. The
helper rejects unknown JSON fields, oversized frames, unknown methods, forged
target fields, and target identity changes. Wire protocol v2 is the only
accepted version; mismatches fail closed. Read/capture scope limits: 64 KiB
request / 1 MiB response / 16 KiB stream event; 4 concurrent requests;
32 requests/s burst; 30-minute absolute TTL; 60-second idle timeout; 5-second TUI
ping heartbeat; one immutable scope per helper process. A process scope pins
boot ID/PID/start ticks with pidfd and allows detail, threads, sockets, proxy,
capture, ping, close. A port scope pins host netns inode/protocol/local port/bind
address and allows sockets, capture, ping, close only. A container scope pins
non-symlink engine socket identity, full 64-hex ID, `StartedAt`, init PID
identity, cgroup ID, and netns inode and allows container, sockets, capture,
ping, close. Read/capture sessions end on navigation, selection change, `R`
revoke, expiry, heartbeat loss, helper death, or app exit; pause keeps the
session and heartbeat alive but stops polling; restricted fields remain
explicitly labeled and are never re-authorized automatically. A session's
approval is tied to the current view and target, so changing selection or lens
requires a new approval.

Helper elevation for lifecycle actions uses protocol v2 and a separate
one-shot action scope: `open` pins exactly one helper-elevated managed action
(process signal, system service restart, or container restart) and the grant
allows only `action.execute`, `ping`, and `close`. The action scope has an
absolute 2-minute TTL and 15-second idle timeout, accepts no action parameters
or unknown fields, executes one action, returns one typed result, and then the
helper closes the session and releases pinned descriptors. Read/capture scopes
reject `action.execute`, and action scopes reject read/capture methods. Users
permitted to run the root helper can submit any allowlisted scope, including
action scopes, directly through the sudoers rule; sudoers membership is the
authorization boundary. TUI confirmations, including the separate SIGKILL
second explicit confirmation, are accident prevention, not a security boundary.
No action is retried or escalated automatically.

The full trust-boundary analysis, credential handling, data-retention
statement, and residual risks (root helper reads kernel data; compromised root
helper is root; terminal emulator trust; procfs `hidepid`; sudo config; capture
backend privileges; action authorization and unmanaged commands) are in
[docs/security-model.md](docs/security-model.md). No data is persisted:
snapshots, capture results, action requests/results, unmanaged arguments, and
target identities are in memory only and discarded on modal close or exit; no
logs, action history, history files, or pcap files are written; argv,
environment values, credentials, labels, and action history are never logged or
persisted.

## Capture workflow and backend semantics

Capture is opt-in, metadata-only, and never starts implicitly. It requires the
approved helper and the fixed capture backend described below.

### Workflow

1. Install/configure the helper and ensure `/usr/bin/bpftrace` is the tested
   Debian 13 version `bpftrace v0.23.2`; verify kernel BTF/lockdown/cgroup v2
   prerequisites.
2. Select a process (Processes lens), a local port (Ports lens), or a container
   (container detail overlay or searchable picker), then press `c`.
3. In the modal, confirm or change the target kind (process, local port, or
   searchable container; container capture requires its own complete container
   scope), choose TCP and/or UDP (both default), optionally type a numeric IPv4
   or IPv6 remote address and/or remote port, and set duration (default `10`,
   allowed `1`–`60` seconds).
4. Review the exact target scope and declared byte semantics, then select Start
   (`Enter`/Space/`s`). Starting opens a helper session for that target's scope
   through the same sudo/approval path; there is no implicit capture during
   browsing.
5. While running, the view shows remaining time, scope/protocol/byte semantics,
   coverage counters (`observed`, `flows`, `dropped`, `unsupported`,
   `out-of-scope`), and a virtualized flow table sorted by total bytes
   descending with first/last timestamps (UTC), protocol, endpoints,
   sent/received bytes, and attribution. `x` stops early; `Esc` opens a stop
   prompt.
6. The terminal summary reason is `completed`, `cancelled`, `expired`,
   `target_exited`, `provider_unavailable`, or `provider_error`. Results remain
   in memory until cleared with Backspace/Delete or app exit and are never
   persisted.

### Backend and byte semantics

The selected backend is `bpftrace` per
[ADR 0001: Capture backend selection](docs/adr/0001-capture-backend.md):
fixed embedded scripts (no user text or shell interpolation, numeric-only
validated placeholders), exact path `/usr/bin/bpftrace` (never `PATH`), exact
tested version `bpftrace v0.23.2`, never `--unsafe`, root helper context,
readable `/sys/kernel/btf/vmlinux`, no kernel lockdown, cgroup v2, and Linux
6.12 BTF layout. Capability probe errors distinguish missing executable,
inaccessible/non-executable file, version probe failure, unsupported bpftrace
version, kernel BTF unavailable, kernel lockdown active, cgroup v2 unavailable,
root required for BPF probe, and smoke probe failure. Missing/denied/unsupported
is shown as `Capture unavailable — <reason>`; it is never an empty successful
capture.

The declared byte scope is **`socket_app_bytes`** (no payload bytes are read or
emitted):

- `sent` = bytes returned by `tcp_sendmsg`/`udp_sendmsg` — application bytes
  accepted into the socket transmit path.
- `recv` = bytes returned by `tcp_recvmsg`/`udp_recvmsg` or bytes moved from the
  socket receive queue by `tcp_splice_read` (needed for rootlesskit port
  forwarding). UDP receive bytes are measured when the datagram is dequeued for
  the `udp_recvmsg`/`recvfrom` path (`__skb_try_recv_from_queue`), so a blocking
  receive call already in progress when capture attaches is still covered.
- Counts exclude IP/TCP/UDP headers, loopback Ethernet framing, TCP
  handshakes/control packets, and retransmissions; they are payload bytes on the
  socket application path, not frame/wire bytes. In the ADR live comparison,
  7000 TCP socket payload bytes vs 7676 wire bytes on loopback differ by 676
  bytes of headers/control frames; 3500 UDP bytes vs 3584 wire bytes differ by
  84 bytes. `network_bytes` exists in the provider contract but is not claimed
  by this backend.
- Other zero-copy paths (sendfile/sendpage variants, kernel TLS, io_uring socket
  paths) are not separately probed; kernel/bpftrace version changes require
  retesting the BTF/smoke gate. IPv6 TCP/UDP probes are included in the product
  script; live IPv6 process-scope capture passed the 1.0.0 release-candidate
  gate, while container IPv6 capture and standard Docker container-scope
  capture were not live-verified (standard Docker container scope is also
  limited by unprivileged netns access above).

### Coverage, drops, and failure labeling

- Provider encapsulation coverage labels are `observed_in_scope`, `shared`,
  `unowned`, and `aggregated`; the product bpftrace supervisor post-filters
  events to the pinned target scope and emits `observed_in_scope` for retained
  flows. The parser counts `PM_UNSUP` as unsupported, records outside the
  pinned target as out-of-scope, and `Lost N events` as dropped observations.
  ADR 0001 records the live spike attribution labels (`container_process`,
  `rootless_forwarder`, `observed_process`, `unowned_or_exited`) and the
  rootless split; the UI joins Docker mappings and labels host forwarder
  attribution restricted rather than inferring container ownership.
- Dropped/unsupported/out-of-scope counts are surfaced separately and marked
  as incomplete coverage; they are never folded into a clean zero. Clean zero
  traffic is shown only for `completed` with zero observations, flows, drops,
  unsupported, and out-of-scope records. Malformed/out-of-order/late records and
  output limits end with `provider_error`; unavailable backend ends with
  `provider_unavailable`; target exit ends with `target_exited`; stop ends
  `cancelled`; duration expiry ends `expired`.
- Remote address/port filtering is done in the helper in Go on parsed numeric
  endpoints (IPv4 or IPv6, optional; port 1–65535), never inside the script.
- Bounds: 4096 bytes/line, 100,000 records, 4096 retained flows, 8 MiB output,
  60 seconds elapsed; stderr capped at 8 KiB. The backend runs in its own
  process group with parent-death SIGTERM; the helper kills SIGTERM then SIGKILL
  after a grace period and always reaps on stop, expiry, target exit, session
  close, EOF, failure, or shutdown. At most 4 updates/second plus terminal
  summary are emitted.
- Cost: background compile/attach is ~1.3–1.5 s and teardown ~1.0–1.3 s, with
  ~135–145 MiB RSS because Debian `bpftrace` links clang/LLVM/libbpfcc. The
  capture duration timer starts only after `PM_READY|v1`; the helper enforces a
  bounded backstop including startup/teardown grace.
- Rootless published-port scope reports the host `rootlesskit` forwarder
  (restricted/forwarder attribution); container scope reports container-netns
  endpoints and backend PID/cgroup/netns after approval. The UI joins Docker
  mappings and never infers container ownership from a host listener alone.

## Troubleshooting

### Denied procfs fields / restricted details

Other users' `exe`, argv, environment, smaps PSS/swap, threads, and FD
ownership can be denied by Unix permissions, procfs `hidepid`, Yama
`ptrace_scope`, capabilities, or LSMs. Missing or restricted fields show
explicit labels (`Restricted — press a`, `Denied`, `Unavailable`, etc.) and
never zero values. Select the process and press `a` to request an approved
process scope (if the helper is installed/configured); if the kernel still
denies it (for example `hidepid` or LSM), the helper returns a safe reason and
the field stays labeled. Ordinary Processes search/list stays usable without
restricted fields. Same-user processes are visible normally.

### Missing or denied Docker socket

If the Docker tab/Ports bindings show `Unavailable: engine socket not found`,
`Restricted — denied: engine socket permission denied`, or `not a unix socket`:
check that a local Unix socket exists and is readable by your user:

```sh
ls -l /run/user/$(id -u)/docker.sock /var/run/docker.sock 2>/dev/null
```

For rootless Docker ensure `/run/user/<uid>/docker.sock` exists and your user
can access it (normal rootless ownership); for system Docker, socket access may
require existing Docker permissions (the app never asks for Docker group
membership). You may point at an explicit absolute Unix socket:

```sh
DOCKER_HOST=unix:///path/to/docker.sock process-manager
```

`DOCKER_HOST` accepts only `unix://` absolute paths; TCP schemes such as
`tcp://127.0.0.1:2375` are rejected with a typed notice. The app never reads
`~/.docker/config.json` or Docker context files and does not use environment
proxies for Engine API calls. Discovery is cached briefly (5 s); press `r` to
refresh. Processes and local sockets remain usable when Docker is unavailable.

### Missing helper or sudoers

Messages such as `Helper unavailable — install process-manager-helper and
configure /etc/sudoers.d/process-manager`, `Authorization denied`, `Helper
closed before session opened`, or `Helper protocol mismatch` map to concrete
checks:

```sh
ls -l /usr/libexec/process-manager/helper
/usr/libexec/process-manager/helper --version
sudo -v
sudo -n -- /usr/libexec/process-manager/helper </dev/null
sudo visudo -cf /etc/sudoers.d/process-manager
stat -c '%a %U:%G' /etc/sudoers.d/process-manager
id
```

Expect the helper to be root-owned and executable (no setuid), the conffile
`440 root:root`, and the rule shown in [Approval, helper setup, and security
model](#approval-helper-setup-and-security-model) permitting the no-argument
helper; the user must be in the permitted group (default `%sudo`) and pass sudo
authentication. The direct `sudo -n ... </dev/null` check exits 0 on EOF when
authentication/rule is available; it should fail as an ordinary user without
the rule. Ensure `process-manager` and `process-manager-helper` package versions
match (protocol mismatch suggests a mixed install). Installing/removing the
helper never breaks unprivileged browsing. If the terminal appears doubled or
sudo prompts are hidden, confirm the helper-specific `!use_pty` default is
present and validated.

### Missing or denied capture backend

A capture modal showing `Capture unavailable — <reason>` is not a zero-traffic
result. Reasons and checks:

- `missing executable` / `executable not accessible` / `executable not
  executable` — install Debian 13's `bpftrace` package (`0.23.2-1`), which
  provides `/usr/bin/bpftrace`; the helper never searches `PATH`:
  ```sh
  sudo apt install bpftrace
  /usr/bin/bpftrace --version
  ```
  The output must be `bpftrace v0.23.2`; other versions are rejected until
  re-tested per ADR 0001.
- `unsupported bpftrace version` — version is not exactly `bpftrace v0.23.2`.
- `kernel BTF unavailable` — check `/sys/kernel/btf/vmlinux` exists and is
  readable (requires BTF-enabled Linux 6.12 kernel).
- `kernel lockdown active` — check `/sys/kernel/security/lockdown`; capture
  requires `[none]` (not integrity/confidentiality lockdown).
- `cgroup v2 unavailable` — check `/sys/fs/cgroup/cgroup.controllers`.
- `root required for BPF probe` / non-root denial — capture must run through
  the root helper via `a`/`c` and sudoers; running `bpftrace` directly as the
  user fails with a root-only error.
- `smoke probe failed` / `version probe failed` — check helper and `bpftrace`
  stderr via system logs/package install; retry after fixing tool/kernel state.

The helper caches the probe for its lifetime and rechecks cheap conditions on
each start; start a new session/retry after changing the backend. If capture is
unavailable, normal browsing/lenses remain usable; there is no synthetic empty
success. Live IPv6 process-scope capture passed on the 1.0.0 release-candidate
host; container IPv6 capture and standard Docker container-scope capture remain
unverified combinations (and standard Docker container scope additionally
requires readable container netns access as noted above). Check the release
report before relying on an unverified combination.

### Lifecycle action failures

Action failures are typed, safe labels and never include untrusted command
arguments, environment values, credentials, or labels. Nothing is retried
automatically and local actions never escalate to the helper; refresh the view
and re-confirm the current target identity before retrying.

- `helper unavailable` (also shown as `Helper unavailable`) — the helper
  package, executable, or sudoers rule is missing or not usable; install/repair
  `process-manager-helper` and validate `/etc/sudoers.d/process-manager`, or
  use a local action where offered. No elevated mutation runs.
- `denied` (also shown as `Action denied`) — the target scope is no longer
  valid or the helper/kernel/permission check rejected it (for example UID,
  unit, or container mismatch, socket permission, or sudo denial). Refresh and
  verify identity and permissions; local actions never escalate automatically
  to the helper.
- `process already exited` — the pinned main/init process exited before the
  action scope opened or executed; refresh and select the current instance.
- `identity changed` — boot ID, PID start ticks, effective UID, container
  `StartedAt`/init/cgroup/netns, or engine socket identity no longer matches
  the pinned target; no action is sent. Refresh and select the current target.
- `replacement not observed` — the restart was accepted, but a successor could
  not be confirmed within the bounded observation window or the action result
  is incomplete; check service/container state and do not assume success.
- `original still running; replacement not started` — unmanaged restart sent
  `SIGTERM` but the original process was still observed, so the replacement
  command was not launched; other incomplete/denied presence observations use
  `<presence reason>; replacement not started` (or `original state unknown;
  replacement not started`) and never claim the original is still running.
  Nothing was re-sent or escalated.

Action results and history are memory-only and never logged or persisted; closing
the modal or exiting the app discards them.

## Building and testing

Default commands run as an ordinary user with no sudo, Docker, network fetches,
or root-only setup. Go 1.26.0+ is required; `GOTOOLCHAIN=go1.26.0` selects the
minimum supported toolchain in this workspace, while release builds/CI use the
patched Go 1.26.12 toolchain for `govulncheck` coverage (the `go.mod` minimum
remains 1.26.0).

```sh
make build
make test                       # go test ./...
make race                       # go test -race ./...
make lint                       # gofmt check + go vet ./...
gofmt -l .
GOTOOLCHAIN=go1.26.0 go vet ./...
```

Focused tests and required fuzz targets:

```sh
GOTOOLCHAIN=go1.26.0 go test ./internal/procfs
GOTOOLCHAIN=go1.26.0 go test -run=^$ -fuzz=FuzzNetlinkParse -fuzztime=5s ./internal/sockets
# Fuzz targets: FuzzProcStat FuzzProcCmdline FuzzNetlinkParse FuzzRedactURL
# FuzzEnvelope FuzzCaptureParser FuzzSanitizeDisplay
```

Documentation/license checks and script checks:

```sh
bash scripts/tests/docs_test.sh
bash scripts/tests/licenses_test.sh
bash scripts/licenses.sh --check    # verify THIRD_PARTY_NOTICES.md matches
bash scripts/licenses.sh --write    # regenerate after dependency changes
bash scripts/tests/build_test.sh
shellcheck scripts/*.sh scripts/tests/*.sh
make docs licenses
```

`scripts/licenses.sh` checks every module in `go.mod` (and `vendor/` when
present, falling back to the Go module cache for source checkouts) against the
allowlist MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, ISC, fails on
missing/unknown licenses, and generates `THIRD_PARTY_NOTICES.md` including the
project MIT license, dependency texts, and the ADR 0001 BPF note. Default mode
is `--check`.

Vendored/offline release build pattern (after `make vendor`; `vendor/` and
`dist/` are not committed in normal checkouts):

```sh
make vendor
GOFLAGS=-mod=vendor GOTOOLCHAIN=local GOPROXY=off make build
```

Acceptance entry points (`scripts/acceptance.sh` default fixture mode requires
no opt-ins; live gates are explicit opt-ins):

```sh
bash scripts/acceptance.sh
PM_TEST_HOST=1 bash scripts/acceptance.sh
PM_TEST_DOCKER_MODE=rootless PM_TEST_DOCKER_HOST=unix:///run/user/$(id -u)/docker.sock bash scripts/acceptance.sh
PM_TEST_HELPER=1 bash scripts/acceptance.sh
PM_TEST_ACTIONS=1 bash scripts/acceptance.sh
PM_TEST_HELPER_ACTIONS=1 PM_HELPER_PATH="$PWD/dist/process-manager-helper" bash scripts/acceptance.sh
PM_TEST_CAPTURE=1 PM_TEST_DOCKER_MODE=rootless PM_TEST_DOCKER_HOST=unix:///run/user/$(id -u)/docker.sock bash scripts/acceptance.sh
PM_TEST_STRESS=1 bash scripts/acceptance.sh
PM_TEST_HELPER=1 PM_HELPER_PATH="$PWD/dist/process-manager-helper" bash scripts/tests/helper-smoke.sh
PM_TEST_HELPER_ACTIONS=1 PM_HELPER_PATH="$PWD/dist/process-manager-helper" bash scripts/tests/helper-actions-smoke.sh
```

Live host comparison (`PM_TEST_HOST=1`), Docker (rootless or standard with an
explicit Unix socket), real-helper (`PM_TEST_HELPER=1` with `PM_HELPER_PATH`
verified like the helper action gate, using protocol v2 through the installed
sudoers-authorized path), live-capture, local actions (`PM_TEST_ACTIONS=1`),
helper actions (`PM_TEST_HELPER_ACTIONS=1` with `PM_HELPER_PATH` pointing at
the built helper, verified to identify `process-manager-helper` and match the
installed helper byte-for-byte before using the exact no-argument sudoers
rule), and stress checks are explicit opt-ins; required gates fail on missing or mismatched environments rather than
skipping. Live capture also requires the helper package installed with its
sudoers rule and Docker environment variables for container-scope evidence.
`PM_TEST_HOST`, `PM_TEST_DOCKER_MODE`, `PM_TEST_DOCKER_HOST`, `PM_TEST_HELPER`,
`PM_TEST_ACTIONS`, `PM_TEST_HELPER_ACTIONS`, `PM_TEST_CAPTURE`, and
`PM_TEST_STRESS` are the acceptance gate variables. Packaging tests are
`scripts/tests/deb-smoke.sh` and `scripts/tests/user-install_test.sh` (plus
`debian/tests/smoke` and `bash scripts/check-offline-build.sh`). The default
`go test ./...` and `scripts/acceptance.sh` fixture mode never invoke live
action mutations, require sudo, Docker mutations, or root setup; Docker
container restart checks run only under `PM_TEST_DOCKER_MODE` and
`PM_TEST_DOCKER_HOST` with an explicit Unix socket. In standard Docker mode
the helper action gate does not require the unprivileged operator to read
root-owned container netns/cgroup procfs entries; the root helper resolves and
pins those fields at action-scope open.

Release reporting and CI (Phase 7 Task 21):

```sh
bash scripts/release-report.sh --out-dir artifacts/release-report \
  --stream "unit=artifacts/unit-tests.json" \
  --profile fixture --require-command unit-tests
bash scripts/ci-package.sh --metadata-out artifacts/package-metadata.json
bash scripts/ci-live-docker.sh --mode standard --socket /var/run/docker.sock
```

`scripts/release-report.sh` reads `go test -json` streams, CI metadata, and
`tests/acceptance/report.go` metadata, writes `release-report.md` and
`release-report.json`, and exits nonzero if any required test, command, mode
assertion, or environment combination is missing, skipped, unverified, or
failed. See `docs/release-report-template.md` for the schema, profiles,
environment cells, and unverified-combination rules. CI workflows are
`.github/workflows/ci.yml` (Go 1.26.12 patched toolchain: gofmt, vet, unit,
race, fuzz smoke, govulncheck, licenses/docs, Debian 13 container packaging,
per-user installer), `.github/workflows/live-docker.yml` (required standard
Docker on GitHub-hosted Ubuntu, rootless Docker + live capture/helper on
Debian 13 self-hosted runners, controlled-sudo helper job, optional Debian 13 +
standard Docker job gated on `vars.ENABLE_DEBIAN13_STANDARD_DOCKER`), and
`.github/workflows/package.yml`. `go.mod` keeps Go 1.26.0 as the minimum;
release/CI toolchains should use patched Go 1.26.12+ so `govulncheck` covers
standard-library fixes. Local Debian 13 fixture, package, rootless Docker,
standard Docker (isolated temporary rootful engine), real-helper, capture, and
stress gates were executed for the 1.0.0 release-candidate audit and recorded
in the release report and [1.0.0 release notes](docs/release-notes-1.0.0.md).
Lifecycle action gates (`PM_TEST_ACTIONS=1`, `PM_TEST_HELPER_ACTIONS=1`, and
Docker container restart under `PM_TEST_DOCKER_MODE`/`PM_TEST_DOCKER_HOST`),
live helper/Docker/capture/stress gates, and remote workflows not executed in
the 2.0.0 workspace verification are recorded as unverified in
[docs/release-notes-2.0.0.md](docs/release-notes-2.0.0.md) and the release
report instead of passing implicitly. GitHub-hosted CI jobs (including Ubuntu
standard Docker), remote self-hosted Debian 13 jobs, and the exact Debian 13 +
standard Docker CI cell remain unverified until those workflows run and upload
their release-report artifacts.

## Contributing and maintenance

- **Read-only inspection and confirmed actions:** browsing and collection stay
  read-only: never add `ptrace`, writes to inspected processes, Docker mutations
  beyond the single confirmed fixed container restart POST, or payload capture.
  Lifecycle actions exist only through the `x` confirmation modal: allowlisted
  signals `TERM`/`HUP`/`INT`/`KILL` (`TERM` default and a separate `SIGKILL`
  second explicit confirmation), local vs helper elevation, systemd `.service`
  owner pinning with `RestartUnit("replace")`, isolated Docker action client
  with fixed `POST .../restart?t=10`, and shell-free operator-account unmanaged
  restart (no helper escalation; replacement survives TUI exit and is not
  reaped or killed after launch, reaped by the app while the app runs). Never
  add automatic retry or automatic escalation. Keep all collectors returning
  value plus typed state/reason (`Measured`, `Waiting`, `Stale`, `Denied`,
  `Unavailable`, `Exited`, `Incomplete`); a zero/empty result must never
  represent missing/denied/stale/failed data. `ProcessID{BootID, PID,
  StartTicks}` is the continuity key; stale view/generation results must never
  update current rows.
- **Untrusted display data:** sanitize C0/C1 controls, ESC, newlines, and bidi
  overrides before rendering; never log/persist raw argv, environment values,
  credentials, labels, terminal bytes, action history, or action request/result
  details in errors; keep argv hidden until `v` and reset on target change;
  never pass untrusted strings to terminal title, notifications, or clipboard;
  proxy credentials never reach screen/helper wire/logs. Respect `NO_COLOR` and
  keep text labels for missing states.
- **Helper and protocol:** wire protocol v2 only; no setuid, no daemon/socket,
  empty-argv sudo launch, stdin/stdout framing only, allowlisted methods only.
  Read/capture scopes keep 30-minute TTL, 60-second idle timeout, 5-second
  heartbeat, and no `action.execute`; one-shot action scopes allow only
  `action.execute`/`ping`/`close` with 2-minute TTL and 15-second idle timeout.
  Sudoers membership is the action authorization boundary; TUI confirmations
  (including the separate SIGKILL confirmation) are accident prevention, not a
  security boundary. Never add shell, arbitrary-path, arbitrary signal/write, or
  arbitrary Docker mutation methods. Keep scope pinning/revalidation (pidfd
  identity, systemd unit pinning, Docker mutation isolation), TTL/idle/heartbeat
  cleanup, and frame size limits intact. Update man pages, README, and
  `docs/security-model.md` if behavior or limits change.
- **Dependencies and vendoring:** tcell is pinned to upstream v3.6.0 (no v2
  fallback); Go minimum is 1.26.0. Update dependencies deliberately via
  `go get module@version`, `go mod tidy`, review license compatibility against
  the allowlist, run `bash scripts/licenses.sh --write`, inspect the diff to
  `THIRD_PARTY_NOTICES.md`, then run `bash scripts/licenses.sh --check` and
  `bash scripts/tests/licenses_test.sh`. Do not commit `vendor/` or `dist/` in
  normal changes; release packaging runs `make vendor` and builds offline with
  `GOFLAGS=-mod=vendor GOTOOLCHAIN=local GOPROXY=off`. Review any BPF object
  license before adding it (current capture uses only embedded project scripts
  and external Debian `bpftrace`; the ADR 0001 fallback is not active).
- **Tests and docs:** add failing tests first for behavior changes; run focused
  tests, `make test`, `make race` for collector/TUI/access/helper concurrency,
  `make lint`, and docs/license tests. Keep documented commands/flags/keys/
  package names/helper path/sudoers rule synchronized with code and tests;
  `scripts/tests/docs_test.sh` checks these. Do not create or commit
  `docs/superpowers/` or local planning notes.
- **Release checklist (v2.0.0):** clean checkout with Go 1.26+; run default
  suite, race, vet, `gofmt -l .`, `govulncheck ./...`, license/docs checks,
  offline vendored build; build `.deb` pair with `scripts/build-deb.sh` and test
  install/PTY/purge (`scripts/tests/deb-smoke.sh`, `debian/tests/smoke`); build
  per-user tarball with `make package-user` and test
  `scripts/tests/user-install_test.sh`; run `scripts/acceptance.sh` default plus
  required live Docker/helper/capture/stress/action gates
  (`PM_TEST_ACTIONS=1`, `PM_TEST_HELPER_ACTIONS=1` with matching
  `PM_HELPER_PATH`, and Docker container restart with `PM_TEST_DOCKER_MODE` and
  `PM_TEST_DOCKER_HOST`, plus `scripts/tests/helper-smoke.sh` and
  `scripts/tests/helper-actions-smoke.sh` where authorized) and record every
  unverified live gate/combination in the release report with
  `scripts/release-report.sh` (see `docs/release-report-template.md`); re-read
  the sudoers rule with `visudo`, confirm no setuid/daemon/socket and no
  residual helper/bpftrace processes; update `THIRD_PARTY_NOTICES.md`,
  `debian/copyright`, README/man pages, `docs/security-model.md`,
  `docs/performance.md`, `debian/changelog`/version, release notes, and
  `SOURCE_DATE_EPOCH`; publish checksums and the release report; tag `v2.0.0`
  only after all required gates pass with no hidden skips and any unverified
  external CI cells are explicitly recorded. Historical evidence and local
  planning notes under `docs/local_docs/` are intentionally ignored by Git.

## License

Original code and embedded fixed capture scripts are released under the MIT
License; see [LICENSE](LICENSE). Third-party Go module licenses and notices are
collected in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) (generated and
checked by `scripts/licenses.sh`). The Debian packages ship `debian/copyright`
and install the notices with documentation (Task 18). Runtime capture uses the
separately installed Debian `bpftrace` package; no third-party BPF object is
embedded. See [ADR 0001](docs/adr/0001-capture-backend.md) for capture backend
decisions and license/version constraints, and
[docs/security-model.md](docs/security-model.md) for the security model.
