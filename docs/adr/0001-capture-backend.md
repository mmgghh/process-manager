# ADR 0001: Capture backend selection (Phase 1 Task 3 gate)

- **Status:** Accepted — Task 3 live gate **PASS** (IPv4 live criteria; see limitations)
- **Date:** 2026-12-23
- **Decision scope:** Phase 1 Task 3 / draft AT15–AT17 live feasibility gate
- **Related:** `scripts/spike-capture/`, `docs/local_docs/debian-process-inspector-implementation-plan.md` (Task 3), `debian-process-inspector-implementation-plan-draft.md` (R9, AT15–AT17)

## 1. Context and candidate evaluation

The plan treats `bpftrace` as a candidate capture backend and makes Task 3 a
stop/go gate. Product capture code must not be built until the fixed probe
scripts pass the live contract for short-lived TCP/UDP flows, process /
local-port / container (including rootless Docker) scopes, protocol and remote
filters, byte semantics, drops, cancellation/cleanup, and duration behavior.

| Candidate | Decision | Reason |
| --- | --- | --- |
| Fixed `bpftrace` scripts (`bpftrace 0.23.2-1`, `/usr/bin/bpftrace`) | **Selected** (conditional on version/BTF/kernel checks in this ADR) | Debian-packaged; BTF `struct sock` access; kprobe/kretprobe attribution for TCP+UDP; captures short flows below the 1 s refresh; cgroup/netns/PID/port filtering; passes AT15–AT17 live spikes. |
| `nethogs 0.8.8-1` | Rejected | Per-process aggregate counters and unknown/UI output; not a typed flow/endpoint contract. |
| `bpfcc-tools 0.31.0+ds-7` (`tcptop-bpfcc`) | Rejected | TCP-only send/recv path, human text output, no typed duration/filter/cleanup contract. |
| `tcpdump 4.99.5-2` / pcap | Rejected as attribution backend; **retained as ground-truth oracle** | Sees wire bytes but cannot identify or scope a PID/cgroup. |
| Embedded CO-RE eBPF via `cilium/ebpf` | Not selected; contingency only | Not needed because the `bpftrace` gate passed. If a later live criterion fails (for example IPv6 support or resource limits), stop and request approval before switching to this fallback (helper-only, embedded CO-RE, metadata-only, license/helper review). |

## 2. Tested environment and exact constraints

Live run on the operator host, Debian 13.8 (trixie), 2026-12-23:

- **Kernel:** `6.12.121+deb13-amd64` (`Linux mg1 6.12.121+deb13-amd64`).
- **BTF:** `/sys/kernel/btf/vmlinux` present and readable (`4,962,869` bytes).
- **Lockdown:** `[none] integrity confidentiality`.
- **BPF sysctls:** `kernel.unprivileged_bpf_disabled=2`, `kernel.perf_event_paranoid=3` (root helper works; unprivileged does not).
- **Backend:** `/usr/bin/bpftrace`, `bpftrace v0.23.2`, Debian package `bpftrace 0.23.2-1` (installed via apt-get with `libbpfcc 0.31.0+ds-7`, `libclang-cpp19`, `libclang1-19`).
- **Oracle:** `/usr/bin/tcpdump` `4.99.5`, Debian `tcpdump 4.99.5-2`, libpcap `1.10.5`; link type on `lo` is `EN10MB (Ethernet)` with a 14-byte loopback Ethernet header.
- **Docker:** rootless Docker `29.10.1` (`SecurityOptions` includes `name=rootless`), socket `/run/user/1000/docker.sock`, engine root `/home/mohammad/.local/share/docker`, cgroup v2 / systemd driver, rootlesskit PID `1002` with `--port-driver=builtin --net=slirp4netns`.
- **Privilege test:** a fixed smoke probe run as UID 1000 failed with exit code 1 and `ERROR: bpftrace currently only supports running as the root user.`

**Accepted constraints for productization (Phase 5):**

