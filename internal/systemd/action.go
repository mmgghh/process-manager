package systemd

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/godbus/dbus/v5"
	"github.com/mmgghh/process-manager/internal/model"
)

const (
	restartModeReplace          = "replace"
	defaultRestartPollInterval  = 50 * time.Millisecond
	defaultRestartObserveWindow = 2 * time.Second
)

// RestartObservation is the typed result of one systemd service restart and
// its bounded replacement observation. Accepted reports whether the manager
// accepted the restart job; MainPID is the observed replacement main PID only
// on a Measured observation.
type RestartObservation struct {
	State      model.DataState
	Reason     string
	Accepted   bool
	ObservedAt time.Time
	MainPID    int
}

// Restarter restarts one pinned systemd service through a fixed manager route.
type Restarter interface {
	RestartService(ctx context.Context, target model.UnitTarget) RestartObservation
}

// NewSystemRestarter returns a restarter fixed to the system manager bus.
func NewSystemRestarter() Restarter {
	return newRestarter(realFactory{}, model.UnitManagerSystem)
}

// NewUserRestarter returns a restarter fixed to the caller's user manager.
func NewUserRestarter() Restarter {
	return newRestarter(realFactory{}, model.UnitManagerUser)
}

func newRestarter(factory managerFactory, manager model.UnitManager) *dbusRestarter {
	return &dbusRestarter{
		factory:        factory,
		manager:        manager,
		pollInterval:   defaultRestartPollInterval,
		observeTimeout: defaultRestartObserveWindow,
		now:            time.Now,
	}
}

type dbusRestarter struct {
	factory        managerFactory
	manager        model.UnitManager
	pollInterval   time.Duration
	observeTimeout time.Duration
	now            func() time.Time
}

func (r *dbusRestarter) RestartService(ctx context.Context, target model.UnitTarget) RestartObservation {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now
	if r != nil && r.now != nil {
		now = r.now
	}
	fail := func(state model.DataState, reason string) RestartObservation {
		return RestartObservation{State: state, Reason: reason, ObservedAt: now()}
	}
	if r == nil || r.factory == nil {
		return fail(model.Unavailable, "systemd unavailable")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if err := target.Validate(); err != nil {
		return fail(model.Denied, "invalid unit target")
	}
	if target.Manager != r.manager {
		return fail(model.Denied, "unit manager mismatch")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}

	var mgr dbusManager
	var err error
	switch r.manager {
	case model.UnitManagerSystem:
		mgr, err = r.factory.System(ctx)
	case model.UnitManagerUser:
		mgr, err = r.factory.User(ctx)
	default:
		return fail(model.Denied, "unit manager mismatch")
	}
	if err != nil {
		state, reason := mapSystemdError(err)
		return fail(state, reason)
	}
	if mgr == nil {
		return fail(model.Unavailable, "systemd unavailable")
	}
	defer func() { _ = mgr.Close() }()

	path, err := mgr.GetUnitByPID(ctx, target.MainProcess.PID)
	if err != nil {
		state, reason := mapSystemdError(err)
		return fail(state, reason)
	}
	unit, unitType, ok := parseUnitPath(path)
	if !ok || unitType != "service" || unit != target.Unit {
		return fail(model.Denied, "unit mismatch")
	}
	mainPID, err := mgr.GetServiceMainPID(ctx, path)
	if err != nil {
		state, reason := mapSystemdError(err)
		return fail(state, reason)
	}
	if mainPID <= 0 || mainPID != target.MainProcess.PID {
		return fail(model.Denied, "main pid mismatch")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if err := mgr.RestartUnit(ctx, target.Unit, restartModeReplace); err != nil {
		state, reason := mapSystemdError(err)
		return fail(state, reason)
	}

	deadlineCtx := ctx
	if r.observeTimeout > 0 {
		var cancel context.CancelFunc
		deadlineCtx, cancel = context.WithTimeout(ctx, r.observeTimeout)
		defer cancel()
	}
	interval := r.pollInterval
	if interval <= 0 {
		interval = defaultRestartPollInterval
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-deadlineCtx.Done():
			obs := RestartObservation{
				State:      model.Incomplete,
				Reason:     "replacement not yet observed",
				Accepted:   true,
				ObservedAt: now(),
			}
			if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				obs.Reason = "cancelled"
			}
			return obs
		case <-timer.C:
			newMainPID, err := mgr.GetServiceMainPID(deadlineCtx, path)
			if err == nil && newMainPID > 0 && newMainPID != target.MainProcess.PID {
				return RestartObservation{
					State:      model.Measured,
					Accepted:   true,
					ObservedAt: now(),
					MainPID:    newMainPID,
				}
			}
			if deadlineCtx.Err() != nil {
				continue
			}
			timer.Reset(interval)
		}
	}
}

func mapSystemdError(err error) (model.DataState, string) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return model.Incomplete, "cancelled"
	}
	if name, ok := dbusErrorName(err); ok {
		switch {
		case strings.HasSuffix(name, ".AccessDenied"),
			strings.HasSuffix(name, ".NotAuthorized"):
			return model.Denied, "permission denied"
		case name == "org.freedesktop.DBus.Error.UnknownObject",
			strings.HasSuffix(name, ".NoSuchUnit"),
			strings.HasSuffix(name, ".NoSuchProcess"),
			strings.HasSuffix(name, ".NoUnitForPID"):
			return model.Unavailable, "unit unavailable"
		}
	}
	if errors.Is(err, errNoUnit) {
		return model.Unavailable, "unit unavailable"
	}
	return model.Unavailable, "systemd unavailable"
}

func dbusErrorName(err error) (string, bool) {
	var value dbus.Error
	if errors.As(err, &value) {
		return value.Name, true
	}
	var pointer *dbus.Error
	if errors.As(err, &pointer) && pointer != nil {
		return pointer.Name, true
	}
	return "", false
}

func validRestartUnitName(unit string) bool {
	const suffix = ".service"
	if len(unit) <= len(suffix) || len(unit) > 255 || !strings.HasSuffix(unit, suffix) {
		return false
	}
	for _, r := range unit[:len(unit)-len(suffix)] {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '/' {
			return false
		}
	}
	return true
}
