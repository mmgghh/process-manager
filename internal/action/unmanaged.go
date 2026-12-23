package action

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/model"
)

var (
	errUnmanagedExecutableUnavailable = errors.New("unmanaged target: executable unavailable")
	errUnmanagedExecutableNotRegular  = errors.New("unmanaged target: executable must be a regular file")
	errUnmanagedExecutableNotRunnable = errors.New("unmanaged target: executable is not executable")
	errUnmanagedDirectoryUnavailable  = errors.New("unmanaged target: working directory unavailable")
	errUnmanagedDirectoryNotDirectory = errors.New("unmanaged target: working directory must be a directory")
)

// ValidateUnmanagedTarget checks the structural contract and filesystem
// preconditions for a shell-free replacement command. It follows symlinks for
// the executable and working directory and does not check operator ownership.
func ValidateUnmanagedTarget(target model.UnmanagedTarget) error {
	if err := target.Validate(); err != nil {
		return err
	}
	info, err := os.Stat(target.Executable)
	if err != nil {
		return errUnmanagedExecutableUnavailable
	}
	if !info.Mode().IsRegular() {
		return errUnmanagedExecutableNotRegular
	}
	if info.Mode().Perm()&0o111 == 0 {
		return errUnmanagedExecutableNotRunnable
	}
	dirInfo, err := os.Stat(target.Dir)
	if err != nil {
		return errUnmanagedDirectoryUnavailable
	}
	if !dirInfo.IsDir() {
		return errUnmanagedDirectoryNotDirectory
	}
	return nil
}

// UnmanagedLaunch reports one direct launch attempt. Started is true only
// when a child was started; PID is then its process ID. State and Reason use
// fixed safe values and never contain argv or environment data.
type UnmanagedLaunch struct {
	Started bool
	PID     int
	State   model.DataState
	Reason  string
}

// UnmanagedLauncher starts one validated shell-free replacement command.
type UnmanagedLauncher interface {
	Launch(ctx context.Context, target model.UnmanagedTarget) UnmanagedLaunch
}

// OSUnmanagedLauncher starts the replacement directly with exec.Command,
// never a shell. The child gets its own session, null standard streams, the
// operator's inherited environment, and a reaping goroutine. It is not killed
// when the TUI exits.
type OSUnmanagedLauncher struct{}

var _ UnmanagedLauncher = OSUnmanagedLauncher{}

// Launch starts target.Executable with target.Args directly.
func (OSUnmanagedLauncher) Launch(ctx context.Context, target model.UnmanagedTarget) UnmanagedLaunch {
	if err := ValidateUnmanagedTarget(target); err != nil {
		return UnmanagedLaunch{Started: false, State: model.Denied, Reason: "invalid unmanaged target"}
	}
	if ctx != nil && ctx.Err() != nil {
		return UnmanagedLaunch{Started: false, State: model.Incomplete, Reason: "cancelled"}
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return UnmanagedLaunch{Started: false, State: model.Incomplete, Reason: "launch failed"}
	}
	cmd := exec.Command(target.Executable, target.Args...)
	cmd.Dir = target.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin = null
	cmd.Stdout = null
	cmd.Stderr = null
	// A nil Env inherits the operator environment.
	if err := cmd.Start(); err != nil {
		_ = null.Close()
		state := model.Incomplete
		reason := "launch failed"
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
			state = model.Denied
			reason = "permission denied"
		}
		return UnmanagedLaunch{Started: false, State: state, Reason: reason}
	}
	_ = null.Close()
	pid := cmd.Process.Pid
	go func() {
		_ = cmd.Wait()
	}()
	return UnmanagedLaunch{Started: true, PID: pid, State: model.Measured}
}

func (s *Service) executeUnmanagedRestart(ctx context.Context, target model.UnmanagedTarget) model.ActionResult {
	fail := func(state model.DataState, reason string) model.ActionResult {
		return s.failure(model.ActionRestartUnmanaged, state, reason)
	}
	if err := ValidateUnmanagedTarget(target); err != nil {
		return fail(model.Denied, "invalid unmanaged target")
	}
	operatorUID := s.euid()
	if target.UID != operatorUID {
		return fail(model.Denied, "uid mismatch")
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}

	fd, err := s.openPIDFD(target.Original.PID)
	if err != nil {
		return s.openFailure(model.ActionRestartUnmanaged, err)
	}
	if fd == nil {
		return fail(model.Incomplete, "pidfd unavailable")
	}
	defer func() { _ = fd.Close() }()
	if fd.Exited() {
		return fail(model.Exited, "process exited")
	}
	if state, reason := verifyOwnedPinnedProcess(s.root, target.Original, operatorUID, s.readUID); state != model.Measured {
		return fail(state, reason)
	}
	if ctx.Err() != nil {
		return fail(model.Incomplete, "cancelled")
	}
	if fd.Exited() {
		return fail(model.Exited, "process exited")
	}

	if err := fd.SendSignal(unix.SIGTERM); err != nil {
		state, reason := signalSendFailure(err)
		return fail(state, reason)
	}

	opts := normalizeSignalOptions(SignalOptions{
		Root:           s.root,
		Now:            s.now,
		ObserveTimeout: s.observeTimeout,
		PollInterval:   s.pollInterval,
		Observe:        s.observe,
		ReadUID:        s.readUID,
	})
	outcome := observePresenceUntilExit(ctx, target.Original, opts)
	result := model.ActionResult{
		Kind:     model.ActionRestartUnmanaged,
		Accepted: true,
		Sent:     true,
	}
	if outcome.cancelled {
		observedAt := outcome.cancelledAt
		if observedAt.IsZero() {
			observedAt = s.now()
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
	if !outcome.confirmedAbsent {
		result.State = outcome.presence.State
		if !result.State.Valid() {
			result.State = model.Incomplete
		}
		if outcome.presence.State == model.Measured {
			result.Reason = "original still running; replacement not started"
		} else {
			detail := strings.TrimSpace(outcome.presence.Reason)
			if detail == "" {
				detail = "original state unknown"
			}
			result.Reason = detail + "; replacement not started"
		}
		return result
	}
	if ctx.Err() != nil {
		observedAt := s.now()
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

	launcher := s.unmanaged
	if launcher == nil {
		launcher = OSUnmanagedLauncher{}
	}
	launch := launcher.Launch(ctx, target)
	if !launch.Started {
		result.State = launch.State
		if !result.State.Valid() || result.State == model.Measured {
			result.State = model.Incomplete
		}
		result.Reason = launch.Reason
		if result.Reason == "" {
			result.Reason = "replacement not started"
		}
		return result
	}

	result.Started = true
	replacement, ok := s.readReplacement(launch.PID, target.Original)
	if !ok {
		result.State = model.Incomplete
		result.Reason = "replacement identity unavailable"
		return result
	}
	result.State = model.Measured
	result.Reason = ""
	result.Replacement = &replacement
	return result
}

func (s *Service) readReplacement(pid int, original model.ProcessID) (model.ProcessID, bool) {
	if pid <= 0 {
		return model.ProcessID{}, false
	}
	replacement, err := s.root.ReadProcessID(pid)
	if err != nil {
		return model.ProcessID{}, false
	}
	if replacement.Validate() != nil || replacement.Equal(original) {
		return model.ProcessID{}, false
	}
	return replacement, true
}
