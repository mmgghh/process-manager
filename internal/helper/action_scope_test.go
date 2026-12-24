package helper

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/processctl"
	"github.com/mmgghh/process-manager/internal/systemd"
)

func t4SignalTarget(h *harness) model.ProcessTarget {
	return model.ProcessTarget{
		Process: h.processID(100),
		UID:     1000,
		Signal:  model.SignalTERM,
	}
}

func t4ActionRequest(target model.ProcessTarget, elevation model.ActionElevation) access.ScopeRequest {
	action := model.ActionRequest{
		Kind:      model.ActionSignalProcess,
		Elevation: elevation,
		Process:   &target,
	}
	return access.ScopeRequest{Kind: access.ScopeAction, Action: &action}
}

func t4ActionDeps(h *harness) Deps {
	deps := h.deps()
	deps.ActionObserveTimeout = 10 * time.Millisecond
	return deps
}

func t4OpenActionScope(t *testing.T, h *harness, req access.ScopeRequest) Session {
	t.Helper()
	sess, rerr := OpenScope(context.Background(), req, t4ActionDeps(h))
	if rerr != nil {
		t.Fatalf("OpenScope(action): %v", rerr)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func t4Signals(fd *fakePidFD) []unix.Signal {
	fd.mu.Lock()
	defer fd.mu.Unlock()
	return append([]unix.Signal(nil), fd.signals...)
}

func TestActionScopeSignalProcessIsOneShot(t *testing.T) {
	h := newHarness(t)
	target := t4SignalTarget(h)
	sess := t4OpenActionScope(t, h, t4ActionRequest(target, model.ActionElevationHelper))
	grant := sess.Grant()
	if grant.Kind != access.ScopeAction {
		t.Fatalf("grant kind = %q, want action", grant.Kind)
	}
	wantOps := []access.Operation{access.OperationActionExecute, access.OperationPing, access.OperationClose}
	if len(grant.Operations) != len(wantOps) {
		t.Fatalf("action grant operations = %v, want %v", grant.Operations, wantOps)
	}
	for i, op := range wantOps {
		if grant.Operations[i] != op {
			t.Fatalf("action grant operations = %v, want %v", grant.Operations, wantOps)
		}
	}

	res, rerr := sess.Handle(context.Background(), access.MethodActionExecute, nil)
	if rerr != nil {
		t.Fatalf("action.execute: %v", rerr)
	}
	result, ok := res.(model.ActionResult)
	if !ok {
		t.Fatalf("action.execute result type = %T, want model.ActionResult", res)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("action result invalid: %v", err)
	}
	if result.Kind != model.ActionSignalProcess || !result.Accepted || !result.Sent {
		t.Fatalf("action result = %+v, want accepted/sent signal_process", result)
	}
	pidfd := h.lastPidFD(100)
	if pidfd == nil {
		t.Fatal("no pidfd pinned for action target")
	}
	signals := t4Signals(pidfd)
	if len(signals) != 1 || signals[0] != unix.SIGTERM {
		t.Fatalf("sent signals = %v, want exactly [SIGTERM]", signals)
	}

	if _, rerr := sess.Handle(context.Background(), access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
		t.Fatalf("second action.execute error = %v, want session_closed", rerr)
	}
	if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
		t.Fatalf("ping after action.execute error = %v, want session_closed", rerr)
	}
	if signals := t4Signals(pidfd); len(signals) != 1 {
		t.Fatalf("second request sent signals = %v, want none", signals)
	}
	if !pidfd.isClosed() {
		t.Fatal("action execute did not release pidfd")
	}

	t.Run("server closes after response", func(t *testing.T) {
		h := newHarness(t)
		deps := t4ActionDeps(h)
		deps.SessionCheckPeriod = time.Hour
		inst := startServeInstance(t, deps)
		ctx := context.Background()
		req := t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper)
		if _, err := inst.client.Open(ctx, req); err != nil {
			t.Fatalf("Open action scope: %v", err)
		}
		result, err := inst.client.ExecuteAction(ctx)
		if err != nil {
			t.Fatalf("ExecuteAction: %v", err)
		}
		if err := result.Validate(); err != nil || !result.Accepted || !result.Sent {
			t.Fatalf("server action result = %+v, %v", result, err)
		}
		if _, err := inst.client.ExecuteAction(ctx); access.ErrorCode(err) != access.CodeSessionClosed {
			t.Fatalf("second server action.execute error = %v, want session_closed", err)
		}
		pidfd := h.lastPidFD(100)
		if pidfd == nil || len(t4Signals(pidfd)) != 1 {
			t.Fatalf("server action pidfd signals = %v", t4Signals(pidfd))
		}
	})
}

func TestActionScopeRejectsReadsAndCapture(t *testing.T) {
	h := newHarness(t)
	provider := capture.NewFakeProvider(capture.Capabilities{
		Available: true,
		Provider:  "fake",
		ByteScope: capture.ByteScopeSocketAppBytes,
	})
	h.provider = provider
	socketCalls := 0
	h.dumpSockets = func(context.Context) (model.SocketSnapshot, error) {
		socketCalls++
		return model.SocketSnapshot{State: model.Measured, ObservedAt: h.clock.Now()}, nil
	}
	dockerCalls := 0
	h.dockerFactory = func(model.DockerEngine) DockerClient {
		dockerCalls++
		return &fakeDockerClient{}
	}
	sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
	ctx := context.Background()
	for _, method := range []string{
		access.MethodDetail,
		access.MethodThreads,
		access.MethodSockets,
		access.MethodProxy,
		access.MethodContainer,
		access.MethodCaptureStart,
		access.MethodCaptureStop,
	} {
		_, rerr := sess.Handle(ctx, method, nil)
		if rerr == nil {
			t.Errorf("%s on action scope succeeded, want rejection", method)
			continue
		}
		if rerr.Code != access.CodeOutOfScope && rerr.Code != access.CodeUnknownMethod {
			t.Errorf("%s on action scope error = %v, want out_of_scope/unknown", method, rerr)
		}
	}
	if _, rerr := sess.Handle(ctx, "shell", nil); rerr == nil || rerr.Code != access.CodeUnknownMethod {
		t.Fatalf("unknown method on action scope error = %v, want unknown_method", rerr)
	}
	if reqs := provider.Requests(); len(reqs) != 0 {
		t.Fatalf("action scope invoked capture provider: %+v", reqs)
	}
	if socketCalls != 0 {
		t.Fatalf("action scope invoked socket dump %d times", socketCalls)
	}
	if dockerCalls != 0 {
		t.Fatalf("action scope invoked Docker factory %d times", dockerCalls)
	}
	if pidfd := h.lastPidFD(100); pidfd == nil || len(t4Signals(pidfd)) != 0 {
		t.Fatalf("rejected methods sent signals: %v", t4Signals(pidfd))
	}
}

func TestReadScopeRejectsActionExecute(t *testing.T) {
	ctx := context.Background()
	t.Run("process", func(t *testing.T) {
		h := newHarness(t)
		sess := h.openProcess(t)
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("process action.execute error = %v, want out_of_scope", rerr)
		}
		if pidfd := h.lastPidFD(100); pidfd == nil || len(t4Signals(pidfd)) != 0 {
			t.Fatalf("process scope sent signals: %v", t4Signals(pidfd))
		}
		if _, rerr := sess.Handle(ctx, access.MethodDetail, nil); rerr != nil {
			t.Fatalf("process scope unusable after rejected action.execute: %v", rerr)
		}
	})
	t.Run("port", func(t *testing.T) {
		h := newHarness(t)
		scope := portScopeFor(h.hostInode, 8080, "127.0.0.1", model.TransportTCP)
		sess, rerr := OpenScope(ctx, access.ScopeRequest{Kind: access.ScopePort, Port: &scope}, h.deps())
		if rerr != nil {
			t.Fatalf("OpenScope(port): %v", rerr)
		}
		defer sess.Close()
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("port action.execute error = %v, want out_of_scope", rerr)
		}
	})
	t.Run("container", func(t *testing.T) {
		h := newHarness(t)
		scope, cleanup := makeContainerScope(t, h)
		defer cleanup()
		h.netNSInode = scope.NetNSInode
		h.dockerFactory = func(model.DockerEngine) DockerClient {
			return &fakeDockerClient{container: matchingContainer(scope)}
		}
		sess, rerr := OpenScope(ctx, access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps())
		if rerr != nil {
			t.Fatalf("OpenScope(container): %v", rerr)
		}
		defer sess.Close()
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("container action.execute error = %v, want out_of_scope", rerr)
		}
	})
}

