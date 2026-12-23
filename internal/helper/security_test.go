package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/systemd"
)

type recordingConn struct {
	net.Conn
	mu      sync.Mutex
	written []byte
}

func (r *recordingConn) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.written = append(r.written, p...)
	r.mu.Unlock()
	return r.Conn.Write(p)
}

func (r *recordingConn) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.written...)
}

func TestHelperWireAndStderrNeverLeakProxyEnvOrErrorSecrets(t *testing.T) {
	const (
		proxyUser   = "ALICE_SENTINEL_91df"
		proxyPass   = "PROXYPASS_SENTINEL_72c0"
		querySecret = "PROXYQUERY_SENTINEL_55b1"
		envSecret   = "UNRELATED_ENV_SENTINEL_d4e8"
		argvSecret  = "ARGV_SENTINEL_f0a3"
		forged      = "FORGED_TARGET_SENTINEL_3c6d"
		methodBad   = "UNKNOWN_METHOD_SENTINEL_8e2b"
	)
	h := newHarness(t)
	h.writeFile("100/environ", []byte(
		"HTTP_PROXY=http://"+proxyUser+":"+proxyPass+"@proxy.example:8080/path?token="+querySecret+"\x00"+
			"HTTPS_PROXY=https://"+proxyUser+":"+proxyPass+"@secure.example:8443\x00"+
			"NO_PROXY=internal.example\x00"+
			"TARGET_SECRET="+envSecret+"\x00"))
	h.writeFile("100/cmdline", []byte("worker\x00--token="+argvSecret+"\x00\x1b[2Jcontrol\x00"))

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	rec := &recordingConn{Conn: serverConn}
	serveDone := make(chan error, 1)
	go func() { serveDone <- Serve(context.Background(), rec, h.deps()) }()

	send := func(env access.Envelope) access.Response {
		t.Helper()
		if err := access.WriteEnvelope(clientConn, env); err != nil {
			t.Fatalf("write %s: %v", env.Method, err)
		}
		resp, err := access.ReadResponse(clientConn)
		if err != nil {
			t.Fatalf("read %s: %v", env.Method, err)
		}
		return resp
	}

	send(access.Envelope{V: access.ProtocolVersion, ID: 1, Method: access.MethodPing})
	req := h.processRequest()
	openResp := send(access.Envelope{V: access.ProtocolVersion, ID: 2, Method: access.MethodOpen, Params: marshalParams(t, req)})
	var grant access.ScopeGrant
	if err := access.DecodeResult(openResp, &grant); err != nil {
		t.Fatalf("open: %v", err)
	}

	// Detail explicitly returns target argv for the reveal UI; it is the only
	// frame allowed to contain the argv sentinel. Proxy and error frames must
	// never carry it either.
	beforeDetail := len(rec.bytes())
	detailResp := send(access.Envelope{V: access.ProtocolVersion, ID: 3, Method: access.MethodDetail, Session: grant.Session})
	detailEnd := len(rec.bytes())
	var detail model.ProcessDetail
	if err := access.DecodeResult(detailResp, &detail); err != nil {
		t.Fatalf("detail: %v", err)
	}
	detailWire := rec.bytes()[beforeDetail:detailEnd]
	if !bytes.Contains(detailWire, []byte(argvSecret)) {
		t.Fatalf("detail response omitted requested argv: %s", detailWire)
	}
	for _, secret := range []string{proxyUser, proxyPass, querySecret, envSecret} {
		if bytes.Contains(detailWire, []byte(secret)) {
			t.Fatalf("detail wire leaked %q", secret)
		}
	}

	proxyResp := send(access.Envelope{V: access.ProtocolVersion, ID: 4, Method: access.MethodProxy, Session: grant.Session})
	var proxyEnv model.ProxyEnvReading
	if err := access.DecodeResult(proxyResp, &proxyEnv); err != nil {
		t.Fatalf("proxy: %v", err)
	}
	if len(proxyEnv.Settings) == 0 {
		t.Fatal("proxy response omitted allowlisted settings")
	}

	// Forged target params, unknown methods, duplicate open, and unavailable
	// capture must never echo sentinel values in the wire response.
	errorResponses := []access.Response{
		send(access.Envelope{V: access.ProtocolVersion, ID: 5, Method: access.MethodDetail, Session: grant.Session,
			Params: json.RawMessage(`{"pid":999,"path":"/etc/shadow","secret":"` + forged + `"}`)}),
		send(access.Envelope{V: access.ProtocolVersion, ID: 6, Method: methodBad, Session: grant.Session}),
		send(access.Envelope{V: access.ProtocolVersion, ID: 7, Method: access.MethodOpen, Session: grant.Session, Params: marshalParams(t, req)}),
		send(access.Envelope{V: access.ProtocolVersion, ID: 8, Method: access.MethodCaptureStart, Session: grant.Session,
			Params: json.RawMessage(`{"duration":1000000000,"target":"` + forged + `"}`)}),
		send(access.Envelope{V: access.ProtocolVersion, ID: 9, Method: access.MethodCaptureStart, Session: grant.Session,
			Params: json.RawMessage(`{"duration":1000000000}`)}),
	}
	for i, resp := range errorResponses {
		if resp.Error == nil {
			t.Fatalf("error case %d unexpectedly succeeded: %+v", i, resp)
		}
	}

	if err := clientConn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not exit on EOF")
	}

	wire := rec.bytes()
	// Strip the one legitimate detail frame before scanning the wire.
	detailStart := beforeDetail
	detailLen := detailEnd - beforeDetail
	sanitizedWire := append(append([]byte(nil), wire[:detailStart]...), wire[detailStart+detailLen:]...)
	for _, secret := range []string{proxyUser, proxyPass, querySecret, envSecret, argvSecret, forged, methodBad} {
		if bytes.Contains(sanitizedWire, []byte(secret)) {
			t.Fatalf("wire leaked sentinel %q outside the explicit detail response", secret)
		}
	}
	// The proxy response on the wire itself must not contain credentials.
	for _, line := range bytes.Split(wire, []byte{'\n'}) {
		if bytes.Contains(line, []byte(`"key":"HTTP_PROXY"`)) {
			for _, secret := range []string{proxyUser, proxyPass, querySecret} {
				if bytes.Contains(line, []byte(secret)) {
					t.Fatalf("proxy wire frame leaked %q: %s", secret, line)
				}
			}
		}
	}
}

