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

	current, err := opts.Root.ReadProcessID(target.Process.PID)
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
	if !current.Equal(target.Process) {
		return fail(model.Exited, "process identity mismatch")
	}

	uid, state, reason := opts.ReadUID(opts.Root, target.Process.PID)
	if state != model.Measured {
		if !state.Valid() {
			state = model.Incomplete
		}
		return fail(state, nonEmptyReason(reason, uidFailureReason(state)))
	}
	if uid != target.UID {
		return fail(model.Denied, "uid mismatch")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if fd.Exited() {
		return fail(model.Exited, "process exited")
	}

	if err := fd.SendSignal(sig); err != nil {
		switch {
		case errors.Is(err, processctl.ErrPermission), errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
			return fail(model.Denied, "permission denied")
		case errors.Is(err, processctl.ErrProcessExited), errors.Is(err, unix.ESRCH):
			return fail(model.Exited, "process exited")
		default:
			return fail(model.Incomplete, "signal failed")
		}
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
	return observeSignalPostcondition(ctx, target.Process, opts, result)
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

func observeSignalPostcondition(ctx context.Context, original model.ProcessID, opts SignalOptions, result model.ActionResult) model.ActionResult {
	deadline := time.Now().Add(opts.ObserveTimeout)
	incomplete := func(observedAt time.Time) model.ActionResult {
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

	var last model.ProcessPresence
	for {
		if ctx.Err() != nil {
			return incomplete(opts.Now())
		}
		presence := opts.Observe(ctx, opts.Root, original.PID, original.BootID)
		if presence.ObservedAt.IsZero() {
			presence.ObservedAt = opts.Now()
		}
		if ctx.Err() != nil {
			return incomplete(presence.ObservedAt)
		}
		if err := presence.Validate(); err != nil {
			presence = model.ProcessPresence{
				State:      model.Incomplete,
				Reason:     "invalid observation",
				ObservedAt: presence.ObservedAt,
			}
		}
		last = presence

		if presence.State == model.Measured {
			switch {
			case presence.Present == nil:
				result.State = model.Measured
				result.Reason = ""
				result.ObservedAt = presence.ObservedAt
				result.Presence = presence
				return result
			case !presence.Present.Equal(original):
				result.State = model.Measured
				result.Reason = "successor observed"
				result.ObservedAt = presence.ObservedAt
				result.Presence = presence
				return result
			}
		}

		if !time.Now().Before(deadline) {
			result.ObservedAt = last.ObservedAt
			result.Presence = last
			if last.State == model.Measured {
				result.State = model.Measured
				result.Reason = "still present at deadline"
			} else {
				result.State = last.State
				result.Reason = nonEmptyReason(last.Reason, "observation incomplete")
			}
			return result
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
			return incomplete(opts.Now())
		case <-timer.C:
		}
	}
}
