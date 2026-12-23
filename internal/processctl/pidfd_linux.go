//go:build linux

package processctl

import (
	"errors"
	"sync"

	"golang.org/x/sys/unix"
)

var (
	// ErrProcessExited reports that the pinned process no longer exists.
	ErrProcessExited = errors.New("processctl: process exited")
	// ErrPermission reports that signaling the pinned process was denied.
	ErrPermission = errors.New("processctl: permission denied")

	errPidFDClosed = errors.New("processctl: pidfd closed")
)

// PidFD is a pinned process descriptor. It identifies the exact process
// instance opened by pidfd_open so signaling cannot hit a PID reuse successor.
type PidFD struct {
	mu         sync.Mutex
	fd         int
	closed     bool
	sendSignal func(fd int, sig unix.Signal) error
}

func pidfdSendSignal(fd int, sig unix.Signal) error {
	return unix.PidfdSendSignal(fd, sig, nil, 0)
}

// Open pins pid with pidfd_open. Non-positive PIDs are rejected before the
// syscall.
func Open(pid int) (*PidFD, error) {
	if pid <= 0 {
		return nil, errors.New("processctl: invalid pid")
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, err
	}
	return &PidFD{fd: fd, sendSignal: pidfdSendSignal}, nil
}

// FD returns the pinned descriptor, or -1 when the descriptor is closed.
func (p *PidFD) FD() int {
	if p == nil {
		return -1
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return -1
	}
	return p.fd
}

// Exited reports whether the pinned process has exited or the descriptor is
// closed.
func (p *PidFD) Exited() bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.fd < 0 {
		return true
	}
	fds := []unix.PollFd{{Fd: int32(p.fd), Events: unix.POLLIN}}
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

// SendSignal sends sig through pidfd_send_signal on the pinned descriptor.
// ESRCH maps to ErrProcessExited and EPERM/EACCES map to ErrPermission.
func (p *PidFD) SendSignal(sig unix.Signal) error {
	if p == nil {
		return errPidFDClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.fd < 0 {
		return errPidFDClosed
	}
	send := p.sendSignal
	if send == nil {
		send = pidfdSendSignal
	}
	err := send(p.fd, sig)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.ESRCH):
		return ErrProcessExited
	case errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
		return ErrPermission
	default:
		return err
	}
}

// Close releases the pinned descriptor. Close is idempotent.
func (p *PidFD) Close() error {
	if p == nil {
		return nil
	}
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
