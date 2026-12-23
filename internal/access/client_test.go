package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

type testStream struct {
	events []capture.Event
}

// scriptedServer runs an in-memory access server over one end of a net.Pipe.
type scriptedServer struct {
	conn io.ReadWriteCloser
	mu   sync.Mutex
	seen []Envelope
	// handler returns a result, an error, a stream, or closes the connection.
	handler func(env Envelope) (any, *RemoteError, *testStream, bool)
}

func startScriptedServer(t *testing.T, handler func(env Envelope) (any, *RemoteError, *testStream, bool)) (*Client, *scriptedServer) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	s := &scriptedServer{conn: serverConn, handler: handler}
	go s.run()
	t.Cleanup(func() {
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	return NewClient(clientConn), s
}

func (s *scriptedServer) run() {
	defer s.conn.Close()
	for {
		payload, err := ReadFrame(s.conn, MaxRequestBytes)
		if err != nil {
			return
		}
		env, err := DecodeEnvelope(payload)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.seen = append(s.seen, env)
		s.mu.Unlock()
		result, rerr, stream, closeConn := s.handler(env)
		if closeConn {
			return
		}
		var resp Response
		if rerr != nil {
			resp = NewErrorResponse(env.ID, rerr)
		} else {
			var err error
			resp, err = NewResultResponse(env.ID, result)
			if err != nil {
				resp = NewErrorResponse(env.ID, &RemoteError{Code: CodeInternalError, Message: "marshal failed"})
			}
		}
		if err := WriteResponse(s.conn, resp); err != nil {
			return
		}
		if stream != nil {
			for _, ev := range stream.events {
				evCopy := ev
				evResp, err := NewEventResponse(env.ID, evCopy)
				if err != nil {
					return
				}
				if err := WriteResponse(s.conn, evResp); err != nil {
					return
				}
			}
		}
	}
}

func (s *scriptedServer) envelopes() []Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Envelope(nil), s.seen...)
}

func TestClientMethodsUseSessionAndOmitTargetIdentifiers(t *testing.T) {
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	grant := ScopeGrant{
		Session:    "session-1",
		Kind:       ScopeProcess,
		ExpiresAt:  now.Add(30 * time.Minute),
		Operations: OperationsForKind(ScopeProcess),
	}
	pid := testProcessID()
	caps := capture.Capabilities{Available: true, Provider: "fake", ByteScope: capture.ByteScopeSocketAppBytes}
	streamSpec := &testStream{events: []capture.Event{
		{Observation: &capture.Observation{At: now, Protocol: model.TransportTCP, Sent: 10}},
		{Coverage: &capture.Coverage{ObservedInScope: 1}},
		{Summary: &capture.CaptureSummary{Reason: capture.ReasonCompleted, Provider: "fake", ByteScope: capture.ByteScopeSocketAppBytes, Observations: 1, Flows: 1}},
	},
	}
	client, server := startScriptedServer(t, func(env Envelope) (any, *RemoteError, *testStream, bool) {
		switch env.Method {
		case "ping":
			return PingResult{Version: ProtocolVersion, HelperVersion: "test"}, nil, nil, false
		case "open":
			req, err := DecodeScopeRequest(env.Params)
			if err != nil || req.Kind != ScopeProcess || req.Process == nil || *req.Process != pid {
				return nil, &RemoteError{Code: CodeInvalidParams, Message: "bad open"}, nil, false
			}
			return grant, nil, nil, false
		case "detail":
			return model.ProcessDetail{State: model.Measured, ObservedAt: now, Process: model.Process{ID: pid}}, nil, nil, false
		case "threads":
			return model.ThreadList{State: model.Measured, ObservedAt: now, Truncated: false}, nil, nil, false
		case "sockets":
			return SocketResult{Snapshot: model.SocketSnapshot{State: model.Measured, ObservedAt: now}}, nil, nil, false
		case "proxy":
			return model.ProxyEnvReading{State: model.Measured, ObservedAt: now}, nil, nil, false
		case "container":
			return model.ContainerSnapshot{State: model.Measured, ObservedAt: now}, nil, nil, false
		case "capture.start":
			return CaptureStartResult{Capabilities: caps, Duration: 2 * time.Second}, nil, streamSpec, false
		case "capture.stop":
			return CaptureStopResult{Stopped: true}, nil, nil, false
		case "close":
			return CloseResult{Closed: true}, nil, nil, false
		default:
			return nil, &RemoteError{Code: CodeUnknownMethod, Message: "unknown method"}, nil, false
		}
	})

	ctx := context.Background()
	ping, err := client.Ping(ctx)
	if err != nil || ping.Version != ProtocolVersion {
		t.Fatalf("Ping = %+v, %v", ping, err)
	}
	opened, err := client.Open(ctx, validProcessRequest())
	if err != nil || opened.Session != grant.Session {
		t.Fatalf("Open = %+v, %v", opened, err)
	}
	if grant, ok := client.Grant(); !ok || grant.Session != "session-1" {
		t.Fatalf("Client.Grant() = %+v, %v", grant, ok)
	}
	if _, err := client.Ping(ctx); err != nil {
		t.Fatalf("session Ping error = %v", err)
	}
	detail, err := client.Detail(ctx)
	if err != nil || detail.State != model.Measured || detail.Process.ID != pid {
		t.Fatalf("Detail = %+v, %v", detail, err)
	}
	if _, err := client.Threads(ctx); err != nil {
		t.Fatalf("Threads error = %v", err)
	}
	if _, err := client.Sockets(ctx); err != nil {
		t.Fatalf("Sockets error = %v", err)
	}
	if _, err := client.Proxy(ctx); err != nil {
		t.Fatalf("Proxy error = %v", err)
	}
	if _, err := client.Container(ctx); err != nil {
		t.Fatalf("Container error = %v", err)
	}
	events, err := client.StartCapture(ctx, CaptureParams{
		Protocols:  []model.Transport{model.TransportTCP},
		Duration:   2 * time.Second,
		RemoteAddr: "127.0.0.1",
		RemotePort: 443,
	})
	if err != nil {
		t.Fatalf("StartCapture error = %v", err)
	}
	var got []capture.Event
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				goto drained
			}
			got = append(got, ev)
		case <-deadline:
			t.Fatal("capture stream did not finish")
		}
	}