func TestActionExecuteRejectsForgedParams(t *testing.T) {
	h := newHarness(t)
	sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
	ctx := context.Background()
	for _, raw := range []string{
		`{"pid":100}`,
		`{"pid":1}`,
		`{"signal":"KILL"}`,
		`{"process":{"boot_id":"boot-fixture-1","pid":100,"start_ticks":5000}}`,
		`{"action":{"kind":"signal_process"}}`,
		`null`,
		`[]`,
	} {
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, []byte(raw)); rerr == nil || rerr.Code != access.CodeInvalidParams {
			t.Errorf("action.execute params %s error = %v, want invalid_params", raw, rerr)
		}
	}
	pidfd := h.lastPidFD(100)
	if signals := t4Signals(pidfd); len(signals) != 0 {
		t.Fatalf("forged params sent signals = %v, want none", signals)
	}
	res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
	if rerr != nil {
		t.Fatalf("valid action.execute after forged params: %v", rerr)
	}
	if result, ok := res.(model.ActionResult); !ok || !result.Sent {
		t.Fatalf("valid action result = %#v, want sent ActionResult", res)
	}
}

func TestActionScopeDoesNotAllowLocalElevationOrUnmanaged(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	process := t4SignalTarget(h)
	unmanaged := &model.UnmanagedTarget{
		Original:   process.Process,
		UID:        process.UID,
		Executable: "/usr/bin/true",
		Dir:        "/tmp",
	}
	cases := []struct {
		name string
		req  access.ScopeRequest
	}{
		{
			name: "local elevation",
			req:  t4ActionRequest(process, model.ActionElevationLocal),
		},
		{
			name: "unmanaged local",
			req: access.ScopeRequest{Kind: access.ScopeAction, Action: &model.ActionRequest{
				Kind:      model.ActionRestartUnmanaged,
				Elevation: model.ActionElevationLocal,
				Unmanaged: unmanaged,
			}},
		},
		{
			name: "unmanaged helper",
			req: access.ScopeRequest{Kind: access.ScopeAction, Action: &model.ActionRequest{
				Kind:      model.ActionRestartUnmanaged,
				Elevation: model.ActionElevationHelper,
				Unmanaged: unmanaged,
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, rerr := OpenScope(ctx, tc.req, t4ActionDeps(h)); rerr == nil || rerr.Code != access.CodeInvalidParams {
				t.Fatalf("OpenScope(%s) error = %v, want invalid_params", tc.name, rerr)
			}
		})
	}
	h.mu.Lock()
	opened := len(h.pidfds)
	h.mu.Unlock()
	if opened != 0 {
		t.Fatalf("rejected action opens pinned %d pidfds, want 0", opened)
	}
}

func TestActionScopeExpiresAndCloses(t *testing.T) {
	ctx := context.Background()
	t.Run("ttl two minutes", func(t *testing.T) {
		h := newHarness(t)
		sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
		pidfd := h.lastPidFD(100)
		if got, want := sess.Grant().ExpiresAt, h.clock.Now().Add(2*time.Minute); !got.Equal(want) {
			t.Fatalf("action ExpiresAt = %v, want %v", got, want)
		}
		for i := 0; i < 8; i++ {
			h.clock.advance(14 * time.Second)
			if _, rerr := sess.Handle(ctx, access.MethodPing, nil); rerr != nil {
				t.Fatalf("ping %d before ttl: %v", i, rerr)
			}
		}
		h.clock.advance(8 * time.Second)
		if _, rerr := sess.Handle(ctx, access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionExpired {
			t.Fatalf("ping at 2m ttl error = %v, want session_expired", rerr)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("action ttl expiry did not release pidfd")
		}
		if _, rerr := sess.Handle(ctx, access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
			t.Fatalf("ping after action expiry close error = %v, want session_closed", rerr)
		}
	})
	t.Run("idle fifteen seconds", func(t *testing.T) {
		h := newHarness(t)
		sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
		pidfd := h.lastPidFD(100)
		expires := sess.Grant().ExpiresAt
		h.clock.advance(14 * time.Second)
		if _, rerr := sess.Handle(ctx, access.MethodPing, nil); rerr != nil {
			t.Fatalf("ping at 14s idle: %v", rerr)
		}
		if got := sess.Grant().ExpiresAt; !got.Equal(expires) {
			t.Fatalf("ping extended action ExpiresAt from %v to %v", expires, got)
		}
		h.clock.advance(15 * time.Second)
		if _, rerr := sess.Handle(ctx, access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionExpired {
			t.Fatalf("ping after 15s idle error = %v, want session_expired", rerr)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("action idle expiry did not release pidfd")
		}
	})
}

func TestHelperSignalRejectsRecycledPIDAndUIDChange(t *testing.T) {
	ctx := context.Background()
	t.Run("recycled pid", func(t *testing.T) {
		h := newHarness(t)
		sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
		pidfd := h.lastPidFD(100)
		h.writeStartTicks(100, 6000)
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute after pid recycle error = %v, want typed result", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Exited {
			t.Fatalf("result state = %v (%s), want Exited", result.State, result.Reason)
		}
		if result.Accepted || result.Sent {
			t.Fatalf("recycled pid result Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
		}
		if signals := t4Signals(pidfd); len(signals) != 0 {
			t.Fatalf("recycled pid sent signals = %v, want none", signals)
		}
	})
	t.Run("uid change", func(t *testing.T) {
		h := newHarness(t)
		sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
		pidfd := h.lastPidFD(100)
		statusPath := filepath.Join(h.root, "100", "status")
		original, err := os.ReadFile(statusPath)
		if err != nil {
			t.Fatalf("read fixture status: %v", err)
		}
		updated := strings.Replace(string(original), "Uid:\t1000\t1000\t1000\t1000", "Uid:\t1000\t2000\t1000\t1000", 1)
		if updated == string(original) {
			t.Fatal("fixture uid line was not found")
		}
		h.writeFile("100/status", []byte(updated))
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute after uid change error = %v, want typed result", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Denied {
			t.Fatalf("result state = %v (%s), want Denied", result.State, result.Reason)
		}
		if result.Accepted || result.Sent {
			t.Fatalf("uid change result Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
		}
		if signals := t4Signals(pidfd); len(signals) != 0 {
			t.Fatalf("uid change sent signals = %v, want none", signals)
		}
	})
	t.Run("pidfd exited", func(t *testing.T) {
		h := newHarness(t)
		sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
		pidfd := h.lastPidFD(100)
		pidfd.setExited(true)
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("action.execute after pidfd exit error = %v, want out_of_scope", rerr)
		}
		if signals := t4Signals(pidfd); len(signals) != 0 {
			t.Fatalf("exited pidfd sent signals = %v, want none", signals)
		}
	})
}

func TestHelperSignalMapsPidFDErrors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		err   error
		state model.DataState
	}{
		{"permission", processctl.ErrPermission, model.Denied},
		{"exited", processctl.ErrProcessExited, model.Exited},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
			pidfd := h.lastPidFD(100)
			pidfd.mu.Lock()
			pidfd.signalErr = tc.err
			pidfd.mu.Unlock()
			res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
			if rerr != nil {
				t.Fatalf("action.execute error = %v, want typed result", rerr)
			}
			result, ok := res.(model.ActionResult)
			if !ok {
				t.Fatalf("result type = %T, want ActionResult", res)
			}
			if result.State != tc.state {
				t.Fatalf("result state = %v (%s), want %v", result.State, result.Reason, tc.state)
			}
			if result.Accepted || result.Sent {
				t.Fatalf("failed signal Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
			}
			if err := result.Validate(); err != nil {
				t.Fatalf("result invalid: %v", err)
			}
		})
	}
}

