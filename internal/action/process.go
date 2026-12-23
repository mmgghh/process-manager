package action

import (
	"context"
	"errors"
	"io/fs"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/processctl"
	"github.com/mmgghh/process-manager/internal/procfs"
)

// PIDFD is the pinned process descriptor contract used by the local service
// and elevated action scope.
type PIDFD interface {
	FD() int
	Exited() bool
	SendSignal(unix.Signal) error
	Close() error
}

var _ PIDFD = (*processctl.PidFD)(nil)

// SignalOptions configures ProcessSignal. Omitted fields default to the host
// procfs root, wall clock, bounded observation defaults, and processctl
// primitives.
type SignalOptions struct {
	Root           procfs.Root
	Now            func() time.Time
	ObserveTimeout time.Duration
	PollInterval   time.Duration
	Observe        func(context.Context, procfs.Root, int, string) model.ProcessPresence
	ReadUID        func(procfs.Root, int) (uint32, model.DataState, string)
}

func normalizeSignalOptions(opts SignalOptions) SignalOptions {
	if opts.Root == "" {
		opts.Root = procfs.DefaultRoot
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ObserveTimeout <= 0 {
		opts.ObserveTimeout = DefaultObserveTimeout
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = DefaultPollInterval
	}
	if opts.Observe == nil {
		opts.Observe = processctl.ObservePresence
	}
	if opts.ReadUID == nil {
		opts.ReadUID = processctl.ReadEffectiveUID
	}
	return opts
}

// ProcessSignal revalidates the pinned process identity and effective UID,
// sends one allowlisted signal on fd, and observes the bounded postcondition.
// It never invokes the elevated helper and never sends a second signal.
func ProcessSignal(ctx context.Context, target model.ProcessTarget, fd PIDFD, opts SignalOptions) model.ActionResult {
	opts = normalizeSignalOptions(opts)
	now := opts.Now
	fail := func(state model.DataState, reason string) model.ActionResult {
		return RejectedResult(model.ActionSignalProcess, state, reason, now())
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if err := target.Validate(); err != nil {
		return fail(model.Denied, "invalid target")
	}
	sig, ok := signalForName(target.Signal)
	if !ok {
		return fail(model.Denied, "unsupported signal")
	}
	if fd == nil {
		return fail(model.Incomplete, "pidfd unavailable")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if fd.Exited() {
		return fail(model.Exited, "process exited")
	}

	if state, reason := verifyOwnedPinnedProcess(opts.Root, target.Process, target.UID, opts.ReadUID); state != model.Measured {
		return fail(state, reason)
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if fd.Exited() {
		return fail(model.Exited, "process exited")
	}

	if err := fd.SendSignal(sig); err != nil {
		state, reason := signalSendFailure(err)
		return fail(state, reason)
	}

	observedAt := now()
	result := model.ActionResult{
		Kind:       model.ActionSignalProcess,
		Accepted:   true,
		Sent:       true,
		ObservedAt: observedAt,
		Presence: model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "not observed",
			ObservedAt: observedAt,
		},
	}
	outcome := observePresenceUntilExit(ctx, target.Process, opts)
	if outcome.cancelled {
		observedAt := outcome.cancelledAt
		if observedAt.IsZero() {
			observedAt = opts.Now()
		}
		result.State = model.Incomplete
		result.Reason = "cancelled"
		result.ObservedAt = observedAt
		result.Presence = model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "cancelled",
			ObservedAt: observedAt,
		}
		return result
	}
	result.ObservedAt = outcome.presence.ObservedAt
	result.Presence = outcome.presence
	if outcome.confirmedAbsent {
		result.State = model.Measured
		if outcome.presence.Present != nil {
			result.Reason = "successor observed"
		} else {
			result.Reason = ""
		}
		return result
	}
	if outcome.presence.State == model.Measured {
		result.State = model.Measured
		result.Reason = "still present at deadline"
	} else {
		result.State = outcome.presence.State
		result.Reason = nonEmptyReason(outcome.presence.Reason, "observation incomplete")
	}
	return result
}

func signalForName(name model.SignalName) (unix.Signal, bool) {
	switch name {
	case model.SignalTERM:
		return unix.SIGTERM, true
	case model.SignalHUP:
		return unix.SIGHUP, true
	case model.SignalINT:
		return unix.SIGINT, true
	case model.SignalKILL:
		return unix.SIGKILL, true
	default:
		return 0, false
	}
}

func uidFailureReason(state model.DataState) string {
	switch state {
	case model.Denied:
		return "permission denied"
	case model.Exited:
		return "process exited"
	default:
		return "effective uid unavailable"
	}
}

func nonEmptyReason(reason, fallback string) string {
	if reason == "" {
		return fallback
	}
	return reason
}

// RejectedResult builds the typed result for an action rejected before any
// mutation, with an independent not-observed presence (or exited presence when
// the rejection state is Exited).
func RejectedResult(kind model.ActionKind, state model.DataState, reason string, observedAt time.Time) model.ActionResult {
	presenceState := model.Incomplete
	presenceReason := "not observed"
	if state == model.Exited {
		presenceState = model.Exited
		presenceReason = reason
	}
	return model.ActionResult{
		Kind:       kind,
		State:      state,
		Reason:     reason,
		ObservedAt: observedAt,
		Presence: model.ProcessPresence{
			State:      presenceState,
			Reason:     presenceReason,
			ObservedAt: observedAt,
		},
	}
}

// readCurrentProcessIdentity reads boot ID and start ticks separately so a
// missing or unreadable boot ID is never misreported as an exited process.
func readCurrentProcessIdentity(root procfs.Root, pid int) (model.ProcessID, model.DataState, string) {
	bootID, err := root.ReadBootID()
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return model.ProcessID{}, model.Denied, "boot id permission denied"
		}
		return model.ProcessID{}, model.Incomplete, "boot id unavailable"
	}
	startTicks, err := root.ReadStartTicks(pid)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return model.ProcessID{}, model.Exited, "process exited"
		case errors.Is(err, fs.ErrPermission):
			return model.ProcessID{}, model.Denied, "permission denied"
		default:
			return model.ProcessID{}, model.Incomplete, "process identity unavailable"
		}
	}
	return model.ProcessID{BootID: bootID, PID: pid, StartTicks: startTicks}, model.Measured, ""
}

