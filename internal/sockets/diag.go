package sockets

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"golang.org/x/sys/unix"
)

var diagSequence atomic.Uint32

const (
	netlinkReceiveBuffer = 1 << 20
	maxDumpBytes         = 64 << 20
	maxReceiveTimeouts   = 3
)

// Dump queries NETLINK_SOCK_DIAG for IPv4/IPv6 TCP and UDP sockets.
func Dump(ctx context.Context) (model.SocketSnapshot, error) {
	now := time.Now()
	snapshot := model.SocketSnapshot{ObservedAt: now}
	if ctx != nil && ctx.Err() != nil {
		snapshot.State = model.Incomplete
		snapshot.Reason = "cancelled"
		return snapshot, ctx.Err()
	}
	inode, err := currentNetNSInode()
	if err != nil {
		snapshot.State = model.Unavailable
		snapshot.Reason = "network namespace unavailable"
		return snapshot, diagErr(ErrUnavailable, snapshot.Reason)
	}
	snapshot.NetNSInode = inode

	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_SOCK_DIAG)
	if err != nil {
		typed := diagErrorFromErr(err)
		snapshot.State = diagState(typed)
		snapshot.Reason = typed.Error()
		return snapshot, typed
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		typed := diagErrorFromErr(err)
		snapshot.State = diagState(typed)
		snapshot.Reason = typed.Error()
		return snapshot, typed
	}
	timeout := unix.NsecToTimeval(int64(250 * time.Millisecond))
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &timeout); err != nil {
		typed := diagErrorFromErr(err)
		snapshot.State = diagState(typed)
		snapshot.Reason = typed.Error()
		return snapshot, typed
	}

	queries := []struct {
		family    model.AddressFamily
		transport model.Transport
	}{
		{model.AddressFamilyIPv4, model.TransportTCP},
		{model.AddressFamilyIPv4, model.TransportUDP},
		{model.AddressFamilyIPv6, model.TransportTCP},
		{model.AddressFamilyIPv6, model.TransportUDP},
	}
	buf := make([]byte, netlinkReceiveBuffer)
	for _, query := range queries {
		if ctx != nil && ctx.Err() != nil {
			snapshot.State = model.Incomplete
			snapshot.Reason = "cancelled"
			return snapshot, ctx.Err()
		}
		seq := diagSequence.Add(1)
		req := buildDiagRequest(seq, query.family, query.transport)
		if err := unix.Sendto(fd, req, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
			typed := diagErrorFromErr(err)
			snapshot.State = diagState(typed)
			snapshot.Reason = typed.Error()
			return snapshot, typed
		}
		parser := &dumpParser{seq: seq, transport: query.transport}
		total := 0
		timeouts := 0
		for !parser.done {
			if ctx != nil && ctx.Err() != nil {
				snapshot.State = model.Incomplete
				snapshot.Reason = "cancelled"
				return snapshot, ctx.Err()
			}
			n, _, err := unix.Recvfrom(fd, buf, 0)
			if err != nil {
				if errors.Is(err, syscall.EINTR) {
					continue
				}
				if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) {
					timeouts++
					if timeouts >= maxReceiveTimeouts {
						typed := diagErr(ErrUnavailable, "sockets: netlink receive timeout")
						snapshot.State = model.Unavailable
						snapshot.Reason = typed.Error()
						return snapshot, typed
					}
					continue
				}
				typed := diagErrorFromErr(err)
				snapshot.State = diagState(typed)
				snapshot.Reason = typed.Error()
				return snapshot, typed
			}
			timeouts = 0
			if n <= 0 {
				continue
			}
			total += n
			if total > maxDumpBytes {
				typed := diagErr(ErrTruncated, "sockets: netlink dump exceeded size limit")
				snapshot.State = model.Incomplete
				snapshot.Reason = typed.Error()
				return snapshot, typed
			}
			if err := parser.feed(buf[:n]); err != nil {
				typed := diagErrorFromErr(err)
				snapshot.State = diagState(typed)
				snapshot.Reason = typed.Error()
				return snapshot, typed
			}
		}
		for _, sock := range parser.sockets {
			sock.ID.NetNSInode = inode
			sock.BytesAcked.ObservedAt = now
			sock.BytesReceived.ObservedAt = now
			snapshot.Sockets = append(snapshot.Sockets, sock)
		}
	}
	sortSockets(snapshot.Sockets)
	snapshot.State = model.Measured
	return snapshot, nil
}

func currentNetNSInode() (uint64, error) {
	info, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		return 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Ino == 0 {
		return 0, errors.New("sockets: netns inode unavailable")
	}
	return stat.Ino, nil
}

func diagErrorFromErr(err error) error {
	if err == nil {
		return nil
	}
	if typed, ok := err.(*DiagError); ok {
		return typed
	}
	var diag *DiagError
	if errors.As(err, &diag) {
		return diag
	}
	switch {
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
		return diagErr(ErrPermission, "sockets: permission denied")
	case errors.Is(err, syscall.EAFNOSUPPORT),
		errors.Is(err, syscall.EPROTONOSUPPORT),
		errors.Is(err, syscall.EOPNOTSUPP),
		errors.Is(err, syscall.ENOSYS):
		return diagErr(ErrUnsupported, "sockets: address family or protocol unsupported")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return diagErr(ErrInterrupted, "sockets: cancelled")
	case errors.Is(err, syscall.ENOBUFS):
		return diagErr(ErrInterrupted, "sockets: netlink buffer overrun")
	default:
		return diagErr(ErrUnavailable, "sockets: netlink unavailable")
	}
}

func diagState(err error) model.DataState {
	switch {
	case errors.Is(err, ErrPermission):
		return model.Denied
	case errors.Is(err, ErrUnsupported), errors.Is(err, ErrUnavailable):
		return model.Unavailable
	case errors.Is(err, ErrTruncated), errors.Is(err, ErrProtocol), errors.Is(err, ErrInterrupted):
		return model.Incomplete
	default:
		return model.Unavailable
	}
}