- Exact fixed executable `/usr/bin/bpftrace` (never resolved through `PATH`, never setuid).
- Exact tested version `bpftrace v0.23.2` (Debian `0.23.2-1`); reject other versions until re-tested. Never pass `--unsafe`.
- Linux 6.12 with readable kernel BTF and no kernel lockdown; cgroup v2; root helper context.
- Fixed probe template rendered with validated numeric placeholders only; no user text, no shell interpolation.
- Probe/kernel struct layout is BTF-dependent; a smoke probe and BTF check are part of the helper capability probe.
- Before Phase 5 ships, resolve the IPv6 limitation (Section 7) and the drop/resource limits (Sections 5–7).

## 3. Probe design and declared byte semantics

Fixed script: `scripts/spike-capture/bpftrace/capture.bt` rendered by
`scripts/spike-capture/run.py` after numeric validation. Output records:

```text
PM_EVT|v1|<nsecs>|<pid>|<proto>|<dir>|<local>|<lport>|<remote>|<rport>|<bytes>|<cgroup>|<netns>
PM_UNSUP|v1|<nsecs>|<pid>|<proto>|<dir>|<bytes>|<cgroup>|<netns>|<family>
Lost <N> events
```

Probes: `tcp_sendmsg`, `tcp_recvmsg`, `tcp_splice_read`, `udp_sendmsg`,
`udp_recvmsg` (kprobe/kretprobe pairs), with socket `struct sock`/`socket` and
UDP `struct msghdr` access via BTF. Target scoping (PID, cgroup ID, local port,
netns `ns.inum`), protocol gating, and remote IPv4 address/port filtering are
done in the BPF script.

**Declared byte scope: `socket_app_bytes`** (no payload bytes are read or
emitted; no packet content is captured):

- `sent` = bytes returned by `tcp_sendmsg`/`udp_sendmsg` (application bytes accepted into the socket transmit path).
- `recv` = bytes returned by `tcp_recvmsg`/`udp_recvmsg` or bytes moved from the socket receive queue by `tcp_splice_read` (the splice path is required for rootlesskit port forwarding).
- Counts exclude IP/TCP/UDP headers, loopback Ethernet framing, TCP handshakes/TCP control packets, and retransmissions; they are payload bytes observed at the socket application path.
- Unconnected UDP remote endpoints were recovered from the kernel-filled `msghdr.msg_name` (`sockaddr_in`) even when `msg_namelen` was zero in the probe; connected sockets use `struct sock` remote fields. Both worked for IPv4 loopback and the rootless forwarder.

Ground-truth comparison from the live run:

| Exchange | Socket app bytes (script) | tcpdump payload bytes | tcpdump wire bytes on `lo` |
| --- | --- | --- | --- |
| Target TCP: server recv 4000 + sent 3000 | 7000 (recv 4000, sent 3000) | 7000 (10 packets) | 7676 |
| Target UDP: server recv 1500 + sent 2000 | 3500 (recv 1500, sent 2000) | 3500 (2 packets) | 3584 |
| Decoy TCP / UDP (same sizes) | excluded from scope captures | 7000 / 3500 (seen by oracle) | 7676 / 3584 |
| Rootless published host TCP / UDP | 7000 / 3500 | 7000 / 3500 | 7742 (11 packets) / 3584 |

The TCP wire-minus-payload difference is 676 bytes (loopback Ethernet + IP +
TCP headers/options/control frames); UDP is 84 bytes (2 × (14 Ethernet + 20 IP
+ 8 UDP)). Socket bytes therefore match wire payload bytes, not frame bytes.

## 4. Coverage and attribution labels

