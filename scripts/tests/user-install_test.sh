#!/usr/bin/env bash
# Test the per-user tarball, installer, and uninstaller without sudo/network.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$repo_root"

fail() {
  echo "user-install_test: $*" >&2
  exit 1
}

pass() {
  echo "user-install_test: PASS: $*"
}

for script in scripts/package-user.sh scripts/install-user.sh scripts/uninstall-user.sh; do
  [[ -x "$script" ]] || fail "script missing or not executable: $script"
done
bash -n scripts/package-user.sh scripts/install-user.sh scripts/uninstall-user.sh

if command -v shellcheck >/dev/null 2>&1; then
  shellcheck scripts/package-user.sh scripts/install-user.sh scripts/uninstall-user.sh scripts/tests/user-install_test.sh
  pass "shellcheck clean"
else
  fail "shellcheck is required for user-install_test.sh"
fi

tmp_dir="$(mktemp -d)"
version="1.0.0-test"
epoch=1700000000
tarball=""
tarball_preexisting=0
cleanup() {
  if [[ -n "$tarball" && "$tarball_preexisting" -eq 0 ]]; then
    rm -f -- "$tarball"
  fi
  rm -rf -- "$tmp_dir"
}
trap cleanup EXIT

# Build the tarball with a fixed SOURCE_DATE_EPOCH.
make_out="$(make package-user VERSION="$version" SOURCE_DATE_EPOCH="$epoch")"
tarball="$(printf '%s\n' "$make_out" | awk '/^package-user: /{print $2}' | tail -n1)"
[[ -n "$tarball" && -f "$tarball" ]] || fail "package-user did not produce a tarball: $make_out"
[[ "$(basename "$tarball")" == "process-manager_${version}_linux_amd64.tar.gz" ]] ||
  fail "unexpected tarball filename: $tarball"
pass "make package-user builds dist/process-manager_<version>_linux_<arch>.tar.gz"

top="$(basename "$tarball" .tar.gz)"
tar_entries="$(tar -tzf "$tarball")"
[[ -n "$tar_entries" ]] || fail "tarball is empty"
if printf '%s\n' "$tar_entries" | cut -d/ -f1 | sort -u | grep -vFxq "$top"; then
  fail "tarball has entries outside top-level directory $top"
fi
for rel in \
  bin/process-manager \
  share/man/man1/process-manager.1 \
  share/doc/process-manager/README.md \
  share/doc/process-manager/LICENSE \
  share/doc/process-manager/THIRD_PARTY_NOTICES.md \
  install-user.sh \
  uninstall-user.sh \
  SHA256SUMS; do
  printf '%s\n' "$tar_entries" | grep -Fxq "$top/$rel" || fail "tarball missing $rel"
done
python3 - "$tarball" "$epoch" <<'PY'
import sys
import tarfile

path, epoch = sys.argv[1], int(sys.argv[2])
with open(path, "rb") as fh:
    gzip_header = fh.read(10)
if gzip_header[:2] != b"\x1f\x8b":
    raise SystemExit("user-install_test: not a gzip archive")
if gzip_header[4:8] != b"\x00\x00\x00\x00":
    raise SystemExit("user-install_test: gzip header timestamp is not normalized")
with tarfile.open(path, "r:gz") as tf:
    members = tf.getmembers()
if not members:
    raise SystemExit("user-install_test: empty tar archive")
for member in members:
    if member.mtime != epoch:
        raise SystemExit(f"user-install_test: {member.name} mtime {member.mtime} != {epoch}")
    if member.uid != 0 or member.gid != 0:
        raise SystemExit(f"user-install_test: {member.name} owner not normalized")
PY
pass "tarball layout and normalized timestamps match SOURCE_DATE_EPOCH"

extract_dir="$tmp_dir/extracted"
mkdir -p "$extract_dir"
tar -xzf "$tarball" -C "$extract_dir"
pkg_dir="$extract_dir/$top"
[[ -x "$pkg_dir/install-user.sh" && -x "$pkg_dir/uninstall-user.sh" ]] || fail "extracted scripts are not executable"
(cd "$pkg_dir" && sha256sum -c SHA256SUMS >/dev/null)
grep -Fq 'sha256sum -c SHA256SUMS' "$pkg_dir/share/doc/process-manager/README.md" ||
  fail "checksum verification instructions missing from tarball README"
grep -Fq 'sha256sum -c SHA256SUMS' <(bash scripts/package-user.sh --help) ||
  fail "checksum verification instructions missing from package-user --help"
pass "SHA256SUMS verifies and checksum instructions are present"

# Fake privilege/network commands prove install/uninstall never invoke them.
fake_bin="$tmp_dir/fakebin"
mkdir -p "$fake_bin"
for cmd in sudo curl wget apt apt-get; do
  cat >"$fake_bin/$cmd" <<EOF
#!/bin/sh
echo "unexpected command: $cmd" >&2
exit 99
EOF
  chmod 0755 "$fake_bin/$cmd"
done
run_clean() {
  env -u PREFIX HOME="$tmp_dir/home" PATH="$fake_bin:$PATH" "$@"
}

