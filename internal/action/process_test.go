package action_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/processctl"
	"github.com/mmgghh/process-manager/internal/procfs"
)

const (
	testBootID    = "boot-action-1"
	testPID       = 4242
	testStartTick = uint64(9000)
	testUID       = uint32(1000)
)

var fixedNow = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

func testProcess(pid int, startTicks uint64) model.ProcessID {
	return model.ProcessID{BootID: testBootID, PID: pid, StartTicks: startTicks}
}

func testTarget() model.ProcessTarget {
	return model.ProcessTarget{
		Process: testProcess(testPID, testStartTick),
		UID:     testUID,
		Signal:  model.SignalTERM,
	}
}

func testRequest(target model.ProcessTarget) model.ActionRequest {
	return model.ActionRequest{
		Kind:      model.ActionSignalProcess,
		Elevation: model.ActionElevationLocal,
		Process:   &target,
	}
}

func procStatFixture(pid int, startTicks uint64) string {
	return fmt.Sprintf("%d (worker) S 1 %d %d 0 -1 4194304 100 0 0 0 25 5 0 0 20 0 4 0 %d 1000000 120 18446744073709551615\n",
		pid, pid, pid, startTicks)
}

func writeProcRoot(t *testing.T, bootID string, pid int, startTicks uint64) procfs.Root {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"sys/kernel/random/boot_id": bootID + "\n",
		fmt.Sprintf("%d/stat", pid): procStatFixture(pid, startTicks),
	}
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir fixture: %v", err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	return procfs.Root(root)
}

type fakePIDFD struct {
	fd       int
	exited   bool
	closed   bool
	sent     []unix.Signal
	sendErr  error
	sendFunc func(unix.Signal) error
}

func (f *fakePIDFD) FD() int { return f.fd }

func (f *fakePIDFD) Exited() bool { return f.exited }

func (f *fakePIDFD) SendSignal(sig unix.Signal) error {
	if f.closed {
		return errors.New("fake pidfd closed")
	}
	f.sent = append(f.sent, sig)
	if f.sendFunc != nil {
		return f.sendFunc(sig)
	}
	return f.sendErr
}

func (f *fakePIDFD) Close() error {
	f.closed = true
	f.fd = -1
	return nil
}

func measuredOriginal(now time.Time) model.ProcessPresence {
	id := testProcess(testPID, testStartTick)
	return model.ProcessPresence{
		State:      model.Measured,
		ObservedAt: now,
		Present:    &id,
	}
}

func measuredAbsent(now time.Time) model.ProcessPresence {
	return model.ProcessPresence{State: model.Measured, ObservedAt: now}
}

func baseOptions(root procfs.Root, fd *fakePIDFD) action.Options {
	return action.Options{
		Root:           root,
		Now:            func() time.Time { return fixedNow },
		EUID:           func() uint32 { return testUID },
		ObserveTimeout: 20 * time.Millisecond,
		PollInterval:   time.Millisecond,
		OpenPIDFD: func(pid int) (action.PIDFD, error) {
			if pid != testPID {
				return nil, fmt.Errorf("unexpected pid %d", pid)
			}
			return fd, nil
		},
		Observe: func(context.Context, procfs.Root, int, string) model.ProcessPresence {
			return measuredAbsent(fixedNow)
		},
		ReadUID: func(procfs.Root, int) (uint32, model.DataState, string) {
			return testUID, model.Measured, ""
		},
	}
}

