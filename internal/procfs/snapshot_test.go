package procfs_test

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func TestFirstCPUSampleIsWaiting(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	snap := reader.Snapshot(t.Context())
	proc := findProc(t, snap, 100)
	if proc.CPU.State != model.Waiting {
		t.Fatalf("first CPU sample state = %v (%s), want Waiting", proc.CPU.State, proc.CPU.Reason)
	}
	if proc.CPU.Window != 0 {
		t.Errorf("first CPU sample window = %v, want 0", proc.CPU.Window)
	}
	if proc.CPU.Value != 0 {
		t.Errorf("first CPU sample value = %v, want 0", proc.CPU.Value)
	}
	if proc.CPU.Reason == "" {
		t.Error("first CPU sample has no explanation")
	}
}

func TestCPUTicksUseKernelClockTickAndMonotonicWindow(t *testing.T) {
	root := mutableFixture(t)
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: root, Clock: clock})

	first := reader.Snapshot(t.Context())
	firstProc := findProc(t, first, 100)
	if firstProc.CPU.State != model.Waiting {
		t.Fatalf("initial CPU state = %v, want Waiting", firstProc.CPU.State)
	}
	if firstProc.ID.StartTicks != 5000 {
		t.Fatalf("initial StartTicks = %d, want 5000", firstProc.ID.StartTicks)
	}

	// 500 ticks at 250 Hz = 2 CPU-seconds across a 1-second monotonic
	// window gives 200%. A wall-clock jump backwards must not affect it.
	writeProcStat(t, root, 100, "worker", "S", 4194304, 525, 5, 5000)
	clock.addMonotonicOnly(time.Second)
	clock.setNow(clock.Now().Add(-10 * time.Minute))

	second := reader.Snapshot(t.Context())
	secondProc := findProc(t, second, 100)
	if secondProc.CPU.State != model.Measured {
		t.Fatalf("second CPU state = %v (%s), want Measured", secondProc.CPU.State, secondProc.CPU.Reason)
	}
	if secondProc.CPU.Window != time.Second {
		t.Errorf("CPU window = %v, want 1s", secondProc.CPU.Window)
	}
	if math.Abs(secondProc.CPU.Value-200.0) > 0.001 {
		t.Errorf("CPU = %.6f%%, want 200%% (250 Hz, monotonic window, not normalized by CPU count)", secondProc.CPU.Value)
	}
}

func TestStartAndUptimeFromBootTime(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	snap := reader.Snapshot(t.Context())
	proc := findProc(t, snap, 100)

	wantStart := time.Unix(1700000020, 0)
	if !proc.StartTime.Equal(wantStart) {
		t.Errorf("StartTime = %v, want %v", proc.StartTime, wantStart)
	}
	wantUptime := 980*time.Second + 500*time.Millisecond
	if diff := proc.Uptime - wantUptime; diff < -time.Millisecond || diff > time.Millisecond {
		t.Errorf("Uptime = %v, want %v", proc.Uptime, wantUptime)
	}
	if snap.BootID != "boot-fixture-1" {
		t.Errorf("BootID = %q, want boot-fixture-1", snap.BootID)
	}
	if proc.ID.BootID != "boot-fixture-1" {
		t.Errorf("ProcessID.BootID = %q", proc.ID.BootID)
	}
}

