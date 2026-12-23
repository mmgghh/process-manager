package tui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

const actionTestOperatorUID = uint32(1000)

func newActionTestApp(t *testing.T, width, height int, launcher access.Launcher, _ action.Executor, procs ...model.Process) *App {
	t.Helper()
	snap := testSnapshot(procs...)
	app := NewApp(AppOptions{
		Width:           width,
		Height:          height,
		Theme:           DefaultTheme(),
		Now:             testClock,
		Hostname:        "debian13",
		InitialSnapshot: &snap,
		Launcher:        launcher,
		OperatorUID:     actionTestOperatorUID,
	})
	return app
}

func actionTestProc(pid int, name string, uid uint32) model.Process {
	p := testProc(pid, 0, name, "www", 5, 10<<20, 0, name)
	p.UID = uid
	p.UIDInfo = measured(uid)
	return p
}

func actionTestContainer(id, name string, hostPID int) model.Container {
	return model.Container{
		ID: id, Name: name, Image: "nginx:latest", State: "running", DataState: model.Measured,
		StartedAt: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC),
		HostPID:   hostPID, NetworkMode: "bridge", CgroupID: 777, NetNSInode: 4026532628,
	}
}

func actionInjectContainer(t *testing.T, app *App, container model.Container, mode model.DockerMode) {
	t.Helper()
	injectContainers(app, model.ContainerSnapshot{
		State:      model.Measured,
		ObservedAt: testTime,
		Engine:     model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: mode},
		Containers: []model.Container{container},
	}, nil)
}

func actionOpenChoose(t *testing.T, app *App) ActionView {
	t.Helper()
	pressRune(app, 'x')
	av := app.Action()
	if !av.Open {
		t.Fatalf("x did not open action modal: %+v", av)
	}
	return av
}

func actionReachConfirm(t *testing.T, app *App) {
	t.Helper()
	actionOpenChoose(t, app)
	pressKey(app, KeyEnter)
	if got := app.Action(); got.Phase != ActionConfirm {
		t.Fatalf("phase after choose = %v, want ActionConfirm (action=%+v)", got.Phase, got)
	}
}

func actionStartLocalRunning(t *testing.T, app *App) (model.ActionRequest, uint64) {
	t.Helper()
	actionReachConfirm(t, app)
	effects := pressKey(app, KeyEnter)
	eff, ok := findEffect[ActionExecuteEffect](effects)
	if !ok {
		t.Fatalf("local confirm did not emit ActionExecuteEffect: %#v", effects)
	}
	req, _, gen, ok := app.TakeActionExecution()
	if !ok || gen != eff.Generation {
		t.Fatalf("TakeActionExecution = %v gen=%d ok=%v, effect gen=%d", req, gen, ok, eff.Generation)
	}
	return req, gen
}

type actionRecordingLauncher struct {
	mu       sync.Mutex
	requests []access.ScopeRequest
	inner    *access.FakeLauncher
}

func newActionRecordingLauncher(mode access.FakeMode) *actionRecordingLauncher {
	return &actionRecordingLauncher{inner: access.NewFakeLauncher(mode)}
}

func (l *actionRecordingLauncher) Open(ctx context.Context, req access.ScopeRequest, suspend access.SuspendFunc) (*access.Client, error) {
	l.mu.Lock()
	l.requests = append(l.requests, req)
	l.mu.Unlock()
	return l.inner.Open(ctx, req, suspend)
}

func (l *actionRecordingLauncher) recorded() []access.ScopeRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]access.ScopeRequest, len(l.requests))
	copy(out, l.requests)
	return out
}

type actionFakeExecutor struct {
	mu       sync.Mutex
	requests []model.ActionRequest
	result   model.ActionResult
	err      error
	calls    atomic.Int32
}

func (e *actionFakeExecutor) Execute(ctx context.Context, req model.ActionRequest) (model.ActionResult, error) {
	e.calls.Add(1)
	e.mu.Lock()
	e.requests = append(e.requests, req)
	res, err := e.result, e.err
	e.mu.Unlock()
	if err != nil {
		return model.ActionResult{}, err
	}
	if res.Kind == "" {
		res = model.ActionResult{
			Kind:       req.Kind,
			State:      model.Measured,
			Accepted:   true,
			Sent:       true,
			ObservedAt: testTime,
			Presence:   model.ProcessPresence{State: model.Measured, ObservedAt: testTime},
		}
	}
	return res, nil
}

func validActionResult(kind model.ActionKind, presence model.ProcessPresence) model.ActionResult {
	return model.ActionResult{
		Kind:       kind,
		State:      model.Measured,
		Accepted:   true,
		Sent:       true,
		ObservedAt: testTime,
		Presence:   presence,
	}
}

func TestActionKeyOpensForSelectedProcessAndRequiresTarget(t *testing.T) {
	proc := actionTestProc(101, "nginx", actionTestOperatorUID)
	app := newActionTestApp(t, 120, 40, nil, nil, proc)
	effects := pressRune(app, 'x')
	av := app.Action()
	if !av.Open || av.Phase != ActionChoose {
		t.Fatalf("x did not open ActionChoose: %+v effects=%#v", av, effects)
	}
	if len(av.Plan.Items) == 0 || av.TargetLabel == "" || av.TargetIdentity == "" {
		t.Fatalf("action modal missing plan/target content: %+v", av)
	}
	if av.Plan.Items[0].Kind != model.ActionSignalProcess || av.Plan.Items[0].Elevation != model.ActionElevationLocal {
		t.Fatalf("initial plan item = %+v", av.Plan.Items[0])
	}

	// No selected target means no modal.
	empty := newActionTestApp(t, 120, 40, nil, nil)
	pressRune(empty, 'x')
	if empty.Action().Open {
		t.Fatalf("action modal opened without a selected target: %+v", empty.Action())
	}

	// Ports lens without container overlay has no action modal.
	ports := newActionTestApp(t, 120, 40, nil, nil, proc)
	pressRune(ports, '2')
	pressRune(ports, 'x')
	if ports.Action().Open {
		t.Fatalf("action modal opened in Ports lens without container overlay: %+v", ports.Action())
	}

	// Container overlay opens the action modal even from Ports lens.
	containerID := "1111111111111111111111111111111111111111111111111111111111111111"
	container := actionTestContainer(containerID, "web", proc.ID.PID)
	proc.ContainerID = containerID
	overlay := newActionTestApp(t, 120, 40, nil, nil, proc)
	actionInjectContainer(t, overlay, container, model.DockerModeRootless)
	pressRune(overlay, '2')
	overlay.OpenContainer(containerID)
	pressRune(overlay, 'x')
	av = overlay.Action()
	if !av.Open || av.Phase != ActionChoose || len(av.Plan.Items) == 0 {
		t.Fatalf("container overlay x did not open action modal: %+v", av)
	}
	foundContainer := false
	for _, item := range av.Plan.Items {
		if item.Kind == model.ActionRestartContainer {
			foundContainer = true
		}
	}
	if !foundContainer {
		t.Fatalf("container overlay plan missing RestartContainer: %+v", av.Plan.Items)
	}
}

