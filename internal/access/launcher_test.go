package access

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

type fakeRunner struct {
	mu         sync.Mutex
	runSpecs   []CommandSpec
	startSpecs []CommandSpec
	runErr     error
	startErr   error
	factory    func(CommandSpec) (CommandProcess, error)
	onRun      func(CommandSpec) error
}

func (r *fakeRunner) Run(ctx context.Context, spec CommandSpec) error {
	r.mu.Lock()
	r.runSpecs = append(r.runSpecs, cloneSpec(spec))
	hook := r.onRun
	err := r.runErr
	r.mu.Unlock()
	if hook != nil {
		if hookErr := hook(spec); hookErr != nil {
			return hookErr
		}
	}
	return err
}

func (r *fakeRunner) Start(ctx context.Context, spec CommandSpec) (CommandProcess, error) {
	r.mu.Lock()
	r.startSpecs = append(r.startSpecs, cloneSpec(spec))
	err := r.startErr
	factory := r.factory
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if factory == nil {
		return nil, errors.New("no fake process factory")
	}
	return factory(spec)
}

func cloneSpec(spec CommandSpec) CommandSpec {
	out := spec
	out.Args = append([]string(nil), spec.Args...)
	out.Env = append([]string(nil), spec.Env...)
	out.Stdin = nil
	out.Stdout = nil
	out.Stderr = nil
	return out
}

func (r *fakeRunner) specs() ([]CommandSpec, []CommandSpec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]CommandSpec(nil), r.runSpecs...), append([]CommandSpec(nil), r.startSpecs...)
}

// pipeDuplex adapts two io.Pipes into an io.ReadWriteCloser for fake processes.
type pipeDuplex struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p *pipeDuplex) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeDuplex) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeDuplex) Close() error {
	err1 := p.w.Close()
	err2 := p.r.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

type fakeProcess struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	waitErr error
	done    chan struct{}
	killMu  sync.Mutex
	killed  bool
}

func newFakeProcess(handler func(io.ReadWriteCloser), waitErr error) *fakeProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := &fakeProcess{
		stdinR:  inR,
		stdinW:  inW,
		stdoutR: outR,
		stdoutW: outW,
		waitErr: waitErr,
		done:    make(chan struct{}),
	}
	serverConn := &pipeDuplex{r: inR, w: outW}
	go func() {
		defer close(p.done)
		handler(serverConn)
		_ = outW.Close()
	}()
	return p
}

func (p *fakeProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeProcess) Wait() error {
	// Closing stdin wakes typical server loops; fake processes also exit when
	// their handler returns.
	<-p.done
	return p.waitErr
}
func (p *fakeProcess) Kill() error {
	p.killMu.Lock()
	p.killed = true
	p.killMu.Unlock()
	_ = p.stdinW.Close()
	_ = p.stdinR.Close()
	_ = p.stdoutW.Close()
	return nil
}

func (p *fakeProcess) wasKilled() bool {
	p.killMu.Lock()
	defer p.killMu.Unlock()
	return p.killed
}

func fakeHandshakeHandler(t *testing.T, want ScopeRequest, grant ScopeGrant) func(io.ReadWriteCloser) {
	return func(conn io.ReadWriteCloser) {
		defer conn.Close()
		for {
			payload, err := ReadFrame(conn, MaxRequestBytes)
			if err != nil {
				return
			}
			env, err := DecodeEnvelope(payload)
			if err != nil {
				return
			}
			switch env.Method {
			case "ping":
				resp, err := NewResultResponse(env.ID, PingResult{Version: ProtocolVersion, HelperVersion: "fake"})
				if err != nil {
					return
				}
				if err := WriteResponse(conn, resp); err != nil {
					return
				}
			case "open":
				req, err := DecodeScopeRequest(env.Params)
				if err != nil || req.Kind != want.Kind {
					resp := NewErrorResponse(env.ID, &RemoteError{Code: CodeInvalidParams, Message: "invalid scope"})
					_ = WriteResponse(conn, resp)
					continue
				}
				resp, _ := NewResultResponse(env.ID, grant)
				if err := WriteResponse(conn, resp); err != nil {
					return
				}
			case "close":
				resp, _ := NewResultResponse(env.ID, CloseResult{Closed: true})
				_ = WriteResponse(conn, resp)
				return
			default:
				resp := NewErrorResponse(env.ID, &RemoteError{Code: CodeUnknownMethod, Message: "unknown method"})
				if err := WriteResponse(conn, resp); err != nil {
					return
				}
			}
		}
	}
}