func TestHelperSignalUsesSafeErrorMessages(t *testing.T) {
	const sentinel = "TARGET_SECRET_SENTINEL_7f9a"
	ctx := context.Background()
	h := newHarness(t)
	id := h.processID(100)
	id.BootID = sentinel
	target := model.ProcessTarget{Process: id, UID: 1000, Signal: model.SignalTERM}
	_, rerr := OpenScope(ctx, t4ActionRequest(target, model.ActionElevationHelper), t4ActionDeps(h))
	if rerr == nil {
		t.Fatal("mismatched boot identity accepted at action open")
	}
	if rerr.Code != access.CodeOutOfScope {
		t.Fatalf("mismatched identity code = %q, want out_of_scope", rerr.Code)
	}
	if strings.Contains(rerr.Message, sentinel) || strings.Contains(rerr.Message, h.root) || strings.Contains(rerr.Message, "/") {
		t.Fatalf("open error message leaked target path: %q", rerr.Message)
	}

	bad := target
	bad.Process.BootID = sentinel + "\n"
	_, rerr = OpenScope(ctx, t4ActionRequest(bad, model.ActionElevationHelper), t4ActionDeps(h))
	if rerr == nil || rerr.Code != access.CodeInvalidParams {
		t.Fatalf("invalid boot id open error = %v, want invalid_params", rerr)
	}
	if strings.Contains(rerr.Message, sentinel) || strings.Contains(rerr.Message, h.root) {
		t.Fatalf("invalid params message leaked untrusted text: %q", rerr.Message)
	}

	h2 := newHarness(t)
	sess := t4OpenActionScope(t, h2, t4ActionRequest(t4SignalTarget(h2), model.ActionElevationHelper))
	_, rerr = sess.Handle(ctx, access.MethodActionExecute, []byte(`{"pid":100,"path":"/secret/`+sentinel+`"}`))
	if rerr == nil || rerr.Code != access.CodeInvalidParams {
		t.Fatalf("forged params error = %v, want invalid_params", rerr)
	}
	if strings.Contains(rerr.Message, sentinel) || strings.Contains(rerr.Message, "/secret") || strings.Contains(rerr.Message, h2.root) {
		t.Fatalf("forged params message leaked untrusted text: %q", rerr.Message)
	}

	h3 := newHarness(t)
	sess3 := t4OpenActionScope(t, h3, t4ActionRequest(t4SignalTarget(h3), model.ActionElevationHelper))
	h3.writeStartTicks(100, 6000)
	res, rerr := sess3.Handle(ctx, access.MethodActionExecute, nil)
	if rerr != nil {
		t.Fatalf("identity mismatch action error = %v, want typed result", rerr)
	}
	result, ok := res.(model.ActionResult)
	if !ok {
		t.Fatalf("result type = %T, want ActionResult", res)
	}
	for _, text := range []string{result.Reason, result.Presence.Reason} {
		if strings.Contains(text, sentinel) || strings.Contains(text, h3.root) || strings.Contains(text, "/") {
			t.Fatalf("action result reason leaked untrusted text: %q", text)
		}
	}
}

type fakeUnitActionRestarter struct {
	mu            sync.Mutex
	calls         int
	targets       []model.UnitTarget
	obs           systemd.RestartObservation
	onCall        func()
	onCallCtx     func(context.Context)
	verifyCalls   int
	verifyTargets []model.UnitTarget
	verify        systemd.ServiceVerification
	verifySet     bool
	verifyOnCall  func()
}

func (f *fakeUnitActionRestarter) VerifyService(ctx context.Context, target model.UnitTarget) systemd.ServiceVerification {
	f.mu.Lock()
	f.verifyCalls++
	f.verifyTargets = append(f.verifyTargets, target)
	hook := f.verifyOnCall
	verification := f.verify
	set := f.verifySet
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if !set {
		return systemd.ServiceVerification{State: model.Measured}
	}
	return verification
}

func (f *fakeUnitActionRestarter) RestartService(ctx context.Context, target model.UnitTarget) systemd.RestartObservation {
	f.mu.Lock()
	f.calls++
	f.targets = append(f.targets, target)
	hook := f.onCall
	ctxHook := f.onCallCtx
	obs := f.obs
	f.mu.Unlock()
	if ctxHook != nil {
		ctxHook(ctx)
	}
	if hook != nil {
		hook()
	}
	return obs
}

func (f *fakeUnitActionRestarter) snapshot() (int, []model.UnitTarget) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]model.UnitTarget(nil), f.targets...)
}

func (f *fakeUnitActionRestarter) verifySnapshot() (int, []model.UnitTarget) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verifyCalls, append([]model.UnitTarget(nil), f.verifyTargets...)
}

type fakeContainerActionRestarter struct {
	mu      sync.Mutex
	calls   int
	targets []model.ContainerTarget
	obs     docker.RestartObservation
	onCall  func()
}

func (f *fakeContainerActionRestarter) RestartContainer(ctx context.Context, target model.ContainerTarget) docker.RestartObservation {
	f.mu.Lock()
	f.calls++
	f.targets = append(f.targets, target)
	hook := f.onCall
	obs := f.obs
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return obs
}

func (f *fakeContainerActionRestarter) snapshot() (int, []model.ContainerTarget) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]model.ContainerTarget(nil), f.targets...)
}

func t7UnitTarget(h *harness, manager model.UnitManager) model.UnitTarget {
	return model.UnitTarget{
		Manager:     manager,
		Unit:        "demo.service",
		MainProcess: h.processID(100),
	}
}

func t7UnitRequest(target model.UnitTarget, elevation model.ActionElevation) access.ScopeRequest {
	action := model.ActionRequest{
		Kind:      model.ActionRestartUnit,
		Elevation: elevation,
		Unit:      &target,
	}
	return access.ScopeRequest{Kind: access.ScopeAction, Action: &action}
}

func t7ContainerTarget(t *testing.T, h *harness) (model.ContainerTarget, func()) {
	t.Helper()
	scope, cleanup := makeContainerScope(t, h)
	init := scope.InitProcess
	return model.ContainerTarget{
		EngineSocket: scope.EngineSocket,
		ContainerID:  scope.ContainerID,
		StartedAt:    scope.StartedAt,
		InitProcess:  &init,
		CgroupID:     scope.CgroupID,
		NetNSInode:   scope.NetNSInode,
	}, cleanup
}

func t7ContainerRequest(target model.ContainerTarget, elevation model.ActionElevation) access.ScopeRequest {
	action := model.ActionRequest{
		Kind:      model.ActionRestartContainer,
		Elevation: elevation,
		Container: &target,
	}
	return access.ScopeRequest{Kind: access.ScopeAction, Action: &action}
}

func t7MatchingContainer(target model.ContainerTarget) model.Container {
	return model.Container{
		ID:         target.ContainerID,
		StartedAt:  target.StartedAt,
		HostPID:    target.InitProcess.PID,
		State:      "running",
		CgroupID:   target.CgroupID,
		NetNSInode: target.NetNSInode,
		DataState:  model.Measured,
	}
}

func t7OpenAction(t *testing.T, req access.ScopeRequest, deps Deps) Session {
	t.Helper()
	sess, rerr := OpenScope(context.Background(), req, deps)
	if rerr != nil {
		t.Fatalf("OpenScope(action): %v", rerr)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func t7PidFDCount(h *harness) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.pidfds)
}

