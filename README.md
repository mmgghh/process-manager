# process-manager

A fast, read-only terminal inspector for processes, sockets, Docker port mappings, and proxy indicators on a single Debian 13 host.

> **Status:** Early development. The repository is being bootstrapped; application code has not landed yet.

## Planned capabilities

- Browse local processes with CPU, memory, swap, user, systemd unit, and state details.
- Search, filter, sort, and switch between a flat list and a parent-child tree.
- Watch updates about once per second, pause refreshes, and keep selection stable across reordering.
- Inspect local TCP/UDP sockets, process ownership, and live TCP rate estimates.
- Correlate published Docker ports with containers and, where attributable, backend processes.
- Identify HTTP/SOCKS proxy launch settings and observed proxy endpoint connections.
- Optionally request administrator approval for scoped access to restricted data.
- Optionally run bounded, metadata-only traffic captures for a process, port, or container.

The tool is strictly read-only: it never sends signals, attaches with ptrace, modifies Docker, or captures packet payloads.

## Planned stack

- Go 1.26.0+
- [`github.com/gdamore/tcell/v3`](https://github.com/gdamore/tcell) v3.6.x
- Debian 13 (trixie), Linux 6.12 LTS, cgroup v2
- Direct procfs, `NETLINK_SOCK_DIAG`, systemd D-Bus, and Docker Engine HTTP over Unix sockets

The unprivileged TUI is designed to work as an ordinary user. An optional root-only helper handles administrator-approved restricted reads and capture; it is not setuid and does not run as a daemon.

## Development

Build, test, packaging, and usage instructions will be added as implementation progresses. Planned repository commands include `make build`, `make test`, `make race`, and `make lint`.

Local planning notes under `docs/local_docs/` are intentionally ignored by Git and are not part of the repository.

## License

Original code is planned to be released under the MIT License.
