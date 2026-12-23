package systemd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/mmgghh/process-manager/internal/model"
)

type restartFakeManager struct {
	unitPath    string
	unitErr     error
	mainPIDs    []int
	mainErr     error
	restartErr  error
	getCalls    int
	getPID      int
	mainCalls   int
	mainPaths   []string
	restart     int
	restartUnit string
	restartMode string
	closed      bool
}

func (m *restartFakeManager) GetUnitByPID(ctx context.Context, pid int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.getCalls++
	m.getPID = pid
	if m.unitErr != nil {
		return "", m.unitErr
	}
	return m.unitPath, nil
}

func (m *restartFakeManager) GetServiceMainPID(ctx context.Context, objectPath string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mainCalls++
	m.mainPaths = append(m.mainPaths, objectPath)
	if m.mainErr != nil {
		return 0, m.mainErr
	}
	if len(m.mainPIDs) == 0 {
		return 0, nil
	}
	idx := m.mainCalls - 1
	if idx >= len(m.mainPIDs) {
		idx = len(m.mainPIDs) - 1
	}
	return m.mainPIDs[idx], nil
}

func (m *restartFakeManager) RestartUnit(ctx context.Context, unit, mode string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.restart++
	m.restartUnit = unit
	m.restartMode = mode
	return m.restartErr
}

func (m *restartFakeManager) Close() error {
	m.closed = true
	return nil
}

type restartFakeFactory struct {
	system      *restartFakeManager
	user        *restartFakeManager
	systemErr   error
	userErr     error
	systemCalls int
	userCalls   int
}

func (f *restartFakeFactory) System(ctx context.Context) (dbusManager, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.systemCalls++
	if f.systemErr != nil {
		return nil, f.systemErr
	}
	return f.system, nil
}

func (f *restartFakeFactory) User(ctx context.Context) (dbusManager, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.userCalls++
	if f.userErr != nil {
		return nil, f.userErr
	}
	return f.user, nil
}

func restartTarget(manager model.UnitManager) model.UnitTarget {
	return model.UnitTarget{
		Manager: manager,
		Unit:    "demo.service",
		MainProcess: model.ProcessID{
			BootID:     "boot-1",
			PID:        4242,
			StartTicks: 99,
		},
	}
}

func newTestRestarter(factory managerFactory, manager model.UnitManager) *dbusRestarter {
	r := newRestarter(factory, manager)
	r.pollInterval = 5 * time.Millisecond
	r.observeTimeout = time.Second
	return r
}

const demoUnitPath = "/org/freedesktop/systemd1/unit/demo_2eservice"

func TestRestarterVerifiesUnitAndMainPIDBeforeRestart(t *testing.T) {
	cases := []struct {
		name      string
		unitPath  string
		mainPIDs  []int
		wantState model.DataState
	}{
		{
			name:      "mismatched unit",
			unitPath:  "/org/freedesktop/systemd1/unit/other_2eservice",
			mainPIDs:  []int{4242},
			wantState: model.Denied,
		},
		{
			name:      "mismatched main pid",
			unitPath:  demoUnitPath,
			mainPIDs:  []int{9999},
			wantState: model.Denied,
		},
		{
			name:      "non-service unit",
			unitPath:  "/org/freedesktop/systemd1/unit/demo_2escope",
			mainPIDs:  []int{4242},
			wantState: model.Denied,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &restartFakeManager{unitPath: tc.unitPath, mainPIDs: tc.mainPIDs}
			factory := &restartFakeFactory{user: mgr}
			r := newTestRestarter(factory, model.UnitManagerUser)

			obs := r.RestartService(context.Background(), restartTarget(model.UnitManagerUser))
			if obs.Accepted {
				t.Fatal("Accepted = true for rejected identity")
			}
			if obs.State != tc.wantState {
				t.Fatalf("State = %v (%s), want %v", obs.State, obs.Reason, tc.wantState)
			}
			if obs.Reason == "" {
				t.Fatal("rejection has empty reason")
			}
			if mgr.restart != 0 {
				t.Fatalf("RestartUnit calls = %d, want 0", mgr.restart)
			}
			if mgr.getCalls != 1 || mgr.getPID != 4242 {
				t.Fatalf("GetUnitByPID calls = %d pid = %d, want 1/%d", mgr.getCalls, mgr.getPID, 4242)
			}
			if !mgr.closed {
				t.Fatal("manager connection not closed")
			}
		})
	}
}

