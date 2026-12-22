#!/usr/bin/env python3
"""Live capture-backend feasibility spike for process-manager (Task 3).

Runs as root (the helper context). It renders fixed bpftrace templates with
validated numeric placeholders only, launches /usr/bin/bpftrace directly
without a shell and without --unsafe, drives controlled short-lived TCP/UDP
exchanges, records tcpdump ground truth, and verifies cancellation/cleanup.

This is a spike/test oracle. Product packages must not import it.
"""

import argparse
import ctypes
import datetime
import ipaddress
import json
import os
import pathlib
import re
import select
import shutil
import signal
import socket
import stat
import struct
import subprocess
import sys
import tempfile
import threading
import time

HERE = pathlib.Path(__file__).resolve().parent
BPFTRACE = "/usr/bin/bpftrace"
TCPDUMP = "/usr/bin/tcpdump"
CAPTURE_TEMPLATE = HERE / "bpftrace" / "capture.bt"
SMOKE_TEMPLATE = HERE / "bpftrace" / "smoke.bt"
WORKLOAD = HERE / "workload.py"
SUPPORTED_BPFTRACE = "bpftrace v0.23.2"
PLACEHOLDER_RE = re.compile(r"__[A-Z0-9_]+__")

CREATED_CONTAINERS = []


def now_iso():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def log(message):
    print(f"[spike] {message}", flush=True)


def run_cmd(argv, timeout=10, env=None, preexec_fn=None):
    return subprocess.run(
        argv,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=timeout,
        env=env,
        preexec_fn=preexec_fn,
    )


def read_text(path):
    try:
        return pathlib.Path(path).read_text(errors="replace")
    except OSError:
        return ""


def process_comm(pid):
    text = read_text(f"/proc/{int(pid)}/comm")
    return text.strip()


def boot_id():
    return read_text("/proc/sys/kernel/random/boot_id").strip()


def proc_start_ticks(pid):
    raw = read_text(f"/proc/{int(pid)}/stat")
    if not raw:
        return 0
    try:
        rest = raw.rsplit(")", 1)[1].split()
        return int(rest[19])  # field 22 (starttime), rest[0] is field 3
    except (IndexError, ValueError):
        return 0


def process_identity(pid):
    return {
        "pid": int(pid),
        "boot_id": boot_id(),
        "start_ticks": proc_start_ticks(pid),
        "comm": process_comm(pid),
    }


def _preexec_pdeathsig():
    libc = ctypes.CDLL(None, use_errno=True)
    PR_SET_PDEATHSIG = 1
    libc.prctl(PR_SET_PDEATHSIG, signal.SIGTERM, 0, 0, 0)


class CaptureSession:
    def __init__(self, name, workdir):
        self.name = name
        self.workdir = workdir
        self.proc = None
        self.pgid = None
        self.script_path = None
        self.command = []
        self.target = None
        self.protocols = None
        self.started_mono = None
        self.ready_at = None
        self.stop_requested = None
        self.stopped_at = None
        self.stop_latency = None
        self.ready_event = threading.Event()
        self.ready = False
        self.events = []
        self.unsupported = []
        self.dropped = 0
        self.lost_lines = []
        self.unexpected = []
        self.stderr_lines = []
        self.attaching = ""
        self.exit_code = None
        self.reason = None
        self.proc_gone = None
        self.residual = []
        self.lock = threading.Lock()
        self._threads = []
        self._sample_enabled = False
        self._samples = []
        self._sampler_stop = threading.Event()
        self._max_rss_kb = 0
        self._max_rss_after_ready_kb = 0
        self._last_cpu_seconds = 0.0
        self._last_rss_kb = 0.0
        self._ready_cpu_seconds = None
        self._ready_rss_kb = None
        self._final_cpu_seconds = 0.0
        self._final_rss_kb = 0.0

    def _read_proc_metrics(self):
        raw = read_text(f"/proc/{self.proc.pid}/stat")
        if not raw:
            return None
        try:
            rest = raw.rsplit(")", 1)[1].split()
            clk = os.sysconf("SC_CLK_TCK")
            page = os.sysconf("SC_PAGE_SIZE")
            cpu_s = (int(rest[11]) + int(rest[12])) / clk
            rss_kb = int(rest[21]) * page / 1024
            return cpu_s, rss_kb
        except (IndexError, ValueError, OSError):
            return None

    def start(self, script_path, target, protocols, extra_env=None, sample=False):
        self.script_path = str(script_path)
        self.target = dict(target)
        self.protocols = list(protocols)
        env = os.environ.copy()
        if extra_env:
            env.update({str(k): str(v) for k, v in extra_env.items()})
        self.command = [BPFTRACE, "-B", "line", self.script_path]
        if "--unsafe" in self.command:
            raise RuntimeError("unsafe bpftrace invocation rejected")
        self.proc = subprocess.Popen(
            self.command,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            bufsize=1,
            start_new_session=True,
            preexec_fn=_preexec_pdeathsig,
            env=env,
        )
        self.pgid = self.proc.pid
        self.started_mono = time.monotonic()
        out_thread = threading.Thread(target=self._read_stdout, daemon=True)
        err_thread = threading.Thread(target=self._read_stderr, daemon=True)
        out_thread.start()
        err_thread.start()
        self._threads = [out_thread, err_thread]
        if sample:
            self._sample_enabled = True
            sampler = threading.Thread(target=self._sample_loop, daemon=True)
            sampler.start()
            self._threads.append(sampler)
        if not self.ready_event.wait(timeout=25.0):
            self.ready = False
            self.stop("provider_error")
            return False
        self.ready = True
        return True

    def _sample_loop(self):
        while not self._sampler_stop.is_set():
            metrics = self._read_proc_metrics()
            if metrics is not None:
                cpu_s, rss_kb = metrics
                with self.lock:
                    self._last_cpu_seconds = cpu_s
                    self._last_rss_kb = rss_kb
                    if rss_kb > self._max_rss_kb:
                        self._max_rss_kb = rss_kb
                    if self.ready_at is not None and rss_kb > self._max_rss_after_ready_kb:
                        self._max_rss_after_ready_kb = rss_kb
                    if len(self._samples) < 1000:
                        self._samples.append(
                            {
                                "t": time.monotonic(),
                                "cpu_s": cpu_s,
                                "rss_kb": rss_kb,
                            }
                        )
            self._sampler_stop.wait(0.1)

    def _snapshot_ready_metrics(self):
        metrics = self._read_proc_metrics()
        if metrics is not None:
            cpu_s, rss_kb = metrics
            with self.lock:
                self._ready_cpu_seconds = cpu_s
                self._ready_rss_kb = rss_kb
                self._last_cpu_seconds = cpu_s
                self._last_rss_kb = rss_kb
                if rss_kb > self._max_rss_kb:
                    self._max_rss_kb = rss_kb
                if rss_kb > self._max_rss_after_ready_kb:
                    self._max_rss_after_ready_kb = rss_kb

    def _read_stdout(self):
        try:
            for raw in self.proc.stdout:
                line = raw.rstrip("\n")
                if line == "READY":
                    if self.ready_at is None:
                        self.ready_at = time.monotonic()
                        self._snapshot_ready_metrics()
                        self.ready_event.set()
                    continue
                if line.startswith("PM_EVT|"):
                    self._parse_event(line)
                elif line.startswith("PM_UNSUP|"):
                    self._parse_unsup(line)
                elif line.startswith("Attaching "):
                    self.attaching = line
                elif line.startswith("Lost "):
                    m = re.match(r"^Lost (\d+) events$", line)
                    if m:
                        with self.lock:
                            count = int(m.group(1))
                            self.dropped += count
                            self.lost_lines.append(line)
                    else:
                        with self.lock:
                            if len(self.unexpected) < 50:
                                self.unexpected.append(line[:200])
                elif line == "":
                    continue
                else:
                    with self.lock:
                        if len(self.unexpected) < 50:
                            self.unexpected.append(line[:200])
        except (ValueError, OSError):
            pass

    def _parse_event(self, line):
        parts = line.split("|")
        if len(parts) != 13 or parts[1] != "v1":
            with self.lock:
                if len(self.unexpected) < 50:
                    self.unexpected.append(line[:200])
            return
        try:
            event = {
                "nsecs": int(parts[2]),
                "pid": int(parts[3]),
                "proto": parts[4],
                "dir": parts[5],
                "local": parts[6],
                "lport": int(parts[7]),
                "remote": parts[8],
                "rport": int(parts[9]),
                "bytes": int(parts[10]),
                "cgroup": int(parts[11]),
                "netns": int(parts[12]),
                "wall_at": now_iso(),
                "owner_comm": process_comm(int(parts[3])),
            }
        except ValueError:
            with self.lock:
                if len(self.unexpected) < 50:
                    self.unexpected.append(line[:200])
            return
        if event["bytes"] <= 0 or event["proto"] not in ("tcp", "udp") or event["dir"] not in ("sent", "recv"):
            event["invalid"] = True
        with self.lock:
            self.events.append(event)

    def _parse_unsup(self, line):
        parts = line.split("|")
        if len(parts) != 10 or parts[1] != "v1":
            with self.lock:
                if len(self.unexpected) < 50:
                    self.unexpected.append(line[:200])
            return
        try:
            event = {
                "nsecs": int(parts[2]),
                "pid": int(parts[3]),
                "proto": parts[4],
                "dir": parts[5],
                "bytes": int(parts[6]),
                "cgroup": int(parts[7]),
                "netns": int(parts[8]),
                "family": int(parts[9]),
                "owner_comm": process_comm(int(parts[3])),
            }
        except ValueError:
            with self.lock:
                if len(self.unexpected) < 50:
                    self.unexpected.append(line[:200])
            return
        with self.lock:
            self.unsupported.append(event)

    def _read_stderr(self):
        try:
            for raw in self.proc.stderr:
                with self.lock:
                    if len(self.stderr_lines) < 100:
                        self.stderr_lines.append(raw.rstrip("\n")[:300])
        except (ValueError, OSError):
            pass

    def _signal_group(self, sig):
        try:
            os.killpg(self.pgid, sig)
        except ProcessLookupError:
            pass

    def _group_exists(self):
        try:
            os.killpg(self.pgid, 0)
            return True
        except ProcessLookupError:
            return False
        except PermissionError:
            return True

    def stop(self, reason):
        if self.proc is None or self.reason is not None:
            return
        self.reason = reason
        self.stop_requested = time.monotonic()
        metrics = self._read_proc_metrics()
        if metrics is not None:
            with self.lock:
                self._final_cpu_seconds, self._final_rss_kb = metrics
                self._last_cpu_seconds, self._last_rss_kb = metrics
                if metrics[1] > self._max_rss_kb:
                    self._max_rss_kb = metrics[1]
                if self.ready_at is not None and metrics[1] > self._max_rss_after_ready_kb:
                    self._max_rss_after_ready_kb = metrics[1]
        self._signal_group(signal.SIGTERM)
        try:
            self.proc.wait(timeout=2.0)
        except subprocess.TimeoutExpired:
            self._signal_group(signal.SIGKILL)
            try:
                self.proc.wait(timeout=2.0)
            except subprocess.TimeoutExpired:
                pass
        if self.proc.returncode is None:
            self._signal_group(signal.SIGKILL)
            try:
                self.proc.wait(timeout=1.0)
            except subprocess.TimeoutExpired:
                pass
        self.exit_code = self.proc.returncode
        # Kill any surviving process-group members, then verify none remain.
        if self._group_exists():
            self._signal_group(signal.SIGKILL)
            time.sleep(0.05)
        self.proc_gone = not self._group_exists()
        self._sampler_stop.set()
        for thread in self._threads:
            if thread is not threading.current_thread():
                thread.join(timeout=2.0)
        self.stopped_at = time.monotonic()
        self.stop_latency = self.stopped_at - self.stop_requested
        self.residual = [
            p for p in scan_bpftrace_processes() if self.script_path and self.script_path in p["cmdline"]
        ]

    def wait_remaining(self, seconds, timer_stop_event=None):
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                break
            time.sleep(0.05)

    def metrics(self):
        elapsed_total = None
        active = None
        shutdown = None
        startup_ms = None
        if self.started_mono:
            end = self.stopped_at or time.monotonic()
            elapsed_total = end - self.started_mono
        if self.ready_at:
            if self.started_mono:
                startup_ms = (self.ready_at - self.started_mono) * 1000
            if self.stop_requested:
                active = self.stop_requested - self.ready_at
            else:
                active = time.monotonic() - self.ready_at
        if self.stop_requested and self.stopped_at:
            shutdown = self.stopped_at - self.stop_requested
        runtime_cpu = None
        runtime_cpu_percent = None
        if self._ready_cpu_seconds is not None:
            runtime_cpu = max(0.0, self._final_cpu_seconds - self._ready_cpu_seconds)
            if active and active > 0:
                runtime_cpu_percent = runtime_cpu / active * 100
        return {
            "startup_ms": round(startup_ms, 1) if startup_ms is not None else None,
            "active_s": round(active, 3) if active is not None else None,
            "shutdown_s": round(shutdown, 3) if shutdown is not None else None,
            "total_s": round(elapsed_total, 3) if elapsed_total is not None else None,
            "stop_latency_ms": round(self.stop_latency * 1000, 1) if self.stop_latency is not None else None,
            "exit_code": self.exit_code,
            "process_group_gone": self.proc_gone,
            "residual_processes": self.residual,
            "cpu_seconds_total": round(self._final_cpu_seconds, 3),
            "cpu_seconds_at_ready": round(self._ready_cpu_seconds, 3) if self._ready_cpu_seconds is not None else None,
            "cpu_seconds_after_ready": round(runtime_cpu, 3) if runtime_cpu is not None else None,
            "cpu_percent_after_ready": round(runtime_cpu_percent, 2) if runtime_cpu_percent is not None else None,
            "rss_kb_at_ready": round(self._ready_rss_kb, 1) if self._ready_rss_kb is not None else None,
            "max_rss_kb": round(self._max_rss_kb, 1),
            "max_rss_after_ready_kb": round(self._max_rss_after_ready_kb, 1),
            "sampled": self._sample_enabled,
        }


