#!/usr/bin/env python3
"""Controlled short-lived TCP/UDP workload for the capture feasibility spike.

This is a test oracle only. It exchanges fixed, known payload sizes over
loopback TCP and UDP sockets, prints a READY line, optionally waits for a GO
line on stdin, and prints a RESULT JSON line before exiting. It never parses
or emits packet contents beyond counting bytes.
"""

import argparse
import json
import os
import socket
import sys
import time


def _recv_exact(conn, size):
    data = b""
    while len(data) < size:
        chunk = conn.recv(size - len(data))
        if not chunk:
            break
        data += chunk
    return data


def _wait_go():
    line = sys.stdin.readline()
    if line.strip() != "GO":
        print("workload: expected GO on stdin", file=sys.stderr, flush=True)
        raise SystemExit(2)


def _server(args):
    family = socket.AF_INET6 if args.family == "ipv6" else socket.AF_INET
    bind_addr = args.bind
    tcp = socket.socket(family, socket.SOCK_STREAM)
    tcp.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    tcp.bind((bind_addr, args.tcp_port))
    tcp.listen(1)
    tcp.settimeout(10)
    udp = socket.socket(family, socket.SOCK_DGRAM)
    udp.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    if not args.skip_udp:
        udp.bind((bind_addr, args.udp_port))
        udp.settimeout(10)

    print(
        "READY "
        + json.dumps(
            {
                "role": "server",
                "pid": os.getpid(),
                "tcp_port": args.tcp_port,
                "udp_port": args.udp_port,
            }
        ),
        flush=True,
    )
    if args.wait_go:
        _wait_go()
    started = time.monotonic()
    cpu_started = time.process_time()

    conn, peer = tcp.accept()
    conn.settimeout(10)
    tcp_received = _recv_exact(conn, args.tcp_recv)
    if args.tcp_chunk_bytes > 0:
        payload = b"B" * args.tcp_send
        for i in range(0, len(payload), args.tcp_chunk_bytes):
            conn.sendall(payload[i : i + args.tcp_chunk_bytes])
    else:
        conn.sendall(b"B" * args.tcp_send)
    conn.close()
    tcp.close()

    udp_received = 0
    udp_sent = 0
    udp_peer = None
    if not args.skip_udp:
        data, udp_peer = udp.recvfrom(65535)
        udp_received = len(data)
        if len(data) == args.udp_recv:
            udp.sendto(b"D" * args.udp_send, udp_peer)
            udp_sent = args.udp_send
        udp.close()

    elapsed = time.monotonic() - started
    print(
        "RESULT "
        + json.dumps(
            {
                "role": "server",
                "pid": os.getpid(),
                "tcp_received": len(tcp_received),
                "tcp_sent": args.tcp_send,
                "udp_received": udp_received,
                "udp_sent": udp_sent,
                "tcp_peer": [peer[0], peer[1]],
                "udp_peer": [udp_peer[0], udp_peer[1]] if udp_peer else None,
                "elapsed_s": elapsed,
                "cpu_s": time.process_time() - cpu_started,
            }
        ),
        flush=True,
    )


def _client(args):
    family = socket.AF_INET6 if args.family == "ipv6" else socket.AF_INET
    tcp = socket.socket(family, socket.SOCK_STREAM)
    tcp.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    tcp.bind((args.local_bind, args.local_tcp_port))
    tcp.settimeout(10)
    udp = socket.socket(family, socket.SOCK_DGRAM)
    udp.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    if not args.skip_udp:
        udp.bind((args.local_bind, args.local_udp_port))
        udp.settimeout(10)

    print(
        "READY "
        + json.dumps(
            {
                "role": "client",
                "pid": os.getpid(),
                "local_tcp_port": args.local_tcp_port,
                "local_udp_port": args.local_udp_port,
            }
        ),
        flush=True,
    )
    if args.wait_go:
        _wait_go()
    started = time.monotonic()
    cpu_started = time.process_time()

    tcp.connect((args.host, args.tcp_port))
    if args.tcp_chunk_bytes > 0:
        payload = b"A" * args.tcp_send
        for i in range(0, len(payload), args.tcp_chunk_bytes):
            tcp.sendall(payload[i : i + args.tcp_chunk_bytes])
    else:
        tcp.sendall(b"A" * args.tcp_send)
    tcp_received = _recv_exact(tcp, args.tcp_recv)
    tcp.close()

    udp_received = 0
    if not args.skip_udp:
        udp.sendto(b"C" * args.udp_send, (args.host, args.udp_port))
        data, _ = udp.recvfrom(65535)
        udp_received = len(data)
    udp.close()

    elapsed = time.monotonic() - started
    print(
        "RESULT "
        + json.dumps(
            {
                "role": "client",
                "pid": os.getpid(),
                "tcp_sent": args.tcp_send,
                "tcp_received": len(tcp_received),
                "udp_sent": 0 if args.skip_udp else args.udp_send,
                "udp_received": udp_received,
                "elapsed_s": elapsed,
                "cpu_s": time.process_time() - cpu_started,
            }
        ),
        flush=True,
    )


def _idle(args):
    print("READY " + json.dumps({"role": "idle", "pid": os.getpid()}), flush=True)
    if args.wait_go:
        _wait_go()
    sys.stdin.read()
    print("RESULT " + json.dumps({"role": "idle", "pid": os.getpid()}), flush=True)


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="mode", required=True)

    server = sub.add_parser("server")
    server.add_argument("--bind", default="127.0.0.1")
    server.add_argument("--family", choices=["ipv4", "ipv6"], default="ipv4")
    server.add_argument("--tcp-port", type=int, required=True)
    server.add_argument("--udp-port", type=int, required=True)
    server.add_argument("--tcp-recv", type=int, default=4000)
    server.add_argument("--tcp-send", type=int, default=3000)
    server.add_argument("--udp-recv", type=int, default=1500)
    server.add_argument("--udp-send", type=int, default=2000)
    server.add_argument("--skip-udp", action="store_true")
    server.add_argument("--tcp-chunk-bytes", type=int, default=0)
    server.add_argument("--wait-go", action="store_true")
    server.set_defaults(func=_server)

    client = sub.add_parser("client")
    client.add_argument("--host", default="127.0.0.1")
    client.add_argument("--family", choices=["ipv4", "ipv6"], default="ipv4")
    client.add_argument("--local-bind", default="127.0.0.1")
    client.add_argument("--tcp-port", type=int, required=True)
    client.add_argument("--udp-port", type=int, required=True)
    client.add_argument("--local-tcp-port", type=int, required=True)
    client.add_argument("--local-udp-port", type=int, required=True)
    client.add_argument("--tcp-send", type=int, default=4000)
    client.add_argument("--tcp-recv", type=int, default=3000)
    client.add_argument("--udp-send", type=int, default=1500)
    client.add_argument("--udp-recv", type=int, default=2000)
    client.add_argument("--skip-udp", action="store_true")
    client.add_argument("--tcp-chunk-bytes", type=int, default=0)
    client.add_argument("--wait-go", action="store_true")
    client.set_defaults(func=_client)

    idle = sub.add_parser("idle")
    idle.add_argument("--wait-go", action="store_true")
    idle.set_defaults(func=_idle)

    args = parser.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
