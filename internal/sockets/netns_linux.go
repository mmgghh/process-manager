package sockets

import (
	"errors"
	"runtime"

	"golang.org/x/sys/unix"
)

var errNetNSRestore = errors.New("sockets: failed to restore network namespace")

type netNSOps struct {
	lockThread   func()
	unlockThread func()
	openSelf     func() (int, error)
	setns        func(fd, nstype int) error
	closeFD      func(fd int) error
	goexit       func()
}

func realNetNSOps() netNSOps {
	return netNSOps{
		lockThread:   runtime.LockOSThread,
		unlockThread: runtime.UnlockOSThread,
		openSelf: func() (int, error) {
			return unix.Open("/proc/self/ns/net", unix.O_RDONLY|unix.O_CLOEXEC, 0)
		},
		setns:   unix.Setns,
		closeFD: unix.Close,
		goexit:  runtime.Goexit,
	}
}

// WithNetNS runs fn on a locked OS thread inside the network namespace fd.
// It always restores the original namespace; if restore fails the tainted
// locked thread is terminated via runtime.Goexit instead of returning to the
// Go runtime thread pool.
func WithNetNS(fd int, fn func() error) error {
	return withNetNS(realNetNSOps(), fd, fn)
}

func withNetNS(ops netNSOps, fd int, fn func() error) (retErr error) {
	if fd < 0 {
		return errors.New("sockets: invalid network namespace fd")
	}
	if fn == nil {
		fn = func() error { return nil }
	}
	ops.lockThread()
	originalFD, err := ops.openSelf()
	if err != nil {
		ops.unlockThread()
		return err
	}
	if err := ops.setns(fd, unix.CLONE_NEWNET); err != nil {
		_ = ops.closeFD(originalFD)
		ops.unlockThread()
		return err
	}
	defer func() {
		restoreErr := ops.setns(originalFD, unix.CLONE_NEWNET)
		_ = ops.closeFD(originalFD)
		if restoreErr != nil {
			retErr = errors.Join(retErr, errNetNSRestore)
			// Keep the thread locked and terminate it rather than letting a
			// thread with the wrong namespace return to the runtime pool.
			ops.goexit()
			return
		}
		ops.unlockThread()
	}()
	retErr = fn()
	return retErr
}
