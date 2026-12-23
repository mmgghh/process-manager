package model_test

import (
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func testProcessID(pid int) model.ProcessID {
	return model.ProcessID{BootID: "boot-1", PID: pid, StartTicks: 100}
}

func testProcessTarget() *model.ProcessTarget {
	return &model.ProcessTarget{
		Process: testProcessID(1234),
		UID:     1000,
		Signal:  model.SignalTERM,
	}
}

func testUnitTarget() *model.UnitTarget {
	return &model.UnitTarget{
		Manager:     model.UnitManagerSystem,
		Unit:        "nginx.service",
		MainProcess: testProcessID(1234),
	}
}

func testContainerTarget() *model.ContainerTarget {
	return &model.ContainerTarget{
		EngineSocket: "/run/docker.sock",
		ContainerID:  strings.Repeat("a", 64),
		StartedAt:    time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC),
	}
}

func testUnmanagedTarget() *model.UnmanagedTarget {
	return &model.UnmanagedTarget{
		Original:   testProcessID(1234),
		UID:        1000,
		Executable: "/usr/bin/sleep",
		Args:       []string{"10"},
		Dir:        "/tmp",
	}
}

func validActionRequest(kind model.ActionKind, elevation model.ActionElevation) model.ActionRequest {
	req := model.ActionRequest{Kind: kind, Elevation: elevation}
	switch kind {
	case model.ActionSignalProcess:
		req.Process = testProcessTarget()
	case model.ActionRestartUnit:
		req.Unit = testUnitTarget()
	case model.ActionRestartContainer:
		req.Container = testContainerTarget()
	case model.ActionRestartUnmanaged:
		req.Unmanaged = testUnmanagedTarget()
	}
	return req
}

func TestActionRequestRequiresExactlyOneMatchingTarget(t *testing.T) {
	managedKinds := []model.ActionKind{
		model.ActionSignalProcess,
		model.ActionRestartUnit,
		model.ActionRestartContainer,
	}

	cases := []struct {
		name string
		req  model.ActionRequest
	}{
		{
			name: "zero targets process",
			req:  model.ActionRequest{Kind: model.ActionSignalProcess, Elevation: model.ActionElevationLocal},
		},
		{
			name: "zero targets unit",
			req:  model.ActionRequest{Kind: model.ActionRestartUnit, Elevation: model.ActionElevationLocal},
		},
		{
			name: "zero targets container",
			req:  model.ActionRequest{Kind: model.ActionRestartContainer, Elevation: model.ActionElevationLocal},
		},
		{
			name: "zero targets unmanaged",
			req:  model.ActionRequest{Kind: model.ActionRestartUnmanaged, Elevation: model.ActionElevationLocal},
		},
	}
	for _, kind := range managedKinds {
		base := validActionRequest(kind, model.ActionElevationLocal)
		extras := []struct {
			name  string
			apply func(*model.ActionRequest)
		}{
			{name: "process", apply: func(r *model.ActionRequest) { r.Process = testProcessTarget() }},
			{name: "unit", apply: func(r *model.ActionRequest) { r.Unit = testUnitTarget() }},
			{name: "container", apply: func(r *model.ActionRequest) { r.Container = testContainerTarget() }},
			{name: "unmanaged", apply: func(r *model.ActionRequest) { r.Unmanaged = testUnmanagedTarget() }},
		}
		for _, extra := range extras {
			if (kind == model.ActionSignalProcess && extra.name == "process") ||
				(kind == model.ActionRestartUnit && extra.name == "unit") ||
				(kind == model.ActionRestartContainer && extra.name == "container") {
				continue
			}
			req := base
			extra.apply(&req)
			cases = append(cases, struct {
				name string
				req  model.ActionRequest
			}{
				name: "duplicate target " + extra.name + " for " + string(kind),
				req:  req,
			})
		}
	}

	cases = append(cases,
		struct {
			name string
			req  model.ActionRequest
		}{
			name: "mismatched process kind with unit target",
			req: model.ActionRequest{
				Kind:      model.ActionSignalProcess,
				Elevation: model.ActionElevationLocal,
				Unit:      testUnitTarget(),
			},
		},
		struct {
			name string
			req  model.ActionRequest
		}{
			name: "mismatched unit kind with process target",
			req: model.ActionRequest{
				Kind:      model.ActionRestartUnit,
				Elevation: model.ActionElevationLocal,
				Process:   testProcessTarget(),
			},
		},
		struct {
			name string
			req  model.ActionRequest
		}{
			name: "mismatched container kind with process target",
			req: model.ActionRequest{
				Kind:      model.ActionRestartContainer,
				Elevation: model.ActionElevationLocal,
				Process:   testProcessTarget(),
			},
		},
		struct {
			name string
			req  model.ActionRequest
		}{
			name: "mismatched unmanaged kind with unit target",
			req: model.ActionRequest{
				Kind:      model.ActionRestartUnmanaged,
				Elevation: model.ActionElevationLocal,
				Unit:      testUnitTarget(),
			},
		},
		struct {
			name string
			req  model.ActionRequest
		}{
			name: "duplicate unit for unmanaged kind",
			req: func() model.ActionRequest {
				r := validActionRequest(model.ActionRestartUnmanaged, model.ActionElevationLocal)
				r.Unit = testUnitTarget()
				return r
			}(),
		},
	)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.req.Validate(); err == nil {
				t.Fatalf("Validate() = nil, want error for %+v", tc.req)
			}
		})
	}

	validKinds := append(append([]model.ActionKind{}, managedKinds...), model.ActionRestartUnmanaged)
	for _, kind := range validKinds {
		req := validActionRequest(kind, model.ActionElevationLocal)
		if err := req.Validate(); err != nil {
			t.Errorf("%s valid local request rejected: %v", kind, err)
		}
	}
}