mkdir -p "$tmp_dir/home"
prefix="$tmp_dir/home/.local"
mkdir -p "$prefix/bin" "$prefix/share/doc/process-manager" "$prefix/share/man/man1" "$prefix/share"
printf 'keep-bin\n' >"$prefix/bin/unrelated"
printf 'keep-doc\n' >"$prefix/share/doc/process-manager/unrelated.txt"
printf 'keep-man\n' >"$prefix/share/man/man1/other.1"
printf 'keep-share\n' >"$prefix/share/unrelated-root"

# Default install uses ${PREFIX:-$HOME/.local}.
run_clean "$pkg_dir/install-user.sh"
for rel in \
  bin/process-manager \
  share/man/man1/process-manager.1 \
  share/doc/process-manager/README.md \
  share/doc/process-manager/LICENSE \
  share/doc/process-manager/THIRD_PARTY_NOTICES.md \
  share/doc/process-manager/install-manifest; do
  [[ -f "$prefix/$rel" ]] || fail "default install missing $rel"
done
[[ -x "$prefix/bin/process-manager" ]] || fail "installed binary is not executable"
[[ "$(cat "$prefix/bin/unrelated")" == "keep-bin" ]] || fail "installer changed unrelated bin file"
[[ "$(cat "$prefix/share/doc/process-manager/unrelated.txt")" == "keep-doc" ]] || fail "installer changed unrelated doc file"
[[ "$(cat "$prefix/share/man/man1/other.1")" == "keep-man" ]] || fail "installer changed unrelated man file"
[[ "$(cat "$prefix/share/unrelated-root")" == "keep-share" ]] || fail "installer changed unrelated share file"
version_out="$(run_clean "$prefix/bin/process-manager" --version)"
[[ "$version_out" == *"process-manager"* && "$version_out" == *"$version"* ]] ||
  fail "installed --version output unexpected: $version_out"
run_clean "$prefix/bin/process-manager" --help | grep -Fq -- '--version' || fail "installed --help unexpected"
manifest_before="$(cat "$prefix/share/doc/process-manager/install-manifest")"
expected_manifest=$'bin/process-manager\nshare/doc/process-manager/LICENSE\nshare/doc/process-manager/README.md\nshare/doc/process-manager/THIRD_PARTY_NOTICES.md\nshare/man/man1/process-manager.1'
[[ "$manifest_before" == "$expected_manifest" ]] || fail "install-manifest contents unexpected: $manifest_before"
pass "install-user.sh installs into default prefix, works without sudo/network, preserves unrelated files"

# Basic inspection must launch in a PTY without helper/sudo/Docker.
python3 - "$prefix/bin/process-manager" "$tmp_dir/home" "$fake_bin" <<'PY'
import fcntl
import os
import pty
import re
import select
import struct
import subprocess
import sys
import termios
import time

binary, home, fake_bin = sys.argv[1], sys.argv[2], sys.argv[3]
master, slave = pty.openpty()
fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 100, 0, 0))
env = os.environ.copy()
env.update({
    "HOME": home,
    "PATH": fake_bin + ":" + env.get("PATH", "/usr/bin:/bin"),
    "TERM": "xterm-256color",
    "NO_COLOR": "1",
    "TCELL_NEGOTIATE": "disable",
})
proc = subprocess.Popen(
    [binary],
    stdin=slave,
    stdout=slave,
    stderr=slave,
    env=env,
    close_fds=True,
    start_new_session=True,
)
os.close(slave)
raw = b""
deadline = time.time() + 12.0
quit_sent = False
try:
    while time.time() < deadline:
        ready, _, _ = select.select([master], [], [], 0.05)
        if ready:
            try:
                chunk = os.read(master, 8192)
            except OSError:
                chunk = b""
            if not chunk:
                break
            raw += chunk
        clean = re.sub(
            r"\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07]*(?:\x07|\x1b\\)|.)",
            "",
            raw.decode("utf-8", "replace"),
        )
        if not quit_sent and "Process Inspector" in clean and "PID" in clean and "COMMAND" in clean and "process-manager" in clean:
            os.write(master, b"q")
            quit_sent = True
        if quit_sent and proc.poll() is not None:
            break
finally:
    if proc.poll() is None:
        proc.kill()
        proc.wait(timeout=5)
    os.close(master)
if not quit_sent:
    sys.stderr.write("user-install_test: installed TUI did not render header/list before timeout\n")
    sys.exit(1)
if proc.returncode != 0:
    sys.stderr.write(f"user-install_test: installed TUI exited with status {proc.returncode}\n")
    sys.exit(1)
PY
pass "installed binary launches basic inspection in a PTY without helper, sudo, or Docker"

# Reinstall is idempotent and preserves unrelated files.
run_clean "$pkg_dir/install-user.sh"
[[ "$(cat "$prefix/share/doc/process-manager/install-manifest")" == "$manifest_before" ]] ||
  fail "reinstall changed install-manifest"
[[ "$(cat "$prefix/bin/unrelated")" == "keep-bin" ]] || fail "reinstall changed unrelated bin file"
run_clean "$prefix/bin/process-manager" --version | grep -Fq "$version" || fail "reinstalled binary version unexpected"
pass "reinstall is idempotent without --force"

