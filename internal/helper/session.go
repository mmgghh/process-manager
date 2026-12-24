package helper

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/systemd"
)

const captureSessionGrace = 20 * time.Second

type captureRun struct {
	cancel      context.CancelFunc
	mu          sync.Mutex
	stopped     bool
	releaseOnce sync.Once
}

func (r *captureRun) stop() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return false
	}
	r.stopped = true
	if r.cancel != nil {
		r.cancel()
	}
	return true
}

func (r *captureRun) cancelNow() {
	if r.cancel != nil {
		r.cancel()
	}
}

// CaptureStream is the session-scoped capture stream returned by
// Session.Handle("capture.start", ...). Serve writes Start as the response and
// then forwards Events as stream frames on the same request ID.
type CaptureStream struct {
	Start   access.CaptureStartResult
	Events  <-chan capture.Event
	cancel  context.CancelFunc
	release func()
}

func (c *CaptureStream) cancelCapture() {
	if c != nil && c.cancel != nil {
		c.cancel()
	}
}

func (c *CaptureStream) releaseCapture() {
	if c != nil && c.release != nil {
		c.release()
	}
}

type session struct {
	deps   Deps
	grant  access.ScopeGrant
	kind   access.ScopeKind
	root   procfs.Root
	now    func() time.Time
	ttl    time.Duration
	idle   time.Duration
	opened time.Time
	last   time.Time

	baseCtx    context.Context
	baseCancel context.CancelFunc

	ioMu      sync.RWMutex
	mu        sync.Mutex
	closeOnce sync.Once
	closed    bool
	closeErr  error

	pidFD  PidFD
	procID model.ProcessID
	reader *procfs.Reader

	actionTarget          *model.ProcessTarget
	actionUnitTarget      *model.UnitTarget
	actionContainerTarget *model.ContainerTarget
	actionExecuted        bool
	actionInFlight        bool
	actionRequests        int
	unitRestarter         systemd.Restarter

	netnsFD    int
	netnsInode uint64
	portScope  model.PortScope

	docker          DockerClient
	engine          engineSocketIdentity
	containerScope  model.ContainerScope
	containerInited bool

	captureMu sync.Mutex
	capture   *captureRun
}

func newSession(req access.ScopeRequest, deps Deps) (*session, *access.RemoteError) {
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, &access.RemoteError{Code: access.CodeInternalError, Message: "session creation failed"}
	}
	now := deps.Now()
	baseCtx, baseCancel := context.WithCancel(context.Background())
	ttl := deps.TTL
	idle := deps.IdleTimeout
	if req.Kind == access.ScopeAction {
		ttl = actionSessionTTL
		idle = actionSessionIdleTimeout
	}
	s := &session{
		deps:       deps,
		kind:       req.Kind,
		root:       deps.ProcRoot,
		now:        deps.Now,
		ttl:        ttl,
		idle:       idle,
		opened:     now,
		last:       now,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
		netnsFD:    -1,
		grant: access.ScopeGrant{
			Session:    hex.EncodeToString(idBytes),
			Kind:       req.Kind,
			ExpiresAt:  now.Add(ttl),
			Operations: access.OperationsForKind(req.Kind),
		},
	}
	return s, nil
}

// OpenScope validates and opens one immutable pinned helper scope.
func OpenScope(ctx context.Context, req access.ScopeRequest, deps Deps) (Session, *access.RemoteError) {
	if ctx == nil {
		ctx = context.Background()
	}
	d := deps.resolved()
	if err := req.Validate(); err != nil {
		return nil, &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid scope request"}
	}
	if err := ctx.Err(); err != nil {
		return nil, &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
	}
	s, rerr := newSession(req, d)
	if rerr != nil {
		return nil, rerr
	}
	switch req.Kind {
	case access.ScopeProcess:
		rerr = s.openProcessScope(ctx, req.Process)
	case access.ScopePort:
		rerr = s.openPortScope(ctx, req.Port)
	case access.ScopeContainer:
		rerr = s.openContainerScope(ctx, req.Container)
	case access.ScopeAction:
		rerr = s.openActionScope(ctx, req.Action)
	default:
		rerr = &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid scope request"}
	}
	if rerr != nil {
		_ = s.Close()
		return nil, rerr
	}
	return s, nil
}

func (s *session) Grant() access.ScopeGrant {
	s.mu.Lock()
	defer s.mu.Unlock()
	grant := s.grant
	grant.Operations = append([]access.Operation(nil), s.grant.Operations...)
	return grant
}

func (s *session) PinnedTarget() model.CaptureTarget {
	if s == nil {
		return model.CaptureTarget{}
	}
	switch s.kind {
	case access.ScopeProcess:
		id := s.procID
		return model.CaptureTarget{Process: &id}
	case access.ScopePort:
		scope := s.portScope
		scope.Protocols = append([]model.Transport(nil), s.portScope.Protocols...)
		return model.CaptureTarget{Port: &scope}
	case access.ScopeContainer:
		scope := s.containerScope
		return model.CaptureTarget{Container: &scope}
	default:
		return model.CaptureTarget{}
	}
}