- `observed_in_scope`: event matched the rendered PID / cgroup+netns / local-port+netns filter (and remote filter if set).
- `out_of_scope`: unexpected event emitted outside the scope (must be 0 in all controlled scenarios; observed 0).
- `container_process`: container-scope event attributed to the container host PID/cgroup/netns (observed PID 207066, cgroup ID 18690, netns `net:[4026532628]`).
- `rootless_forwarder`: host published-port scope attributed to `rootlesskit` PID 1002, cgroup 4221, host netns 4026531840; labeled restricted/forwarder, **not** as the container backend.
- `observed_process`: ordinary host process scope (observed PID/comm `python3`).
- `unowned_or_exited`: attribution fallback if owner comm disappears (not observed in controlled scenarios).
- `PM_UNSUP` events: non-IPv4 socket families are labeled unsupported instead of silent zero (IPv6 TCP produced `PM_UNSUP` in a manual check; see limitations for IPv6 UDP).
- `dropped_observations`: counted from parser-recognized `Lost N events` lines, never folded into successful zero traffic.

**Rootless NetNS detail:** the BPF field `skc_net.net->ns.inum` matches
`stat -L /proc/<pid>/ns/net` / `readlink` (`net:[4026532628]`), not the procfs
symlink inode returned by plain `stat` (`972xxx`). Product code must use the
`ns.inum` equivalent. Container cgroup ID is the cgroup v2 directory inode
(`18690` for the test container); `bpftrace` `cgroup` builtin matched it.

Rootless attribution handling verified in the same exchange:

- **Published host port:** `127.0.0.1:37571 -> 18080/tcp,udp` from
  `docker ps`; host port scope saw `rootlesskit` PID 1002 with local
  `127.0.0.1:37571` and remote client port (TCP 4000/3000, UDP 1500/2000
  bytes). Docker mapping is known; backend container process is restricted
  unless container scope is approved.
- **Container scope:** container PID 207066, cgroup 18690, netns 4026532628 saw
  local `172.17.0.2:18080` TCP (remote `172.17.0.1:37900`) and local
  `0.0.0.0:18080` UDP (remote `172.17.0.1:53931`) with exact bytes; decoy host
  traffic on another port was absent. Container logs confirmed TCP 4000/3000
  and UDP 1500/2000, then the uniquely named container was removed.

## 5. Live measurements (recorded from `results.json` of the passing run)

All values below are observed on the host above; the runner produced
`gate: {"at15_live": true, "at16_live": true, "at17_live": true, "cleanup": true, "pass": true}`.

### Short-lived TCP/UDP and filters (AT15)

- Target host exchange wall time from GO to process completion: **37.6 ms**
  (workload `elapsed_s`: server 1.55 ms, client 2.40 ms, decoy server 3.51 ms,
  decoy client 1.42 ms; all far below 1 s).
- Process scope (`pid=server`): 4 events, `tcp recv=4000 sent=3000`,
  `udp recv=1500 sent=2000`, 0 drops, 0 out-of-scope, 0 unsupported; decoy
  traffic was in the tcpdump pcap (7000 TCP / 3500 UDP payload per port) but
  absent from the capture.
- Local-port scope (`host netns + local port`): identical 4 events and bytes,
  decoy and client ephemeral side excluded.
- Protocol filters: TCP-only capture → 2 events/7000 bytes TCP only; UDP-only →
  2 events/3500 bytes UDP only.
- Remote filters:
  - TCP protocol, remote `127.0.0.1` + remote port `38859` (client bound TCP port) → 2 TCP events, UDP excluded.
  - UDP protocol, remote `127.0.0.1` + remote port `47513` (client bound UDP port) → 2 UDP events, TCP excluded.
  - Wrong remote port `38860` → 0 events, 0 drops, successful capture.
  - Wrong remote address `127.0.0.2` → 0 events, 0 drops, successful capture.
- Rootless container scope: 4 events exact bytes, attributed container process;
  host published-port scope: 4 events exact bytes, attributed `rootless_forwarder`;
  pcap host published/decoy payloads matched (7000 TCP / 3500 UDP per port).

### Default duration, cancellation, timeout, disconnect, target exit (AT16)

