#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$repo_root"

fail() {
  echo "docs_test: $*" >&2
  exit 1
}

pass() {
  echo "docs_test: PASS: $*"
}

must_have_file() {
  [[ -f "$1" ]] || fail "missing required file: $1"
}

must_contain() {
  local file="$1" needle="$2"
  if ! grep -Fq -- "$needle" "$file"; then
    fail "$file is missing required text: $needle"
  fi
}

must_match() {
  local file="$1" pattern="$2"
  if ! grep -Eiq -- "$pattern" "$file"; then
    fail "$file is missing required pattern: $pattern"
  fi
}

must_section() {
  local file="$1" heading="$2"
  if ! grep -Fq -- "$heading" "$file"; then
    fail "$file is missing required section: $heading"
  fi
}

must_not_contain() {
  local file="$1" needle="$2"
  if grep -Fq -- "$needle" "$file"; then
    fail "$file still contains stale text: $needle"
  fi
}

for f in \
  README.md \
  THIRD_PARTY_NOTICES.md \
  docs/security-model.md \
  packaging/process-manager.1 \
  packaging/process-manager-helper.8 \
  docs/adr/0001-capture-backend.md \
  scripts/licenses.sh \
  scripts/tests/licenses_test.sh \
  scripts/tests/docs_test.sh; do
  must_have_file "$f"
done
[[ -x scripts/licenses.sh ]] || fail "scripts/licenses.sh is not executable"
[[ -x scripts/tests/licenses_test.sh ]] || fail "scripts/tests/licenses_test.sh is not executable"
[[ -x scripts/tests/docs_test.sh ]] || fail "scripts/tests/docs_test.sh is not executable"
pass "required documentation, man pages, notices, security model, and scripts exist"