func TestActionModalListsLocalAndHelperOptionsAndWarnings(t *testing.T) {
	t.Run("own uid stop is local", func(t *testing.T) {
		proc := actionTestProc(102, "own", actionTestOperatorUID)
		app := newActionTestApp(t, 140, 45, access.NewFakeLauncher(access.FakeAllow), nil, proc)
		actionOpenChoose(t, app)
		_, text := renderText(app, 140, 45)
		lower := strings.ToLower(text)
		for _, want := range []string{"stop", "local"} {
			if !strings.Contains(lower, want) {
				t.Fatalf("local action modal missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("other uid shows helper elevation", func(t *testing.T) {
		proc := actionTestProc(103, "other", 2000)
		app := newActionTestApp(t, 140, 45, access.NewFakeLauncher(access.FakeAllow), nil, proc)
		av := actionOpenChoose(t, app)
		if len(av.Plan.Items) == 0 || av.Plan.Items[0].Elevation != model.ActionElevationHelper {
			t.Fatalf("other-uid plan elevation = %+v", av.Plan.Items)
		}
		_, text := renderText(app, 140, 45)
		lower := strings.ToLower(text)
		for _, want := range []string{"stop", "helper"} {
			if !strings.Contains(lower, want) {
				t.Fatalf("helper action modal missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("service owner restart elevation", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			manager   model.UnitManager
			elevation model.ActionElevation
		}{
			{"user manager local", model.UnitManagerUser, model.ActionElevationLocal},
			{"system manager helper", model.UnitManagerSystem, model.ActionElevationHelper},
		} {
			t.Run(tc.name, func(t *testing.T) {
				proc := actionTestProc(104, "service-proc", actionTestOperatorUID)
				proc.Unit = model.UnitMembership{
					State: model.Measured, Unit: "demo.service", UnitType: "service",
					Relationship: model.UnitRelationshipOwner, MainPID: proc.ID.PID,
					Source: model.UnitSourceSystemd, Manager: tc.manager,
				}
				app := newActionTestApp(t, 140, 45, access.NewFakeLauncher(access.FakeAllow), nil, proc)
				av := actionOpenChoose(t, app)
				found := false
				for _, item := range av.Plan.Items {
					if item.Kind == model.ActionRestartUnit {
						found = true
						if item.Elevation != tc.elevation {
							t.Fatalf("unit restart elevation = %q, want %q", item.Elevation, tc.elevation)
						}
					}
				}
				if !found {
					t.Fatalf("service owner plan missing RestartUnit: %+v", av.Plan.Items)
				}
				_, text := renderText(app, 140, 45)
				lower := strings.ToLower(text)
				for _, want := range []string{"restart service", string(tc.elevation), "demo.service"} {
					if !strings.Contains(lower, want) {
						t.Fatalf("service modal missing %q:\n%s", want, text)
					}
				}
			})
		}
	})

	t.Run("container main process warning", func(t *testing.T) {
		containerID := "2222222222222222222222222222222222222222222222222222222222222222"
		proc := actionTestProc(105, "container-main", actionTestOperatorUID)
		proc.ContainerID = containerID
		container := actionTestContainer(containerID, "web", proc.ID.PID)
		app := newActionTestApp(t, 140, 45, nil, nil, proc)
		actionInjectContainer(t, app, container, model.DockerModeRootless)
		actionOpenChoose(t, app)
		_, text := renderText(app, 140, 45)
		lower := strings.ToLower(text)
		if !strings.Contains(lower, "container main process") {
			t.Fatalf("container main process warning missing:\n%s", text)
		}
		if !strings.Contains(lower, "warning") {
			t.Fatalf("container main warning word missing:\n%s", text)
		}
	})

	t.Run("docker restart warning and 10s grace", func(t *testing.T) {
		containerID := "3333333333333333333333333333333333333333333333333333333333333333"
		proc := actionTestProc(106, "container-init", actionTestOperatorUID)
		proc.ContainerID = containerID
		container := actionTestContainer(containerID, "web", proc.ID.PID)
		app := newActionTestApp(t, 140, 45, nil, nil, proc)
		actionInjectContainer(t, app, container, model.DockerModeRootless)
		app.OpenContainer(containerID)
		actionOpenChoose(t, app)
		_, text := renderText(app, 140, 45)
		lower := strings.ToLower(text)
		for _, want := range []string{"restart container", "warning", "10s", "grace"} {
			if !strings.Contains(lower, want) {
				t.Fatalf("Docker restart modal missing %q:\n%s", want, text)
			}
		}
	})
}

func TestActionConfirmLocalReturnsActionExecuteEffectWithoutHelper(t *testing.T) {
	proc := actionTestProc(110, "local-proc", actionTestOperatorUID)
	launcher := access.NewFakeLauncher(access.FakeAllow)
	app := newActionTestApp(t, 120, 40, launcher, nil, proc)
	beforeSnap := app.snapshot
	actionOpenChoose(t, app)
	effects := pressKey(app, KeyEnter)
	if hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("Enter in choose phase must not execute: %#v", effects)
	}
	effects = pressKey(app, KeyEnter)
	eff, ok := findEffect[ActionExecuteEffect](effects)
	if !ok {
		t.Fatalf("local confirm did not emit ActionExecuteEffect: %#v", effects)
	}
	opens, suspends, _ := launcher.Counts()
	if opens != 0 || suspends != 0 {
		t.Fatalf("local action invoked launcher: opens=%d suspends=%d", opens, suspends)
	}
	av := app.Action()
	if av.Phase != ActionRunning || av.Generation != eff.Generation {
		t.Fatalf("running action state = %+v effect=%+v", av, eff)
	}
	if av.Request.Elevation != model.ActionElevationLocal || av.Request.Kind != model.ActionSignalProcess ||
		av.Request.Process == nil || av.Request.Process.Process != proc.ID ||
		av.Request.Process.UID != proc.UID || av.Request.Process.Signal != model.SignalTERM {
		t.Fatalf("local request = %+v", av.Request)
	}
	req, client, gen, ok := app.TakeActionExecution()
	if !ok || client != nil || gen != eff.Generation || req.Kind != model.ActionSignalProcess {
		t.Fatalf("take = req=%+v client=%v gen=%d ok=%v", req, client, gen, ok)
	}
	if _, _, _, ok := app.TakeActionExecution(); ok {
		t.Fatal("TakeActionExecution returned the same execution twice")
	}
	if app.snapshot.Processes[0].ID != beforeSnap.Processes[0].ID {
		t.Fatal("confirm locally mutated snapshot")
	}
}

func TestActionConfirmHelperOpensExactActionScopeAndUsesSuspend(t *testing.T) {
	t.Run("success pins request and suspends", func(t *testing.T) {
		proc := actionTestProc(120, "helper-proc", 2000)
		launcher := newActionRecordingLauncher(access.FakeAllow)
		suspends, resumes := 0, 0
		snap := testSnapshot(proc)
		app := NewApp(AppOptions{
			Width: 120, Height: 40, Theme: DefaultTheme(), Now: testClock, Hostname: "debian13",
			InitialSnapshot: &snap, Launcher: launcher, OperatorUID: actionTestOperatorUID,
			Suspend: func() func() {
				suspends++
				return func() { resumes++ }
			},
		})
		actionReachConfirm(t, app)
		effects := pressKey(app, KeyEnter)
		eff, ok := findEffect[ActionExecuteEffect](effects)
		if !ok {
			t.Fatalf("helper confirm did not emit ActionExecuteEffect: %#v", effects)
		}
		if suspends != 1 || resumes != 1 {
			t.Fatalf("suspend/resume = %d/%d, want 1/1", suspends, resumes)
		}
		reqs := launcher.recorded()
		if len(reqs) != 1 {
			t.Fatalf("launcher opens = %d, want 1", len(reqs))
		}
		scope := reqs[0]
		if scope.Kind != access.ScopeAction || scope.Action == nil {
			t.Fatalf("scope = %+v, want ScopeAction with pinned action", scope)
		}
		if err := scope.Action.ValidateHelper(); err != nil {
			t.Fatalf("pinned helper action invalid: %v", err)
		}
		if scope.Action.Process == nil || scope.Action.Process.Process != proc.ID ||
			scope.Action.Process.UID != 2000 || scope.Action.Process.Signal != model.SignalTERM {
			t.Fatalf("pinned action request = %+v", scope.Action)
		}
		av := app.Action()
		if av.Phase != ActionRunning || av.Client == nil || av.Generation != eff.Generation {
			t.Fatalf("helper running action state = %+v", av)
		}
		if _, err := access.DecodeScopeRequest(mustJSON(t, scope)); err != nil {
			t.Fatalf("wire scope invalid: %v", err)
		}
		req, client, gen, ok := app.TakeActionExecution()
		if !ok || client != av.Client || gen != eff.Generation || req.Elevation != model.ActionElevationHelper {
			t.Fatalf("take helper = req=%+v client=%v gen=%d ok=%v", req, client, gen, ok)
		}
		app.Close()
		assertClientClosed(t, client)
	})

	t.Run("failure sets ActionFailed and no effect", func(t *testing.T) {
		proc := actionTestProc(121, "denied-proc", 2000)
		launcher := newActionRecordingLauncher(access.FakeDeny)
		app := newActionTestApp(t, 120, 40, launcher, nil, proc)
		actionReachConfirm(t, app)
		effects := pressKey(app, KeyEnter)
		if hasEffect[ActionExecuteEffect](effects) {
			t.Fatalf("failed helper open returned execute effect: %#v", effects)
		}
		av := app.Action()
		if av.Phase != ActionFailed || av.Error == "" || av.Client != nil {
			t.Fatalf("helper failure state = %+v", av)
		}
		_, text := renderText(app, 120, 40)
		if !strings.Contains(strings.ToLower(text), "denied") {
			t.Fatalf("helper failure not rendered:\n%s", text)
		}
	})

	t.Run("missing launcher shows helper unavailable", func(t *testing.T) {
		proc := actionTestProc(122, "unavailable-proc", 2000)
		app := newActionTestApp(t, 120, 40, nil, nil, proc)
		actionOpenChoose(t, app)
		_, text := renderText(app, 120, 40)
		if !strings.Contains(strings.ToLower(text), "helper unavailable") {
			t.Fatalf("helper unavailable label missing:\n%s", text)
		}
		pressKey(app, KeyEnter)
		effects := pressKey(app, KeyEnter)
		if hasEffect[ActionExecuteEffect](effects) {
			t.Fatalf("missing launcher returned execute effect: %#v", effects)
		}
		av := app.Action()
		if av.Phase != ActionFailed || !strings.Contains(strings.ToLower(av.Error), "helper unavailable") {
			t.Fatalf("missing launcher state = %+v", av)
		}
	})
}

func TestActionSigkillRequiresSecondConfirmation(t *testing.T) {
	proc := actionTestProc(130, "killme", actionTestOperatorUID)
	app := newActionTestApp(t, 120, 40, nil, nil, proc)
	actionOpenChoose(t, app)
	pressKey(app, KeyRight)
	pressKey(app, KeyRight)
	pressKey(app, KeyRight)
	if got := app.Action().SignalIndex; got != 3 {
		t.Fatalf("signal index = %d, want 3 (KILL)", got)
	}
	pressKey(app, KeyEnter)
	if got := app.Action(); got.Phase != ActionConfirm || got.Request.Process == nil || got.Request.Process.Signal != model.SignalKILL {
		t.Fatalf("KILL confirmation state = %+v", got)
	}
	effects := pressKey(app, KeyEnter)
	if hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("first KILL confirm returned execute effect: %#v", effects)
	}
	if got := app.Action().Phase; got != ActionKillConfirm {
		t.Fatalf("phase after first KILL confirm = %v, want ActionKillConfirm", got)
	}
	effects = pressKey(app, KeyEsc)
	if hasEffect[ActionExecuteEffect](effects) || app.Action().Open {
		t.Fatalf("Esc from ActionKillConfirm did not back out cleanly: effects=%#v action=%+v", effects, app.Action())
	}

	app = newActionTestApp(t, 120, 40, nil, nil, proc)
	actionOpenChoose(t, app)
	pressKey(app, KeyRight)
	pressKey(app, KeyRight)
	pressKey(app, KeyRight)
	pressKey(app, KeyEnter) // choose -> confirm
	pressKey(app, KeyEnter) // first confirm -> ActionKillConfirm
	effects = pressKey(app, KeyEnter)
	if !hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("second KILL confirm did not emit ActionExecuteEffect: %#v", effects)
	}
	if got := app.Action(); got.Phase != ActionRunning || got.Request.Process == nil || got.Request.Process.Signal != model.SignalKILL {
		t.Fatalf("KILL running state = %+v", got)
	}
}

func TestActionCancelBeforeConfirmHasNoSideEffect(t *testing.T) {
	proc := actionTestProc(140, "cancel-proc", actionTestOperatorUID)
	launcher := access.NewFakeLauncher(access.FakeAllow)
	app := newActionTestApp(t, 120, 40, launcher, nil, proc)
	before := app.snapshot
	actionOpenChoose(t, app)
	effects := pressKey(app, KeyEsc)
	if hasEffect[ActionExecuteEffect](effects) || app.Action().Open {
		t.Fatalf("Esc in choose left action open/executed: effects=%#v action=%+v", effects, app.Action())
	}
	actionReachConfirm(t, app)
	effects = pressKey(app, KeyEsc)
	if hasEffect[ActionExecuteEffect](effects) || app.Action().Open {
		t.Fatalf("Esc in confirm left action open/executed: effects=%#v action=%+v", effects, app.Action())
	}
	opens, suspends, _ := launcher.Counts()
	if opens != 0 || suspends != 0 {
		t.Fatalf("cancel invoked launcher: opens=%d suspends=%d", opens, suspends)
	}
	if len(app.snapshot.Processes) != len(before.Processes) || app.snapshot.Processes[0].ID != before.Processes[0].ID {
		t.Fatal("cancel mutated snapshot")
	}
}

func TestActionModalBlocksNavigationWhileRunning(t *testing.T) {
	p1 := actionTestProc(150, "one", actionTestOperatorUID)
	p2 := actionTestProc(151, "two", actionTestOperatorUID)
	app := newActionTestApp(t, 120, 40, nil, nil, p1, p2)
	actionStartLocalRunning(t, app)
	selected := app.SelectedID()
	lens := app.Lens()
	for _, ev := range []Event{
		SpecialKey(KeyDown), SpecialKey(KeyUp), SpecialKey(KeyTab), SpecialKey(KeyEsc),
		KeyEvent{Key: KeyRune, Rune: '2'}, KeyEvent{Key: KeyRune, Rune: 'x'},
		SpecialKey(KeyEnter), KeyEvent{Key: KeyRune, Rune: 'y'},
	} {
		effects := app.Update(ev)
		if hasEffect[ViewEffect](effects) || hasEffect[TargetEffect](effects) || hasEffect[ActionExecuteEffect](effects) {
			t.Fatalf("key %#v emitted navigation/execute effect while running: %#v", ev, effects)
		}
		if hasEffect[RefreshEffect](effects) && len(effects) > 0 {
			t.Fatalf("key %#v emitted refresh while running: %#v", ev, effects)
		}
	}
	if app.SelectedID() != selected || app.Lens() != lens {
		t.Fatalf("navigation changed while running: selected=%v lens=%q", app.SelectedID(), app.Lens())
	}
	av := app.Action()
	if !av.Open || av.Phase != ActionRunning {
		t.Fatalf("running modal was not preserved: %+v", av)
	}
}

func TestActionUnmanagedConfigRejectsBadPathAndArgs(t *testing.T) {
	proc := actionTestProc(160, "unmanaged", actionTestOperatorUID)
	proc.Exe = measured("/usr/bin/unmanaged")
	app := newActionTestApp(t, 120, 40, access.NewFakeLauncher(access.FakeAllow), nil, proc)
	actionOpenChoose(t, app)
	// Plan order is signal then unmanaged restart.
	pressKey(app, KeyDown)
	if got := app.Action().Selected; got != 1 {
		t.Fatalf("selected action = %d, want unmanaged index 1", got)
	}
	_, selectedText := renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(selectedText), "unmanaged restart depends on operator-provided") {
		t.Fatalf("unmanaged warning missing while selected:\n%s", selectedText)
	}
	pressKey(app, KeyEnter)
	av := app.Action()
	if av.Phase != ActionConfigUnmanaged {
		t.Fatalf("phase = %v, want ActionConfigUnmanaged", av.Phase)
	}
	_, configText := renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(configText), "unmanaged restart depends on operator-provided") {
		t.Fatalf("unmanaged warning missing while configuring:\n%s", configText)
	}
	if av.UnmanagedExecutable != "/usr/bin/unmanaged" || av.UnmanagedDir == "" {
		t.Fatalf("unmanaged defaults = %q / %q", av.UnmanagedExecutable, av.UnmanagedDir)
	}

	// Relative executable is rejected without effects.
	app.action.UnmanagedExecutable = "relative/path"
	effects := pressKey(app, KeyEnter)
	if hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("bad executable emitted execute effect: %#v", effects)
	}
	av = app.Action()
	if av.Phase != ActionConfigUnmanaged || av.Error == "" {
		t.Fatalf("bad executable state = %+v", av)
	}

	// Shell metacharacter arguments are rejected without effects or shell use.
	pressKey(app, KeyTab) // dir field
	pressKey(app, KeyTab) // args field
	app.action.UnmanagedDir = "/tmp"
	app.action.UnmanagedExecutable = "/usr/bin/unmanaged"
	for _, ev := range runeEvents("--flag | nope") {
		app.Update(ev)
	}
	effects = pressKey(app, KeyEnter)
	if hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("bad args emitted execute effect: %#v", effects)
	}
	av = app.Action()
	if av.Phase != ActionConfigUnmanaged || av.Error == "" || strings.Contains(av.Error, "|") {
		t.Fatalf("bad args state = %+v", av)
	}

	// Valid quoted arguments parse without a shell and proceed to confirmation.
	app.action.UnmanagedArgs = "--flag 'two words'"
	pressKey(app, KeyEnter)
	av = app.Action()
	if av.Phase != ActionConfirm {
		t.Fatalf("valid unmanaged config phase = %v, want ActionConfirm (error=%q)", av.Phase, av.Error)
	}
	if av.Request.Kind != model.ActionRestartUnmanaged || av.Request.Unmanaged == nil ||
		av.Request.Unmanaged.Executable != "/usr/bin/unmanaged" ||
		av.Request.Unmanaged.Dir != "/tmp" ||
		len(av.Request.Unmanaged.Args) != 2 || av.Request.Unmanaged.Args[0] != "--flag" ||
		av.Request.Unmanaged.Args[1] != "two words" {
		t.Fatalf("unmanaged request = %+v", av.Request)
	}
	_, confirmText := renderText(app, 120, 40)
	if !strings.Contains(confirmText, "--flag") || !strings.Contains(confirmText, "two words") {
		t.Fatalf("unmanaged confirmation does not show parsed argv values:\n%s", confirmText)
	}
}

