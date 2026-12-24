package helper

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/systemd"
)

func TestSymlinkEngineSocketRejected(t *testing.T) {
	h := newHarness(t)
	scope, cleanup := makeContainerScope(t, h)
	defer cleanup()

	linkDir := t.TempDir()
	linkPath := filepath.Join(linkDir, "engine.sock")
	if err := os.Symlink(scope.EngineSocket, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	scope.EngineSocket = linkPath
	var factoryCalls atomic.Int32
	h.dockerFactory = func(model.DockerEngine) DockerClient {
		factoryCalls.Add(1)
		return &fakeDockerClient{container: matchingContainer(scope)}
	}
	if _, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps()); rerr == nil || rerr.Code != access.CodeOutOfScope {
		t.Fatalf("symlink engine socket error = %v, want out_of_scope", rerr)
	}
	if factoryCalls.Load() != 0 {
		t.Fatal("symlink engine socket reached Docker client factory")
	}

	// A regular file is rejected as well.
	regular := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	scope.EngineSocket = regular
	if _, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps()); rerr == nil || rerr.Code != access.CodeOutOfScope {
		t.Fatalf("regular file engine socket error = %v, want out_of_scope", rerr)
	}
	if factoryCalls.Load() != 0 {
		t.Fatal("regular file engine socket reached Docker client factory")
	}
}

func TestEngineSocketSymlinkSwapAfterOpenRejected(t *testing.T) {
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
	if err := os.Remove(scope.EngineSocket); err != nil {
		t.Fatalf("remove socket: %v", err)
	}
	linkDir := t.TempDir()
	linkPath := filepath.Join(linkDir, "fake.sock")
	if err := os.Symlink(scope.EngineSocket, linkPath); err != nil {
		t.Fatal(err)
	}
	// Replace the original engine path with a symlink to an unrelated path.
	if err := os.Symlink(linkPath, scope.EngineSocket); err != nil {
		t.Fatal(err)
	}
	if _, rerr := sess.Handle(context.Background(), access.MethodContainer, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
		t.Fatalf("Handle after engine symlink swap = %v, want out_of_scope", rerr)
	}
	if !dockerClient.isClosed() {
		t.Fatal("engine identity change did not close Docker client")
	}
}

func TestConcurrentRequestsAndCloseAreSafe(t *testing.T) {
	h := newHarness(t)
	sess := h.openProcess(t)
	pidfd := h.lastPidFD(100)
	ctx := context.Background()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				switch (g + i) % 4 {
				case 0:
					_, _ = sess.Handle(ctx, access.MethodPing, nil)
				case 1:
					_, _ = sess.Handle(ctx, access.MethodDetail, nil)
				case 2:
					_, _ = sess.Handle(ctx, access.MethodProxy, nil)
				case 3:
					_, _ = sess.Handle(ctx, access.MethodThreads, nil)
				}
			}
		}(g)
	}
	// Let some requests interleave with Close.
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = sess.Close()
	}()
	wg.Wait()
	if !pidfd.isClosed() {
		t.Fatal("concurrent Close did not release pidfd")
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("final Close: %v", err)
	}
}

func TestConcurrentServerRequestsAndEOFSafe(t *testing.T) {
	h := newHarness(t)
	inst := startServeInstance(t, h.deps())
	ctx := context.Background()
	if _, err := inst.client.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.client.Open(ctx, h.processRequest()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				_, _ = inst.client.Detail(ctx)
				if _, err := inst.client.Ping(ctx); err != nil {
					if access.ErrorCode(err) == access.CodeHelperClosed {
						return
					}
				}
			}
		}()
	}
	// Close the raw pipe while requests are in flight.
	_ = inst.clientConn.Close()
	wg.Wait()
	inst.cancel()
	if err := inst.wait(t, 2*time.Second); err != nil && !strings.Contains(err.Error(), "closed") {
		t.Logf("Serve ended with: %v", err)
	}
}

