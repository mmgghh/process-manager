package action_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/systemd"
)

const testUnitName = "demo.service"

func testUnitTarget(manager model.UnitManager) model.UnitTarget {
	return model.UnitTarget{
		Manager:     manager,
		Unit:        testUnitName,
		MainProcess: testProcess(testPID, testStartTick),
	}
}

func testUnitRequest(target model.UnitTarget) model.ActionRequest {
	return model.ActionRequest{
		Kind:      model.ActionRestartUnit,
		Elevation: model.ActionElevationLocal,
		Unit:      &target,
	}
}

type fakeUnitRestarter struct {
	calls  int
	target model.UnitTarget
	obs    systemd.RestartObservation
}

func (f *fakeUnitRestarter) RestartService(ctx context.Context, target model.UnitTarget) systemd.RestartObservation {
	f.calls++
	f.target = target
	return f.obs
}

func writeReplacementStat(t *testing.T, root procfs.Root, pid int, startTicks uint64) {
	t.Helper()
	path := filepath.Join(string(root), strconv.Itoa(pid), "stat")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir replacement fixture: %v", err)
	}
	if err := os.WriteFile(path, []byte(procStatFixture(pid, startTicks)), 0o644); err != nil {
		t.Fatalf("write replacement fixture: %v", err)
	}
}

func TestLocalUnitRestartRequiresUserManager(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 41}
	restarter := &fakeUnitRestarter{
		obs: systemd.RestartObservation{
			State:      model.Measured,
			Accepted:   true,
			ObservedAt: fixedNow,
			MainPID:    5151,
		},
	}
	opts := baseOptions(root, fd)
	opts.UnitRestarter = restarter
	opened := false
	opts.OpenPIDFD = func(int) (action.PIDFD, error) {
		opened = true
		return fd, nil
	}
	svc := action.NewService(opts)

	target := testUnitTarget(model.UnitManagerSystem)
	result, err := svc.Execute(context.Background(), testUnitRequest(target))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if result.Kind != model.ActionRestartUnit {
		t.Fatalf("Kind = %q, want %q", result.Kind, model.ActionRestartUnit)
	}
	if result.State != model.Denied {
		t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
	}
	if result.Accepted {
		t.Fatal("Accepted = true for system manager target locally")
	}
	if restarter.calls != 0 {
		t.Fatalf("RestartService calls = %d, want 0", restarter.calls)
	}
	if opened {
		t.Fatal("OpenPIDFD invoked for rejected system manager target")
	}
	if result.Presence.State == model.Measured && result.Presence.Present == nil {
		t.Fatal("rejected system manager target produced measured-absent presence")
	}
}

func TestLocalUnitRestartReportsOriginalAndReplacement(t *testing.T) {
	const replacementPID = 5151
	const replacementStart = uint64(12000)
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	writeReplacementStat(t, root, replacementPID, replacementStart)

	fd := &fakePIDFD{fd: 42}
	restarter := &fakeUnitRestarter{
		obs: systemd.RestartObservation{
			State:      model.Measured,
			Accepted:   true,
			ObservedAt: fixedNow,
			MainPID:    replacementPID,
		},
	}
	opts := baseOptions(root, fd)
	opts.UnitRestarter = restarter
	observedPID := 0
	observedBootID := ""
	opts.Observe = func(_ context.Context, _ procfs.Root, pid int, bootID string) model.ProcessPresence {
		observedPID = pid
		observedBootID = bootID
		return measuredAbsent(fixedNow)
	}
	svc := action.NewService(opts)

	target := testUnitTarget(model.UnitManagerUser)
	result, err := svc.Execute(context.Background(), testUnitRequest(target))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if result.Kind != model.ActionRestartUnit {
		t.Fatalf("Kind = %q, want %q", result.Kind, model.ActionRestartUnit)
	}
	if result.State != model.Measured || !result.Accepted {
		t.Fatalf("State/Accepted = %v/%v (%s), want Measured/true", result.State, result.Accepted, result.Reason)
	}
	if restarter.calls != 1 {
		t.Fatalf("RestartService calls = %d, want 1", restarter.calls)
	}
	if restarter.target != target {
		t.Fatalf("RestartService target = %+v, want %+v", restarter.target, target)
	}
	if len(fd.sent) != 0 {
		t.Fatalf("sent signals = %v, want none for unit restart", fd.sent)
	}
	if !fd.closed {
		t.Fatal("pidfd was not closed")
	}
	if observedPID != testPID || observedBootID != testBootID {
		t.Fatalf("Observe args = (%d, %q), want (%d, %q)", observedPID, observedBootID, testPID, testBootID)
	}
	if result.Presence.State != model.Measured || result.Presence.Present != nil {
		t.Fatalf("Presence = %+v, want measured confirmed absent", result.Presence)
	}
	if result.Replacement == nil {
		t.Fatal("Replacement = nil, want new ProcessID from MainPID")
	}
	wantReplacement := testProcess(replacementPID, replacementStart)
	if !result.Replacement.Equal(wantReplacement) {
		t.Fatalf("Replacement = %+v, want %+v", *result.Replacement, wantReplacement)
	}
}

func TestLocalUnitRestartUnavailableWithoutRestarter(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 43}
	opts := baseOptions(root, fd)
	opened := false
	opts.OpenPIDFD = func(int) (action.PIDFD, error) {
		opened = true
		return fd, nil
	}
	svc := action.NewService(opts)

	target := testUnitTarget(model.UnitManagerUser)
	result, err := svc.Execute(context.Background(), testUnitRequest(target))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if result.Kind != model.ActionRestartUnit {
		t.Fatalf("Kind = %q, want %q", result.Kind, model.ActionRestartUnit)
	}
	if result.State != model.Unavailable {
		t.Fatalf("State = %v (%s), want Unavailable", result.State, result.Reason)
	}
	if result.Accepted {
		t.Fatal("Accepted = true without unit restarter")
	}
	if result.Reason == "" {
		t.Fatal("Unavailable result has empty reason")
	}
	if opened {
		t.Fatal("OpenPIDFD invoked without unit restarter")
	}
	if result.Presence.State == model.Measured && result.Presence.Present == nil {
		t.Fatal("unavailable restarter produced measured-absent presence")
	}
}
