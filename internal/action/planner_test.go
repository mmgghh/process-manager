package action_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/model"
)

const (
	plannerUID      = uint32(1000)
	plannerOtherUID = uint32(2000)
	plannerSocket   = "/run/docker.sock"
)

func plannerProcess(uid uint32) *model.Process {
	return &model.Process{
		ID:       testProcess(testPID, testStartTick),
		UID:      uid,
		UIDInfo:  model.Reading[uint32]{Value: uid, State: model.Measured},
		Name:     "worker",
		State:    model.ProcessRunning,
		RowState: model.Measured,
	}
}

func plannerOwnerProcess(manager model.UnitManager) *model.Process {
	p := plannerProcess(plannerUID)
	p.Unit = model.UnitMembership{
		State:        model.Measured,
		Unit:         testUnitName,
		UnitType:     "service",
		Relationship: model.UnitRelationshipOwner,
		MainPID:      testPID,
		Source:       model.UnitSourceSystemd,
		Manager:      manager,
	}
	return p
}

func plannerContainerInput(mode model.DockerMode) action.PlanInput {
	target := testContainerTarget(plannerSocket)
	return action.PlanInput{
		OperatorUID: plannerUID,
		Container: &model.Container{
			ID:         testContainerID,
			Name:       "web",
			Image:      "nginx:latest",
			State:      "running",
			StartedAt:  target.StartedAt,
			HostPID:    target.InitProcess.PID,
			DataState:  model.Measured,
			CgroupID:   target.CgroupID,
			NetNSInode: target.NetNSInode,
		},
		ContainerTarget: &target,
		EngineSocket:    plannerSocket,
		DockerMode:      mode,
	}
}

func findPlanItem(plan action.Plan, kind model.ActionKind) (action.PlanItem, bool) {
	for _, item := range plan.Items {
		if item.Kind == kind {
			return item, true
		}
	}
	return action.PlanItem{}, false
}

func findUnavailable(plan action.Plan, kind model.ActionKind) (action.UnavailableAction, bool) {
	for _, unavailable := range plan.Unavailable {
		if unavailable.Kind == kind {
			return unavailable, true
		}
	}
	return action.UnavailableAction{}, false
}

func assertSafeReasons(t *testing.T, plan action.Plan) {
	t.Helper()
	for _, unavailable := range plan.Unavailable {
		if unavailable.Reason == "" {
			t.Fatalf("unavailable %q has empty reason", unavailable.Kind)
		}
		if strings.ContainsAny(unavailable.Reason, "\x00\r\n\t\x1b") {
			t.Fatalf("unavailable %q reason contains unsafe character: %q", unavailable.Kind, unavailable.Reason)
		}
	}
}

func TestPlanProcessSignalElevationByUID(t *testing.T) {
	wantSignals := []model.SignalName{
		model.SignalTERM,
		model.SignalHUP,
		model.SignalINT,
		model.SignalKILL,
	}
	cases := []struct {
		name        string
		processUID  uint32
		operatorUID uint32
		want        model.ActionElevation
	}{
		{name: "same uid is local", processUID: plannerUID, operatorUID: plannerUID, want: model.ActionElevationLocal},
		{name: "other uid is helper", processUID: plannerOtherUID, operatorUID: plannerUID, want: model.ActionElevationHelper},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := action.BuildPlan(action.PlanInput{
				OperatorUID: tc.operatorUID,
				Process:     plannerProcess(tc.processUID),
			})
			item, ok := findPlanItem(plan, model.ActionSignalProcess)
			if !ok {
				t.Fatalf("plan missing process signal item: %+v", plan)
			}
			if item.Elevation != tc.want {
				t.Fatalf("signal elevation = %q, want %q", item.Elevation, tc.want)
			}
			if !slices.Equal(item.Signals, wantSignals) {
				t.Fatalf("signals = %v, want %v", item.Signals, wantSignals)
			}
			for _, signal := range item.Signals {
				if !signal.Valid() {
					t.Fatalf("signal %q is not allowlisted", signal)
				}
			}
			if _, ok := findUnavailable(plan, model.ActionSignalProcess); ok {
				t.Fatalf("signal unexpectedly unavailable: %+v", plan.Unavailable)
			}
			assertSafeReasons(t, plan)
		})
	}
}