# Overwrite protection and --force.
prefix_force="$tmp_dir/prefix-force"
mkdir -p "$prefix_force/bin"
printf 'sentinel-binary\n' >"$prefix_force/bin/process-manager"
printf 'keep-me\n' >"$prefix_force/bin/keep"
if run_clean "$pkg_dir/install-user.sh" --prefix "$prefix_force" >/dev/null 2>&1; then
  fail "installer overwrote unlisted pre-existing file without --force"
fi
[[ "$(cat "$prefix_force/bin/process-manager")" == "sentinel-binary" ]] ||
  fail "unlisted pre-existing file was modified despite refusal"
[[ ! -e "$prefix_force/share/man/man1/process-manager.1" ]] ||
  fail "installer partially installed files before refusing overwrite"
run_clean "$pkg_dir/install-user.sh" --prefix "$prefix_force" --force
run_clean "$prefix_force/bin/process-manager" --version | grep -Fq "$version" ||
  fail "forced install did not replace pre-existing file"
[[ "$(cat "$prefix_force/bin/keep")" == "keep-me" ]] || fail "--force changed unrelated file"
pass "installer refuses unlisted overwrite unless --force"

# Uninstall removes only manifest files and leaves unrelated files.
run_clean "$pkg_dir/uninstall-user.sh"
for rel in \
  bin/process-manager \
  share/man/man1/process-manager.1 \
  share/doc/process-manager/README.md \
  share/doc/process-manager/LICENSE \
  share/doc/process-manager/THIRD_PARTY_NOTICES.md \
  share/doc/process-manager/install-manifest; do
  [[ ! -e "$prefix/$rel" ]] || fail "uninstall left manifest file: $rel"
done
[[ "$(cat "$prefix/bin/unrelated")" == "keep-bin" ]] || fail "uninstall removed unrelated bin file"
[[ "$(cat "$prefix/share/doc/process-manager/unrelated.txt")" == "keep-doc" ]] || fail "uninstall removed unrelated doc file"
[[ "$(cat "$prefix/share/man/man1/other.1")" == "keep-man" ]] || fail "uninstall removed unrelated man file"
[[ "$(cat "$prefix/share/unrelated-root")" == "keep-share" ]] || fail "uninstall removed unrelated share file"
pass "uninstall removes only manifest-listed files and preserves unrelated files"

# PREFIX env works and uninstall removes empty owned directories.
prefix_env="$tmp_dir/prefix-env"
env HOME="$tmp_dir/home" PATH="$fake_bin:$PATH" PREFIX="$prefix_env" "$pkg_dir/install-user.sh"
[[ -x "$prefix_env/bin/process-manager" ]] || fail "PREFIX env install failed"
env HOME="$tmp_dir/home" PATH="$fake_bin:$PATH" PREFIX="$prefix_env" "$pkg_dir/uninstall-user.sh"
[[ ! -e "$prefix_env/bin" && ! -e "$prefix_env/share" ]] ||
  fail "uninstall did not remove empty owned directories under prefix"
[[ -d "$prefix_env" ]] || fail "uninstall removed the prefix directory itself"
pass "PREFIX env and empty owned directory cleanup work"

# Manifest paths with .. or absolute paths are rejected before removal.
prefix_bad="$tmp_dir/prefix-bad"
run_clean "$pkg_dir/install-user.sh" --prefix "$prefix_bad" >/dev/null
printf 'outside-sentinel\n' >"$tmp_dir/outside.txt"
printf '%s\n' '../outside.txt' >"$prefix_bad/share/doc/process-manager/install-manifest"
if run_clean "$pkg_dir/uninstall-user.sh" --prefix "$prefix_bad" >/dev/null 2>&1; then
  fail "uninstall accepted a .. path in install-manifest"
fi
[[ "$(cat "$tmp_dir/outside.txt")" == "outside-sentinel" ]] || fail "uninstall deleted an outside file via .. path"
[[ -x "$prefix_bad/bin/process-manager" ]] || fail "uninstall removed files despite invalid manifest path"

prefix_abs="$tmp_dir/prefix-abs"
run_clean "$pkg_dir/install-user.sh" --prefix "$prefix_abs" >/dev/null
abs_target="$tmp_dir/abs-sentinel"
printf 'abs-sentinel\n' >"$abs_target"
printf '%s\n' "$abs_target" >"$prefix_abs/share/doc/process-manager/install-manifest"
if run_clean "$pkg_dir/uninstall-user.sh" --prefix "$prefix_abs" >/dev/null 2>&1; then
  fail "uninstall accepted an absolute path in install-manifest"
fi
[[ "$(cat "$abs_target")" == "abs-sentinel" ]] || fail "uninstall deleted a file via absolute manifest path"
[[ -x "$prefix_abs/bin/process-manager" ]] || fail "uninstall removed files despite absolute manifest path"
pass "uninstall rejects traversal and absolute manifest paths before removing anything"

echo "user-install_test: ALL PASS"