drained:
	if len(got) != 3 || got[2].Summary == nil || got[2].Summary.Reason != capture.ReasonCompleted {
		t.Fatalf("capture events = %+v", got)
	}
	if err := client.StopCapture(ctx); err != nil {
		t.Fatalf("StopCapture error = %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close error = %v", err)
	}

	seen := server.envelopes()
	var captureStart Envelope
	for i, env := range seen {
		if i > 0 && env.Method != "ping" && env.Method != "open" && env.Session != "session-1" {
			t.Errorf("method %q session = %q, want session-1", env.Method, env.Session)
		}
		if env.Method == "capture.start" {
			captureStart = env
		}
	}
	if captureStart.Method == "" {
		t.Fatal("capture.start frame was not seen")
	}
	var params map[string]any
	if err := json.Unmarshal(captureStart.Params, &params); err != nil {
		t.Fatalf("capture.start params: %v", err)
	}
	for _, forbidden := range []string{"target", "pid", "netns", "container", "path", "process", "port"} {
		if _, exists := params[forbidden]; exists {
			t.Errorf("capture.start params contain target override %q: %s", forbidden, captureStart.Params)
		}
	}
}

func TestRequestIDCorrelationOutOfOrder(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	client := NewClient(clientConn)

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		// Read both requests before responding to either.
		p1, err := ReadFrame(serverConn, MaxRequestBytes)
		if err != nil {
			return
		}
		e1, err := DecodeEnvelope(p1)
		if err != nil {
			return
		}
		p2, err := ReadFrame(serverConn, MaxRequestBytes)
		if err != nil {
			return
		}
		e2, err := DecodeEnvelope(p2)
		if err != nil {
			return
		}
		// Respond to the second request first, always with the result that
		// matches that request's method.
		now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
		resultFor := func(e Envelope) any {
			switch e.Method {
			case MethodDetail:
				return model.ProcessDetail{State: model.Measured, ObservedAt: now}
			default:
				return PingResult{Version: ProtocolVersion, HelperVersion: "fake"}
			}
		}
		r2, err := NewResultResponse(e2.ID, resultFor(e2))
		if err != nil {
			return
		}
		if err := WriteResponse(serverConn, r2); err != nil {
			return
		}
		r1, err := NewResultResponse(e1.ID, resultFor(e1))
		if err != nil {
			return
		}
		_ = WriteResponse(serverConn, r1)
	}()

	var wg sync.WaitGroup
	var detail model.ProcessDetail
	var detailErr error
	var ping PingResult
	var pingErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		detail, detailErr = client.Detail(context.Background())
	}()
	go func() {
		defer wg.Done()
		ping, pingErr = client.Ping(context.Background())
	}()
	wg.Wait()
	<-serverDone
	if detailErr != nil || detail.State != model.Measured {
		t.Fatalf("Detail = %+v, %v", detail, detailErr)
	}
	if pingErr != nil || ping.Version != ProtocolVersion {
		t.Fatalf("Ping = %+v, %v", ping, pingErr)
	}
}

