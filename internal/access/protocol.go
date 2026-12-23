package access

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/mmgghh/process-manager/internal/capture"
)

// ProtocolVersion is the only accepted helper wire protocol version.
const ProtocolVersion = 2

// Framing limits. Requests and responses are length-prefixed JSON frames;
// capture stream event frames are capped separately.
const (
	MaxRequestBytes     = 64 << 10
	MaxResponseBytes    = 1 << 20
	MaxStreamEventBytes = 16 << 10
	MaxPendingRequests  = 64
	MaxRequestFields    = 512
)

// Stable RemoteError codes. The code is the contract; Message is a safe,
// fixed explanation and never contains argv, environment values, or paths
// derived from client input.
const (
	CodeInvalidRequest    = "invalid_request"
	CodeInvalidParams     = "invalid_params"
	CodeInvalidResponse   = "invalid_response"
	CodeUnknownMethod     = "unknown_method"
	CodeOutOfScope        = "out_of_scope"
	CodeSessionExpired    = "session_expired"
	CodeSessionClosed     = "session_closed"
	CodeRateLimited       = "rate_limited"
	CodeConcurrencyLimit  = "concurrency_limit"
	CodeProtocolVersion   = "protocol_version_mismatch"
	CodeHelperClosed      = "helper_closed"
	CodeHelperUnavailable = "helper_unavailable"
	CodeAccessDenied      = "access_denied"
	CodeCanceled          = "cancelled"
	CodeUnavailable       = "unavailable"
	CodeInternalError     = "internal_error"
	CodeRequestTooLarge   = "request_too_large"
)

// Framing and protocol sentinel errors.
var (
	ErrFrameTooLarge   = errors.New("access: frame too large")
	ErrInvalidFrame    = errors.New("access: invalid frame")
	ErrInvalidUTF8     = errors.New("access: invalid utf-8")
	ErrTrailingData    = errors.New("access: trailing data")
	ErrProtocolVersion = errors.New("access: protocol version mismatch")
	ErrInvalidResponse = errors.New("access: invalid response")
)

// RemoteError is both an error and the stable wire error object.
type RemoteError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error implements error without hidden data.
func (e *RemoteError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return e.Code
	}
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// ErrorCode returns the stable code carried by err, or "" when err is not a
// RemoteError.
func ErrorCode(err error) string {
	var remote *RemoteError
	if errors.As(err, &remote) {
		return remote.Code
	}
	return ""
}

// IsRemoteError reports whether err is or wraps a *RemoteError.
func IsRemoteError(err error) bool {
	var remote *RemoteError
	return errors.As(err, &remote)
}