def scan_bpftrace_processes():
    self_pid = os.getpid()
    found = []
    try:
        entries = os.listdir("/proc")
    except OSError:
        return found
    for entry in entries:
        if not entry.isdigit():
            continue
        pid = int(entry)
        if pid == self_pid:
            continue
        try:
            raw = pathlib.Path(f"/proc/{pid}/cmdline").read_bytes()
        except OSError:
            continue
        if not raw:
            continue
        argv = [part.decode(errors="replace") for part in raw.split(b"\x00") if part]
        comm = process_comm(pid)
        if comm == "bpftrace" or (argv and argv[0] == BPFTRACE):
            found.append({"pid": pid, "comm": comm, "cmdline": " ".join(argv)[:400]})
    return found


def scan_processes_matching(substrings):
    self_pid = os.getpid()
    found = []
    try:
        entries = os.listdir("/proc")
    except OSError:
        return found
    for entry in entries:
        if not entry.isdigit():
            continue
        pid = int(entry)
        if pid == self_pid:
            continue
        try:
            raw = pathlib.Path(f"/proc/{pid}/cmdline").read_bytes()
        except OSError:
            continue
        if not raw:
            continue
        argv = [part.decode(errors="replace") for part in raw.split(b"\x00") if part]
        cmd = " ".join(argv)
        if any(sub in cmd for sub in substrings):
            found.append({"pid": pid, "comm": process_comm(pid), "cmdline": cmd[:400]})
    return found


def probe_bpftrace(tool_path, smoke_path, do_smoke=True):
    result = {
        "path": tool_path,
        "provider": "bpftrace",
        "byte_scope": "socket_app_bytes",
        "available": False,
        "version": "",
        "reasons": [],
    }
    if not os.path.isfile(tool_path):
        result["reasons"].append({"state": "Unavailable", "reason": "missing executable"})
        return result
    if not os.access(tool_path, os.X_OK):
        result["reasons"].append({"state": "Unavailable", "reason": "executable not executable"})
        return result
    try:
        proc = run_cmd([tool_path, "--version"], timeout=5)
    except (OSError, subprocess.TimeoutExpired) as exc:
        result["reasons"].append({"state": "ProviderError", "reason": f"version probe failed: {type(exc).__name__}"})
        return result
    result["version"] = proc.stdout.strip()
    if proc.returncode != 0 or proc.stdout.strip() != SUPPORTED_BPFTRACE:
        result["reasons"].append(
            {"state": "Unavailable", "reason": f"unsupported bpftrace version (expected {SUPPORTED_BPFTRACE})"}
        )
        return result
    btf = pathlib.Path("/sys/kernel/btf/vmlinux")
    if not btf.exists() or not os.access(btf, os.R_OK):
        result["reasons"].append({"state": "Unavailable", "reason": "kernel BTF /sys/kernel/btf/vmlinux unavailable"})
        return result
    lockdown_path = pathlib.Path("/sys/kernel/security/lockdown")
    lockdown = read_text(lockdown_path).strip() if lockdown_path.exists() else "absent"
    result["lockdown"] = lockdown
    if lockdown not in ("absent", "") and "[none]" not in lockdown:
        result["reasons"].append({"state": "Denied", "reason": "kernel lockdown active"})
        return result
    result["euid"] = os.geteuid()
    if os.geteuid() != 0:
        result["reasons"].append({"state": "Denied", "reason": "root required for BPF probe"})
        return result
    if do_smoke:
        started = time.monotonic()
        try:
            smoke = run_cmd([tool_path, "-B", "line", str(smoke_path)], timeout=15)
            elapsed_ms = (time.monotonic() - started) * 1000
        except subprocess.TimeoutExpired:
            result["reasons"].append({"state": "ProviderError", "reason": "smoke probe timed out"})
            return result
        smoke_ok = smoke.returncode == 0 and "READY" in smoke.stdout
        result["smoke"] = {
            "exit_code": smoke.returncode,
            "ok": smoke_ok,
            "elapsed_ms": round(elapsed_ms, 1),
            "stderr": smoke.stderr.strip()[:300],
        }
        if not smoke_ok:
            result["reasons"].append({"state": "ProviderError", "reason": "smoke probe failed"})
            return result
    result["available"] = True
    result["reasons"].append({"state": "Measured", "reason": "bpftrace version, BTF, root, and smoke probe passed"})
    return result


def render_probe(workdir, name, target, protocols, remote_addr=None, remote_port=0):
    if not isinstance(protocols, (list, tuple, set)) or not protocols:
        raise ValueError("protocols must be non-empty")
    proto_set = {str(p) for p in protocols}
    if proto_set == {"tcp", "udp"}:
        proto_code = 0
    elif proto_set == {"tcp"}:
        proto_code = 1
    elif proto_set == {"udp"}:
        proto_code = 2
    else:
        raise ValueError("invalid protocols")

    kind = target.get("kind")
    pid = int(target.get("pid", 0) or 0)
    cgroup_id = int(target.get("cgroup_id", 0) or 0)
    local_port = int(target.get("local_port", 0) or 0)
    netns_inode = int(target.get("netns_inode", 0) or 0)
    if min(pid, cgroup_id, local_port, netns_inode) < 0:
        raise ValueError("negative scope value")
    if pid > 0x7FFFFFFF or local_port > 65535:
        raise ValueError("scope value out of range")
    if kind == "process":
        if not (pid > 0 and cgroup_id == 0 and local_port == 0 and netns_inode == 0):
            raise ValueError("process scope requires only pid>0")
    elif kind == "port":
        if not (local_port > 0 and netns_inode > 0 and pid == 0 and cgroup_id == 0):
            raise ValueError("port scope requires local_port>0 and netns_inode>0 only")
    elif kind == "container":
        if not (cgroup_id > 0 and netns_inode > 0 and pid == 0 and local_port == 0):
            raise ValueError("container scope requires cgroup_id>0 and netns_inode>0 only")
    else:
        raise ValueError("unknown target kind")

    remote_filter = 0
    remote_raw = 0
    if remote_addr:
        try:
            addr = ipaddress.IPv4Address(str(remote_addr))
        except ipaddress.AddressValueError as exc:
            raise ValueError("spike supports IPv4 remote address filters only") from exc
        remote_filter = 1
        remote_raw = int.from_bytes(socket.inet_aton(str(addr)), sys.byteorder)
    if remote_port is None:
        remote_port = 0
    remote_port = int(remote_port)
    if remote_port < 0 or remote_port > 65535:
        raise ValueError("remote port out of range")

    replacements = {
        "__PID__": pid,
        "__CGROUP_ID__": cgroup_id,
        "__LOCAL_PORT__": local_port,
        "__NETNS_INODE__": netns_inode,
        "__PROTO__": proto_code,
        "__REMOTE_ADDR_FILTER__": remote_filter,
        "__REMOTE_ADDR_RAW__": remote_raw,
        "__REMOTE_PORT__": remote_port,
    }
    text = CAPTURE_TEMPLATE.read_text()
    for token, value in replacements.items():
        if token not in text:
            raise RuntimeError(f"capture template missing placeholder {token}")
        text = text.replace(token, str(int(value)))
    leftover = PLACEHOLDER_RE.findall(text)
    if leftover:
        raise RuntimeError(f"unrendered placeholders: {sorted(set(leftover))}")
    path = pathlib.Path(workdir) / f"{name}.bt"
    path.write_text(text)
    os.chmod(path, 0o600)
    return path, {
        "target": target,
        "protocols": sorted(proto_set),
        "remote_addr": str(remote_addr) if remote_addr else None,
        "remote_port": remote_port,
        "script": str(path),
    }


