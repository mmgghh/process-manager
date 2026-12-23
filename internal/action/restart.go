package action

import (
	"context"
	"errors"
	"io/fs"
	"time"

	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/processctl"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/systemd"
)

// UnitRestarter restarts one pinned systemd service through a fixed manager
// route and reports its typed observation.
type UnitRestarter interface {
	RestartService(ctx context.Context, target model.UnitTarget) systemd.RestartObservation
}

// RestartResultOptions configures shared restart-result mapping. Omitted
// fields default to the host procfs root, wall clock, and
// processctl.ObservePresence.
type RestartResultOptions struct {
	Root    procfs.Root
	Now     func() time.Time
	Observe func(context.Context, procfs.Root, int, string) model.ProcessPresence
}

func normalizeRestartResultOptions(opts RestartResultOptions) RestartResultOptions {
	if opts.Root == "" {
		opts.Root = procfs.DefaultRoot
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Observe == nil {
		opts.Observe = processctl.ObservePresence
	}
	return opts
}

func normalizeRestartObservation(state model.DataState, reason string, accepted bool) (model.DataState, string) {
	if !state.Valid() {
		state = model.Incomplete
	}
	if !accepted && state == model.Measured {
		state = model.Incomplete
		if reason == "" {
			reason = "restart not accepted"
		}
	}
	if state != model.Measured && reason == "" {
		reason = "restart not accepted"
	}
	return state, reason
}

func observeRestartPresence(ctx context.Context, pid int, bootID string, opts RestartResultOptions) model.ProcessPresence {
	presence := opts.Observe(ctx, opts.Root, pid, bootID)
	if presence.ObservedAt.IsZero() {
		presence.ObservedAt = opts.Now()
	}
	if err := presence.Validate(); err != nil {
		presence = model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "invalid observation",
			ObservedAt: presence.ObservedAt,
		}
	}
	return presence
}

func validateRestartPresence(ctx context.Context, presence model.ProcessPresence, opts RestartResultOptions) model.ProcessPresence {
	if ctx != nil && ctx.Err() != nil {
		return model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "cancelled",
			ObservedAt: opts.Now(),
		}
	}
	return presence
}

// UnitRestartResult maps one systemd restart observation and the
// independently observed original process presence into a typed action result.
func UnitRestartResult(ctx context.Context, target model.UnitTarget, obs systemd.RestartObservation, opts RestartResultOptions) model.ActionResult {
	opts = normalizeRestartResultOptions(opts)
	if ctx == nil {
		ctx = context.Background()
	}
	observedAt := obs.ObservedAt
	if observedAt.IsZero() {
		observedAt = opts.Now()
	}
	obsState, obsReason := normalizeRestartObservation(obs.State, obs.Reason, obs.Accepted)
	result := model.ActionResult{
		Kind:       model.ActionRestartUnit,
		State:      obsState,
		Reason:     obsReason,
		Accepted:   obs.Accepted,
		ObservedAt: observedAt,
	}
	if obs.Accepted && obsState == model.Measured && obs.MainPID > 0 {
		replacement, err := opts.Root.ReadProcessID(obs.MainPID)
		if err != nil || replacement.Validate() != nil || replacement.Equal(target.MainProcess) {
			result.State = model.Incomplete
			result.Reason = "replacement identity unavailable"
		} else {
			result.Replacement = &replacement
		}
	}
	presence := observeRestartPresence(ctx, target.MainProcess.PID, target.MainProcess.BootID, opts)
	result.Presence = validateRestartPresence(ctx, presence, opts)
	return result
}