func TestActionUnmanagedCancelBeforeStopReturnsNoEffect(t *testing.T) {
	proc := actionTestProc(161, "unmanaged-cancel", actionTestOperatorUID)
	proc.Exe = measured("/usr/bin/unmanaged")
	app := newActionTestApp(t, 120, 40, access.NewFakeLauncher(access.FakeAllow), nil, proc)
	before := app.snapshot
	actionOpenChoose(t, app)
	pressKey(app, KeyDown)
	pressKey(app, KeyEnter)
	if app.Action().Phase != ActionConfigUnmanaged {
		t.Fatalf("did not enter unmanaged config: %+v", app.Action())
	}
	for _, ev := range runeEvents(" extra") {
		effects := app.Update(ev)
		if hasEffect[ActionExecuteEffect](effects) {
			t.Fatalf("typing emitted execute effect: %#v", effects)
		}
	}
	effects := pressKey(app, KeyEsc)
	if hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("cancel emitted execute effect: %#v", effects)
	}
	if app.Action().Open || app.Action().Phase != ActionClosed {
		t.Fatalf("cancel did not close action modal: %+v", app.Action())
	}
	if len(app.snapshot.Processes) != len(before.Processes) || app.snapshot.Processes[0].ID != before.Processes[0].ID {
		t.Fatal("unmanaged cancel mutated snapshot")
	}
}