func TestHelperActionRejectsUserManagerUnit(t *testing.T) {
	h := newHarness(t)
	target := t7UnitTarget(h, model.UnitManagerUser)
	restarter := &fakeUnitActionRestarter{
		obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
	}
	factoryCalls := 0
	deps := t4ActionDeps(h)
	deps.UnitActionRestarter = func() systemd.Restarter {
		factoryCalls++
		return restarter
	}
	_, rerr := OpenScope(context.Background(), t7UnitRequest(target, model.ActionElevationHelper), deps)
	if rerr == nil {
		t.Fatal("user manager unit action accepted by helper")
	}
	if rerr.Code != access.CodeOutOfScope && rerr.Code != access.CodeInvalidParams {
		t.Fatalf("user manager unit action code = %q, want out_of_scope or invalid_params", rerr.Code)
	}
	if factoryCalls != 0 {
		t.Fatalf("user manager unit action created restarter %d times, want 0", factoryCalls)
	}
	if calls, _ := restarter.snapshot(); calls != 0 {
		t.Fatalf("user manager unit action called RestartService %d times, want 0", calls)
	}
	if opened := t7PidFDCount(h); opened != 0 {
		t.Fatalf("user manager unit action pinned %d pidfds, want 0", opened)
	}

	invalid := t7UnitTarget(h, model.UnitManagerSystem)
	invalid.Unit = "bad\n.service"
	deps = t4ActionDeps(h)
	deps.UnitActionRestarter = func() systemd.Restarter {
		factoryCalls++
		return restarter
	}
	_, rerr = OpenScope(context.Background(), t7UnitRequest(invalid, model.ActionElevationHelper), deps)
	if rerr == nil || rerr.Code != access.CodeInvalidParams {
		t.Fatalf("invalid unit name code = %v, want invalid_params", rerr)
	}
	if factoryCalls != 0 {
		t.Fatalf("invalid unit name created restarter %d times, want 0", factoryCalls)
	}
}

func TestHelperUnitActionVerifiesUnitOwnershipBeforePublishingScope(t *testing.T) {
	const sentinel = "UNIT_VERIFY_SECRET_SENTINEL_4f2d"
	ctx := context.Background()
	cases := []struct {
		name         string
		verification systemd.ServiceVerification
		wantCode     string
		wantMessage  string
	}{
		{
			name:         "unit mismatch",
			verification: systemd.ServiceVerification{State: model.Denied, Reason: "unit mismatch"},
			wantCode:     access.CodeOutOfScope,
			wantMessage:  "unit mismatch",
		},
		{
			name:         "main pid mismatch",
			verification: systemd.ServiceVerification{State: model.Denied, Reason: "main pid mismatch"},
			wantCode:     access.CodeOutOfScope,
			wantMessage:  "main process mismatch",
		},
		{
			name:         "permission denied",
			verification: systemd.ServiceVerification{State: model.Denied, Reason: "permission denied"},
			wantCode:     access.CodeOutOfScope,
			wantMessage:  "unit permission denied",
		},
		{
			name:         "missing unit",
			verification: systemd.ServiceVerification{State: model.Unavailable, Reason: "unit unavailable"},
			wantCode:     access.CodeOutOfScope,
			wantMessage:  "unit unavailable",
		},
		{
			name:         "systemd unavailable",
			verification: systemd.ServiceVerification{State: model.Unavailable, Reason: "systemd unavailable"},
			wantCode:     access.CodeUnavailable,
			wantMessage:  "unit service unavailable",
		},
		{
			name:         "cancelled",
			verification: systemd.ServiceVerification{State: model.Incomplete, Reason: "cancelled"},
			wantCode:     access.CodeCanceled,
			wantMessage:  "request cancelled",
		},
		{
			name:         "untrusted reason not echoed",
			verification: systemd.ServiceVerification{State: model.Denied, Reason: sentinel + "/\n\x1b"},
			wantCode:     access.CodeOutOfScope,
			wantMessage:  "unit verification failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			target := t7UnitTarget(h, model.UnitManagerSystem)
			restarter := &fakeUnitActionRestarter{
				verify:    tc.verification,
				verifySet: true,
				obs:       systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
			}
			factoryCalls := 0
			deps := t4ActionDeps(h)
			deps.UnitActionRestarter = func() systemd.Restarter {
				factoryCalls++
				return restarter
			}
			sess, rerr := OpenScope(ctx, t7UnitRequest(target, model.ActionElevationHelper), deps)
			if rerr == nil {
				_ = sess.Close()
				t.Fatal("scope published despite failed unit verification")
			}
			if rerr.Code != tc.wantCode || rerr.Message != tc.wantMessage {
				t.Fatalf("OpenScope error = %q/%q, want %q/%q", rerr.Code, rerr.Message, tc.wantCode, tc.wantMessage)
			}
			for _, text := range []string{rerr.Code, rerr.Message} {
				if strings.Contains(text, sentinel) || strings.Contains(text, "/") || strings.Contains(text, "\n") || strings.Contains(text, "\x1b") {
					t.Fatalf("verification rejection leaked untrusted text: %q", text)
				}
			}
			if factoryCalls != 1 {
				t.Fatalf("UnitActionRestarter factory calls = %d, want 1", factoryCalls)
			}
			verifyCalls, verifyTargets := restarter.verifySnapshot()
			if verifyCalls != 1 || len(verifyTargets) != 1 || verifyTargets[0] != target {
				t.Fatalf("VerifyService calls/targets = %d %+v, want 1 %+v", verifyCalls, verifyTargets, target)
			}
			if calls, _ := restarter.snapshot(); calls != 0 {
				t.Fatalf("RestartService called %d times for failed verification, want 0", calls)
			}
			pidfd := h.lastPidFD(100)
			if pidfd == nil || !pidfd.isClosed() {
				t.Fatal("failed unit verification did not release pinned pidfd")
			}
		})
	}

	t.Run("restarter unavailable", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return nil }
		_, rerr := OpenScope(ctx, t7UnitRequest(target, model.ActionElevationHelper), deps)
		if rerr == nil || rerr.Code != access.CodeUnavailable || rerr.Message != "unit restarter unavailable" {
			t.Fatalf("OpenScope error = %v, want unavailable unit restarter unavailable", rerr)
		}
		pidfd := h.lastPidFD(100)
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("unavailable unit restarter did not release pinned pidfd")
		}
	})

	t.Run("process exits during verification", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{}
		restarter.verifyOnCall = func() {
			if fd := h.lastPidFD(100); fd != nil {
				fd.setExited(true)
			}
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		_, rerr := OpenScope(ctx, t7UnitRequest(target, model.ActionElevationHelper), deps)
		if rerr == nil || rerr.Code != access.CodeOutOfScope || rerr.Message != "process exited" {
			t.Fatalf("OpenScope error = %v, want out_of_scope process exited", rerr)
		}
		pidfd := h.lastPidFD(100)
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("post-verification exit did not release pinned pidfd")
		}
	})
}

func TestHelperUnitActionPinsMainProcessAndRevalidates(t *testing.T) {
	ctx := context.Background()
	t.Run("pins and passes validated target", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)
		if pidfd == nil {
			t.Fatal("unit action open did not pin MainProcess pidfd")
		}
		if pidfd.isClosed() {
			t.Fatal("unit action open closed pinned pidfd before execute")
		}
		verifyCalls, verifyTargets := restarter.verifySnapshot()
		if verifyCalls != 1 || len(verifyTargets) != 1 || verifyTargets[0] != target {
			t.Fatalf("VerifyService calls/targets = %d %+v, want 1 %+v", verifyCalls, verifyTargets, target)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("RestartService called %d times before action.execute, want 0", calls)
		}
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
		if result.Kind != model.ActionRestartUnit || result.State != model.Measured || !result.Accepted {
			t.Fatalf("result = %+v, want accepted measured restart_unit", result)
		}
		calls, targets := restarter.snapshot()
		if calls != 1 || len(targets) != 1 || targets[0] != target {
			t.Fatalf("RestartService calls/targets = %d %+v, want 1 %+v", calls, targets, target)
		}
		if !pidfd.isClosed() {
			t.Fatal("unit action execute did not release pidfd")
		}
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
			t.Fatalf("second action.execute error = %v, want session_closed", rerr)
		}
	})

	t.Run("recycled main pid rejected", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)
		h.writeStartTicks(100, 6000)
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute after pid recycle error = %v, want typed result", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want model.ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Exited || result.Accepted {
			t.Fatalf("recycled main pid result = %+v, want rejected Exited", result)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("RestartService called %d times for recycled main pid, want 0", calls)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("recycled main pid did not release pidfd")
		}
	})

	t.Run("changed boot rejected", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)
		h.writeFile("sys/kernel/random/boot_id", []byte("boot-fixture-2"))
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute after boot change error = %v, want typed result", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want model.ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Exited || result.Accepted {
			t.Fatalf("changed boot result = %+v, want rejected Exited", result)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("RestartService called %d times after boot change, want 0", calls)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("changed boot did not release pidfd")
		}
	})
}