func TestSignalAllowlist(t *testing.T) {
	allowed := []model.SignalName{
		model.SignalTERM,
		model.SignalHUP,
		model.SignalINT,
		model.SignalKILL,
	}
	if got := []string{string(model.SignalTERM), string(model.SignalHUP), string(model.SignalINT), string(model.SignalKILL)}; got[0] != "TERM" || got[1] != "HUP" || got[2] != "INT" || got[3] != "KILL" {
		t.Fatalf("signal constants = %v, want TERM/HUP/INT/KILL", got)
	}
	for _, signal := range allowed {
		if !signal.Valid() {
			t.Errorf("Valid(%q) = false, want true", signal)
		}
		if err := signal.Validate(); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", signal, err)
		}
	}

	rejected := []model.SignalName{
		"9",
		"SIGKILL",
		"kill",
		"",
		"15",
		"term",
		"SIGTERM",
		"TERM\n",
	}
	for _, signal := range rejected {
		if signal.Valid() {
			t.Errorf("Valid(%q) = true, want false", signal)
		}
		if err := signal.Validate(); err == nil {
			t.Errorf("Validate(%q) = nil, want error", signal)
		}
	}
}

func TestHelperValidationRejectsUnmanagedAndLocal(t *testing.T) {
	managedKinds := []model.ActionKind{
		model.ActionSignalProcess,
		model.ActionRestartUnit,
		model.ActionRestartContainer,
	}
	for _, kind := range managedKinds {
		for _, elevation := range []model.ActionElevation{model.ActionElevationLocal, model.ActionElevationHelper} {
			req := validActionRequest(kind, elevation)
			if err := req.Validate(); err != nil {
				t.Errorf("%s/%s Validate() = %v, want nil", kind, elevation, err)
			}
			err := req.ValidateHelper()
			if elevation == model.ActionElevationHelper {
				if err != nil {
					t.Errorf("%s helper ValidateHelper() = %v, want nil", kind, err)
				}
			} else if err == nil {
				t.Errorf("%s local ValidateHelper() = nil, want error", kind)
			}
		}
	}

	localUnmanaged := validActionRequest(model.ActionRestartUnmanaged, model.ActionElevationLocal)
	if err := localUnmanaged.Validate(); err != nil {
		t.Errorf("unmanaged local Validate() = %v, want nil", err)
	}
	if err := localUnmanaged.ValidateHelper(); err == nil {
		t.Error("unmanaged local ValidateHelper() = nil, want error")
	}

	helperUnmanaged := validActionRequest(model.ActionRestartUnmanaged, model.ActionElevationHelper)
	if err := helperUnmanaged.Validate(); err == nil {
		t.Error("unmanaged helper Validate() = nil, want error")
	}
	if err := helperUnmanaged.ValidateHelper(); err == nil {
		t.Error("unmanaged helper ValidateHelper() = nil, want error")
	}

	invalidElevation := validActionRequest(model.ActionSignalProcess, model.ActionElevation("root"))
	if err := invalidElevation.Validate(); err == nil {
		t.Error("invalid elevation Validate() = nil, want error")
	}
	if err := invalidElevation.ValidateHelper(); err == nil {
		t.Error("invalid elevation ValidateHelper() = nil, want error")
	}

	if got := []string{string(model.ActionElevationLocal), string(model.ActionElevationHelper)}; got[0] != "local" || got[1] != "helper" {
		t.Errorf("elevation constants = %v, want local/helper", got)
	}
	if got := []string{string(model.UnitManagerSystem), string(model.UnitManagerUser)}; got[0] != "system" || got[1] != "user" {
		t.Errorf("unit manager constants = %v, want system/user", got)
	}
}

