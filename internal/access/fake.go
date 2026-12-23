package access

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

// FakeMode selects a deterministic FakeLauncher scenario.
type FakeMode string

const (
	FakeAllow         FakeMode = "allow"
	FakeDeny          FakeMode = "deny"
	FakeMissingHelper FakeMode = "missing-helper"
	FakeDelayedOpen   FakeMode = "delayed-open"
	FakeExpiry        FakeMode = "expiry"
	FakeForcedClose   FakeMode = "forced-close"
	FakeScripted      FakeMode = "scripted"
)

var fakeSessionCounter atomic.Uint64

// FakeLauncher is an in-memory Launcher for approval, expiry, forced-close,
// and scripted-response tests. It speaks the real wire framing over net.Pipe.
type FakeLauncher struct {
	Mode            FakeMode
	Delay           time.Duration
	TTL             time.Duration
	ForceCloseAfter time.Duration
	Error           *RemoteError
	Now             func() time.Time
	ScriptResults   map[string]any
	ScriptFunc      func(ctx context.Context, method string, params json.RawMessage) (any, *RemoteError)
	CaptureEvents   []capture.Event
	// CaptureCapabilities overrides the capabilities reported by
	// capture.start. When unavailable the fake emits a provider_unavailable
	// summary rather than a successful empty capture.
	CaptureCapabilities *capture.Capabilities
	// CaptureHook drives a scripted capture stream. It runs while the capture
	// is active and receives a stop channel closed by capture.stop/close.
	CaptureHook func(ctx context.Context, params CaptureParams, emit func(capture.Event) bool, stop <-chan struct{})

	mu       sync.Mutex
	opens    int
	suspends int
	resumes  int
}

// NewFakeLauncher creates a FakeLauncher in mode.
func NewFakeLauncher(mode FakeMode) *FakeLauncher {
	return &FakeLauncher{Mode: mode}
}

// Counts returns open, suspend, and resume call counts.
func (l *FakeLauncher) Counts() (opens, suspends, resumes int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.opens, l.suspends, l.resumes
}

