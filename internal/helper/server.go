// Package helper implements the root-only stdio helper server and immutable
// scope sessions.
package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/buildinfo"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/sockets"
	"github.com/mmgghh/process-manager/internal/systemd"
	"golang.org/x/sys/unix"
)

// PidFD is a pinned process descriptor that signals process exit. Real
// sessions use pidfd_open; tests inject deterministic fakes.
type PidFD interface {
	FD() int
	Exited() bool
	SendSignal(sig unix.Signal) error
	Close() error
}

// DockerClient is the minimal GET-only Docker surface used by container
// scopes. *docker.Client satisfies it.
type DockerClient interface {
	Container(ctx context.Context, id string) model.Container
	Snapshot(ctx context.Context) model.ContainerSnapshot
	Close()
}

// Deps carries production functions plus deterministic test seams. Zero
// values select production behavior.
type Deps struct {
	ProcRoot             procfs.Root
	NewReader            func(procfs.Root) *procfs.Reader
	Now                  func() time.Time
	TTL                  time.Duration
	IdleTimeout          time.Duration
	ActionObserveTimeout time.Duration

	MaxConcurrent      int
	RequestBurst       int
	RequestsPerSecond  float64
	SessionCheckPeriod time.Duration

	OpenPidFD             func(int) (PidFD, error)
	UnitActionRestarter   func() systemd.Restarter
	DockerActionRestarter func(model.DockerEngine) docker.ActionRestarter
	OpenHostNetNS         func() (int, uint64, error)
	OpenNetNS             func(int) (int, uint64, error)
	CloseFD               func(int) error
	WithNetNS             func(int, func() error) error
	DumpSockets           func(context.Context) (model.SocketSnapshot, error)
	Owners                func(procfs.Root, model.SocketSnapshot, sockets.OwnerFilter) model.OwnerMap

	DockerFactory   func(model.DockerEngine) DockerClient
	Lstat           func(string) (os.FileInfo, error)
	ResolveCgroupID func(procfs.Root, int) (uint64, error)

	// CaptureProvider is the Task 15 capture hook. When nil, capture.start
	// reports provider_unavailable instead of fabricating an empty capture.
	CaptureProvider capture.Provider
	HelperVersion   string

	// PrepareServing runs before Serve in CLI serving mode. Tests inject a
	// no-op to avoid process-global umask/chdir/environment changes.
	PrepareServing func() error
}

