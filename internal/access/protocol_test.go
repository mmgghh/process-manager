package access

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/mmgghh/process-manager/internal/capture"
)

func frameBytes(payload []byte) []byte {
	out := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(out[:4], uint32(len(payload)))
	copy(out[4:], payload)
	return out
}

func TestUnknownJSONFieldsRejected(t *testing.T) {
	env := Envelope{
		V:      ProtocolVersion,
		ID:     1,
		Method: "ping",
		Params: json.RawMessage(`{"pid":42}`),
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeEnvelope(raw); err != nil {
		t.Fatalf("envelope structural decode failed before params decode: %v", err)
	}

	// Top-level unknown field is rejected by strict envelope decoding.
	withUnknown := `{"v":2,"id":1,"method":"ping","unexpected":true}`
	if _, err := DecodeEnvelope([]byte(withUnknown)); err == nil {
		t.Fatal("DecodeEnvelope accepted unknown top-level field")
	}

	// Response unknown field is rejected.
	respRaw := `{"v":2,"id":1,"result":{},"extra":"x"}`
	if _, err := DecodeResponse([]byte(respRaw)); err == nil {
		t.Fatal("DecodeResponse accepted unknown field")
	}

	// Nested params unknown fields are rejected strictly as well.
	paramsRaw := []byte(`{"kind":"process","process":{"boot_id":"b","pid":1,"start_ticks":1},"extra":1}`)
	if _, err := DecodeScopeRequest(paramsRaw); err == nil {
		t.Fatal("DecodeScopeRequest accepted unknown nested field")
	}

	var empty struct{}
	if err := DecodeParams(json.RawMessage(`{"pid":1}`), &empty); err == nil {
		t.Fatal("DecodeParams accepted forgeable pid field")
	}
	if err := DecodeParams(json.RawMessage(`{"pid":1}`), &struct {
		PID int `json:"pid"`
	}{}); err != nil {
		t.Fatalf("DecodeParams rejected known field: %v", err)
	}

	// Trailing data after the JSON document is rejected.
	if _, err := DecodeEnvelope([]byte(`{"v":2,"id":1,"method":"ping"} {}`)); err == nil {
		t.Fatal("DecodeEnvelope accepted trailing JSON")
	}
	if err := DecodeStrict([]byte(`{"a":1} trailing`), &struct {
		A int `json:"a"`
	}{}); err == nil {
		t.Fatal("DecodeStrict accepted trailing data")
	}
}

func TestOversizedEnvelopeRejected(t *testing.T) {
	if MaxRequestBytes != 64<<10 || MaxResponseBytes != 1<<20 || MaxStreamEventBytes != 16<<10 {
		t.Fatalf("frame limits = %d/%d/%d", MaxRequestBytes, MaxResponseBytes, MaxStreamEventBytes)
	}

	big := bytes.Repeat([]byte("a"), MaxRequestBytes+1)
	raw := append([]byte(`{"v":2,"id":1,"method":"ping","params":{"x":"`), big...)
	raw = append(raw, []byte(`"}}`)...)
	if len(raw) <= MaxRequestBytes {
		t.Fatal("test payload was not oversized")
	}
	if _, err := DecodeEnvelope(raw); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("DecodeEnvelope oversized error = %v, want ErrFrameTooLarge", err)
	}

	// Oversized declared frame length is rejected before allocation/reading.
	header := make([]byte, 4)
	binary.BigEndian.PutUint32(header, MaxRequestBytes+1)
	if _, err := ReadFrame(bytes.NewReader(header), MaxRequestBytes); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("ReadFrame oversized error = %v, want ErrFrameTooLarge", err)
	}

	// Exact limit succeeds.
	exact := bytes.Repeat([]byte(" "), MaxRequestBytes)
	if _, err := ReadFrame(bytes.NewReader(frameBytes(exact)), MaxRequestBytes); err != nil {
		t.Fatalf("ReadFrame exact-limit error = %v", err)
	}

	// Oversized responses and stream events are rejected too.
	if _, err := ReadResponse(bytes.NewReader(frameBytes(make([]byte, MaxResponseBytes+1)))); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("ReadResponse oversized error = %v, want ErrFrameTooLarge", err)
	}
	long := EventResponseForTest(1, capture.Event{Summary: &capture.CaptureSummary{Reason: capture.ReasonCompleted, Message: strings.Repeat("x", MaxStreamEventBytes)}})
	longJSON, err := json.Marshal(long)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeResponse(longJSON); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("DecodeResponse oversized stream event error = %v, want ErrFrameTooLarge", err)
	}
	if err := WriteResponse(io.Discard, long); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("WriteResponse oversized stream event error = %v, want ErrFrameTooLarge", err)
	}

	if err := WriteFrame(io.Discard, big, MaxRequestBytes); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("WriteFrame oversized error = %v, want ErrFrameTooLarge", err)
	}
}

