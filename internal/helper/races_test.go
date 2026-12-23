package helper

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/model"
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
