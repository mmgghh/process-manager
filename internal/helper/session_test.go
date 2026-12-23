package helper

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

func TestHelperRejectsUnknownMethod(t *testing.T) {
	h := newHarness(t)
	sess := h.openProcess(t)
	for _, method := range []string{"shell", "file_read", "signal", "write", "exec", "restart", "capture"} {
		if _, rerr := sess.Handle(context.Background(), method, nil); rerr == nil || rerr.Code != access.CodeUnknownMethod {
			t.Errorf("method %q error = %v, want unknown_method", method, rerr)
		}
	}
}

func TestScopeRejectsMethodOutsideAllowlist(t *testing.T) {
	t.Run("process rejects container", func(t *testing.T) {
		h := newHarness(t)
		sess := h.openProcess(t)
		if _, rerr := sess.Handle(context.Background(), access.MethodContainer, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("process container method error = %v, want out_of_scope", rerr)
		}
	})
	t.Run("port rejects process methods", func(t *testing.T) {
		h := newHarness(t)
		scope := portScopeFor(h.hostInode, 8080, "127.0.0.1", model.TransportTCP)
		sess, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopePort, Port: &scope}, h.deps())
		if rerr != nil {
			t.Fatalf("OpenScope: %v", rerr)
		}
		defer sess.Close()
		for _, method := range []string{access.MethodDetail, access.MethodThreads, access.MethodProxy, access.MethodContainer} {
			if _, rerr := sess.Handle(context.Background(), method, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
				t.Errorf("port %s error = %v, want out_of_scope", method, rerr)
			}
		}
	})
	t.Run("container rejects process and proxy methods", func(t *testing.T) {
		h := newHarness(t)
		scope, cleanup := makeContainerScope(t, h)
		defer cleanup()
		h.netNSInode = scope.NetNSInode
		h.dockerFactory = func(model.DockerEngine) DockerClient {
			return &fakeDockerClient{container: matchingContainer(scope)}
		}
		sess, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps())
		if rerr != nil {
			t.Fatalf("OpenScope: %v", rerr)
		}
		defer sess.Close()
		for _, method := range []string{access.MethodDetail, access.MethodThreads, access.MethodProxy} {
			if _, rerr := sess.Handle(context.Background(), method, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
				t.Errorf("container %s error = %v, want out_of_scope", method, rerr)
			}
		}
	})
}

func TestSessionExpiresAtAbsoluteTTL(t *testing.T) {
	h := newHarness(t)
	h.idle = 2 * time.Hour // isolate the absolute TTL from the idle timer
	sess, rerr := OpenScope(context.Background(), h.processRequest(), h.deps())
	if rerr != nil {
		t.Fatalf("OpenScope: %v", rerr)
	}
	expires := sess.Grant().ExpiresAt
	if !expires.Equal(h.clock.Now().Add(DefaultTTL)) {
		t.Fatalf("ExpiresAt = %v, want %v", expires, h.clock.Now().Add(DefaultTTL))
	}
	pidfd := h.lastPidFD(100)
	h.clock.advance(29 * time.Minute)
	if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr != nil {
		t.Fatalf("ping before TTL: %v", rerr)
	}
	if got := sess.Grant().ExpiresAt; !got.Equal(expires) {
		t.Fatalf("activity extended ExpiresAt from %v to %v", expires, got)
	}
	h.clock.advance(2 * time.Minute)
	if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionExpired {
		t.Fatalf("ping after TTL error = %v, want session_expired", rerr)
	}
	if !pidfd.isClosed() {
		t.Fatal("expiry did not release pidfd")
	}
	if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
		t.Fatalf("ping after expired close = %v, want session_closed", rerr)
	}
}

func TestIdleSessionExpires(t *testing.T) {
	h := newHarness(t)
	sess, rerr := OpenScope(context.Background(), h.processRequest(), h.deps())
	if rerr != nil {
		t.Fatalf("OpenScope: %v", rerr)
	}
	pidfd := h.lastPidFD(100)
	h.clock.advance(59 * time.Second)
	if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr != nil {
		t.Fatalf("ping at 59s: %v", rerr)
	}
	h.clock.advance(50 * time.Second)
	if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr != nil {
		t.Fatalf("ping 50s after heartbeat: %v", rerr)
	}
	h.clock.advance(DefaultIdleTimeout + time.Second)
	if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionExpired {
		t.Fatalf("ping after idle timeout error = %v, want session_expired", rerr)
	}
	if !pidfd.isClosed() {
		t.Fatal("idle expiry did not release pidfd")
	}
}