func TestRestarterCallsRestartUnitReplaceOnly(t *testing.T) {
	mgr := &restartFakeManager{
		unitPath: demoUnitPath,
		mainPIDs: []int{4242, 5151},
	}
	factory := &restartFakeFactory{user: mgr}
	r := newTestRestarter(factory, model.UnitManagerUser)

	obs := r.RestartService(context.Background(), restartTarget(model.UnitManagerUser))
	if !obs.Accepted || obs.State != model.Measured {
		t.Fatalf("observation = %+v, want accepted measured", obs)
	}
	if obs.MainPID != 5151 {
		t.Fatalf("MainPID = %d, want 5151", obs.MainPID)
	}
	if mgr.restart != 1 {
		t.Fatalf("RestartUnit calls = %d, want 1", mgr.restart)
	}
	if mgr.restartUnit != "demo.service" {
		t.Fatalf("RestartUnit unit = %q, want demo.service", mgr.restartUnit)
	}
	if mgr.restartMode != "replace" {
		t.Fatalf("RestartUnit mode = %q, want exactly \"replace\"", mgr.restartMode)
	}
	if factory.userCalls != 1 || factory.systemCalls != 0 {
		t.Fatalf("factory calls user=%d system=%d, want 1/0", factory.userCalls, factory.systemCalls)
	}
}

func TestRestarterRejectsInvalidUnitName(t *testing.T) {
	cases := []struct {
		name string
		unit string
	}{
		{name: "control character", unit: "de\x00mo.service"},
		{name: "newline", unit: "demo\n.service"},
		{name: "slash", unit: "dir/demo.service"},
		{name: "leading slash", unit: "/demo.service"},
		{name: "non-service", unit: "demo.socket"},
		{name: "overlong", unit: strings.Repeat("a", 250) + ".service"},
		{name: "empty", unit: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &restartFakeManager{unitPath: demoUnitPath, mainPIDs: []int{4242}}
			factory := &restartFakeFactory{user: mgr}
			r := newTestRestarter(factory, model.UnitManagerUser)
			target := restartTarget(model.UnitManagerUser)
			target.Unit = tc.unit

			obs := r.RestartService(context.Background(), target)
			if obs.Accepted {
				t.Fatal("Accepted = true for invalid unit name")
			}
			if obs.State != model.Denied {
				t.Fatalf("State = %v (%s), want Denied", obs.State, obs.Reason)
			}
			if obs.Reason == "" {
				t.Fatal("invalid unit rejection has empty reason")
			}
			if tc.unit != "" && strings.Contains(obs.Reason, tc.unit) {
				t.Fatalf("Reason %q echoes invalid unit name", obs.Reason)
			}
			if factory.userCalls != 0 || factory.systemCalls != 0 {
				t.Fatalf("factory called for invalid target: user=%d system=%d", factory.userCalls, factory.systemCalls)
			}
			if mgr.restart != 0 {
				t.Fatalf("RestartUnit calls = %d, want 0", mgr.restart)
			}
		})
	}
}

func TestRestarterMapsDBusDeniedAndNoSuchUnit(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(*restartFakeManager)
		wantState model.DataState
		wantText  string
	}{
		{
			name: "get unit denied",
			setup: func(m *restartFakeManager) {
				m.unitErr = dbus.Error{
					Name: "org.freedesktop.DBus.Error.AccessDenied",
					Body: []any{"secret-denied-detail"},
				}
			},
			wantState: model.Denied,
			wantText:  "permission denied",
		},
		{
			name: "restart denied",
			setup: func(m *restartFakeManager) {
				m.restartErr = dbus.Error{
					Name: "org.freedesktop.systemd1.AccessDenied",
					Body: []any{"secret-restart-detail"},
				}
			},
			wantState: model.Denied,
			wantText:  "permission denied",
		},
		{
			name: "restart no such unit",
			setup: func(m *restartFakeManager) {
				m.restartErr = dbus.Error{
					Name: "org.freedesktop.systemd1.NoSuchUnit",
					Body: []any{"secret-missing-detail"},
				}
			},
			wantState: model.Unavailable,
			wantText:  "unit unavailable",
		},
		{
			name: "get unit no such process",
			setup: func(m *restartFakeManager) {
				m.unitErr = dbus.Error{
					Name: "org.freedesktop.systemd1.NoSuchProcess",
					Body: []any{"secret-process-detail"},
				}
			},
			wantState: model.Unavailable,
			wantText:  "unit unavailable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &restartFakeManager{unitPath: demoUnitPath, mainPIDs: []int{4242}}
			tc.setup(mgr)
			factory := &restartFakeFactory{user: mgr}
			r := newTestRestarter(factory, model.UnitManagerUser)

			obs := r.RestartService(context.Background(), restartTarget(model.UnitManagerUser))
			if obs.Accepted {
				t.Fatal("Accepted = true for D-Bus failure")
			}
			if obs.State != tc.wantState {
				t.Fatalf("State = %v (%s), want %v", obs.State, obs.Reason, tc.wantState)
			}
			if obs.Reason != tc.wantText {
				t.Fatalf("Reason = %q, want %q", obs.Reason, tc.wantText)
			}
			if strings.Contains(obs.Reason, "secret") || strings.Contains(obs.Reason, "NoSuch") ||
				strings.Contains(obs.Reason, "AccessDenied") {
				t.Fatalf("Reason leaks raw D-Bus error text: %q", obs.Reason)
			}
			if !mgr.closed {
				t.Fatal("manager connection not closed")
			}
		})
	}
}