func TestConcurrentManagedActionExecuteIsOneShot(t *testing.T) {
	ctx := context.Background()

	t.Run("unit", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)

		var wg sync.WaitGroup
		results := make(chan model.ActionResult, 8)
		errs := make(chan *access.RemoteError, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
				if rerr != nil {
					errs <- rerr
					return
				}
				result, ok := res.(model.ActionResult)
				if !ok {
					t.Errorf("result type = %T, want model.ActionResult", res)
					return
				}
				results <- result
			}()
		}
		wg.Wait()
		close(results)
		close(errs)

		if calls, _ := restarter.snapshot(); calls != 1 {
			t.Fatalf("concurrent execute called RestartService %d times, want 1", calls)
		}
		successes := 0
		for result := range results {
			if err := result.Validate(); err != nil {
				t.Fatalf("result invalid: %v", err)
			}
			if result.Kind != model.ActionRestartUnit || result.State != model.Measured || !result.Accepted {
				t.Fatalf("result = %+v, want accepted measured restart_unit", result)
			}
			successes++
		}
		if successes != 1 {
			t.Fatalf("successful executes = %d, want 1", successes)
		}
		for rerr := range errs {
			if rerr.Code != access.CodeSessionClosed {
				t.Fatalf("concurrent execute rejection = %v, want session_closed", rerr)
			}
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("concurrent unit execute did not release pidfd")
		}
	})

	t.Run("container", func(t *testing.T) {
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

		var wg sync.WaitGroup
		results := make(chan model.ActionResult, 8)
		errs := make(chan *access.RemoteError, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
				if rerr != nil {
					errs <- rerr
					return
				}
				result, ok := res.(model.ActionResult)
				if !ok {
					t.Errorf("result type = %T, want model.ActionResult", res)
					return
				}
				results <- result
			}()
		}
		wg.Wait()
		close(results)
		close(errs)

		if calls, _ := restarter.snapshot(); calls != 1 {
			t.Fatalf("concurrent execute called RestartContainer %d times, want 1", calls)
		}
		successes := 0
		for result := range results {
			if err := result.Validate(); err != nil {
				t.Fatalf("result invalid: %v", err)
			}
			if result.Kind != model.ActionRestartContainer || result.State != model.Incomplete || !result.Accepted {
				t.Fatalf("result = %+v, want accepted incomplete because replacement PID absent", result)
			}
			successes++
		}
		if successes != 1 {
			t.Fatalf("successful executes = %d, want 1", successes)
		}
		for rerr := range errs {
			if rerr.Code != access.CodeSessionClosed {
				t.Fatalf("concurrent execute rejection = %v, want session_closed", rerr)
			}
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("concurrent container execute did not release pidfd")
		}
		if !client.isClosed() {
			t.Fatal("concurrent container execute did not close Docker client")
		}
	})
}

func TestConcurrentManagedActionExecuteCloseAndExpiryAreSafe(t *testing.T) {
	ctx := context.Background()

	t.Run("execute races close", func(t *testing.T) {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps)
		pidfd := h.lastPidFD(100)

		var wg sync.WaitGroup
		errs := make(chan *access.RemoteError, 8)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
				if rerr != nil {
					errs <- rerr
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = sess.Close()
		}()
		wg.Wait()
		close(errs)

		calls, _ := restarter.snapshot()
		if calls > 1 {
			t.Fatalf("execute/close race called RestartService %d times, want at most 1", calls)
		}
		for rerr := range errs {
			switch rerr.Code {
			case access.CodeSessionClosed, access.CodeOutOfScope, access.CodeCanceled:
			default:
				t.Fatalf("execute/close race rejection = %v, want clean typed rejection", rerr)
			}
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("execute/close race did not release pidfd")
		}
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
			t.Fatalf("execute after close race error = %v, want session_closed", rerr)
		}
		if callsAfter, _ := restarter.snapshot(); callsAfter != calls {
			t.Fatalf("later execute changed RestartService calls from %d to %d", calls, callsAfter)
		}
	})

	t.Run("execute races expiry", func(t *testing.T) {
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

		var wg sync.WaitGroup
		errs := make(chan *access.RemoteError, 8)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, rerr := sess.Handle(ctx, access.MethodActionExecute, nil)
				if rerr != nil {
					errs <- rerr
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.clock.advance(2*time.Minute + time.Second)
			if checker, ok := sess.(interface{ expiredNow() bool }); ok {
				_ = checker.expiredNow()
			}
		}()
		wg.Wait()
		close(errs)

		calls, _ := restarter.snapshot()
		if calls > 1 {
			t.Fatalf("execute/expiry race called RestartContainer %d times, want at most 1", calls)
		}
		for rerr := range errs {
			switch rerr.Code {
			case access.CodeSessionClosed, access.CodeSessionExpired, access.CodeOutOfScope, access.CodeCanceled:
			default:
				t.Fatalf("execute/expiry race rejection = %v, want clean typed rejection", rerr)
			}
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("execute/expiry race did not release pidfd")
		}
		if !client.isClosed() {
			t.Fatal("execute/expiry race did not close Docker client")
		}
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil ||
			(rerr.Code != access.CodeSessionClosed && rerr.Code != access.CodeSessionExpired) {
			t.Fatalf("execute after expiry race error = %v, want session_closed/session_expired", rerr)
		}
		if callsAfter, _ := restarter.snapshot(); callsAfter != calls {
			t.Fatalf("later execute changed RestartContainer calls from %d to %d", calls, callsAfter)
		}
	})
}