| Test | Active window | Startup | Shutdown/teardown | Outcome |
| --- | --- | --- | --- | --- |
| Default capture (no traffic, timer) | 10.009 s | 1316.7 ms | 1272.2 ms | 0 events, 0 drops; process group gone |
| Early cancel (send stop at ~0.5 s) | 0.501 s | 1316.0 ms | 1169.6 ms | cancelled; process group gone |
| Explicit minimum 1 s capture | 1.004 s | 1332.3 ms | 1219.5 ms | expired/completed; process group gone |
| Disconnect: SIGKILL supervisor | — | — | bpftrace gone in 1160.9 ms | `PR_SET_PDEATHSIG=SIGTERM` child gone; no residual |
| Target exit: server exits after exchange | stop requested 0.0 ms after exit detection | 1288.0 ms | teardown 1209.3 ms | 4 events retained (TCP 4000/3000, UDP 1500/2000); process group gone |

**Teardown latency observation:** detaching the 12-probe script takes
~0.9–1.3 s. A direct manual measurement of SIGKILL on the same script was
~0.87–0.97 s, so the latency is kernel/BPF probe cleanup rather than a signal
handler delay. Cancellation stops future tracing promptly and releases all
resources within this bounded window; helper deadlines/timeouts should budget
for it. No `bpftrace` process, process-group member, or render script remained
in any case.

### Drops, missing/denied, overhead (AT17)

- Missing tool: capability probe against `/nonexistent/bpftrace` returned
  `available=false`, reason `missing executable`.
- Denied access: smoke probe dropped to UID 1000 returned exit 1 with
  `ERROR: bpftrace currently only supports running as the root user.`
- Controlled small flows: 0 dropped, 0 unexpected, 0 unsupported.
- Forced small ring (`BPFTRACE_PERF_RB_PAGES=1` fault injection) on 20,000
  one-byte sends: observed 3,650 events, **16,351 dropped** reported as
  `Lost 9447 events`, `Lost 1620 events`, `Lost 5284 events`; target client
  still completed 20,000-byte send.
- Default ring (64 pages) on 5,000 one-byte sends: observed 3,523 events,
  **1,478 dropped** (`Lost 1478 events`); baseline without capture completed
  5,000 sends. Lost observations are therefore distinguishable from a
  successful zero-event capture and must be surfaced as dropped/incomplete.
- Idle 10 s capture: bpftrace userspace CPU after attach 0.01 s (0.10%),
  CPU at ready (including clang/BTF startup) 1.22 s, RSS 135,020 KiB at ready,
  peak 145,104 KiB.
- Load (5,000 one-byte sends, default ring): bpftrace userspace CPU after
  attach 0.02 s (2.30% over 0.868 s active), startup 1261.4 ms, RSS
  134,724 KiB at ready/peak 134,724 KiB; client CPU with capture 0.0339 s vs
  0.0319 s without capture (delta 0.0020 s for 5,000 syscalls; kernel BPF
  execution is charged mostly to the target context, not bpftrace userspace).
- Smoke probe startup (simple fixed script): 279.5 ms.

### Cleanup verification

- Runner final scan after all scenarios: `bpftrace_after=[]`,
  `workload_processes_after=[]`, `processes_matching_workdir_after=[]`.
- Unique container `pm-spike-1797978309-206839` was removed; no `pm-spike-*`
  container remained; existing containers were untouched.
- Every capture session reported `process_group_gone=true` and
  `residual_processes=[]`; tcpdump exited 0 (`0 packets dropped by kernel`) and
  its process group was gone.
- Default test suite and build remain unprivileged and do not import these
  spike scripts.

## 6. AT15–AT17 gate result

**PASS** — every live criterion in the draft for AT15–AT17 was observed with
actual evidence on Debian 13.8 / kernel 6.12 rootless Docker:

- **AT15 PASS:** short-lived TCP and UDP exchanges (37.6 ms wall, workloads
  ~1–4 ms each) were both captured between refreshes; process, local-port, and
  rootless container scopes excluded concurrent unrelated decoy traffic;
  protocol and remote address/port filters matched and mismatched correctly;
  byte counts matched the declared `socket_app_bytes` semantics and tcpdump
  payload ground truth; ownership was attributed by PID/cgroup/netns with
  `rootless_forwarder`/restricted labeling on the host published path and
  container-process labeling on the container path; unsupported/out-of-scope
  and dropped conditions are labeled.
