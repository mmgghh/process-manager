# Capture backend feasibility spike (Phase 1 Task 3)

This directory is a **spike/test oracle only**. Product packages must not import
these scripts. It proves the fixed `bpftrace` capture candidate against the live
AT15–AT17 criteria in `docs/local_docs/debian-process-inspector-implementation-plan-draft.md`.
The decision and measurements are recorded in `docs/adr/0001-capture-backend.md`.

## Files

| Path | Purpose |
| --- | --- |
| `run.sh` | Root-only entry point. Invokes the Python runner with the fixed backend path. |
| `run.py` | Orchestrator: capability probe, validated numeric template rendering, controlled exchanges, tcpdump oracle, rootless Docker check, cleanup checks, JSON/console results. |
| `workload.py` | Controlled loopback TCP/UDP server/client/idle/burst helper with fixed byte counts and short-lived flows. |
| `bpftrace/capture.bt` | Fixed probe template with numeric placeholders only; no user-controlled text or code. |
| `bpftrace/smoke.bt` | Minimal fixed smoke probe. |

## Requirements tested

- Debian 13 (trixie), Linux 6.12 with BTF (`/sys/kernel/btf/vmlinux`) and no
  kernel lockdown (`[none]`).
- Root helper context. Unprivileged execution must fail clearly (verified by
  dropping privileges in the capability scenario).
- Exact fixed backend path `/usr/bin/bpftrace` and exact tested version
  `bpftrace v0.23.2` (Debian package `0.23.2-1`). `run.py` rejects other
  versions; `run.sh` rejects a missing fixed path. `--unsafe` is never passed.
- `/usr/bin/tcpdump` (Debian `4.99.5-2`) as the ground-truth oracle only.
- Python 3 standard library.
- For the container scenario: usable local Docker engine (tested rootless
  Docker 29.10.1) with the `python:3.12-slim` image already present. The spike
  never pulls images and never touches containers other than its own uniquely
  named `pm-spike-*` test container, which is removed in cleanup. The Docker
  CLI is used here only as a test oracle; product code must use the read-only
  Engine API client instead.

The live run in this environment installed `bpftrace` (with `libbpfcc`,
`libclang-cpp19`, `libclang1-19`) and `tcpdump` via apt-get under explicit
authorization.

## Usage

```sh
sudo -n ./scripts/spike-capture/run.sh --out /tmp/pm-spike-results
```

- `--out DIR` holds rendered probe copies, pcaps, and `results.json`. Use a
  temporary directory; do not commit generated captures or results. Without
  `--out`, a temporary directory is created.
- Exit status is 0 only when every scenario assertion and the overall gate pass.
- The run takes about one minute (including a real 10-second default capture).

## Fixed template and validated placeholders

`run.py` validates inputs as typed integers/enums, renders `capture.bt` by
substituting only decimal integer strings, rejects unrendered placeholders, and
executes `/usr/bin/bpftrace -B line <rendered-file>` directly as an argv array
(no shell, no interpolation of user text, no `--unsafe`). Exactly one target
kind must be populated:

| Placeholder | Meaning |
| --- | --- |
| `__PID__` | process-scope PID (`>0`); zero disables |
| `__CGROUP_ID__` | container-scope cgroup v2 ID (`>0`), from the cgroup directory inode |
| `__LOCAL_PORT__` | port-scope local port (`1..65535`) |
| `__NETNS_INODE__` | netns `ns.inum` (`>0`), matching `stat -L /proc/<pid>/ns/net` / `net:[...]` |
| `__PROTO__` | `0` TCP+UDP, `1` TCP only, `2` UDP only |
| `__REMOTE_ADDR_FILTER__` | `0` any IPv4 remote, `1` require `__REMOTE_ADDR_RAW__` |
| `__REMOTE_ADDR_RAW__` | IPv4 packed as a native-endian `u32` |
| `__REMOTE_PORT__` | remote port in host byte order (`0` disables) |

Scope rules: process = PID only; port = local port + netns (and host netns);
container = cgroup ID + netns. Remote filters are IPv4-only in this spike;
IPv6 remote filters are rejected.

Example rendered output records:

```text
READY
PM_EVT|v1|<nsecs>|<pid>|<proto>|<dir>|<local>|<lport>|<remote>|<rport>|<bytes>|<cgroup>|<netns>
PM_UNSUP|v1|<nsecs>|<pid>|<proto>|<dir>|<bytes>|<cgroup>|<netns>|<family>
Lost <N> events
```

`PM_EVT` byte semantics are **`socket_app_bytes`**:

- `sent`: bytes returned by `tcp_sendmsg` or `udp_sendmsg` (application bytes
  accepted into the socket transmit path).