func TestActionResultRendersAcceptedStillPresentExitedAndSuccessor(t *testing.T) {
	proc := actionTestProc(170, "presence-proc", actionTestOperatorUID)
	successor := procID(999)
	cases := []struct {
		name     string
		presence model.ProcessPresence
		want     []string
	}{
		{
			name:     "still present",
			presence: model.ProcessPresence{State: model.Measured, ObservedAt: testTime, Present: &proc.ID},
			want:     []string{"accepted", "still present"},
		},
		{
			name:     "exited",
			presence: model.ProcessPresence{State: model.Measured, ObservedAt: testTime},
			want:     []string{"accepted", "exited"},
		},
		{
			name:     "successor",
			presence: model.ProcessPresence{State: model.Measured, ObservedAt: testTime, Present: &successor},
			want:     []string{"accepted", "exited", "successor"},
		},
		{
			name:     "incomplete",
			presence: model.ProcessPresence{State: model.Incomplete, Reason: "not observed", ObservedAt: testTime},
			want:     []string{"incomplete", "not observed"},
		},
		{
			name:     "denied",
			presence: model.ProcessPresence{State: model.Denied, Reason: "permission denied", ObservedAt: testTime},
			want:     []string{"denied", "permission denied"},
		},
		{
			name:     "unavailable",
			presence: model.ProcessPresence{State: model.Unavailable, Reason: "source unavailable", ObservedAt: testTime},
			want:     []string{"unavailable"},
		},
		{
			name:     "stale",
			presence: model.ProcessPresence{State: model.Stale, Reason: "older sample", ObservedAt: testTime},
			want:     []string{"stale"},
		},
		{
			name:     "exited state",
			presence: model.ProcessPresence{State: model.Exited, Reason: "process exited", ObservedAt: testTime},
			want:     []string{"exited"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newActionTestApp(t, 140, 45, nil, nil, proc)
			_, gen := actionStartLocalRunning(t, app)
			res := validActionResult(model.ActionSignalProcess, tc.presence)
			effects := app.Update(ActionResultEvent{Generation: gen, Result: res})
			av := app.Action()
			if av.Phase != ActionResult {
				t.Fatalf("phase = %v, want ActionResult; effects=%#v", av.Phase, effects)
			}
			if av.Result.Kind != model.ActionSignalProcess || av.Result.Accepted != true {
				t.Fatalf("result = %+v", av.Result)
			}
			_, text := renderText(app, 140, 45)
			lower := strings.ToLower(text)
			for _, want := range tc.want {
				if !strings.Contains(lower, want) {
					t.Fatalf("rendered result missing %q:\n%s", want, text)
				}
			}
		})
	}
}