func (d Deps) resolved() Deps {
	if d.ProcRoot == "" {
		d.ProcRoot = procfs.DefaultRoot
	}
	if d.NewReader == nil {
		d.NewReader = func(root procfs.Root) *procfs.Reader {
			return procfs.New(procfs.Options{Root: string(root)})
		}
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.TTL <= 0 {
		d.TTL = DefaultTTL
	}
	if d.IdleTimeout <= 0 {
		d.IdleTimeout = DefaultIdleTimeout
	}
	if d.ActionObserveTimeout <= 0 {
		d.ActionObserveTimeout = action.DefaultObserveTimeout
	}
	if d.MaxConcurrent <= 0 {
		d.MaxConcurrent = DefaultMaxConcurrent
	}
	if d.RequestBurst <= 0 {
		d.RequestBurst = DefaultRequestBurst
	}
	if d.RequestsPerSecond <= 0 {
		d.RequestsPerSecond = DefaultRequestsPerSecond
	}
	if d.SessionCheckPeriod <= 0 {
		d.SessionCheckPeriod = DefaultSessionCheckPeriod
	}
	if d.OpenPidFD == nil {
		d.OpenPidFD = openPidFD
	}
	if d.UnitActionRestarter == nil {
		d.UnitActionRestarter = systemd.NewSystemRestarter
	}
	if d.DockerActionRestarter == nil {
		d.DockerActionRestarter = docker.NewActionRestarter
	}
	if d.OpenHostNetNS == nil {
		d.OpenHostNetNS = openHostNetNS
	}
	if d.OpenNetNS == nil {
		d.OpenNetNS = openPIDNetNS
	}
	if d.CloseFD == nil {
		d.CloseFD = func(fd int) error {
			if fd < 0 {
				return nil
			}
			return closeFD(fd)
		}
	}
	if d.WithNetNS == nil {
		if d.DumpSockets != nil {
			// Tests injecting only a socket dump fake do not need a real
			// setns syscall against a fake descriptor.
			d.WithNetNS = func(_ int, fn func() error) error { return fn() }
		} else {
			d.WithNetNS = sockets.WithNetNS
		}
	}
	if d.DumpSockets == nil {
		d.DumpSockets = sockets.Dump
	}
	if d.Owners == nil {
		d.Owners = sockets.Owners
	}
	if d.DockerFactory == nil {
		d.DockerFactory = defaultDockerFactory
	}
	if d.Lstat == nil {
		d.Lstat = os.Lstat
	}
	if d.ResolveCgroupID == nil {
		d.ResolveCgroupID = defaultResolveCgroupID
	}
	if d.HelperVersion == "" {
		d.HelperVersion = buildinfo.Version
	}
	return d
}

// Session is one immutable scoped helper session.
type Session interface {
	Handle(ctx context.Context, method string, params []byte) (any, *access.RemoteError)
	Close() error
	Grant() access.ScopeGrant
	PinnedTarget() model.CaptureTarget
}

// Serve runs the helper stdio protocol until ctx cancellation, EOF, a close
// request, or a stdout/write failure. It terminates the session and releases
// descriptors/capture synchronously on every exit path.
func Serve(ctx context.Context, conn io.ReadWriteCloser, deps Deps) error {
	if conn == nil {
		return errors.New("helper: nil connection")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d := deps.resolved()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	limiter := newRateLimiter(d.RequestsPerSecond, d.RequestBurst, d.Now)
	sem := make(chan struct{}, d.MaxConcurrent)
	var wg sync.WaitGroup

	var writeMu sync.Mutex
	writeResp := func(resp access.Response) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return access.WriteResponse(conn, resp)
	}

	var fatalMu sync.Mutex
	var fatalErr error
	setFatal := func(err error) {
		if err == nil {
			return
		}
		fatalMu.Lock()
		if fatalErr == nil {
			fatalErr = err
		}
		fatalMu.Unlock()
	}
	getFatal := func() error {
		fatalMu.Lock()
		defer fatalMu.Unlock()
		return fatalErr
	}

	var sessMu sync.Mutex
	var current Session
	getSession := func() Session {
		sessMu.Lock()
		defer sessMu.Unlock()
		return current
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	shutdown := func() {
		stopOnce.Do(func() {
			cancel()
			close(stopCh)
			sess := getSession()
			if sess != nil {
				_ = sess.Close()
			}
			_ = conn.Close()
		})
	}

	serveDone := make(chan struct{})
	defer func() {
		close(serveDone)
		shutdown()
		wg.Wait()
	}()

	go func() {
		select {
		case <-ctx.Done():
			shutdown()
		case <-serveDone:
		}
	}()

	// Periodically terminate an expired/idle session even when the client is
	// silent. Request handling also checks expiry before every method.
	stopTicker := make(chan struct{})
	go func() {
		ticker := time.NewTicker(d.SessionCheckPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				sess := getSession()
				if checker, ok := sess.(interface{ expiredNow() bool }); ok && checker.expiredNow() {
					shutdown()
					return
				}
			case <-stopCh:
				return
			case <-stopTicker:
				return
			}
		}
	}()
	defer close(stopTicker)

	waitStreamClosed := func(st *CaptureStream, timeout time.Duration) {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		for {
			select {
			case _, ok := <-st.Events:
				if !ok {
					return
				}
			case <-timer.C:
				return
			}
		}
	}
	stopStream := func(st *CaptureStream) {
		st.cancelCapture()
		waitStreamClosed(st, 5*time.Second)
		st.releaseCapture()
	}

	handleStream := func(id uint64, st *CaptureStream) {
		resp, err := access.NewResultResponse(id, st.Start)
		if err != nil {
			if werr := writeResp(access.NewErrorResponse(id, &access.RemoteError{Code: access.CodeInternalError, Message: "response encoding failed"})); werr != nil {
				setFatal(werr)
				shutdown()
			}
			stopStream(st)
			return
		}
		if werr := writeResp(resp); werr != nil {
			setFatal(werr)
			shutdown()
			stopStream(st)
			return
		}
		sawSummary := false
		for {
			select {
			case <-runCtx.Done():
				// Cancel and wait for the provider to reap its backend and
				// remove temporary scripts before Serve returns and the helper
				// process exits.
				stopStream(st)
				return
			case ev, ok := <-st.Events:
				if !ok {
					if !sawSummary {
						summary := capture.Event{Summary: &capture.CaptureSummary{
							Reason:  capture.ReasonProviderError,
							Message: "capture ended without summary",
						}}
						if r, e := access.NewEventResponse(id, summary); e == nil {
							if werr := writeResp(r); werr != nil {
								setFatal(werr)
								shutdown()
							}
						}
					}
					st.cancelCapture()
					st.releaseCapture()
					return
				}
				if ev.Summary != nil {
					sawSummary = true
				}
				evResp, err := access.NewEventResponse(id, ev)
				if err != nil {
					st.cancelCapture()
					summary := capture.Event{Summary: &capture.CaptureSummary{
						Reason:  capture.ReasonProviderError,
						Message: "invalid capture event",
					}}
					if r, e := access.NewEventResponse(id, summary); e == nil {
						_ = writeResp(r)
					}
					waitStreamClosed(st, 5*time.Second)
					st.releaseCapture()
					return
				}
				if werr := writeResp(evResp); werr != nil {
					if errors.Is(werr, access.ErrFrameTooLarge) {
						st.cancelCapture()
						summary := capture.Event{Summary: &capture.CaptureSummary{
							Reason:  capture.ReasonProviderError,
							Message: "stream event too large",
						}}
						if r, e := access.NewEventResponse(id, summary); e == nil {
							if werr2 := writeResp(r); werr2 != nil {
								setFatal(werr2)
								shutdown()
							}
						}
						waitStreamClosed(st, 5*time.Second)
						st.releaseCapture()
						return
					}
					setFatal(werr)
					shutdown()
					stopStream(st)
					return
				}
				if sawSummary {
					// Ensure the provider goroutine has completed its deferred
					// backend cleanup before the stream handler releases the run.
					st.cancelCapture()
					waitStreamClosed(st, 5*time.Second)
					st.releaseCapture()
					return
				}
			}
		}
	}

	writeError := func(id uint64, code, message string) error {
		return writeResp(access.NewErrorResponse(id, &access.RemoteError{Code: code, Message: message}))
	}

	type frameRead struct {
		payload []byte
		err     error
	}
	frames := make(chan frameRead, 1)
	go func() {
		for {
			payload, err := access.ReadFrame(conn, access.MaxRequestBytes)
			select {
			case frames <- frameRead{payload: payload, err: err}:
			case <-stopCh:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	for {
		var payload []byte
		var err error
		select {
		case <-stopCh:
			return getFatal()
		case fr := <-frames:
			select {
			case <-stopCh:
				return getFatal()
			default:
			}
			payload, err = fr.payload, fr.err
		}
		if err != nil {
			select {
			case <-stopCh:
				return getFatal()
			default:
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
				return getFatal()
			}
			return err
		}
		env, derr := access.DecodeEnvelope(payload)
		if derr != nil {
			if errors.Is(derr, access.ErrProtocolVersion) {
				setFatal(derr)
				return derr
			}
			var partial struct {
				V  int    `json:"v"`
				ID uint64 `json:"id"`
			}
			_ = json.Unmarshal(payload, &partial)
			if partial.V != 0 && partial.V != access.ProtocolVersion {
				setFatal(access.ErrProtocolVersion)
				return access.ErrProtocolVersion
			}
			if werr := writeError(partial.ID, access.CodeInvalidRequest, "invalid request"); werr != nil {
				setFatal(werr)
				return werr
			}
			continue
		}
		if !limiter.allow() {
			if werr := writeError(env.ID, access.CodeRateLimited, "rate limit exceeded"); werr != nil {
				setFatal(werr)
				return werr
			}
			continue
		}

		if env.Method == access.MethodOpen {
			if env.Session != "" {
				if werr := writeError(env.ID, access.CodeInvalidParams, "open must not include a session"); werr != nil {
					setFatal(werr)
					return werr
				}
				continue
			}
			if getSession() != nil {
				if werr := writeError(env.ID, access.CodeOutOfScope, "session already open"); werr != nil {
					setFatal(werr)
					return werr
				}
				continue
			}
			req, err := access.DecodeScopeRequest(env.Params)
			if err != nil {
				if werr := writeError(env.ID, access.CodeInvalidParams, "invalid scope request"); werr != nil {
					setFatal(werr)
					return werr
				}
				continue
			}
			sess, rerr := OpenScope(runCtx, req, d)
			if rerr != nil {
				if werr := writeError(env.ID, rerr.Code, rerr.Message); werr != nil {
					setFatal(werr)
					return werr
				}
				continue
			}
			sessMu.Lock()
			current = sess
			sessMu.Unlock()
			resp, err := access.NewResultResponse(env.ID, sess.Grant())
			if err != nil {
				_ = sess.Close()
				if werr := writeError(env.ID, access.CodeInternalError, "response encoding failed"); werr != nil {
					setFatal(werr)
					return werr
				}
				continue
			}
			if werr := writeResp(resp); werr != nil {
				setFatal(werr)
				return werr
			}
			continue
		}

		sess := getSession()
		if sess == nil {
			if env.Method == access.MethodPing && env.Session == "" {
				resp, err := access.NewResultResponse(env.ID, access.PingResult{
					Version:       access.ProtocolVersion,
					HelperVersion: d.HelperVersion,
				})
				if err != nil {
					resp = access.NewErrorResponse(env.ID, &access.RemoteError{Code: access.CodeInternalError, Message: "response encoding failed"})
				}
				if werr := writeResp(resp); werr != nil {
					setFatal(werr)
					return werr
				}
				continue
			}
			if werr := writeError(env.ID, access.CodeOutOfScope, "no active session"); werr != nil {
				setFatal(werr)
				return werr
			}
			continue
		}
		if env.Session != sess.Grant().Session {
			if werr := writeError(env.ID, access.CodeOutOfScope, "invalid session"); werr != nil {
				setFatal(werr)
				return werr
			}
			continue
		}
		if env.Method == access.MethodClose {
			res, rerr := sess.Handle(runCtx, env.Method, env.Params)
			if rerr != nil {
				if werr := writeError(env.ID, rerr.Code, rerr.Message); werr != nil {
					setFatal(werr)
					return werr
				}
				continue
			}
			resp, err := access.NewResultResponse(env.ID, res)
			if err != nil {
				resp = access.NewErrorResponse(env.ID, &access.RemoteError{Code: access.CodeInternalError, Message: "response encoding failed"})
			}
			if werr := writeResp(resp); werr != nil {
				setFatal(werr)
				return werr
			}
			return getFatal()
		}
		if !access.IsAllowlistedMethod(env.Method) {
			if werr := writeError(env.ID, access.CodeUnknownMethod, "unknown method"); werr != nil {
				setFatal(werr)
				return werr
			}
			continue
		}

		select {
		case sem <- struct{}{}:
		default:
			if werr := writeError(env.ID, access.CodeConcurrencyLimit, "too many concurrent requests"); werr != nil {
				setFatal(werr)
				return werr
			}
			continue
		}
		actionSession, isActionRequest := sess.(*session)
		if isActionRequest && env.Method == access.MethodActionExecute {
			actionSession.beginActionRequest()
		}
		wg.Add(1)
		go func(env access.Envelope, s Session) {
			defer wg.Done()
			defer func() { <-sem }()
			if isActionRequest && env.Method == access.MethodActionExecute {
				defer actionSession.endActionRequest()
			}
			res, rerr := s.Handle(runCtx, env.Method, env.Params)
			if rerr != nil {
				if werr := writeError(env.ID, rerr.Code, rerr.Message); werr != nil {
					setFatal(werr)
					shutdown()
				}
				return
			}
			if st, ok := res.(*CaptureStream); ok {
				handleStream(env.ID, st)
				return
			}
			resp, err := access.NewResultResponse(env.ID, res)
			if err != nil {
				resp = access.NewErrorResponse(env.ID, &access.RemoteError{Code: access.CodeInternalError, Message: "response encoding failed"})
			}
			if werr := writeResp(resp); werr != nil {
				setFatal(werr)
				shutdown()
				return
			}
			if rerr == nil && env.Method == access.MethodActionExecute && s.Grant().Kind == access.ScopeAction {
				_ = s.Close()
			}
		}(env, sess)
	}
}