func TestHelperUnitActionReportsReplacement(t *testing.T) {
	const (
		replacementPID   = 5151
		replacementStart = uint64(12000)
	)
	h := newHarness(t)
	target := t7UnitTarget(h, model.UnitManagerSystem)
	h.writeFile("5151/stat", procStatLine(replacementPID, replacementStart))
	wantReplacement := h.processID(replacementPID)
	restarter := &fakeUnitActionRestarter{
		obs: systemd.RestartObservation{
			State:      model.Measured,
			Accepted:   true,
			ObservedAt: h.clock.Now(),
			MainPID:    replacementPID,
		},
		onCall: func() {
			_ = os.Remove(filepath.Join(h.root, "100", "stat"))
		},
	}
	deps := t4ActionDeps(h)
	deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
	sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
	res, rerr := sess.Handle(context.Background(), access.MethodActionExecute, nil)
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
	if result.Kind != model.ActionRestartUnit || result.State != model.Measured || !result.Accepted {
		t.Fatalf("result = %+v, want accepted measured restart_unit", result)
	}
	if result.Replacement == nil || !result.Replacement.Equal(wantReplacement) {
		t.Fatalf("Replacement = %v, want %+v", result.Replacement, wantReplacement)
	}
	if result.Presence.State != model.Measured || result.Presence.Present != nil {
		t.Fatalf("Presence = %+v, want measured absent original", result.Presence)
	}

	t.Run("missing replacement identity downgrades", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{
				State:      model.Measured,
				Accepted:   true,
				ObservedAt: h.clock.Now(),
				MainPID:    replacementPID,
			},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		res, rerr := sess.Handle(context.Background(), access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute: %v", rerr)
		}
		result := res.(model.ActionResult)
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Incomplete || !result.Accepted || result.Reason != "replacement identity unavailable" {
			t.Fatalf("result = %+v, want accepted incomplete replacement identity unavailable", result)
		}
		if result.Replacement != nil {
			t.Fatalf("Replacement = %v, want nil", result.Replacement)
		}
	})

	t.Run("observer timeout preserved", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{
				State:      model.Incomplete,
				Reason:     "replacement not yet observed",
				Accepted:   true,
				ObservedAt: h.clock.Now(),
			},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		res, rerr := sess.Handle(context.Background(), access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute: %v", rerr)
		}
		result := res.(model.ActionResult)
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Incomplete || !result.Accepted || result.Reason != "replacement not yet observed" {
			t.Fatalf("result = %+v, want accepted incomplete replacement not yet observed", result)
		}
		if result.Presence.State != model.Measured || result.Presence.Present == nil {
			t.Fatalf("Presence = %+v, want measured present original", result.Presence)
		}
	})
}

func TestHelperContainerActionRequiresExactSocketAndFullID(t *testing.T) {
	ctx := context.Background()
	t.Run("invalid params", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*model.ContainerTarget)
		}{
			{"short id", func(target *model.ContainerTarget) { target.ContainerID = "0123abcd" }},
			{"non-hex id", func(target *model.ContainerTarget) { target.ContainerID = strings.Repeat("z", 64) }},
			{"path traversal dotdot", func(target *model.ContainerTarget) {
				target.EngineSocket = "/tmp/../" + strings.TrimPrefix(target.EngineSocket, "/")
			}},
			{"path traversal embedded", func(target *model.ContainerTarget) {
				target.EngineSocket = filepath.Dir(target.EngineSocket) + "/sub/../" + filepath.Base(target.EngineSocket)
			}},
			{"relative socket", func(target *model.ContainerTarget) { target.EngineSocket = "run/docker.sock" }},
			{"nil init process", func(target *model.ContainerTarget) { target.InitProcess = nil }},
			{"missing start time", func(target *model.ContainerTarget) { target.StartedAt = time.Time{} }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t)
				target, cleanup := t7ContainerTarget(t, h)
				defer cleanup()
				tc.mutate(&target)
				dockerCalls := 0
				h.dockerFactory = func(model.DockerEngine) DockerClient {
					dockerCalls++
					return &fakeDockerClient{container: t7MatchingContainer(target)}
				}
				restarterFactoryCalls := 0
				deps := t4ActionDeps(h)
				deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter {
					restarterFactoryCalls++
					return &fakeContainerActionRestarter{}
				}
				_, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), deps)
				if rerr == nil || rerr.Code != access.CodeInvalidParams {
					t.Fatalf("OpenScope error = %v, want invalid_params", rerr)
				}
				if dockerCalls != 0 {
					t.Fatalf("invalid container target reached DockerFactory %d times, want 0", dockerCalls)
				}
				if restarterFactoryCalls != 0 {
					t.Fatalf("invalid container target created restarter %d times, want 0", restarterFactoryCalls)
				}
				if opened := t7PidFDCount(h); opened != 0 {
					t.Fatalf("invalid container target pinned %d pidfds, want 0", opened)
				}
			})
		}
	})

	t.Run("rejects symlink and non-socket", func(t *testing.T) {
		for _, kind := range []string{"symlink", "regular"} {
			t.Run(kind, func(t *testing.T) {
				h := newHarness(t)
				target, cleanup := t7ContainerTarget(t, h)
				defer cleanup()
				dir := t.TempDir()
				path := filepath.Join(dir, "docker.sock")
				if kind == "symlink" {
					if err := os.Symlink(target.EngineSocket, path); err != nil {
						t.Fatalf("symlink: %v", err)
					}
				} else {
					if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
						t.Fatalf("write regular file: %v", err)
					}
				}
				target.EngineSocket = path
				dockerCalls := 0
				h.dockerFactory = func(model.DockerEngine) DockerClient {
					dockerCalls++
					return &fakeDockerClient{container: t7MatchingContainer(target)}
				}
				restarterFactoryCalls := 0
				deps := t4ActionDeps(h)
				deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter {
					restarterFactoryCalls++
					return &fakeContainerActionRestarter{}
				}
				_, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), deps)
				if rerr == nil || rerr.Code != access.CodeOutOfScope {
					t.Fatalf("OpenScope(%s) error = %v, want out_of_scope", kind, rerr)
				}
				if dockerCalls != 0 {
					t.Fatalf("%s socket reached DockerFactory %d times, want 0", kind, dockerCalls)
				}
				if restarterFactoryCalls != 0 {
					t.Fatalf("%s socket created restarter %d times, want 0", kind, restarterFactoryCalls)
				}
				if opened := t7PidFDCount(h); opened != 0 {
					t.Fatalf("%s socket pinned %d pidfds, want 0", kind, opened)
				}
			})
		}
	})

	t.Run("mismatched inspect identity", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*model.Container)
		}{
			{"id", func(c *model.Container) { c.ID = strings.Repeat("f", 64) }},
			{"started at", func(c *model.Container) { c.StartedAt = c.StartedAt.Add(time.Second) }},
			{"not running", func(c *model.Container) { c.State = "exited" }},
			{"init process", func(c *model.Container) { c.HostPID = 999 }},
			{"cgroup", func(c *model.Container) { c.CgroupID++ }},
			{"netns", func(c *model.Container) { c.NetNSInode++ }},
			{"inspect incomplete", func(c *model.Container) { c.DataState = model.Incomplete }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t)
				target, cleanup := t7ContainerTarget(t, h)
				defer cleanup()
				container := t7MatchingContainer(target)
				tc.mutate(&container)
				client := &fakeDockerClient{container: container}
				h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
				restarterFactoryCalls := 0
				deps := t4ActionDeps(h)
				deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter {
					restarterFactoryCalls++
					return &fakeContainerActionRestarter{}
				}
				_, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), deps)
				if rerr == nil || rerr.Code != access.CodeOutOfScope {
					t.Fatalf("OpenScope(%s mismatch) error = %v, want out_of_scope", tc.name, rerr)
				}
				if restarterFactoryCalls != 0 {
					t.Fatalf("%s mismatch created restarter %d times, want 0", tc.name, restarterFactoryCalls)
				}
				if opened := t7PidFDCount(h); opened != 0 {
					t.Fatalf("%s mismatch pinned %d pidfds, want 0", tc.name, opened)
				}
				if !client.isClosed() {
					t.Fatalf("%s mismatch did not close Docker client", tc.name)
				}
			})
		}
	})
}

