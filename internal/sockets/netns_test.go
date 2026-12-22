package sockets

import (
	"errors"
	"testing"
)

type fakeNetNSOps struct {
	lockCalls   int
	unlockCalls int
	openCalls   int
	closeCalls  int
	goexitCalls int
	setnsCalls  []int
	openFD      int
	setnsErrors []error
}

func (f *fakeNetNSOps) ops() netNSOps {
	return netNSOps{
		lockThread:   func() { f.lockCalls++ },
		unlockThread: func() { f.unlockCalls++ },
		openSelf: func() (int, error) {
			f.openCalls++
			return f.openFD, nil
		},
		setns: func(fd, nstype int) error {
			f.setnsCalls = append(f.setnsCalls, fd)
			if len(f.setnsErrors) > 0 {
				err := f.setnsErrors[0]
				f.setnsErrors = f.setnsErrors[1:]
				return err
			}
			return nil
		},
		closeFD: func(fd int) error {
			f.closeCalls++
			return nil
		},
		goexit: func() { f.goexitCalls++ },
	}
}

func TestNetNSRestoresThreadAndKillsOnFailure(t *testing.T) {
	t.Run("success restores original namespace", func(t *testing.T) {
		f := &fakeNetNSOps{openFD: 42}
		fnErr := errors.New("dump failed")
		err := withNetNS(f.ops(), 7, func() error { return fnErr })
		if !errors.Is(err, fnErr) {
			t.Fatalf("error = %v, want wrapped fn error", err)
		}
		if f.lockCalls != 1 || f.unlockCalls != 1 {
			t.Errorf("lock/unlock = %d/%d, want 1/1", f.lockCalls, f.unlockCalls)
		}
		if f.openCalls != 1 || f.closeCalls != 1 {
			t.Errorf("open/close = %d/%d, want 1/1", f.openCalls, f.closeCalls)
		}
		if len(f.setnsCalls) != 2 || f.setnsCalls[0] != 7 || f.setnsCalls[1] != 42 {
			t.Errorf("setns calls = %v, want [target 7, saved 42]", f.setnsCalls)
		}
		if f.goexitCalls != 0 {
			t.Error("Goexit called on successful restore")
		}
	})

	t.Run("target setns failure restores thread", func(t *testing.T) {
		f := &fakeNetNSOps{openFD: 42, setnsErrors: []error{errors.New("EPERM")}}
		err := withNetNS(f.ops(), 7, func() error {
			t.Error("callback ran despite target setns failure")
			return nil
		})
		if err == nil {
			t.Fatal("target setns failure returned nil")
		}
		if f.unlockCalls != 1 || f.closeCalls != 1 || f.goexitCalls != 0 {
			t.Errorf("cleanup unlock=%d close=%d goexit=%d", f.unlockCalls, f.closeCalls, f.goexitCalls)
		}
	})

	t.Run("restore failure keeps thread locked and calls Goexit", func(t *testing.T) {
		f := &fakeNetNSOps{
			openFD:      42,
			setnsErrors: []error{nil, errors.New("restore EPERM")},
		}
		fnCalled := false
		err := withNetNS(f.ops(), 7, func() error {
			fnCalled = true
			return nil
		})
		if !fnCalled {
			t.Fatal("callback did not run")
		}
		if err == nil {
			t.Fatal("restore failure returned nil")
		}
		if f.goexitCalls != 1 {
			t.Errorf("Goexit calls = %d, want 1 to kill tainted thread", f.goexitCalls)
		}
		if f.unlockCalls != 0 {
			t.Errorf("UnlockOSThread called %d times after restore failure; thread must stay locked", f.unlockCalls)
		}
		if f.lockCalls != 1 || f.closeCalls != 1 {
			t.Errorf("lock/close = %d/%d, want 1/1", f.lockCalls, f.closeCalls)
		}
		if len(f.setnsCalls) != 2 || f.setnsCalls[1] != 42 {
			t.Errorf("restore attempted with %v, want saved fd 42", f.setnsCalls)
		}
	})
}