func TestContextCancelClosesInFlightRequest(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	client := NewClient(clientConn)

	firstSeen := make(chan Envelope, 1)
	releaseFirst := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		p, err := ReadFrame(serverConn, MaxRequestBytes)
		if err != nil {
			return
		}
		e1, err := DecodeEnvelope(p)
		if err != nil {
			return
		}
		firstSeen <- e1
		<-releaseFirst
		// A late response for the canceled request must be ignored safely.
		late, _ := NewResultResponse(e1.ID, PingResult{Version: ProtocolVersion})
		_ = WriteResponse(serverConn, late)
		// Next request should correlate normally.
		p2, err := ReadFrame(serverConn, MaxRequestBytes)
		if err != nil {
			return
		}
		e2, err := DecodeEnvelope(p2)
		if err != nil {
			return
		}
		if e2.ID == e1.ID {
			return
		}
		resp, _ := NewResultResponse(e2.ID, PingResult{Version: ProtocolVersion, HelperVersion: "after"})
		_ = WriteResponse(serverConn, resp)
	}()

	ctx, cancel := context.WithCancel(context.Background())
	callDone := make(chan error, 1)
	go func() {
		_, err := client.Ping(ctx)
		callDone <- err
	}()
	e1 := <-firstSeen
	if e1.ID == 0 {
		t.Fatal("first request ID was zero")
	}
	cancel()
	select {
	case err := <-callDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled call error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled call did not return")
	}
	client.mu.Lock()
	pending := len(client.pending)
	client.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending requests after cancel = %d, want 0", pending)
	}
	close(releaseFirst)
	ping, err := client.Ping(context.Background())
	if err != nil || ping.HelperVersion != "after" {
		t.Fatalf("Ping after cancel = %+v, %v", ping, err)
	}
	<-serverDone

	// A canceled context before dispatch sends no frame at all.
	var writes atomic.Int64
	cc, sc := net.Pipe()
	defer cc.Close()
	defer sc.Close()
	counting := &countingConn{Conn: cc, writes: &writes}
	c2 := NewClient(counting)
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if _, err := c2.Ping(ctx2); !errors.Is(err, context.Canceled) {
		t.Fatalf("already-canceled Ping error = %v", err)
	}
	if writes.Load() != 0 {
		t.Fatalf("already-canceled call wrote %d bytes, want 0", writes.Load())
	}
	// Unblock the reader goroutine for cleanup.
	_ = sc.Close()
}

type countingConn struct {
	net.Conn
	writes *atomic.Int64
}

func (c *countingConn) Write(p []byte) (int, error) {
	c.writes.Add(int64(len(p)))
	return c.Conn.Write(p)
}

func TestDeadClientFailsPendingCallsWithHelperClosed(t *testing.T) {
	client, server := startScriptedServer(t, func(env Envelope) (any, *RemoteError, *testStream, bool) {
		if env.Method == "detail" {
			return nil, nil, nil, true // close the transport mid-call
		}
		return PingResult{Version: ProtocolVersion}, nil, nil, false
	})
	_, err := client.Detail(context.Background())
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != CodeHelperClosed {
		t.Fatalf("Detail after helper close error = %v, want helper_closed", err)
	}
	_, err = client.Ping(context.Background())
	if !errors.As(err, &remote) || remote.Code != CodeHelperClosed {
		t.Fatalf("subsequent Ping error = %v, want helper_closed", err)
	}
	_ = server
}

