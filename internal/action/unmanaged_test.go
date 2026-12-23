package action_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

const (
	unmanagedHelperEnv     = "PM_TEST_UNMANAGED_HELPER"
	unmanagedHelperMode    = "record"
	unmanagedRecordEnv     = "PM_TEST_UNMANAGED_RECORD"
	unmanagedInheritedEnv  = "PM_TEST_UNMANAGED_INHERITED"
	unmanagedInheritedWant = "inherited-value"
)

type unmanagedHelperRecord struct {
	PID          int      `json:"pid"`
	PPID         int      `json:"ppid"`
	SID          int      `json:"sid"`
	PGID         int      `json:"pgid"`
	Args         []string `json:"args"`
	Dir          string   `json:"dir"`
	StdinNull    bool     `json:"stdin_null"`
	StdoutNull   bool     `json:"stdout_null"`
	StderrNull   bool     `json:"stderr_null"`
	InheritedEnv string   `json:"inherited_env"`
}

func TestMain(m *testing.M) {
	if os.Getenv(unmanagedHelperEnv) == unmanagedHelperMode {
		runUnmanagedHelper()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runUnmanagedHelper() {
	dir, _ := os.Getwd()
	record := unmanagedHelperRecord{
		PID:          os.Getpid(),
		PPID:         os.Getppid(),
		Args:         append([]string(nil), os.Args...),
		Dir:          dir,
		InheritedEnv: os.Getenv(unmanagedInheritedEnv),
	}
	if sid, err := unix.Getsid(0); err == nil {
		record.SID = sid
	}
	if pgid, err := unix.Getpgid(0); err == nil {
		record.PGID = pgid
	}
	if nullInfo, err := os.Stat(os.DevNull); err == nil {
		record.StdinNull = fdMatches(0, nullInfo)
		record.StdoutNull = fdMatches(1, nullInfo)
		record.StderrNull = fdMatches(2, nullInfo)
	}
	path := os.Getenv(unmanagedRecordEnv)
	if path != "" {
		data, err := json.Marshal(record)
		if err == nil {
			tmp := path + ".tmp"
			if os.WriteFile(tmp, data, 0o600) == nil {
				_ = os.Rename(tmp, path)
			}
		}
	}
	time.Sleep(30 * time.Second)
}

func fdMatches(fd int, want os.FileInfo) bool {
	info, err := os.Stat(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		return false
	}
	return os.SameFile(info, want)
}

func testUnmanagedTargetFixture(t *testing.T) model.UnmanagedTarget {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "replacement")
	if err := os.WriteFile(exe, []byte("test executable placeholder"), 0o755); err != nil {
		t.Fatalf("write executable fixture: %v", err)
	}
	return model.UnmanagedTarget{
		Original:   testProcess(testPID, testStartTick),
		UID:        testUID,
		Executable: exe,
		Args:       []string{"--flag", "value with space"},
		Dir:        dir,
	}
}

func testUnmanagedRequest(target model.UnmanagedTarget) model.ActionRequest {
	return model.ActionRequest{
		Kind:      model.ActionRestartUnmanaged,
		Elevation: model.ActionElevationLocal,
		Unmanaged: &target,
	}
}

type fakeUnmanagedLauncher struct {
	calls   int
	targets []model.UnmanagedTarget
	launch  action.UnmanagedLaunch
	onCall  func()
}

func (f *fakeUnmanagedLauncher) Launch(ctx context.Context, target model.UnmanagedTarget) action.UnmanagedLaunch {
	f.calls++
	f.targets = append(f.targets, target)
	if f.onCall != nil {
		f.onCall()
	}
	return f.launch
}

func TestUnmanagedRejectsRelativeOrNonExecutablePath(t *testing.T) {
	t.Run("validation cases", func(t *testing.T) {
		valid := testUnmanagedTargetFixture(t)
		if err := action.ValidateUnmanagedTarget(valid); err != nil {
			t.Fatalf("ValidateUnmanagedTarget(valid) error = %v, want nil", err)
		}

		dir := t.TempDir()
		plainFile := filepath.Join(dir, "plain")
		if err := os.WriteFile(plainFile, []byte("not executable"), 0o644); err != nil {
			t.Fatalf("write plain file: %v", err)
		}
		execFile := filepath.Join(dir, "exec")
		if err := os.WriteFile(execFile, []byte("executable"), 0o755); err != nil {
			t.Fatalf("write exec file: %v", err)
		}
		subDir := filepath.Join(dir, "subdir")
		if err := os.Mkdir(subDir, 0o755); err != nil {
			t.Fatalf("mkdir subdir: %v", err)
		}
		symlink := filepath.Join(dir, "link")
		if err := os.Symlink(execFile, symlink); err != nil {
			t.Fatalf("symlink fixture: %v", err)
		}

		cases := []struct {
			name   string
			mutate func(*model.UnmanagedTarget)
		}{
			{name: "relative executable", mutate: func(tgt *model.UnmanagedTarget) { tgt.Executable = "relative/program" }},
			{name: "relative working directory", mutate: func(tgt *model.UnmanagedTarget) { tgt.Dir = "relative/dir" }},
			{name: "missing executable", mutate: func(tgt *model.UnmanagedTarget) {
				tgt.Executable = filepath.Join(dir, "missing")
			}},
			{name: "executable is directory", mutate: func(tgt *model.UnmanagedTarget) { tgt.Executable = subDir }},
			{name: "executable is not executable", mutate: func(tgt *model.UnmanagedTarget) { tgt.Executable = plainFile }},
			{name: "executable has control byte", mutate: func(tgt *model.UnmanagedTarget) { tgt.Executable = "/bin/true\x00x" }},
			{name: "directory has control byte", mutate: func(tgt *model.UnmanagedTarget) { tgt.Dir = "/tmp/bad\x1bdir" }},
			{name: "missing working directory", mutate: func(tgt *model.UnmanagedTarget) {
				tgt.Dir = filepath.Join(dir, "missing-dir")
			}},
			{name: "working directory is file", mutate: func(tgt *model.UnmanagedTarget) { tgt.Dir = plainFile }},
			{name: "too many arguments", mutate: func(tgt *model.UnmanagedTarget) {
				tgt.Args = make([]string, 65)
				for i := range tgt.Args {
					tgt.Args[i] = "a"
				}
			}},
			{name: "argument too long", mutate: func(tgt *model.UnmanagedTarget) {
				tgt.Args = []string{strings.Repeat("a", 4097)}
			}},
			{name: "arguments too large", mutate: func(tgt *model.UnmanagedTarget) {
				tgt.Args = make([]string, 9)
				for i := range tgt.Args {
					tgt.Args[i] = strings.Repeat("a", 4096)
				}
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				target := valid
				tc.mutate(&target)
				if err := action.ValidateUnmanagedTarget(target); err == nil {
					t.Fatalf("ValidateUnmanagedTarget(%q) error = nil, want error", tc.name)
				}
			})
		}

		symlinkTarget := valid
		symlinkTarget.Executable = symlink
		if err := action.ValidateUnmanagedTarget(symlinkTarget); err != nil {
			t.Fatalf("ValidateUnmanagedTarget(symlink to executable) error = %v, want nil", err)
		}
	})

	t.Run("service rejects before side effects", func(t *testing.T) {
		for _, tc := range []string{"relative executable", "non-executable", "missing directory"} {
			t.Run(tc, func(t *testing.T) {
				root := writeProcRoot(t, testBootID, testPID, testStartTick)
				fd := &fakePIDFD{fd: 60}
				launcher := &fakeUnmanagedLauncher{
					launch: action.UnmanagedLaunch{Started: true, PID: 5151, State: model.Measured},
				}
				opts := baseOptions(root, fd)
				opts.Unmanaged = launcher
				svc := action.NewService(opts)
				target := testUnmanagedTargetFixture(t)
				switch tc {
				case "relative executable":
					target.Executable = "relative/replacement"
				case "non-executable":
					if err := os.Chmod(target.Executable, 0o644); err != nil {
						t.Fatalf("chmod: %v", err)
					}
				case "missing directory":
					target.Dir = filepath.Join(t.TempDir(), "missing")
				}
				result, err := svc.Execute(context.Background(), testUnmanagedRequest(target))
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}
				if err := result.Validate(); err != nil {
					t.Fatalf("result invalid: %v", err)
				}
				if len(fd.sent) != 0 {
					t.Fatalf("sent signals = %v, want none", fd.sent)
				}
				if launcher.calls != 0 {
					t.Fatalf("launcher calls = %d, want 0", launcher.calls)
				}
				if result.State != model.Denied {
					t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
				}
				if result.Accepted || result.Sent || result.Started || result.Replacement != nil {
					t.Fatalf("unexpected success fields: %+v", result)
				}
			})
		}
	})
}