def analyze_events(session, target):
    by_proto_dir = {}
    owner_summary = {}
    scope_counts = {"observed_in_scope": 0, "out_of_scope": 0, "invalid": 0}
    annotated = []
    first_wall = None
    last_wall = None
    max_events = 200
    for ev in session.events:
        kind = target["kind"]
        if kind == "process":
            in_scope = ev["pid"] == int(target["pid"])
        elif kind == "port":
            in_scope = ev["lport"] == int(target["local_port"]) and ev["netns"] == int(target["netns_inode"])
        else:
            in_scope = ev["cgroup"] == int(target["cgroup_id"]) and ev["netns"] == int(target["netns_inode"])
        coverage = "observed_in_scope" if in_scope else "out_of_scope"
        if ev.get("invalid"):
            scope_counts["invalid"] += 1
        else:
            scope_counts[coverage] = scope_counts.get(coverage, 0) + 1
        comm = ev.get("owner_comm", "")
        if comm == "rootlesskit":
            attribution = "rootless_forwarder"
        elif not comm:
            attribution = "unowned_or_exited"
        elif kind == "container" and in_scope:
            attribution = "container_process"
        else:
            attribution = "observed_process"
        owner_summary.setdefault(attribution, 0)
        owner_summary[attribution] += 1
        if not ev.get("invalid"):
            bucket = by_proto_dir.setdefault(ev["proto"], {})
            bucket[ev["dir"]] = bucket.get(ev["dir"], 0) + ev["bytes"]
        if first_wall is None:
            first_wall = ev["wall_at"]
        last_wall = ev["wall_at"]
        if len(annotated) < max_events:
            annotated.append(
                {
                    "nsecs": ev["nsecs"],
                    "pid": ev["pid"],
                    "owner_comm": ev.get("owner_comm", ""),
                    "proto": ev["proto"],
                    "dir": ev["dir"],
                    "local": ev["local"],
                    "lport": ev["lport"],
                    "remote": ev["remote"],
                    "rport": ev["rport"],
                    "bytes": ev["bytes"],
                    "cgroup": ev["cgroup"],
                    "netns": ev["netns"],
                    "coverage": coverage,
                    "attribution": attribution,
                }
            )
    unsupported_scope = 0
    for ev in session.unsupported:
        if target["kind"] == "process":
            in_scope = ev["pid"] == int(target["pid"])
        elif target["kind"] == "port":
            in_scope = ev["netns"] == int(target["netns_inode"])
        else:
            in_scope = ev["cgroup"] == int(target["cgroup_id"]) and ev["netns"] == int(target["netns_inode"])
        if in_scope:
            unsupported_scope += 1
    return {
        "event_count": len(session.events),
        "by_proto_dir": by_proto_dir,
        "scope_counts": scope_counts,
        "attribution_counts": owner_summary,
        "unsupported_count": len(session.unsupported),
        "unsupported_in_scope": unsupported_scope,
        "dropped_observations": session.dropped,
        "lost_lines": list(session.lost_lines),
        "unexpected_lines": list(session.unexpected),
        "stderr": list(session.stderr_lines),
        "first_event_wall": first_wall,
        "last_event_wall": last_wall,
        "events": annotated,
    }


def question_ok(capture_result, expected_events=4):
    return (
        capture_result["event_count"] == expected_events
        and capture_result["scope_counts"].get("out_of_scope", 0) == 0
        and capture_result["dropped_observations"] == 0
        and capture_result["unsupported_count"] == 0
    )


def pick_free_port(socktype):
    s = socket.socket(socket.AF_INET, socktype)
    try:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]
    finally:
        s.close()


def pick_shared_tcp_udp_port():
    for _ in range(50):
        port = pick_free_port(socket.SOCK_STREAM)
        if port < 20000 or port > 60000:
            continue
        udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        try:
            udp.bind(("127.0.0.1", port))
            return port
        except OSError:
            continue
        finally:
            udp.close()
    raise RuntimeError("could not allocate a shared free TCP+UDP port")


class Workload:
    def __init__(self, mode, args, name, wait_go=False):
        self.mode = mode
        self.name = name
        self.wait_go = wait_go
        argv = [sys.executable, str(WORKLOAD), mode] + [str(a) for a in args]
        self.proc = subprocess.Popen(
            argv,
            stdin=subprocess.PIPE if wait_go else subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            bufsize=1,
        )
        self.ready_line = self._read_line(timeout=10.0)
        if not self.ready_line or not self.ready_line.startswith("READY "):
            err = ""
            try:
                self.proc.kill()
                _, err = self.proc.communicate(timeout=1)
            except Exception:
                pass
            raise RuntimeError(f"workload {name} failed to become ready: {self.ready_line!r} {err[:200]}")
        self.info = json.loads(self.ready_line[len("READY ") :])
        self.pid = self.proc.pid
        self.started_wall = now_iso()

    def _read_line(self, timeout):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            remaining = max(0.0, deadline - time.monotonic())
            ready, _, _ = select.select([self.proc.stdout], [], [], min(0.2, remaining))
            if ready:
                line = self.proc.stdout.readline()
                if line == "":
                    return None
                return line.rstrip("\n")
            if self.proc.poll() is not None:
                line = self.proc.stdout.readline()
                return line.rstrip("\n") if line else None
        return None

    def go(self):
        if self.wait_go and self.proc.stdin:
            try:
                self.proc.stdin.write("GO\n")
                self.proc.stdin.flush()
                self.proc.stdin.close()
            except (BrokenPipeError, OSError, ValueError):
                pass

    def finish(self, timeout=10.0):
        try:
            self.proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait(timeout=2.0)
            raise RuntimeError(f"workload {self.name} timed out")
        out = self.proc.stdout.read() if self.proc.stdout else ""
        err = self.proc.stderr.read() if self.proc.stderr else ""
        result = None
        for line in out.splitlines():
            if line.startswith("RESULT "):
                result = json.loads(line[len("RESULT ") :])
        if self.proc.returncode != 0 or result is None:
            raise RuntimeError(f"workload {self.name} failed rc={self.proc.returncode}: {err[:200]}")
        result["exit_code"] = self.proc.returncode
        result["elapsed_wall_s"] = result.get("elapsed_s", 0.0)
        return result

    def stop(self):
        if self.proc.poll() is None:
            try:
                if self.proc.stdin:
                    self.proc.stdin.close()
            except (OSError, ValueError):
                pass
            self.proc.terminate()
            try:
                self.proc.wait(timeout=1.5)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                try:
                    self.proc.wait(timeout=1.0)
                except subprocess.TimeoutExpired:
                    pass