func TestCloseReleasesDescriptors(t *testing.T) {
	t.Run("process", func(t *testing.T) {
		h := newHarness(t)
		sess := h.openProcess(t)
		pidfd := h.lastPidFD(100)
		if err := sess.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if !pidfd.isClosed() || pidfd.closeCnt != 1 {
			t.Fatalf("pidfd closed=%v count=%d", pidfd.isClosed(), pidfd.closeCnt)
		}
		if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
			t.Fatalf("Handle after Close error = %v, want session_closed", rerr)
		}
		if err := sess.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
		if pidfd.closeCnt != 1 {
			t.Fatalf("second Close repeated pidfd close: %d", pidfd.closeCnt)
		}
	})
	t.Run("container", func(t *testing.T) {
		h := newHarness(t)
		scope, cleanup := makeContainerScope(t, h)
		defer cleanup()
		h.netNSInode = scope.NetNSInode
		dockerClient := &fakeDockerClient{container: matchingContainer(scope)}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return dockerClient }
		sess, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps())
		if rerr != nil {
			t.Fatalf("OpenScope: %v", rerr)
		}
		pidfd := h.lastPidFD(scope.InitProcess.PID)
		if err := sess.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if !pidfd.isClosed() || !dockerClient.isClosed() {
			t.Fatalf("container close: pidfd=%v docker=%v", pidfd.isClosed(), dockerClient.isClosed())
		}
		if closed := h.closeFDSnapshot(); len(closed) != 1 || closed[0] != h.netNSFD-1 {
			t.Fatalf("closed fds = %v", closed)
		}
		if err := sess.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
		if len(h.closeFDSnapshot()) != 1 || pidfd.closeCnt != 1 {
			t.Fatalf("second Close repeated descriptor close")
		}
	})
}

func TestScopeRejectsForgedTargetFields(t *testing.T) {
	h := newHarness(t)
	provider := capture.NewFakeProvider(capture.Capabilities{Available: true, Provider: "fake", ByteScope: capture.ByteScopeSocketAppBytes})
	h.provider = provider
	sess := h.openProcess(t)
	ctx := context.Background()

	for _, raw := range []string{
		`{"pid":2}`,
		`{"netns":1}`,
		`{"path":"/etc/passwd"}`,
		`{"target":{"process":{"boot_id":"b","pid":1,"start_ticks":1}}}`,
		`null`,
		`[]`,
	} {
		if _, rerr := sess.Handle(ctx, access.MethodDetail, []byte(raw)); rerr == nil || rerr.Code != access.CodeInvalidParams {
			t.Errorf("detail params %s error = %v, want invalid_params", raw, rerr)
		}
	}
	for _, raw := range []string{
		`{"pid":1}`,
		`{"netns":1}`,
		`{"path":"/etc/passwd"}`,
		`{"target":{"process":{"boot_id":"b","pid":1,"start_ticks":1}}}`,
		`{"process":{"boot_id":"b","pid":1,"start_ticks":1}}`,
		`{"port":{"netns_inode":1,"protocols":["tcp"],"local_port":80,"bind_addr":"127.0.0.1"}}`,
		`{"container":{"container_id":"` + strings.Repeat("a", 64) + `"}}`,
	} {
		if _, rerr := sess.Handle(ctx, access.MethodCaptureStart, []byte(raw)); rerr == nil || rerr.Code != access.CodeInvalidParams {
			t.Errorf("capture.start params %s error = %v, want invalid_params", raw, rerr)
		}
	}
	if reqs := provider.Requests(); len(reqs) != 0 {
		t.Fatalf("forged capture params reached provider: %+v", reqs)
	}
}