// EventResponseForTest exposes response construction to protocol tests.
func EventResponseForTest(id uint64, event capture.Event) Response {
	resp, err := NewEventResponse(id, event)
	if err != nil {
		panic(err)
	}
	return resp
}

type chunkReader struct {
	data []byte
	max  int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := len(p)
	if n > c.max {
		n = c.max
	}
	if n > len(c.data) {
		n = len(c.data)
	}
	copy(p[:n], c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

func TestPartialAndCoalescedFramesDecode(t *testing.T) {
	env1 := Envelope{V: ProtocolVersion, ID: 1, Method: "ping"}
	env2 := Envelope{V: ProtocolVersion, ID: 2, Method: "open", Params: json.RawMessage(`{"kind":"process","process":{"boot_id":"b","pid":3,"start_ticks":4}}`)}
	raw1, err := EncodeEnvelope(env1)
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := EncodeEnvelope(env2)
	if err != nil {
		t.Fatal(err)
	}
	stream := append(append([]byte{}, raw1...), raw2...)

	// Coalesced frames in a single buffer.
	r := bytes.NewReader(stream)
	for i, want := range []Envelope{env1, env2} {
		got, err := ReadEnvelope(r)
		if err != nil {
			t.Fatalf("coalesced frame %d: %v", i, err)
		}
		if got.ID != want.ID || got.Method != want.Method {
			t.Fatalf("coalesced frame %d = %+v, want %+v", i, got, want)
		}
	}
	if _, err := ReadEnvelope(r); !errors.Is(err, io.EOF) {
		t.Fatalf("trailing read error = %v, want EOF", err)
	}

	// Byte-by-byte partial frames, including partial 4-byte headers.
	chunk := &chunkReader{data: stream, max: 1}
	for i, want := range []Envelope{env1, env2} {
		got, err := ReadEnvelope(chunk)
		if err != nil {
			t.Fatalf("partial frame %d: %v", i, err)
		}
		if got.ID != want.ID || got.Method != want.Method {
			t.Fatalf("partial frame %d = %+v, want %+v", i, got, want)
		}
	}
	if _, err := ReadEnvelope(chunk); !errors.Is(err, io.EOF) {
		t.Fatalf("partial trailing read error = %v, want EOF", err)
	}

	// Truncated payload is rejected rather than yielding a zero envelope.
	short := frameBytes([]byte(`{"v":2`))
	if _, err := ReadEnvelope(bytes.NewReader(short)); err == nil {
		t.Fatal("truncated frame accepted")
	}
}

func TestProtocolVersionIs2AndMismatchFailsClosed(t *testing.T) {
	if ProtocolVersion != 2 {
		t.Fatalf("ProtocolVersion = %d, want 2", ProtocolVersion)
	}
	if MaxRequestBytes != 64<<10 || MaxResponseBytes != 1<<20 || MaxStreamEventBytes != 16<<10 {
		t.Fatalf("frame limits = %d/%d/%d, want 64KiB/1MiB/16KiB", MaxRequestBytes, MaxResponseBytes, MaxStreamEventBytes)
	}
	for _, raw := range []string{
		`{"v":1,"id":1,"method":"ping"}`,
		`{"v":3,"id":1,"method":"ping"}`,
		`{"v":0,"id":1,"method":"ping"}`,
		`{"id":1,"method":"ping"}`,
	} {
		if _, err := DecodeEnvelope([]byte(raw)); !errors.Is(err, ErrProtocolVersion) {
			t.Errorf("DecodeEnvelope(%s) error = %v, want ErrProtocolVersion", raw, err)
		}
	}
	for _, raw := range []string{
		`{"v":1,"id":1,"result":{}}`,
		`{"v":3,"id":1,"result":{}}`,
		`{"v":0,"id":1,"result":{}}`,
	} {
		if _, err := DecodeResponse([]byte(raw)); !errors.Is(err, ErrProtocolVersion) {
			t.Errorf("DecodeResponse(%s) error = %v, want ErrProtocolVersion", raw, err)
		}
	}
	env, err := DecodeEnvelope([]byte(`{"v":2,"id":1,"method":"ping"}`))
	if err != nil || env.V != ProtocolVersion || env.Method != MethodPing {
		t.Fatalf("valid v2 envelope = %+v, %v", env, err)
	}
	resp, err := DecodeResponse([]byte(`{"v":2,"id":1,"result":{}}`))
	if err != nil || resp.V != ProtocolVersion {
		t.Fatalf("valid v2 response = %+v, %v", resp, err)
	}
}

func TestProtocolVersionMismatchFailsClosed(t *testing.T) {
	for _, raw := range []string{
		`{"v":1,"id":1,"method":"ping"}`,
		`{"v":3,"id":1,"method":"ping"}`,
		`{"v":0,"id":1,"method":"ping"}`,
		`{"id":1,"method":"ping"}`,
	} {
		if _, err := DecodeEnvelope([]byte(raw)); !errors.Is(err, ErrProtocolVersion) {
			t.Errorf("DecodeEnvelope(%s) error = %v, want ErrProtocolVersion", raw, err)
		}
	}
	for _, raw := range []string{
		`{"v":1,"id":1,"result":{}}`,
		`{"v":3,"id":1,"result":{}}`,
		`{"v":0,"id":1,"result":{}}`,
	} {
		if _, err := DecodeResponse([]byte(raw)); !errors.Is(err, ErrProtocolVersion) {
			t.Errorf("DecodeResponse(%s) error = %v, want ErrProtocolVersion", raw, err)
		}
	}
	if _, err := DecodeEnvelope([]byte(`{"v":2,"id":1}`)); err == nil {
		t.Fatal("missing method accepted")
	}
}

func FuzzEnvelope(f *testing.F) {
	valid, _ := EncodeEnvelope(Envelope{V: ProtocolVersion, ID: 7, Method: "ping"})
	f.Add(valid)
	f.Add([]byte(`{"v":2,"id":0,"method":"open","session":"s","params":{}}`))
	f.Add([]byte(`{"v":1,"id":1,"method":"ping"}`))
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add([]byte(`not json`))
	f.Add([]byte{0x00, 0x00, 0x00, 0x10, '{', 0xff, '}'})
	f.Add([]byte(`{"v":2,"id":18446744073709551615,"method":"capture.start","session":"s","params":{"duration":1}}`))
	f.Add([]byte(`{"v":2,"id":1,"event":{"summary":{"reason":"completed","started_at":"2026-12-23T00:00:00Z","ended_at":"2026-12-23T00:00:01Z"}}}`))
	f.Add([]byte(`{"v":2,"id":1,"error":{"code":"invalid_params","message":"bad\u0000"}}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`null`))

	f.Fuzz(func(t *testing.T, data []byte) {
		env, err := DecodeEnvelope(data)
		if err == nil {
			if env.V != ProtocolVersion || env.Method == "" {
				t.Fatalf("decoded invalid envelope: %+v", env)
			}
		}
		resp, err := DecodeResponse(data)
		if err == nil {
			if resp.V != ProtocolVersion {
				t.Fatalf("decoded invalid response: %+v", resp)
			}
		}
		// Frame decoding must not panic or allocate beyond the declared cap.
		if len(data) >= 4 {
			length := binary.BigEndian.Uint32(data[:4])
			if length > MaxRequestBytes {
				if _, err := ReadFrame(bytes.NewReader(data), MaxRequestBytes); !errors.Is(err, ErrFrameTooLarge) {
					if err == nil {
						t.Fatal("oversized frame accepted")
					}
				}
			}
		}
		if len(data) > MaxResponseBytes {
			if _, err := DecodeResponse(data); err == nil {
				t.Fatal("oversized response accepted")
			}
		}
	})
}
