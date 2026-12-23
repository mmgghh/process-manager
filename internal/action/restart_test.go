package action_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/docker"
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

const testContainerID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testContainerTarget(socket string) model.ContainerTarget {
	initProcess := testProcess(testPID, testStartTick)
	return model.ContainerTarget{
		EngineSocket: socket,
		ContainerID:  testContainerID,
		StartedAt:    time.Date(2026, 12, 23, 1, 2, 3, 456789000, time.UTC),
		InitProcess:  &initProcess,
		CgroupID:     98765,
		NetNSInode:   4026532628,
	}
}

func testContainerRequest(target model.ContainerTarget, elevation model.ActionElevation) model.ActionRequest {
	return model.ActionRequest{
		Kind:      model.ActionRestartContainer,
		Elevation: elevation,
		Container: &target,
	}
}

type fakeContainerRestarter struct {
	calls  int
	target model.ContainerTarget
	obs    docker.RestartObservation
}

func (f *fakeContainerRestarter) RestartContainer(ctx context.Context, target model.ContainerTarget) docker.RestartObservation {
	f.calls++
	f.target = target
	return f.obs
}

func TestLocalContainerRestartBuildsReplacementProcessID(t *testing.T) {
	const replacementPID = 5152
	const replacementStart = uint64(12000)
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	writeReplacementStat(t, root, replacementPID, replacementStart)

	fd := &fakePIDFD{fd: 51}
	startedAt := fixedNow.Add(time.Minute)
	restarter := &fakeContainerRestarter{
		obs: docker.RestartObservation{
			State:      model.Measured,
			Accepted:   true,
			ObservedAt: fixedNow,
			HostPID:    replacementPID,
			StartedAt:  startedAt,
		},
	}
	opts := baseOptions(root, fd)
	openedPIDFD := false
	opts.OpenPIDFD = func(int) (action.PIDFD, error) {
		openedPIDFD = true
		return fd, nil
	}
	factoryCalls := 0
	var gotEngine model.DockerEngine
	opts.ContainerRestarter = func(engine model.DockerEngine) docker.ActionRestarter {
		factoryCalls++
		gotEngine = engine
		return restarter
	}
	observedPID := 0
	observedBootID := ""
	opts.Observe = func(_ context.Context, _ procfs.Root, pid int, bootID string) model.ProcessPresence {
		observedPID = pid
		observedBootID = bootID
		return measuredAbsent(fixedNow)
	}
	svc := action.NewService(opts)

	target := testContainerTarget("/run/docker.sock")
	result, err := svc.Execute(context.Background(), testContainerRequest(target, model.ActionElevationLocal))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if result.Kind != model.ActionRestartContainer {
		t.Fatalf("Kind = %q, want %q", result.Kind, model.ActionRestartContainer)
	}
	if result.State != model.Measured || !result.Accepted {
		t.Fatalf("State/Accepted = %v/%v (%s), want Measured/true", result.State, result.Accepted, result.Reason)
	}
	if result.Reason != "" {
		t.Fatalf("Reason = %q, want empty", result.Reason)
	}
	if factoryCalls != 1 {
		t.Fatalf("ContainerRestarter factory calls = %d, want 1", factoryCalls)
	}
	if gotEngine.SocketPath != target.EngineSocket {
		t.Fatalf("factory engine = %+v, want socket %q", gotEngine, target.EngineSocket)
	}
	if restarter.calls != 1 {
		t.Fatalf("RestartContainer calls = %d, want 1", restarter.calls)
	}
	if restarter.target != target {
		t.Fatalf("RestartContainer target = %+v, want %+v", restarter.target, target)
	}
	if openedPIDFD {
		t.Fatal("OpenPIDFD invoked for local container restart")
	}
	if len(fd.sent) != 0 {
		t.Fatalf("sent signals = %v, want none for container restart", fd.sent)
	}
	if result.Replacement == nil {
		t.Fatal("Replacement = nil, want new ProcessID from HostPID")
	}
	wantReplacement := testProcess(replacementPID, replacementStart)
	if !result.Replacement.Equal(wantReplacement) {
		t.Fatalf("Replacement = %+v, want %+v", *result.Replacement, wantReplacement)
	}
	if !result.ReplacementStartedAt.Equal(startedAt) {
		t.Fatalf("ReplacementStartedAt = %v, want %v", result.ReplacementStartedAt, startedAt)
	}
	if result.Presence.State != model.Measured || result.Presence.Present != nil {
		t.Fatalf("Presence = %+v, want measured confirmed absent", result.Presence)
	}
	if observedPID != testPID || observedBootID != testBootID {
		t.Fatalf("Observe args = (%d, %q), want (%d, %q)", observedPID, observedBootID, testPID, testBootID)
	}
}