func TestConcurrentActionExecuteTickerExpiryAndCloseAreSafe(t *testing.T) {
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		h := newHarness(t)
		target := t7UnitTarget(h, model.UnitManagerSystem)
		entered := make(chan struct{})
		release := make(chan struct{})
		var enteredOnce sync.Once
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		restarter := &fakeUnitActionRestarter{
			obs: systemd.RestartObservation{State: model.Measured, Accepted: true, ObservedAt: h.clock.Now()},
		}
		restarter.onCall = func() {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
		deps := t4ActionDeps(h)
		deps.UnitActionRestarter = func() systemd.Restarter { return restarter }
		sess := t7OpenAction(t, t7UnitRequest(target, model.ActionElevationHelper), deps).(*session)
		pidfd := h.lastPidFD(100)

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
			unblock()
			t.Fatal("action execute did not enter restarter")
		}

		stop := make(chan struct{})
		var tickerWG sync.WaitGroup
		for g := 0; g < 4; g++ {
			tickerWG.Add(1)
			go func() {
				defer tickerWG.Done()
				for {
					select {
					case <-stop:
						return
					default:
						_ = sess.expiredNow()
						runtime.Gosched()
					}
				}
			}()
		}
		closeDone := make(chan struct{})
		go func() {
			defer close(closeDone)
			_ = sess.Close()
		}()

		pidfd.setExited(true)
		h.clock.advance(actionSessionTTL + time.Second)
		unblock()
		var got outcome
		select {
		case got = <-done:
		case <-time.After(2 * time.Second):
			close(stop)
			tickerWG.Wait()
			t.Fatal("action execute did not complete")
		}
		select {
		case <-closeDone:
		case <-time.After(2 * time.Second):
			close(stop)
			tickerWG.Wait()
			t.Fatal("concurrent Close did not return")
		}
		close(stop)
		tickerWG.Wait()

		if got.rerr != nil {
			if got.rerr.Code != access.CodeCanceled && got.rerr.Code != access.CodeSessionClosed {
				t.Fatalf("concurrent execute error = %v, want typed result or clean rejection", got.rerr)
			}
		} else {
			result, ok := got.res.(model.ActionResult)
			if !ok {
				t.Fatalf("result type = %T, want model.ActionResult", got.res)
			}
			if err := result.Validate(); err != nil {
				t.Fatalf("result invalid: %v", err)
			}
			if result.Kind != model.ActionRestartUnit || !result.Accepted {
				t.Fatalf("result = %+v, want accepted restart_unit", result)
			}
		}
		if calls, _ := restarter.snapshot(); calls != 1 {
			t.Fatalf("RestartService calls = %d, want 1", calls)
		}
		if pidfd == nil || !pidfd.isClosed() {
			t.Fatal("concurrent action lifecycle did not release pidfd")
		}
		if _, rerr := sess.Handle(ctx, access.MethodActionExecute, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
			t.Fatalf("execute after concurrent close/expiry error = %v, want session_closed", rerr)
		}
		if calls, _ := restarter.snapshot(); calls != 1 {
			t.Fatalf("later execute changed RestartService calls to %d, want 1", calls)
		}
	}
}