- `recv`: bytes returned by `tcp_recvmsg`, `udp_recvmsg`, or `tcp_splice_read`
  (bytes copied/received on the application path; `tcp_splice_read` covers
  zero-copy forwarding such as rootlesskit's built-in port driver).
- Counts exclude IP/TCP/UDP headers, retransmissions, and payload contents.
- Unconnected UDP remote endpoints are taken from the kernel `msghdr` address
  when present; connected sockets use `struct sock` fields. This was validated
  for IPv4 loopback and the rootless UDP forwarder.

## What is exercised

1. **Capabilities / AT17:** fixed path/version, root, BTF, lockdown, smoke
   probe, missing-tool capability (`/nonexistent/bpftrace`), and a real denied
   attempt dropped to the invoking unprivileged UID.
2. **Host process/port scope:** a target TCP+UDP server (`4000` in / `3000` out
   TCP, `1500` in / `2000` out UDP on the same local port) and a separate client
   plus a concurrent decoy server/client on another port. Process and local
   port captures must each see exactly the four target events and exclude the
   decoy; tcpdump records both target and decoy traffic as ground truth.
3. **Protocol and remote filters:** TCP-only, UDP-only, matching remote
   address+port for TCP and UDP, and mismatching remote address/port that yield
   a successful zero-event capture (distinct from dropped/unavailable).
4. **Rootless container scope:** a uniquely named `pm-spike-*` container with a
   loopback-published TCP+UDP port. Simultaneously captures container cgroup+netns
   scope and host published-port scope, plus host decoy traffic. Verifies the
   container backend PID/cgroup/netns attribution and the host-side
   `rootlesskit` forwarder attribution (`rootless_forwarder`/restricted label),
   with Docker inspect mapping recorded and container removed afterwards.
5. **AT16 duration/cancellation/cleanup:** default 10s timed capture, early
   cancel at ~0.5s, explicit 1s timer, parent-death/disconnect (supervisor killed
   with SIGKILL while bpftrace has `PR_SET_PDEATHSIG=SIGTERM`), and target exit
   with prompt stop request and retained short flow. Process group is gone and
   no `bpftrace`/`tcpdump`/workload process survives.
6. **AT17 drops and overload:** forced small perf ring (`BPFTRACE_PERF_RB_PAGES=1`
   fault injection) and default-ring 5,000 one-byte send burst; verifies
   `Lost N events` is detected and counted separately from events, plus a
   baseline workload CPU comparison and bpftrace CPU/RSS sampling.
7. **Final cleanup:** scans `/proc` for residual bpftrace/workload/tcpdump
   processes and checks the unique test container is gone. Existing containers
   are never touched.

## Measured summary (2026-12-23, this Debian 13.8 host)

- `bpftrace v0.23.2` (Debian `0.23.2-1`), kernel `6.12.121+deb13-amd64`,
  BTF present, lockdown `[none]`; unprivileged run denied with
  `ERROR: bpftrace currently only supports running as the root user.`
- Short target exchange: 37.6 ms wall (TCP/UDP server/client ~1.5–2.4 ms each);
  process and port captures saw exactly 4 events, `tcp: recv 4000/sent 3000`,
  `udp: recv 1500/sent 2000`; tcpdump payload bytes matched 7000 TCP / 3500 UDP
  per port, wire bytes 7676/3584 include loopback Ethernet+IP+transport headers.
- Protocol/remote filter captures: 2 events for each matching filter, 0 events
  (0 drops) for mismatched remote port/address.
- Rootless container (Docker 29.10.1): published `127.0.0.1:37571->18080/tcp,udp`;
  container scope attributed PID/cgroup/netns and captured exact bytes; host
  published-port scope captured the same bytes attributed to `rootlesskit` PID
  1002 with label `rootless_forwarder`; decoy excluded; container removed.
- AT16: default active 10.009 s (startup 1.317 s, shutdown 1.272 s); early stop
  0.501 s active, shutdown 1.170 s; explicit 1 s active 1.004 s; target exit
  stop request 0.0 ms, teardown 1.209 s; disconnect cleanup 1.161 s; all process
  groups gone and no residual processes.
- AT17: forced 1-page ring: 3,650 events + 16,351 dropped via three
  `Lost N events` lines; default 64-page ring 5,000 1-byte sends: 3,523 events
  + 1,478 dropped; no drops in the small controlled flows. Idle bpftrace
  userspace CPU 0.01 s over 10 s (0.10%), peak RSS ~145 MiB (clang/LLVM-linked
  package); load userspace CPU 0.02 s over 0.868 s; client CPU delta 0.002 s for
  5,000 sends versus no capture.

## Known limitations / notes for Phase 5

- **IPv4 only in this spike.** IPv6 TCP sockets emit `PM_UNSUP`; IPv6 UDP uses
  `udpv6_sendmsg`/`udpv6_recvmsg` and is not observed by the current fixed
  probe. Phase 5 must add/validate IPv6 endpoint and filter support (or
  explicitly reject/mark IPv6 targets and filters as unsupported) rather than
  treating IPv6 UDP as zero traffic.
- **Drops under micro-syscall bursts:** per-event `printf` loses events when the
  perf ring cannot keep up; `Lost N events` is emitted on stdout. A product
  provider must parse and count these lines, bound memory/stream volume, and
  mark capture coverage as incomplete/dropped, never as successful zero.
- **Startup/teardown cost:** attach/compile takes ~1.3–1.5 s and ~135 MiB RSS
  (peak ~145 MiB); teardown is ~1.0–1.3 s even for SIGKILL due to kernel BPF
  probe cleanup. The shipped Debian `bpftrace` package pulls clang/libbpfcc
  libraries. Account for this in helper timer/cleanup budgets and packaging.
- **Kernel/BTF coupling:** probe scripts read `struct sock`, `struct socket`,
  and `struct msghdr` via BTF; exact bpftrace version check and kernel/BTF smoke
  required before each helper session. Unconnected UDP remote extraction relies
  on kernel-filled `msghdr.msg_name`; zero-copy paths other than
  `tcp_splice_read` (e.g. sendfile/sendpage variants) are not separately probed.
- **Rootless attribution:** host published-port scope sees the forwarder
  (`rootlesskit`), not the container backend; container scope sees the
  in-container namespace endpoints (`172.17.x`), not the host published endpoint.
  Combine with Docker mapping and use `rootless_forwarder`/restricted labels.
- **Netns identity:** compare `ns.inum` (`stat -L`/`net:[...]`), not the procfs
  symlink inode. Container cgroup ID is the cgroup v2 directory inode.
- **No payload capture, no --unsafe, fixed `/usr/bin/bpftrace` path, root-only.**