func TestLocalContainerRestartRejectsHelperElevation(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 52}
	opts := baseOptions(root, fd)
	factoryCalls := 0
	opts.ContainerRestarter = func(model.DockerEngine) docker.ActionRestarter {
		factoryCalls++
		return &fakeContainerRestarter{}
	}
	svc := action.NewService(opts)

	target := testContainerTarget("/run/docker.sock")
	result, err := svc.Execute(context.Background(), testContainerRequest(target, model.ActionElevationHelper))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if result.Kind != model.ActionRestartContainer {
		t.Fatalf("Kind = %q, want %q", result.Kind, model.ActionRestartContainer)
	}
	if result.State != model.Denied {
		t.Fatalf("State = %v (%s), want Denied", result.State, result.Reason)
	}
	if result.Accepted || result.Started {
		t.Fatalf("Accepted/Started = %v/%v, want false/false", result.Accepted, result.Started)
	}
	if result.Reason != "helper elevation required" {
		t.Fatalf("Reason = %q, want helper elevation required", result.Reason)
	}
	if factoryCalls != 0 {
		t.Fatalf("container restarter factory calls = %d, want 0", factoryCalls)
	}

	t.Run("local denied socket permission", func(t *testing.T) {
		restarter := &fakeContainerRestarter{
			obs: docker.RestartObservation{
				State:      model.Denied,
				Reason:     "engine socket permission denied",
				Accepted:   false,
				ObservedAt: fixedNow,
			},
		}
		opts := baseOptions(root, fd)
		opts.ContainerRestarter = func(model.DockerEngine) docker.ActionRestarter {
			return restarter
		}
		opts.Observe = func(context.Context, procfs.Root, int, string) model.ProcessPresence {
			return measuredAbsent(fixedNow)
		}
		svc := action.NewService(opts)
		result, err := svc.Execute(context.Background(), testContainerRequest(target, model.ActionElevationLocal))
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Denied || result.Accepted || result.Started {
			t.Fatalf("result = %+v, want Denied with no accepted/started claim", result)
		}
		if result.Reason != "engine socket permission denied" {
			t.Fatalf("Reason = %q", result.Reason)
		}
		if restarter.calls != 1 {
			t.Fatalf("RestartContainer calls = %d, want 1", restarter.calls)
		}
	})
}

func TestLocalContainerRestartUnavailableWithoutRestarter(t *testing.T) {
	root := writeProcRoot(t, testBootID, testPID, testStartTick)
	fd := &fakePIDFD{fd: 53}
	opts := baseOptions(root, fd)
	svc := action.NewService(opts)

	target := testContainerTarget("/run/docker.sock")
	result, err := svc.Execute(context.Background(), testContainerRequest(target, model.ActionElevationLocal))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("result invalid: %v", err)
	}
	if result.Kind != model.ActionRestartContainer {
		t.Fatalf("Kind = %q, want %q", result.Kind, model.ActionRestartContainer)
	}
	if result.State != model.Unavailable || result.Accepted || result.Started {
		t.Fatalf("result = %+v, want Unavailable with no accepted/started claim", result)
	}
	if result.Reason == "" {
		t.Fatal("Unavailable result has empty reason")
	}
}