func TestUnmanagedRejectsHelperElevationAndUIDMismatch(t *testing.T) {
	t.Run("helper elevation", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 61}
		launcher := &fakeUnmanagedLauncher{}
		opened := false
		opts := baseOptions(root, fd)
		opts.OpenPIDFD = func(int) (action.PIDFD, error) {
			opened = true
			return fd, nil
		}
		opts.Unmanaged = launcher
		svc := action.NewService(opts)
		req := testUnmanagedRequest(testUnmanagedTargetFixture(t))
		req.Elevation = model.ActionElevationHelper

		result, err := svc.Execute(context.Background(), req)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Denied || result.Reason != "helper elevation required" {
			t.Fatalf("result = %v (%s), want Denied helper elevation required", result.State, result.Reason)
		}
		if opened {
			t.Fatal("OpenPIDFD invoked for helper elevation")
		}
		if len(fd.sent) != 0 || launcher.calls != 0 {
			t.Fatalf("signal/launcher called: sent=%v launcher=%d", fd.sent, launcher.calls)
		}
		if result.Accepted || result.Sent || result.Started || result.Replacement != nil {
			t.Fatalf("unexpected success fields: %+v", result)
		}
	})

	t.Run("target uid mismatch", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 62}
		launcher := &fakeUnmanagedLauncher{}
		opened := false
		opts := baseOptions(root, fd)
		opts.OpenPIDFD = func(int) (action.PIDFD, error) {
			opened = true
			return fd, nil
		}
		opts.Unmanaged = launcher
		svc := action.NewService(opts)
		target := testUnmanagedTargetFixture(t)
		target.UID = testUID + 1

		result, err := svc.Execute(context.Background(), testUnmanagedRequest(target))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Denied || result.Reason != "uid mismatch" {
			t.Fatalf("result = %v (%s), want Denied uid mismatch", result.State, result.Reason)
		}
		if opened || len(fd.sent) != 0 || launcher.calls != 0 {
			t.Fatalf("side effects: opened=%v sent=%v launcher=%d", opened, fd.sent, launcher.calls)
		}
	})

	t.Run("effective uid mismatch", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 63}
		launcher := &fakeUnmanagedLauncher{}
		opts := baseOptions(root, fd)
		opts.ReadUID = func(procfs.Root, int) (uint32, model.DataState, string) {
			return testUID + 1, model.Measured, ""
		}
		opts.Unmanaged = launcher
		svc := action.NewService(opts)

		result, err := svc.Execute(context.Background(), testUnmanagedRequest(testUnmanagedTargetFixture(t)))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Denied || result.Reason != "uid mismatch" {
			t.Fatalf("result = %v (%s), want Denied uid mismatch", result.State, result.Reason)
		}
		if len(fd.sent) != 0 || launcher.calls != 0 || !fd.closed {
			t.Fatalf("side effects: sent=%v launcher=%d closed=%v", fd.sent, launcher.calls, fd.closed)
		}
	})

	t.Run("effective uid denied", func(t *testing.T) {
		root := writeProcRoot(t, testBootID, testPID, testStartTick)
		fd := &fakePIDFD{fd: 64}
		launcher := &fakeUnmanagedLauncher{}
		opts := baseOptions(root, fd)
		opts.ReadUID = func(procfs.Root, int) (uint32, model.DataState, string) {
			return 0, model.Denied, "permission denied"
		}
		opts.Unmanaged = launcher
		svc := action.NewService(opts)

		result, err := svc.Execute(context.Background(), testUnmanagedRequest(testUnmanagedTargetFixture(t)))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Denied {
			t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
		}
		if len(fd.sent) != 0 || launcher.calls != 0 {
			t.Fatalf("side effects: sent=%v launcher=%d", fd.sent, launcher.calls)
		}
	})
}