// ContainerRestartResult maps one Docker restart observation and the
// independently observed original init presence into a typed action result.
func ContainerRestartResult(ctx context.Context, target model.ContainerTarget, obs docker.RestartObservation, opts RestartResultOptions) model.ActionResult {
	opts = normalizeRestartResultOptions(opts)
	if ctx == nil {
		ctx = context.Background()
	}
	observedAt := obs.ObservedAt
	if observedAt.IsZero() {
		observedAt = opts.Now()
	}
	obsState, obsReason := normalizeRestartObservation(obs.State, obs.Reason, obs.Accepted)
	result := model.ActionResult{
		Kind:       model.ActionRestartContainer,
		State:      obsState,
		Reason:     obsReason,
		Accepted:   obs.Accepted,
		ObservedAt: observedAt,
	}
	if obs.Accepted && obsState == model.Measured {
		result.Started = true
		result.ReplacementStartedAt = obs.StartedAt
		if obs.HostPID > 0 {
			replacement, err := opts.Root.ReadProcessID(obs.HostPID)
			if err != nil || replacement.Validate() != nil ||
				(target.InitProcess != nil && replacement.Equal(*target.InitProcess)) {
				result.State = model.Incomplete
				result.Reason = "replacement identity unavailable"
			} else {
				result.Replacement = &replacement
			}
		} else {
			result.State = model.Incomplete
			result.Reason = "replacement identity unavailable"
		}
	}
	var presence model.ProcessPresence
	if target.InitProcess == nil {
		presence = model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "init process unavailable",
			ObservedAt: opts.Now(),
		}
	} else {
		presence = observeRestartPresence(ctx, target.InitProcess.PID, target.InitProcess.BootID, opts)
	}
	result.Presence = validateRestartPresence(ctx, presence, opts)
	return result
}

func (s *Service) executeUnitRestart(ctx context.Context, target model.UnitTarget) model.ActionResult {
	fail := func(state model.DataState, reason string) model.ActionResult {
		return s.failure(model.ActionRestartUnit, state, reason)
	}
	if target.Manager != model.UnitManagerUser {
		return fail(model.Denied, "user unit manager required")
	}
	if s.unitRestarter == nil {
		return fail(model.Unavailable, "unit restarter unavailable")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}

	fd, err := s.openPIDFD(target.MainProcess.PID)
	if err != nil {
		return s.openFailure(model.ActionRestartUnit, err)
	}
	if fd == nil {
		return fail(model.Incomplete, "pidfd unavailable")
	}
	defer func() { _ = fd.Close() }()
	if fd.Exited() {
		return fail(model.Exited, "process exited")
	}

	current, err := s.root.ReadProcessID(target.MainProcess.PID)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return fail(model.Exited, "process exited")
		case errors.Is(err, fs.ErrPermission):
			return fail(model.Denied, "permission denied")
		default:
			return fail(model.Incomplete, "process identity unavailable")
		}
	}
	if !current.Equal(target.MainProcess) {
		return fail(model.Exited, "process identity mismatch")
	}

	uid, state, reason := s.readUID(s.root, target.MainProcess.PID)
	if state != model.Measured {
		if !state.Valid() {
			state = model.Incomplete
		}
		return fail(state, nonEmptyReason(reason, uidFailureReason(state)))
	}
	if uid != s.euid() {
		return fail(model.Denied, "uid mismatch")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if fd.Exited() {
		return fail(model.Exited, "process exited")
	}

	obs := s.unitRestarter.RestartService(ctx, target)
	return UnitRestartResult(ctx, target, obs, RestartResultOptions{
		Root:    s.root,
		Now:     s.now,
		Observe: s.observe,
	})
}

func (s *Service) executeContainerRestart(ctx context.Context, target model.ContainerTarget) model.ActionResult {
	fail := func(state model.DataState, reason string) model.ActionResult {
		return s.failure(model.ActionRestartContainer, state, reason)
	}
	if err := target.Validate(); err != nil {
		return fail(model.Denied, "invalid container target")
	}
	if target.InitProcess == nil || target.CgroupID == 0 || target.NetNSInode == 0 {
		return fail(model.Denied, "invalid container target")
	}
	if s.containerRestarter == nil {
		return fail(model.Unavailable, "container restarter unavailable")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}

	restarter := s.containerRestarter(model.DockerEngine{SocketPath: target.EngineSocket})
	if restarter == nil {
		return fail(model.Unavailable, "container restarter unavailable")
	}
	obs := restarter.RestartContainer(ctx, target)
	return ContainerRestartResult(ctx, target, obs, RestartResultOptions{
		Root:    s.root,
		Now:     s.now,
		Observe: s.observe,
	})
}