func TestActionResultRendersRestartAcceptedReplacementNotObserved(t *testing.T) {
	t.Run("accepted restart replacement not observed", func(t *testing.T) {
		proc := actionTestProc(180, "restart-proc", actionTestOperatorUID)
		proc.Unit = model.UnitMembership{
			State: model.Measured, Unit: "demo.service", UnitType: "service",
			Relationship: model.UnitRelationshipOwner, MainPID: proc.ID.PID,
			Source: model.UnitSourceSystemd, Manager: model.UnitManagerUser,
		}
		app := newActionTestApp(t, 140, 45, nil, nil, proc)
		actionOpenChoose(t, app)
		pressKey(app, KeyDown) // Restart service
		pressKey(app, KeyEnter)
		if app.Action().Request.Kind != model.ActionRestartUnit {
			t.Fatalf("request kind = %q, want restart unit", app.Action().Request.Kind)
		}
		effects := pressKey(app, KeyEnter)
		eff, ok := findEffect[ActionExecuteEffect](effects)
		if !ok {
			t.Fatalf("restart confirm did not emit effect: %#v", effects)
		}
		app.Update(ActionResultEvent{Generation: eff.Generation, Result: model.ActionResult{
			Kind:       model.ActionRestartUnit,
			State:      model.Measured,
			Accepted:   true,
			ObservedAt: testTime,
			Presence:   model.ProcessPresence{State: model.Measured, ObservedAt: testTime},
		}})
		_, text := renderText(app, 140, 45)
		lower := strings.ToLower(text)
		for _, want := range []string{"accepted", "replacement not observed"} {
			if !strings.Contains(lower, want) {
				t.Fatalf("restart result missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("typed failure labels", func(t *testing.T) {
		proc := actionTestProc(181, "failure-proc", actionTestOperatorUID)
		for _, tc := range []struct {
			state model.DataState
			want  string
		}{
			{model.Denied, "denied"},
			{model.Unavailable, "unavailable"},
			{model.Incomplete, "incomplete"},
			{model.Exited, "exited"},
			{model.Stale, "stale"},
		} {
			t.Run(string(tc.state), func(t *testing.T) {
				app := newActionTestApp(t, 140, 45, nil, nil, proc)
				_, gen := actionStartLocalRunning(t, app)
				res := model.ActionResult{
					Kind:       model.ActionSignalProcess,
					State:      tc.state,
					Reason:     "typed reason",
					Accepted:   false,
					ObservedAt: testTime,
					Presence:   model.ProcessPresence{State: model.Incomplete, Reason: "not observed", ObservedAt: testTime},
				}
				app.Update(ActionResultEvent{Generation: gen, Result: res})
				_, text := renderText(app, 140, 45)
				lower := strings.ToLower(text)
				if !strings.Contains(lower, tc.want) || !strings.Contains(lower, "typed failure") {
					t.Fatalf("typed failure render missing %q:\n%s", tc.want, text)
				}
			})
		}
	})

	t.Run("event error failure label", func(t *testing.T) {
		proc := actionTestProc(182, "error-proc", actionTestOperatorUID)
		app := newActionTestApp(t, 140, 45, nil, nil, proc)
		_, gen := actionStartLocalRunning(t, app)
		effects := app.Update(ActionResultEvent{
			Generation: gen,
			Err:        &access.RemoteError{Code: access.CodeOutOfScope, Message: "out of scope"},
		})
		av := app.Action()
		if av.Phase != ActionFailed || av.Error == "" {
			t.Fatalf("error result state = %+v", av)
		}
		_, text := renderText(app, 140, 45)
		lower := strings.ToLower(text)
		if !strings.Contains(lower, "denied") && !strings.Contains(lower, "failed") {
			t.Fatalf("error result not rendered:\n%s", text)
		}
		_ = effects
	})
}

func TestActionStaleResultIgnored(t *testing.T) {
	proc := actionTestProc(190, "stale-proc", actionTestOperatorUID)
	app := newActionTestApp(t, 140, 45, nil, nil, proc)
	_, gen := actionStartLocalRunning(t, app)
	beforeSnap := app.snapshot
	effects := app.Update(ActionResultEvent{
		Generation: gen + 1,
		Result:     validActionResult(model.ActionSignalProcess, model.ProcessPresence{State: model.Measured, ObservedAt: testTime}),
	})
	if len(effects) != 0 {
		t.Fatalf("stale generation emitted effects: %#v", effects)
	}
	av := app.Action()
	if !av.Open || av.Phase != ActionRunning || av.Generation != gen || av.Result.Kind != "" {
		t.Fatalf("stale generation changed action state: %+v", av)
	}
	if len(app.snapshot.Processes) != len(beforeSnap.Processes) || !app.snapshot.ObservedAt.Equal(beforeSnap.ObservedAt) {
		t.Fatal("stale result mutated snapshot")
	}
}

func TestActionNeverMutatesSnapshotsDirectly(t *testing.T) {
	proc := actionTestProc(200, "snapshot-proc", actionTestOperatorUID)
	app := newActionTestApp(t, 140, 45, nil, nil, proc)
	actionInjectContainer(t, app, actionTestContainer(
		"4444444444444444444444444444444444444444444444444444444444444444", "web", 0), model.DockerModeRootless)
	injectSockets(app, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime}, nil, model.RateSnapshot{State: model.Measured, ObservedAt: testTime})
	beforeSnap := app.snapshot
	beforeSockets := app.sockets
	beforeContainers := app.containers

	actionOpenChoose(t, app)
	pressKey(app, KeyEnter)
	effects := pressKey(app, KeyEnter)
	if !hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("confirm missing execute effect: %#v", effects)
	}
	for _, eff := range effects {
		if _, ok := eff.(ActionExecuteEffect); !ok {
			t.Fatalf("confirm returned non-action effect: %#v", effects)
		}
	}
	if len(app.snapshot.Processes) != len(beforeSnap.Processes) || !app.snapshot.ObservedAt.Equal(beforeSnap.ObservedAt) {
		t.Fatal("confirm mutated process snapshot")
	}
	if len(app.sockets.Sockets) != len(beforeSockets.Sockets) || !app.sockets.ObservedAt.Equal(beforeSockets.ObservedAt) {
		t.Fatal("confirm mutated socket snapshot")
	}
	if len(app.containers.Containers) != len(beforeContainers.Containers) || !app.containers.ObservedAt.Equal(beforeContainers.ObservedAt) {
		t.Fatal("confirm mutated container snapshot")
	}

	effects = app.Update(ActionResultEvent{
		Generation: app.Action().Generation,
		Result:     validActionResult(model.ActionSignalProcess, model.ProcessPresence{State: model.Measured, ObservedAt: testTime}),
	})
	if len(effects) == 0 {
		t.Fatal("result did not request refresh effects")
	}
	scopes := map[collector.Scope]bool{}
	for _, eff := range effects {
		re, ok := eff.(RefreshEffect)
		if !ok {
			t.Fatalf("result effect is not a refresh: %#v", eff)
		}
		scopes[re.Scope] = true
	}
	for _, scope := range []collector.Scope{collector.ScopeList, collector.ScopeDetail, collector.ScopeSockets, collector.ScopeContainer} {
		if !scopes[scope] {
			t.Fatalf("result refresh effects missing scope %q: %#v", scope, effects)
		}
	}
	if len(app.snapshot.Processes) != len(beforeSnap.Processes) || !app.snapshot.ObservedAt.Equal(beforeSnap.ObservedAt) {
		t.Fatal("result directly mutated process snapshot")
	}
	if len(app.sockets.Sockets) != len(beforeSockets.Sockets) || !app.sockets.ObservedAt.Equal(beforeSockets.ObservedAt) {
		t.Fatal("result directly mutated socket snapshot")
	}
	if len(app.containers.Containers) != len(beforeContainers.Containers) || !app.containers.ObservedAt.Equal(beforeContainers.ObservedAt) {
		t.Fatal("result directly mutated container snapshot")
	}
}

func TestActionSanitizesUntrustedLabelsAndCommandDisplay(t *testing.T) {
	control := "\x1b[31m\u202e\n"
	proc := actionTestProc(210, "name"+control, actionTestOperatorUID)
	proc.Exe = measured("/usr/bin/name" + control)
	proc.Unit = model.UnitMembership{
		State: model.Measured, Unit: "unit" + "\u202e" + ".service", UnitType: "service",
		Relationship: model.UnitRelationshipOwner, MainPID: proc.ID.PID,
		Source: model.UnitSourceSystemd, Manager: model.UnitManagerUser,
	}
	containerID := "5555555555555555555555555555555555555555555555555555555555555555"
	proc.ContainerID = containerID
	container := actionTestContainer(containerID, "cname"+control, proc.ID.PID)
	app := newActionTestApp(t, 140, 45, nil, nil, proc)
	actionInjectContainer(t, app, container, model.DockerModeRootless)

	actionOpenChoose(t, app)
	s, text := renderText(app, 140, 45)
	assertAllCellsSafe(t, s, "action choose")
	if !strings.Contains(text, `\x1b`) || !strings.Contains(text, `\u202e`) {
		t.Fatalf("untrusted labels were not visibly escaped:\n%s", text)
	}

	// Container overlay also sanitizes untrusted container names/labels.
	app.OpenContainer(containerID)
	actionOpenChoose(t, app)
	s, text = renderText(app, 140, 45)
	assertAllCellsSafe(t, s, "action container overlay")
	if !strings.Contains(text, `\x1b`) || !strings.Contains(text, `\u202e`) {
		t.Fatalf("container labels were not visibly escaped:\n%s", text)
	}

	// Typed unmanaged command fields are rendered through the sanitizer too.
	plain := actionTestProc(211, "plain", actionTestOperatorUID)
	plain.Exe = measured("/usr/bin/plain")
	cmdApp := newActionTestApp(t, 140, 45, nil, nil, plain)
	actionOpenChoose(t, cmdApp)
	pressKey(cmdApp, KeyDown)
	pressKey(cmdApp, KeyEnter) // unmanaged config
	if cmdApp.Action().Phase != ActionConfigUnmanaged {
		t.Fatalf("phase = %v, want ActionConfigUnmanaged", cmdApp.Action().Phase)
	}
	cmdApp.action.UnmanagedExecutable = "/bin/echo" + control
	cmdApp.action.UnmanagedDir = "/tmp" + control
	cmdApp.action.UnmanagedArgs = "arg" + control + " 'two words'"
	s, text = renderText(cmdApp, 140, 45)
	assertAllCellsSafe(t, s, "action unmanaged config")
	if !strings.Contains(text, `\x1b`) || !strings.Contains(text, `\u202e`) {
		t.Fatalf("typed command display not sanitized:\n%s", text)
	}
}

func TestActionCloseAllClosesHelperClientAndQuitClosesAction(t *testing.T) {
	t.Run("closeAll closes helper action client", func(t *testing.T) {
		proc := actionTestProc(220, "helper-close", 2000)
		launcher := newActionRecordingLauncher(access.FakeAllow)
		app := newActionTestApp(t, 120, 40, launcher, nil, proc)
		actionReachConfirm(t, app)
		effects := pressKey(app, KeyEnter)
		if !hasEffect[ActionExecuteEffect](effects) {
			t.Fatalf("helper confirm missing effect: %#v", effects)
		}
		client := app.Action().Client
		if client == nil {
			t.Fatal("helper action missing client")
		}
		app.closeAll("test")
		if app.Action().Open || app.Action().Client != nil {
			t.Fatalf("closeAll did not close action: %+v", app.Action())
		}
		assertClientClosed(t, client)
	})

	t.Run("quit key closes action and client", func(t *testing.T) {
		proc := actionTestProc(221, "helper-quit", 2000)
		launcher := newActionRecordingLauncher(access.FakeAllow)
		app := newActionTestApp(t, 120, 40, launcher, nil, proc)
		actionReachConfirm(t, app)
		effects := pressKey(app, KeyEnter)
		if !hasEffect[ActionExecuteEffect](effects) {
			t.Fatalf("helper confirm missing effect: %#v", effects)
		}
		client := app.Action().Client
		effects = pressRune(app, 'q')
		if !hasEffect[QuitEffect](effects) {
			t.Fatalf("q in action modal did not quit: %#v", effects)
		}
		if app.Action().Open || app.Action().Phase != ActionClosed || app.Action().Client != nil {
			t.Fatalf("quit did not close action: %+v", app.Action())
		}
		assertClientClosed(t, client)
	})

	t.Run("ctrl-c closes local action", func(t *testing.T) {
		proc := actionTestProc(222, "local-quit", actionTestOperatorUID)
		app := newActionTestApp(t, 120, 40, nil, nil, proc)
		actionOpenChoose(t, app)
		effects := pressKey(app, KeyCtrlC)
		if !hasEffect[QuitEffect](effects) {
			t.Fatalf("Ctrl-C did not quit: %#v", effects)
		}
		if app.Action().Open || app.Action().Phase != ActionClosed {
			t.Fatalf("Ctrl-C did not close action: %+v", app.Action())
		}
	})
}

func TestActionWatchExecutesLocalActionAndReturnsTypedResult(t *testing.T) {
	clk := newWatchClock()
	proc := actionTestProc(230, "watch-proc", actionTestOperatorUID)
	exec := &actionFakeExecutor{}
	src := &watchSource{snapFn: func(ctx context.Context, call int) model.ProcessSnapshot {
		return testSnapshot(proc)
	}}
	scr := newFakeScreen(140, 45)
	theme := DefaultTheme()
	cancel, done := startWatchedRun(t, scr, Deps{
		Source: src, Clock: clk, Now: clk.Now, Hostname: "debian13", Theme: &theme,
		Actions: exec,
	})
	defer stopWatchedRun(t, cancel, done)
	waitScreen(t, scr, "initial watch proc", func(s string) bool { return strings.Contains(s, "watch-proc") })
	scr.events <- tcell.NewEventKey(tcell.KeyRune, "x", tcell.ModNone)
	waitScreen(t, scr, "action choose", func(s string) bool { return strings.Contains(s, "Action") && strings.Contains(s, "Stop process") })
	scr.events <- tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone)
	waitScreen(t, scr, "action confirm", func(s string) bool { return strings.Contains(s, "Action confirmation") })
	scr.events <- tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone)
	text := waitScreen(t, scr, "action result", func(s string) bool {
		return strings.Contains(s, "Action result") && strings.Contains(s, "Original process: exited")
	})
	if exec.calls.Load() != 1 {
		t.Fatalf("executor calls = %d, want 1; text:\n%s", exec.calls.Load(), text)
	}
	exec.mu.Lock()
	reqs := append([]model.ActionRequest(nil), exec.requests...)
	exec.mu.Unlock()
	if len(reqs) != 1 || reqs[0].Kind != model.ActionSignalProcess || reqs[0].Process == nil ||
		reqs[0].Process.Process != proc.ID {
		t.Fatalf("executed requests = %+v", reqs)
	}
	if strings.ContainsAny(text, "\x1b") {
		t.Fatalf("raw escape in rendered watch screen")
	}
}

