package helper

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

type serveInstance struct {
	client     *access.Client
	clientConn net.Conn
	cancel     context.CancelFunc
	exited     chan struct{}
	errMu      sync.Mutex
	err        error
}

func startServeInstance(t *testing.T, deps Deps) *serveInstance {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	clientConn, serverConn := net.Pipe()
	s := &serveInstance{
		client:     access.NewClient(clientConn),
		clientConn: clientConn,
		cancel:     cancel,
		exited:     make(chan struct{}),
	}
	go func() {
		err := Serve(ctx, serverConn, deps)
		s.errMu.Lock()
		s.err = err
		s.errMu.Unlock()
		close(s.exited)
	}()
	t.Cleanup(func() {
		_ = s.client.Close()
		cancel()
		s.wait(t, 2*time.Second)
	})
	return s
}

func (s *serveInstance) wait(t *testing.T, timeout time.Duration) error {
	t.Helper()
	select {
	case <-s.exited:
		s.errMu.Lock()
		defer s.errMu.Unlock()
		return s.err
	case <-time.After(timeout):
		t.Fatal("Serve did not stop")
		return nil
	}
}

func TestServeWritesProtocolOnlyToStdout(t *testing.T) {
	h := newHarness(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	codeCh := make(chan int, 1)
	go func() {
		codeCh <- RunCLI(ctx, nil, 0, inR, outW, &stderr, h.deps())
	}()

	send := func(env access.Envelope) {
		t.Helper()
		if err := access.WriteEnvelope(inW, env); err != nil {
			t.Fatalf("write request: %v", err)
		}
	}
	read := func() access.Response {
		t.Helper()
		resp, err := access.ReadResponse(outR)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		if resp.V != access.ProtocolVersion {
			t.Fatalf("response version = %d", resp.V)
		}
		return resp
	}

	send(access.Envelope{V: access.ProtocolVersion, ID: 1, Method: access.MethodPing})
	pingResp := read()
	var ping access.PingResult
	if err := access.DecodeResult(pingResp, &ping); err != nil || ping.Version != access.ProtocolVersion {
		t.Fatalf("ping result = %+v, %v", ping, err)
	}

	req := h.processRequest()
	send(access.Envelope{V: access.ProtocolVersion, ID: 2, Method: access.MethodOpen, Params: marshalParams(t, req)})
	openResp := read()
	var grant access.ScopeGrant
	if err := access.DecodeResult(openResp, &grant); err != nil || grant.Kind != access.ScopeProcess || grant.Session == "" {
		t.Fatalf("open result = %+v, %v", grant, err)
	}

	send(access.Envelope{V: access.ProtocolVersion, ID: 3, Method: access.MethodDetail, Session: grant.Session})
	detailResp := read()
	var detail model.ProcessDetail
	if err := access.DecodeResult(detailResp, &detail); err != nil || detail.Process.ID != h.processID(100) {
		t.Fatalf("detail result = %+v, %v", detail, err)
	}

	if err := inW.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-codeCh:
		if code != 0 {
			t.Fatalf("RunCLI exit code = %d, stderr=%q", code, stderr.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunCLI did not stop on stdin EOF")
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr was not empty: %q", stderr.String())
	}
	// No bytes beyond valid protocol frames were emitted.
	var trailing [1]byte
	if n, err := outR.Read(trailing[:]); n != 0 || (err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe)) {
		t.Fatalf("stdout had unexpected trailing data: n=%d err=%v", n, err)
	}
	if fd := h.lastPidFD(100); fd == nil || !fd.isClosed() {
		t.Fatalf("stdin EOF did not close session descriptor: %v", fd)
	}
}

type blockingProvider struct {
	capabilities capture.Capabilities
	started      chan struct{}
	cancelled    chan struct{}
	startOnce    sync.Once
	cancelOnce   sync.Once
	requests     atomic.Int64
}

func newBlockingProvider() *blockingProvider {
	return &blockingProvider{
		capabilities: capture.Capabilities{Available: true, Provider: "blocking", ByteScope: capture.ByteScopeSocketAppBytes},
		started:      make(chan struct{}),
		cancelled:    make(chan struct{}),
	}
}

func (p *blockingProvider) Probe(ctx context.Context) (capture.Capabilities, error) {
	return p.capabilities, nil
}

func (p *blockingProvider) Capture(ctx context.Context, req capture.CaptureRequest) (<-chan capture.Event, error) {
	p.requests.Add(1)
	out := make(chan capture.Event)
	go func() {
		defer close(out)
		p.startOnce.Do(func() { close(p.started) })
		<-ctx.Done()
		p.cancelOnce.Do(func() { close(p.cancelled) })
	}()
	return out, nil
}

func rawRequest(t *testing.T, conn net.Conn, env access.Envelope) access.Response {
	t.Helper()
	if err := access.WriteEnvelope(conn, env); err != nil {
		t.Fatalf("write raw request %s: %v", env.Method, err)
	}
	resp, err := access.ReadResponse(conn)
	if err != nil {
		t.Fatalf("read raw response %s: %v", env.Method, err)
	}
	return resp
}

func TestServeEOFStopsSessionAndChildren(t *testing.T) {
	h := newHarness(t)
	provider := newBlockingProvider()
	h.provider = provider
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- Serve(ctx, serverConn, h.deps()) }()

	req := h.processRequest()
	openResp := rawRequest(t, clientConn, access.Envelope{V: access.ProtocolVersion, ID: 1, Method: access.MethodOpen, Params: marshalParams(t, req)})
	var grant access.ScopeGrant
	if err := access.DecodeResult(openResp, &grant); err != nil {
		t.Fatalf("open: %v", err)
	}
	pidfd := h.lastPidFD(100)
	captureResp := rawRequest(t, clientConn, access.Envelope{
		V:       access.ProtocolVersion,
		ID:      2,
		Method:  access.MethodCaptureStart,
		Session: grant.Session,
		Params:  []byte(`{"duration":1000000000}`),
	})
	var start access.CaptureStartResult
	if err := access.DecodeResult(captureResp, &start); err != nil {
		t.Fatalf("capture.start: %v", err)
	}
	select {
	case <-provider.started:
	case <-time.After(2 * time.Second):
		t.Fatal("capture provider did not start")
	}
	if err := clientConn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve on EOF error = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not stop after stdin EOF")
	}
	select {
	case <-provider.cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("capture provider was not cancelled on EOF")
	}
	if !pidfd.isClosed() {
		t.Fatal("session descriptor was not closed on EOF")
	}
}