func TestEffectiveUIDAndNumericFallbackWhenUserLookupFails(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{
		Root:  "testdata/proc",
		Clock: clock,
		Hooks: procfs.Hooks{
			LookupUser: func(uid uint32) (string, error) {
				return "", errors.New("user not found")
			},
		},
	})
	snap := reader.Snapshot(t.Context())
	proc := findProc(t, snap, 100)
	if proc.UID != 1000 {
		t.Errorf("UID = %d, want 1000", proc.UID)
	}
	if proc.User != "1000" {
		t.Errorf("User = %q, want numeric fallback %q", proc.User, "1000")
	}
	if proc.UIDInfo.State != model.Measured || proc.UIDInfo.Value != 1000 {
		t.Errorf("UIDInfo = %+v", proc.UIDInfo)
	}
	if proc.UserInfo.State != model.Measured || proc.UserInfo.Value != "1000" {
		t.Errorf("UserInfo = %+v", proc.UserInfo)
	}
	if !strings.Contains(strings.ToLower(proc.UserInfo.Reason), "numeric") {
		t.Errorf("UserInfo reason = %q, want numeric fallback note", proc.UserInfo.Reason)
	}

	reader2 := procfs.New(procfs.Options{
		Root:  "testdata/proc",
		Clock: clock,
		Hooks: procfs.Hooks{
			LookupUser: func(uid uint32) (string, error) {
				if uid != 1000 {
					return "", errors.New("unexpected uid")
				}
				return "alice", nil
			},
		},
	})
	snap2 := reader2.Snapshot(t.Context())
	proc2 := findProc(t, snap2, 100)
	if proc2.UID != 1000 || proc2.User != "alice" {
		t.Errorf("resolved user = %d/%q, want 1000/alice", proc2.UID, proc2.User)
	}
	if proc2.UserInfo.State != model.Measured || proc2.UserInfo.Value != "alice" {
		t.Errorf("UserInfo = %+v, want alice", proc2.UserInfo)
	}
}

func TestNSpidInnerPIDForNestedPIDNamespace(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	snap := reader.Snapshot(t.Context())

	nested := findProc(t, snap, 500)
	if !reflect.DeepEqual(nested.NSpid, []int{500, 42, 1}) {
		t.Errorf("NSpid = %v, want [500 42 1]", nested.NSpid)
	}
	if nested.ContainerPID != 1 {
		t.Errorf("ContainerPID = %d, want innermost 1", nested.ContainerPID)
	}
	normal := findProc(t, snap, 100)
	if normal.ContainerPID != 0 {
		t.Errorf("normal process ContainerPID = %d, want 0 when same as host PID", normal.ContainerPID)
	}
}

func TestSnapshotMarksMissingFieldsIncomplete(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	snap := reader.Snapshot(t.Context())
	if snap.State != model.Incomplete {
		t.Fatalf("snapshot state = %v (%s), want Incomplete", snap.State, snap.Reason)
	}
	if snap.Reason == "" {
		t.Error("incomplete snapshot has no reason")
	}

	proc := findProc(t, snap, 600)
	if proc.RowState != model.Incomplete {
		t.Errorf("missing-fields row state = %v, want Incomplete", proc.RowState)
	}
	if proc.Reason == "" {
		t.Error("missing-fields row has no reason")
	}
	if proc.UIDInfo.State != model.Incomplete {
		t.Errorf("UIDInfo state = %v, want Incomplete", proc.UIDInfo.State)
	}
	if proc.UserInfo.State != model.Incomplete {
		t.Errorf("UserInfo state = %v, want Incomplete", proc.UserInfo.State)
	}
	if proc.Args.State != model.Incomplete {
		t.Errorf("Args state = %v, want Incomplete", proc.Args.State)
	}
	if proc.Exe.State != model.Incomplete {
		t.Errorf("Exe state = %v, want Incomplete", proc.Exe.State)
	}
	if proc.Swap.State != model.Incomplete {
		t.Errorf("Swap state = %v, want Incomplete", proc.Swap.State)
	}
	if proc.Threads.State != model.Measured || proc.Threads.Value != 1 {
		t.Errorf("Threads reading = %+v, want Measured 1 from stat", proc.Threads)
	}

	normal := findProc(t, snap, 100)
	if normal.RowState != model.Measured {
		t.Errorf("complete process row state = %v (%s), want Measured", normal.RowState, normal.Reason)
	}
}