func TestActionWatchNilExecutorReturnsTypedFailure(t *testing.T) {
	clk := newWatchClock()
	proc := actionTestProc(231, "nil-exec-proc", actionTestOperatorUID)
	src := &watchSource{snapFn: func(ctx context.Context, call int) model.ProcessSnapshot {
		return testSnapshot(proc)
	}}
	scr := newFakeScreen(140, 45)
	theme := DefaultTheme()
	cancel, done := startWatchedRun(t, scr, Deps{
		Source: src, Clock: clk, Now: clk.Now, Hostname: "debian13", Theme: &theme,
		Actions: nil,
	})
	defer stopWatchedRun(t, cancel, done)
	waitScreen(t, scr, "initial nil exec", func(s string) bool { return strings.Contains(s, "nil-exec-proc") })
	scr.events <- tcell.NewEventKey(tcell.KeyRune, "x", tcell.ModNone)
	waitScreen(t, scr, "action choose", func(s string) bool { return strings.Contains(s, "Stop process") })
	scr.events <- tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone)
	waitScreen(t, scr, "action confirm", func(s string) bool { return strings.Contains(s, "Action confirmation") })
	scr.events <- tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone)
	text := waitScreen(t, scr, "nil executor failure result", func(s string) bool {
		lower := strings.ToLower(s)
		return strings.Contains(lower, "action result") && strings.Contains(lower, "unavailable") &&
			strings.Contains(lower, "action executor unavailable")
	})
	if strings.Contains(text, "accepted: yes") {
		t.Fatalf("nil executor pretended success:\n%s", text)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestActionProcessLensContainerRestartPlan(t *testing.T) {
	containerID := "6666666666666666666666666666666666666666666666666666666666666666"
	proc := actionTestProc(240, "container-init", actionTestOperatorUID)
	proc.ContainerID = containerID
	container := actionTestContainer(containerID, "web", proc.ID.PID)
	app := newActionTestApp(t, 140, 45, access.NewFakeLauncher(access.FakeAllow), nil, proc)
	actionInjectContainer(t, app, container, model.DockerModeRootless)
	av := actionOpenChoose(t, app)
	found := false
	for _, item := range av.Plan.Items {
		if item.Kind == model.ActionRestartContainer {
			found = true
			if item.Elevation != model.ActionElevationLocal {
				t.Fatalf("rootless container elevation = %q, want local", item.Elevation)
			}
		}
	}
	if !found {
		t.Fatalf("process-lens complete container scope missing RestartContainer item: %+v", av.Plan)
	}
	for _, unavailable := range av.Plan.Unavailable {
		if unavailable.Kind == model.ActionRestartContainer && unavailable.Reason == "complete container target required" {
			t.Fatalf("process-lens plan kept misleading container unavailable row: %+v", av.Plan.Unavailable)
		}
	}
	_, text := renderText(app, 140, 45)
	lower := strings.ToLower(text)
	if strings.Contains(lower, "10s") || strings.Contains(lower, "grace") {
		t.Fatalf("process-lens Docker warning shown before selecting container restart:\n%s", text)
	}

	// Select Restart container (item 2 after Stop process) and confirm locally.
	pressKey(app, KeyDown)
	if got := app.Action().Selected; got != 1 {
		t.Fatalf("selected item = %d, want container restart index 1", got)
	}
	_, text = renderText(app, 140, 45)
	lower = strings.ToLower(text)
	if !strings.Contains(lower, "10s") || !strings.Contains(lower, "grace") {
		t.Fatalf("process-lens complete container plan missing Docker warning after selection:\n%s", text)
	}
	pressKey(app, KeyEnter)
	req := app.Action().Request
	if app.Action().Phase != ActionConfirm || req.Kind != model.ActionRestartContainer ||
		req.Elevation != model.ActionElevationLocal || req.Container == nil {
		t.Fatalf("container confirm state = %+v", app.Action())
	}
	if req.Container.ContainerID != containerID ||
		req.Container.EngineSocket != "/run/user/1000/docker.sock" ||
		req.Container.InitProcess == nil || *req.Container.InitProcess != proc.ID ||
		req.Container.CgroupID != container.CgroupID || req.Container.NetNSInode != container.NetNSInode ||
		!req.Container.StartedAt.Equal(container.StartedAt) {
		t.Fatalf("pinned container target = %+v", req.Container)
	}
	effects := pressKey(app, KeyEnter)
	if !hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("local container confirm did not emit execute effect: %#v", effects)
	}

	// System Docker mode uses helper elevation.
	sysApp := newActionTestApp(t, 140, 45, access.NewFakeLauncher(access.FakeAllow), nil, proc)
	actionInjectContainer(t, sysApp, container, model.DockerModeSystem)
	sysAv := actionOpenChoose(t, sysApp)
	found = false
	for _, item := range sysAv.Plan.Items {
		if item.Kind == model.ActionRestartContainer {
			found = true
			if item.Elevation != model.ActionElevationHelper {
				t.Fatalf("system container elevation = %q, want helper", item.Elevation)
			}
		}
	}
	if !found {
		t.Fatalf("system-mode container restart missing: %+v", sysAv.Plan)
	}
}

func TestActionProcessLensIncompleteContainerScopeSuppressed(t *testing.T) {
	containerID := "7777777777777777777777777777777777777777777777777777777777777777"
	proc := actionTestProc(241, "incomplete-container-init", actionTestOperatorUID)
	proc.ContainerID = containerID
	container := actionTestContainer(containerID, "web", proc.ID.PID)
	container.CgroupID = 0 // incomplete scope: must not guess identity fields
	app := newActionTestApp(t, 140, 45, nil, nil, proc)
	actionInjectContainer(t, app, container, model.DockerModeRootless)
	av := actionOpenChoose(t, app)
	for _, item := range av.Plan.Items {
		if item.Kind == model.ActionRestartContainer {
			t.Fatalf("incomplete container scope offered container restart: %+v", item)
		}
	}
	for _, unavailable := range av.Plan.Unavailable {
		if unavailable.Kind == model.ActionRestartContainer {
			t.Fatalf("process-lens incomplete scope kept misleading unavailable row: %+v", unavailable)
		}
	}
	hasSignal := false
	for _, item := range av.Plan.Items {
		if item.Kind == model.ActionSignalProcess {
			hasSignal = true
		}
	}
	if !hasSignal {
		t.Fatalf("signal action missing for process with incomplete container scope: %+v", av.Plan)
	}
	_, text := renderText(app, 140, 45)
	lower := strings.ToLower(text)
	if strings.Contains(lower, "complete container target required") {
		t.Fatalf("misleading container unavailable row rendered:\n%s", text)
	}
	if strings.Contains(lower, "container restart stops all processes") {
		t.Fatalf("misleading Docker restart warning rendered for incomplete scope:\n%s", text)
	}
}

func TestActionConfigAllowsRuneQAndCtrlCQuits(t *testing.T) {
	proc := actionTestProc(250, "q-proc", actionTestOperatorUID)
	proc.Exe = measured("/usr/bin/qemu")
	app := newActionTestApp(t, 140, 45, nil, nil, proc)
	actionOpenChoose(t, app)
	pressKey(app, KeyDown)
	pressKey(app, KeyEnter)
	if app.Action().Phase != ActionConfigUnmanaged {
		t.Fatalf("phase = %v, want ActionConfigUnmanaged", app.Action().Phase)
	}
	// Executable field accepts q instead of quitting.
	for _, r := range "qemu-arg" {
		effects := pressRune(app, r)
		if hasEffect[QuitEffect](effects) || hasEffect[ActionExecuteEffect](effects) {
			t.Fatalf("typing %q in executable field emitted quit/execute: %#v", r, effects)
		}
	}
	if !app.Action().Open || !strings.HasSuffix(app.Action().UnmanagedExecutable, "qemu-arg") {
		t.Fatalf("executable field after typing = %+v", app.Action())
	}
	// Arguments field also accepts q (for example --quiet).
	pressKey(app, KeyTab)
	pressKey(app, KeyTab)
	for _, r := range "--quiet" {
		effects := pressRune(app, r)
		if hasEffect[QuitEffect](effects) {
			t.Fatalf("typing %q in args field quit: %#v", r, effects)
		}
	}
	if app.Action().UnmanagedArgs != "--quiet" {
		t.Fatalf("args field = %q, want --quiet", app.Action().UnmanagedArgs)
	}
	_, text := renderText(app, 140, 45)
	if !strings.Contains(strings.ToLower(text), "ctrl-c quit") {
		t.Fatalf("config footer missing Ctrl-C quit:\n%s", text)
	}
	// Backspace/Delete still edit text fields.
	pressKey(app, KeyBackspace)
	if app.Action().UnmanagedArgs != "--quie" {
		t.Fatalf("Backspace edit = %q", app.Action().UnmanagedArgs)
	}
	pressKey(app, KeyDelete)
	if app.Action().UnmanagedArgs != "--qui" {
		t.Fatalf("Delete edit = %q", app.Action().UnmanagedArgs)
	}
	effects := pressKey(app, KeyCtrlC)
	if !hasEffect[QuitEffect](effects) || app.Action().Open {
		t.Fatalf("Ctrl-C did not quit/close config: effects=%#v action=%+v", effects, app.Action())
	}
}