func TestUnmanagedSendsTERMThenLaunchesDirectly(t *testing.T) {
	const (
		replacementPID  = 5151
		replacementTick = uint64(12000)
	)
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	writeReplacementStat(t, root, replacementPID, replacementTick)
	target := testUnmanagedTargetFixture(t)
	fd := &fakePIDFD{fd: 65}
	launcher := &fakeUnmanagedLauncher{
		launch: action.UnmanagedLaunch{Started: true, PID: replacementPID, State: model.Measured},
	}
	observeCalls := 0
	opts := baseOptions(root, fd)
	opts.ObserveTimeout = 100 * time.Millisecond
	opts.PollInterval = time.Millisecond
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		observeCalls++
		return measuredAbsent(fixedNow)
	}
	opts.Unmanaged = launcher
	fd.sendFunc = func(sig unix.Signal) error {
		if launcher.calls != 0 {
			t.Errorf("launcher called before signal send")
		}
		return nil
	}
	launcher.onCall = func() {
		if len(fd.sent) != 1 || fd.sent[0] != unix.SIGTERM {
			t.Errorf("launcher called with sent signals %v, want [SIGTERM]", fd.sent)
		}
		if observeCalls == 0 {
			t.Errorf("launcher called before original absence observation")
		}
	}
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testUnmanagedRequest(target))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if !fd.closed {
		t.Fatal("original pidfd not closed")
	}
	if len(fd.sent) != 1 || fd.sent[0] != unix.SIGTERM {
		t.Fatalf("sent signals = %v, want exactly [SIGTERM]", fd.sent)
	}
	if launcher.calls != 1 {
		t.Fatalf("launcher calls = %d, want 1", launcher.calls)
	}
	if !reflect.DeepEqual(launcher.targets[0], target) {
		t.Fatalf("launcher target = %+v, want %+v", launcher.targets[0], target)
	}
	if result.Kind != model.ActionRestartUnmanaged {
		t.Fatalf("Kind = %q, want %q", result.Kind, model.ActionRestartUnmanaged)
	}
	if result.State != model.Measured || result.Reason != "" {
		t.Fatalf("State = %v (%q), want Measured", result.State, result.Reason)
	}
	if !result.Accepted || !result.Sent || !result.Started {
		t.Fatalf("Accepted=%v Sent=%v Started=%v, want all true", result.Accepted, result.Sent, result.Started)
	}
	if result.Replacement == nil {
		t.Fatal("Replacement = nil, want replacement process identity")
	}
	wantReplacement := testProcess(replacementPID, replacementTick)
	if !result.Replacement.Equal(wantReplacement) {
		t.Fatalf("Replacement = %+v, want %+v", *result.Replacement, wantReplacement)
	}
	if result.Presence.State != model.Measured || result.Presence.Present != nil {
		t.Fatalf("Presence = %+v, want measured absence", result.Presence)
	}
	if result.ObservedAt.IsZero() {
		t.Fatal("ObservedAt is zero")
	}
}