func TestUnitTargetValidation(t *testing.T) {
	valid := []model.UnitTarget{
		{Manager: model.UnitManagerSystem, Unit: "nginx.service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerUser, Unit: "session-1.scope.service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "foo-bar_baz@1.service", MainProcess: testProcessID(2)},
	}
	for _, target := range valid {
		if err := target.Validate(); err != nil {
			t.Errorf("valid UnitTarget %+v rejected: %v", target, err)
		}
	}

	invalid := []model.UnitTarget{
		{Manager: model.UnitManagerSystem, Unit: "nginx.socket", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "app.scope", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "app.slice", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "nginx", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: ".service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "nginx.service\n", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "nginx\x00.service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "nginx\t.service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "dir/nginx.service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "/nginx.service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: strings.Repeat("a", 256) + ".service", MainProcess: testProcessID(1234)},
		{Manager: "", Unit: "nginx.service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManager("root"), Unit: "nginx.service", MainProcess: testProcessID(1234)},
		{Manager: model.UnitManagerSystem, Unit: "nginx.service"},
		{Manager: model.UnitManagerSystem, Unit: "nginx.service", MainProcess: model.ProcessID{BootID: "boot-1", PID: 0, StartTicks: 10}},
	}
	for _, target := range invalid {
		if err := target.Validate(); err == nil {
			t.Errorf("invalid UnitTarget %+v accepted", target)
		}
	}
}

func TestContainerTargetValidation(t *testing.T) {
	valid := []model.ContainerTarget{
		{
			EngineSocket: "/run/docker.sock",
			ContainerID:  strings.Repeat("a", 64),
			StartedAt:    time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC),
		},
		func() model.ContainerTarget {
			target := testContainerTarget()
			initProcess := testProcessID(99)
			target.InitProcess = &initProcess
			return *target
		}(),
		{
			EngineSocket: "/run/user/1000/docker.sock",
			ContainerID:  strings.Repeat("F", 64),
			StartedAt:    time.Now(),
		},
	}
	for _, target := range valid {
		if err := target.Validate(); err != nil {
			t.Errorf("valid ContainerTarget %+v rejected: %v", target, err)
		}
	}

	badInit := model.ProcessID{BootID: "boot-1", PID: 99}
	invalid := []model.ContainerTarget{
		{EngineSocket: "", ContainerID: strings.Repeat("a", 64), StartedAt: time.Now()},
		{EngineSocket: "run/docker.sock", ContainerID: strings.Repeat("a", 64), StartedAt: time.Now()},
		{EngineSocket: "/run/docker.sock\n", ContainerID: strings.Repeat("a", 64), StartedAt: time.Now()},
		{EngineSocket: "/run/docker\x00.sock", ContainerID: strings.Repeat("a", 64), StartedAt: time.Now()},
		{EngineSocket: "/run/docker.sock", ContainerID: strings.Repeat("a", 63), StartedAt: time.Now()},
		{EngineSocket: "/run/docker.sock", ContainerID: strings.Repeat("a", 65), StartedAt: time.Now()},
		{EngineSocket: "/run/docker.sock", ContainerID: strings.Repeat("g", 64), StartedAt: time.Now()},
		{EngineSocket: "/run/docker.sock", ContainerID: "", StartedAt: time.Now()},
		{EngineSocket: "/run/docker.sock", ContainerID: strings.Repeat("a", 64)},
		{EngineSocket: "/run/docker.sock", ContainerID: strings.Repeat("a", 64), StartedAt: time.Now(), InitProcess: &badInit},
		{EngineSocket: "/run/docker.sock", ContainerID: strings.Repeat("a", 64), StartedAt: time.Now(), InitProcess: &model.ProcessID{}},
	}
	for _, target := range invalid {
		if err := target.Validate(); err == nil {
			t.Errorf("invalid ContainerTarget %+v accepted", target)
		}
	}
}

func TestActionResultValidation(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	present := testProcessID(1234)
	replacement := testProcessID(5678)

	valid := []model.ActionResult{
		{
			Kind:       model.ActionSignalProcess,
			State:      model.Measured,
			Accepted:   true,
			Sent:       true,
			ObservedAt: now,
			Presence:   model.ProcessPresence{State: model.Measured, ObservedAt: now, Present: &present},
		},
		{
			Kind:       model.ActionSignalProcess,
			State:      model.Measured,
			ObservedAt: now,
			Presence:   model.ProcessPresence{State: model.Measured, ObservedAt: now},
		},
		{
			Kind:                 model.ActionRestartUnit,
			State:                model.Measured,
			Accepted:             true,
			ObservedAt:           now,
			Presence:             model.ProcessPresence{State: model.Measured, ObservedAt: now},
			Replacement:          &replacement,
			ReplacementStartedAt: now,
			Started:              true,
		},
		{
			Kind:       model.ActionRestartContainer,
			State:      model.Incomplete,
			Reason:     "observation incomplete",
			ObservedAt: now,
			Presence:   model.ProcessPresence{State: model.Incomplete, Reason: "permission denied"},
		},
	}
	for _, result := range valid {
		if err := result.Validate(); err != nil {
			t.Errorf("valid ActionResult %+v rejected: %v", result, err)
		}
	}

	invalid := []model.ActionResult{
		{
			Kind:  model.ActionKind("bogus"),
			State: model.Measured,
		},
		{
			Kind:  "",
			State: model.Measured,
		},
		{
			Kind:  model.ActionSignalProcess,
			State: model.DataState(99),
		},
		{
			Kind:  model.ActionSignalProcess,
			State: model.Measured,
			Presence: model.ProcessPresence{
				State: model.DataState(99),
			},
		},
		{
			Kind:  model.ActionSignalProcess,
			State: model.Measured,
			Presence: model.ProcessPresence{
				State:   model.Incomplete,
				Present: &present,
			},
		},
		{
			Kind:  model.ActionSignalProcess,
			State: model.Measured,
			Presence: model.ProcessPresence{
				State:   model.Denied,
				Present: &present,
			},
		},
		{
			Kind:  model.ActionSignalProcess,
			State: model.Measured,
			Presence: model.ProcessPresence{
				State:   model.Measured,
				Present: &model.ProcessID{BootID: "boot-1", PID: 1234},
			},
		},
		{
			Kind:        model.ActionRestartUnit,
			State:       model.Measured,
			Replacement: &model.ProcessID{BootID: "boot-1", PID: 0, StartTicks: 10},
		},
	}
	for _, result := range invalid {
		if err := result.Validate(); err == nil {
			t.Errorf("invalid ActionResult %+v accepted", result)
		}
	}

	// Measured presence with no Present pointer is a confirmed absence, not
	// missing data, and must validate.
	absent := model.ActionResult{
		Kind:     model.ActionSignalProcess,
		State:    model.Measured,
		Presence: model.ProcessPresence{State: model.Measured, ObservedAt: now},
	}
	if err := absent.Validate(); err != nil {
		t.Errorf("measured absent presence rejected: %v", err)
	}
	if err := absent.Presence.Validate(); err != nil {
		t.Errorf("measured absent ProcessPresence rejected: %v", err)
	}
	if err := (&model.ProcessPresence{State: model.Incomplete, Present: &present}).Validate(); err == nil {
		t.Error("non-measured presence with Present pointer accepted")
	}
}
