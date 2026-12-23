//go:build linux

package helper

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/procfs"
)

type unixPidFD struct {
	mu     sync.Mutex
	fd     int
	closed bool
}

func (p *unixPidFD) FD() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return -1
	}
	return p.fd
}

func (p *unixPidFD) Exited() bool {
	p.mu.Lock()
	fd := p.fd
	closed := p.closed
	p.mu.Unlock()
	if closed || fd < 0 {
		return true
	}
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 0)
	if err != nil {
		if errors.Is(err, unix.EINTR) {
			return false
		}
		return true
	}
	if n <= 0 {
		return false
	}
	return fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0
}

func (p *unixPidFD) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	if p.fd < 0 {
		return nil
	}
	err := unix.Close(p.fd)
	p.fd = -1
	return err
}

func openPidFD(pid int) (PidFD, error) {
	if pid <= 0 {
		return nil, errors.New("helper: invalid pid")
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, err
	}
	return &unixPidFD{fd: fd}, nil
}

func openHostNetNS() (int, uint64, error) {
	return openNetNSPath("/proc/self/ns/net")
}

func openPIDNetNS(pid int) (int, uint64, error) {
	if pid <= 0 {
		return -1, 0, errors.New("helper: invalid pid")
	}
	return openNetNSPath(fmt.Sprintf("/proc/%d/ns/net", pid))
}

func openNetNSPath(path string) (int, uint64, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, 0, err
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return -1, 0, err
	}
	if st.Ino == 0 {
		_ = unix.Close(fd)
		return -1, 0, errors.New("helper: network namespace inode unavailable")
	}
	return fd, st.Ino, nil
}

func defaultResolveCgroupID(root procfs.Root, pid int) (uint64, error) {
	if pid <= 0 {
		return 0, errors.New("helper: invalid pid")
	}
	data, err := os.ReadFile(root.Path(strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return 0, err
	}
	path := ""
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) == 3 && parts[0] == "0" && parts[1] == "" {
			path = parts[2]
			break
		}
	}
	if path == "" || !strings.HasPrefix(path, "/") || strings.Contains(path, "..") {
		return 0, errors.New("helper: cgroup v2 path unavailable")
	}
	info, err := os.Stat("/sys/fs/cgroup" + path)
	if err != nil {
		return 0, err
	}
	st, ok := info.Sys().(*unix.Stat_t)
	if !ok || st.Ino == 0 {
		return 0, errors.New("helper: cgroup inode unavailable")
	}
	return st.Ino, nil
}

func closeFD(fd int) error {
	return unix.Close(fd)
}
