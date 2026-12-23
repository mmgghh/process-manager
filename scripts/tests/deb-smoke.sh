#!/usr/bin/env bash
# Live Debian package smoke test. Requires root or passwordless sudo and builds
# or accepts the .deb pair produced by scripts/build-deb.sh.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$repo_root"

fail() {
  echo "deb-smoke: $*" >&2
  exit 1
}

version="$(dpkg-parsechangelog -S Version)"
arch="$(dpkg --print-architecture)"
main_deb="${1:-$repo_root/dist/process-manager_${version}_${arch}.deb}"
helper_deb="${2:-$repo_root/dist/process-manager-helper_${version}_${arch}.deb}"
# apt-get treats bare relative paths as package names; normalize to absolute.
if [[ "$main_deb" != /* ]]; then
  main_deb="$repo_root/${main_deb#./}"
fi
if [[ "$helper_deb" != /* ]]; then
  helper_deb="$repo_root/${helper_deb#./}"
fi
[[ -f "$main_deb" ]] || fail "missing main package: $main_deb (run scripts/build-deb.sh)"
[[ -f "$helper_deb" ]] || fail "missing helper package: $helper_deb (run scripts/build-deb.sh)"

declare -a SUDO=()
if [[ "$(id -u)" -ne 0 ]]; then
  command -v sudo >/dev/null 2>&1 || fail "root or sudo is required"
  if ! sudo -n true 2>/dev/null; then
    fail "root or passwordless sudo is required"
  fi
  SUDO=(sudo -n)
fi
export DEBIAN_FRONTEND=noninteractive

if dpkg-query -W -f '${Package} ${Status}\n' process-manager process-manager-helper 2>/dev/null | grep -Eq 'install ok installed|deinstall ok config-files|purge ok not-installed'; then
  fail "process-manager/process-manager-helper are already installed or have residual dpkg state; remove them first"
fi
if [[ -e /etc/sudoers.d/process-manager ]]; then
  fail "/etc/sudoers.d/process-manager already exists; remove it first"
fi

purge_all() {
  "${SUDO[@]}" apt-get purge -y process-manager-helper >/dev/null 2>&1 || true
  "${SUDO[@]}" rm -f /etc/sudoers.d/process-manager
  "${SUDO[@]}" apt-get purge -y process-manager >/dev/null 2>&1 || true
}
tmp_control=""
cleanup() {
  local status=$?
  set +e
  if [[ -n "$tmp_control" ]]; then
    rm -rf -- "$tmp_control"
  fi
  purge_all
  exit "$status"
}
trap cleanup EXIT

have_file() {
  local path="$1"
  [[ -e "$path" || -e "$path.gz" ]] || fail "missing installed file: $path"
}

check_no_setuid() {
  local deb="$1"
  if dpkg-deb -c "$deb" | awk '{print $1}' | grep -Eq '^[-dl].*[sStT]'; then
    fail "package contains a setuid/setgid/sticky file: $deb"
  fi
  if dpkg-deb -c "$deb" | grep -Eq '\.(service|timer|socket)( |$)'; then
    fail "package unexpectedly contains a service/timer/socket: $deb"
  fi
}

# --- Inspect both packages before installing anything. ---
main_package="$(dpkg-deb -f "$main_deb" Package)"
main_arch="$(dpkg-deb -f "$main_deb" Architecture)"
[[ "$main_package" == "process-manager" ]] || fail "main package name is '$main_package'"
[[ "$main_arch" == "$arch" ]] || fail "main package Architecture is '$main_arch', want '$arch'"
main_recommends="$(dpkg-deb -f "$main_deb" Recommends || true)"
[[ "$main_recommends" == *"process-manager-helper"* ]] || fail "main package does not Recommend process-manager-helper"

helper_package="$(dpkg-deb -f "$helper_deb" Package)"
helper_arch="$(dpkg-deb -f "$helper_deb" Architecture)"
[[ "$helper_package" == "process-manager-helper" ]] || fail "helper package name is '$helper_package'"
[[ "$helper_arch" == "$arch" ]] || fail "helper package Architecture is '$helper_arch', want '$arch'"
helper_depends="$(dpkg-deb -f "$helper_deb" Depends || true)"
helper_recommends="$(dpkg-deb -f "$helper_deb" Recommends || true)"
helper_suggests="$(dpkg-deb -f "$helper_deb" Suggests || true)"
[[ "$helper_depends" == *"sudo"* ]] || fail "helper package does not Depend on sudo"
[[ "$helper_recommends" == *"bpftrace (>= 0.23.2~)"* ]] || fail "helper Recommends lacks bpftrace (>= 0.23.2~)"
[[ "$helper_recommends" == *"process-manager"* ]] || fail "helper Recommends lacks process-manager"
[[ "$helper_suggests" == *"docker.io"* && "$helper_suggests" == *"systemd"* ]] || fail "helper Suggests lacks docker.io/systemd"
all_deps="$main_recommends $helper_depends $helper_recommends $helper_suggests"
for forbidden in bpfcc-tools nethogs tcpdump iproute2 procps; do
  if grep -Eq "(^|[ ,])${forbidden}([ ,(]|$)" <<<"$all_deps"; then
    fail "forbidden dependency present: $forbidden"
  fi
done
check_no_setuid "$main_deb"
check_no_setuid "$helper_deb"

tmp_control="$(mktemp -d)"
dpkg-deb -e "$main_deb" "$tmp_control/main"
dpkg-deb -e "$helper_deb" "$tmp_control/helper"
for script in preinst postinst prerm postrm config; do
  [[ ! -e "$tmp_control/main/$script" ]] || fail "main package contains maintainer script $script"
  [[ ! -e "$tmp_control/helper/$script" ]] || fail "helper package contains maintainer script $script"
done
if [[ -e "$tmp_control/main/conffiles" && -s "$tmp_control/main/conffiles" ]]; then
  fail "main package unexpectedly has conffiles"
fi
[[ -f "$tmp_control/helper/conffiles" ]] || fail "helper package has no conffiles control member"
grep -Fxq '/etc/sudoers.d/process-manager' "$tmp_control/helper/conffiles" ||
  fail "helper conffiles does not list /etc/sudoers.d/process-manager"

# --- Install only the main package first. ---
"${SUDO[@]}" apt-get install -y --no-install-recommends "$main_deb"
[[ "$(dpkg-query -W -f '${Status}' process-manager)" == "install ok installed" ]] ||
  fail "main package not installed cleanly"
helper_status="$(dpkg-query -W -f '${Status}' process-manager-helper 2>/dev/null || true)"
[[ "$helper_status" != "install ok installed" ]] || fail "helper package was installed despite --no-install-recommends"
for path in \
  /usr/bin/process-manager \
  /usr/share/man/man1/process-manager.1 \
  /usr/share/doc/process-manager/README.md \
  /usr/share/doc/process-manager/LICENSE \
  /usr/share/doc/process-manager/THIRD_PARTY_NOTICES.md \
  /usr/share/doc/process-manager/copyright; do
  have_file "$path"
done
[[ ! -e /usr/libexec/process-manager/helper ]] || fail "helper present before helper package install"
[[ ! -e /etc/sudoers.d/process-manager ]] || fail "sudoers conffile present before helper package install"

version_out="$(/usr/bin/process-manager --version)"
[[ "$version_out" == *"process-manager"* && "$version_out" == *"$version"* ]] ||
  fail "process-manager --version output unexpected: $version_out"
help_out="$(/usr/bin/process-manager --help)"
[[ "$help_out" == *"--version"* && "$help_out" == *"--help"* ]] || fail "process-manager --help output unexpected"
set +e
/usr/bin/process-manager </dev/null >/dev/null 2>"$tmp_control/nontty.err"
nontty_rc=$?
set -e
[[ "$nontty_rc" -eq 2 ]] || fail "non-TTY process-manager exit $nontty_rc, want 2"
grep -qi 'terminal' "$tmp_control/nontty.err" || fail "non-TTY error did not mention terminal"

python3 - /usr/bin/process-manager <<'PY'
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

binary = sys.argv[1]
master, slave = pty.openpty()
fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 30, 100, 0, 0))
env = os.environ.copy()
env.update({"TERM": "xterm-256color", "NO_COLOR": "1", "TCELL_NEGOTIATE": "disable"})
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
    sys.stderr.write("deb-smoke: TUI did not render header/list before timeout\n")
    sys.exit(1)
if proc.returncode != 0:
    sys.stderr.write(f"deb-smoke: TUI exited with status {proc.returncode}\n")
    sys.exit(1)
PY

# --- Install the helper package. ---
"${SUDO[@]}" apt-get install -y --no-install-recommends "$helper_deb"
for pkg in process-manager process-manager-helper; do
  [[ "$(dpkg-query -W -f '${Status}' "$pkg")" == "install ok installed" ]] || fail "$pkg not installed"
done
for path in \
  /usr/libexec/process-manager/helper \
  /etc/sudoers.d/process-manager \
  /usr/share/man/man8/process-manager-helper.8 \
  /usr/share/doc/process-manager-helper/README.md \
  /usr/share/doc/process-manager-helper/THIRD_PARTY_NOTICES.md \
  /usr/share/doc/process-manager-helper/copyright; do
  have_file "$path"
done
helper_meta="$(stat -c '%a %U:%G' /usr/libexec/process-manager/helper)"
[[ "$helper_meta" == "755 root:root" ]] || fail "helper mode/owner is '$helper_meta', want '755 root:root'"
sudoers_meta="$(stat -c '%a %U:%G' /etc/sudoers.d/process-manager)"
[[ "$sudoers_meta" == "440 root:root" ]] || fail "sudoers mode/owner is '$sudoers_meta', want '440 root:root'"
if [[ -x /usr/sbin/visudo ]]; then
  "${SUDO[@]}" /usr/sbin/visudo -cf /etc/sudoers.d/process-manager >/dev/null
else
  "${SUDO[@]}" visudo -cf /etc/sudoers.d/process-manager >/dev/null
fi
"${SUDO[@]}" cat /etc/sudoers.d/process-manager >"$tmp_control/installed.sudoers"
cmp -s "$tmp_control/installed.sudoers" debian/process-manager-helper.sudoers ||
  fail "installed sudoers conffile contents differ from debian/process-manager-helper.sudoers"

helper_version="$(/usr/libexec/process-manager/helper --version)"
[[ "$helper_version" == *"process-manager-helper"* && "$helper_version" == *"$version"* ]] ||
  fail "helper --version output unexpected: $helper_version"
set +e
if [[ "$(id -u)" -eq 0 ]]; then
  if command -v runuser >/dev/null 2>&1; then
    runuser -u nobody -- /usr/libexec/process-manager/helper </dev/null >/dev/null 2>"$tmp_control/helper.err"
  elif command -v setpriv >/dev/null 2>&1; then
    setpriv --reuid=nobody --regid=nogroup --clear-groups -- /usr/libexec/process-manager/helper </dev/null >/dev/null 2>"$tmp_control/helper.err"
  else
    fail "cannot run helper as an unprivileged user for smoke check"
  fi
else
  /usr/libexec/process-manager/helper </dev/null >/dev/null 2>"$tmp_control/helper.err"
fi
helper_rc=$?
set -e
[[ "$helper_rc" -ne 0 ]] || fail "non-root helper serving mode unexpectedly succeeded"
grep -Fq "requires root" "$tmp_control/helper.err" || fail "non-root helper error did not mention root requirement"
if pgrep -f '^/usr/libexec/process-manager/helper' >/dev/null 2>&1; then
  fail "residual helper process remains after smoke check"
fi

# The autopkgtest smoke script must also pass while both packages are installed.
bash "$repo_root/debian/tests/smoke"

# --- Remove the main package; helper remains installed and functional. ---
"${SUDO[@]}" apt-get remove -y process-manager
if dpkg-query -W -f '${Status}' process-manager 2>/dev/null | grep -Fq 'install ok installed'; then
  fail "main package still installed after apt-get remove"
fi
[[ ! -e /usr/bin/process-manager ]] || fail "main binary remains after remove"
[[ ! -e /usr/share/man/man1/process-manager.1 && ! -e /usr/share/man/man1/process-manager.1.gz ]] ||
  fail "main man page remains after remove"
[[ ! -e /usr/share/doc/process-manager ]] || fail "main doc directory remains after remove"
[[ -x /usr/libexec/process-manager/helper ]] || fail "removing main package changed helper binary"
[[ -f /etc/sudoers.d/process-manager ]] || fail "removing main package removed helper conffile"
[[ "$(/usr/libexec/process-manager/helper --version)" == *"process-manager-helper"* ]] ||
  fail "helper --version failed after removing main package"

# --- Remove helper: binary gone, conffile remains inert. ---
"${SUDO[@]}" apt-get remove -y process-manager-helper
[[ "$(dpkg-query -W -f '${Status}' process-manager-helper)" == "deinstall ok config-files" ]] ||
  fail "helper package status after remove is not deinstall ok config-files"
[[ ! -e /usr/libexec/process-manager/helper ]] || fail "helper binary remains after remove"
[[ ! -e /usr/share/man/man8/process-manager-helper.8 && ! -e /usr/share/man/man8/process-manager-helper.8.gz ]] ||
  fail "helper man page remains after remove"
[[ -f /etc/sudoers.d/process-manager ]] || fail "helper conffile was removed by apt-get remove"
[[ "$(stat -c '%a %U:%G' /etc/sudoers.d/process-manager)" == "440 root:root" ]] ||
  fail "helper conffile mode/owner changed after remove"
"${SUDO[@]}" cat /etc/sudoers.d/process-manager >"$tmp_control/removed.sudoers"
cmp -s "$tmp_control/removed.sudoers" debian/process-manager-helper.sudoers ||
  fail "helper conffile contents changed after remove"
if [[ -x /usr/sbin/visudo ]]; then
  "${SUDO[@]}" /usr/sbin/visudo -cf /etc/sudoers.d/process-manager >/dev/null
else
  "${SUDO[@]}" visudo -cf /etc/sudoers.d/process-manager >/dev/null
fi
if pgrep -f '^/usr/libexec/process-manager/helper' >/dev/null 2>&1; then
  fail "residual helper process remains after helper remove"
fi

# --- Reinstall then purge helper: binary and conffile both gone. ---
"${SUDO[@]}" apt-get install -y --no-install-recommends "$helper_deb"
[[ "$(dpkg-query -W -f '${Status}' process-manager-helper)" == "install ok installed" ]] ||
  fail "helper package not reinstalled cleanly"
[[ -x /usr/libexec/process-manager/helper ]] || fail "helper binary missing after reinstall"
[[ -f /etc/sudoers.d/process-manager ]] || fail "helper conffile missing after reinstall"
"${SUDO[@]}" apt-get purge -y process-manager-helper
if dpkg-query -W -f '${Status}' process-manager-helper 2>/dev/null | grep -Fq 'install ok installed'; then
  fail "helper package still installed after purge"
fi
[[ ! -e /usr/libexec/process-manager/helper ]] || fail "helper binary remains after purge"
[[ ! -e /etc/sudoers.d/process-manager ]] || fail "helper conffile remains after purge"
[[ -d /etc/sudoers.d ]] || fail "/etc/sudoers.d disappeared during purge"
if pgrep -f '^/usr/libexec/process-manager/helper' >/dev/null 2>&1; then
  fail "residual helper process remains after helper purge"
fi

rm -rf "$tmp_control"
tmp_control=""
purge_all
trap - EXIT

if dpkg-query -W -f '${Package} ${Status}\n' process-manager process-manager-helper 2>/dev/null | grep -Eq 'install ok installed|deinstall ok config-files|purge ok not-installed'; then
  fail "package state remains after cleanup"
fi
[[ ! -e /usr/bin/process-manager && ! -e /usr/libexec/process-manager/helper && ! -e /etc/sudoers.d/process-manager ]] ||
  fail "installed files remain after cleanup"
echo "deb-smoke: PASS (install main, PTY smoke, helper conffile, remove/purge lifecycle)"