- **AT16 PASS:** default active capture 10.009 s; early stop 0.501 s; explicit
  1 s capture 1.004 s; cancellation, timer expiry, parent-death disconnect, and
  target exit all released the process group within the bounded teardown
  window (~1.0–1.3 s) with no surviving child. Scope and deadlines are enforced
  on the root supervisor side and in the fixed BPF probe; frontend
  cancellation does not extend scope or leave capture running.
- **AT17 PASS:** missing tool (`available=false`, `missing executable`), denied
  non-root execution (exit 1, explicit root-only error), and dropped
  observations (`Lost N events`, measured 16,351 forced / 1,478 default-ring)
  are all distinguishable from a successful zero-event capture. Default tests
  remain unprivileged and normal browsing is not coupled to capture.

Because the gate passed, the fallback section (embedded CO-RE eBPF via
`cilium/ebpf`) is **not** active and product capture work may proceed in
Phase 5 under the constraints and mandatory follow-ups below. Phase 2/4 work
is not blocked by capture.

## 7. Limitations and mandatory Phase 5 follow-ups

1. **IPv4-only spike; IPv6 gap must be closed or explicitly rejected.**
   `capture.bt` matches `skc_family == 2`. Manual IPv6 loopback check showed
   TCP emits `PM_UNSUP` records, but IPv6 UDP uses `udpv6_sendmsg`/
   `udpv6_recvmsg` and is not observed at all by the current fixed probes (a
   false-zero risk if unaddressed). Remote IPv6 filters are rejected by the
   spike runner. Before Phase 5 claims R9 coverage, add and live-test IPv6
   TCP+UDP endpoint/filter probes (or make capability/requests reject IPv6
   scopes/filters as unsupported and label them, never return a silent zero).
2. **Lossy event stream under micro-syscall bursts.** Per-syscall `printf`
   messages overflow the perf ring quickly (5,000 one-byte sends lost 1,478
   events with default 64 pages; forced 1 page lost 16,351 of 20,000). The
   provider must parse `Lost N events`, count dropped observations, bound
   output/stream volume and memory, and mark coverage incomplete/dropped rather
   than successful zero. Larger application writes coalesce into few events,
   but a flood/load limit test is required in Phase 5 acceptance.
3. **Startup/teardown and memory cost.** Attach/compile is ~1.3–1.5 s and RSS
   is ~135 MiB at ready/peak ~145 MiB because Debian `bpftrace` links
   clang/LLVM/libbpfcc; teardown takes ~1.0–1.3 s even on SIGKILL. Helper
   timeouts, TTL, UI elapsed time, RSS/resource budgets, and packaging
   (`Recommends: bpftrace` plus its dependency footprint) must account for
   this. Do not start the user capture duration before attach unless startup
   is intentionally counted; the spike measured active window separately from
   startup/teardown.
4. **BTF/kernel coupling and coverage gaps.** Probe programs depend on kernel
   `struct sock`/`socket`/`msghdr` BTF layout; re-run the smoke/capability gate
   and retest on every bpftrace/kernel version. Unconnected UDP remote endpoint
   extraction depends on `msghdr.msg_name` being filled; `tcp_splice_read` was
   needed for rootlesskit's zero-copy TCP receive path. Other zero-copy paths
   (sendfile/sendpage variants, kernel TLS, io_uring socket paths) are not
   separately probed and must be evaluated or documented before release.
5. **Rootless attribution must stay split.** Host published-port scope reports
   the host forwarder (`rootlesskit` PID 1002) with `rootless_forwarder` /
   restricted labels; container scope reports container-namespace endpoints and
   backend PID/cgroup/netns, not the host published endpoint. UI must join the
   Docker inspect mapping and never claim container ownership from the host
   listener alone. Rootless variants without separate container cgroups or with
   different forwarders need capability checks and degraded labels.