func TestActionContainerMainProcessWithoutProcessContainerID(t *testing.T) {
	containerID := "8888888888888888888888888888888888888888888888888888888888888888"
	proc := actionTestProc(242, "container-init", actionTestOperatorUID)
	if proc.ContainerID != "" {
		t.Fatal("fixture process unexpectedly has ContainerID")
	}
	container := actionTestContainer(containerID, "web", proc.ID.PID)
	app := newActionTestApp(t, 140, 45, nil, nil, proc)
	actionInjectContainer(t, app, container, model.DockerModeRootless)
	av := actionOpenChoose(t, app)
	if item, ok := actionPlanItemForTest(av.Plan, model.ActionRestartUnmanaged); ok {
		t.Fatalf("container main process without Process.ContainerID offered unmanaged restart: %+v", item)
	}
	foundReason := false
	for _, unavailable := range av.Plan.Unavailable {
		if unavailable.Kind == model.ActionRestartUnmanaged && unavailable.Reason == "container main process" {
			foundReason = true
		}
	}
	if !foundReason {
		t.Fatalf("unmanaged unavailable reason missing: %+v", av.Plan.Unavailable)
	}
	_, text := renderText(app, 140, 45)
	if !strings.Contains(strings.ToLower(text), "container main process") {
		t.Fatalf("container main process warning missing:\n%s", text)
	}
}

func actionPlanItemForTest(plan action.Plan, kind model.ActionKind) (action.PlanItem, bool) {
	for _, item := range plan.Items {
		if item.Kind == kind {
			return item, true
		}
	}
	return action.PlanItem{}, false
}

func TestActionSystemContainerHelperResolvesUnprivilegedIdentity(t *testing.T) {
	containerID := "9999999999999999999999999999999999999999999999999999999999999999"
	proc := actionTestProc(243, "container-init", actionTestOperatorUID)
	proc.ContainerID = containerID
	container := actionTestContainer(containerID, "web", proc.ID.PID)
	container.CgroupID = 0
	container.NetNSInode = 0
	launcher := newActionRecordingLauncher(access.FakeAllow)
	app := newActionTestApp(t, 140, 45, launcher, nil, proc)
	actionInjectContainer(t, app, container, model.DockerModeSystem)
	av := actionOpenChoose(t, app)
	item, ok := actionPlanItemForTest(av.Plan, model.ActionRestartContainer)
	if !ok {
		t.Fatalf("system container restart missing for unprivileged partial target: %+v", av.Plan)
	}
	if item.Elevation != model.ActionElevationHelper {
		t.Fatalf("container elevation = %q, want helper", item.Elevation)
	}
	_, openText := renderText(app, 140, 45)
	if strings.Contains(strings.ToLower(openText), "10s") || strings.Contains(strings.ToLower(openText), "stop grace") {
		t.Fatalf("Docker restart warning shown while signal action selected:\n%s", openText)
	}
	for i, candidate := range av.Plan.Items {
		if candidate.Kind == model.ActionRestartContainer {
			for app.Action().Selected != i {
				pressKey(app, KeyDown)
			}
			break
		}
	}
	_, text := renderText(app, 140, 45)
	lower := strings.ToLower(text)
	for _, want := range []string{"10s", "grace", "helper"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("selected container restart modal missing %q:\n%s", want, text)
		}
	}
	pressKey(app, KeyEnter)
	av = app.Action()
	if av.Phase != ActionConfirm || av.Request.Kind != model.ActionRestartContainer ||
		av.Request.Container == nil || av.Request.Container.CgroupID != 0 || av.Request.Container.NetNSInode != 0 {
		t.Fatalf("container confirm state = %+v", av)
	}
	if err := av.Request.Validate(); err != nil {
		t.Fatalf("partial container request invalid: %v", err)
	}
	if err := av.Request.ValidateHelper(); err != nil {
		t.Fatalf("partial container helper request invalid: %v", err)
	}
	effects := pressKey(app, KeyEnter)
	if !hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("helper container confirm did not emit execute effect: %#v", effects)
	}
	reqs := launcher.recorded()
	if len(reqs) != 1 || reqs[0].Kind != access.ScopeAction || reqs[0].Action == nil ||
		reqs[0].Action.Kind != model.ActionRestartContainer || reqs[0].Action.Container == nil ||
		reqs[0].Action.Container.CgroupID != 0 || reqs[0].Action.Container.NetNSInode != 0 {
		t.Fatalf("helper container scope request = %+v", reqs)
	}
	if err := reqs[0].Action.ValidateHelper(); err != nil {
		t.Fatalf("helper container scope action invalid: %v", err)
	}

	t.Run("rootless partial identity stays unavailable", func(t *testing.T) {
		proc := actionTestProc(244, "rootless-init", actionTestOperatorUID)
		proc.ContainerID = containerID
		container := actionTestContainer(containerID, "rootless-web", proc.ID.PID)
		container.CgroupID = 0
		container.NetNSInode = 0
		app := newActionTestApp(t, 140, 45, nil, nil, proc)
		actionInjectContainer(t, app, container, model.DockerModeRootless)
		av := actionOpenChoose(t, app)
		if item, ok := actionPlanItemForTest(av.Plan, model.ActionRestartContainer); ok {
			t.Fatalf("rootless partial identity offered container restart: %+v", item)
		}
		_, text := renderText(app, 140, 45)
		if strings.Contains(strings.ToLower(text), "stop grace") {
			t.Fatalf("rootless partial identity showed Docker restart warning:\n%s", text)
		}
	})
}

func TestActionResultReplacementLabelsDistinguishUnmanagedOutcomes(t *testing.T) {
	proc := actionTestProc(250, "unmanaged-status", actionTestOperatorUID)
	original := proc.ID
	cases := []struct {
		name    string
		result  model.ActionResult
		want    []string
		notWant []string
	}{
		{
			name: "still present",
			result: model.ActionResult{
				Kind: model.ActionRestartUnmanaged, State: model.Measured,
				Reason:   "original still running; replacement not started",
				Accepted: true, Sent: true, ObservedAt: testTime,
				Presence: model.ProcessPresence{State: model.Measured, ObservedAt: testTime, Present: &original},
			},
			want:    []string{"replacement not started", "still present"},
			notWant: []string{"replacement not observed"},
		},
		{
			name: "launch failure",
			result: model.ActionResult{
				Kind: model.ActionRestartUnmanaged, State: model.Denied,
				Reason: "permission denied", Accepted: true, Sent: true, ObservedAt: testTime,
				Presence: model.ProcessPresence{State: model.Measured, ObservedAt: testTime},
			},
			want:    []string{"replacement not started", "denied"},
			notWant: []string{"replacement not observed"},
		},
		{
			name: "started identity unavailable",
			result: model.ActionResult{
				Kind: model.ActionRestartUnmanaged, State: model.Incomplete,
				Reason: "replacement identity unavailable", Accepted: true, Sent: true,
				Started: true, ObservedAt: testTime,
				Presence: model.ProcessPresence{State: model.Measured, ObservedAt: testTime},
			},
			want:    []string{"started", "identity unavailable"},
			notWant: []string{"replacement not started", "replacement not observed"},
		},
		{
			name: "accepted managed restart not observed",
			result: model.ActionResult{
				Kind: model.ActionRestartUnit, State: model.Incomplete,
				Reason: "replacement not yet observed", Accepted: true, ObservedAt: testTime,
				Presence: model.ProcessPresence{State: model.Measured, ObservedAt: testTime},
			},
			want:    []string{"replacement not observed", "replacement not yet observed"},
			notWant: []string{"replacement not started"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newActionTestApp(t, 140, 45, nil, nil, proc)
			_, gen := actionStartLocalRunning(t, app)
			app.Update(ActionResultEvent{Generation: gen, Result: tc.result})
			_, text := renderText(app, 140, 45)
			lower := strings.ToLower(text)
			for _, want := range tc.want {
				if !strings.Contains(lower, want) {
					t.Fatalf("result render missing %q:\n%s", want, text)
				}
			}
			for _, unwanted := range tc.notWant {
				if strings.Contains(lower, unwanted) {
					t.Fatalf("result render unexpectedly contains %q:\n%s", unwanted, text)
				}
			}
		})
	}
}