func TestRestarterObservesNewMainPID(t *testing.T) {
	t.Run("polls until main pid changes", func(t *testing.T) {
		mgr := &restartFakeManager{
			unitPath: demoUnitPath,
			mainPIDs: []int{4242, 4242, 0, 5151},
		}
		factory := &restartFakeFactory{user: mgr}
		r := newTestRestarter(factory, model.UnitManagerUser)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()

		obs := r.RestartService(ctx, restartTarget(model.UnitManagerUser))
		if !obs.Accepted || obs.State != model.Measured {
			t.Fatalf("observation = %+v, want accepted measured", obs)
		}
		if obs.MainPID != 5151 {
			t.Fatalf("MainPID = %d, want 5151", obs.MainPID)
		}
		if obs.State == model.Exited {
			t.Fatal("observation claims Exited on successful replacement")
		}
		if obs.ObservedAt.IsZero() {
			t.Fatal("ObservedAt is zero")
		}
		if mgr.restart != 1 {
			t.Fatalf("RestartUnit calls = %d, want 1", mgr.restart)
		}
		if mgr.mainCalls < 4 {
			t.Fatalf("GetServiceMainPID calls = %d, want validation plus repeated polling", mgr.mainCalls)
		}
	})

	t.Run("timeout reports replacement not yet observed", func(t *testing.T) {
		mgr := &restartFakeManager{
			unitPath: demoUnitPath,
			mainPIDs: []int{4242},
		}
		factory := &restartFakeFactory{user: mgr}
		r := newTestRestarter(factory, model.UnitManagerUser)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()

		obs := r.RestartService(ctx, restartTarget(model.UnitManagerUser))
		if !obs.Accepted {
			t.Fatal("Accepted = false after RestartUnit succeeded, want true")
		}
		if obs.State == model.Exited {
			t.Fatal("timeout observation claims Exited")
		}
		if obs.State != model.Incomplete {
			t.Fatalf("State = %v (%s), want Incomplete", obs.State, obs.Reason)
		}
		if obs.Reason != "replacement not yet observed" {
			t.Fatalf("Reason = %q, want %q", obs.Reason, "replacement not yet observed")
		}
		if obs.MainPID != 0 {
			t.Fatalf("MainPID = %d, want 0 on timeout", obs.MainPID)
		}
		if mgr.restart != 1 {
			t.Fatalf("RestartUnit calls = %d, want 1", mgr.restart)
		}
	})

	t.Run("manager route is fixed per restarter", func(t *testing.T) {
		system := &restartFakeManager{
			unitPath: "/org/freedesktop/systemd1/unit/demo_2eservice",
			mainPIDs: []int{4242, 5151},
		}
		factory := &restartFakeFactory{system: system}
		r := newTestRestarter(factory, model.UnitManagerSystem)
		obs := r.RestartService(context.Background(), restartTarget(model.UnitManagerSystem))
		if !obs.Accepted || obs.State != model.Measured || obs.MainPID != 5151 {
			t.Fatalf("observation = %+v, want accepted measured with new main pid", obs)
		}
		if factory.systemCalls != 1 || factory.userCalls != 0 {
			t.Fatalf("factory calls system=%d user=%d, want 1/0", factory.systemCalls, factory.userCalls)
		}

		user := &restartFakeManager{unitPath: demoUnitPath, mainPIDs: []int{4242, 5151}}
		factory = &restartFakeFactory{user: user}
		r = newTestRestarter(factory, model.UnitManagerUser)
		mismatch := r.RestartService(context.Background(), restartTarget(model.UnitManagerSystem))
		if mismatch.Accepted || mismatch.State != model.Denied {
			t.Fatalf("manager mismatch observation = %+v, want Denied", mismatch)
		}
		if factory.userCalls != 0 {
			t.Fatalf("user factory calls = %d, want 0 on manager mismatch", factory.userCalls)
		}
	})

	t.Run("factory failure is typed and safe", func(t *testing.T) {
		factory := &restartFakeFactory{userErr: errors.New("raw sensitive failure")}
		r := newTestRestarter(factory, model.UnitManagerUser)
		obs := r.RestartService(context.Background(), restartTarget(model.UnitManagerUser))
		if obs.Accepted || obs.State != model.Unavailable {
			t.Fatalf("observation = %+v, want non-accepted Unavailable", obs)
		}
		if strings.Contains(obs.Reason, "raw sensitive") {
			t.Fatalf("Reason leaks raw factory error: %q", obs.Reason)
		}
	})
}