func TestLauncherRunsSudoVerifyThenNoArgHelper(t *testing.T) {
	req := validProcessRequest()
	grant := ScopeGrant{
		Session:    "launch-session",
		Kind:       ScopeProcess,
		ExpiresAt:  time.Now().Add(30 * time.Minute),
		Operations: OperationsForKind(ScopeProcess),
	}
	var mu sync.Mutex
	var order []string
	suspendCalls, resumeCalls := 0, 0
	runner := &fakeRunner{
		onRun: func(spec CommandSpec) error {
			mu.Lock()
			order = append(order, "verify")
			suspendSeen := suspendCalls
			mu.Unlock()
			if suspendSeen != 1 {
				t.Errorf("sudo verify ran before screen suspend: %d", suspendSeen)
			}
			return nil
		},
	}
	runner.factory = func(spec CommandSpec) (CommandProcess, error) {
		mu.Lock()
		order = append(order, "start")
		mu.Unlock()
		return newFakeProcess(fakeHandshakeHandler(t, req, grant), nil), nil
	}
	launcher := NewSudoLauncher(runner)
	client, err := launcher.Open(context.Background(), req, func() func() {
		mu.Lock()
		suspendCalls++
		order = append(order, "suspend")
		mu.Unlock()
		return func() {
			mu.Lock()
			resumeCalls++
			order = append(order, "resume")
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatalf("Open error = %v", err)
	}
	defer client.Close()

	runSpecs, startSpecs := runner.specs()
	if len(runSpecs) != 1 || len(startSpecs) != 1 {
		t.Fatalf("runner calls = %d verify / %d helper, want 1/1", len(runSpecs), len(startSpecs))
	}
	if got := runSpecs[0]; got.Path != "/usr/bin/sudo" || len(got.Args) != 1 || got.Args[0] != "-v" {
		t.Fatalf("verify spec = %q %v, want /usr/bin/sudo -v", got.Path, got.Args)
	}
	if got := startSpecs[0]; got.Path != "/usr/bin/sudo" ||
		len(got.Args) != 3 ||
		got.Args[0] != "-n" || got.Args[1] != "--" || got.Args[2] != "/usr/libexec/process-manager/helper" {
		t.Fatalf("helper spec = %q %v, want sudo -n -- /usr/libexec/process-manager/helper", got.Path, got.Args)
	}
	mu.Lock()
	defer mu.Unlock()
	if suspendCalls != 1 || resumeCalls != 1 {
		t.Fatalf("suspend/resume calls = %d/%d, want 1/1", suspendCalls, resumeCalls)
	}
	if len(order) < 4 || order[0] != "suspend" || order[1] != "verify" || order[2] != "start" || order[len(order)-1] != "resume" {
		t.Fatalf("lifecycle order = %v, want suspend, verify, start, ..., resume", order)
	}
	if g, ok := client.Grant(); !ok || g.Session != grant.Session {
		t.Fatalf("Grant = %+v, %v", g, ok)
	}
}

func TestLauncherUsesExactAbsolutePathsAndNoShell(t *testing.T) {
	req := validPortRequest()
	grant := ScopeGrant{Session: "s", Kind: ScopePort, ExpiresAt: time.Now().Add(time.Minute), Operations: OperationsForKind(ScopePort)}
	runner := &fakeRunner{
		factory: func(spec CommandSpec) (CommandProcess, error) {
			return newFakeProcess(fakeHandshakeHandler(t, req, grant), nil), nil
		},
	}
	launcher := NewSudoLauncher(runner)
	client, err := launcher.Open(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("Open error = %v", err)
	}
	_ = client.Close()
	runSpecs, startSpecs := runner.specs()
	all := append(append([]CommandSpec(nil), runSpecs...), startSpecs...)
	for _, spec := range all {
		if !strings.HasPrefix(spec.Path, "/") {
			t.Errorf("non-absolute command path %q", spec.Path)
		}
		base := spec.Path[strings.LastIndex(spec.Path, "/")+1:]
		if base == "sh" || base == "bash" || base == "dash" || base == "env" {
			t.Errorf("launcher used shell/wrapper %q", spec.Path)
		}
		for _, arg := range spec.Args {
			if arg == "sh" || arg == "-c" || arg == "bash" || strings.Contains(arg, "|") || strings.Contains(arg, ";") {
				t.Errorf("launcher argument looks like shell invocation: %q", arg)
			}
		}
	}
	if len(startSpecs) != 1 {
		t.Fatalf("start specs = %d", len(startSpecs))
	}
	args := startSpecs[0].Args
	if len(args) != 3 || args[0] != "-n" || args[1] != "--" || args[2] != "/usr/libexec/process-manager/helper" {
		t.Fatalf("helper argv = %v, want [-n -- /usr/libexec/process-manager/helper] with no helper args", args)
	}
}

func TestVerifyFailureResumesScreenWithoutStartingHelper(t *testing.T) {
	runner := &fakeRunner{runErr: errors.New("sudo: a password is required")}
	launcher := NewSudoLauncher(runner)
	suspended, resumed := 0, 0
	client, err := launcher.Open(context.Background(), validProcessRequest(), func() func() {
		suspended++
		return func() { resumed++ }
	})
	if err == nil || client != nil {
		t.Fatalf("Open with failed verify = (%v, %v), want error", client, err)
	}
	if suspended != 1 || resumed != 1 {
		t.Fatalf("suspend/resume = %d/%d, want 1/1", suspended, resumed)
	}
	runSpecs, startSpecs := runner.specs()
	if len(runSpecs) != 1 || len(startSpecs) != 0 {
		t.Fatalf("runner calls = %d verify / %d helper; helper must not start", len(runSpecs), len(startSpecs))
	}
	if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "password is required") {
		t.Fatalf("verify error leaked raw command output: %v", err)
	}
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code == "" {
		t.Fatalf("verify error = %v, want stable RemoteError", err)
	}
}

func TestHelperExitsNonZeroResumesScreen(t *testing.T) {
	runner := &fakeRunner{
		factory: func(spec CommandSpec) (CommandProcess, error) {
			return newFakeProcess(func(conn io.ReadWriteCloser) {
				// Helper exits immediately without serving protocol.
				_ = conn.Close()
			}, errors.New("exit status 1")), nil
		},
	}
	launcher := NewSudoLauncher(runner)
	suspended, resumed := 0, 0
	client, err := launcher.Open(context.Background(), validProcessRequest(), func() func() {
		suspended++
		return func() { resumed++ }
	})
	if err == nil || client != nil {
		t.Fatalf("Open with exiting helper = (%v, %v), want error", client, err)
	}
	if suspended != 1 || resumed != 1 {
		t.Fatalf("suspend/resume = %d/%d, want 1/1", suspended, resumed)
	}
	_, startSpecs := runner.specs()
	if len(startSpecs) != 1 {
		t.Fatalf("helper starts = %d, want 1", len(startSpecs))
	}
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != CodeHelperClosed && remote.Code != CodeHelperUnavailable {
		t.Fatalf("helper exit error = %v, want stable helper error", err)
	}
}

func TestNoSecretOrTargetDataInArgvOrEnvironment(t *testing.T) {
	req := validProcessRequest()
	pid := model.ProcessID{BootID: "BOOTSENTINEL", PID: 987654, StartTicks: 555555}
	req.Process = &pid
	grant := ScopeGrant{Session: "s", Kind: ScopeProcess, ExpiresAt: time.Now().Add(time.Minute), Operations: OperationsForKind(ScopeProcess)}
	env := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/tester",
		"LANG=C.UTF-8",
		"HTTP_PROXY=http://user:supersecret@proxy.invalid:8080",
		"https_proxy=https://user:supersecret@proxy.invalid:8443",
		"ALL_PROXY=socks5://user:supersecret@proxy.invalid:1080",
		"NO_PROXY=internal.example",
		"TARGET_SECRET=topsecret-target-data",
		"PM_SCOPE=/etc/shadow",
	}
	runner := &fakeRunner{
		factory: func(spec CommandSpec) (CommandProcess, error) {
			return newFakeProcess(fakeHandshakeHandler(t, req, grant), nil), nil
		},
	}
	launcher := NewSudoLauncherWithOptions(SudoLauncherOptions{Runner: runner, Env: env})
	client, err := launcher.Open(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("Open error = %v", err)
	}
	_ = client.Close()
	runSpecs, startSpecs := runner.specs()
	specs := append(append([]CommandSpec(nil), runSpecs...), startSpecs...)
	if len(specs) != 2 {
		t.Fatalf("specs = %d, want 2", len(specs))
	}
	sentinels := []string{"supersecret", "topsecret-target-data", "BOOTSENTINEL", "987654", "555555", "/etc/shadow", "internal.example"}
	for _, spec := range specs {
		joinedArgs := strings.Join(append([]string{spec.Path}, spec.Args...), " ")
		for _, s := range sentinels {
			if strings.Contains(joinedArgs, s) {
				t.Errorf("argv leaked sentinel %q: %q", s, joinedArgs)
			}
			for _, envEntry := range spec.Env {
				if strings.Contains(envEntry, s) {
					t.Errorf("environment leaked sentinel %q: %q", s, envEntry)
				}
				key, _, _ := strings.Cut(envEntry, "=")
				if strings.Contains(strings.ToUpper(key), "PROXY") || key == "TARGET_SECRET" || key == "PM_SCOPE" {
					t.Errorf("unsafe environment key passed: %q", key)
				}
			}
		}
	}
}

