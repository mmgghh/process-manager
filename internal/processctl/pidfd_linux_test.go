package processctl

import (
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestOpenRejectsInvalidPID(t *testing.T) {
	for _, pid := range []int{0, -1, -12345} {
		pfd, err := Open(pid)
		if err == nil {
			t.Errorf("Open(%d) error = nil, want invalid pid error", pid)
		}
		if pfd != nil {
			t.Errorf("Open(%d) = %+v, want nil", pid, pfd)
		}
	}
}

func TestSendSignalUsesPinnedInstance(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			<-waitCh
		}
	}()

	pfd, err := Open(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("Open(%d): %v", cmd.Process.Pid, err)
	}
	defer pfd.Close()

	if pfd.FD() < 0 {
		t.Fatalf("FD() = %d, want open descriptor", pfd.FD())
	}
	if pfd.Exited() {
		t.Fatal("new pidfd reports Exited for live sleep child")
	}
	realSend := pfd.sendSignal
	if realSend == nil {
		t.Fatal("Open did not configure sendSignal seam")
	}
	fdBefore := pfd.FD()
	var gotFD int
	var gotSig unix.Signal
	calls := 0
	pfd.sendSignal = func(fd int, sig unix.Signal) error {
		calls++
		gotFD = fd
		gotSig = sig
		return realSend(fd, sig)
	}

	if err := pfd.SendSignal(unix.SIGTERM); err != nil {
		t.Fatalf("SendSignal(SIGTERM): %v", err)
	}
	if calls != 1 {
		t.Fatalf("sendSignal calls = %d, want 1", calls)
	}
	if gotFD != fdBefore {
		t.Fatalf("sendSignal fd = %d, want pinned fd %d", gotFD, fdBefore)
	}
	if gotSig != unix.SIGTERM {
		t.Fatalf("sendSignal sig = %v, want SIGTERM", gotSig)
	}

	select {
	case waitErr := <-waitCh:
		waited = true
		if waitErr != nil {
			var exitErr *exec.ExitError
			if !errors.As(waitErr, &exitErr) {
				t.Fatalf("wait sleep: %v", waitErr)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("sleep child did not exit after SIGTERM")
	}

	deadline := time.Now().Add(time.Second)
	for !pfd.Exited() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !pfd.Exited() {
		t.Fatal("pidfd did not report process exit after SIGTERM")
	}
}

func TestClosedPidFDDoesNotSend(t *testing.T) {
	pfd, err := Open(os.Getpid())
	if err != nil {
		t.Fatalf("Open(self): %v", err)
	}
	sent := false
	pfd.sendSignal = func(fd int, sig unix.Signal) error {
		sent = true
		return nil
	}
	if err := pfd.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := pfd.SendSignal(unix.SIGTERM); err == nil {
		t.Fatal("SendSignal on closed pidfd returned nil error")
	}
	if sent {
		t.Fatal("SendSignal invoked send seam after Close")
	}
	if pfd.FD() != -1 {
		t.Fatalf("FD() after Close = %d, want -1", pfd.FD())
	}
	if !pfd.Exited() {
		t.Fatal("Exited() after Close = false, want true")
	}
	if err := pfd.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestSendSignalMapsErrors(t *testing.T) {
	pfd, err := Open(os.Getpid())
	if err != nil {
		t.Fatalf("Open(self): %v", err)
	}
	defer pfd.Close()

	cases := []struct {
		name     string
		err      error
		want     error
		wantNone bool
	}{
		{name: "ESRCH", err: unix.ESRCH, want: ErrProcessExited},
		{name: "EPERM", err: unix.EPERM, want: ErrPermission},
		{name: "EACCES", err: unix.EACCES, want: ErrPermission},
		{name: "other", err: unix.EINVAL, wantNone: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pfd.sendSignal = func(fd int, sig unix.Signal) error {
				return tc.err
			}
			err := pfd.SendSignal(unix.SIGTERM)
			if tc.wantNone {
				if err == nil {
					t.Fatal("SendSignal error = nil, want error")
				}
				if errors.Is(err, ErrPermission) || errors.Is(err, ErrProcessExited) {
					t.Fatalf("SendSignal error = %v, unexpectedly mapped", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("SendSignal error = %v, want %v", err, tc.want)
			}
		})
	}
}
