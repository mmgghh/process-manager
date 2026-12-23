package helper

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/processctl"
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
