package access

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
)

func writeRawServerFrame(t *testing.T, conn net.Conn, frame []byte) {
	t.Helper()
	if _, err := conn.Write(frame); err != nil {
		t.Logf("server write ended: %v", err)
	}
}

func rawResponseFrame(payload []byte) []byte {
	out := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(out[:4], uint32(len(payload)))
	copy(out[4:], payload)
	return out
}

func TestClientRejectsMalformedAndOversizedResponses(t *testing.T) {
	headerOnlyOversized := make([]byte, 4)
	binary.BigEndian.PutUint32(headerOnlyOversized, MaxResponseBytes+1)

	oversizedEventResp, err := NewEventResponse(1, capture.Event{Summary: &capture.CaptureSummary{
		Reason:  capture.ReasonCompleted,
		Message: strings.Repeat("x", MaxStreamEventBytes),
	}})
	if err != nil {
		t.Fatal(err)
	}
	oversizedEventPayload, err := json.Marshal(oversizedEventResp)
	if err != nil {
		t.Fatal(err)
	}
	if len(oversizedEventPayload) <= MaxStreamEventBytes || len(oversizedEventPayload) >= MaxResponseBytes {
		t.Fatalf("oversized event payload size = %d", len(oversizedEventPayload))
	}

	cases := []struct {
		name   string
		server func(conn net.Conn)
	}{
		{"invalid json", func(c net.Conn) { writeRawServerFrame(t, c, rawResponseFrame([]byte(`not-json`))) }},
		{"trailing json", func(c net.Conn) {
			writeRawServerFrame(t, c, rawResponseFrame([]byte(`{"v":1,"id":1,"result":{}} {}`)))
		}},
		{"unknown response field", func(c net.Conn) {
			writeRawServerFrame(t, c, rawResponseFrame([]byte(`{"v":1,"id":1,"result":{},"x":1}`)))
		}},
		{"missing result or error", func(c net.Conn) {
			writeRawServerFrame(t, c, rawResponseFrame([]byte(`{"v":1,"id":1}`)))
		}},
		{"error with extra result", func(c net.Conn) {
			writeRawServerFrame(t, c, rawResponseFrame([]byte(`{"v":1,"id":1,"result":{},"error":{"code":"x","message":"safe"}}`)))
		}},
		{"event with result", func(c net.Conn) {
			writeRawServerFrame(t, c, rawResponseFrame([]byte(`{"v":1,"id":1,"result":{},"event":{"summary":{"reason":"completed"}}}`)))
		}},
		{"invalid utf8", func(c net.Conn) {
			writeRawServerFrame(t, c, rawResponseFrame([]byte("{\"v\":1,\"id\":1,\"result\":{\"x\":\"\xff\"}}")))
		}},
		{"malformed error message control chars", func(c net.Conn) {
			writeRawServerFrame(t, c, rawResponseFrame([]byte("{\"v\":1,\"id\":1,\"error\":{\"code\":\"x\",\"message\":\"bad\\nmessage\"}}")))
		}},
		{"declared oversized response frame", func(c net.Conn) {
			// Only the header is sent; the client must reject before trying to
			// allocate or read 1 MiB+.
			writeRawServerFrame(t, c, headerOnlyOversized)
		}},
		{"oversized stream event", func(c net.Conn) {
			writeRawServerFrame(t, c, rawResponseFrame(oversizedEventPayload))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			defer clientConn.Close()
			client := NewClient(clientConn)
			go func() {
				defer serverConn.Close()
				_, _ = ReadFrame(serverConn, MaxRequestBytes)
				tc.server(serverConn)
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err := client.Ping(ctx)
			if err == nil {
				t.Fatal("malformed response was accepted")
			}
			if code := ErrorCode(err); code != CodeInvalidResponse {
				t.Fatalf("malformed %s error code = %q (%v), want invalid_response", tc.name, code, err)
			}
			select {
			case <-client.Done():
			case <-time.After(time.Second):
				t.Fatal("client reader did not terminate after malformed response")
			}
			if _, err := client.Ping(context.Background()); ErrorCode(err) != CodeHelperClosed {
				t.Fatalf("Ping after malformed response error = %v, want helper_closed", err)
			}
		})
	}
}

func TestClientMalformedStreamEventTerminatesCaptureStream(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	client := NewClient(clientConn)
	go func() {
		defer serverConn.Close()
		payload, err := ReadFrame(serverConn, MaxRequestBytes)
		if err != nil {
			return
		}
		env, err := DecodeEnvelope(payload)
		if err != nil {
			return
		}
		startResp, err := NewResultResponse(env.ID, CaptureStartResult{
			Capabilities: capture.Capabilities{Available: true, Provider: "fake", ByteScope: capture.ByteScopeSocketAppBytes},
			Duration:     time.Second,
		})
		if err != nil {
			return
		}
		if err := WriteResponse(serverConn, startResp); err != nil {
			return
		}
		// A stream event frame with an empty event object is invalid.
		badPayload := []byte(`{"v":1,"id":` + uintText(env.ID) + `,"event":{}}`)
		writeRawServerFrame(t, serverConn, rawResponseFrame(badPayload))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, events, err := client.StartCaptureInfo(ctx, CaptureParams{Duration: time.Second})
	if err != nil {
		t.Fatalf("StartCaptureInfo: %v", err)
	}
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatal("stream closed without terminal error summary")
		}
		if ev.Summary == nil || ev.Summary.Reason != capture.ReasonProviderError {
			t.Fatalf("malformed event produced %+v, want provider_error summary", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for stream termination")
	}
	if _, ok := <-events; ok {
		t.Fatal("stream remained open after malformed event")
	}
}

func uintText(v uint64) string {
	const digits = "0123456789"
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = digits[v%10]
		v /= 10
	}
	return string(buf[i:])
}

func TestClientRejectsOversizedCaptureResponseAndParams(t *testing.T) {
	longMessage := strings.Repeat("s", MaxStreamEventBytes+32)
	ev := capture.Event{Summary: &capture.CaptureSummary{
		Reason: capture.ReasonProviderError, Message: longMessage,
	}}
	resp, err := NewEventResponse(1, ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteResponse(&countingWriter{}, resp); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized stream event error = %v, want ErrFrameTooLarge", err)
	}
	client := NewClient(nil)
	if _, _, err := client.StartCaptureInfo(context.Background(), CaptureParams{Duration: 500 * time.Millisecond}); ErrorCode(err) != CodeInvalidParams {
		t.Fatalf("out-of-range capture duration error = %v, want invalid_params", err)
	}
	if _, _, err := client.StartCaptureInfo(context.Background(), CaptureParams{Duration: time.Second}); ErrorCode(err) != CodeHelperClosed {
		t.Fatalf("capture on closed client error = %v, want helper_closed", err)
	}
	if err := client.StopCapture(context.Background()); ErrorCode(err) != CodeHelperClosed {
		t.Fatalf("stop on closed client error = %v, want helper_closed", err)
	}
}

type countingWriter struct{ n int }

func (w *countingWriter) Write(p []byte) (int, error) { w.n += len(p); return len(p), nil }