func TestHelperContainerActionResolvesUnprivilegedIdentity(t *testing.T) {
	ctx := context.Background()

	t.Run("helper resolves zero cgroup and netns", func(t *testing.T) {
		h := newHarness(t)
		target, cleanup := t7ContainerTarget(t, h)
		defer cleanup()
		resolvedCG, resolvedNS := target.CgroupID, target.NetNSInode
		target.CgroupID, target.NetNSInode = 0, 0
		container := t7MatchingContainer(target)
		container.CgroupID, container.NetNSInode = resolvedCG, resolvedNS
		client := &fakeDockerClient{container: container}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
		restarter := &fakeContainerActionRestarter{
			obs: docker.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter { return restarter }
		sess, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), deps)
		if rerr != nil {
			t.Fatalf("OpenScope(partial target): %v", rerr)
		}
		defer sess.Close()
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
		if result.Kind != model.ActionRestartContainer || result.State != model.Incomplete ||
			!result.Accepted || !result.Started || result.Reason != "replacement identity unavailable" {
			t.Fatalf("result = %+v, want accepted incomplete restart with identity unavailable", result)
		}
		calls, targets := restarter.snapshot()
		if calls != 1 || len(targets) != 1 {
			t.Fatalf("restarter calls/targets = %d/%d, want 1/1", calls, len(targets))
		}
		want := target
		want.CgroupID, want.NetNSInode = resolvedCG, resolvedNS
		if targets[0] != want {
			t.Fatalf("restarter target = %+v, want resolved %+v", targets[0], want)
		}
		if !client.isClosed() {
			t.Fatal("container action execute did not close Docker client")
		}
	})

	t.Run("mismatched provided cgroup rejected", func(t *testing.T) {
		h := newHarness(t)
		target, cleanup := t7ContainerTarget(t, h)
		defer cleanup()
		resolvedCG, resolvedNS := target.CgroupID, target.NetNSInode
		target.CgroupID = resolvedCG + 1
		target.NetNSInode = 0
		container := t7MatchingContainer(target)
		container.CgroupID, container.NetNSInode = resolvedCG, resolvedNS
		client := &fakeDockerClient{container: container}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
		restarterFactoryCalls := 0
		deps := t4ActionDeps(h)
		deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter {
			restarterFactoryCalls++
			return &fakeContainerActionRestarter{}
		}
		_, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), deps)
		if rerr == nil || rerr.Code != access.CodeOutOfScope || rerr.Message != "container cgroup mismatch" {
			t.Fatalf("OpenScope(mismatch) error = %v, want out_of_scope container cgroup mismatch", rerr)
		}
		if opened := t7PidFDCount(h); opened != 0 {
			t.Fatalf("mismatch pinned %d pidfds, want 0", opened)
		}
		if restarterFactoryCalls != 0 {
			t.Fatalf("mismatch created restarter %d times, want 0", restarterFactoryCalls)
		}
		if !client.isClosed() {
			t.Fatal("mismatch did not close Docker client")
		}
	})

	t.Run("missing privileged identity fails concretely", func(t *testing.T) {
		cases := []struct {
			name       string
			mutate     func(*model.Container)
			wantReason string
		}{
			{"cgroup", func(c *model.Container) { c.CgroupID = 0 }, "container cgroup unavailable"},
			{"netns", func(c *model.Container) { c.NetNSInode = 0 }, "container network namespace unavailable"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newHarness(t)
				target, cleanup := t7ContainerTarget(t, h)
				defer cleanup()
				resolvedCG, resolvedNS := target.CgroupID, target.NetNSInode
				target.CgroupID, target.NetNSInode = 0, 0
				container := t7MatchingContainer(target)
				container.CgroupID, container.NetNSInode = resolvedCG, resolvedNS
				tc.mutate(&container)
				client := &fakeDockerClient{container: container}
				h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
				restarterFactoryCalls := 0
				deps := t4ActionDeps(h)
				deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter {
					restarterFactoryCalls++
					return &fakeContainerActionRestarter{}
				}
				_, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), deps)
				if rerr == nil || rerr.Code != access.CodeOutOfScope || rerr.Message != tc.wantReason {
					t.Fatalf("OpenScope(missing %s) error = %v, want out_of_scope %s", tc.name, rerr, tc.wantReason)
				}
				if opened := t7PidFDCount(h); opened != 0 {
					t.Fatalf("missing %s pinned %d pidfds, want 0", tc.name, opened)
				}
				if restarterFactoryCalls != 0 {
					t.Fatalf("missing %s created restarter %d times, want 0", tc.name, restarterFactoryCalls)
				}
				if !client.isClosed() {
					t.Fatalf("missing %s did not close Docker client", tc.name)
				}
			})
		}
	})

	t.Run("execute revalidation catches identity drift", func(t *testing.T) {
		h := newHarness(t)
		target, cleanup := t7ContainerTarget(t, h)
		defer cleanup()
		resolvedCG, resolvedNS := target.CgroupID, target.NetNSInode
		target.CgroupID, target.NetNSInode = 0, 0
		container := t7MatchingContainer(target)
		container.CgroupID, container.NetNSInode = resolvedCG, resolvedNS
		client := &fakeDockerClient{container: container}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
		restarterFactoryCalls := 0
		deps := t4ActionDeps(h)
		deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter {
			restarterFactoryCalls++
			return &fakeContainerActionRestarter{}
		}
		sess, rerr := OpenScope(ctx, t7ContainerRequest(target, model.ActionElevationHelper), deps)
		if rerr != nil {
			t.Fatalf("OpenScope(partial target): %v", rerr)
		}
		defer sess.Close()
		client.set(func(c *model.Container) { c.CgroupID++ })
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute: %v", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want model.ActionResult", res)
		}
		if result.State != model.Denied || result.Accepted || result.Reason != "container cgroup mismatch" {
			t.Fatalf("result = %+v, want denied cgroup mismatch", result)
		}
		if restarterFactoryCalls != 0 {
			t.Fatalf("drifted identity created restarter %d times, want 0", restarterFactoryCalls)
		}
		if !client.isClosed() {
			t.Fatal("drifted identity did not close Docker client")
		}
	})
}

