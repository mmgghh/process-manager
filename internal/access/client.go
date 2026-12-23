package access

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

const captureSubscriberBuffer = 128

type callResult struct {
	resp Response
	err  *RemoteError
}

type pendingCall struct {
	ch chan callResult
}

type captureSub struct {
	ch chan capture.Event
}

// Client owns one helper connection and a bounded map of correlated
// in-flight request IDs. All methods after open rely on the helper session's
// immutable scope and accept no target identifiers.
type Client struct {
	conn io.ReadWriteCloser

	writeMu sync.Mutex
	mu      sync.Mutex

	nextID     uint64
	pending    map[uint64]*pendingCall
	streams    map[uint64]*captureSub
	closed     bool
	terminated bool
	grant      ScopeGrant
	hasGrant   bool
	session    string

	connCloseOnce sync.Once
	done          chan struct{}
}

// NewClient starts a client reader loop on conn. The connection is closed by
// Close or when the reader loop observes helper EOF/transport failure.
func NewClient(conn io.ReadWriteCloser) *Client {
	c := &Client{
		conn:    conn,
		pending: make(map[uint64]*pendingCall),
		streams: make(map[uint64]*captureSub),
		done:    make(chan struct{}),
	}
	if conn == nil {
		c.closed = true
		c.terminated = true
		close(c.done)
		return c
	}
	go c.readLoop()
	return c
}

// Done is closed when the client reader loop terminates.
func (c *Client) Done() <-chan struct{} { return c.done }

// Grant returns the active scope grant, if open succeeded.
func (c *Client) Grant() (ScopeGrant, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasGrant {
		return ScopeGrant{}, false
	}
	grant := c.grant
	grant.Operations = append([]Operation(nil), c.grant.Operations...)
	return grant, true
}

func (c *Client) readLoop() {
	defer close(c.done)
	for {
		resp, err := ReadResponse(c.conn)
		if err != nil {
			c.failRead(err)
			return
		}
		c.dispatch(resp)
	}
}

func (c *Client) failRead(err error) {
	remote := &RemoteError{Code: CodeHelperClosed, Message: "helper closed"}
	switch {
	case errors.Is(err, ErrProtocolVersion):
		remote = &RemoteError{Code: CodeProtocolVersion, Message: "protocol version mismatch"}
	case errors.Is(err, ErrFrameTooLarge), errors.Is(err, ErrInvalidResponse),
		errors.Is(err, ErrInvalidFrame), errors.Is(err, ErrTrailingData),
		errors.Is(err, ErrInvalidUTF8):
		remote = &RemoteError{Code: CodeInvalidResponse, Message: "invalid helper response"}
	}
	c.terminate(remote, true)
}

func (c *Client) terminate(remote *RemoteError, closeConn bool) {
	if remote == nil {
		remote = &RemoteError{Code: CodeHelperClosed, Message: "helper closed"}
	}
	c.mu.Lock()
	if c.terminated {
		c.mu.Unlock()
		if closeConn {
			c.closeConn()
		}
		return
	}
	c.terminated = true
	c.closed = true
	calls := c.pending
	c.pending = make(map[uint64]*pendingCall)
	streams := c.streams
	c.streams = make(map[uint64]*captureSub)
	for _, call := range calls {
		select {
		case call.ch <- callResult{err: remote}:
		default:
		}
	}
	for _, sub := range streams {
		failSub(sub, remote)
	}
	c.mu.Unlock()
	if closeConn {
		c.closeConn()
	}
}

func failSub(sub *captureSub, remote *RemoteError) {
	message := "helper closed"
	if remote != nil && remote.Message != "" {
		message = remote.Message
	}
	if remote != nil && remote.Code != CodeHelperClosed {
		message = remote.Code
	}
	ev := capture.Event{Summary: &capture.CaptureSummary{
		Reason:  capture.ReasonProviderError,
		Message: message,
	}}
	select {
	case sub.ch <- ev:
	default:
	}
	close(sub.ch)
}