// Open implements Launcher.
func (l *FakeLauncher) Open(ctx context.Context, req ScopeRequest, suspend SuspendFunc) (*Client, error) {
	if err := req.Validate(); err != nil {
		return nil, &RemoteError{Code: CodeInvalidParams, Message: "invalid scope request"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mode := l.Mode
	if mode == "" {
		mode = FakeAllow
	}
	l.mu.Lock()
	l.opens++
	l.mu.Unlock()

	var resume func()
	if suspend != nil {
		resume = suspend()
		l.mu.Lock()
		l.suspends++
		l.mu.Unlock()
	}
	if resume != nil {
		defer func() {
			resume()
			l.mu.Lock()
			l.resumes++
			l.mu.Unlock()
		}()
	}

	switch mode {
	case FakeDeny:
		if l.Error != nil {
			return nil, cloneRemote(l.Error)
		}
		return nil, &RemoteError{Code: CodeAccessDenied, Message: "authorization denied"}
	case FakeMissingHelper:
		return nil, &RemoteError{Code: CodeHelperUnavailable, Message: "helper not installed"}
	case FakeDelayedOpen:
		if l.Delay > 0 {
			timer := time.NewTimer(l.Delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}

	now := l.now()
	ttl := l.TTL
	if ttl <= 0 {
		switch {
		case mode == FakeExpiry:
			ttl = time.Second
		case req.Kind == ScopeAction:
			ttl = 2 * time.Minute
		default:
			ttl = 30 * time.Minute
		}
	}
	sessionID := fmt.Sprintf("fake-session-%d", fakeSessionCounter.Add(1))
	grant := ScopeGrant{
		Session:    sessionID,
		Kind:       req.Kind,
		ExpiresAt:  now.Add(ttl),
		Operations: OperationsForKind(req.Kind),
	}
	serverConn, clientConn := net.Pipe()
	state := &fakeServer{
		launcher: l,
		conn:     serverConn,
		grant:    grant,
		req:      req,
		now:      l.now,
		mode:     mode,
	}
	go state.run()

	client := NewClient(clientConn)
	handshakeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := client.Ping(handshakeCtx); err != nil {
		_ = client.Close()
		return nil, err
	}
	if _, err := client.Open(handshakeCtx, req); err != nil {
		_ = client.Close()
		return nil, err
	}
	if mode == FakeForcedClose {
		delay := l.ForceCloseAfter
		if delay <= 0 {
			delay = 10 * time.Millisecond
		}
		go func() {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
				state.forceClose()
			case <-client.Done():
			}
		}()
	}
	return client, nil
}

func (l *FakeLauncher) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func cloneRemote(r *RemoteError) *RemoteError {
	if r == nil {
		return nil
	}
	return &RemoteError{Code: r.Code, Message: r.Message}
}

type fakeServer struct {
	launcher *FakeLauncher
	conn     net.Conn
	grant    ScopeGrant
	req      ScopeRequest
	now      func() time.Time
	mode     FakeMode

	writeMu sync.Mutex
	closeMu sync.Once

	mu         sync.Mutex
	opened     bool
	actionDone bool
	capture    *fakeCapture
	closing    bool
}

type fakeCapture struct {
	id     uint64
	cancel chan struct{}
	once   sync.Once
	done   chan struct{}
}

func (c *fakeCapture) stop() bool {
	stopped := false
	c.once.Do(func() {
		stopped = true
		close(c.cancel)
	})
	return stopped
}

func (s *fakeServer) forceClose() {
	s.closeMu.Do(func() {
		s.mu.Lock()
		if s.capture != nil {
			s.capture.stop()
		}
		s.mu.Unlock()
		_ = s.conn.Close()
	})
}

func (s *fakeServer) write(resp Response) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return WriteResponse(s.conn, resp)
}

func (s *fakeServer) run() {
	defer s.forceClose()
	for {
		payload, err := ReadFrame(s.conn, MaxRequestBytes)
		if err != nil {
			return
		}
		env, err := DecodeEnvelope(payload)
		if err != nil {
			_ = s.write(NewErrorResponse(0, &RemoteError{Code: CodeInvalidRequest, Message: "invalid request"}))
			continue
		}
		if env.Method == MethodOpen {
			if err := s.handleOpen(env); err != nil {
				return
			}
			continue
		}
		if env.Method == MethodPing && !s.isOpened() {
			if err := s.writeResult(env.ID, PingResult{Version: ProtocolVersion, HelperVersion: "fake"}); err != nil {
				return
			}
			continue
		}
		if !s.isOpened() || env.Session != s.grant.Session {
			if err := s.writeError(env.ID, CodeOutOfScope, "invalid session"); err != nil {
				return
			}
			continue
		}
		if !s.now().Before(s.grant.ExpiresAt) {
			_ = s.writeError(env.ID, CodeSessionExpired, "session expired")
			continue
		}
		if s.isActionDone() {
			if err := s.writeError(env.ID, CodeSessionClosed, "session closed"); err != nil {
				return
			}
			continue
		}
		if !IsAllowlistedMethod(env.Method) {
			if err := s.writeError(env.ID, CodeUnknownMethod, "unknown method"); err != nil {
				return
			}
			continue
		}
		if !s.grant.Allows(env.Method) {
			if err := s.writeError(env.ID, CodeOutOfScope, "method not allowed for scope"); err != nil {
				return
			}
			continue
		}
		switch env.Method {
		case MethodClose:
			if err := s.handleClose(env); err != nil {
				return
			}
			return
		case MethodCaptureStart:
			if err := s.handleCaptureStart(env); err != nil {
				return
			}
		case MethodCaptureStop:
			if err := s.handleCaptureStop(env); err != nil {
				return
			}
		case MethodActionExecute:
			if err := s.handleActionExecute(env); err != nil {
				return
			}
		default:
			if err := s.handleScripted(env); err != nil {
				return
			}
		}
	}
}

func (s *fakeServer) isOpened() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opened
}

func (s *fakeServer) isActionDone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.actionDone
}

func (s *fakeServer) markActionDone() {
	s.mu.Lock()
	s.actionDone = true
	s.mu.Unlock()
}

func (s *fakeServer) handleOpen(env Envelope) error {
	req, err := DecodeScopeRequest(env.Params)
	if err != nil || req.Kind != s.req.Kind {
		return s.writeError(env.ID, CodeInvalidParams, "invalid scope request")
	}
	s.mu.Lock()
	if s.opened {
		s.mu.Unlock()
		return s.writeError(env.ID, CodeOutOfScope, "session already open")
	}
	s.opened = true
	s.req = req
	s.mu.Unlock()
	if err := s.writeResult(env.ID, s.grant); err != nil {
		return err
	}
	if s.mode == FakeForcedClose && s.launcher.ForceCloseAfter == 0 {
		// Close only after Open has its response queued; the default path uses
		// a short timer in FakeLauncher.Open. Immediate mode is triggered by
		// the caller with ForceCloseAfter <= 0 through forceClose below.
	}
	return nil
}