// Envelope is one helper request frame.
type Envelope struct {
	V       int             `json:"v"`
	ID      uint64          `json:"id"`
	Method  string          `json:"method"`
	Session string          `json:"session,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is one helper response or capture stream event frame. Exactly one
// of Result, Error, or Event is populated.
type Response struct {
	V      int             `json:"v"`
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RemoteError    `json:"error,omitempty"`
	Event  *capture.Event  `json:"event,omitempty"`
}

// DecodeStrict decodes exactly one UTF-8 JSON value with unknown fields and
// trailing data rejected.
func DecodeStrict(data []byte, dst any) error {
	if len(data) == 0 {
		return fmt.Errorf("%w: empty document", ErrInvalidFrame)
	}
	if !utf8.Valid(data) {
		return ErrInvalidUTF8
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return ErrTrailingData
		}
		return fmt.Errorf("%w: %v", ErrTrailingData, err)
	}
	return nil
}

// DecodeParams strictly decodes method parameters. Absent parameters are
// treated as an empty JSON object; null, arrays, scalars, unknown fields, and
// trailing data are rejected.
func DecodeParams(data json.RawMessage, dst any) error {
	if len(data) == 0 {
		data = json.RawMessage(`{}`)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("%w: empty params", ErrInvalidFrame)
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("%w: params must be a JSON object", ErrInvalidFrame)
	}
	return DecodeStrict(trimmed, dst)
}

// DecodeScopeRequest strictly decodes and validates one scope request.
func DecodeScopeRequest(data []byte) (ScopeRequest, error) {
	var req ScopeRequest
	if len(data) > MaxRequestBytes {
		return req, ErrFrameTooLarge
	}
	if err := DecodeStrict(data, &req); err != nil {
		return ScopeRequest{}, err
	}
	if err := req.Validate(); err != nil {
		return ScopeRequest{}, err
	}
	return req, nil
}

// ValidateCaptureParams validates capture filters without a target. The
// session supplies and validates its own pinned target.
func ValidateCaptureParams(p CaptureParams) error {
	if p.Duration < 0 || (p.Duration != 0 && (p.Duration < capture.MinDuration || p.Duration > capture.MaxDuration)) {
		return fmt.Errorf("%w: invalid duration", ErrInvalidFrame)
	}
	seen := make(map[string]bool, len(p.Protocols))
	for _, protocol := range p.Protocols {
		if !protocol.Valid() || seen[string(protocol)] {
			return fmt.Errorf("%w: invalid protocol", ErrInvalidFrame)
		}
		seen[string(protocol)] = true
	}
	if p.RemoteAddr != "" {
		if _, err := parseNumericAddr(p.RemoteAddr); err != nil {
			return err
		}
	}
	return nil
}

// DecodeCaptureParams strictly decodes and validates capture parameters.
func DecodeCaptureParams(data []byte) (CaptureParams, error) {
	var params CaptureParams
	if len(data) > MaxRequestBytes {
		return params, ErrFrameTooLarge
	}
	if err := DecodeParams(json.RawMessage(data), &params); err != nil {
		return CaptureParams{}, err
	}
	if err := ValidateCaptureParams(params); err != nil {
		return CaptureParams{}, err
	}
	return params, nil
}

func parseNumericAddr(raw string) (netip.Addr, error) {
	var zero netip.Addr
	// netip parsing without DNS: reject zones and host names.
	if strings.ContainsAny(raw, "%/ \t\r\n") {
		return zero, fmt.Errorf("%w: invalid remote address", ErrInvalidFrame)
	}
	parsed, err := netip.ParseAddr(raw)
	if err != nil || parsed.Zone() != "" {
		return zero, fmt.Errorf("%w: invalid remote address", ErrInvalidFrame)
	}
	return parsed, nil
}

// DecodeEnvelope validates the request size, strict JSON shape, and protocol
// version. Version mismatches fail closed with ErrProtocolVersion.
func DecodeEnvelope(data []byte) (Envelope, error) {
	var env Envelope
	if len(data) > MaxRequestBytes {
		return env, ErrFrameTooLarge
	}
	if len(data) == 0 {
		return env, ErrInvalidFrame
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return env, ErrInvalidFrame
	}
	if err := DecodeStrict(trimmed, &env); err != nil {
		return Envelope{}, err
	}
	if env.V != ProtocolVersion {
		return Envelope{}, fmt.Errorf("%w: unsupported version", ErrProtocolVersion)
	}
	if env.Method == "" || len(env.Method) > 64 || !safeToken(env.Method) {
		return Envelope{}, fmt.Errorf("%w: invalid method", ErrInvalidFrame)
	}
	if len(env.Session) > 128 || !safeOptionalToken(env.Session) {
		return Envelope{}, fmt.Errorf("%w: invalid session", ErrInvalidFrame)
	}
	if len(env.Params) > 0 && !json.Valid(env.Params) {
		return Envelope{}, fmt.Errorf("%w: invalid params JSON", ErrInvalidFrame)
	}
	return env, nil
}

// DecodeResponse validates response frames. Capture event frames are bounded
// by MaxStreamEventBytes; normal responses by MaxResponseBytes.
func DecodeResponse(data []byte) (Response, error) {
	var resp Response
	if len(data) > MaxResponseBytes {
		return resp, ErrFrameTooLarge
	}
	if len(data) == 0 {
		return resp, ErrInvalidResponse
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return resp, ErrInvalidResponse
	}
	var versionOnly struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(trimmed, &versionOnly); err == nil && versionOnly.V != ProtocolVersion {
		return Response{}, fmt.Errorf("%w: unsupported version", ErrProtocolVersion)
	}
	if err := DecodeStrict(trimmed, &resp); err != nil {
		if errors.Is(err, ErrInvalidUTF8) || errors.Is(err, ErrTrailingData) || errors.Is(err, ErrInvalidFrame) {
			return Response{}, err
		}
		return Response{}, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
	}
	if resp.V != ProtocolVersion {
		return Response{}, fmt.Errorf("%w: unsupported version", ErrProtocolVersion)
	}
	if resp.Error != nil {
		if len(resp.Result) > 0 || resp.Event != nil {
			return Response{}, fmt.Errorf("%w: error frame has extra payload", ErrInvalidResponse)
		}
		if !safeToken(resp.Error.Code) || len(resp.Error.Code) > 128 || !safeMessage(resp.Error.Message) {
			return Response{}, fmt.Errorf("%w: malformed error", ErrInvalidResponse)
		}
		return resp, nil
	}
	if resp.Event != nil {
		if len(resp.Result) > 0 {
			return Response{}, fmt.Errorf("%w: event frame has result", ErrInvalidResponse)
		}
		if len(data) > MaxStreamEventBytes {
			return Response{}, ErrFrameTooLarge
		}
		if err := validateEvent(*resp.Event); err != nil {
			return Response{}, fmt.Errorf("%w: %v", ErrInvalidResponse, err)
		}
		return resp, nil
	}
	if len(resp.Result) == 0 {
		return Response{}, fmt.Errorf("%w: missing result or error", ErrInvalidResponse)
	}
	return resp, nil
}

func safeToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func safeMessage(s string) bool {
	if len(s) > 512 {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return utf8.ValidString(s)
}

func safeOptionalToken(s string) bool {
	if s == "" {
		return true
	}
	return safeToken(s)
}

// EncodeEnvelope encodes one request as a framed wire message. A zero V is
// filled with ProtocolVersion; any other value is preserved so tests can
// construct deliberate mismatches.
func EncodeEnvelope(env Envelope) ([]byte, error) {
	if env.V == 0 {
		env.V = ProtocolVersion
	}
	if env.Method == "" || len(env.Method) > 64 || !safeToken(env.Method) {
		return nil, fmt.Errorf("%w: invalid method", ErrInvalidFrame)
	}
	if len(env.Session) > 128 || !safeOptionalToken(env.Session) {
		return nil, fmt.Errorf("%w: invalid session", ErrInvalidFrame)
	}
	payload, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	if len(payload) > MaxRequestBytes {
		return nil, ErrFrameTooLarge
	}
	var out bytes.Buffer
	if err := WriteFrame(&out, payload, MaxRequestBytes); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// EncodeResponse encodes one response or stream event as a framed message.
func EncodeResponse(resp Response) ([]byte, error) {
	if resp.V == 0 {
		resp.V = ProtocolVersion
	}
	limit := MaxResponseBytes
	if resp.Event != nil {
		limit = MaxStreamEventBytes
	}
	if resp.Error != nil && (len(resp.Result) > 0 || resp.Event != nil) {
		return nil, fmt.Errorf("%w: error frame has extra payload", ErrInvalidResponse)
	}
	if resp.Event != nil && len(resp.Result) > 0 {
		return nil, fmt.Errorf("%w: event frame has result", ErrInvalidResponse)
	}
	payload, err := json.Marshal(resp)
	if err != nil {
		return nil, err
	}
	if len(payload) > limit {
		return nil, ErrFrameTooLarge
	}
	var out bytes.Buffer
	if err := WriteFrame(&out, payload, limit); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ReadFrame reads one 4-byte big-endian length-prefixed frame. A declared
// length above max is rejected before allocating the payload.
func ReadFrame(r io.Reader, max int) ([]byte, error) {
	if r == nil {
		return nil, errors.New("access: nil reader")
	}
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("%w: truncated header", ErrInvalidFrame)
		}
		return nil, err
	}
	length := binary.BigEndian.Uint32(header[:])
	if length == 0 {
		return nil, fmt.Errorf("%w: zero-length frame", ErrInvalidFrame)
	}
	if max <= 0 || uint64(length) > uint64(max) {
		return nil, ErrFrameTooLarge
	}
	payload := make([]byte, int(length))
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("%w: truncated payload", ErrInvalidFrame)
		}
		return nil, err
	}
	return payload, nil
}

// WriteFrame writes one framed message. Payload size is bounded before any
// bytes are written.
func WriteFrame(w io.Writer, payload []byte, max int) error {
	if w == nil {
		return errors.New("access: nil writer")
	}
	if len(payload) == 0 {
		return fmt.Errorf("%w: empty payload", ErrInvalidFrame)
	}
	if max <= 0 || len(payload) > max {
		return ErrFrameTooLarge
	}
	frame := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(frame[:4], uint32(len(payload)))
	copy(frame[4:], payload)
	for len(frame) > 0 {
		n, err := w.Write(frame)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		frame = frame[n:]
	}
	return nil
}

// WriteEnvelope validates and writes one request frame.
func WriteEnvelope(w io.Writer, env Envelope) error {
	frame, err := EncodeEnvelope(env)
	if err != nil {
		return err
	}
	// EncodeEnvelope already validated the limit; write the prebuilt frame.
	return writeRawFrame(w, frame)
}

func writeRawFrame(w io.Writer, frame []byte) error {
	for len(frame) > 0 {
		n, err := w.Write(frame)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		frame = frame[n:]
	}
	return nil
}

// ReadEnvelope reads and validates one request frame.
func ReadEnvelope(r io.Reader) (Envelope, error) {
	payload, err := ReadFrame(r, MaxRequestBytes)
	if err != nil {
		return Envelope{}, err
	}
	return DecodeEnvelope(payload)
}

// WriteResponse validates and writes one response or event frame.
func WriteResponse(w io.Writer, resp Response) error {
	frame, err := EncodeResponse(resp)
	if err != nil {
		return err
	}
	return writeRawFrame(w, frame)
}

// ReadResponse reads and validates one response or event frame.
func ReadResponse(r io.Reader) (Response, error) {
	payload, err := ReadFrame(r, MaxResponseBytes)
	if err != nil {
		return Response{}, err
	}
	return DecodeResponse(payload)
}

// ReadRequest is an alias for ReadEnvelope.
func ReadRequest(r io.Reader) (Envelope, error) { return ReadEnvelope(r) }

// WriteRequest is an alias for WriteEnvelope.
func WriteRequest(w io.Writer, env Envelope) error { return WriteEnvelope(w, env) }

// NewResultResponse marshals result into a successful response.
func NewResultResponse(id uint64, result any) (Response, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return Response{}, err
	}
	return Response{V: ProtocolVersion, ID: id, Result: raw}, nil
}

// NewErrorResponse builds a stable error response.
func NewErrorResponse(id uint64, remote *RemoteError) Response {
	if remote == nil {
		remote = &RemoteError{Code: CodeInternalError, Message: "unknown error"}
	}
	return Response{V: ProtocolVersion, ID: id, Error: &RemoteError{Code: remote.Code, Message: remote.Message}}
}

// NewEventResponse builds a capture stream event frame response.
func NewEventResponse(id uint64, event capture.Event) (Response, error) {
	if err := validateEvent(event); err != nil {
		return Response{}, err
	}
	copyEvent := event
	return Response{V: ProtocolVersion, ID: id, Event: &copyEvent}, nil
}

func validateEvent(event capture.Event) error {
	if event.Observation == nil && event.Coverage == nil && event.Summary == nil {
		return fmt.Errorf("%w: empty capture event", ErrInvalidResponse)
	}
	if event.Summary != nil && !event.Summary.Reason.Valid() {
		return fmt.Errorf("%w: invalid completion reason", ErrInvalidResponse)
	}
	if event.Observation != nil && event.Observation.Coverage != "" && !event.Observation.Coverage.Valid() {
		return fmt.Errorf("%w: invalid observation coverage", ErrInvalidResponse)
	}
	return nil
}

// DecodeResult decodes a successful response result strictly, or returns the
// response's RemoteError.
func DecodeResult(resp Response, out any) error {
	if resp.Error != nil {
		return resp.Error
	}
	if len(resp.Result) == 0 {
		return &RemoteError{Code: CodeInvalidResponse, Message: "missing response result"}
	}
	if err := DecodeStrict(resp.Result, out); err != nil {
		return &RemoteError{Code: CodeInvalidResponse, Message: "invalid response result"}
	}
	return nil
}