func (c *Client) dispatch(resp Response) {
	if resp.Event != nil {
		c.dispatchEvent(resp)
		return
	}
	c.mu.Lock()
	call := c.pending[resp.ID]
	if call != nil {
		delete(c.pending, resp.ID)
	}
	c.mu.Unlock()
	if call == nil {
		return
	}
	select {
	case call.ch <- callResult{resp: resp}:
	default:
	}
}

func (c *Client) dispatchEvent(resp Response) {
	ev := *resp.Event
	summary := ev.Summary != nil
	c.mu.Lock()
	sub := c.streams[resp.ID]
	if sub == nil {
		c.mu.Unlock()
		return
	}
	if summary {
		delete(c.streams, resp.ID)
	}
	select {
	case sub.ch <- ev:
	default:
		// Bounded memory: a consumer that stops draining cannot grow the
		// client without bound. Terminate this stream rather than block the
		// reader loop that also serves control responses.
		if !summary {
			delete(c.streams, resp.ID)
			summary = true
			failSub(sub, &RemoteError{Code: CodeInternalError, Message: "capture stream overflow"})
			c.mu.Unlock()
			return
		}
	}
	if summary {
		close(sub.ch)
	}
	c.mu.Unlock()
}

func (c *Client) closeConn() {
	c.connCloseOnce.Do(func() {
		if c.conn != nil {
			_ = c.conn.Close()
		}
	})
}

func (c *Client) removePending(id uint64, call *pendingCall) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if current, ok := c.pending[id]; ok && current == call {
		delete(c.pending, id)
		return true
	}
	return false
}

func (c *Client) removeStream(id uint64) {
	c.mu.Lock()
	sub := c.streams[id]
	if sub != nil {
		delete(c.streams, id)
		close(sub.ch)
	}
	c.mu.Unlock()
}

func (c *Client) prepare(ctx context.Context, method string, params any, withStream bool) (uint64, *pendingCall, *captureSub, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return 0, nil, nil, nil, err
	}
	var raw json.RawMessage
	if params != nil {
		data, err := json.Marshal(params)
		if err != nil {
			return 0, nil, nil, nil, &RemoteError{Code: CodeInvalidParams, Message: "invalid request parameters"}
		}
		raw = data
	}

	c.mu.Lock()
	if c.closed || c.terminated {
		c.mu.Unlock()
		return 0, nil, nil, nil, &RemoteError{Code: CodeHelperClosed, Message: "helper closed"}
	}
	if len(c.pending) >= MaxPendingRequests {
		c.mu.Unlock()
		return 0, nil, nil, nil, &RemoteError{Code: CodeConcurrencyLimit, Message: "too many pending requests"}
	}
	if withStream && len(c.streams) >= 1 {
		c.mu.Unlock()
		return 0, nil, nil, nil, &RemoteError{Code: CodeConcurrencyLimit, Message: "capture already active"}
	}
	id := c.nextID + 1
	if id == 0 {
		id = 1
	}
	c.nextID = id
	call := &pendingCall{ch: make(chan callResult, 1)}
	c.pending[id] = call
	var sub *captureSub
	if withStream {
		sub = &captureSub{ch: make(chan capture.Event, captureSubscriberBuffer)}
		c.streams[id] = sub
	}
	session := c.session
	c.mu.Unlock()

	env := Envelope{V: ProtocolVersion, ID: id, Method: method, Session: session, Params: raw}
	frame, err := EncodeEnvelope(env)
	if err != nil {
		c.removePending(id, call)
		if withStream {
			c.removeStream(id)
		}
		if errors.Is(err, ErrFrameTooLarge) {
			return 0, nil, nil, nil, &RemoteError{Code: CodeRequestTooLarge, Message: "request frame too large"}
		}
		return 0, nil, nil, nil, &RemoteError{Code: CodeInvalidParams, Message: "invalid request parameters"}
	}
	if err := ctx.Err(); err != nil {
		c.removePending(id, call)
		if withStream {
			c.removeStream(id)
		}
		return 0, nil, nil, nil, err
	}

	c.writeMu.Lock()
	c.mu.Lock()
	closed := c.closed || c.terminated
	c.mu.Unlock()
	if closed {
		c.writeMu.Unlock()
		c.removePending(id, call)
		if withStream {
			c.removeStream(id)
		}
		return 0, nil, nil, nil, &RemoteError{Code: CodeHelperClosed, Message: "helper closed"}
	}
	writeErr := writeRawFrame(c.conn, frame)
	c.writeMu.Unlock()
	if writeErr != nil {
		c.removePending(id, call)
		if withStream {
			c.removeStream(id)
		}
		remote := &RemoteError{Code: CodeHelperClosed, Message: "helper closed"}
		c.terminate(remote, true)
		return 0, nil, nil, nil, remote
	}
	return id, call, sub, frame, nil
}