func TestHelperCLIStderrNeverEchoesSecretArgumentsOrEnvironment(t *testing.T) {
	const sentinel = "CLI_SECRET_SENTINEL_2f9c"
	var stdout, stderr bytes.Buffer
	code := RunCLI(context.Background(), []string{"--" + sentinel}, 1000, strings.NewReader(""), &stdout, &stderr, Deps{})
	if code == 0 {
		t.Fatal("unknown secret argument accepted")
	}
	if strings.Contains(stderr.String(), sentinel) || strings.Contains(stdout.String(), sentinel) {
		t.Fatalf("CLI stderr/stdout echoed argument sentinel: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	t.Setenv("HTTP_PROXY", "http://user:"+sentinel+"@proxy.invalid:8080")
	t.Setenv("TARGET_SECRET", sentinel)
	stdout.Reset()
	stderr.Reset()
	code = RunCLI(context.Background(), []string{"--version"}, 1000, strings.NewReader(""), &stdout, &stderr, Deps{})
	if code != 0 {
		t.Fatalf("--version exit %d", code)
	}
	if strings.Contains(stdout.String(), sentinel) || strings.Contains(stderr.String(), sentinel) {
		t.Fatalf("CLI --version leaked environment sentinel: %q", stdout.String())
	}
}

func TestCaptureBackendStderrAndMalformedOutputNeverLeakSentinel(t *testing.T) {
	const sentinel = "BACKEND_STDERR_SENTINEL_c3d9"
	// A fixed fake backend that prints sentinel diagnostics and malformed
	// output, then hangs so the supervisor terminates it.
	dir := t.TempDir()
	backend := filepath.Join(dir, "bpftrace")
	script := "#!/bin/sh\n" +
		"echo '" + sentinel + "' >&2\n" +
		"echo 'PM_READY|v1'\n" +
		"echo 'GARBAGE " + sentinel + "'\n" +
		"sleep 5\n"
	if err := os.WriteFile(backend, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := captureTestBaseOptions(t)
	opts.BackendPath = backend
	opts.KillGrace = 100 * time.Millisecond
	p := readyTestProvider(t, opts)
	ch, err := p.Capture(context.Background(), capture.CaptureRequest{
		Target:   testProcessTarget(1234),
		Duration: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(4 * time.Second)
	var summary *capture.CaptureSummary
	var events []capture.Event
	for summary == nil {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatal("capture stream closed without summary")
			}
			events = append(events, ev)
			if ev.Summary != nil {
				s := *ev.Summary
				summary = &s
			}
		case <-deadline:
			t.Fatal("timed out waiting for capture error summary")
		}
	}
	if summary.Reason != capture.ReasonProviderError {
		t.Fatalf("summary reason = %q, want provider_error", summary.Reason)
	}
	encoded, err := json.Marshal(struct {
		Summary *capture.CaptureSummary
		Events  []capture.Event
	}{summary, events})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), sentinel) {
		t.Fatalf("capture events/summary leaked backend stderr sentinel: %s", encoded)
	}
}

func TestHelperActionFailuresContainNoUntrustedText(t *testing.T) {
	const sentinel = "ACTION_TARGET_SECRET_SENTINEL_9a7c"
	ctx := context.Background()
	unsafe := func(text string) bool {
		return strings.Contains(text, sentinel) || strings.Contains(text, "/") || strings.Contains(text, "\n") || strings.Contains(text, "\x1b")
	}

	t.Run("unit identity mismatch", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		target.MainProcess.BootID = sentinel
		_, rerr := OpenScope(ctx, t7UnitRequest(target, model.ActionElevationHelper), t4ActionDeps(h))
		if rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("mismatched boot id error = %v, want out_of_scope", rerr)
		}
		if unsafe(rerr.Message) {
			t.Fatalf("unit mismatch message leaked untrusted text: %q", rerr.Message)
		}
	})

	t.Run("unit invalid name", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		target.Unit = sentinel + "\n.service"
		_, rerr := OpenScope(ctx, t7UnitRequest(target, model.ActionElevationHelper), t4ActionDeps(h))
		if rerr == nil || rerr.Code != access.CodeInvalidParams {
			t.Fatalf("invalid unit name error = %v, want invalid_params", rerr)
		}
		if strings.Contains(rerr.Message, sentinel) || strings.Contains(rerr.Message, "\n") {
			t.Fatalf("invalid unit name message leaked untrusted text: %q", rerr.Message)
		}
	})

	t.Run("container socket path", func(t *testing.T) {
		h := newHarness(t)
		target, cleanup := t7ContainerTarget(t, h)
		defer cleanup()
		target.EngineSocket = "/tmp/" + sentinel + "/docker.sock"
		_, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), t4ActionDeps(h))
		if rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("missing socket error = %v, want out_of_scope", rerr)
		}
		if unsafe(rerr.Message) {
			t.Fatalf("missing socket message leaked untrusted path: %q", rerr.Message)
		}
	})

	t.Run("container inspect labels and names", func(t *testing.T) {
		h := newHarness(t)
		target, cleanup := t7ContainerTarget(t, h)
		defer cleanup()
		container := t7MatchingContainer(target)
		container.Name = sentinel
		container.Image = sentinel
		container.Labels = map[string]string{"secret": sentinel}
		container.NetNSInode++
		client := &fakeDockerClient{container: container}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
		_, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), t4ActionDeps(h))
		if rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("container mismatch error = %v, want out_of_scope", rerr)
		}
		if unsafe(rerr.Message) {
			t.Fatalf("container mismatch message leaked labels/names: %q", rerr.Message)
		}
	})

	t.Run("unit verification failure", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			verify:    systemd.ServiceVerification{State: model.Denied, Reason: sentinel + "/\n\x1b"},
			verifySet: true,
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		_, rerr := OpenScope(ctx, t7UnitRequest(target, model.ActionElevationHelper), deps)
		if rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("unit verification failure error = %v, want out_of_scope", rerr)
		}
		if unsafe(rerr.Message) {
			t.Fatalf("unit verification message leaked untrusted text: %q", rerr.Message)
		}
		pidfd := h.lastPidFD(100)
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("unit verification failure did not release pidfd")
		}
	})

	t.Run("forged execute params", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		_, rerr := sess.Handle(ctx, access.MethodActionExecute, []byte(`{"unit":"`+sentinel+`","path":"/secret/`+sentinel+`"}`))
		if rerr == nil || rerr.Code != access.CodeInvalidParams {
			t.Fatalf("forged params error = %v, want invalid_params", rerr)
		}
		if unsafe(rerr.Message) {
			t.Fatalf("forged params message leaked untrusted text: %q", rerr.Message)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("forged params called restarter %d times, want 0", calls)
		}
	})

	t.Run("observed failure reasons stay fixed", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		target.Unit = sentinel + ".service"
		if err := target.Validate(); err != nil {
			t.Fatalf("sentinel unit name unexpectedly invalid: %v", err)
		}
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{
				State:      model.Denied,
				Reason:     "permission denied",
				ObservedAt: h.clock.Now(),
			},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute: %v", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want model.ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		for _, text := range []string{result.Reason, result.Presence.Reason} {
			if strings.Contains(text, sentinel) || strings.Contains(text, "\n") || strings.Contains(text, "\x1b") {
				t.Fatalf("result reason leaked untrusted text: %q", text)
			}
		}
	})
}