func TestLocalSignalSendsTERMToPinnedProcess(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 17}
	opts := baseOptions(root, fd)
	var observedPID int
	var observedBootID string
	opts.Observe = func(ctx context.Context, r procfs.Root, pid int, bootID string) model.ProcessPresence {
		observedPID = pid
		observedBootID = bootID
		return measuredAbsent(fixedNow)
	}
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testRequest(testTarget()))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if len(fd.sent) != 1 || fd.sent[0] != unix.SIGTERM {
		t.Fatalf("sent signals = %v, want exactly [SIGTERM]", fd.sent)
	}
	if !fd.closed {
		t.Fatal("pidfd was not closed")
	}
	if result.Kind != model.ActionSignalProcess {
		t.Fatalf("Kind = %q, want %q", result.Kind, model.ActionSignalProcess)
	}
	if result.State != model.Measured {
		t.Fatalf("State = %v (%s), want Measured", result.State, result.Reason)
	}
	if !result.Accepted || !result.Sent {
		t.Fatalf("Accepted=%v Sent=%v, want true/true", result.Accepted, result.Sent)
	}
	if result.Presence.State != model.Measured {
		t.Fatalf("Presence.State = %v (%s), want Measured", result.Presence.State, result.Presence.Reason)
	}
	if result.Presence.Present != nil {
		t.Fatalf("Presence.Present = %+v, want nil for confirmed absent", *result.Presence.Present)
	}
	if observedPID != testPID || observedBootID != testBootID {
		t.Fatalf("Observe args = (%d, %q), want (%d, %q)", observedPID, observedBootID, testPID, testBootID)
	}
	if result.ObservedAt.IsZero() {
		t.Fatal("ObservedAt is zero")
	}
}

func TestLocalSignalMapsAllowlistedSignals(t *testing.T) {
	cases := []struct {
		name   string
		signal model.SignalName
		want   unix.Signal
	}{
		{name: "TERM", signal: model.SignalTERM, want: unix.SIGTERM},
		{name: "HUP", signal: model.SignalHUP, want: unix.SIGHUP},
		{name: "INT", signal: model.SignalINT, want: unix.SIGINT},
		{name: "KILL", signal: model.SignalKILL, want: unix.SIGKILL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeProcRoot(t, testBootID, testPID, testStartTick)
			fd := &fakePIDFD{fd: 18}
			svc := action.NewService(baseOptions(root, fd))
			target := testTarget()
			target.Signal = tc.signal
			result, err := svc.Execute(context.Background(), testRequest(target))
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if len(fd.sent) != 1 || fd.sent[0] != tc.want {
				t.Fatalf("sent = %v, want [%v]", fd.sent, tc.want)
			}
			if !result.Accepted || !result.Sent {
				t.Fatalf("Accepted=%v Sent=%v, want true/true", result.Accepted, result.Sent)
			}
		})
	}
}