func TestClientCloseClosesPipesAndHelperSeesEOF(t *testing.T) {
	client, server := startScriptedServer(t, func(env Envelope) (any, *RemoteError, *testStream, bool) {
		return PingResult{Version: ProtocolVersion}, nil, nil, false
	})
	if _, err := client.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	// Close is idempotent.
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	// Pending calls fail with helper_closed after close.
	_, err := client.Ping(context.Background())
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != CodeHelperClosed {
		t.Fatalf("Ping after Close error = %v, want helper_closed", err)
	}
	_ = server
}

func TestProtocolVersionMismatchFailsClosedOnClient(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	client := NewClient(clientConn)
	go func() {
		if _, err := ReadFrame(serverConn, MaxRequestBytes); err != nil {
			return
		}
		payload := []byte(`{"v":2,"id":1,"result":{"version":2}}`)
		_ = WriteFrame(serverConn, payload, MaxResponseBytes)
	}()
	_, err := client.Ping(context.Background())
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != CodeProtocolVersion {
		t.Fatalf("Ping version mismatch error = %v, want protocol_version_mismatch", err)
	}
	if _, err := client.Ping(context.Background()); !errors.As(err, &remote) || remote.Code != CodeHelperClosed {
		t.Fatalf("Ping after protocol failure error = %v, want helper_closed", err)
	}
}

func TestDecodeScopeRequestRejectsTrailingData(t *testing.T) {
	raw, _ := json.Marshal(validProcessRequest())
	raw = append(raw, []byte(" true")...)
	if _, err := DecodeScopeRequest(raw); err == nil {
		t.Fatal("DecodeScopeRequest accepted trailing data")
	}
	if _, err := DecodeScopeRequest(bytes.Repeat([]byte(" "), MaxRequestBytes+1)); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized ScopeRequest error = %v", err)
	}
}

func TestClientCloseWritesEOFToHelper(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()
	sawEOF := make(chan struct{})
	sawCloseFrame := make(chan string, 1)
	go func() {
		defer close(sawEOF)
		for {
			payload, err := ReadFrame(serverConn, MaxRequestBytes)
			if err != nil {
				return
			}
			env, err := DecodeEnvelope(payload)
			if err != nil {
				return
			}
			if env.Method == MethodClose {
				select {
				case sawCloseFrame <- env.Session:
				default:
				}
				continue // keep reading until the client closes its pipe
			}
			resp, err := NewResultResponse(env.ID, PingResult{Version: ProtocolVersion, HelperVersion: "raw"})
			if err != nil {
				return
			}
			if err := WriteResponse(serverConn, resp); err != nil {
				return
			}
		}
	}()

	client := NewClient(clientConn)
	if _, err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-sawEOF:
	case <-time.After(2 * time.Second):
		t.Fatal("helper did not observe EOF after Close")
	}
	select {
	case <-sawCloseFrame:
	case <-time.After(time.Second):
		// The close frame is best-effort; pipe EOF is the required contract.
	}
}

func TestPendingRequestMapIsBounded(t *testing.T) {
	client := NewClient(&blackholeConn{closed: make(chan struct{})})
	defer client.Close()
	var wg sync.WaitGroup
	errs := make(chan error, MaxPendingRequests)
	for i := 0; i < MaxPendingRequests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.Ping(context.Background())
			errs <- err
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		client.mu.Lock()
		n := len(client.pending)
		client.mu.Unlock()
		if n == MaxPendingRequests {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pending requests = %d, want %d", n, MaxPendingRequests)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := client.Ping(context.Background()); accessErrorCode(err) != CodeConcurrencyLimit {
		t.Fatalf("overflow request error = %v, want concurrency_limit", err)
	}
	_ = client.Close()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pending calls did not return after Close")
	}
	close(errs)
	for err := range errs {
		if err == nil || accessErrorCode(err) != CodeHelperClosed {
			t.Fatalf("pending call after Close error = %v, want helper_closed", err)
		}
	}
}

func accessErrorCode(err error) string { return ErrorCode(err) }

type blackholeConn struct {
	mu     sync.Mutex
	closed chan struct{}
	once   sync.Once
}

func (c *blackholeConn) Read(p []byte) (int, error) {
	<-c.closed
	return 0, io.EOF
}

func (c *blackholeConn) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, io.ErrClosedPipe
	default:
		return len(p), nil
	}
}

func (c *blackholeConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}