func (c *Client) doCall(ctx context.Context, method string, params any, out any) error {
	id, call, _, _, err := c.prepare(ctx, method, params, false)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case res := <-call.ch:
		if res.err != nil {
			return res.err
		}
		if res.resp.Error != nil {
			return res.resp.Error
		}
		if out != nil {
			return DecodeResult(res.resp, out)
		}
		return nil
	case <-ctx.Done():
		c.removePending(id, call)
		return ctx.Err()
	}
}

// Open creates the helper session for one immutable scope.
func (c *Client) Open(ctx context.Context, req ScopeRequest) (ScopeGrant, error) {
	if err := req.Validate(); err != nil {
		return ScopeGrant{}, &RemoteError{Code: CodeInvalidParams, Message: "invalid scope request"}
	}
	c.mu.Lock()
	hasGrant := c.hasGrant
	c.mu.Unlock()
	if hasGrant {
		return ScopeGrant{}, &RemoteError{Code: CodeOutOfScope, Message: "session already open"}
	}
	var grant ScopeGrant
	if err := c.doCall(ctx, MethodOpen, req, &grant); err != nil {
		return ScopeGrant{}, err
	}
	if grant.Session == "" || grant.Kind != req.Kind || grant.ExpiresAt.IsZero() || len(grant.Operations) == 0 {
		remote := &RemoteError{Code: CodeInvalidResponse, Message: "invalid scope grant"}
		c.terminate(remote, true)
		return ScopeGrant{}, remote
	}
	c.mu.Lock()
	if c.closed || c.terminated {
		c.mu.Unlock()
		return ScopeGrant{}, &RemoteError{Code: CodeHelperClosed, Message: "helper closed"}
	}
	c.grant = grant
	c.hasGrant = true
	c.session = grant.Session
	c.mu.Unlock()
	return grant, nil
}

// Ping checks the protocol/helper handshake and session heartbeat.
func (c *Client) Ping(ctx context.Context) (PingResult, error) {
	var result PingResult
	if err := c.doCall(ctx, MethodPing, nil, &result); err != nil {
		return PingResult{}, err
	}
	if result.Version != ProtocolVersion {
		remote := &RemoteError{Code: CodeProtocolVersion, Message: "protocol version mismatch"}
		c.terminate(remote, true)
		return PingResult{}, remote
	}
	return result, nil
}

// ExecuteAction runs the scope's single pinned elevated action. The request
// takes no parameters; the helper session owns the validated target.
func (c *Client) ExecuteAction(ctx context.Context) (model.ActionResult, error) {
	var result model.ActionResult
	if err := c.doCall(ctx, MethodActionExecute, nil, &result); err != nil {
		return model.ActionResult{}, err
	}
	if err := result.Validate(); err != nil {
		return model.ActionResult{}, &RemoteError{Code: CodeInvalidResponse, Message: "invalid action result"}
	}
	return result, nil
}

// Detail requests restricted process details for the pinned process scope.
func (c *Client) Detail(ctx context.Context) (model.ProcessDetail, error) {
	var result model.ProcessDetail
	err := c.doCall(ctx, MethodDetail, nil, &result)
	return result, err
}

// Threads requests the thread list for the pinned process scope.
func (c *Client) Threads(ctx context.Context) (model.ThreadList, error) {
	var result model.ThreadList
	err := c.doCall(ctx, MethodThreads, nil, &result)
	return result, err
}