func (s *fakeServer) handleClose(env Envelope) error {
	if err := s.writeResult(env.ID, CloseResult{Closed: true}); err != nil {
		return err
	}
	s.forceClose()
	return nil
}

func (s *fakeServer) writeResult(id uint64, result any) error {
	resp, err := NewResultResponse(id, result)
	if err != nil {
		resp = NewErrorResponse(id, &RemoteError{Code: CodeInternalError, Message: "marshal failed"})
	}
	return s.write(resp)
}

func (s *fakeServer) writeError(id uint64, code, message string) error {
	return s.write(NewErrorResponse(id, &RemoteError{Code: code, Message: message}))
}

func (s *fakeServer) handleActionExecute(env Envelope) error {
	var empty struct{}
	if err := DecodeParams(env.Params, &empty); err != nil {
		return s.writeError(env.ID, CodeInvalidParams, "invalid parameters")
	}
	if s.launcher.ScriptFunc != nil {
		result, rerr := s.launcher.ScriptFunc(context.Background(), env.Method, env.Params)
		if rerr != nil {
			return s.writeError(env.ID, rerr.Code, rerr.Message)
		}
		if err := s.writeResult(env.ID, result); err != nil {
			return err
		}
		s.markActionDone()
		return nil
	}
	if s.launcher.ScriptResults != nil {
		if value, ok := s.launcher.ScriptResults[env.Method]; ok {
			if remote, ok := value.(*RemoteError); ok {
				return s.writeError(env.ID, remote.Code, remote.Message)
			}
			if _, ok := value.(error); ok {
				return s.writeError(env.ID, CodeInternalError, "scripted error")
			}
			if err := s.writeResult(env.ID, value); err != nil {
				return err
			}
			s.markActionDone()
			return nil
		}
	}
	s.mu.Lock()
	req := s.req
	s.mu.Unlock()
	if s.grant.Kind != ScopeAction || req.Action == nil ||
		req.Action.Kind != model.ActionSignalProcess || req.Action.Process == nil {
		return s.writeError(env.ID, CodeOutOfScope, "action not allowed for scope")
	}
	now := s.now()
	result := model.ActionResult{
		Kind:       req.Action.Kind,
		State:      model.Measured,
		Accepted:   true,
		Sent:       true,
		ObservedAt: now,
		Presence: model.ProcessPresence{
			State:      model.Measured,
			ObservedAt: now,
		},
	}
	if err := s.writeResult(env.ID, result); err != nil {
		return err
	}
	s.markActionDone()
	return nil
}

func (s *fakeServer) handleScripted(env Envelope) error {
	if s.launcher.ScriptFunc != nil {
		result, rerr := s.launcher.ScriptFunc(context.Background(), env.Method, env.Params)
		if rerr != nil {
			return s.writeError(env.ID, rerr.Code, rerr.Message)
		}
		return s.writeResult(env.ID, result)
	}
	if s.launcher.ScriptResults != nil {
		if value, ok := s.launcher.ScriptResults[env.Method]; ok {
			if remote, ok := value.(*RemoteError); ok {
				return s.writeError(env.ID, remote.Code, remote.Message)
			}
			if err, ok := value.(error); ok {
				_ = err
				return s.writeError(env.ID, CodeInternalError, "scripted error")
			}
			return s.writeResult(env.ID, value)
		}
	}
	now := s.now()
	switch env.Method {
	case MethodPing:
		return s.writeResult(env.ID, PingResult{Version: ProtocolVersion, HelperVersion: "fake"})
	case MethodDetail:
		if s.grant.Kind != ScopeProcess || s.req.Process == nil {
			return s.writeError(env.ID, CodeOutOfScope, "method not allowed for scope")
		}
		return s.writeResult(env.ID, model.ProcessDetail{
			State:      model.Measured,
			ObservedAt: now,
			Process:    model.Process{ID: *s.req.Process, RowState: model.Measured},
		})
	case MethodThreads:
		if s.grant.Kind != ScopeProcess {
			return s.writeError(env.ID, CodeOutOfScope, "method not allowed for scope")
		}
		return s.writeResult(env.ID, model.ThreadList{State: model.Measured, ObservedAt: now})
	case MethodSockets:
		return s.writeResult(env.ID, SocketResult{
			Snapshot: model.SocketSnapshot{State: model.Measured, ObservedAt: now},
		})
	case MethodProxy:
		if s.grant.Kind != ScopeProcess {
			return s.writeError(env.ID, CodeOutOfScope, "method not allowed for scope")
		}
		return s.writeResult(env.ID, model.ProxyEnvReading{State: model.Measured, ObservedAt: now})
	case MethodContainer:
		if s.grant.Kind != ScopeContainer || s.req.Container == nil {
			return s.writeError(env.ID, CodeOutOfScope, "method not allowed for scope")
		}
		return s.writeResult(env.ID, model.ContainerSnapshot{
			State:      model.Measured,
			ObservedAt: now,
			Containers: []model.Container{{
				ID:        s.req.Container.ContainerID,
				StartedAt: s.req.Container.StartedAt,
				DataState: model.Measured,
			}},
		})
	default:
		return s.writeError(env.ID, CodeUnknownMethod, "unknown method")
	}
}