func TestPlanRejectsExitedStaleAndZombieProcess(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*model.Process)
		wantReason string
	}{
		{
			name:       "exited record",
			mutate:     func(p *model.Process) { p.RowState = model.Exited },
			wantReason: "process exited",
		},
		{
			name:       "stale record",
			mutate:     func(p *model.Process) { p.RowState = model.Stale },
			wantReason: "process state stale",
		},
		{
			name:       "zombie process",
			mutate:     func(p *model.Process) { p.State = model.ProcessZombie },
			wantReason: "zombie process",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			process := plannerProcess(plannerUID)
			tc.mutate(process)
			plan := action.BuildPlan(action.PlanInput{
				OperatorUID: plannerUID,
				Process:     process,
			})
			if len(plan.Items) != 0 {
				t.Fatalf("plan offers actions for unusable process: %+v", plan.Items)
			}
			unavailable, ok := findUnavailable(plan, model.ActionSignalProcess)
			if !ok {
				t.Fatalf("signal missing from unavailable actions: %+v", plan)
			}
			if unavailable.Reason != tc.wantReason {
				t.Fatalf("signal reason = %q, want %q", unavailable.Reason, tc.wantReason)
			}
			if _, ok := findUnavailable(plan, model.ActionRestartUnmanaged); !ok {
				t.Fatalf("unmanaged restart missing from unavailable actions: %+v", plan)
			}
			assertSafeReasons(t, plan)
		})
	}
}

func TestPlanIncompleteProcessRow(t *testing.T) {
	t.Run("other uid with measured uid info offers helper signal", func(t *testing.T) {
		process := plannerProcess(plannerOtherUID)
		process.RowState = model.Incomplete
		process.Reason = "exe denied"
		plan := action.BuildPlan(action.PlanInput{
			OperatorUID: plannerUID,
			Process:     process,
		})
		item, ok := findPlanItem(plan, model.ActionSignalProcess)
		if !ok {
			t.Fatalf("incomplete process with measured uid missing signal item: %+v", plan)
		}
		if item.Elevation != model.ActionElevationHelper {
			t.Fatalf("signal elevation = %q, want helper", item.Elevation)
		}
		if _, ok := findUnavailable(plan, model.ActionSignalProcess); ok {
			t.Fatalf("signal unexpectedly unavailable: %+v", plan.Unavailable)
		}
		assertSafeReasons(t, plan)
	})
	t.Run("same uid with measured uid info offers local signal and unmanaged", func(t *testing.T) {
		process := plannerProcess(plannerUID)
		process.RowState = model.Incomplete
		process.Reason = "thread count unavailable"
		plan := action.BuildPlan(action.PlanInput{
			OperatorUID: plannerUID,
			Process:     process,
		})
		signal, ok := findPlanItem(plan, model.ActionSignalProcess)
		if !ok || signal.Elevation != model.ActionElevationLocal {
			t.Fatalf("signal item = %+v, present=%v; want local", signal, ok)
		}
		unmanaged, ok := findPlanItem(plan, model.ActionRestartUnmanaged)
		if !ok || unmanaged.Elevation != model.ActionElevationLocal {
			t.Fatalf("unmanaged item = %+v, present=%v; want local", unmanaged, ok)
		}
		assertSafeReasons(t, plan)
	})
	cases := []struct {
		name       string
		mutate     func(*model.Process)
		wantReason string
	}{
		{
			name: "denied uid info stays unavailable",
			mutate: func(p *model.Process) {
				p.UIDInfo = model.Reading[uint32]{State: model.Denied, Reason: "permission denied"}
			},
			wantReason: "effective uid unavailable",
		},
		{
			name: "missing uid info stays unavailable",
			mutate: func(p *model.Process) {
				p.UIDInfo = model.Reading[uint32]{State: model.Incomplete, Reason: "uid missing"}
			},
			wantReason: "effective uid unavailable",
		},
		{
			name: "invalid process identity stays unavailable",
			mutate: func(p *model.Process) {
				p.ID = model.ProcessID{}
			},
			wantReason: "invalid process identity",
		},
		{
			name: "zombie state stays unavailable",
			mutate: func(p *model.Process) {
				p.State = model.ProcessZombie
			},
			wantReason: "zombie process",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			process := plannerProcess(plannerUID)
			process.RowState = model.Incomplete
			process.Reason = "exe denied"
			tc.mutate(process)
			plan := action.BuildPlan(action.PlanInput{
				OperatorUID: plannerUID,
				Process:     process,
			})
			if len(plan.Items) != 0 {
				t.Fatalf("plan offers actions for unusable incomplete process: %+v", plan.Items)
			}
			signal, ok := findUnavailable(plan, model.ActionSignalProcess)
			if !ok {
				t.Fatalf("signal missing from unavailable actions: %+v", plan)
			}
			if signal.Reason != tc.wantReason {
				t.Fatalf("signal reason = %q, want %q", signal.Reason, tc.wantReason)
			}
			unmanaged, ok := findUnavailable(plan, model.ActionRestartUnmanaged)
			if !ok || unmanaged.Reason != tc.wantReason {
				t.Fatalf("unmanaged unavailable = %+v, present=%v; want %q", unmanaged, ok, tc.wantReason)
			}
			assertSafeReasons(t, plan)
		})
	}
}