6. **Read-only/metadata guarantees.** Fixed scripts do not read payload bytes,
   never use `--unsafe`, and use only `/usr/bin/bpftrace`; keep the renderer
   numeric-only and reject any placeholder text. Do not import
   `scripts/spike-capture/` from product packages.
7. **Standard Docker and other kernel/version combinations remain unverified**
   in this spike (Debian 13 + rootless Docker 29.10.1 was the live target);
   Phase 7 CI covers standard Docker separately.

## 8. Reproduction

```sh
sudo -n ./scripts/spike-capture/run.sh --out /tmp/pm-spike-results
```

See `scripts/spike-capture/README.md` for scenarios, placeholders, output
records, cleanup guarantees, and the measured summary. Generated results and
captures are intentionally not committed.

## 9. Phase 5B productization note (Tasks 15–16)

- The embedded product script `internal/helper/bpftrace/capture.bt` extends the spike probe set with IPv6 TCP/UDP handling (`skc_v6_daddr`/`skc_v6_rcv_saddr`, `udpv6_sendmsg`, `udpv6_recvmsg`) and an explicit family field in the helper record grammar (IPv4 dotted or IPv6 32-hex). Remote address/port filtering is performed in Go on parsed numeric endpoints, never in the script.
- Product capabilities still accept only `/usr/bin/bpftrace` `v0.23.2` under the root helper with the same BTF/cgroup v2/lockdown constraints; no `--unsafe`; numeric-only placeholder rendering; no user text in script or argv.
- Default tests cover IPv6 parsing/aggregation, script text/argv sentinel isolation, drops/unsupported/out-of-scope, flow/record/output/line bounds, fake-backend lifecycle/cleanup, and target exit. Live IPv6 and real-helper capture validation remains an explicit Phase 7 opt-in release gate; this note does not claim a new live spike result.
- Phase 7 live acceptance found two productization gaps and fixed them: bpftrace 0.23.2 prints an `Attaching N probes...` preamble on stdout before `BEGIN`, now ignored by the strict parser only before `PM_READY`; and a UDP receive syscall already blocked in `udp_recvmsg` before probe attach could miss its first datagram because the paired kretprobe was not armed. UDP receive is now measured at the datagram dequeue path (`__skb_try_recv_from_queue`, guarded by `sk_protocol == 17` and the same PID/cgroup/local-port/netns filters) using the IPv4/IPv6 header payload length and peer endpoints. This keeps `socket_app_bytes` semantics for normal UDP receives (payload dequeued for the application) while covering blocking receives started before attach.

## 10. Phase 7 Task 22 release-candidate verification note

- On 2026-12-23 the release-candidate audit reran the live capture gate on Debian 13.8 / kernel 6.12.121 / bpftrace 0.23.2 / rootless Docker 29.10.1: process-scope IPv4 and IPv6 TCP/UDP exact bytes, decoy exclusion, matching/wrong remote filters, local-port scope, container scope (cgroup/netns/PID translation), rootless published-port forwarder split, default 10 s early stop, 1 s silent-frontend expiry, target exit, disconnect cleanup, unprivileged denied capability, and 20,000-send drop reporting all passed with no residual backend/script/helper. The fixed script still reads only socket/header metadata and byte counts; no payload bytes are emitted or stored.
- Standard Docker 29.10.1 was live-verified locally on Debian 13 with an isolated temporary rootful daemon for Docker discovery, mode assertion, loopback TCP/UDP workload, mapping/PID translation, and cleanup. Unprivileged standard rootful container netns inode access remains unavailable on that host (explicit unavailable value), so standard-Docker container-scope approval/capture was not live-verified and is documented as a limitation; this does not affect the selected fixed bpftrace backend or the rootless capture gate.
- GitHub-hosted/remote CI runs were not triggered from the release-candidate workspace; they remain explicitly unverified in the release report until artifacts from those workflows exist.
