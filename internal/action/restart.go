package action

import (
	"context"
	"errors"
	"io/fs"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/systemd"
)

// UnitRestarter restarts one pinned systemd service through a fixed manager
// route and reports its typed observation.
type UnitRestarter interface {
	RestartService(ctx context.Context, target model.UnitTarget) systemd.RestartObservation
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
	observedAt := obs.ObservedAt
	if observedAt.IsZero() {
		observedAt = s.now()
	}
	obsState := obs.State
	if !obsState.Valid() {
		obsState = model.Incomplete
	}
	obsReason := obs.Reason
	if !obs.Accepted && obsState == model.Measured {
		obsState = model.Incomplete
		if obsReason == "" {
			obsReason = "restart not accepted"
		}
	}
	if obsState != model.Measured && obsReason == "" {
		obsReason = "restart not accepted"
	}
	result := model.ActionResult{
		Kind:       model.ActionRestartUnit,
		State:      obsState,
		Reason:     obsReason,
		Accepted:   obs.Accepted,
		ObservedAt: observedAt,
	}

	if obs.Accepted && obsState == model.Measured && obs.MainPID > 0 {
		replacement, err := s.root.ReadProcessID(obs.MainPID)
		if err != nil || replacement.Validate() != nil || replacement.Equal(target.MainProcess) {
			result.State = model.Incomplete
			result.Reason = "replacement identity unavailable"
		} else {
			result.Replacement = &replacement
		}
	}

	presence := s.observe(ctx, s.root, target.MainProcess.PID, target.MainProcess.BootID)
	if presence.ObservedAt.IsZero() {
		presence.ObservedAt = s.now()
	}
	if err := presence.Validate(); err != nil {
		presence = model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "invalid observation",
			ObservedAt: presence.ObservedAt,
		}
	}
	if ctx.Err() != nil {
		presence = model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "cancelled",
			ObservedAt: s.now(),
		}
	}
	result.Presence = presence
	return result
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
	observedAt := obs.ObservedAt
	if observedAt.IsZero() {
		observedAt = s.now()
	}
	obsState := obs.State
	if !obsState.Valid() {
		obsState = model.Incomplete
	}
	obsReason := obs.Reason
	if !obs.Accepted && obsState == model.Measured {
		obsState = model.Incomplete
		if obsReason == "" {
			obsReason = "restart not accepted"
		}
	}
	if obsState != model.Measured && obsReason == "" {
		obsReason = "restart not accepted"
	}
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
			replacement, err := s.root.ReadProcessID(obs.HostPID)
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
			ObservedAt: s.now(),
		}
	} else {
		presence = s.observe(ctx, s.root, target.InitProcess.PID, target.InitProcess.BootID)
		if presence.ObservedAt.IsZero() {
			presence.ObservedAt = s.now()
		}
		if err := presence.Validate(); err != nil {
			presence = model.ProcessPresence{
				State:      model.Incomplete,
				Reason:     "invalid observation",
				ObservedAt: presence.ObservedAt,
			}
		}
	}
	if ctx.Err() != nil {
		presence = model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "cancelled",
			ObservedAt: s.now(),
		}
	}
	result.Presence = presence
	return result
}