func TestPlanUnitRestartRequiresConfirmedServiceOwner(t *testing.T) {
	cases := []struct {
		name          string
		mutate        func(*model.Process)
		wantItem      bool
		wantElevation model.ActionElevation
		wantReason    string
	}{
		{
			name: "member relationship is unavailable",
			mutate: func(p *model.Process) {
				p.Unit.Relationship = model.UnitRelationshipMember
			},
			wantReason: "not a confirmed systemd service owner",
		},
		{
			name: "unknown relationship is unavailable",
			mutate: func(p *model.Process) {
				p.Unit.Relationship = model.UnitRelationshipUnknown
			},
			wantReason: "not a confirmed systemd service owner",
		},
		{
			name: "cgroup source is unavailable",
			mutate: func(p *model.Process) {
				p.Unit.Source = model.UnitSourceCgroup
				p.Unit.Relationship = model.UnitRelationshipMember
			},
			wantReason: "systemd membership not confirmed",
		},
		{
			name: "cgroup source cannot claim ownership",
			mutate: func(p *model.Process) {
				p.Unit.Source = model.UnitSourceCgroup
			},
			wantReason: "systemd membership not confirmed",
		},
		{
			name: "missing manager is unavailable",
			mutate: func(p *model.Process) {
				p.Unit.Manager = ""
			},
			wantReason: "unit manager unavailable",
		},
		{
			name: "invalid manager is unavailable",
			mutate: func(p *model.Process) {
				p.Unit.Manager = model.UnitManager("root")
			},
			wantReason: "unit manager unavailable",
		},
		{
			name: "invalid unit is unavailable",
			mutate: func(p *model.Process) {
				p.Unit.Unit = "demo.socket"
			},
			wantReason: "invalid service unit",
		},
		{
			name: "stale membership is unavailable",
			mutate: func(p *model.Process) {
				p.Unit.State = model.Stale
			},
			wantReason: "unit membership unavailable",
		},
		{
			name:          "user manager is local",
			mutate:        func(*model.Process) {},
			wantItem:      true,
			wantElevation: model.ActionElevationLocal,
		},
		{
			name: "system manager is helper",
			mutate: func(p *model.Process) {
				p.Unit.Manager = model.UnitManagerSystem
			},
			wantItem:      true,
			wantElevation: model.ActionElevationHelper,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			process := plannerOwnerProcess(model.UnitManagerUser)
			tc.mutate(process)
			plan := action.BuildPlan(action.PlanInput{
				OperatorUID: plannerUID,
				Process:     process,
			})
			item, hasItem := findPlanItem(plan, model.ActionRestartUnit)
			if !tc.wantItem {
				if hasItem {
					t.Fatalf("unit restart offered unexpectedly: %+v", item)
				}
				unavailable, ok := findUnavailable(plan, model.ActionRestartUnit)
				if !ok {
					t.Fatalf("unit restart missing from unavailable actions: %+v", plan)
				}
				if unavailable.Reason != tc.wantReason {
					t.Fatalf("unit restart reason = %q, want %q", unavailable.Reason, tc.wantReason)
				}
				assertSafeReasons(t, plan)
				return
			}
			if !hasItem {
				t.Fatalf("unit restart missing from items: %+v", plan)
			}
			if item.Elevation != tc.wantElevation {
				t.Fatalf("unit restart elevation = %q, want %q", item.Elevation, tc.wantElevation)
			}
			if len(item.Signals) != 0 {
				t.Fatalf("unit restart signals = %v, want none", item.Signals)
			}
			if _, ok := findUnavailable(plan, model.ActionRestartUnit); ok {
				t.Fatalf("unit restart unexpectedly unavailable: %+v", plan.Unavailable)
			}
			if _, ok := findPlanItem(plan, model.ActionRestartUnmanaged); ok {
				t.Fatalf("confirmed service owner offered unmanaged restart: %+v", plan.Items)
			}
			assertSafeReasons(t, plan)
		})
	}
}