func TestCaptureNotAllowedOutsideCaptureMethods(t *testing.T) {
	h := newHarness(t)
	provider := capture.NewFakeProvider(capture.Capabilities{Available: true, Provider: "fake", ByteScope: capture.ByteScopeSocketAppBytes})
	h.provider = provider
	sess := h.openProcess(t)
	ctx := context.Background()

	// Capture fields are rejected on non-capture methods.
	if _, rerr := sess.Handle(ctx, access.MethodDetail, []byte(`{"capture":{"duration":1000000000}}`)); rerr == nil || rerr.Code != access.CodeInvalidParams {
		t.Fatalf("detail with capture params error = %v, want invalid_params", rerr)
	}
	// There is no bare "capture" method.
	if _, rerr := sess.Handle(ctx, "capture", nil); rerr == nil || rerr.Code != access.CodeUnknownMethod {
		t.Fatalf("bare capture method error = %v, want unknown_method", rerr)
	}
	// capture.stop is allowed and idempotent without an active capture.
	for i := 0; i < 2; i++ {
		res, rerr := sess.Handle(ctx, access.MethodCaptureStop, nil)
		if rerr != nil {
			t.Fatalf("capture.stop %d: %v", i, rerr)
		}
		if _, ok := res.(access.CaptureStopResult); !ok {
			t.Fatalf("capture.stop result type = %T", res)
		}
	}
	// A valid capture.start streams through the hook using the pinned target.
	res, rerr := sess.Handle(ctx, access.MethodCaptureStart, []byte(`{"protocols":["tcp"],"duration":1000000000,"remote_addr":"127.0.0.1","remote_port":443}`))
	if rerr != nil {
		t.Fatalf("capture.start: %v", rerr)
	}
	stream, ok := res.(*CaptureStream)
	if !ok {
		t.Fatalf("capture.start result type = %T", res)
	}
	if !stream.Start.Capabilities.Available || stream.Start.Capabilities.Provider != "fake" || stream.Start.Duration != time.Second {
		t.Fatalf("capture start result = %+v", stream.Start)
	}
	last, ok := provider.LastRequest()
	if !ok || last.Target.Process == nil || *last.Target.Process != h.processID(100) {
		t.Fatalf("provider request target = %+v, want pinned process", last.Target)
	}
	if last.RemoteAddr.String() != "127.0.0.1" || last.RemotePort != 443 || len(last.Protocols) != 1 || last.Protocols[0] != model.TransportTCP {
		t.Fatalf("provider request filters = %+v", last)
	}
	// Stop is idempotent and provider cancellation finishes the stream.
	if _, rerr := sess.Handle(ctx, access.MethodCaptureStop, nil); rerr != nil {
		t.Fatalf("capture.stop active: %v", rerr)
	}
	if _, rerr := sess.Handle(ctx, access.MethodCaptureStop, nil); rerr != nil {
		t.Fatalf("capture.stop second: %v", rerr)
	}
	done := make(chan struct{})
	go func() {
		for range stream.Events {
		}
		close(done)
	}()
	stream.releaseCapture()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("capture stream did not close")
	}

	// Without a provider, capture.start is unavailable, never a fake empty success.
	h2 := newHarness(t)
	sess2 := h2.openProcess(t)
	if _, rerr := sess2.Handle(ctx, access.MethodCaptureStart, nil); rerr == nil || rerr.Code != access.CodeUnavailable {
		t.Fatalf("capture.start without provider error = %v, want unavailable", rerr)
	}
}

func TestTargetExitDefersSessionCloseWhileCaptureActive(t *testing.T) {
	h := newHarness(t)
	h.provider = newBlockingProvider()
	sessIface := h.openProcess(t)
	sess := sessIface.(*session)
	res, rerr := sess.Handle(context.Background(), access.MethodCaptureStart, []byte(`{"duration":1000000000}`))
	if rerr != nil {
		t.Fatalf("capture.start: %v", rerr)
	}
	stream := res.(*CaptureStream)
	defer stream.releaseCapture()
	pidfd := h.lastPidFD(100)
	pidfd.setExited(true)
	if sess.expiredNow() {
		t.Fatal("session expired before active capture could emit target_exited summary")
	}
	if rerr := sess.expireLocked(h.clock.Now()); rerr != nil {
		t.Fatalf("expireLocked rejected heartbeat during active capture target exit: %v", rerr)
	}
	stream.releaseCapture()
	if !sess.expiredNow() {
		t.Fatal("session did not expire after capture released")
	}
}