func TestHelperContainerActionCallsOnlyRestartClientOnce(t *testing.T) {
	const (
		replacementPID   = 5152
		replacementStart = uint64(13000)
	)
	h := newHarness(t)
	target, cleanup := t7ContainerTarget(t, h)
	defer cleanup()
	h.writeFile("5152/stat", procStatLine(replacementPID, replacementStart))
	wantReplacement := h.processID(replacementPID)
	client := &fakeDockerClient{container: t7MatchingContainer(target)}
	h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
	startedAt := target.StartedAt.Add(time.Minute)
	restarter := &fakeContainerActionRestarter{
		obs: docker.RestartObservation{
			State:      model.Measured,
			Accepted:   true,
			ObservedAt: h.clock.Now(),
			HostPID:    replacementPID,
			StartedAt:  startedAt,
		},
		onCall: func() {
			_ = os.Remove(filepath.Join(h.root, "100", "stat"))
		},
	}
	factoryCalls := 0
	var gotEngine model.DockerEngine
	deps := t4ActionDeps(h)
	deps.DockerActionRestarter = func(engine model.DockerEngine) docker.ActionRestarter {
		factoryCalls++
		gotEngine = engine
		return restarter
	}
	sess := t7OpenAction(t, t7ContainerRequest(target, model.ActionElevationHelper), deps)
	pidfd := h.lastPidFD(100)
	if pidfd == nil || pidfd.isClosed() {
		t.Fatal("container action open did not keep init pidfd pinned")
	}
	res, rerr := sess.Handle(context.Background(), access.MethodActionExecute, nil)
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
	if result.Kind != model.ActionRestartContainer || result.State != model.Measured || !result.Accepted || !result.Started {
		t.Fatalf("result = %+v, want accepted measured started restart_container", result)
	}
	if result.Reason != "" {
		t.Fatalf("Reason = %q, want empty", result.Reason)
	}
	if !result.ReplacementStartedAt.Equal(startedAt) {
		t.Fatalf("ReplacementStartedAt = %v, want %v", result.ReplacementStartedAt, startedAt)
	}
	if result.Replacement == nil || !result.Replacement.Equal(wantReplacement) {
		t.Fatalf("Replacement = %v, want %+v", result.Replacement, wantReplacement)
	}
	if result.Presence.State != model.Measured || result.Presence.Present != nil {
		t.Fatalf("Presence = %+v, want measured absent original init", result.Presence)
	}
	if factoryCalls != 1 {
		t.Fatalf("DockerActionRestarter factory calls = %d, want 1", factoryCalls)
	}
	if gotEngine.SocketPath != target.EngineSocket {
		t.Fatalf("restarter engine = %+v, want socket %q", gotEngine, target.EngineSocket)
	}
	calls, targets := restarter.snapshot()
	if calls != 1 || len(targets) != 1 || targets[0] != target {
		t.Fatalf("RestartContainer calls/targets = %d %+v, want 1 %+v", calls, targets, target)
	}
	if !pidfd.isClosed() {
		t.Fatal("container action execute did not release pidfd")
	}
	if !client.isClosed() {
		t.Fatal("container action execute did not close Docker client")
	}
	if _, rerr := sess.Handle(context.Background(), access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
		t.Fatalf("second action.execute error = %v, want session_closed", rerr)
	}
	if calls, _ := restarter.snapshot(); calls != 1 {
		t.Fatalf("second action.execute called restarter; calls = %d, want 1", calls)
	}
	if factoryCalls != 1 {
		t.Fatalf("second action.execute recreated restarter; factory calls = %d, want 1", factoryCalls)
	}
}

func TestHelperActionSessionCanPingCloseAndThenCannotExecute(t *testing.T) {
	ctx := context.Background()
	wantOps := []access.Operation{access.OperationActionExecute, access.OperationPing, access.OperationClose}

	t.Run("close releases resources", func(t *testing.T) {
		h := newHarness(t)
		target, cleanup := t7ContainerTarget(t, h)
		defer cleanup()
		client := &fakeDockerClient{container: t7MatchingContainer(target)}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
		restarter := &fakeContainerActionRestarter{
			obs: docker.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter { return restarter }
		sess := t7OpenAction(t, t7ContainerRequest(target, model.ActionElevationHelper), deps)
		grant := sess.Grant()
		if grant.Kind != access.ScopeAction {
			t.Fatalf("grant kind = %q, want action", grant.Kind)
		}
		if len(grant.Operations) != len(wantOps) {
			t.Fatalf("grant operations = %v, want %v", grant.Operations, wantOps)
		}
		for i, op := range wantOps {
			if grant.Operations[i] != op {
				t.Fatalf("grant operations = %v, want %v", grant.Operations, wantOps)
			}
		}
		if _, rerr := sess.Handle(ctx, access.MethodPing, nil); rerr != nil {
			t.Fatalf("ping before close: %v", rerr)
		}
		res, rerr := sess.Handle(ctx, access.MethodClose, nil)
		if rerr != nil {
			t.Fatalf("close: %v", rerr)
		}
		if closeResult, ok := res.(access.CloseResult); !ok || !closeResult.Closed {
			t.Fatalf("close result = %#v, want Closed true", res)
		}
		if pidfd := h.lastPidFD(100); pidfd == nil || !pidfd.isClosed() {
			t.Fatal("action close did not release pinned pidfd")
		}
		if !client.isClosed() {
			t.Fatal("action close did not close Docker client")
		}
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
			t.Fatalf("action.execute after close error = %v, want session_closed", rerr)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("RestartContainer called %d times after close, want 0", calls)
		}
	})

	t.Run("expiry releases container resources", func(t *testing.T) {
		h := newHarness(t)
		target, cleanup := t7ContainerTarget(t, h)
		defer cleanup()
		client := &fakeDockerClient{container: t7MatchingContainer(target)}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
		restarter := &fakeContainerActionRestarter{
			obs: docker.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter { return restarter }
		sess := t7OpenAction(t, t7ContainerRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)
		h.clock.advance(2*time.Minute + time.Second)
		if _, rerr := sess.Handle(ctx, access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionExpired {
			t.Fatalf("ping after action ttl error = %v, want session_expired", rerr)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("container action ttl expiry did not release pidfd")
		}
		if !client.isClosed() {
			t.Fatal("container action ttl expiry did not close Docker client")
		}
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
			t.Fatalf("action.execute after expiry error = %v, want session_closed", rerr)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("RestartContainer called %d times after expiry, want 0", calls)
		}
	})
}

func TestHelperActionInFlightSurvivesTargetExitAndClockExpiry(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		during func(*harness, *fakePidFD)
	}{
		{
			name: "target pidfd exits",
			during: func(_ *harness, pidfd *fakePidFD) {
				pidfd.setExited(true)
			},
		},
		{
			name: "idle timeout passes",
			during: func(h *harness, _ *fakePidFD) {
				h.clock.advance(actionSessionIdleTimeout + time.Second)
			},
		},
		{
			name: "absolute ttl passes",
			during: func(h *harness, _ *fakePidFD) {
				h.clock.advance(actionSessionTTL + time.Second)
			},
		},
		{
			name: "target exits and expiry passes",
			during: func(h *harness, pidfd *fakePidFD) {
				pidfd.setExited(true)
				h.clock.advance(actionSessionTTL + time.Second)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			target := t7UnitTarget(h, model.UnitManagerSystem)
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			restarter := &fakeUnitActionRestarter{
				obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
			}
			restarter.onCall = func() {
				close(entered)
				<-release
			}
			deps := t4ActionDeps(h)
			deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
			sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps).(*session)
			pidfd := h.lastPidFD(100)
			if pidfd == nil {
				t.Fatal("unit action open did not pin MainProcess pidfd")
			}

			type outcome struct {
				res  any
				rerr *access.RemoteError
			}
			done := make(chan outcome, 1)
			go func() {
				res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
				done <- outcome{res: res, rerr: rerr}
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("action execute did not enter restarter")
			}

			tc.during(h, pidfd)
			if sess.expiredNow() {
				t.Fatal("in-flight action session expired")
			}
			sess.mu.Lock()
			closed := sess.closed
			expireErr := sess.expireLocked(h.clock.Now())
			sess.mu.Unlock()
			if closed {
				t.Fatal("in-flight action session closed")
			}
			if expireErr != nil {
				t.Fatalf("in-flight action expiry check = %v, want nil", expireErr)
			}

			unblock()
			var got outcome
			select {
			case got = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("action execute did not complete")
			}
			if got.rerr != nil {
				t.Fatalf("action.execute error = %v, want typed result", got.rerr)
			}
			result, ok := got.res.(model.ActionResult)
			if !ok {
				t.Fatalf("action result type = %T, want model.ActionResult", got.res)
			}
			if err := result.Validate(); err != nil {
				t.Fatalf("action result invalid: %v", err)
			}
			if result.Kind != model.ActionRestartUnit || result.State != model.Measured || !result.Accepted {
				t.Fatalf("action result = %+v, want accepted measured restart_unit", result)
			}
			if calls, _ := restarter.snapshot(); calls != 1 {
				t.Fatalf("RestartService calls = %d, want 1", calls)
			}
			if !pidfd.isClosed() {
				t.Fatal("action execute did not release pidfd")
			}
			if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
				t.Fatalf("second action.execute error = %v, want session_closed", rerr)
			}
			if calls, _ := restarter.snapshot(); calls != 1 {
				t.Fatalf("second action.execute called restarter; calls = %d, want 1", calls)
			}
		})
	}
}