func TestLocalSignalBootIDReadErrorNotExited(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	if err := os.Remove(filepath.Join(string(root), "sys", "kernel", "random", "boot_id")); err != nil {
		t.Fatalf("remove boot_id fixture: %v", err)
	}
	fd := &fakePIDFD{fd: 21}
	svc := action.NewService(baseOptions(root, fd))
	result, err := svc.Execute(context.Background(), testRequest(testTarget()))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(fd.sent) != 0 {
		t.Fatalf("sent signals = %v, want none", fd.sent)
	}
	if result.State != model.Incomplete || !strings.Contains(result.Reason, "boot id") {
		t.Fatalf("result = %v (%q), want Incomplete boot id reason", result.State, result.Reason)
	}
	if result.State == model.Exited || result.Presence.State == model.Exited {
		t.Fatalf("boot id read error reported as exited: %+v", result)
	}
	if result.Accepted || result.Sent {
		t.Fatalf("Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
}

func TestLocalSignalRevalidatesIdentityAndUIDBeforeSend(t *testing.T) {
	t.Run("identity mismatch", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick+1)
		fd := &fakePIDFD{fd: 19}
		svc := action.NewService(baseOptions(root, fd))
		result, err := svc.Execute(context.Background(), testRequest(testTarget()))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if len(fd.sent) != 0 {
			t.Fatalf("sent signals = %v, want none", fd.sent)
		}
		if result.State != model.Exited {
			t.Fatalf("State = %v (%s), want Exited", result.State, result.Reason)
		}
		if result.Accepted || result.Sent {
			t.Fatalf("Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
		}
		if !fd.closed {
			t.Fatal("pidfd was not closed")
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
	})

	t.Run("uid mismatch", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 20}
		opts := baseOptions(root, fd)
		opts.ReadUID = func(procfs.Root, int) (uint32, model.DataState, string) {
			return testUID + 1, model.Measured, ""
		}
		svc := action.NewService(opts)
		result, err := svc.Execute(context.Background(), testRequest(testTarget()))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if len(fd.sent) != 0 {
			t.Fatalf("sent signals = %v, want none", fd.sent)
		}
		if result.State != model.Denied {
			t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
		}
		if result.Accepted || result.Sent {
			t.Fatalf("Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
	})

	t.Run("uid read denied", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 21}
		opts := baseOptions(root, fd)
		opts.ReadUID = func(procfs.Root, int) (uint32, model.DataState, string) {
			return 0, model.Denied, "permission denied"
		}
		svc := action.NewService(opts)
		result, err := svc.Execute(context.Background(), testRequest(testTarget()))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if len(fd.sent) != 0 {
			t.Fatalf("sent signals = %v, want none", fd.sent)
		}
		if result.State != model.Denied {
			t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
		}
		if result.Accepted || result.Sent {
			t.Fatalf("Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
		}
	})
}

func TestLocalSignalReportsStillPresentAtDeadline(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 22}
	opts := baseOptions(root, fd)
	opts.ObserveTimeout = 25 * time.Millisecond
	opts.PollInterval = 2 * time.Millisecond
	calls := 0
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		calls++
		return measuredOriginal(fixedNow)
	}
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testRequest(testTarget()))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if !result.Accepted || !result.Sent {
		t.Fatalf("Accepted=%v Sent=%v, want true/true", result.Accepted, result.Sent)
	}
	if result.Presence.State != model.Measured {
		t.Fatalf("Presence.State = %v (%s), want Measured", result.Presence.State, result.Presence.Reason)
	}
	if result.Presence.Present == nil {
		t.Fatal("Presence.Present = nil, want original still present")
	}
	original := testProcess(testPID, testStartTick)
	if !result.Presence.Present.Equal(original) {
		t.Fatalf("Presence.Present = %+v, want original %+v", *result.Presence.Present, original)
	}
	if result.State == model.Exited || result.Presence.State == model.Exited {
		t.Fatalf("result claims exited at deadline: State=%v Presence.State=%v", result.State, result.Presence.State)
	}
	if calls < 2 {
		t.Fatalf("Observe calls = %d, want repeated polling", calls)
	}
}

func TestLocalSignalReportsSuccessorAfterExit(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 23}
	opts := baseOptions(root, fd)
	opts.ObserveTimeout = 50 * time.Millisecond
	opts.PollInterval = time.Millisecond
	successor := testProcess(testPID, testStartTick+7)
	calls := 0
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		calls++
		if calls == 1 {
			return measuredOriginal(fixedNow)
		}
		return model.ProcessPresence{
			State:      model.Measured,
			ObservedAt: fixedNow,
			Present:    &successor,
		}
	}
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testRequest(testTarget()))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if !result.Sent || !result.Accepted {
		t.Fatalf("Sent=%v Accepted=%v, want true/true", result.Sent, result.Accepted)
	}
	if result.Presence.State != model.Measured || result.Presence.Present == nil {
		t.Fatalf("Presence = %+v, want measured successor", result.Presence)
	}
	if !result.Presence.Present.Equal(successor) {
		t.Fatalf("Presence.Present = %+v, want successor %+v", *result.Presence.Present, successor)
	}
	original := testProcess(testPID, testStartTick)
	if result.Presence.Present.Equal(original) {
		t.Fatal("original process is still labeled present/running")
	}
	if calls != 2 {
		t.Fatalf("Observe calls = %d, want 2 (stop after successor)", calls)
	}
}