func TestPlanContainerRestartByDockerMode(t *testing.T) {
	cases := []struct {
		name          string
		build         func() action.PlanInput
		wantItem      bool
		wantElevation model.ActionElevation
		wantReason    string
	}{
		{
			name:          "rootless is local",
			build:         func() action.PlanInput { return plannerContainerInput(model.DockerModeRootless) },
			wantItem:      true,
			wantElevation: model.ActionElevationLocal,
		},
		{
			name:          "system is helper",
			build:         func() action.PlanInput { return plannerContainerInput(model.DockerModeSystem) },
			wantItem:      true,
			wantElevation: model.ActionElevationHelper,
		},
		{
			name:       "unknown mode is unavailable",
			build:      func() action.PlanInput { return plannerContainerInput(model.DockerModeUnknown) },
			wantReason: "docker engine mode unavailable",
		},
		{
			name:       "empty mode is unavailable",
			build:      func() action.PlanInput { return plannerContainerInput(model.DockerMode("")) },
			wantReason: "docker engine mode unavailable",
		},
		{
			name: "missing started at is unavailable",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				target := *in.ContainerTarget
				target.StartedAt = time.Time{}
				in.ContainerTarget = &target
				in.Container.StartedAt = time.Time{}
				return in
			},
			wantReason: "invalid container target",
		},
		{
			name: "missing id is unavailable",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				target := *in.ContainerTarget
				target.ContainerID = ""
				in.ContainerTarget = &target
				return in
			},
			wantReason: "invalid container target",
		},
		{
			name: "missing target is unavailable",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				in.ContainerTarget = nil
				return in
			},
			wantReason: "complete container target required",
		},
		{
			name: "missing init process is unavailable",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				target := *in.ContainerTarget
				target.InitProcess = nil
				in.ContainerTarget = &target
				return in
			},
			wantReason: "complete container target required",
		},
		{
			name: "missing cgroup id is unavailable",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				target := *in.ContainerTarget
				target.CgroupID = 0
				in.ContainerTarget = &target
				in.Container.CgroupID = 0
				return in
			},
			wantReason: "complete container target required",
		},
		{
			name: "missing network namespace is unavailable",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				target := *in.ContainerTarget
				target.NetNSInode = 0
				in.ContainerTarget = &target
				in.Container.NetNSInode = 0
				return in
			},
			wantReason: "complete container target required",
		},
		{
			name: "engine socket mismatch is unavailable",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				in.EngineSocket = "/tmp/other.sock"
				return in
			},
			wantReason: "engine socket mismatch",
		},
		{
			name: "container start time mismatch is unavailable",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				in.Container.StartedAt = in.Container.StartedAt.Add(time.Second)
				return in
			},
			wantReason: "container start time mismatch",
		},
		{
			name: "system mode allows helper-resolved cgroup and netns",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeSystem)
				target := *in.ContainerTarget
				target.CgroupID = 0
				target.NetNSInode = 0
				in.ContainerTarget = &target
				in.Container.CgroupID = 0
				in.Container.NetNSInode = 0
				return in
			},
			wantItem:      true,
			wantElevation: model.ActionElevationHelper,
		},
		{
			name: "rootless mode rejects missing netns",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				target := *in.ContainerTarget
				target.NetNSInode = 0
				in.ContainerTarget = &target
				in.Container.NetNSInode = 0
				return in
			},
			wantReason: "complete container target required",
		},
		{
			name: "prebuilt target without container record",
			build: func() action.PlanInput {
				in := plannerContainerInput(model.DockerModeRootless)
				in.Container = nil
				return in
			},
			wantItem:      true,
			wantElevation: model.ActionElevationLocal,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := action.BuildPlan(tc.build())
			item, hasItem := findPlanItem(plan, model.ActionRestartContainer)
			if !tc.wantItem {
				if hasItem {
					t.Fatalf("container restart offered unexpectedly: %+v", item)
				}
				unavailable, ok := findUnavailable(plan, model.ActionRestartContainer)
				if !ok {
					t.Fatalf("container restart missing from unavailable actions: %+v", plan)
				}
				if unavailable.Reason != tc.wantReason {
					t.Fatalf("container restart reason = %q, want %q", unavailable.Reason, tc.wantReason)
				}
				assertSafeReasons(t, plan)
				return
			}
			if !hasItem {
				t.Fatalf("container restart missing from items: %+v", plan)
			}
			if item.Elevation != tc.wantElevation {
				t.Fatalf("container restart elevation = %q, want %q", item.Elevation, tc.wantElevation)
			}
			if len(item.Signals) != 0 {
				t.Fatalf("container restart signals = %v, want none", item.Signals)
			}
			if _, ok := findUnavailable(plan, model.ActionRestartContainer); ok {
				t.Fatalf("container restart unexpectedly unavailable: %+v", plan.Unavailable)
			}
			assertSafeReasons(t, plan)
		})
	}
}