// Sockets requests the scoped socket table and ownership map.
func (c *Client) Sockets(ctx context.Context) (SocketResult, error) {
	var result SocketResult
	err := c.doCall(ctx, MethodSockets, nil, &result)
	return result, err
}

// Proxy requests only redacted proxy environment keys for the pinned process.
func (c *Client) Proxy(ctx context.Context) (model.ProxyEnvReading, error) {
	var result model.ProxyEnvReading
	err := c.doCall(ctx, MethodProxy, nil, &result)
	return result, err
}

// Container requests the pinned container snapshot for a container scope.
func (c *Client) Container(ctx context.Context) (model.ContainerSnapshot, error) {
	var result model.ContainerSnapshot
	err := c.doCall(ctx, MethodContainer, nil, &result)
	return result, err
}

// StartCapture starts one session-scoped metadata capture stream. The helper
// always uses the session's pinned target; params carries filters only.
func (c *Client) StartCapture(ctx context.Context, params CaptureParams) (<-chan capture.Event, error) {
	_, events, err := c.StartCaptureInfo(ctx, params)
	return events, err
}

// StartCaptureInfo starts a capture and returns the capabilities reported in
// the start response before any stream event is consumed.
func (c *Client) StartCaptureInfo(ctx context.Context, params CaptureParams) (CaptureStartResult, <-chan capture.Event, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CaptureStartResult{}, nil, err
	}
	if err := ValidateCaptureParams(params); err != nil {
		return CaptureStartResult{}, nil, &RemoteError{Code: CodeInvalidParams, Message: "invalid capture parameters"}
	}
	id, call, sub, _, err := c.prepare(ctx, MethodCaptureStart, params, true)
	if err != nil {
		return CaptureStartResult{}, nil, err
	}
	select {
	case res := <-call.ch:
		if res.err != nil {
			c.removeStream(id)
			return CaptureStartResult{}, nil, res.err
		}
		if res.resp.Error != nil {
			c.removeStream(id)
			return CaptureStartResult{}, nil, res.resp.Error
		}
		var start CaptureStartResult
		if err := DecodeResult(res.resp, &start); err != nil {
			c.removeStream(id)
			return CaptureStartResult{}, nil, err
		}
		return start, sub.ch, nil
	case <-ctx.Done():
		c.removePending(id, call)
		c.removeStream(id)
		return CaptureStartResult{}, nil, ctx.Err()
	}
}

// StopCapture stops the active session capture early.
func (c *Client) StopCapture(ctx context.Context) error {
	var result CaptureStopResult
	return c.doCall(ctx, MethodCaptureStop, nil, &result)
}

// Close closes the helper connection so the helper observes EOF, fails all
// pending calls with helper_closed, and is idempotent.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	alreadyTerminated := c.terminated
	c.terminated = true
	calls := c.pending
	c.pending = make(map[uint64]*pendingCall)
	streams := c.streams
	c.streams = make(map[uint64]*captureSub)
	session := c.session
	remoteErr := &RemoteError{Code: CodeHelperClosed, Message: "helper closed"}
	for _, call := range calls {
		select {
		case call.ch <- callResult{err: remoteErr}:
		default:
		}
	}
	for _, sub := range streams {
		failSub(sub, remoteErr)
	}
	c.mu.Unlock()

	if !alreadyTerminated {
		c.bestEffortCloseFrame(session)
	}
	c.closeConn()
	select {
	case <-c.done:
	case <-time.After(200 * time.Millisecond):
	}
	return nil
}

func (c *Client) bestEffortCloseFrame(session string) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		frame, err := EncodeEnvelope(Envelope{V: ProtocolVersion, ID: 0, Method: MethodClose, Session: session})
		if err == nil && c.conn != nil {
			_ = writeRawFrame(c.conn, frame)
		}
	}()
	select {
	case <-done:
	case <-time.After(50 * time.Millisecond):
		c.closeConn()
		select {
		case <-done:
		case <-time.After(200 * time.Millisecond):
		}
	}
}