func TestSnapshotStatesAndKernelThreads(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	snap := reader.Snapshot(t.Context())
	if len(snap.Processes) != 7 {
		t.Fatalf("process count = %d, want 7", len(snap.Processes))
	}
	wantOrder := []int{100, 200, 300, 400, 401, 500, 600}
	for i, pid := range wantOrder {
		if snap.Processes[i].ID.PID != pid {
			t.Errorf("process[%d] PID = %d, want %d", i, snap.Processes[i].ID.PID, pid)
		}
	}
	cases := []struct {
		pid   int
		state model.ProcessState
		kthr  bool
	}{
		{100, model.ProcessSleeping, false},
		{200, model.ProcessSleeping, false},
		{300, model.ProcessSleeping, true},
		{400, model.ProcessStopped, false},
		{401, model.ProcessZombie, false},
	}
	for _, tc := range cases {
		p := findProc(t, snap, tc.pid)
		if p.State != tc.state {
			t.Errorf("PID %d state = %q, want %q", tc.pid, p.State, tc.state)
		}
		if p.KernelThread != tc.kthr {
			t.Errorf("PID %d KernelThread = %v, want %v", tc.pid, p.KernelThread, tc.kthr)
		}
	}
}

func TestSnapshotKeepsNonUTF8CmdlineAndExecutableMarker(t *testing.T) {
	clock := newFakeClock()
	reader := procfs.New(procfs.Options{Root: "testdata/proc", Clock: clock})
	snap := reader.Snapshot(t.Context())

	p200 := findProc(t, snap, 200)
	if p200.Args.State != model.Measured {
		t.Fatalf("p200 Args state = %v (%s)", p200.Args.State, p200.Args.Reason)
	}
	want := []string{"weird", "arg", string([]byte{0xff, 0xfe})}
	if !reflect.DeepEqual(p200.Args.Value, want) {
		t.Errorf("p200 Args = %#v, want %#v", p200.Args.Value, want)
	}
	if p200.Name != "web) (worker) name" {
		t.Errorf("p200 Name = %q", p200.Name)
	}

	p500 := findProc(t, snap, 500)
	if p500.Exe.State != model.Measured {
		t.Fatalf("p500 Exe state = %v (%s)", p500.Exe.State, p500.Exe.Reason)
	}
	if p500.Exe.Value != "/usr/bin/container (deleted)" {
		t.Errorf("p500 Exe = %q, want deleted marker preserved", p500.Exe.Value)
	}
}

func TestSnapshotDeniedFieldsAreTyped(t *testing.T) {
	clock := newFakeClock()
	denyFile := func(path string) bool {
		clean := filepath.ToSlash(path)
		return strings.HasSuffix(clean, "/100/status") || strings.HasSuffix(clean, "/100/cmdline")
	}
	denyLink := func(path string) bool {
		return strings.HasSuffix(filepath.ToSlash(path), "/100/exe")
	}
	reader := procfs.New(procfs.Options{
		Root:  "testdata/proc",
		Clock: clock,
		Hooks: procfs.Hooks{
			ReadFile: func(path string) ([]byte, error) {
				if denyFile(path) {
					return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
				}
				return os.ReadFile(path)
			},
			Readlink: func(path string) (string, error) {
				if denyLink(path) {
					return "", &os.PathError{Op: "readlink", Path: path, Err: os.ErrPermission}
				}
				return os.Readlink(path)
			},
		},
	})
	snap := reader.Snapshot(t.Context())
	proc := findProc(t, snap, 100)
	if proc.RowState != model.Incomplete {
		t.Errorf("row state = %v, want Incomplete", proc.RowState)
	}
	if proc.UIDInfo.State != model.Denied {
		t.Errorf("UIDInfo state = %v, want Denied", proc.UIDInfo.State)
	}
	if proc.UserInfo.State != model.Denied {
		t.Errorf("UserInfo state = %v, want Denied", proc.UserInfo.State)
	}
	if proc.Args.State != model.Denied {
		t.Errorf("Args state = %v, want Denied", proc.Args.State)
	}
	if proc.Exe.State != model.Denied {
		t.Errorf("Exe state = %v, want Denied", proc.Exe.State)
	}
	if proc.Reason == "" {
		t.Error("denied row has no reason")
	}
	if snap.State != model.Incomplete {
		t.Errorf("snapshot state = %v, want Incomplete", snap.State)
	}
}