func TestPlanContainerMainProcessOffersManagedNotUnmanaged(t *testing.T) {
	in := plannerContainerInput(model.DockerModeRootless)
	process := plannerProcess(plannerUID)
	process.ContainerID = testContainerID
	in.Process = process

	plan := action.BuildPlan(in)
	signal, ok := findPlanItem(plan, model.ActionSignalProcess)
	if !ok || signal.Elevation != model.ActionElevationLocal {
		t.Fatalf("signal item = %+v, present=%v; want local", signal, ok)
	}
	container, ok := findPlanItem(plan, model.ActionRestartContainer)
	if !ok || container.Elevation != model.ActionElevationLocal {
		t.Fatalf("container item = %+v, present=%v; want local", container, ok)
	}
	if item, ok := findPlanItem(plan, model.ActionRestartUnmanaged); ok {
		t.Fatalf("container main process offered unmanaged restart: %+v", item)
	}
	unavailable, ok := findUnavailable(plan, model.ActionRestartUnmanaged)
	if !ok {
		t.Fatalf("unmanaged restart missing from unavailable actions: %+v", plan)
	}
	if unavailable.Reason != "container main process" {
		t.Fatalf("unmanaged reason = %q, want %q", unavailable.Reason, "container main process")
	}
	if len(plan.Items) != 2 {
		t.Fatalf("items = %+v, want signal and container restart only", plan.Items)
	}
	assertSafeReasons(t, plan)
}

func TestPlanContainerMainProcessWithoutProcessContainerID(t *testing.T) {
	in := plannerContainerInput(model.DockerModeRootless)
	process := plannerProcess(plannerUID)
	if process.ContainerID != "" {
		t.Fatal("fixture process unexpectedly has ContainerID")
	}
	process.ID = testProcess(testPID, testStartTick)
	in.Process = process
	plan := action.BuildPlan(in)
	if item, ok := findPlanItem(plan, model.ActionRestartUnmanaged); ok {
		t.Fatalf("container main process without Process.ContainerID offered unmanaged restart: %+v", item)
	}
	unavailable, ok := findUnavailable(plan, model.ActionRestartUnmanaged)
	if !ok || unavailable.Reason != "container main process" {
		t.Fatalf("unmanaged unavailable = %+v, present=%v; want container main process", unavailable, ok)
	}
	unmanaged := plannerProcess(plannerUID)
	unmanaged.ID = testProcess(testPID+1, testStartTick+1)
	unmanagedPlan := action.BuildPlan(action.PlanInput{
		OperatorUID: plannerUID,
		Process:     unmanaged,
		Container: &model.Container{
			ID: testContainerID, HostPID: testPID, DataState: model.Measured,
		},
	})
	if item, ok := findPlanItem(unmanagedPlan, model.ActionRestartUnmanaged); !ok || item.Elevation != model.ActionElevationLocal {
		t.Fatalf("non-main process unmanaged restart = %+v, present=%v; want local offer", item, ok)
	}
}