class TcpdumpSession:
    def __init__(self, name, pcap_path, ports):
        self.name = name
        self.pcap_path = pathlib.Path(pcap_path)
        self.ports = sorted({int(p) for p in ports})
        if not self.ports or any(p <= 0 or p > 65535 for p in self.ports):
            raise ValueError("invalid tcpdump port list")
        filter_expr = " or ".join(f"port {p}" for p in self.ports)
        self.command = [TCPDUMP, "-i", "lo", "-nn", "-s", "0", "-U", "-w", str(self.pcap_path), filter_expr]
        self.proc = subprocess.Popen(
            self.command,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
            bufsize=1,
            start_new_session=True,
        )
        self.ready = threading.Event()
        self.stderr_lines = []
        self.exit_code = None
        self.stop_latency = None
        self.thread = threading.Thread(target=self._read_stderr, daemon=True)
        self.thread.start()
        if not self.ready.wait(timeout=10.0):
            self.stop()
            raise RuntimeError(f"tcpdump failed to start: {self.stderr_lines}")
        time.sleep(0.15)

    def _read_stderr(self):
        try:
            for raw in self.proc.stderr:
                line = raw.rstrip("\n")
                if len(self.stderr_lines) < 50:
                    self.stderr_lines.append(line)
                if "listening on" in line:
                    self.ready.set()
        except (ValueError, OSError):
            pass

    def stop(self):
        if self.proc.poll() is None:
            started = time.monotonic()
            try:
                os.killpg(self.proc.pid, signal.SIGINT)
            except ProcessLookupError:
                pass
            try:
                self.proc.wait(timeout=3.0)
            except subprocess.TimeoutExpired:
                try:
                    os.killpg(self.proc.pid, signal.SIGTERM)
                except ProcessLookupError:
                    pass
                try:
                    self.proc.wait(timeout=2.0)
                except subprocess.TimeoutExpired:
                    try:
                        os.killpg(self.proc.pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                    self.proc.wait(timeout=1.0)
            self.stop_latency = time.monotonic() - started
        self.exit_code = self.proc.returncode
        self.thread.join(timeout=1.0)
        pg_gone = True
        try:
            os.killpg(self.proc.pid, 0)
            pg_gone = False
        except ProcessLookupError:
            pass
        return {
            "exit_code": self.exit_code,
            "stop_latency_ms": round(self.stop_latency * 1000, 1) if self.stop_latency is not None else None,
            "process_group_gone": pg_gone,
            "stderr": self.stderr_lines,
            "pcap_bytes": self.pcap_path.stat().st_size if self.pcap_path.exists() else 0,
        }


def parse_pcap(pcap_path, ports):
    data = pathlib.Path(pcap_path).read_bytes()
    if len(data) < 24:
        return {"packets": 0, "payload_bytes": 0, "wire_bytes": 0, "error": "short pcap"}
    magic = data[:4]
    if magic in (b"\xd4\xc3\xb2\xa1", b"\x4d\x3c\xb2\xa1"):
        endian = "<"
    elif magic in (b"\xa1\xb2\xc3\xd4", b"\xa1\xb2\x3c\x4d"):
        endian = ">"
    else:
        return {"packets": 0, "payload_bytes": 0, "wire_bytes": 0, "error": f"unknown magic {magic.hex()}"}
    _, _, _, _, _, _, linktype = struct.unpack(endian + "IHHIIII", data[:24])
    server_ports = {int(p) for p in ports}
    result = {
        "linktype": linktype,
        "packets": 0,
        "payload_bytes": 0,
        "wire_bytes": 0,
        "by_proto": {},
        "by_port": {str(p): {} for p in sorted(server_ports)},
    }
    offset = 24
    while offset + 16 <= len(data):
        _, _, incl_len, orig_len = struct.unpack(endian + "IIII", data[offset : offset + 16])
        offset += 16
        pkt = data[offset : offset + incl_len]
        offset += incl_len
        if len(pkt) < orig_len and len(pkt) < 14:
            continue
        if linktype == 1:
            if len(pkt) < 14:
                continue
            ethertype = struct.unpack("!H", pkt[12:14])[0]
            pos = 14
            if ethertype == 0x8100:
                if len(pkt) < 18:
                    continue
                ethertype = struct.unpack("!H", pkt[16:18])[0]
                pos = 18
            if ethertype != 0x0800:
                continue
        elif linktype == 113:
            if len(pkt) < 16:
                continue
            pos = 16
        elif linktype == 101:
            pos = 0
        elif linktype == 0:
            if len(pkt) < 4:
                continue
            pos = 4
        else:
            continue
        ip = pkt[pos:]
        if len(ip) < 20 or (ip[0] >> 4) != 4:
            continue
        ihl = (ip[0] & 0x0F) * 4
        if ihl < 20 or len(ip) < ihl:
            continue
        total_len = struct.unpack("!H", ip[2:4])[0]
        proto_num = ip[9]
        if proto_num not in (6, 17):
            continue
        src = socket.inet_ntoa(ip[12:16])
        dst = socket.inet_ntoa(ip[16:20])
        l4 = ip[ihl:]
        if proto_num == 6:
            if len(l4) < 20:
                continue
            sport, dport = struct.unpack("!HH", l4[:4])
            thl = ((l4[12] >> 4) & 0x0F) * 4
            if thl < 20 or len(l4) < thl:
                continue
            payload = max(0, total_len - ihl - thl)
            proto = "tcp"
            l4_hdr = thl
        else:
            if len(l4) < 8:
                continue
            sport, dport = struct.unpack("!HH", l4[:4])
            payload = max(0, total_len - ihl - 8)
            proto = "udp"
            l4_hdr = 8
        if sport in server_ports and dport not in server_ports:
            key_port = sport
        elif dport in server_ports and sport not in server_ports:
            key_port = dport
        elif sport in server_ports and dport in server_ports:
            key_port = dport if dport in server_ports else sport
        else:
            continue
        wire = orig_len
        result["packets"] += 1
        result["payload_bytes"] += payload
        result["wire_bytes"] += wire
        proto_bucket = result["by_proto"].setdefault(
            proto, {"packets": 0, "payload_bytes": 0, "wire_bytes": 0}
        )
        proto_bucket["packets"] += 1
        proto_bucket["payload_bytes"] += payload
        proto_bucket["wire_bytes"] += wire
        port_bucket = result["by_port"][str(key_port)].setdefault(
            proto, {"packets": 0, "payload_bytes": 0, "wire_bytes": 0}
        )
        port_bucket["packets"] += 1
        port_bucket["payload_bytes"] += payload
        port_bucket["wire_bytes"] += wire
    return result


def docker_env():
    env = os.environ.copy()
    if "DOCKER_HOST" in env:
        return env
    uid = os.environ.get("SUDO_UID")
    if uid and pathlib.Path(f"/run/user/{uid}/docker.sock").exists():
        env["DOCKER_HOST"] = f"unix:///run/user/{uid}/docker.sock"
    return env


def docker_cmd(args, timeout=15):
    return run_cmd(["/usr/bin/docker"] + [str(a) for a in args], timeout=timeout, env=docker_env())


def docker_cleanup(name):
    try:
        docker_cmd(["rm", "-f", name], timeout=15)
    except (OSError, subprocess.TimeoutExpired):
        pass
    try:
        leftover = docker_cmd(["ps", "-a", "--filter", f"name=^/{name}$", "--format", "{{.Names}}"], timeout=10)
        return name not in [line.strip() for line in leftover.stdout.splitlines() if line.strip()]
    except (OSError, subprocess.TimeoutExpired):
        return False


def wait_container_ready(name, timeout=15.0):
    deadline = time.monotonic() + timeout
    last = ""
    while time.monotonic() < deadline:
        proc = docker_cmd(["logs", name], timeout=5)
        last = proc.stdout + proc.stderr
        for line in last.splitlines():
            if line.startswith("READY "):
                return last
        time.sleep(0.05)
    raise RuntimeError(f"container did not become ready: {last[:300]}")


def start_capture(workdir, name, target, protocols, remote_addr=None, remote_port=0, extra_env=None, sample=False):
    script_path, meta = render_probe(workdir, name, target, protocols, remote_addr, remote_port)
    session = CaptureSession(name, workdir)
    session.meta = meta
    if not session.start(script_path, target, protocols, extra_env=extra_env, sample=sample):
        raise RuntimeError(f"capture {name} failed to attach: stderr={session.stderr_lines[:3]} unexpected={session.unexpected[:3]}")
    return session


def make_args_server(port, tcp_recv=4000, tcp_send=3000, udp_recv=1500, udp_send=2000, bind="127.0.0.1", wait_go=True, skip_udp=False, tcp_chunk_bytes=0):
    args = [
        "--bind", bind,
        "--tcp-port", port,
        "--udp-port", port,
        "--tcp-recv", tcp_recv,
        "--tcp-send", tcp_send,
        "--udp-recv", udp_recv,
        "--udp-send", udp_send,
    ]
    if wait_go:
        args.append("--wait-go")
    if skip_udp:
        args.append("--skip-udp")
    if tcp_chunk_bytes:
        args += ["--tcp-chunk-bytes", tcp_chunk_bytes]
    return args


def make_args_client(host_port, local_tcp, local_udp, tcp_send=4000, tcp_recv=3000, udp_send=1500, udp_recv=2000, host="127.0.0.1", wait_go=True, skip_udp=False, tcp_chunk_bytes=0):
    args = [
        "--host", host,
        "--local-bind", "127.0.0.1",
        "--tcp-port", host_port,
        "--udp-port", host_port,
        "--local-tcp-port", local_tcp,
        "--local-udp-port", local_udp,
        "--tcp-send", tcp_send,
        "--tcp-recv", tcp_recv,
        "--udp-send", udp_send,
        "--udp-recv", udp_recv,
    ]
    if wait_go:
        args.append("--wait-go")
    if skip_udp:
        args.append("--skip-udp")
    if tcp_chunk_bytes:
        args += ["--tcp-chunk-bytes", tcp_chunk_bytes]
    return args


def scenario_capabilities(workdir, results):
    caps = probe_bpftrace(BPFTRACE, SMOKE_TEMPLATE, do_smoke=True)
    missing = probe_bpftrace("/nonexistent/bpftrace", SMOKE_TEMPLATE, do_smoke=False)
    denied = {"tested": False}
    fd, smoke_path = tempfile.mkstemp(prefix="pm-spike-smoke-", suffix=".bt", dir="/tmp")
    os.close(fd)
    smoke_copy = pathlib.Path(smoke_path)
    try:
        smoke_copy.write_text(SMOKE_TEMPLATE.read_text())
        os.chmod(smoke_copy, 0o644)
        uid = int(os.environ.get("SUDO_UID", "0") or 0)
        gid = int(os.environ.get("SUDO_GID", str(uid)) or uid)
        if uid == 0:
            uid = gid = 65534

        def drop_privs():
            os.setgroups([])
            os.setgid(gid)
            os.setuid(uid)

        try:
            proc = run_cmd([BPFTRACE, "-B", "line", str(smoke_copy)], timeout=10, preexec_fn=drop_privs)
            combined = (proc.stdout + "\n" + proc.stderr).lower()
            denied = {
                "tested": True,
                "dropped_to_uid": uid,
                "exit_code": proc.returncode,
                "denied": proc.returncode != 0
                and ("permission" in combined or "not permitted" in combined or "failed to load" in combined or "error" in combined),
                "stderr_excerpt": proc.stderr.strip()[:300],
                "stdout_excerpt": proc.stdout.strip()[:100],
            }
        except (OSError, subprocess.TimeoutExpired) as exc:
            denied = {"tested": True, "error": type(exc).__name__}
    finally:
        try:
            smoke_copy.unlink()
        except OSError:
            pass
    info = {
        "kernel": os.uname().release,
        "os_release": read_text("/etc/os-release"),
        "euid": os.geteuid(),
        "sudo_uid": os.environ.get("SUDO_UID"),
        "unprivileged_bpf_disabled": read_text("/proc/sys/kernel/unprivileged_bpf_disabled").strip(),
        "perf_event_paranoid": read_text("/proc/sys/kernel/perf_event_paranoid").strip(),
        "btf_exists": pathlib.Path("/sys/kernel/btf/vmlinux").exists(),
        "lockdown": read_text("/sys/kernel/security/lockdown").strip(),
        "bpftrace_version": caps.get("version"),
        "bpftrace_path": BPFTRACE,
        "tcpdump_path": TCPDUMP,
        "tcpdump_version": run_cmd([TCPDUMP, "--version"], timeout=5).stdout.splitlines()[0] if pathlib.Path(TCPDUMP).exists() else "",
        "docker": {},
    }
    for label, args in [
        ("docker_version", ["--version"]),
        ("docker_info", ["info", "--format", "{{json .}}"]),
    ]:
        try:
            proc = docker_cmd(args, timeout=10)
            if proc.returncode == 0:
                if label == "docker_info":
                    raw = json.loads(proc.stdout)
                    info["docker"] = {
                        "mode_socket": docker_env().get("DOCKER_HOST", ""),
                        "server_version": raw.get("ServerVersion"),
                        "docker_root_dir": raw.get("DockerRootDir"),
                        "security_options": raw.get("SecurityOptions"),
                        "cgroup_driver": raw.get("CgroupDriver"),
                        "cgroup_version": raw.get("CgroupVersion"),
                        "kernel_version": raw.get("KernelVersion"),
                        "rootless": "rootless" in json.dumps(raw.get("SecurityOptions", "")).lower()
                        or "/run/user/" in docker_env().get("DOCKER_HOST", ""),
                    }
                else:
                    info["docker"]["version_line"] = proc.stdout.strip()
        except (OSError, subprocess.TimeoutExpired, json.JSONDecodeError):
            pass
    # Package versions via dpkg-query (oracle only).
    dpkg = {}
    for pkg in ("bpftrace", "tcpdump"):
        try:
            proc = run_cmd(["dpkg-query", "-W", "-f=${Version}", pkg], timeout=5)
            if proc.returncode == 0:
                dpkg[pkg] = proc.stdout.strip()
        except (OSError, subprocess.TimeoutExpired):
            pass
    results["capabilities"] = {
        "bpftrace": caps,
        "missing_tool_probe": missing,
        "denied_probe": denied,
        "environment": info,
        "dpkg_versions": dpkg,
    }
    return caps["available"] and denied.get("denied", False) and not missing["available"] and missing["reasons"][0]["reason"] == "missing executable"


def scenario_host_scopes(workdir, results):
    port_t = pick_shared_tcp_udp_port()
    port_d = pick_shared_tcp_udp_port()
    while port_d == port_t:
        port_d = pick_shared_tcp_udp_port()
    lt1 = pick_free_port(socket.SOCK_STREAM)
    lu1 = pick_free_port(socket.SOCK_DGRAM)
    lt2 = pick_free_port(socket.SOCK_STREAM)
    lu2 = pick_free_port(socket.SOCK_DGRAM)
    host_netns = os.stat("/proc/self/ns/net").st_ino
    sessions = []
    tcpdump = None
    workloads = []
    result = {"name": "host_scope_tcp_udp", "ports": {"target": port_t, "decoy": port_d}}
    try:
        server = Workload("server", make_args_server(port_t), "target-server", wait_go=True)
        workloads.append(server)
        client = Workload("client", make_args_client(port_t, lt1, lu1), "target-client", wait_go=True)
        workloads.append(client)
        dserver = Workload("server", make_args_server(port_d), "decoy-server", wait_go=True)
        workloads.append(dserver)
        dclient = Workload("client", make_args_client(port_d, lt2, lu2), "decoy-client", wait_go=True)
        workloads.append(dclient)
        target = {"kind": "process", "pid": server.pid}
        port_target = {"kind": "port", "local_port": port_t, "netns_inode": host_netns}
        process_sess = start_capture(workdir, "process-scope", target, ["tcp", "udp"], sample=True)
        sessions.append(process_sess)
        port_sess = start_capture(workdir, "port-scope", port_target, ["tcp", "udp"])
        sessions.append(port_sess)
        tcpdump = TcpdumpSession("host-scope", workdir / "host-scope.pcap", [port_t, port_d])
        go_at = time.monotonic()
        for w in (server, client, dserver, dclient):
            w.go()
        sres = server.finish()
        cres = client.finish()
        dsres = dserver.finish()
        dcres = dclient.finish()
        exchange_elapsed = time.monotonic() - go_at
        time.sleep(0.4)
        for sess in sessions:
            sess.stop("cancelled")
        tcpdump_stop = tcpdump.stop()
        proc_analysis = analyze_events(process_sess, target)
        port_analysis = analyze_events(port_sess, port_target)
        pcap = parse_pcap(tcpdump.pcap_path, [port_t, port_d])
        expected_tcp = 4000 + 3000
        expected_udp = 1500 + 2000
        result.update(
            {
                "target_pid": server.pid,
                "client_pid": client.pid,
                "decoy_pids": [dserver.pid, dclient.pid],
                "exchange_elapsed_s": round(exchange_elapsed, 4),
                "workload": {"server": sres, "client": cres, "decoy_server": dsres, "decoy_client": dcres},
                "process_scope": {"metrics": process_sess.metrics(), "analysis": proc_analysis},
                "port_scope": {"metrics": port_sess.metrics(), "analysis": port_analysis},
                "tcpdump": {"stop": tcpdump_stop, "pcap": pcap},
                "assertions": {
                    "short_lived": exchange_elapsed < 1.0
                    and sres["elapsed_s"] < 1.0
                    and cres["elapsed_s"] < 1.0,
                    "process_counts_tcp": proc_analysis["by_proto_dir"].get("tcp") == {"recv": 4000, "sent": 3000},
                    "process_counts_udp": proc_analysis["by_proto_dir"].get("udp") == {"recv": 1500, "sent": 2000},
                    "process_four_events": proc_analysis["event_count"] == 4,
                    "process_excludes_decoy": proc_analysis["scope_counts"].get("out_of_scope", 0) == 0
                    and proc_analysis["event_count"] == 4,
                    "port_counts_tcp": port_analysis["by_proto_dir"].get("tcp") == {"recv": 4000, "sent": 3000},
                    "port_counts_udp": port_analysis["by_proto_dir"].get("udp") == {"recv": 1500, "sent": 2000},
                    "port_four_events": port_analysis["event_count"] == 4,
                    "port_excludes_decoy": port_analysis["scope_counts"].get("out_of_scope", 0) == 0
                    and port_analysis["event_count"] == 4,
                    "pcap_target_payload_tcp": pcap["by_port"][str(port_t)].get("tcp", {}).get("payload_bytes") == expected_tcp,
                    "pcap_target_payload_udp": pcap["by_port"][str(port_t)].get("udp", {}).get("payload_bytes") == expected_udp,
                    "pcap_decoy_payload_tcp": pcap["by_port"][str(port_d)].get("tcp", {}).get("payload_bytes") == expected_tcp,
                    "pcap_decoy_payload_udp": pcap["by_port"][str(port_d)].get("udp", {}).get("payload_bytes") == expected_udp,
                    "pcap_wire_exceeds_payload": pcap["wire_bytes"] > pcap["payload_bytes"],
                    "no_drops": process_sess.dropped == 0 and port_sess.dropped == 0,
                    "cleanup": process_sess.metrics()["process_group_gone"]
                    and port_sess.metrics()["process_group_gone"]
                    and tcpdump_stop["process_group_gone"]
                    and not process_sess.residual
                    and not port_sess.residual,
                },
            }
        )
    except Exception as exc:
        result["error"] = f"{type(exc).__name__}: {exc}"
    finally:
        for sess in sessions:
            try:
                sess.stop("cancelled")
            except Exception:
                pass
        if tcpdump is not None:
            try:
                tcpdump.stop()
            except Exception:
                pass
        for w in workloads:
            try:
                w.stop()
            except Exception:
                pass
    results["scenarios"]["host_scope_tcp_udp"] = result
    return result.get("assertions", {}) and all(result["assertions"].values())


def scenario_protocol_remote_filters(workdir, results):
    port = pick_shared_tcp_udp_port()
    lt1 = pick_free_port(socket.SOCK_STREAM)
    lu1 = pick_free_port(socket.SOCK_DGRAM)
    sessions = []
    workloads = []
    result = {"name": "protocol_and_remote_filters", "port": port}
    try:
        server = Workload("server", make_args_server(port), "filter-server", wait_go=True)
        workloads.append(server)
        client = Workload("client", make_args_client(port, lt1, lu1), "filter-client", wait_go=True)
        workloads.append(client)
        target = {"kind": "process", "pid": server.pid}
        wrong_port = lt1 + 1 if lt1 + 1 != lu1 else lt1 + 2
        tcp_sess = start_capture(workdir, "proto-tcp", target, ["tcp"])
        sessions.append(tcp_sess)
        udp_sess = start_capture(workdir, "proto-udp", target, ["udp"])
        sessions.append(udp_sess)
        r_tcp = start_capture(workdir, "remote-tcp-port", target, ["tcp", "udp"], remote_addr="127.0.0.1", remote_port=lt1)
        sessions.append(r_tcp)
        r_udp = start_capture(workdir, "remote-udp-port", target, ["tcp", "udp"], remote_addr="127.0.0.1", remote_port=lu1)
        sessions.append(r_udp)
        r_wrong_port = start_capture(workdir, "remote-wrong-port", target, ["tcp", "udp"], remote_addr="127.0.0.1", remote_port=wrong_port)
        sessions.append(r_wrong_port)
        r_wrong_addr = start_capture(workdir, "remote-wrong-addr", target, ["tcp", "udp"], remote_addr="127.0.0.2", remote_port=lt1)
        sessions.append(r_wrong_addr)
        go_at = time.monotonic()
        server.go()
        client.go()
        sres = server.finish()
        cres = client.finish()
        exchange_elapsed = time.monotonic() - go_at
        time.sleep(0.4)
        for sess in sessions:
            sess.stop("cancelled")
        names = {
            "tcp_only": tcp_sess,
            "udp_only": udp_sess,
            "remote_tcp_port": r_tcp,
            "remote_udp_port": r_udp,
            "wrong_remote_port": r_wrong_port,
            "wrong_remote_addr": r_wrong_addr,
        }
        analyses = {}
        for key, sess in names.items():
            analyses[key] = {
                "metrics": sess.metrics(),
                "analysis": analyze_events(sess, target),
                "request_meta": sess.meta,
            }
        result.update(
            {
                "target_pid": server.pid,
                "client_local_ports": {"tcp": lt1, "udp": lu1},
                "exchange_elapsed_s": round(exchange_elapsed, 4),
                "workload": {"server": sres, "client": cres},
                "captures": analyses,
                "assertions": {
                    "short_lived": exchange_elapsed < 1.0,
                    "tcp_filter_only_tcp": analyses["tcp_only"]["analysis"]["event_count"] == 2
                    and analyses["tcp_only"]["analysis"]["by_proto_dir"].get("tcp") == {"recv": 4000, "sent": 3000}
                    and "udp" not in analyses["tcp_only"]["analysis"]["by_proto_dir"],
                    "udp_filter_only_udp": analyses["udp_only"]["analysis"]["event_count"] == 2
                    and analyses["udp_only"]["analysis"]["by_proto_dir"].get("udp") == {"recv": 1500, "sent": 2000}
                    and "tcp" not in analyses["udp_only"]["analysis"]["by_proto_dir"],
                    "remote_tcp_port_matches_tcp_only": analyses["remote_tcp_port"]["analysis"]["event_count"] == 2
                    and analyses["remote_tcp_port"]["analysis"]["by_proto_dir"].get("tcp") == {"recv": 4000, "sent": 3000}
                    and "udp" not in analyses["remote_tcp_port"]["analysis"]["by_proto_dir"],
                    "remote_udp_port_matches_udp_only": analyses["remote_udp_port"]["analysis"]["event_count"] == 2
                    and analyses["remote_udp_port"]["analysis"]["by_proto_dir"].get("udp") == {"recv": 1500, "sent": 2000}
                    and "tcp" not in analyses["remote_udp_port"]["analysis"]["by_proto_dir"],
                    "wrong_remote_port_zero_success": analyses["wrong_remote_port"]["analysis"]["event_count"] == 0
                    and analyses["wrong_remote_port"]["analysis"]["scope_counts"].get("out_of_scope", 0) == 0
                    and analyses["wrong_remote_port"]["metrics"]["exit_code"] in (0, -15),
                    "wrong_remote_addr_zero_success": analyses["wrong_remote_addr"]["analysis"]["event_count"] == 0
                    and analyses["wrong_remote_addr"]["analysis"]["scope_counts"].get("out_of_scope", 0) == 0
                    and analyses["wrong_remote_addr"]["metrics"]["exit_code"] in (0, -15),
                    "no_drops": all(a["analysis"]["dropped_observations"] == 0 for a in analyses.values()),
                    "cleanup": all(a["metrics"]["process_group_gone"] for a in analyses.values()),
                },
            }
        )
    except Exception as exc:
        result["error"] = f"{type(exc).__name__}: {exc}"
    finally:
        for sess in sessions:
            try:
                sess.stop("cancelled")
            except Exception:
                pass
        for w in workloads:
            try:
                w.stop()
            except Exception:
                pass
    results["scenarios"]["protocol_and_remote_filters"] = result
    return result.get("assertions", {}) and all(result["assertions"].values())


def scenario_container(workdir, results):
    port_t = pick_shared_tcp_udp_port()
    port_d = pick_shared_tcp_udp_port()
    while port_d == port_t:
        port_d = pick_shared_tcp_udp_port()
    lt1 = pick_free_port(socket.SOCK_STREAM)
    lu1 = pick_free_port(socket.SOCK_DGRAM)
    lt2 = pick_free_port(socket.SOCK_STREAM)
    lu2 = pick_free_port(socket.SOCK_DGRAM)
    host_netns = os.stat("/proc/self/ns/net").st_ino
    name = f"pm-spike-{int(time.time())}-{os.getpid()}"
    CREATED_CONTAINERS.append(name)
    sessions = []
    tcpdump = None
    workloads = []
    result = {"name": "container_rootless", "container": name, "ports": {"published": port_t, "decoy": port_d}}
    try:
        image = docker_cmd(["image", "inspect", "python:3.12-slim"], timeout=10)
        if image.returncode != 0:
            raise RuntimeError("python:3.12-slim image not available locally (no network fetch in spike)")
        run_args = [
            "run", "-d", "--name", name, "--pull=never", "--label", "pm-spike-test=1",
            "-v", f"{WORKLOAD}:/spike/workload.py:ro",
            "-p", f"127.0.0.1:{port_t}:18080/tcp",
            "-p", f"127.0.0.1:{port_t}:18080/udp",
            "python:3.12-slim", "python3", "-u", "/spike/workload.py", "server",
            "--bind", "0.0.0.0", "--tcp-port", "18080", "--udp-port", "18080",
            "--tcp-recv", "4000", "--tcp-send", "3000", "--udp-recv", "1500", "--udp-send", "2000",
        ]
        run_proc = docker_cmd(run_args, timeout=30)
        if run_proc.returncode != 0:
            raise RuntimeError(f"docker run failed: {run_proc.stderr.strip()[:300]}")
        initial_logs = wait_container_ready(name)
        cpid_proc = docker_cmd(["inspect", "-f", "{{.State.Pid}}", name], timeout=10)
        cpid = int(cpid_proc.stdout.strip())
        cgroup_text = read_text(f"/proc/{cpid}/cgroup").strip()
        cgroup_path = cgroup_text.split("::", 1)[1] if "::" in cgroup_text else ""
        if not cgroup_path.startswith("/"):
            raise RuntimeError(f"unexpected container cgroup: {cgroup_text}")
        cgroup_id = os.stat(f"/sys/fs/cgroup{cgroup_path}").st_ino
        netns_inode = os.stat(f"/proc/{cpid}/ns/net").st_ino
        netns_link = os.readlink(f"/proc/{cpid}/ns/net")
        ports_proc = docker_cmd(["ps", "--filter", f"name=^{name}$", "--format", "{{.Ports}}"], timeout=10)
        identity = process_identity(cpid)
        result.update(
            {
                "container_id": docker_cmd(["inspect", "-f", "{{.Id}}", name], timeout=10).stdout.strip(),
                "container_host_pid": cpid,
                "container_identity": identity,
                "container_cgroup_path": cgroup_path,
                "container_cgroup_id": cgroup_id,
                "container_netns_inode": netns_inode,
                "container_netns_link": netns_link,
                "docker_ports": ports_proc.stdout.strip(),
                "container_ready_logs": initial_logs.strip().splitlines()[:3],
                "host_netns_inode": host_netns,
            }
        )
        # Host-side published port capture and container-side backend capture.
        container_target = {"kind": "container", "cgroup_id": cgroup_id, "netns_inode": netns_inode}
        host_port_target = {"kind": "port", "local_port": port_t, "netns_inode": host_netns}
        container_sess = start_capture(workdir, "container-scope", container_target, ["tcp", "udp"])
        sessions.append(container_sess)
        host_port_sess = start_capture(workdir, "host-published-port", host_port_target, ["tcp", "udp"])
        sessions.append(host_port_sess)
        host_client = Workload("client", make_args_client(port_t, lt1, lu1), "published-client", wait_go=True)
        workloads.append(host_client)
        dserver = Workload("server", make_args_server(port_d), "container-decoy-server", wait_go=True)
        workloads.append(dserver)
        dclient = Workload("client", make_args_client(port_d, lt2, lu2), "container-decoy-client", wait_go=True)
        workloads.append(dclient)
        tcpdump = TcpdumpSession("container-host", workdir / "container-host.pcap", [port_t, port_d])
        go_at = time.monotonic()
        host_client.go()
        dserver.go()
        dclient.go()
        cres = host_client.finish()
        dsres = dserver.finish()
        dcres = dclient.finish()
        exchange_elapsed = time.monotonic() - go_at
        deadline = time.monotonic() + 5.0
        while time.monotonic() < deadline:
            inspect = docker_cmd(["inspect", "-f", "{{.State.Running}}", name], timeout=5)
            if inspect.stdout.strip() == "false":
                break
            time.sleep(0.05)
        final_logs_proc = docker_cmd(["logs", name], timeout=5)
        final_logs = final_logs_proc.stdout + final_logs_proc.stderr
        container_result = None
        for line in final_logs.splitlines():
            if line.startswith("RESULT "):
                container_result = json.loads(line[len("RESULT ") :])
        exit_code_proc = docker_cmd(["inspect", "-f", "{{.State.ExitCode}}", name], timeout=5)
        time.sleep(0.4)
        for sess in sessions:
            sess.stop("cancelled")
        tcpdump_stop = tcpdump.stop()
        container_analysis = analyze_events(container_sess, container_target)
        host_port_analysis = analyze_events(host_port_sess, host_port_target)
        pcap = parse_pcap(tcpdump.pcap_path, [port_t, port_d])
        expected_tcp = 4000 + 3000
        expected_udp = 1500 + 2000
        host_port_owner = host_port_analysis["events"][0]["owner_comm"] if host_port_analysis["events"] else ""
        result.update(
            {
                "exchange_elapsed_s": round(exchange_elapsed, 4),
                "workload": {"published_client": cres, "decoy_server": dsres, "decoy_client": dcres, "container": container_result},
                "container_logs": final_logs.strip().splitlines(),
                "container_exit_code": exit_code_proc.stdout.strip(),
                "container_scope": {
                    "metrics": container_sess.metrics(),
                    "analysis": container_analysis,
                },
                "host_published_port_scope": {
                    "metrics": host_port_sess.metrics(),
                    "analysis": host_port_analysis,
                    "owner_comm": host_port_owner,
                },
                "tcpdump": {"stop": tcpdump_stop, "pcap": pcap},
                "assertions": {
                    "short_lived": exchange_elapsed < 1.0,
                    "container_workload_complete": container_result is not None
                    and container_result.get("tcp_received") == 4000
                    and container_result.get("tcp_sent") == 3000
                    and container_result.get("udp_received") == 1500
                    and container_result.get("udp_sent") == 2000,
                    "container_counts_tcp": container_analysis["by_proto_dir"].get("tcp") == {"recv": 4000, "sent": 3000},
                    "container_counts_udp": container_analysis["by_proto_dir"].get("udp") == {"recv": 1500, "sent": 2000},
                    "container_four_events": container_analysis["event_count"] == 4,
                    "container_excludes_host_decoy": container_analysis["scope_counts"].get("out_of_scope", 0) == 0
                    and container_analysis["event_count"] == 4,
                    "container_pid_attribution": all(e["pid"] == cpid for e in container_analysis["events"]),
                    "container_attribution_label": container_analysis["attribution_counts"].get("container_process") == 4,
                    "host_port_counts_tcp": host_port_analysis["by_proto_dir"].get("tcp") == {"recv": 4000, "sent": 3000},
                    "host_port_counts_udp": host_port_analysis["by_proto_dir"].get("udp") == {"recv": 1500, "sent": 2000},
                    "host_port_four_events": host_port_analysis["event_count"] == 4,
                    "host_port_excludes_decoy": host_port_analysis["scope_counts"].get("out_of_scope", 0) == 0
                    and host_port_analysis["event_count"] == 4,
                    "host_port_rootless_forwarder_label": host_port_owner == "rootlesskit"
                    and host_port_analysis["attribution_counts"].get("rootless_forwarder") == 4,
                    "pcap_host_payload_tcp": pcap["by_port"][str(port_t)].get("tcp", {}).get("payload_bytes") == expected_tcp,
                    "pcap_host_payload_udp": pcap["by_port"][str(port_t)].get("udp", {}).get("payload_bytes") == expected_udp,
                    "pcap_decoy_payload": pcap["by_port"][str(port_d)].get("tcp", {}).get("payload_bytes") == expected_tcp
                    and pcap["by_port"][str(port_d)].get("udp", {}).get("payload_bytes") == expected_udp,
                    "no_drops": container_sess.dropped == 0 and host_port_sess.dropped == 0,
                },
            }
        )
    except Exception as exc:
        result["error"] = f"{type(exc).__name__}: {exc}"
    finally:
        for sess in sessions:
            try:
                sess.stop("cancelled")
            except Exception:
                pass
        if tcpdump is not None:
            try:
                tcpdump.stop()
            except Exception:
                pass
        for w in workloads:
            try:
                w.stop()
            except Exception:
                pass
        result["container_cleanup_removed"] = docker_cleanup(name)
    results["scenarios"]["container_rootless"] = result
    return result.get("assertions", {}) and all(result["assertions"].values()) and result.get("container_cleanup_removed", False)


def scenario_duration_and_cleanup(workdir, results):
    sessions = []
    workloads = []
    supervisor_proc = None
    result = {"name": "duration_cancel_timeout_cleanup"}
    try:
        idle = Workload("idle", [], "idle-target", wait_go=False)
        workloads.append(idle)
        target = {"kind": "process", "pid": idle.pid}
        # Deliverable default: 10 seconds from capture start; sample idle CPU/RSS.
        default_sess = start_capture(workdir, "default-10s", target, ["tcp", "udp"], sample=True)
        sessions.append(default_sess)
        default_sess.wait_remaining(10.0)
        default_sess.stop("completed")
        default_metrics = default_sess.metrics()
        default_analysis = analyze_events(default_sess, target)

        # Early stop: cancel 0.5s after attach.
        cancel_sess = start_capture(workdir, "early-cancel", target, ["tcp", "udp"])
        sessions.append(cancel_sess)
        time.sleep(0.5)
        cancel_sess.stop("cancelled")
        cancel_metrics = cancel_sess.metrics()
        cancel_analysis = analyze_events(cancel_sess, target)

        # Explicit minimum duration (1s) expiry.
        timeout_sess = start_capture(workdir, "explicit-1s", target, ["tcp", "udp"])
        sessions.append(timeout_sess)
        timeout_sess.wait_remaining(1.0)
        timeout_sess.stop("expired")
        timeout_metrics = timeout_sess.metrics()
        timeout_analysis = analyze_events(timeout_sess, target)

        # Parent-death/disconnect cleanup using a supervisor child with PDEATHSIG.
        sup_script, _ = render_probe(workdir, "disconnect-child", target, ["tcp", "udp"])
        sup = subprocess.Popen(
            [sys.executable, str(pathlib.Path(__file__).resolve()), "--supervise", str(sup_script)],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            bufsize=1,
        )
        supervisor_proc = sup
        sup_line = None
        deadline = time.monotonic() + 20.0
        while time.monotonic() < deadline:
            ready, _, _ = select.select([sup.stdout], [], [], 0.2)
            if ready:
                line = sup.stdout.readline()
                if line.startswith("SUPERVISED "):
                    sup_line = line.rstrip("\n")
                    break
            if sup.poll() is not None:
                break
        disconnect = {"supervisor_ready": sup_line is not None}
        if sup_line:
            sup_info = json.loads(sup_line[len("SUPERVISED ") :])
            bpftrace_pid = int(sup_info["bpftrace_pid"])
            disconnect["bpftrace_pid"] = bpftrace_pid
            disconnect["bpftrace_alive_before_kill"] = pathlib.Path(f"/proc/{bpftrace_pid}").exists()
            kill_at = time.monotonic()
            sup.kill()
            sup.wait(timeout=2.0)
            gone = False
            deadline = time.monotonic() + 3.0
            while time.monotonic() < deadline:
                if not pathlib.Path(f"/proc/{bpftrace_pid}").exists():
                    gone = True
                    break
                time.sleep(0.02)
            disconnect["parent_death_cleanup_latency_ms"] = round((time.monotonic() - kill_at) * 1000, 1)
            disconnect["child_gone"] = gone
            disconnect["residual_bpftrace"] = [
                p for p in scan_bpftrace_processes() if str(sup_script) in p["cmdline"]
            ]
            if not gone:
                try:
                    os.kill(bpftrace_pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass

        # Target exit stops capture promptly and retains the short exchange.
        port = pick_shared_tcp_udp_port()
        lt1 = pick_free_port(socket.SOCK_STREAM)
        lu1 = pick_free_port(socket.SOCK_DGRAM)
        server = Workload("server", make_args_server(port), "exit-server", wait_go=True)
        workloads.append(server)
        client = Workload("client", make_args_client(port, lt1, lu1), "exit-client", wait_go=True)
        workloads.append(client)
        exit_target = {"kind": "process", "pid": server.pid}
        exit_sess = start_capture(workdir, "target-exit", exit_target, ["tcp", "udp"])
        sessions.append(exit_sess)
        server.go()
        client.go()
        exit_detect = None
        deadline = time.monotonic() + 5.0
        while time.monotonic() < deadline:
            if server.proc.poll() is not None:
                exit_detect = time.monotonic()
                break
            time.sleep(0.02)
        exit_sess.stop("target_exited")
        exit_stop = time.monotonic()
        sres = server.finish(timeout=5.0)
        cres = client.finish(timeout=5.0)
        exit_analysis = analyze_events(exit_sess, exit_target)
        exit_metrics = exit_sess.metrics()
        exit_to_stop_request_ms = (
            round((exit_sess.stop_requested - exit_detect) * 1000, 1)
            if exit_detect and exit_sess.stop_requested
            else None
        )
        exit_to_teardown_ms = round((exit_stop - exit_detect) * 1000, 1) if exit_detect else None
        result.update(
            {
                "idle_target_pid": idle.pid,
                "default_10s": {
                    "metrics": default_metrics,
                    "analysis": default_analysis,
                    "reason": default_sess.reason,
                },
                "early_cancel": {
                    "metrics": cancel_metrics,
                    "analysis": cancel_analysis,
                    "reason": cancel_sess.reason,
                },
                "explicit_1s": {
                    "metrics": timeout_metrics,
                    "analysis": timeout_analysis,
                    "reason": timeout_sess.reason,
                },
                "disconnect": disconnect,
                "target_exit": {
                    "server_pid": server.pid,
                    "client_pid": client.pid,
                    "exit_detected": exit_detect is not None,
                    "exit_to_stop_request_ms": exit_to_stop_request_ms,
                    "exit_to_teardown_ms": exit_to_teardown_ms,
                    "metrics": exit_metrics,
                    "analysis": exit_analysis,
                    "reason": exit_sess.reason,
                    "workload": {"server": sres, "client": cres},
                },
                "assertions": {
                    "default_is_10s": default_metrics["active_s"] is not None
                    and 9.8 <= default_metrics["active_s"] <= 10.5,
                    "default_zero_events_success": default_analysis["event_count"] == 0
                    and default_analysis["dropped_observations"] == 0
                    and default_analysis["unsupported_count"] == 0,
                    "default_cleanup": default_metrics["process_group_gone"]
                    and default_metrics["shutdown_s"] is not None
                    and default_metrics["shutdown_s"] < 2.0
                    and not default_sess.residual,
                    "early_cancel_released": cancel_metrics["active_s"] is not None
                    and 0.4 <= cancel_metrics["active_s"] < 0.9
                    and cancel_metrics["process_group_gone"]
                    and cancel_metrics["shutdown_s"] is not None
                    and cancel_metrics["shutdown_s"] < 2.0
                    and not cancel_sess.residual,
                    "explicit_1s_completed": timeout_metrics["active_s"] is not None
                    and 0.9 <= timeout_metrics["active_s"] <= 1.25
                    and timeout_metrics["process_group_gone"]
                    and timeout_metrics["shutdown_s"] is not None
                    and timeout_metrics["shutdown_s"] < 2.0
                    and not timeout_sess.residual,
                    "disconnect_child_gone": disconnect.get("child_gone", False)
                    and disconnect.get("parent_death_cleanup_latency_ms", 9999) < 2000
                    and not disconnect.get("residual_bpftrace"),
                    "target_exit_prompt": exit_detect is not None
                    and exit_to_stop_request_ms is not None
                    and exit_to_stop_request_ms < 250
                    and exit_to_teardown_ms is not None
                    and exit_to_teardown_ms < 2000
                    and exit_metrics["process_group_gone"]
                    and not exit_sess.residual,
                    "target_exit_retains_flow": exit_analysis["event_count"] == 4
                    and exit_analysis["by_proto_dir"].get("tcp") == {"recv": 4000, "sent": 3000}
                    and exit_analysis["by_proto_dir"].get("udp") == {"recv": 1500, "sent": 2000},
                },
            }
        )
    except Exception as exc:
        result["error"] = f"{type(exc).__name__}: {exc}"
    finally:
        if supervisor_proc is not None and supervisor_proc.poll() is None:
            try:
                supervisor_proc.kill()
                supervisor_proc.wait(timeout=1.0)
            except Exception:
                pass
        for sess in sessions:
            try:
                sess.stop("cancelled")
            except Exception:
                pass
        for w in workloads:
            try:
                w.stop()
            except Exception:
                pass
    results["scenarios"]["duration_cancel_timeout_cleanup"] = result
    return result.get("assertions", {}) and all(result["assertions"].values())


def scenario_drops_and_overhead(workdir, results):
    sessions = []
    workloads = []
    result = {"name": "drops_and_overhead"}
    try:
        # Forced small perf ring: demonstrates lost-observation detection.
        port = pick_shared_tcp_udp_port()
        lt = pick_free_port(socket.SOCK_STREAM)
        lu = pick_free_port(socket.SOCK_DGRAM)
        burst_server = Workload(
            "server",
            make_args_server(port, tcp_recv=20000, tcp_send=1, udp_recv=0, udp_send=0, wait_go=True, skip_udp=True),
            "burst-server",
            wait_go=True,
        )
        workloads.append(burst_server)
        burst_client = Workload(
            "client",
            make_args_client(port, lt, lu, tcp_send=20000, tcp_recv=1, udp_send=0, udp_recv=0, wait_go=True, skip_udp=True, tcp_chunk_bytes=1),
            "burst-client",
            wait_go=True,
        )
        workloads.append(burst_client)
        drop_target = {"kind": "process", "pid": burst_client.pid}
        drop_sess = start_capture(
            workdir, "forced-small-ring", drop_target, ["tcp"], extra_env={"BPFTRACE_PERF_RB_PAGES": "1"}, sample=True
        )
        sessions.append(drop_sess)
        burst_server.go()
        burst_client.go()
        bres = burst_client.finish(timeout=20.0)
        bsres = burst_server.finish(timeout=20.0)
        time.sleep(0.8)
        drop_sess.stop("cancelled")
        drop_metrics = drop_sess.metrics()
        drop_analysis = analyze_events(drop_sess, drop_target)
        result["forced_small_ring"] = {
            "metrics": drop_metrics,
            "analysis": drop_analysis,
            "workload": {"server": bsres, "client": bres},
            "note": "BPFTRACE_PERF_RB_PAGES=1 fault injection; not the product default (64 pages)",
        }

        # Default ring pages load overhead: 5,000 one-byte sends.
        port2 = pick_shared_tcp_udp_port()
        lt2 = pick_free_port(socket.SOCK_STREAM)
        lu2 = pick_free_port(socket.SOCK_DGRAM)
        load_server = Workload(
            "server",
            make_args_server(port2, tcp_recv=5000, tcp_send=1, udp_recv=0, udp_send=0, wait_go=True, skip_udp=True),
            "load-server",
            wait_go=True,
        )
        workloads.append(load_server)
        load_client = Workload(
            "client",
            make_args_client(port2, lt2, lu2, tcp_send=5000, tcp_recv=1, udp_send=0, udp_recv=0, wait_go=True, skip_udp=True, tcp_chunk_bytes=1),
            "load-client",
            wait_go=True,
        )
        workloads.append(load_client)
        load_target = {"kind": "process", "pid": load_client.pid}
        load_sess = start_capture(workdir, "load-default-ring", load_target, ["tcp"], sample=True)
        sessions.append(load_sess)
        load_server.go()
        load_client.go()
        lres = load_client.finish(timeout=20.0)
        lsres = load_server.finish(timeout=20.0)
        time.sleep(0.8)
        load_sess.stop("cancelled")
        load_metrics = load_sess.metrics()
        load_analysis = analyze_events(load_sess, load_target)
        result["default_ring_load"] = {
            "metrics": load_metrics,
            "analysis": load_analysis,
            "workload": {"server": lsres, "client": lres},
        }

        # Baseline burst without any capture, to measure client CPU overhead.
        port3 = pick_shared_tcp_udp_port()
        lt3 = pick_free_port(socket.SOCK_STREAM)
        lu3 = pick_free_port(socket.SOCK_DGRAM)
        base_server = Workload(
            "server",
            make_args_server(port3, tcp_recv=5000, tcp_send=1, udp_recv=0, udp_send=0, wait_go=True, skip_udp=True),
            "baseline-server",
            wait_go=True,
        )
        workloads.append(base_server)
        base_client = Workload(
            "client",
            make_args_client(port3, lt3, lu3, tcp_send=5000, tcp_recv=1, udp_send=0, udp_recv=0, wait_go=True, skip_udp=True, tcp_chunk_bytes=1),
            "baseline-client",
            wait_go=True,
        )
        workloads.append(base_client)
        base_server.go()
        base_client.go()
        bres = base_client.finish(timeout=20.0)
        bsres = base_server.finish(timeout=20.0)
        result["baseline_no_capture"] = {"workload": {"server": bsres, "client": bres}}
        result["overhead_comparison"] = {
            "client_cpu_with_capture_s": round(lres.get("cpu_s", 0.0), 4),
            "client_cpu_without_capture_s": round(bres.get("cpu_s", 0.0), 4),
            "client_cpu_delta_s": round(lres.get("cpu_s", 0.0) - bres.get("cpu_s", 0.0), 4),
            "client_elapsed_with_capture_s": round(lres.get("elapsed_s", 0.0), 4),
            "client_elapsed_without_capture_s": round(bres.get("elapsed_s", 0.0), 4),
        }
        result["assertions"] = {
            "forced_drop_observed": drop_analysis["dropped_observations"] > 0 and len(drop_analysis["lost_lines"]) > 0,
            "drop_distinct_from_empty": drop_analysis["dropped_observations"] > 0
            and drop_analysis["event_count"] >= 0,
            "drop_cleanup": drop_metrics["process_group_gone"] and not drop_sess.residual,
            "load_cleanup": load_metrics["process_group_gone"] and not load_sess.residual,
            "load_events_seen": load_analysis["event_count"] > 0,
            "baseline_workload_ok": bres["tcp_sent"] == 5000 and bsres["tcp_received"] == 5000,
        }
    except Exception as exc:
        result["error"] = f"{type(exc).__name__}: {exc}"
    finally:
        for sess in sessions:
            try:
                sess.stop("cancelled")
            except Exception:
                pass
        for w in workloads:
            try:
                w.stop()
            except Exception:
                pass
    results["scenarios"]["drops_and_overhead"] = result
    return result.get("assertions", {}) and all(result["assertions"].values())


def scenario_final_cleanup(workdir, results, baseline_bpftrace):
    residual_bpftrace = scan_bpftrace_processes()
    residual_workloads = scan_processes_matching([str(WORKLOAD), "pm-spike-smoke-"])
    residual_tcpdump = scan_processes_matching([str(workdir).rstrip("/") + "/"])
    containers_remaining = {}
    for name in CREATED_CONTAINERS:
        proc = docker_cmd(["ps", "-a", "--filter", f"name=^/{name}$", "--format", "{{.Names}}"], timeout=10)
        containers_remaining[name] = [line.strip() for line in proc.stdout.splitlines() if line.strip()]
    cleanup = {
        "bpftrace_baseline": baseline_bpftrace,
        "bpftrace_after": residual_bpftrace,
        "workload_processes_after": residual_workloads,
        "processes_matching_workdir_after": residual_tcpdump,
        "containers_created": CREATED_CONTAINERS,
        "containers_remaining": containers_remaining,
        "ok": not residual_bpftrace
        and not residual_workloads
        and not residual_tcpdump
        and all(not v for v in containers_remaining.values()),
    }
    results["final_cleanup"] = cleanup
    return cleanup["ok"]


def supervise_mode(script_path):
    proc = subprocess.Popen(
        [BPFTRACE, "-B", "line", script_path],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        bufsize=1,
        start_new_session=True,
        preexec_fn=_preexec_pdeathsig,
    )
    ready = False
    deadline = time.monotonic() + 20.0
    while time.monotonic() < deadline:
        ready_fds, _, _ = select.select([proc.stdout], [], [], 0.2)
        if ready_fds:
            line = proc.stdout.readline()
            if line.startswith("READY"):
                ready = True
                break
        if proc.poll() is not None:
            break
    print(
        "SUPERVISED "
        + json.dumps({"supervisor_pid": os.getpid(), "bpftrace_pid": proc.pid, "ready": ready}),
        flush=True,
    )
    # Drain stdout so perf output cannot block; ignore content.
    def drain():
        try:
            for _ in proc.stdout:
                pass
        except (ValueError, OSError):
            pass

    thread = threading.Thread(target=drain, daemon=True)
    thread.start()
    try:
        proc.wait()
    except KeyboardInterrupt:
        try:
            os.killpg(proc.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
        proc.wait(timeout=3.0)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--out", default="", help="artifact directory (default: new temporary directory)")
    parser.add_argument("--supervise", default="", help=argparse.SUPPRESS)
    args = parser.parse_args()

    if args.supervise:
        supervise_mode(args.supervise)
        return 0

    if os.geteuid() != 0:
        print("run.sh must run as root (helper context); use sudo -n ./scripts/spike-capture/run.sh", file=sys.stderr)
        return 2
    for required in (BPFTRACE, TCPDUMP, "/usr/bin/docker"):
        if not os.path.exists(required):
            print(f"missing required tool: {required}", file=sys.stderr)
            return 2
    if args.out:
        workdir = pathlib.Path(args.out)
        workdir.mkdir(parents=True, exist_ok=True)
        os.chmod(workdir, 0o755)
    else:
        workdir = pathlib.Path(tempfile.mkdtemp(prefix="pm-spike-"))
    log(f"artifacts: {workdir}")

    baseline_bpftrace = scan_bpftrace_processes()
    results = {
        "started_at": now_iso(),
        "host": os.uname().nodename,
        "workdir": str(workdir),
        "scenarios": {},
        "gate": {},
    }
    success = {}

    try:
        success["capabilities"] = scenario_capabilities(workdir, results)
        log(f"capabilities: {'PASS' if success['capabilities'] else 'FAIL'}")
        success["host_scope_tcp_udp"] = scenario_host_scopes(workdir, results)
        log(f"host_scope_tcp_udp: {'PASS' if success['host_scope_tcp_udp'] else 'FAIL'}")
        success["protocol_and_remote_filters"] = scenario_protocol_remote_filters(workdir, results)
        log(f"protocol_and_remote_filters: {'PASS' if success['protocol_and_remote_filters'] else 'FAIL'}")
        success["container_rootless"] = scenario_container(workdir, results)
        log(f"container_rootless: {'PASS' if success['container_rootless'] else 'FAIL'}")
        success["duration_cancel_timeout_cleanup"] = scenario_duration_and_cleanup(workdir, results)
        log(f"duration_cancel_timeout_cleanup: {'PASS' if success['duration_cancel_timeout_cleanup'] else 'FAIL'}")
        success["drops_and_overhead"] = scenario_drops_and_overhead(workdir, results)
        log(f"drops_and_overhead: {'PASS' if success['drops_and_overhead'] else 'FAIL'}")
        success["final_cleanup"] = scenario_final_cleanup(workdir, results, baseline_bpftrace)
        log(f"final_cleanup: {'PASS' if success['final_cleanup'] else 'FAIL'}")
    finally:
        results["finished_at"] = now_iso()
        results["success"] = success
        results["gate"] = {
            "at15_live": success.get("host_scope_tcp_udp")
            and success.get("protocol_and_remote_filters")
            and success.get("container_rootless"),
            "at16_live": success.get("duration_cancel_timeout_cleanup"),
            "at17_live": success.get("capabilities") and success.get("drops_and_overhead"),
            "cleanup": success.get("final_cleanup"),
        }
        results["gate"]["pass"] = all(results["gate"].values())
        results_path = workdir / "results.json"
        results_path.write_text(json.dumps(results, indent=2, sort_keys=True) + "\n")
        log(f"results: {results_path}")
        log(f"gate: {json.dumps(results['gate'])}")
        log(f"ALL PASS: {results['gate']['pass']}")
    return 0 if results.get("gate", {}).get("pass") else 1


if __name__ == "__main__":
    sys.exit(main())