func verifyOwnedPinnedProcess(root procfs.Root, original model.ProcessID, expectedUID uint32, readUID func(procfs.Root, int) (uint32, model.DataState, string)) (model.DataState, string) {
	current, state, reason := readCurrentProcessIdentity(root, original.PID)
	if state != model.Measured {
		return state, reason
	}
	if !current.Equal(original) {
		return model.Exited, "process identity mismatch"
	}
	uid, state, reason := readUID(root, original.PID)
	if state != model.Measured {
		if !state.Valid() {
			state = model.Incomplete
		}
		return state, nonEmptyReason(reason, uidFailureReason(state))
	}
	if uid != expectedUID {
		return model.Denied, "uid mismatch"
	}
	return model.Measured, ""
}

func signalSendFailure(err error) (model.DataState, string) {
	switch {
	case errors.Is(err, processctl.ErrPermission), errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
		return model.Denied, "permission denied"
	case errors.Is(err, processctl.ErrProcessExited), errors.Is(err, unix.ESRCH):
		return model.Exited, "process exited"
	default:
		return model.Incomplete, "signal failed"
	}
}

type presenceObservation struct {
	presence        model.ProcessPresence
	confirmedAbsent bool
	cancelled       bool
	cancelledAt     time.Time
}

func observePresenceUntilExit(ctx context.Context, original model.ProcessID, opts SignalOptions) presenceObservation {
	deadline := time.Now().Add(opts.ObserveTimeout)
	var last model.ProcessPresence
	for {
		if ctx.Err() != nil {
			return presenceObservation{cancelled: true, cancelledAt: opts.Now()}
		}
		presence := opts.Observe(ctx, opts.Root, original.PID, original.BootID)
		if presence.ObservedAt.IsZero() {
			presence.ObservedAt = opts.Now()
		}
		if ctx.Err() != nil {
			return presenceObservation{cancelled: true, cancelledAt: presence.ObservedAt}
		}
		if err := presence.Validate(); err != nil {
			presence = model.ProcessPresence{
				State:      model.Incomplete,
				Reason:     "invalid observation",
				ObservedAt: presence.ObservedAt,
			}
		}
		last = presence

		if presence.State == model.Measured &&
			(presence.Present == nil || !presence.Present.Equal(original)) {
			return presenceObservation{presence: presence, confirmedAbsent: true}
		}

		if !time.Now().Before(deadline) {
			return presenceObservation{presence: last}
		}

		wait := opts.PollInterval
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		if wait <= 0 {
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return presenceObservation{cancelled: true, cancelledAt: opts.Now()}
		case <-timer.C:
		}
	}
}