func TestUnmanagedDoesNotLaunchWhileOriginalPresent(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 66}
	launcher := &fakeUnmanagedLauncher{
		launch: action.UnmanagedLaunch{Started: true, PID: 5151, State: model.Measured},
	}
	opts := baseOptions(root, fd)
	opts.ObserveTimeout = 15 * time.Millisecond
	opts.PollInterval = time.Millisecond
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		return measuredOriginal(fixedNow)
	}
	opts.Unmanaged = launcher
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testUnmanagedRequest(testUnmanagedTargetFixture(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if launcher.calls != 0 {
		t.Fatalf("launcher calls = %d, want 0 while original present", launcher.calls)
	}
	if len(fd.sent) != 1 || fd.sent[0] != unix.SIGTERM {
		t.Fatalf("sent signals = %v, want [SIGTERM]", fd.sent)
	}
	if !result.Accepted || !result.Sent || result.Started || result.Replacement != nil {
		t.Fatalf("unexpected result fields: %+v", result)
	}
	if result.Reason != "original still running; replacement not started" {
		t.Fatalf("Reason = %q, want %q", result.Reason, "original still running; replacement not started")
	}
	if result.State != model.Measured {
		t.Fatalf("State = %v (%s), want Measured", result.State, result.Reason)
	}
	if result.Presence.State != model.Measured || result.Presence.Present == nil {
		t.Fatalf("Presence = %+v, want measured original", result.Presence)
	}
	original := testProcess(testPID, testStartTick)
	if !result.Presence.Present.Equal(original) {
		t.Fatalf("Presence.Present = %+v, want %+v", *result.Presence.Present, original)
	}
}

func TestUnmanagedDoesNotLaunchWhenObservationIncomplete(t *testing.T) {
	cases := []struct {
		name       string
		pres       model.ProcessPresence
		wantSt     model.DataState
		wantReason string
	}{
		{
			name:       "permission denied",
			pres:       model.ProcessPresence{State: model.Denied, Reason: "permission denied", ObservedAt: fixedNow},
			wantSt:     model.Denied,
			wantReason: "permission denied; replacement not started",
		},
		{
			name:       "parse failure",
			pres:       model.ProcessPresence{State: model.Incomplete, Reason: "invalid stat", ObservedAt: fixedNow},
			wantSt:     model.Incomplete,
			wantReason: "invalid stat; replacement not started",
		},
		{
			name:       "unknown state without reason",
			pres:       model.ProcessPresence{State: model.Incomplete, ObservedAt: fixedNow},
			wantSt:     model.Incomplete,
			wantReason: "original state unknown; replacement not started",
		},
		{
			name: "invalid observation shape",
			pres: model.ProcessPresence{
				State:      model.Incomplete,
				Reason:     "bad",
				ObservedAt: fixedNow,
				Present:    func() *model.ProcessID { id := testProcess(testPID, testStartTick); return &id }(),
			},
			wantSt:     model.Incomplete,
			wantReason: "invalid observation; replacement not started",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeProcRoot(t, testBootID, testPID, testStartTick)
			fd := &fakePIDFD{fd: 67}
			launcher := &fakeUnmanagedLauncher{
				launch: action.UnmanagedLaunch{Started: true, PID: 5151, State: model.Measured},
			}
			opts := baseOptions(root, fd)
			opts.ObserveTimeout = 15 * time.Millisecond
			opts.PollInterval = time.Millisecond
			opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
				return tc.pres
			}
			opts.Unmanaged = launcher
			svc := action.NewService(opts)

			result, err := svc.Execute(context.Background(), testUnmanagedRequest(testUnmanagedTargetFixture(t)))
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if err := result.Validate(); err != nil {
				t.Fatalf("result invalid: %v", err)
			}
			if launcher.calls != 0 {
				t.Fatalf("launcher calls = %d, want 0", launcher.calls)
			}
			if len(fd.sent) != 1 || fd.sent[0] != unix.SIGTERM {
				t.Fatalf("sent signals = %v, want [SIGTERM]", fd.sent)
			}
			if !result.Accepted || !result.Sent || result.Started || result.Replacement != nil {
				t.Fatalf("unexpected result fields: %+v", result)
			}
			if result.Reason != tc.wantReason {
				t.Fatalf("Reason = %q, want %q", result.Reason, tc.wantReason)
			}
			if strings.Contains(result.Reason, "still running") {
				t.Fatalf("non-measured presence reported as still running: %q", result.Reason)
			}
			if result.State != tc.wantSt {
				t.Fatalf("State = %v (%s), want %v", result.State, result.Reason, tc.wantSt)
			}
			if result.Presence.State != tc.wantSt || result.Presence.Present != nil {
				t.Fatalf("Presence = %+v, want state %v without Present", result.Presence, tc.wantSt)
			}
		})
	}
}