func TestLocalSignalPermissionDeniedHasTypedFailure(t *testing.T) {
	t.Run("send denied", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 24, sendErr: processctl.ErrPermission}
		svc := action.NewService(baseOptions(root, fd))
		result, err := svc.Execute(context.Background(), testRequest(testTarget()))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if result.State != model.Denied {
			t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
		}
		if result.Accepted || result.Sent {
			t.Fatalf("Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
		}
		if len(fd.sent) != 1 {
			t.Fatalf("SendSignal calls = %d, want 1", len(fd.sent))
		}
		if result.Presence.State == model.Measured && result.Presence.Present == nil {
			t.Fatal("failed send produced measured-absent presence")
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
	})

	t.Run("open denied", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		opts := baseOptions(root, &fakePIDFD{fd: 25})
		opts.OpenPIDFD = func(int) (action.PIDFD, error) {
			return nil, processctl.ErrPermission
		}
		svc := action.NewService(opts)
		result, err := svc.Execute(context.Background(), testRequest(testTarget()))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if result.State != model.Denied {
			t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
		}
		if result.Accepted || result.Sent {
			t.Fatalf("Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
	})
}

func TestLocalSignalRejectsHelperElevation(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	opened := false
	opts := baseOptions(root, &fakePIDFD{fd: 26})
	opts.OpenPIDFD = func(int) (action.PIDFD, error) {
		opened = true
		return nil, errors.New("must not open pidfd")
	}
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		t.Fatal("Observe invoked for rejected helper elevation")
		return model.ProcessPresence{}
	}
	svc := action.NewService(opts)
	req := testRequest(testTarget())
	req.Elevation = model.ActionElevationHelper

	result, err := svc.Execute(context.Background(), req)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if opened {
		t.Fatal("OpenPIDFD invoked for helper elevation")
	}
	if result.State != model.Denied {
		t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
	}
	if result.Reason != "helper elevation required" {
		t.Fatalf("Reason = %q, want %q", result.Reason, "helper elevation required")
	}
	if result.Accepted || result.Sent {
		t.Fatalf("Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
}

func TestLocalSignalRejectsUIDMismatch(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 27}
	opened := false
	opts := baseOptions(root, fd)
	opts.OpenPIDFD = func(int) (action.PIDFD, error) {
		opened = true
		return fd, nil
	}
	svc := action.NewService(opts)
	target := testTarget()
	target.UID = testUID + 1

	result, err := svc.Execute(context.Background(), testRequest(target))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if opened {
		t.Fatal("OpenPIDFD invoked for uid mismatch")
	}
	if len(fd.sent) != 0 {
		t.Fatalf("sent signals = %v, want none", fd.sent)
	}
	if result.State != model.Denied {
		t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
	}
	if result.Accepted || result.Sent {
		t.Fatalf("Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
	}
	if result.Presence.State == model.Measured && result.Presence.Present == nil {
		t.Fatal("rejected uid mismatch produced measured-absent presence")
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
}

func TestLocalSignalDeadlineCancelKeepsSentTruth(t *testing.T) {
	t.Run("context deadline during observation", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 28}
		opts := baseOptions(root, fd)
		opts.ObserveTimeout = 2 * time.Second
		opts.PollInterval = time.Millisecond
		opts.Observe = func(ctx context.Context, _ procfs.Root, _ int, _ string) model.ProcessPresence {
			if ctx.Err() != nil {
				return model.ProcessPresence{State: model.Incomplete, Reason: "cancelled", ObservedAt: fixedNow}
			}
			return measuredOriginal(fixedNow)
		}
		svc := action.NewService(opts)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		result, err := svc.Execute(ctx, testRequest(testTarget()))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !result.Sent {
			t.Fatal("Sent = false after successful send, want true")
		}
		if result.Presence.State != model.Incomplete {
			t.Fatalf("Presence.State = %v (%s), want Incomplete", result.Presence.State, result.Presence.Reason)
		}
		if result.Presence.Present != nil {
			t.Fatalf("Presence.Present = %+v, want nil when incomplete", *result.Presence.Present)
		}
		if len(fd.sent) != 1 {
			t.Fatalf("SendSignal calls = %d, want 1 (no retry)", len(fd.sent))
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
	})

	t.Run("cancelled by observation after send", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 29}
		opts := baseOptions(root, fd)
		opts.ObserveTimeout = 2 * time.Second
		opts.PollInterval = time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
			cancel()
			return measuredOriginal(fixedNow)
		}
		svc := action.NewService(opts)

		result, err := svc.Execute(ctx, testRequest(testTarget()))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if !result.Sent {
			t.Fatal("Sent = false after successful send, want true")
		}
		if result.Presence.State != model.Incomplete {
			t.Fatalf("Presence.State = %v (%s), want Incomplete", result.Presence.State, result.Presence.Reason)
		}
		if len(fd.sent) != 1 {
			t.Fatalf("SendSignal calls = %d, want 1", len(fd.sent))
		}
	})
}