func TestFakeLauncherModes(t *testing.T) {
	ctx := context.Background()
	suspendCounter := func(suspended, resumed *int) SuspendFunc {
		return func() func() {
			*suspended++
			return func() { *resumed++ }
		}
	}

	t.Run("allow", func(t *testing.T) {
		launcher := NewFakeLauncher(FakeAllow)
		s, r := 0, 0
		client, err := launcher.Open(ctx, validProcessRequest(), suspendCounter(&s, &r))
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer client.Close()
		if s != 1 || r != 1 {
			t.Fatalf("suspend/resume = %d/%d", s, r)
		}
		if grant, ok := client.Grant(); !ok || grant.Kind != ScopeProcess || !grant.Allows(MethodDetail) || grant.Allows(MethodContainer) {
			t.Fatalf("grant = %+v, %v", grant, ok)
		}
		if _, err := client.Ping(ctx); err != nil {
			t.Fatalf("Ping: %v", err)
		}
		detail, err := client.Detail(ctx)
		if err != nil || detail.State != model.Measured {
			t.Fatalf("Detail = %+v, %v", detail, err)
		}
		if _, err := client.Container(ctx); err == nil {
			t.Fatal("process scope Container call succeeded")
		}
		opens, suspends, resumes := launcher.Counts()
		if opens != 1 || suspends != 1 || resumes != 1 {
			t.Fatalf("counts = %d/%d/%d", opens, suspends, resumes)
		}
	})

	t.Run("deny", func(t *testing.T) {
		launcher := NewFakeLauncher(FakeDeny)
		s, r := 0, 0
		client, err := launcher.Open(ctx, validProcessRequest(), suspendCounter(&s, &r))
		if client != nil || err == nil {
			t.Fatalf("deny Open = %v, %v", client, err)
		}
		if ErrorCode(err) != CodeAccessDenied {
			t.Fatalf("deny code = %q (%v)", ErrorCode(err), err)
		}
		if s != 1 || r != 1 {
			t.Fatalf("suspend/resume = %d/%d", s, r)
		}
	})

	t.Run("missing-helper", func(t *testing.T) {
		launcher := NewFakeLauncher(FakeMissingHelper)
		client, err := launcher.Open(ctx, validProcessRequest(), nil)
		if client != nil || ErrorCode(err) != CodeHelperUnavailable {
			t.Fatalf("missing helper Open = %v, %v", client, err)
		}
	})

	t.Run("delayed-open", func(t *testing.T) {
		launcher := NewFakeLauncher(FakeDelayedOpen)
		launcher.Delay = time.Second
		s, r := 0, 0
		cancelCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		client, err := launcher.Open(cancelCtx, validProcessRequest(), suspendCounter(&s, &r))
		if client != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("delayed Open cancel = %v, %v", client, err)
		}
		if s != 1 || r != 1 {
			t.Fatalf("delayed cancel suspend/resume = %d/%d", s, r)
		}
		launcher.Delay = 5 * time.Millisecond
		client, err = launcher.Open(ctx, validProcessRequest(), nil)
		if err != nil {
			t.Fatalf("delayed Open: %v", err)
		}
		_ = client.Close()
	})

	t.Run("expiry", func(t *testing.T) {
		launcher := NewFakeLauncher(FakeExpiry)
		launcher.TTL = 15 * time.Millisecond
		client, err := launcher.Open(ctx, validProcessRequest(), nil)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer client.Close()
		time.Sleep(30 * time.Millisecond)
		_, err = client.Detail(ctx)
		if ErrorCode(err) != CodeSessionExpired {
			t.Fatalf("expired Detail error = %v, want session_expired", err)
		}
	})

	t.Run("forced-close", func(t *testing.T) {
		launcher := NewFakeLauncher(FakeForcedClose)
		launcher.ForceCloseAfter = 25 * time.Millisecond
		client, err := launcher.Open(ctx, validProcessRequest(), nil)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer client.Close()
		select {
		case <-client.Done():
		case <-time.After(time.Second):
			t.Fatal("forced close did not terminate client")
		}
		_, err = client.Detail(ctx)
		if ErrorCode(err) != CodeHelperClosed {
			t.Fatalf("closed Detail error = %v, want helper_closed", err)
		}
	})

	t.Run("scripted", func(t *testing.T) {
		launcher := NewFakeLauncher(FakeScripted)
		launcher.ScriptResults = map[string]any{
			MethodDetail:  model.ProcessDetail{State: model.Denied, Reason: "scripted detail"},
			MethodThreads: &RemoteError{Code: CodeOutOfScope, Message: "scripted rejection"},
		}
		client, err := launcher.Open(ctx, validProcessRequest(), nil)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer client.Close()
		detail, err := client.Detail(ctx)
		if err != nil || detail.State != model.Denied || detail.Reason != "scripted detail" {
			t.Fatalf("scripted Detail = %+v, %v", detail, err)
		}
		if _, err := client.Threads(ctx); ErrorCode(err) != CodeOutOfScope {
			t.Fatalf("scripted Threads error = %v", err)
		}
	})

	t.Run("capture-stream", func(t *testing.T) {
		launcher := NewFakeLauncher(FakeAllow)
		launcher.CaptureEvents = []capture.Event{
			{Observation: &capture.Observation{Protocol: model.TransportTCP, Sent: 5}},
		}
		client, err := launcher.Open(ctx, validProcessRequest(), nil)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer client.Close()
		events, err := client.StartCapture(ctx, CaptureParams{})
		if err != nil {
			t.Fatalf("StartCapture: %v", err)
		}
		var got []capture.Event
		for ev := range events {
			got = append(got, ev)
		}
		if len(got) != 2 || got[0].Observation == nil || got[1].Summary == nil || got[1].Summary.Reason != capture.ReasonCompleted {
			t.Fatalf("capture events = %+v", got)
		}
		if err := client.StopCapture(ctx); err != nil {
			t.Fatalf("StopCapture idempotent error: %v", err)
		}
	})
}
