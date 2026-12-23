package docker

import (
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/mmgghh/process-manager/internal/model"
)

// enrichContainerFromProc reconciles fields that the Engine API does not
// return on current Debian Docker versions: the container PID from NSpid, the
// cgroup v2 directory inode, and the network namespace inode. It is best
// effort and read-only: missing or unreadable procfs entries leave the field
// at zero (the UI labels it unavailable) rather than inventing a value.
func (c *Client) enrichContainerFromProc(container *model.Container) {
	enrichContainerFromProc(container, c.opts.ProcRoot, c.opts.CgroupRoot)
}

// enrichContainerFromProc is the shared pure procfs/cgroup enrichment used by
// the GET-only client and the isolated action restarter. Missing or unreadable
// entries remain zero rather than inventing identity.
func enrichContainerFromProc(container *model.Container, procRoot, cgroupRoot string) {
	if container == nil || container.HostPID <= 0 {
		return
	}
	if procRoot == "" {
		procRoot = "/proc"
	}
	if cgroupRoot == "" {
		cgroupRoot = "/sys/fs/cgroup"
	}
	pidDir := filepath.Join(procRoot, strconv.Itoa(container.HostPID))

	if data, err := os.ReadFile(filepath.Join(pidDir, "status")); err == nil {
		if inner, ok := parseNSpidStatus(data); ok && inner != container.HostPID {
			container.ContainerPID = inner
		}
	}
	if container.CgroupID == 0 {
		if data, err := os.ReadFile(filepath.Join(pidDir, "cgroup")); err == nil {
			if cgPath, ok := parseCgroupV2Path(data); ok {
				if info, err := os.Stat(filepath.Join(cgroupRoot, strings.TrimPrefix(cgPath, "/"))); err == nil {
					if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Ino != 0 {
						container.CgroupID = st.Ino
					}
				}
			}
		}
	}
	if container.NetNSInode == 0 {
		if info, err := os.Stat(filepath.Join(pidDir, "ns", "net")); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Ino != 0 {
				container.NetNSInode = st.Ino
			}
		}
	}
}

// parseNSpidStatus returns the innermost PID from a procfs status NSpid line.
func parseNSpidStatus(data []byte) (int, bool) {
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "NSpid:") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "NSpid:"))
		if len(fields) == 0 {
			return 0, false
		}
		inner, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil || inner <= 0 {
			return 0, false
		}
		return inner, true
	}
	return 0, false
}

// parseCgroupV2Path extracts the unified cgroup v2 path from procfs cgroup.
func parseCgroupV2Path(data []byte) (string, bool) {
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) != 3 || parts[0] != "0" || parts[1] != "" {
			continue
		}
		raw := parts[2]
		if !strings.HasPrefix(raw, "/") || strings.ContainsAny(raw, "\x00\r\n") {
			return "", false
		}
		for _, seg := range strings.Split(raw, "/") {
			if seg == ".." {
				return "", false
			}
		}
		clean := path.Clean(raw)
		if clean == "/" || !strings.HasPrefix(clean, "/") {
			// "/" would identify the root cgroup, not a container scope.
			return "", false
		}
		return clean, true
	}
	return "", false
}