type failingWriteConn struct {
	r          *bytes.Reader
	writeCalls atomic.Int32
	closed     atomic.Bool
}

func (c *failingWriteConn) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *failingWriteConn) Write(p []byte) (int, error) {
	c.writeCalls.Add(1)
	return 0, errors.New("stdout write failed")
}
func (c *failingWriteConn) Close() error {
	c.closed.Store(true)
	return nil
}

func TestStdoutFailureStopsSession(t *testing.T) {
	h := newHarness(t)
	req := h.processRequest()
	frame := mustEnvelopeFrame(t, access.Envelope{
		V:      access.ProtocolVersion,
		ID:     1,
		Method: access.MethodOpen,
		Params: marshalParams(t, req),
	})
	conn := &failingWriteConn{r: bytes.NewReader(frame)}
	serveDone := make(chan error, 1)
	go func() { serveDone <- Serve(context.Background(), conn, h.deps()) }()
	select {
	case err := <-serveDone:
		if err == nil {
			t.Fatal("Serve returned nil on stdout failure")
		}
		if errors.Is(err, access.ErrProtocolVersion) {
			t.Fatalf("unexpected protocol error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not stop on stdout failure")
	}
	if conn.writeCalls.Load() == 0 {
		t.Fatal("stdout write was never attempted")
	}
	if !conn.closed.Load() {
		t.Fatal("connection was not closed on stdout failure")
	}
	if fd := h.lastPidFD(100); fd == nil || !fd.isClosed() {
		t.Fatalf("stdout failure did not close session descriptor: %v", fd)
	}
}

func TestRateAndConcurrencyLimits(t *testing.T) {
	if DefaultRequestBurst != 32 || DefaultRequestsPerSecond != 32 || DefaultMaxConcurrent != 4 {
		t.Fatalf("limit constants = burst %d rate %v concurrent %d", DefaultRequestBurst, DefaultRequestsPerSecond, DefaultMaxConcurrent)
	}

	t.Run("rate limit", func(t *testing.T) {
		h := newHarness(t)
		inst := startServeInstance(t, h.deps())
		ctx := context.Background()
		if _, err := inst.client.Ping(ctx); err != nil {
			t.Fatalf("handshake ping: %v", err)
		}
		if _, err := inst.client.Open(ctx, h.processRequest()); err != nil {
			t.Fatalf("open: %v", err)
		}
		// Handshake ping and open consumed two of the 32-token burst.
		for i := 0; i < 30; i++ {
			if _, err := inst.client.Ping(ctx); err != nil {
				t.Fatalf("ping %d rejected before burst exhausted: %v", i, err)
			}
		}
		if _, err := inst.client.Ping(ctx); access.ErrorCode(err) != access.CodeRateLimited {
			t.Fatalf("33rd request error = %v, want rate_limited", err)
		}
		h.clock.advance(time.Second)
		if _, err := inst.client.Ping(ctx); err != nil {
			t.Fatalf("ping after rate refill: %v", err)
		}
	})

	t.Run("concurrency limit", func(t *testing.T) {
		h := newHarness(t)
		release := make(chan struct{})
		var entered atomic.Int32
		enteredCh := make(chan struct{}, 4)
		h.newReader = func(root procfs.Root) *procfs.Reader {
			return procfs.New(procfs.Options{
				Root: string(root),
				Hooks: procfs.Hooks{
					AfterStatRead: func(pid int) {
						if entered.Add(1) <= 4 {
							enteredCh <- struct{}{}
						}
						<-release
					},
				},
			})
		}
		inst := startServeInstance(t, h.deps())
		ctx := context.Background()
		if _, err := inst.client.Ping(ctx); err != nil {
			t.Fatalf("handshake ping: %v", err)
		}
		if _, err := inst.client.Open(ctx, h.processRequest()); err != nil {
			t.Fatalf("open: %v", err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := inst.client.Detail(ctx)
				errs <- err
			}()
		}
		for i := 0; i < 4; i++ {
			select {
			case <-enteredCh:
			case <-time.After(2 * time.Second):
				t.Fatal("detail requests did not enter concurrent handlers")
			}
		}
		if _, err := inst.client.Ping(ctx); access.ErrorCode(err) != access.CodeConcurrencyLimit {
			t.Fatalf("5th concurrent request error = %v, want concurrency_limit", err)
		}
		close(release)
		wg.Wait()
		close(errs)
		for i := 0; i < 4; i++ {
			err := <-errs
			if err != nil && access.ErrorCode(err) != access.CodeOutOfScope && access.ErrorCode(err) != access.CodeSessionClosed && access.ErrorCode(err) != access.CodeCanceled {
				// Detail results may race with identity/close checks; no
				// successful response is required here, only a limit check.
				t.Logf("detail error: %v", err)
			}
		}
	})
}

func TestServeProtocolAndFrameLimits(t *testing.T) {
	t.Run("version mismatch fails closed", func(t *testing.T) {
		h := newHarness(t)
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		serveDone := make(chan error, 1)
		go func() { serveDone <- Serve(context.Background(), serverConn, h.deps()) }()
		frame := mustEnvelopeFrame(t, access.Envelope{V: 1, ID: 1, Method: access.MethodPing})
		if _, err := clientConn.Write(frame); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-serveDone:
			if !errors.Is(err, access.ErrProtocolVersion) {
				t.Fatalf("Serve version mismatch error = %v, want ErrProtocolVersion", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Serve did not fail closed on version mismatch")
		}
	})

	t.Run("oversized request frame rejected", func(t *testing.T) {
		h := newHarness(t)
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		serveDone := make(chan error, 1)
		go func() { serveDone <- Serve(context.Background(), serverConn, h.deps()) }()
		header := []byte{0, 0, 0, 0}
		length := access.MaxRequestBytes + 1
		header[0] = byte(length >> 24)
		header[1] = byte(length >> 16)
		header[2] = byte(length >> 8)
		header[3] = byte(length)
		if _, err := clientConn.Write(header); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-serveDone:
			if !errors.Is(err, access.ErrFrameTooLarge) {
				t.Fatalf("Serve oversized frame error = %v, want ErrFrameTooLarge", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Serve did not reject oversized frame")
		}
	})
}

var _ = os.ErrNotExist

type blockedReadConn struct {
	release chan struct{}
	once    sync.Once
}

func (c *blockedReadConn) Read(p []byte) (int, error) {
	<-c.release
	return 0, io.EOF
}
func (c *blockedReadConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *blockedReadConn) Close() error {
	// Simulate real os.Stdin close not unblocking an in-flight pipe read.
	return nil
}
func (c *blockedReadConn) unblock() { c.once.Do(func() { close(c.release) }) }

func TestServeReturnsOnShutdownWithBlockedRead(t *testing.T) {
	h := newHarness(t)
	conn := &blockedReadConn{release: make(chan struct{})}
	defer conn.unblock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, conn, h.deps()) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve on shutdown with blocked read error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Serve blocked on stdin read after shutdown")
	}
}