func (s *session) expireLocked(now time.Time) *access.RemoteError {
	if s.closed {
		return &access.RemoteError{Code: access.CodeSessionClosed, Message: "session closed"}
	}
	if s.actionInFlight {
		// The action itself may stop or restart the pinned target; expiry
		// checks must not cancel the in-flight one-shot action.
		return nil
	}
	if !now.Before(s.grant.ExpiresAt) {
		s.closed = true
		return &access.RemoteError{Code: access.CodeSessionExpired, Message: "session expired"}
	}
	if s.idle > 0 && now.Sub(s.last) >= s.idle {
		s.closed = true
		return &access.RemoteError{Code: access.CodeSessionExpired, Message: "session idle timeout"}
	}
	if s.pidFD != nil && s.pidFD.Exited() {
		if s.capture != nil {
			// Let the active capture provider observe target exit and emit its
			// terminal target_exited summary; the next check closes the session.
			return nil
		}
		s.closed = true
		return &access.RemoteError{Code: access.CodeOutOfScope, Message: "target exited"}
	}
	return nil
}

func (s *session) expiredNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.actionInFlight || s.actionRequests > 0 {
		// An in-flight one-shot action must deliver its typed result; after it
		// completes the server closes the session normally.
		return false
	}
	if s.closed {
		return true
	}
	now := s.now()
	if !now.Before(s.grant.ExpiresAt) {
		s.closed = true
		return true
	}
	if s.idle > 0 && now.Sub(s.last) >= s.idle {
		s.closed = true
		return true
	}
	if s.pidFD != nil && s.pidFD.Exited() {
		if s.capture != nil {
			// The capture provider polls the target and emits target_exited;
			// avoid closing the connection before that terminal summary.
			return false
		}
		s.closed = true
		return true
	}
	return false
}

// beginActionRequest and endActionRequest keep the session ticker from
// cancelling an action request while it is being dispatched and its typed
// response is written.
func (s *session) beginActionRequest() {
	s.mu.Lock()
	s.actionRequests++
	s.mu.Unlock()
}

func (s *session) endActionRequest() {
	s.mu.Lock()
	if s.actionRequests > 0 {
		s.actionRequests--
	}
	s.mu.Unlock()
}

// Handle executes one allowlisted, scope-checked method. All target
// identifiers come from the immutable session; params are strictly decoded on
// every call and forged fields are rejected before any lookup.
func (s *session) Handle(ctx context.Context, method string, params []byte) (any, *access.RemoteError) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.ioMu.RLock()
	now := s.now()
	s.mu.Lock()
	if s.actionExecuted {
		s.mu.Unlock()
		s.ioMu.RUnlock()
		return nil, &access.RemoteError{Code: access.CodeSessionClosed, Message: "session closed"}
	}
	preErr := s.expireLocked(now)
	if preErr == nil {
		s.last = now
	}
	s.mu.Unlock()
	if preErr != nil {
		s.ioMu.RUnlock()
		_ = s.Close()
		return nil, preErr
	}
	if !access.IsAllowlistedMethod(method) {
		s.ioMu.RUnlock()
		return nil, &access.RemoteError{Code: access.CodeUnknownMethod, Message: "unknown method"}
	}
	if !s.grant.Allows(method) {
		s.ioMu.RUnlock()
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "method not allowed for scope"}
	}
	res, rerr := s.dispatch(ctx, method, json.RawMessage(params))
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	s.ioMu.RUnlock()
	if closed {
		_ = s.Close()
	}
	return res, rerr
}

func (s *session) dispatch(ctx context.Context, method string, params json.RawMessage) (any, *access.RemoteError) {
	switch method {
	case access.MethodPing:
		if rerr := decodeNoParams(params); rerr != nil {
			return nil, rerr
		}
		return access.PingResult{Version: access.ProtocolVersion, HelperVersion: s.deps.HelperVersion}, nil
	case access.MethodClose:
		if rerr := decodeNoParams(params); rerr != nil {
			return nil, rerr
		}
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		return access.CloseResult{Closed: true}, nil
	}
	switch s.kind {
	case access.ScopeProcess:
		return s.handleProcess(ctx, method, params)
	case access.ScopePort:
		return s.handlePort(ctx, method, params)
	case access.ScopeContainer:
		return s.handleContainer(ctx, method, params)
	case access.ScopeAction:
		return s.handleAction(ctx, method, params)
	default:
		return nil, &access.RemoteError{Code: access.CodeOutOfScope, Message: "method not allowed for scope"}
	}
}

func decodeNoParams(params json.RawMessage) *access.RemoteError {
	var empty struct{}
	if err := access.DecodeParams(params, &empty); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid parameters"}
	}
	return nil
}