func TestPlanUnmanagedRestartNonContainerLocal(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*model.Process)
		wantItem   bool
		wantReason string
	}{
		{
			name:     "plain process is local",
			mutate:   func(*model.Process) {},
			wantItem: true,
		},
		{
			name: "systemd member is not owner",
			mutate: func(p *model.Process) {
				p.Unit = model.UnitMembership{
					State:        model.Measured,
					Unit:         testUnitName,
					UnitType:     "service",
					Relationship: model.UnitRelationshipMember,
					MainPID:      testPID,
					Source:       model.UnitSourceSystemd,
					Manager:      model.UnitManagerUser,
				}
			},
			wantItem: true,
		},
		{
			name: "cgroup member is not owner",
			mutate: func(p *model.Process) {
				p.Unit = model.UnitMembership{
					State:        model.Measured,
					Unit:         testUnitName,
					UnitType:     "service",
					Relationship: model.UnitRelationshipMember,
					Source:       model.UnitSourceCgroup,
				}
			},
			wantItem: true,
		},
		{
			name: "confirmed service owner is suppressed",
			mutate: func(p *model.Process) {
				p.Unit = plannerOwnerProcess(model.UnitManagerUser).Unit
			},
			wantReason: "systemd service owner",
		},
		{
			name: "other uid is unavailable",
			mutate: func(p *model.Process) {
				p.UID = plannerOtherUID
			},
			wantReason: "operator-owned process required",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			process := plannerProcess(plannerUID)
			tc.mutate(process)
			plan := action.BuildPlan(action.PlanInput{
				OperatorUID: plannerUID,
				Process:     process,
			})
			item, hasItem := findPlanItem(plan, model.ActionRestartUnmanaged)
			if !tc.wantItem {
				if hasItem {
					t.Fatalf("unmanaged restart offered unexpectedly: %+v", item)
				}
				unavailable, ok := findUnavailable(plan, model.ActionRestartUnmanaged)
				if !ok {
					t.Fatalf("unmanaged restart missing from unavailable actions: %+v", plan)
				}
				if unavailable.Reason != tc.wantReason {
					t.Fatalf("unmanaged reason = %q, want %q", unavailable.Reason, tc.wantReason)
				}
				assertSafeReasons(t, plan)
				return
			}
			if !hasItem {
				t.Fatalf("unmanaged restart missing from items: %+v", plan)
			}
			if item.Elevation != model.ActionElevationLocal {
				t.Fatalf("unmanaged elevation = %q, want local", item.Elevation)
			}
			if len(item.Signals) != 0 {
				t.Fatalf("unmanaged signals = %v, want none", item.Signals)
			}
			if _, ok := findUnavailable(plan, model.ActionRestartUnmanaged); ok {
				t.Fatalf("unmanaged restart unexpectedly unavailable: %+v", plan.Unavailable)
			}
			if _, ok := findPlanItem(plan, model.ActionRestartContainer); ok {
				t.Fatalf("non-container process offered container restart: %+v", plan.Items)
			}
			assertSafeReasons(t, plan)
		})
	}
}