# Shell syntax check for all scripts (no shellcheck dependency here).
for script in scripts/*.sh scripts/tests/*.sh; do
  [[ -f "$script" ]] || continue
  bash -n "$script" || fail "shell syntax error in $script"
done

# README required sections and topics.
for heading in \
  "## What it does and does not do" \
  "## Terminal example" \
  "## Requirements" \
  "## Quick start" \
  "## Keyboard reference and lenses" \
  "### Processes lens" \
  "### Ports lens" \
  "### Docker semantics and rootless vs standard caveats" \
  "### Proxy semantics" \
  "## Lifecycle actions and confirmation" \
  "## Approval, helper setup, and security model" \
  "## Capture workflow and backend semantics" \
  "## Troubleshooting" \
  "## Building and testing" \
  "## Contributing and maintenance" \
  "## License"; do
  must_section README.md "$heading"
done
pass "README required sections present"

# Read-only and explicit non-goals.
for pattern in 'read-only' 'signals' 'ptrace' 'Docker' 'payload' 'daemon' 'setuid'; do
  must_match README.md "$pattern"
done
pass "README states read-only scope and non-goals"

# V2 lifecycle actions replace the old v1 no-signals invariant claims.
must_not_contain README.md "Send signals, stop/restart processes, attach with"
must_not_contain README.md "never add signals, stop/restart"
must_not_contain docs/security-model.md "It never sends signals"
must_not_contain packaging/process-manager.1 "It sends no signals"
must_not_contain packaging/process-manager-helper.8 "It does not provide signals"

# Terminal example.
for needle in "Process Inspector" "[1 Processes] [2 Ports]" "Details · 101 nginx" "Arguments hidden" "1/2  / search"; do
  must_contain README.md "$needle"
done
fence_count="$(grep -c '^```' README.md || true)"
if (( fence_count % 2 != 0 )); then
  fail "README has unbalanced fenced code blocks ($fence_count fences)"
fi
pass "README terminal example present and code fences balanced"

# Requirements and semantics.
for needle in \
  "Debian 13" \
  "Linux 6.12" \
  "cgroup v2" \
  "SSH" \
  "Go 1.26" \
  "tcell/v3 v3.6.0" \
  "NETLINK_SOCK_DIAG" \
  "CPU%" \
  "RSS" \
  "PSS" \
  "systemd" \
  "MainPID" \
  "shared" \
  "unowned" \
  "UDP" \
  "TCP" \
  "rate" \
  "launch settings" \
  "NO_PROXY" \
  "<invalid proxy value>" \
  "protocol unknown" \
  "per-request route verification"; do
  must_contain README.md "$needle"
done
for pattern in 'kernel threads' 'parent-child tree' 'Match case' 'Exact name' 'recent CPU' 'Quick sort'; do
  must_match README.md "$pattern"
done
pass "README requirements, lens/key semantics, and proxy semantics present"

# Docker/rootless/standard caveats.
tilde='~'
for needle in \
  "DOCKER_HOST" \
  "unix://" \
  "/run/user/<uid>/docker.sock" \
  "/var/run/docker.sock" \
  "${tilde}/.docker/config.json" \
  "RootlessKit" \
  "rootless forwarder" \
  "container scope" \
  "Standard Docker" \
  "host network"; do
  must_contain README.md "$needle"
done
for pattern in 'GET-only' 'redirects' 'restricted' 'host socket enumeration' 'never claims container ownership'; do
  must_match README.md "$pattern"
done
pass "README documents Docker discovery, rootless/standard caveats, and attribution limits"

# Helper path, launcher, sudoers rule, security model.
for needle in \
  "/usr/libexec/process-manager/helper" \
  "/usr/bin/sudo -v" \
  "sudo -n -- /usr/libexec/process-manager/helper" \
  "/etc/sudoers.d/process-manager" \
  "30-minute" \
  "60-second" \
  "5-second" \
  "64 KiB" \
  "1 MiB" \
  "16 KiB" \
  "4 concurrent" \
  "32 requests/s" \
  "docs/security-model.md"; do
  must_contain README.md "$needle"
done
rule_use_pty='Defaults!/usr/libexec/process-manager/helper !use_pty'
rule_grant='%sudo ALL=(root) /usr/libexec/process-manager/helper ""'
for file in README.md packaging/process-manager.1 packaging/process-manager-helper.8 docs/security-model.md; do
  must_contain "$file" "$rule_use_pty"
  must_contain "$file" "$rule_grant"
done
if [[ -f debian/process-manager-helper.sudoers ]]; then
  must_contain debian/process-manager-helper.sudoers "$rule_use_pty"
  must_contain debian/process-manager-helper.sudoers "$rule_grant"
fi
pass "helper path, sudoers rule, limits, and security model references agree across docs"

# helper-smoke.sh uses protocol v2 and invokes the sudoers-authorized installed
# helper after verifying the built PM_HELPER_PATH artifact matches it byte-for-byte.
for needle in \
  'PM_HELPER_PATH' \
  '/usr/libexec/process-manager/helper' \
  'cmp -s' \
  'PROTOCOL_VERSION = 2' \
  'sudo", "-n", "--", HELPER_PATH'; do
  must_contain scripts/tests/helper-smoke.sh "$needle"
done
must_not_contain scripts/tests/helper-smoke.sh '"v": 1'
must_not_contain scripts/tests/helper-smoke.sh 'result.get("version") != 1'
must_not_contain scripts/tests/helper-smoke.sh '["/usr/bin/sudo", "-n", "--", path]'

# Lifecycle actions, confirmation, elevation, warnings, and helper boundary.
for needle in \
  'Press `x`' \
  "Processes lens" \
  "container detail overlay" \
  "TERM" \
  "HUP" \
  "INT" \
  "KILL" \
  "SIGKILL requires a separate second explicit confirmation" \
  "local elevation" \
  "helper elevation" \
  "one-shot action scope" \
  "2-minute" \
  "15-second" \
  'RestartUnit("replace")' \
  "restart?t=10" \
  "10-second stop grace" \
  "without a shell" \
  "absolute executable path" \
  "absolute working directory" \
  "quotes and backslash escapes" \
  "globbing" \
  "operator environment" \
  "confirmed exited" \
  "survives TUI exit" \
  "not reaped or killed" \
  "reaped by the app while the app runs" \
  "authorization boundary" \
  "accident prevention" \
  "never logged or persisted" \
  "no automatic retry" \
  "no automatic escalation" \
  "Every action modal shows warnings"; do
  must_contain README.md "$needle"
done
for pattern in 'protocol v2' 'action\.execute' 'SIGTERM'; do
  must_match README.md "$pattern"
done
pass "README documents confirmed lifecycle actions, signals, elevation, warnings, unmanaged rules, and protocol v2"

# Unprivileged standard-Docker helper resolution of root-only cgroup/netns.
for file in README.md docs/security-model.md packaging/process-manager.1; do
  must_contain "$file" "resolves and pins"
done
must_contain packaging/process-manager-helper.8 "privileged procfs/Docker state at scope open"
must_contain cmd/process-manager/main.go "explicitly confirmed one-shot lifecycle actions"

# Capture workflow, byte semantics, backend, coverage/drops, opt-in.
for needle in \
  "bpftrace" \
  "/usr/bin/bpftrace" \
  "v0.23.2" \
  "--unsafe" \
  "/sys/kernel/btf/vmlinux" \
  "lockdown" \
  "cgroup v2" \
  "socket_app_bytes" \
  "network_bytes" \
  "Lost N events" \
  "dropped" \
  "unsupported" \
  "out-of-scope" \
  "provider_unavailable" \
  "provider_error" \
  "target_exited" \
  "completed" \
  "cancelled" \
  "expired" \
  "docs/adr/0001-capture-backend.md"; do
  must_contain README.md "$needle"
done
for pattern in 'payload' 'tcp_sendmsg' 'tcp_recvmsg' 'udp_sendmsg' 'udp_recvmsg' 'tcp_splice_read' 'IPv6' 'opt-in' 'explicit'; do
  must_match README.md "$pattern"
done
pass "README documents capture workflow, byte semantics, coverage/drops, and opt-in backend constraints"

# Troubleshooting topics and reasons.
for heading in \
  "### Denied procfs fields / restricted details" \
  "### Missing or denied Docker socket" \
  "### Missing helper or sudoers" \
  "### Missing or denied capture backend" \
  "### Lifecycle action failures"; do
  must_section README.md "$heading"
done
for needle in \
  "missing executable" \
  "unsupported bpftrace version" \
  "kernel BTF unavailable" \
  "kernel lockdown active" \
  "cgroup v2 unavailable" \
  "root required for BPF probe" \
  "smoke probe failed" \
  "Helper unavailable" \
  "Authorization denied"; do
  must_contain README.md "$needle"
done
for needle in \
  "helper unavailable" \
  "denied" \
  "process already exited" \
  "identity changed" \
  "replacement not observed" \
  "original still running; replacement not started"; do
  must_contain README.md "$needle"
done
pass "README troubleshooting covers procfs, Docker, helper/sudoers, capture, and lifecycle action failures"

# Quick-start command contracts (Task 18/19 naming and planned placeholders).
for needle in \
  "make build" \
  "make package-user" \
  "scripts/package-user.sh" \
  "scripts/install-user.sh" \
  "scripts/uninstall-user.sh" \
  "scripts/tests/user-install_test.sh" \
  "process-manager_<version>_linux_<arch>.tar.gz" \
  "sha256sum -c SHA256SUMS" \
  "scripts/build-deb.sh" \
  "process-manager_<version>_<arch>.deb" \
  "process-manager-helper_<version>_<arch>.deb" \
  "sudo apt install" \
  "sudo apt remove process-manager" \
  "sudo apt remove process-manager-helper" \
  "sudo apt purge process-manager-helper" \
  "sudo visudo -cf /etc/sudoers.d/process-manager" \
  "stat -c '%a %U:%G' /etc/sudoers.d/process-manager" \
  "scripts/tests/deb-smoke.sh" \
  "debian/tests/smoke"; do
  must_contain README.md "$needle"
done
pass "README quick-start and package/installer command contracts present"

# Building/testing, fuzz, integration variables, contributing, license.
for needle in \
  "make test" \
  "make race" \
  "make lint" \
  "make vendor" \
  "go test ./..." \
  "go test -race ./..." \
  "scripts/acceptance.sh" \
  "PM_TEST_DOCKER_MODE" \
  "PM_TEST_DOCKER_HOST" \
  "PM_TEST_HELPER" \
  "PM_TEST_ACTIONS" \
  "PM_TEST_HELPER_ACTIONS" \
  "PM_HELPER_PATH" \
  "PM_TEST_CAPTURE" \
  "PM_TEST_STRESS" \
  "scripts/tests/helper-smoke.sh" \
  "scripts/tests/helper-actions-smoke.sh" \
  "scripts/tests/docs_test.sh" \
  "scripts/tests/licenses_test.sh" \
  "shellcheck scripts/*.sh scripts/tests/*.sh" \
  "THIRD_PARTY_NOTICES.md" \
  "FuzzProcStat" \
  "FuzzProcCmdline" \
  "FuzzNetlinkParse" \
  "FuzzRedactURL" \
  "FuzzEnvelope" \
  "FuzzCaptureParser" \
  "FuzzSanitizeDisplay" \
  "GOFLAGS=-mod=vendor" \
  "GOTOOLCHAIN=local" \
  "GOPROXY=off" \
  "Dependencies and vendoring" \
  "Release checklist" \
  "MIT" \
  "LICENSE"; do
  must_contain README.md "$needle"
done
pass "README build/test, integration variables, maintenance, and license sections complete"

# Security model required content.
for heading in \
  "## Trust boundaries" \
  "## Untrusted inputs" \
  "## Credential handling" \
  "## Data retention" \
  "## Lifecycle action model" \
  "## Helper scope and authority limits" \
  "## Residual risks"; do
  must_section docs/security-model.md "$heading"
done
for pattern in \
  'root helper' \
  'compromised' \
  'terminal emulator' \
  'hidepid' \
  'sudo' \
  'capture backend' \
  'payload' \
  'not setuid' \
  'immutable' \
  'never logged|never stored' \
  'no.*persistent|none'; do
  must_match docs/security-model.md "$pattern"
done
for needle in \
  "one-shot action scope" \
  "2-minute absolute TTL" \
  "15-second idle timeout" \
  "authorization boundary" \
  "accident prevention" \
  "never logged or persisted" \
  "Docker mutation isolation" \
  'RestartUnit("replace")' \
  "restart?t=10" \
  "pidfd"; do
  must_contain docs/security-model.md "$needle"
done
for pattern in \
  'protocol v2' \
  'no automatic escalation|never.*automatically.*escalat' \
  'systemd unit pinning' \
  'survives TUI exit' \
  'not reaped or killed' \
  'reaped while' \
  'SIGTERM' \
  'sudoers membership' \
  'never logged or persisted'; do
  must_match docs/security-model.md "$pattern"
done
pass "security model covers trust boundaries, inputs, credentials, retention, lifecycle actions, helper limits, and residual risks"

# Source-of-truth CLI flags, helper path, sudo path, constants.
must_contain cmd/process-manager/main.go "Usage: process-manager [--version] [--help]"
must_contain cmd/process-manager/main.go 'case "--version":'
must_contain cmd/process-manager/main.go 'case "--help":'
must_contain internal/helper/main.go 'usage: process-manager-helper [--version]'
must_contain internal/helper/main.go 'args[0] == "--version"'
must_contain internal/access/launcher.go 'DefaultHelperPath = "/usr/libexec/process-manager/helper"'
must_contain internal/access/launcher.go 'DefaultSudoPath = "/usr/bin/sudo"'
must_contain internal/helper/capture.go 'CaptureBackendPath = "/usr/bin/bpftrace"'
must_contain internal/helper/capture.go 'CaptureBackendVersion = "bpftrace v0.23.2"'
must_match internal/capture/provider.go 'DefaultDuration[[:space:]]*=[[:space:]]*10 \* time\.Second'
must_match internal/capture/provider.go 'MinDuration[[:space:]]*=[[:space:]]*time\.Second'
must_match internal/capture/provider.go 'MaxDuration[[:space:]]*=[[:space:]]*60 \* time\.Second'
must_match internal/helper/limits.go 'DefaultTTL[[:space:]]*=[[:space:]]*30 \* time\.Minute'
must_match internal/helper/limits.go 'DefaultIdleTimeout[[:space:]]*=[[:space:]]*60 \* time\.Second'
must_match internal/helper/limits.go 'HeartbeatExpectation[[:space:]]*=[[:space:]]*5 \* time\.Second'
must_match internal/helper/limits.go 'DefaultMaxConcurrent[[:space:]]*=[[:space:]]*4'
must_match internal/helper/limits.go 'DefaultRequestsPerSecond[[:space:]]*=[[:space:]]*32\.0'
must_match internal/access/protocol.go 'MaxRequestBytes[[:space:]]*=[[:space:]]*64 << 10'
must_match internal/access/protocol.go 'MaxResponseBytes[[:space:]]*=[[:space:]]*1 << 20'
must_match internal/access/protocol.go 'MaxStreamEventBytes[[:space:]]*=[[:space:]]*16 << 10'
if [[ -x dist/process-manager ]]; then
  app_help="$(dist/process-manager --help)"
  [[ "$app_help" == *"Usage: process-manager [--version] [--help]"* ]] ||
    fail "built process-manager --help does not match documented synopsis"
  [[ "$app_help" == *"--version"* && "$app_help" == *"--help"* ]] ||
    fail "built process-manager --help omits documented flags"
  app_version="$(dist/process-manager --version)"
  [[ "$app_version" == *"process-manager"* ]] || fail "built process-manager --version output unexpected"
  set +e
  dist/process-manager --bogus >/dev/null 2>&1
  bogus_code=$?
  set -e
  [[ "$bogus_code" -eq 2 ]] || fail "built process-manager unknown argument exit $bogus_code, want 2"
  if [[ -x dist/process-manager-helper ]]; then
    helper_version="$(dist/process-manager-helper --version)"
    [[ "$helper_version" == *"process-manager-helper"* ]] ||
      fail "built process-manager-helper --version output unexpected"
    set +e
    dist/process-manager-helper --help >/dev/null 2>&1
    helper_help_code=$?
    set -e
    [[ "$helper_help_code" -eq 2 ]] || fail "built helper accepted --help with exit $helper_help_code, want 2"
  fi
fi
pass "source/binary flags, helper/sudo paths, capture constants, and helper limits match docs"

# Key handlers in source vs documentation.
for snippet in \
  "case '1':" "case '2':" "case '/':" "case 'f':" "case 's':" "case 'S':" \
  "case 't':" "case 'j':" "case 'k':" "case 'K':" "case ' ':" "case 'r':" \
  "case 'a':" "case 'c':" "case 'R':" "case 'v':" "case 'C':" "case 'e':" \
  "case 'd':" "case '?':" "case 'q':"; do
  must_contain internal/tui/app.go "$snippet"
done
must_contain internal/tui/capture.go "case 'x', 'X':"
must_contain internal/tui/approval.go "case 'y', 'Y':"
must_contain internal/tui/approval.go "case 'n', 'N':"
tick='`'
for key in 1 2 / f s S t k K v C e d a c R '?' q x y n; do
  must_contain README.md "${tick}${key}${tick}"
done
for needle in 'Space' 'Tab' 'Enter' 'Esc' 'PgUp' 'Home' 'End' 'Ctrl-C' 'Shift-Tab'; do
  must_contain README.md "$needle"
done
pass "documented keys match implemented key handlers"

# Man pages: roff headers, required sections, content and consistency.
must_match packaging/process-manager.1 '^\.TH PROCESS-MANAGER 1 '
must_match packaging/process-manager-helper.8 '^\.TH PROCESS-MANAGER-HELPER 8 '
for file in packaging/process-manager.1 packaging/process-manager-helper.8; do
  for section in SYNOPSIS DESCRIPTION FILES ENVIRONMENT LIMITATIONS; do
    if ! grep -Eq "^\.SH (\"?$section\"?)$" "$file"; then
      fail "$file missing .SH $section"
    fi
  done
  if ! grep -Eq '^\.SH "?EXIT STATUS"?$' "$file"; then
    fail "$file missing .SH EXIT STATUS"
  fi
  must_contain "$file" "/usr/libexec/process-manager/helper"
  must_contain "$file" "/etc/sudoers.d/process-manager"
  must_contain "$file" "/usr/bin/bpftrace"
  must_contain "$file" "v0.23.2"
  must_contain "$file" "socket_app_bytes"
  must_contain "$file" "THIRD_PARTY_NOTICES.md"
  must_contain "$file" "docs/security-model.md"
  must_contain "$file" "0001-capture-backend.md"
done
for file in packaging/process-manager.1 packaging/process-manager-helper.8; do
  for status in 0 1 2; do
    grep -Fq ".B $status" "$file" || fail "$file missing exit status .B $status"
  done
done
pass "man page headers, sections, and exit statuses present"

grep -Eq '^\.SH KEYS$' packaging/process-manager.1 || fail "man1 missing .SH KEYS"
for key in 1 2 / f s S t k K v C e d a c R q x y n; do
  grep -Fq ".B $key" packaging/process-manager.1 || fail "man1 missing documented key .B $key"
done
grep -Fq '.B ?' packaging/process-manager.1 || fail "man1 missing documented key .B ?"
for needle in \
  "--version" \
  "--help" \
  "NO_COLOR" \
  "DOCKER_HOST" \
  "unix://" \
  "TCELL_NEGOTIATE" \
  "TCELL_ALTSCREEN" \
  "TCELL_ESCDELAY" \
  "TCELL_KEYBOARD_PROTOCOL" \
  "TCELL_TRUECOLOR" \
  "TCELL_MOUSE" \
  "COLUMNS" \
  "LINES" \
  "RUNEWIDTH_EASTASIAN" \
  "TERM" \
  "COLORTERM" \
  "LC_ALL" \
  "RootlessKit" \
  "rootless" \
  "ptrace" \
  "payload" \
  "IPv6" \
  "hidepid" \
  "socket_app_bytes" \
  "network_bytes" \
  "Lost N events" \
  "1-60"; do
  man1_text="$(sed 's/\\-/-/g' packaging/process-manager.1)"
  if ! grep -Fq -- "$needle" <<<"$man1_text"; then
    fail "man1 missing required text after roff hyphen normalization: $needle"
  fi
done
man8_text="$(sed 's/\\-/-/g' packaging/process-manager-helper.8)"
if grep -Fq -- '--help' <<<"$man8_text"; then
  fail "man8 documents unsupported --help for helper"
fi
for needle in \
  "--version" \
  "ADMINISTRATOR SETUP" \
  "ALLOWED OPERATIONS AND SCOPES" \
  "CAPTURE BACKEND DEPENDENCY" \
  "REMOVAL" \
  "AUDIT NOTES" \
  "No maintainer scripts" \
  "not setuid" \
  "no daemon" \
  "no listening socket" \
  "30-minute" \
  "60 seconds" \
  "64 KiB" \
  "1 MiB" \
  "16 KiB" \
  "bpftrace" \
  "Recommends" \
  "socket_app_bytes" \
  "Lost N events" \
  "IPv6" \
  "sudo visudo" \
  "apt remove process-manager-helper" \
  "apt purge process-manager-helper"; do
  if ! grep -Fq -- "$needle" <<<"$man8_text"; then
    fail "man8 missing required text after roff hyphen normalization: $needle"
  fi
done
grep -Eq '^\.SH LIFECYCLE ACTIONS$' packaging/process-manager.1 ||
  fail "man1 missing .SH LIFECYCLE ACTIONS"
for needle in \
  "TERM" \
  "HUP" \
  "INT" \
  "KILL" \
  "SIGKILL requires a separate second explicit confirmation" \
  "local elevation" \
  "helper elevation" \
  "one-shot action scope" \
  "2-minute" \
  "15-second" \
  'RestartUnit("replace")' \
  "restart?t=10" \
  "10-second stop grace" \
  "absolute executable" \
  "absolute working directory" \
  "without a shell" \
  "quotes and backslash escapes" \
  "globbing" \
  "operator environment" \
  "confirmed exited" \
  "survives TUI exit" \
  "not reaped or killed" \
  "authorization boundary" \
  "accident prevention" \
  "never logged or persisted" \
  "no automatic escalation" \
  "no automatic retry" \
  "warnings"; do
  if ! grep -Fq -- "$needle" <<<"$man1_text"; then
    fail "man1 missing lifecycle action text after roff hyphen normalization: $needle"
  fi
done
for pattern in 'protocol v2' 'action\.execute' 'SIGTERM'; do
  if ! grep -Eiq -- "$pattern" <<<"$man1_text"; then
    fail "man1 missing lifecycle action pattern:$pattern"
  fi
done
must_not_contain packaging/process-manager.1 "no signals, stop/restart"
for needle in \
  "Version is 2" \
  "protocol v2" \
  "action.execute" \
  "one-shot" \
  "2-minute" \
  "15-second" \
  'RestartUnit("replace")' \
  "restart?t=10" \
  "10-second" \
  "64-character" \
  "non-symlink" \
  "pidfd" \
  "authorization boundary" \
  "accident prevention" \
  "never logged or persisted" \
  "no persistent audit log" \
  "unmanaged"; do
  if ! grep -Fq -- "$needle" <<<"$man8_text"; then
    fail "man8 missing lifecycle action text after roff hyphen normalization: $needle"
  fi
done
must_not_contain packaging/process-manager-helper.8 "Version is 1"
pass "man pages cover keys, environment, helper setup/operations, lifecycle actions, audit, and capture semantics"

# Digit shortcuts and qualified descriptions stay aligned with implemented behavior.
must_contain README.md "only offered action"
must_contain packaging/process-manager.1 "also select a signal"
must_not_contain README.md "or \`1\`-\`4\` select"
must_not_contain packaging/process-manager.1 "is a read-only"
must_not_contain debian/control "strictly read-only"
must_contain debian/control "confirmed one-shot lifecycle actions"

if command -v groff >/dev/null 2>&1; then
  tmp_groff_err="$(mktemp)"
  for page in packaging/process-manager.1 packaging/process-manager-helper.8; do
    if ! groff -man -Tutf8 -ww "$page" >/dev/null 2>"$tmp_groff_err"; then
      cat "$tmp_groff_err" >&2
      rm -f "$tmp_groff_err"
      fail "groff failed on $page"
    fi
    if [[ -s "$tmp_groff_err" ]]; then
      cat "$tmp_groff_err" >&2
      rm -f "$tmp_groff_err"
      fail "groff emitted warnings for $page"
    fi
  done
  rm -f "$tmp_groff_err"
  pass "groff renders man pages without warnings"
else
  pass "groff not installed; skipped render check"
fi

# ADR and capture backend consistency.
must_contain docs/adr/0001-capture-backend.md "Status:** Accepted"
must_contain docs/adr/0001-capture-backend.md "/usr/bin/bpftrace"
must_contain docs/adr/0001-capture-backend.md "v0.23.2"
must_contain docs/adr/0001-capture-backend.md "socket_app_bytes"
must_contain docs/adr/0001-capture-backend.md "no payload bytes"
for file in README.md docs/security-model.md packaging/process-manager.1 packaging/process-manager-helper.8; do
  must_contain "$file" "0001-capture-backend.md"
done
pass "ADR 0001 and docs capture backend/version/byte-scope references agree"

# AGENTS.md current invariants and repository release metadata.
for needle in \
  "explicitly confirmed" \
  "one-shot action scope" \
  "2-minute" \
  "15-second" \
  "authorization boundary" \
  "accident prevention" \
  "survives TUI exit"; do
  must_contain AGENTS.md "$needle"
done
must_not_contain AGENTS.md "v1 is strictly read-only: no signals/stop/restart"
must_not_contain AGENTS.md "never add shell, arbitrary-path, signal, or write methods"
must_have_file docs/release-notes-2.0.0.md
for needle in \
  "2.0.0" \
  '`x` action modal' \
  "SIGKILL" \
  "protocol v2" \
  "2-minute" \
  "15-second" \
  "authorization boundary" \
  "accident prevention" \
  "survives TUI exit" \
  "never logged or persisted" \
  "PM_TEST_ACTIONS" \
  "PM_TEST_HELPER_ACTIONS" \
  "PM_TEST_HELPER" \
  "unverified"; do
  must_contain docs/release-notes-2.0.0.md "$needle"
done
must_contain debian/changelog "process-manager (2.0.0)"
# Final 2.0.0 publication wording: final release state is reported and stale
# pre-release/no-publication placeholders cannot linger in public release docs.
for file in README.md docs/release-notes-2.0.0.md debian/changelog; do
  for stale in \
    "pending release" \
    "Pending release" \
    "no tag or publication" \
    "No tag or publication" \
    "no tag, publication" \
    "No tag, publication" \
    "not tagged or published" \
    "Not tagged or published" \
    "release placeholder" \
    "Release placeholder"; do
    must_not_contain "$file" "$stale"
  done
done
for file in README.md docs/release-notes-2.0.0.md; do
  must_contain "$file" 'GitHub release `v2.0.0`'
  must_contain "$file" "per-user tarball"
  must_contain "$file" "not a signed release"
done
must_contain debian/changelog "GitHub release v2.0.0"
must_contain debian/changelog "per-user tarball"
must_contain debian/changelog "not a signed release"
python3 - <<'PY'
import email.utils
import re

with open("debian/changelog", encoding="utf-8") as fh:
    text = fh.read()
dates = []
for match in re.finditer(r"^ -- .*?  (.+)$", text, re.M):
    raw = match.group(1).strip()
    parsed = email.utils.parsedate_to_datetime(raw)
    if parsed is None or parsed.tzinfo is None:
        raise SystemExit(f"docs_test: invalid Debian changelog date: {raw}")
    dates.append((raw, parsed))
if len(dates) < 2:
    raise SystemExit("docs_test: expected at least two Debian changelog entries")
for newer, older in zip(dates, dates[1:]):
    if newer[1] <= older[1]:
        raise SystemExit(
            f"docs_test: changelog date {newer[0]} is not newer than {older[0]}"
        )
PY
pass "AGENTS.md invariants, 2.0.0 release notes, changelog entry, and increasing changelog dates present"

# Makefile and CI wiring for docs/license checks.
for target in docs licenses notices; do
  grep -Eq "^${target}:" Makefile || fail "Makefile missing target: $target"
done
must_contain Makefile "bash scripts/tests/docs_test.sh"
must_contain Makefile "bash scripts/licenses.sh --check"
must_contain .github/workflows/ci.yml "bash scripts/tests/docs_test.sh"
must_contain .github/workflows/ci.yml "bash scripts/tests/licenses_test.sh"
must_contain .github/workflows/ci.yml "bash scripts/licenses.sh --check"
pass "Makefile and CI wire docs and license checks"

# Optional consistency with Task 18 packaging metadata when present.
if [[ -f debian/control ]]; then
  must_contain debian/control "Package: process-manager"
  must_contain debian/control "Package: process-manager-helper"
fi
if [[ -f debian/rules ]]; then
  must_contain debian/rules "GOFLAGS=-mod=vendor"
fi

echo "docs_test: ALL PASS"