func (s *session) terminateSession(message string) *access.RemoteError {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return &access.RemoteError{Code: access.CodeOutOfScope, Message: message}
}

func validateCaptureParams(params json.RawMessage) *access.RemoteError {
	if _, err := access.DecodeCaptureParams(params); err != nil {
		return &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid capture parameters"}
	}
	return nil
}

func (s *session) handleCaptureStart(ctx context.Context, params json.RawMessage) (any, *access.RemoteError) {
	parsed, err := access.DecodeCaptureParams(params)
	if err != nil {
		return nil, &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid capture parameters"}
	}
	provider := s.deps.CaptureProvider
	if provider == nil {
		return nil, &access.RemoteError{Code: access.CodeUnavailable, Message: "capture provider unavailable"}
	}
	req := capture.CaptureRequest{
		Target:     s.PinnedTarget(),
		Protocols:  append([]model.Transport(nil), parsed.Protocols...),
		Duration:   parsed.Duration,
		RemotePort: parsed.RemotePort,
	}
	if parsed.RemoteAddr != "" {
		addr, perr := netip.ParseAddr(parsed.RemoteAddr)
		if perr != nil || addr.Zone() != "" {
			return nil, &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid capture parameters"}
		}
		req.RemoteAddr = addr
	}
	normalized, nerr := capture.NormalizeRequest(req)
	if nerr != nil {
		return nil, &access.RemoteError{Code: access.CodeInvalidParams, Message: "invalid capture parameters"}
	}
	caps, perr := provider.Probe(ctx)
	if perr != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
		}
		return nil, &access.RemoteError{Code: access.CodeUnavailable, Message: "capture provider unavailable"}
	}

	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, &access.RemoteError{Code: access.CodeSessionClosed, Message: "session closed"}
	}
	if s.capture != nil {
		s.mu.Unlock()
		return nil, &access.RemoteError{Code: access.CodeConcurrencyLimit, Message: "capture already active"}
	}
	s.mu.Unlock()

	// The provider enforces the active duration timer after attach; this
	// helper-side deadline is a bounded backstop that includes startup and
	// teardown grace.
	capCtx, cancel := context.WithTimeout(s.baseCtx, normalized.Duration+captureSessionGrace)
	events, cerr := provider.Capture(capCtx, normalized)
	if cerr != nil {
		cancel()
		if ctx != nil && ctx.Err() != nil {
			return nil, &access.RemoteError{Code: access.CodeCanceled, Message: "request cancelled"}
		}
		return nil, &access.RemoteError{Code: access.CodeUnavailable, Message: "capture unavailable"}
	}
	if events == nil {
		cancel()
		return nil, &access.RemoteError{Code: access.CodeUnavailable, Message: "capture unavailable"}
	}
	run := &captureRun{cancel: cancel}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		run.cancelNow()
		return nil, &access.RemoteError{Code: access.CodeSessionClosed, Message: "session closed"}
	}
	s.capture = run
	s.mu.Unlock()
	stream := &CaptureStream{
		Start: access.CaptureStartResult{
			Capabilities: caps,
			Duration:     normalized.Duration,
		},
		Events: events,
		cancel: cancel,
		release: func() {
			s.releaseCapture(run)
		},
	}
	return stream, nil
}

func (s *session) releaseCapture(run *captureRun) {
	if run == nil {
		return
	}
	run.releaseOnce.Do(func() {
		run.cancelNow()
		s.mu.Lock()
		if s.capture == run {
			s.capture = nil
		}
		s.mu.Unlock()
	})
}

func (s *session) handleCaptureStop(params json.RawMessage) (any, *access.RemoteError) {
	if rerr := decodeNoParams(params); rerr != nil {
		return nil, rerr
	}
	s.mu.Lock()
	run := s.capture
	s.mu.Unlock()
	stopped := false
	if run != nil {
		stopped = run.stop()
	}
	return access.CaptureStopResult{Stopped: stopped}, nil
}

// Close releases the pinned descriptors, Docker client, and any capture,
// idempotently.
func (s *session) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		run := s.capture
		s.capture = nil
		s.mu.Unlock()
		if s.baseCancel != nil {
			s.baseCancel()
		}
		if run != nil {
			run.stop()
		}
		s.ioMu.Lock()
		defer s.ioMu.Unlock()
		s.mu.Lock()
		pidFD := s.pidFD
		s.pidFD = nil
		netnsFD := s.netnsFD
		s.netnsFD = -1
		dockerClient := s.docker
		s.docker = nil
		s.mu.Unlock()
		var errs []error
		if pidFD != nil {
			if err := pidFD.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if netnsFD >= 0 {
			if s.deps.CloseFD != nil {
				if err := s.deps.CloseFD(netnsFD); err != nil {
					errs = append(errs, err)
				}
			}
		}
		if dockerClient != nil {
			dockerClient.Close()
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}