func TestUnmanagedDoesNotEscalateToKILL(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 68}
	launcher := &fakeUnmanagedLauncher{
		launch: action.UnmanagedLaunch{Started: true, PID: 5151, State: model.Measured},
	}
	opts := baseOptions(root, fd)
	opts.ObserveTimeout = 15 * time.Millisecond
	opts.PollInterval = time.Millisecond
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		return measuredOriginal(fixedNow)
	}
	opts.Unmanaged = launcher
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testUnmanagedRequest(testUnmanagedTargetFixture(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(fd.sent) != 1 || fd.sent[0] != unix.SIGTERM {
		t.Fatalf("sent signals = %v, want exactly one SIGTERM and never KILL", fd.sent)
	}
	for _, sig := range fd.sent {
		if sig == unix.SIGKILL {
			t.Fatal("unmanaged restart escalated to SIGKILL")
		}
	}
	if launcher.calls != 0 {
		t.Fatalf("launcher calls = %d, want 0", launcher.calls)
	}
	if result.Started || result.Replacement != nil {
		t.Fatalf("unexpected success: Started=%v Replacement=%v", result.Started, result.Replacement)
	}
}

func TestUnmanagedCancelBeforeSignalHasNoSideEffect(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 69}
	launcher := &fakeUnmanagedLauncher{
		launch: action.UnmanagedLaunch{Started: true, PID: 5151, State: model.Measured},
	}
	opened := false
	opts := baseOptions(root, fd)
	opts.OpenPIDFD = func(int) (action.PIDFD, error) {
		opened = true
		return fd, nil
	}
	opts.Unmanaged = launcher
	svc := action.NewService(opts)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := svc.Execute(ctx, testUnmanagedRequest(testUnmanagedTargetFixture(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if opened {
		t.Fatal("OpenPIDFD invoked for cancelled request")
	}
	if len(fd.sent) != 0 || launcher.calls != 0 {
		t.Fatalf("side effects: sent=%v launcher=%d", fd.sent, launcher.calls)
	}
	if result.State != model.Incomplete || result.Reason != "cancelled" {
		t.Fatalf("result = %v (%s), want Incomplete cancelled", result.State, result.Reason)
	}
	if result.Accepted || result.Sent || result.Started || result.Replacement != nil {
		t.Fatalf("unexpected side-effect fields: %+v", result)
	}
}

func TestUnmanagedCancelAfterSignalDoesNotLaunch(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 70}
	launcher := &fakeUnmanagedLauncher{
		launch: action.UnmanagedLaunch{Started: true, PID: 5151, State: model.Measured},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := baseOptions(root, fd)
	opts.ObserveTimeout = time.Second
	opts.PollInterval = time.Millisecond
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		cancel()
		return measuredAbsent(fixedNow)
	}
	opts.Unmanaged = launcher
	svc := action.NewService(opts)

	result, err := svc.Execute(ctx, testUnmanagedRequest(testUnmanagedTargetFixture(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if len(fd.sent) != 1 || fd.sent[0] != unix.SIGTERM {
		t.Fatalf("sent signals = %v, want [SIGTERM]", fd.sent)
	}
	if launcher.calls != 0 {
		t.Fatalf("launcher calls = %d, want 0 after cancellation", launcher.calls)
	}
	if !result.Accepted || !result.Sent {
		t.Fatalf("Accepted=%v Sent=%v, want true/true after signal was sent", result.Accepted, result.Sent)
	}
	if result.Started || result.Replacement != nil {
		t.Fatalf("Started=%v Replacement=%v, want false/nil", result.Started, result.Replacement)
	}
	if result.State != model.Incomplete || result.Reason != "cancelled" {
		t.Fatalf("result = %v (%s), want Incomplete cancelled", result.State, result.Reason)
	}
	if result.Presence.State != model.Incomplete || result.Presence.Present != nil {
		t.Fatalf("Presence = %+v, want Incomplete without Present", result.Presence)
	}
}

func TestUnmanagedReplacementIdentityUnavailable(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 71}
	launcher := &fakeUnmanagedLauncher{
		launch: action.UnmanagedLaunch{Started: true, PID: 5151, State: model.Measured},
	}
	opts := baseOptions(root, fd)
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		return measuredAbsent(fixedNow)
	}
	opts.Unmanaged = launcher
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testUnmanagedRequest(testUnmanagedTargetFixture(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if !result.Accepted || !result.Sent || !result.Started {
		t.Fatalf("Accepted=%v Sent=%v Started=%v, want true/true/true", result.Accepted, result.Sent, result.Started)
	}
	if result.State != model.Incomplete || result.Reason != "replacement identity unavailable" {
		t.Fatalf("result = %v (%s), want Incomplete replacement identity unavailable", result.State, result.Reason)
	}
	if result.Replacement != nil {
		t.Fatalf("Replacement = %+v, want nil when identity unavailable", *result.Replacement)
	}
}

func TestUnmanagedLauncherNotStartedIsReported(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 72}
	launcher := &fakeUnmanagedLauncher{
		launch: action.UnmanagedLaunch{Started: false, State: model.Denied, Reason: "permission denied"},
	}
	opts := baseOptions(root, fd)
	opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
		return measuredAbsent(fixedNow)
	}
	opts.Unmanaged = launcher
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testUnmanagedRequest(testUnmanagedTargetFixture(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if !result.Accepted || !result.Sent || result.Started || result.Replacement != nil {
		t.Fatalf("unexpected result fields: %+v", result)
	}
	if result.State != model.Denied || result.Reason != "permission denied" {
		t.Fatalf("result = %v (%s), want Denied permission denied", result.State, result.Reason)
	}
}

func TestUnmanagedRejectsPIDReuseBeforeSignal(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick+1)
	fd := &fakePIDFD{fd: 73}
	launcher := &fakeUnmanagedLauncher{
		launch: action.UnmanagedLaunch{Started: true, PID: 5151, State: model.Measured},
	}
	opts := baseOptions(root, fd)
	opts.Unmanaged = launcher
	svc := action.NewService(opts)

	result, err := svc.Execute(context.Background(), testUnmanagedRequest(testUnmanagedTargetFixture(t)))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if len(fd.sent) != 0 || launcher.calls != 0 {
		t.Fatalf("side effects: sent=%v launcher=%d", fd.sent, launcher.calls)
	}
	if result.State != model.Exited || result.Reason != "process identity mismatch" {
		t.Fatalf("result = %v (%s), want Exited process identity mismatch", result.State, result.Reason)
	}
	if result.Accepted || result.Sent || result.Started || result.Replacement != nil {
		t.Fatalf("unexpected success fields: %+v", result)
	}
}

func waitForUnmanagedHelperRecord(t *testing.T, path string) unmanagedHelperRecord {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			var record unmanagedHelperRecord
			if err := json.Unmarshal(data, &record); err == nil {
				return record
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for unmanaged helper record")
	return unmanagedHelperRecord{}
}

func cleanupUnmanagedChild(t *testing.T, pid int) {
	t.Helper()
	if pid <= 0 {
		return
	}
	_ = unix.Kill(pid, unix.SIGKILL)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		err := unix.Kill(pid, 0)
		if errors.Is(err, unix.ESRCH) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func setupUnmanagedHelperEnv(t *testing.T, dir string) string {
	t.Helper()
	recordPath := filepath.Join(dir, "record.json")
	t.Setenv(unmanagedHelperEnv, unmanagedHelperMode)
	t.Setenv(unmanagedRecordEnv, recordPath)
	t.Setenv(unmanagedInheritedEnv, unmanagedInheritedWant)
	return recordPath
}

func TestOSUnmanagedLauncherDoesNotUseShell(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	if !filepath.IsAbs(exe) {
		t.Fatalf("test executable path %q is not absolute", exe)
	}
	dir := t.TempDir()
	recordPath := setupUnmanagedHelperEnv(t, dir)
	marker := filepath.Join(dir, "shell-executed")
	args := []string{
		"literal arg with spaces",
		"$(touch " + marker + ")",
		"`touch " + marker + "`",
		"*", "?", "|", "&&", ";", ">", "<", "$HOME",
	}
	target := model.UnmanagedTarget{
		Original:   testProcess(testPID, testStartTick),
		UID:        testUID,
		Executable: exe,
		Args:       args,
		Dir:        dir,
	}

	launch := (action.OSUnmanagedLauncher{}).Launch(context.Background(), target)
	if !launch.Started {
		t.Fatalf("Launch = %+v, want Started", launch)
	}
	if launch.PID <= 0 {
		t.Fatalf("Launch PID = %d, want > 0", launch.PID)
	}
	t.Cleanup(func() { cleanupUnmanagedChild(t, launch.PID) })

	record := waitForUnmanagedHelperRecord(t, recordPath)
	wantArgs := append([]string{exe}, args...)
	if !reflect.DeepEqual(record.Args, wantArgs) {
		t.Fatalf("child args = %#v, want literal %#v", record.Args, wantArgs)
	}
	if record.Dir != target.Dir {
		t.Fatalf("child dir = %q, want %q", record.Dir, target.Dir)
	}
	if record.InheritedEnv != unmanagedInheritedWant {
		t.Fatalf("child inherited env = %q, want %q", record.InheritedEnv, unmanagedInheritedWant)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shell marker exists or stat failed: %v", err)
	}
}

func TestOSUnmanagedLauncherSetsidAndNullStdio(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	dir := t.TempDir()
	recordPath := setupUnmanagedHelperEnv(t, dir)
	target := model.UnmanagedTarget{
		Original:   testProcess(testPID, testStartTick),
		UID:        testUID,
		Executable: exe,
		Args:       []string{"session-check"},
		Dir:        dir,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	launch := (action.OSUnmanagedLauncher{}).Launch(ctx, target)
	if !launch.Started {
		t.Fatalf("Launch = %+v, want Started", launch)
	}
	if launch.PID <= 0 {
		t.Fatalf("Launch PID = %d, want > 0", launch.PID)
	}
	t.Cleanup(func() { cleanupUnmanagedChild(t, launch.PID) })

	record := waitForUnmanagedHelperRecord(t, recordPath)
	if record.SID != record.PID {
		t.Fatalf("child SID = %d, want PID %d (Setsid)", record.SID, record.PID)
	}
	if record.PGID != record.PID {
		t.Fatalf("child PGID = %d, want PID %d", record.PGID, record.PID)
	}
	if !record.StdinNull || !record.StdoutNull || !record.StderrNull {
		t.Fatalf("child stdio null = stdin:%v stdout:%v stderr:%v, want all true",
			record.StdinNull, record.StdoutNull, record.StderrNull)
	}

	cancel()
	time.Sleep(50 * time.Millisecond)
	if err := unix.Kill(launch.PID, 0); err != nil {
		t.Fatalf("child exited after launch context cancellation: %v", err)
	}
}