func TestPlanDoesNotInferIdentityFromNames(t *testing.T) {
	const maliciousName = "web\x1b[31m\n/service"
	t.Run("short container id is rejected", func(t *testing.T) {
		in := plannerContainerInput(model.DockerModeRootless)
		in.Container.Name = maliciousName
		target := *in.ContainerTarget
		target.ContainerID = testContainerID[:12]
		in.ContainerTarget = &target
		plan := action.BuildPlan(in)
		if _, ok := findPlanItem(plan, model.ActionRestartContainer); ok {
			t.Fatalf("short container id offered restart: %+v", plan.Items)
		}
		unavailable, ok := findUnavailable(plan, model.ActionRestartContainer)
		if !ok || unavailable.Reason != "invalid container target" {
			t.Fatalf("container restart unavailable = %+v, present=%v; want invalid container target", unavailable, ok)
		}
		assertSafeReasons(t, plan)
	})
	t.Run("container name is rejected as id", func(t *testing.T) {
		in := plannerContainerInput(model.DockerModeRootless)
		in.Container.Name = maliciousName
		target := *in.ContainerTarget
		target.ContainerID = in.Container.Name
		in.ContainerTarget = &target
		plan := action.BuildPlan(in)
		if _, ok := findPlanItem(plan, model.ActionRestartContainer); ok {
			t.Fatalf("container name offered restart: %+v", plan.Items)
		}
		unavailable, ok := findUnavailable(plan, model.ActionRestartContainer)
		if !ok || unavailable.Reason != "invalid container target" {
			t.Fatalf("container restart unavailable = %+v, present=%v; want invalid container target", unavailable, ok)
		}
		assertSafeReasons(t, plan)
	})
	t.Run("mismatched full container id is rejected", func(t *testing.T) {
		in := plannerContainerInput(model.DockerModeRootless)
		in.Container.Name = maliciousName
		target := *in.ContainerTarget
		target.ContainerID = strings.Repeat("f", 64)
		in.ContainerTarget = &target
		plan := action.BuildPlan(in)
		if _, ok := findPlanItem(plan, model.ActionRestartContainer); ok {
			t.Fatalf("mismatched container id offered restart: %+v", plan.Items)
		}
		unavailable, ok := findUnavailable(plan, model.ActionRestartContainer)
		if !ok || unavailable.Reason != "container identity mismatch" {
			t.Fatalf("container restart unavailable = %+v, present=%v; want container identity mismatch", unavailable, ok)
		}
		assertSafeReasons(t, plan)
	})
	t.Run("container display name is not an id", func(t *testing.T) {
		in := plannerContainerInput(model.DockerModeRootless)
		in.Container.Name = maliciousName
		in.Container.ID = in.Container.Name
		plan := action.BuildPlan(in)
		if _, ok := findPlanItem(plan, model.ActionRestartContainer); ok {
			t.Fatalf("container name identity offered restart: %+v", plan.Items)
		}
		unavailable, ok := findUnavailable(plan, model.ActionRestartContainer)
		if !ok || unavailable.Reason != "container identity mismatch" {
			t.Fatalf("container restart unavailable = %+v, present=%v; want container identity mismatch", unavailable, ok)
		}
		assertSafeReasons(t, plan)
	})
	t.Run("unit name is not proof of ownership", func(t *testing.T) {
		process := plannerProcess(plannerUID)
		process.Name = "nginx"
		process.Unit = model.UnitMembership{
			State:        model.Measured,
			Unit:         "nginx.service",
			UnitType:     "service",
			Relationship: model.UnitRelationshipMember,
			Source:       model.UnitSourceCgroup,
			Manager:      model.UnitManagerUser,
			Reason:       maliciousName,
		}
		plan := action.BuildPlan(action.PlanInput{
			OperatorUID: plannerUID,
			Process:     process,
		})
		if _, ok := findPlanItem(plan, model.ActionRestartUnit); ok {
			t.Fatalf("unit name alone offered unit restart: %+v", plan.Items)
		}
		unavailable, ok := findUnavailable(plan, model.ActionRestartUnit)
		if !ok || unavailable.Reason != "systemd membership not confirmed" {
			t.Fatalf("unit restart unavailable = %+v, present=%v; want systemd membership not confirmed", unavailable, ok)
		}
		if _, ok := findPlanItem(plan, model.ActionRestartUnmanaged); !ok {
			t.Fatalf("unowned process missing unmanaged restart: %+v", plan.Items)
		}
		assertSafeReasons(t, plan)
	})
	t.Run("short process container id does not infer main process", func(t *testing.T) {
		in := plannerContainerInput(model.DockerModeRootless)
		in.Container.Name = maliciousName
		process := plannerProcess(plannerUID)
		process.Name = maliciousName
		process.ContainerID = testContainerID[:12]
		in.Process = process
		plan := action.BuildPlan(in)
		if _, ok := findPlanItem(plan, model.ActionRestartUnmanaged); !ok {
			t.Fatalf("short container id suppressed unmanaged restart: %+v", plan.Items)
		}
		assertSafeReasons(t, plan)
	})
}