func TestActionHelperFailureMappingCategories(t *testing.T) {
	cases := []struct {
		name        string
		code        string
		message     string
		want        string
		notWant     string
		wantInError bool
	}{
		{
			name: "process already exited", code: access.CodeOutOfScope,
			message: "process already exited", want: "process already exited", notWant: "no longer valid",
		},
		{
			name: "process identity changed", code: access.CodeOutOfScope,
			message: "process identity changed", want: "identity changed", notWant: "no longer valid",
		},
		{
			name: "container init identity changed", code: access.CodeOutOfScope,
			message: "container init process mismatch", want: "container identity changed", notWant: "no longer valid",
		},
		{
			name: "engine socket identity changed", code: access.CodeOutOfScope,
			message: "engine socket identity changed", want: "engine socket identity changed", notWant: "no longer valid",
		},
		{
			name: "container identity missing", code: access.CodeOutOfScope,
			message: "container cgroup unavailable", want: "container identity unavailable", notWant: "no longer valid",
		},
		{
			name: "session expired", code: access.CodeSessionExpired,
			message: "session expired", want: "expired", notWant: "execution error",
		},
		{
			name: "untrusted message not echoed", code: access.CodeOutOfScope,
			message: "secret-argv-\x1b[31m", want: "no longer valid", notWant: "secret-argv",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			message, hint := actionErrorDetails(&access.RemoteError{Code: tc.code, Message: tc.message})
			if !strings.Contains(strings.ToLower(message), tc.want) {
				t.Fatalf("mapped message = %q, want substring %q", message, tc.want)
			}
			if tc.notWant != "" && strings.Contains(strings.ToLower(message), tc.notWant) {
				t.Fatalf("mapped message = %q, must not contain %q", message, tc.notWant)
			}
			if hint == "" {
				t.Fatal("mapped failure has empty hint")
			}
		})
	}

	t.Run("apply result maps exited, identity, expired, and untrusted failures", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			code string
			msg  string
			want string
		}{
			{"exited", access.CodeOutOfScope, "process already exited", "process already exited"},
			{"identity changed", access.CodeOutOfScope, "process identity changed", "identity changed"},
			{"container identity changed", access.CodeOutOfScope, "container init process mismatch", "container identity changed"},
			{"expired", access.CodeSessionExpired, "session expired", "expired"},
			{"untrusted message", access.CodeOutOfScope, "secret-argv-value", "no longer valid"},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				proc := actionTestProc(255, "mapped-failure", actionTestOperatorUID)
				app := newActionTestApp(t, 140, 45, nil, nil, proc)
				_, gen := actionStartLocalRunning(t, app)
				app.Update(ActionResultEvent{
					Generation: gen,
					Err:        &access.RemoteError{Code: tc.code, Message: tc.msg},
				})
				av := app.Action()
				echoed := tc.name == "untrusted message" && strings.Contains(av.Error, tc.msg)
				if av.Phase != ActionFailed || !strings.Contains(strings.ToLower(av.Error), tc.want) || echoed {
					t.Fatalf("failed action state = %+v, want error containing %q without untrusted message", av, tc.want)
				}
			})
		}
	})
}

func TestActionDigitSelectionDisambiguation(t *testing.T) {
	t.Run("multiple actions digits select actions", func(t *testing.T) {
		proc := actionTestProc(251, "digit-proc", actionTestOperatorUID)
		app := newActionTestApp(t, 140, 45, nil, nil, proc)
		av := actionOpenChoose(t, app)
		if len(av.Plan.Items) != 2 || av.Plan.Items[0].Kind != model.ActionSignalProcess ||
			av.Plan.Items[1].Kind != model.ActionRestartUnmanaged {
			t.Fatalf("plan items = %+v, want signal then unmanaged", av.Plan.Items)
		}
		pressRune(app, '2')
		av = app.Action()
		if av.Selected != 1 || av.SignalIndex != 0 {
			t.Fatalf("digit 2 selection = selected %d signal %d, want action 1 signal 0", av.Selected, av.SignalIndex)
		}
		pressRune(app, '4')
		av = app.Action()
		if av.Selected != 1 || av.SignalIndex != 0 {
			t.Fatalf("digit 4 unexpectedly changed signal while multiple actions exist: %+v", av)
		}
		pressKey(app, KeyUp)
		if app.Action().Selected != 0 {
			t.Fatalf("KeyUp did not return to signal action: %+v", app.Action())
		}
		pressKey(app, KeyRight)
		if app.Action().SignalIndex != 1 {
			t.Fatalf("Right did not cycle signal: %+v", app.Action())
		}
		pressRune(app, 's')
		if app.Action().SignalIndex != 2 {
			t.Fatalf("s did not cycle signal: %+v", app.Action())
		}
	})

	t.Run("single signal action digits select signal", func(t *testing.T) {
		proc := actionTestProc(252, "other-digit-proc", 2000)
		app := newActionTestApp(t, 140, 45, nil, nil, proc)
		av := actionOpenChoose(t, app)
		if len(av.Plan.Items) != 1 || av.Plan.Items[0].Kind != model.ActionSignalProcess {
			t.Fatalf("plan items = %+v, want single signal action", av.Plan.Items)
		}
		_, text := renderText(app, 140, 45)
		if !strings.Contains(text, "1-4 select") {
			t.Fatalf("single signal action hint missing digit range:\n%s", text)
		}
		pressRune(app, '2')
		if got := app.Action().SignalIndex; got != 1 {
			t.Fatalf("signal index after digit 2 = %d, want 1", got)
		}
		pressRune(app, '4')
		if got := app.Action().SignalIndex; got != 3 {
			t.Fatalf("signal index after digit 4 = %d, want 3", got)
		}
	})
}

func TestActionStaleTargetResultClosesResources(t *testing.T) {
	proc := actionTestProc(253, "stale-target-proc", 2000)
	launcher := newActionRecordingLauncher(access.FakeAllow)
	app := newActionTestApp(t, 140, 45, launcher, nil, proc)
	actionReachConfirm(t, app)
	effects := pressKey(app, KeyEnter)
	if !hasEffect[ActionExecuteEffect](effects) {
		t.Fatalf("helper confirm missing execute effect: %#v", effects)
	}
	av := app.Action()
	if av.Phase != ActionRunning || av.Client == nil {
		t.Fatalf("running state = %+v, want helper client attached", av)
	}
	client := av.Client
	gen := av.Generation
	app.selected = procID(999)
	effects = app.Update(ActionResultEvent{
		Generation: gen,
		Result:     validActionResult(model.ActionSignalProcess, model.ProcessPresence{State: model.Measured, ObservedAt: testTime}),
	})
	if len(effects) != 0 {
		t.Fatalf("stale target result emitted refresh effects: %#v", effects)
	}
	av = app.Action()
	if !av.Open || av.Phase != ActionFailed || av.Client != nil || av.Result.Kind != "" ||
		!strings.Contains(strings.ToLower(av.Error), "stale") {
		t.Fatalf("stale target state = %+v, want failed stale state with closed client", av)
	}
	assertClientClosed(t, client)
	pressKey(app, KeyEsc)
	if app.Action().Open || app.Action().Phase != ActionClosed {
		t.Fatalf("modal remained stuck after stale target failure: %+v", app.Action())
	}
}

func TestActionUnmanagedConfirmationShowsSanitizedParsedArgs(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "worker")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write executable fixture: %v", err)
	}
	proc := actionTestProc(254, "unmanaged-confirm", actionTestOperatorUID)
	proc.Exe = measured(exe)
	app := newActionTestApp(t, 140, 45, nil, nil, proc)
	actionOpenChoose(t, app)
	pressKey(app, KeyDown)
	pressKey(app, KeyEnter)
	if app.Action().Phase != ActionConfigUnmanaged {
		t.Fatalf("phase = %v, want unmanaged config", app.Action().Phase)
	}
	app.action.UnmanagedExecutable = exe
	app.action.UnmanagedDir = dir
	app.action.UnmanagedArgs = "--flag 'two words' bidi\u202e"
	pressKey(app, KeyEnter)
	if av := app.Action(); av.Phase != ActionConfirm {
		t.Fatalf("confirm phase = %v (error=%q), want ActionConfirm", av.Phase, av.Error)
	}
	if len(app.Action().Request.Unmanaged.Args) != 3 ||
		app.Action().Request.Unmanaged.Args[1] != "two words" {
		t.Fatalf("parsed argv = %+v", app.Action().Request.Unmanaged.Args)
	}
	s, text := renderText(app, 140, 45)
	assertAllCellsSafe(t, s, "action unmanaged confirmation")
	for _, want := range []string{"--flag", "two words", `\u202e`} {
		if !strings.Contains(text, want) {
			t.Fatalf("unmanaged confirmation missing %q:\n%s", want, text)
		}
	}
}
