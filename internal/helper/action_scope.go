package helper

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/processctl"
)

const (
	actionSessionTTL         = 2 * time.Minute
	actionSessionIdleTimeout = 15 * time.Second
)

var _ action.PIDFD = PidFD(nil)

func (s *session) openActionScope(ctx context.Context, requested *model.ActionRequest) *access.RemoteError {
	if requested == nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if err := requested.ValidateHelper(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if requested.Kind != model.ActionSignalProcess || requested.Process == nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "action unavailable"}
	}
	target := *requested.Process
	if err := target.Validate(); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid action request"}
	}
	if err := ctx.Err(); err != nil {
		return &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	pidFD, err := s.deps.OpenPidFD(target.Process.PID)
	if err != nil || pidFD == nil {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process unavailable"}
	}
	cleanup := true
	defer func() {
		if cleanup && pidFD != nil {
			_ = pidFD.Close()
		}
	}()
	if rerr := s.validateActionTarget(target, pidFD); rerr != nil {
		return rerr
	}
	// Re-read after pinning the pidfd to close the open/validate race.
	if rerr := s.validateActionTarget(target, pidFD); rerr != nil {
		return rerr
	}
	s.mu.Lock()
	s.procID = target.Process
	s.pidFD = pidFD
	s.actionTarget = &target
	s.mu.Unlock()
	cleanup = false
	return nil
}

func (s *session) validateActionTarget(target model.ProcessTarget, fd PidFD) *access.RemoteError {
	if fd == nil || fd.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	live, err := s.liveProcessID(target.Process.PID)
	if err != nil || live != target.Process {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process identity mismatch"}
	}
	uid, state, _ := processctl.ReadEffectiveUID(s.root, target.Process.PID)
	if state != model.Measured {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process uid unavailable"}
	}
	if uid != target.UID {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process uid mismatch"}
	}
	if fd.Exited() {
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "process exited"}
	}
	return nil
}

func (s *session) handleAction(ctx context.Context, method string, params json.RawMessage) (any, *access.RemoteError) {
	switch method {
	case access.MethodActionExecute:
		if rerr := decodeNoParams(params); rerr != nil {
			return nil, rerr
		}
		return s.executeAction(ctx)
	default:
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "method not allowed for scope"}
	}
}

func (s *session) executeAction(ctx context.Context) (any, *access.RemoteError) {
	s.mu.Lock()
	if s.actionExecuted || s.closed {
		s.mu.Unlock()
		return nil, &access.RemoteError{Code: access.CodeSessionClosed, Message: "session closed"}
	}
	target := s.actionTarget
	fd := s.pidFD
	if s.kind != access.ScopeAction || target == nil || fd == nil {
		s.mu.Unlock()
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "action unavailable"}
	}
	targetCopy := *target
	s.actionExecuted = true
	observeTimeout := s.deps.ActionObserveTimeout
	s.mu.Unlock()

	result := action.ProcessSignal(ctx, targetCopy, fd, action.SignalOptions{
		Root:           s.root,
		Now:            s.now,
		ObserveTimeout: observeTimeout,
	})

	// Release the pinned descriptor as soon as the single action completes.
	s.mu.Lock()
	pinned := s.pidFD
	s.pidFD = nil
	s.mu.Unlock()
	if pinned != nil {
		_ = pinned.Close()
	}
	if err := result.Validate(); err != nil {
		return nil, &access.RemoteError{Code: access.CodeInternalError, Message: "invalid action result"}
	}
	return result, nil
}