func (s *fakeServer) handleCaptureStart(env Envelope) error {
	params, err := DecodeCaptureParams(env.Params)
	if err != nil {
		return s.writeError(env.ID, CodeInvalidParams, "invalid capture parameters")
	}
	normalizedDuration := params.Duration
	if normalizedDuration == 0 {
		normalizedDuration = capture.DefaultDuration
	}
	caps := capture.Capabilities{
		Available: true,
		Provider:  "fake",
		ByteScope: capture.ByteScopeSocketAppBytes,
	}
	if s.launcher.CaptureCapabilities != nil {
		caps = *s.launcher.CaptureCapabilities
		caps.Reasons = append([]model.Reading[string](nil), caps.Reasons...)
	}
	s.mu.Lock()
	if s.capture != nil {
		s.mu.Unlock()
		return s.writeError(env.ID, CodeConcurrencyLimit, "capture already active")
	}
	cap := &fakeCapture{id: env.ID, cancel: make(chan struct{}), done: make(chan struct{})}
	s.capture = cap
	s.mu.Unlock()

	if err := s.writeResult(env.ID, CaptureStartResult{Capabilities: caps, Duration: normalizedDuration}); err != nil {
		cap.stop()
		return err
	}
	writeEvent := func(ev capture.Event) bool {
		resp, err := NewEventResponse(env.ID, ev)
		if err != nil {
			return false
		}
		return s.write(resp) == nil
	}
	if !caps.Available {
		msg := "capture provider unavailable"
		if len(caps.Reasons) > 0 && caps.Reasons[0].Reason != "" {
			msg = caps.Reasons[0].Reason
		}
		writeEvent(capture.Event{Summary: &capture.CaptureSummary{
			Reason:    capture.ReasonProviderUnavailable,
			Message:   msg,
			Provider:  caps.Provider,
			ByteScope: caps.ByteScope,
			StartedAt: s.now(),
			EndedAt:   s.now(),
			Duration:  normalizedDuration,
		}})
		s.mu.Lock()
		if s.capture == cap {
			s.capture = nil
		}
		s.mu.Unlock()
		close(cap.done)
		return nil
	}
	if hook := s.launcher.CaptureHook; hook != nil {
		go func() {
			defer close(cap.done)
			defer func() {
				s.mu.Lock()
				if s.capture == cap {
					s.capture = nil
				}
				s.mu.Unlock()
			}()
			hook(context.Background(), params, writeEvent, cap.cancel)
		}()
		return nil
	}
	events := append([]capture.Event(nil), s.launcher.CaptureEvents...)
	if len(events) == 0 || events[len(events)-1].Summary == nil {
		events = append(events, capture.Event{Summary: &capture.CaptureSummary{
			Reason:    capture.ReasonCompleted,
			Provider:  "fake",
			ByteScope: capture.ByteScopeSocketAppBytes,
			StartedAt: s.now(),
			EndedAt:   s.now(),
			Duration:  normalizedDuration,
		}})
	}
	go func() {
		defer close(cap.done)
		defer func() {
			s.mu.Lock()
			if s.capture == cap {
				s.capture = nil
			}
			s.mu.Unlock()
		}()
		for _, ev := range events {
			select {
			case <-cap.cancel:
				cancelled := capture.Event{Summary: &capture.CaptureSummary{
					Reason:   capture.ReasonCancelled,
					Provider: caps.Provider,
					Message:  "capture stopped",
				}}
				writeEvent(cancelled)
				return
			default:
			}
			if !writeEvent(ev) {
				return
			}
			if ev.Summary != nil {
				return
			}
		}
	}()
	return nil
}

func (s *fakeServer) handleCaptureStop(env Envelope) error {
	s.mu.Lock()
	cap := s.capture
	s.mu.Unlock()
	stopped := false
	if cap != nil {
		stopped = cap.stop()
	}
	return s.writeResult(env.ID, CaptureStopResult{Stopped: stopped})
}

var _ Launcher = (*FakeLauncher)(nil)