func TestServeActionExecuteInFlightSurvivesSessionTicker(t *testing.T) {
	h := newHarness(t)
	target := t7UnitTarget(h, model.UnitManagerSystem)
	entered := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	restarter := &fakeUnitActionRestarter{
		obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
	}
	var enteredOnce sync.Once
	restarter.onCallCtx = func(ctx context.Context) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
		case <-ctx.Done():
			close(canceled)
		}
	}
	deps := t4ActionDeps(h)
	deps.SessionCheckPeriod = time.Millisecond
	deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
	inst := startServeInstance(t, deps)
	ctx := context.Background()
	if _, err := inst.client.Open(ctx, t7UnitRequest(target, model.ActionElevationHelper)); err != nil {
		t.Fatalf("Open action scope: %v", err)
	}
	pidfd := h.lastPidFD(100)
	if pidfd == nil {
		t.Fatal("unit action open did not pin MainProcess pidfd")
	}

	type outcome struct {
		result model.ActionResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := inst.client.ExecuteAction(ctx)
		done <- outcome{result: result, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("action execute did not enter restarter")
	}

	pidfd.setExited(true)
	h.clock.advance(actionSessionTTL + time.Second)
	select {
	case <-canceled:
		t.Fatal("session ticker cancelled in-flight action")
	case <-time.After(25 * time.Millisecond):
	}
	unblock()
	var got outcome
	select {
	case got = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("action execute did not return result")
	}
	if got.err != nil {
		t.Fatalf("ExecuteAction error = %v, want typed result", got.err)
	}
	if err := got.result.Validate(); err != nil {
		t.Fatalf("action result invalid: %v", err)
	}
	if got.result.Kind != model.ActionRestartUnit || got.result.State != model.Measured || !got.result.Accepted {
		t.Fatalf("action result = %+v, want accepted measured restart_unit", got.result)
	}
	if got.result.Presence.Reason == "cancelled" {
		t.Fatal("in-flight action observation was cancelled")
	}
	if !pidfd.isClosed() {
		t.Fatal("action execute did not release pidfd")
	}
}

func TestServeActionSessionExpiresWithoutInFlightAction(t *testing.T) {
	h := newHarness(t)
	target := t7UnitTarget(h, model.UnitManagerSystem)
	restarter := &fakeUnitActionRestarter{
		obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
	}
	deps := t4ActionDeps(h)
	deps.SessionCheckPeriod = 2 * time.Millisecond
	deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
	inst := startServeInstance(t, deps)
	ctx := context.Background()
	if _, err := inst.client.Open(ctx, t7UnitRequest(target, model.ActionElevationHelper)); err != nil {
		t.Fatalf("Open action scope: %v", err)
	}
	pidfd := h.lastPidFD(100)
	if pidfd == nil {
		t.Fatal("unit action open did not pin MainProcess pidfd")
	}
	h.clock.advance(actionSessionIdleTimeout + time.Second)
	err := inst.wait(t, 2*time.Second)
	if err != nil {
		t.Fatalf("Serve after normal action idle expiry error = %v, want nil", err)
	}
	if !pidfd.isClosed() {
		t.Fatal("normal action expiry did not release pidfd")
	}
	if calls, _ := restarter.snapshot(); calls != 0 {
		t.Fatalf("RestartService called %d times for expired session, want 0", calls)
	}
}

func TestHelperActionBootIDReadFailureIsNotExited(t *testing.T) {
	ctx := context.Background()

	t.Run("process signal missing boot id", func(t *testing.T) {
		h := newHarness(t)
		sess := t4OpenActionScope(t, h, t4ActionRequest(t4SignalTarget(h), model.ActionElevationHelper))
		pidfd := h.lastPidFD(100)
		if err := os.Remove(filepath.Join(h.root, "sys", "kernel", "random", "boot_id")); err != nil {
			t.Fatalf("remove boot_id: %v", err)
		}
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute error = %v, want typed result", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want model.ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State == model.Exited {
			t.Fatalf("missing boot id result = %+v, must not be Exited", result)
		}
		if result.State != model.Incomplete || result.Reason != "boot id unavailable" {
			t.Fatalf("missing boot id result = %+v, want rejected Incomplete boot id unavailable", result)
		}
		if result.Accepted || result.Sent {
			t.Fatalf("missing boot id Accepted=%v Sent=%v, want false/false", result.Accepted, result.Sent)
		}
		if signals := t4Signals(pidfd); len(signals) != 0 {
			t.Fatalf("missing boot id sent signals = %v, want none", signals)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("missing boot id did not release pidfd")
		}
	})

	t.Run("unit restart missing boot id", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)
		if err := os.Remove(filepath.Join(h.root, "sys", "kernel", "random", "boot_id")); err != nil {
			t.Fatalf("remove boot_id: %v", err)
		}
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute error = %v, want typed result", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want model.ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State == model.Exited {
			t.Fatalf("missing boot id result = %+v, must not be Exited", result)
		}
		if result.State != model.Incomplete || result.Reason != "boot id unavailable" || result.Accepted {
			t.Fatalf("missing boot id result = %+v, want rejected Incomplete boot id unavailable", result)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("RestartService called %d times with missing boot id, want 0", calls)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("missing boot id did not release pidfd")
		}
	})

	t.Run("container restart missing boot id", func(t *testing.T) {
		h := newHarness(t)
		target, cleanup := t7ContainerTarget(t, h)
		defer cleanup()
		client := &fakeDockerClient{container: t7MatchingContainer(target)}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return client }
		restarter := &fakeContainerActionRestarter{
			obs: docker.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.DockerActionRestarter = func(model.DockerEngine) docker.ActionRestarter { return restarter }
		sess := t7OpenAction(t, t7ContainerRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)
		if err := os.Remove(filepath.Join(h.root, "sys", "kernel", "random", "boot_id")); err != nil {
			t.Fatalf("remove boot_id: %v", err)
		}
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute error = %v, want typed result", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want model.ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State == model.Exited {
			t.Fatalf("missing boot id result = %+v, must not be Exited", result)
		}
		if result.State != model.Incomplete || result.Reason != "boot id unavailable" || result.Accepted {
			t.Fatalf("missing boot id result = %+v, want rejected Incomplete boot id unavailable", result)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("RestartContainer called %d times with missing boot id, want 0", calls)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("missing boot id did not release pidfd")
		}
		if !client.isClosed() {
			t.Fatal("missing boot id did not close Docker client")
		}
	})

	t.Run("missing pid remains exited", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)
		if err := os.Remove(filepath.Join(h.root, "100", "stat")); err != nil {
			t.Fatalf("remove stat: %v", err)
		}
		res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
		if rerr != nil {
			t.Fatalf("action.execute error = %v, want typed result", rerr)
		}
		result, ok := res.(model.ActionResult)
		if !ok {
			t.Fatalf("result type = %T, want model.ActionResult", res)
		}
		if err := result.Validate(); err != nil {
			t.Fatalf("result invalid: %v", err)
		}
		if result.State != model.Exited || result.Reason != "process exited" || result.Accepted {
			t.Fatalf("missing pid result = %+v, want rejected Exited process exited", result)
		}
		if calls, _ := restarter.snapshot(); calls != 0 {
			t.Fatalf("RestartService called %d times with missing pid, want 0", calls)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("missing pid did not release pidfd")
		}
	})
}
