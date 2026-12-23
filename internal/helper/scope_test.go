package helper

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/sockets"
)

func TestOpenProcessScopePinsIdentity(t *testing.T) {
	h := newHarness(t)
	id := h.processID(100)
	if id.BootID != "boot-fixture-1" || id.PID != 100 || id.StartTicks != 5000 {
		t.Fatalf("fixture process id = %+v", id)
	}
	req := access.ScopeRequest{Kind: access.ScopeProcess, Process: &id}
	sess, rerr := OpenScope(context.Background(), req, h.deps())
	if rerr != nil {
		t.Fatalf("OpenScope: %v", rerr)
	}
	defer sess.Close()

	grant := sess.Grant()
	if grant.Session == "" || grant.Kind != access.ScopeProcess {
		t.Fatalf("grant = %+v", grant)
	}
	if !grant.ExpiresAt.Equal(h.clock.Now().Add(DefaultTTL)) {
		t.Fatalf("ExpiresAt = %v, want now+30m", grant.ExpiresAt)
	}
	for _, op := range []access.Operation{access.OperationDetail, access.OperationThreads, access.OperationSockets, access.OperationProxy, access.OperationCaptureStart, access.OperationCaptureStop, access.OperationPing, access.OperationClose} {
		if !grant.Allows(string(op)) {
			t.Errorf("process grant does not allow %q", op)
		}
	}
	if grant.Allows(access.MethodContainer) {
		t.Error("process grant allows container method")
	}
	pidfd := h.lastPidFD(100)
	if pidfd == nil || pidfd.isClosed() {
		t.Fatalf("pidfd for 100 = %v, want open", pidfd)
	}
	target := sess.PinnedTarget()
	if target.Process == nil || *target.Process != id {
		t.Fatalf("PinnedTarget = %+v", target)
	}

	res, rerr := sess.Handle(context.Background(), access.MethodDetail, nil)
	if rerr != nil {
		t.Fatalf("detail: %v", rerr)
	}
	detail, ok := res.(model.ProcessDetail)
	if !ok {
		t.Fatalf("detail result type = %T", res)
	}
	if detail.Process.ID != id {
		t.Fatalf("detail process ID = %+v, want %+v", detail.Process.ID, id)
	}
	if detail.State == model.Exited {
		t.Fatalf("detail state = Exited for pinned process: %+v", detail)
	}

	// Missing boot ID/start ticks never reach lookup/open.
	missingBoot := id
	missingBoot.BootID = ""
	missingTicks := id
	missingTicks.StartTicks = 0
	for name, bad := range map[string]model.ProcessID{"boot": missingBoot, "ticks": missingTicks} {
		badReq := access.ScopeRequest{Kind: access.ScopeProcess, Process: &bad}
		if _, err := OpenScope(context.Background(), badReq, h.deps()); err == nil {
			t.Errorf("%s: OpenScope accepted incomplete process ID", name)
		}
	}

	// A process identity that does not match trusted procfs is rejected.
	wrong := id
	wrong.StartTicks = 9999
	if _, err := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeProcess, Process: &wrong}, h.deps()); err == nil || err.Code != access.CodeOutOfScope {
		t.Fatalf("wrong start ticks open error = %v", err)
	}
	if fd := h.lastPidFD(100); fd == nil || !fd.isClosed() {
		t.Fatalf("rejected open did not close pidfd: %v", fd)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !pidfd.isClosed() {
		t.Fatal("Close did not release pidfd")
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if pidfd.closeCnt != 1 {
		t.Fatalf("pidfd close count = %d, want 1", pidfd.closeCnt)
	}
}

func TestProcessStartTicksChangeRejected(t *testing.T) {
	h := newHarness(t)
	sess := h.openProcess(t)
	pidfd := h.lastPidFD(100)
	h.writeStartTicks(100, 6000)
	if _, rerr := sess.Handle(context.Background(), access.MethodDetail, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
		t.Fatalf("Detail after start ticks change error = %v, want out_of_scope", rerr)
	}
	if !pidfd.isClosed() {
		t.Fatal("identity change did not release pidfd")
	}
	if _, rerr := sess.Handle(context.Background(), access.MethodPing, nil); rerr == nil || rerr.Code != access.CodeSessionClosed {
		t.Fatalf("Handle after terminal identity change = %v, want session_closed", rerr)
	}

	t.Run("pidfd exit ends session", func(t *testing.T) {
		h := newHarness(t)
		sess := h.openProcess(t)
		pidfd := h.lastPidFD(100)
		pidfd.setExited(true)
		if _, rerr := sess.Handle(context.Background(), access.MethodThreads, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("Threads after pidfd exit error = %v, want out_of_scope", rerr)
		}
		if !pidfd.isClosed() {
			t.Fatal("pidfd exit did not release descriptors")
		}
	})

	t.Run("start ticks change mid-read rejected before publish", func(t *testing.T) {
		h := newHarness(t)
		h.newReader = func(root procfs.Root) *procfs.Reader {
			return procfs.New(procfs.Options{
				Root: string(root),
				Hooks: procfs.Hooks{
					AfterStatRead: func(pid int) {
						_ = os.WriteFile(filepath.Join(h.root, "100", "stat"), procStatLine(100, 7000), 0o644)
					},
				},
			})
		}
		sess := h.openProcess(t)
		pidfd := h.lastPidFD(100)
		if _, rerr := sess.Handle(context.Background(), access.MethodDetail, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("mid-read identity change error = %v, want out_of_scope", rerr)
		}
		if !pidfd.isClosed() {
			t.Fatal("mid-read identity change did not release pidfd")
		}
	})
}

func TestProcessProxyReturnsOnlyRedactedKeys(t *testing.T) {
	h := newHarness(t)
	h.writeFile("100/environ", []byte(
		"HTTP_PROXY=http://alice:supersecret@proxy.example:8080\x00"+
			"HTTPS_PROXY=https://bob:anothersecret@proxy.example:8443\x00"+
			"NO_PROXY=internal.example\x00"+
			"TARGET_SECRET=topsecret-target-data\x00"))
	sess := h.openProcess(t)
	res, rerr := sess.Handle(context.Background(), access.MethodProxy, nil)
	if rerr != nil {
		t.Fatalf("proxy: %v", rerr)
	}
	env, ok := res.(model.ProxyEnvReading)
	if !ok {
		t.Fatalf("proxy result type = %T", res)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"supersecret", "anothersecret", "alice", "bob", "topsecret-target-data", "TARGET_SECRET"} {
		if strings.Contains(text, secret) {
			t.Fatalf("proxy result leaked %q: %s", secret, text)
		}
	}
	if len(env.Settings) != 3 {
		t.Fatalf("proxy settings = %+v, want HTTP_PROXY/HTTPS_PROXY/NO_PROXY", env.Settings)
	}
	for _, setting := range env.Settings {
		if setting.Key != "HTTP_PROXY" && setting.Key != "HTTPS_PROXY" && setting.Key != "NO_PROXY" {
			t.Fatalf("unexpected proxy key %q", setting.Key)
		}
	}
}

func TestPortScopeOnlyAllowsPinnedNamespacePortProtocol(t *testing.T) {
	h := newHarness(t)
	scope := portScopeFor(h.hostInode, 8080, "127.0.0.1", model.TransportTCP, model.TransportUDP)
	keepTCP := model.Socket{ID: model.SocketID{NetNSInode: h.hostInode, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("127.0.0.1:8080"), Inode: 1}, State: model.SocketListen}
	keepUDP := model.Socket{ID: model.SocketID{NetNSInode: h.hostInode, Family: model.AddressFamilyIPv4, Transport: model.TransportUDP, Local: netip.MustParseAddrPort("127.0.0.1:8080"), Inode: 2}, State: model.SocketUnconnected}
	otherPort := model.Socket{ID: model.SocketID{NetNSInode: h.hostInode, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("127.0.0.1:8081"), Inode: 3}, State: model.SocketListen}
	otherBind := model.Socket{ID: model.SocketID{NetNSInode: h.hostInode, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("0.0.0.0:8080"), Inode: 4}, State: model.SocketListen}
	otherNS := model.Socket{ID: model.SocketID{NetNSInode: 999, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("127.0.0.1:8080"), Inode: 5}, State: model.SocketListen}
	otherProto := model.Socket{ID: model.SocketID{NetNSInode: h.hostInode, Family: model.AddressFamilyIPv4, Transport: model.TransportUDP, Local: netip.MustParseAddrPort("127.0.0.1:8080"), Inode: 2}, State: model.SocketUnconnected}
	_ = otherProto
	h.dumpSockets = func(ctx context.Context) (model.SocketSnapshot, error) {
		return model.SocketSnapshot{
			State:      model.Measured,
			ObservedAt: h.clock.Now(),
			NetNSInode: h.hostInode,
			Sockets:    []model.Socket{keepTCP, keepUDP, otherPort, otherBind, otherNS},
		}, nil
	}
	owner := model.ProcessID{BootID: "boot-fixture-1", PID: 100, StartTicks: 5000}
	h.owners = func(root procfs.Root, snap model.SocketSnapshot, filter sockets.OwnerFilter) model.OwnerMap {
		return model.OwnerMap{keepTCP.ID: {owner}}
	}

	req := access.ScopeRequest{Kind: access.ScopePort, Port: &scope}
	sess, rerr := OpenScope(context.Background(), req, h.deps())
	if rerr != nil {
		t.Fatalf("OpenScope(port): %v", rerr)
	}
	if got := sess.Grant().Operations; len(got) != 5 {
		t.Fatalf("port grant operations = %v", got)
	}
	if !sess.Grant().Allows(access.MethodSockets) || sess.Grant().Allows(access.MethodDetail) || sess.Grant().Allows(access.MethodThreads) || sess.Grant().Allows(access.MethodProxy) || sess.Grant().Allows(access.MethodContainer) {
		t.Fatalf("port grant allowlist = %v", sess.Grant().Operations)
	}

	res, rerr := sess.Handle(context.Background(), access.MethodSockets, nil)
	if rerr != nil {
		t.Fatalf("port sockets: %v", rerr)
	}
	result, ok := res.(access.SocketResult)
	if !ok {
		t.Fatalf("result type = %T", res)
	}
	if len(result.Snapshot.Sockets) != 2 {
		t.Fatalf("filtered sockets = %d (%+v), want 2", len(result.Snapshot.Sockets), result.Snapshot.Sockets)
	}
	if result.Snapshot.Sockets[0].ID != keepTCP.ID || result.Snapshot.Sockets[1].ID != keepUDP.ID {
		t.Fatalf("filtered sockets = %+v", result.Snapshot.Sockets)
	}
	if result.Snapshot.NetNSInode != h.hostInode {
		t.Fatalf("netns inode = %d", result.Snapshot.NetNSInode)
	}
	if calls := h.withNetNSSnapshot(); len(calls) != 1 || calls[0] != h.hostNetNSFD {
		t.Fatalf("WithNetNS calls = %v, want [%d]", calls, h.hostNetNSFD)
	}
	if result.Owners[keepTCP.ID][0] != owner {
		t.Fatalf("owners = %+v", result.Owners)
	}

	for _, method := range []string{access.MethodDetail, access.MethodThreads, access.MethodProxy, access.MethodContainer} {
		if _, rerr := sess.Handle(context.Background(), method, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Errorf("%s on port scope error = %v, want out_of_scope", method, rerr)
		}
	}
	if _, rerr := sess.Handle(context.Background(), "shell", nil); rerr == nil || rerr.Code != access.CodeUnknownMethod {
		t.Errorf("unknown method error = %v, want unknown_method", rerr)
	}
	if _, rerr := sess.Handle(context.Background(), access.MethodSockets, []byte(`{"netns":1}`)); rerr == nil || rerr.Code != access.CodeInvalidParams {
		t.Errorf("forged netns params error = %v, want invalid_params", rerr)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closed := h.closeFDSnapshot()
	if len(closed) != 1 || closed[0] != h.hostNetNSFD {
		t.Fatalf("closed netns fds = %v, want [%d]", closed, h.hostNetNSFD)
	}

	// Container-internal namespace cannot be opened through port scope.
	wrong := scope
	wrong.NetNSInode = 999
	if _, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopePort, Port: &wrong}, h.deps()); rerr == nil || rerr.Code != access.CodeOutOfScope {
		t.Fatalf("non-host netns open error = %v, want out_of_scope", rerr)
	}
	if closed := h.closeFDSnapshot(); len(closed) != 2 || closed[1] != h.hostNetNSFD {
		t.Fatalf("rejected port open did not close host netns fd: %v", closed)
	}
}

func TestPortCaptureUsesPinnedTarget(t *testing.T) {
	h := newHarness(t)
	scope := portScopeFor(h.hostInode, 8080, "127.0.0.1", model.TransportTCP)
	provider := capture.NewFakeProvider(capture.Capabilities{Available: true, Provider: "fake", ByteScope: capture.ByteScopeSocketAppBytes})
	h.provider = provider
	sess, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopePort, Port: &scope}, h.deps())
	if rerr != nil {
		t.Fatalf("OpenScope: %v", rerr)
	}
	defer sess.Close()
	if _, rerr := sess.Handle(context.Background(), access.MethodCaptureStart, []byte(`{"protocols":["tcp"],"duration":1000000000,"pid":123}`)); rerr == nil || rerr.Code != access.CodeInvalidParams {
		t.Fatalf("capture.start with forged pid error = %v, want invalid_params", rerr)
	}
	res, rerr := sess.Handle(context.Background(), access.MethodCaptureStart, []byte(`{"protocols":["tcp"],"duration":1000000000}`))
	if rerr != nil {
		t.Fatalf("capture.start: %v", rerr)
	}
	stream, ok := res.(*CaptureStream)
	if !ok {
		t.Fatalf("capture result type = %T", res)
	}
	last, ok := provider.LastRequest()
	if !ok || last.Target.Port == nil {
		t.Fatalf("provider request = %+v, %v", last, ok)
	}
	if last.Target.Port.LocalPort != scope.LocalPort || last.Target.Port.NetNSInode != scope.NetNSInode ||
		len(last.Protocols) != 1 || last.Protocols[0] != model.TransportTCP {
		t.Fatalf("provider target = %+v, want pinned port scope", last.Target.Port)
	}
	for range stream.Events {
	}
	stream.releaseCapture()
	// stop is idempotent
	if _, rerr := sess.Handle(context.Background(), access.MethodCaptureStop, nil); rerr != nil {
		t.Fatalf("capture.stop: %v", rerr)
	}
}

func TestContainerRestartRejected(t *testing.T) {
	h := newHarness(t)
	scope, cleanup := makeContainerScope(t, h)
	defer cleanup()
	h.netNSInode = scope.NetNSInode
	dockerClient := &fakeDockerClient{container: matchingContainer(scope)}
	h.dockerFactory = func(engine model.DockerEngine) DockerClient { return dockerClient }

	sess, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps())
	if rerr != nil {
		t.Fatalf("OpenScope(container): %v", rerr)
	}
	if sess.Grant().Kind != access.ScopeContainer || sess.Grant().Allows(access.MethodDetail) || sess.Grant().Allows(access.MethodThreads) || sess.Grant().Allows(access.MethodProxy) {
		t.Fatalf("container grant = %+v", sess.Grant())
	}
	if !sess.Grant().Allows(access.MethodContainer) || !sess.Grant().Allows(access.MethodSockets) || !sess.Grant().Allows(access.MethodCaptureStart) {
		t.Fatalf("container grant missing allowed ops: %+v", sess.Grant())
	}
	res, rerr := sess.Handle(context.Background(), access.MethodContainer, nil)
	if rerr != nil {
		t.Fatalf("container: %v", rerr)
	}
	snap, ok := res.(model.ContainerSnapshot)
	if !ok || len(snap.Containers) != 1 || snap.Containers[0].ID != scope.ContainerID {
		t.Fatalf("container snapshot = %+v", res)
	}
	pidfd := h.lastPidFD(scope.InitProcess.PID)
	if pidfd == nil || pidfd.isClosed() {
		t.Fatalf("init pidfd = %v", pidfd)
	}

	// Container restart changes StartedAt while ID stays the same.
	dockerClient.set(func(c *model.Container) { c.StartedAt = c.StartedAt.Add(time.Second) })
	if _, rerr := sess.Handle(context.Background(), access.MethodContainer, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
		t.Fatalf("container after restart error = %v, want out_of_scope", rerr)
	}
	if !pidfd.isClosed() || !dockerClient.isClosed() {
		t.Fatalf("restart rejection did not release resources: pidfd=%v docker=%v", pidfd.isClosed(), dockerClient.isClosed())
	}
	closedFDs := h.closeFDSnapshot()
	if len(closedFDs) == 0 {
		t.Fatal("restart rejection did not close container netns fd")
	}
}

func TestContainerCgroupAndNetNSPinned(t *testing.T) {
	t.Run("cgroup mismatch at open rejected", func(t *testing.T) {
		h := newHarness(t)
		scope, cleanup := makeContainerScope(t, h)
		defer cleanup()
		h.netNSInode = scope.NetNSInode
		container := matchingContainer(scope)
		container.CgroupID = scope.CgroupID + 1
		dockerClient := &fakeDockerClient{container: container}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return dockerClient }
		if _, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps()); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("cgroup mismatch open error = %v, want out_of_scope", rerr)
		}
		if !dockerClient.isClosed() {
			t.Fatal("failed container open did not close Docker client")
		}
	})

	t.Run("netns mismatch at open rejected and fd released", func(t *testing.T) {
		h := newHarness(t)
		scope, cleanup := makeContainerScope(t, h)
		defer cleanup()
		h.netNSInode = scope.NetNSInode + 7
		dockerClient := &fakeDockerClient{container: matchingContainer(scope)}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return dockerClient }
		if _, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps()); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("netns mismatch open error = %v, want out_of_scope", rerr)
		}
		if closed := h.closeFDSnapshot(); len(closed) != 1 {
			t.Fatalf("netns fd closes = %v, want 1", closed)
		}
		if pidfd := h.lastPidFD(scope.InitProcess.PID); pidfd == nil || !pidfd.isClosed() {
			t.Fatalf("init pidfd not closed on failed open: %v", pidfd)
		}
		if !dockerClient.isClosed() {
			t.Fatal("failed open did not close Docker client")
		}
	})

	t.Run("resolved cgroup mismatch rejected", func(t *testing.T) {
		h := newHarness(t)
		scope, cleanup := makeContainerScope(t, h)
		defer cleanup()
		h.netNSInode = scope.NetNSInode
		container := matchingContainer(scope)
		container.CgroupID = 0 // Force resolver path.
		h.resolveCgroup = func(root procfs.Root, pid int) (uint64, error) { return 999, nil }
		dockerClient := &fakeDockerClient{container: container}
		h.dockerFactory = func(model.DockerEngine) DockerClient { return dockerClient }
		if _, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps()); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("resolved cgroup mismatch error = %v, want out_of_scope", rerr)
		}
	})

	t.Run("post-open cgroup and netns changes rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*model.Container)
		}{
			{"cgroup", func(c *model.Container) { c.CgroupID = 888 }},
			{"netns", func(c *model.Container) { c.NetNSInode = 999 }},
			{"init pid", func(c *model.Container) { c.HostPID = 999 }},
			{"id", func(c *model.Container) { c.ID = strings.Repeat("a", 64) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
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
				dockerClient.set(tc.mutate)
				if _, rerr := sess.Handle(context.Background(), access.MethodContainer, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
					t.Fatalf("Handle after %s change = %v, want out_of_scope", tc.name, rerr)
				}
				if closed := h.closeFDSnapshot(); len(closed) == 0 {
					t.Fatal("identity change did not close netns fd")
				}
			})
		}
	})

	t.Run("init process start ticks change rejected", func(t *testing.T) {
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
		h.writeStartTicks(100, 6000)
		if _, rerr := sess.Handle(context.Background(), access.MethodSockets, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Fatalf("Handle after init start tick change = %v, want out_of_scope", rerr)
		}
	})
}

func TestContainerScopedSocketsAndMethods(t *testing.T) {
	h := newHarness(t)
	scope, cleanup := makeContainerScope(t, h)
	defer cleanup()
	h.netNSInode = scope.NetNSInode
	dockerClient := &fakeDockerClient{container: matchingContainer(scope)}
	h.dockerFactory = func(model.DockerEngine) DockerClient { return dockerClient }
	keep := model.Socket{ID: model.SocketID{NetNSInode: scope.NetNSInode, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("172.17.0.2:80"), Inode: 1}, State: model.SocketListen}
	other := model.Socket{ID: model.SocketID{NetNSInode: 1234, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("172.17.0.2:81"), Inode: 2}, State: model.SocketListen}
	h.dumpSockets = func(ctx context.Context) (model.SocketSnapshot, error) {
		return model.SocketSnapshot{State: model.Measured, ObservedAt: h.clock.Now(), NetNSInode: scope.NetNSInode, Sockets: []model.Socket{keep, other}}, nil
	}
	sess, rerr := OpenScope(context.Background(), access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope}, h.deps())
	if rerr != nil {
		t.Fatalf("OpenScope: %v", rerr)
	}
	defer sess.Close()
	res, rerr := sess.Handle(context.Background(), access.MethodSockets, nil)
	if rerr != nil {
		t.Fatalf("container sockets: %v", rerr)
	}
	sr := res.(access.SocketResult)
	if len(sr.Snapshot.Sockets) != 1 || sr.Snapshot.Sockets[0].ID != keep.ID {
		t.Fatalf("container sockets = %+v", sr.Snapshot.Sockets)
	}
	for _, method := range []string{access.MethodDetail, access.MethodThreads, access.MethodProxy} {
		if _, rerr := sess.Handle(context.Background(), method, nil); rerr == nil || rerr.Code != access.CodeOutOfScope {
			t.Errorf("%s on container scope error = %v, want out_of_scope", method, rerr)
		}
	}
	forged := []byte(`{"pid":1,"path":"/etc/shadow","container_id":"` + strings.Repeat("a", 64) + `"}`)
	if _, rerr := sess.Handle(context.Background(), access.MethodContainer, forged); rerr == nil || rerr.Code != access.CodeInvalidParams {
		t.Errorf("forged container params error = %v, want invalid_params", rerr)
	}
}

// Ensure capture package import is used in this file for compile-time checks.
var _ = capture.ReasonCompleted

func TestProcessScopedSocketsFilterToPinnedOwner(t *testing.T) {
	h := newHarness(t)
	target := h.processID(100)
	other := model.ProcessID{BootID: target.BootID, PID: 200, StartTicks: 6000}
	keep := model.Socket{ID: model.SocketID{NetNSInode: 7, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("127.0.0.1:9000"), Inode: 10}, State: model.SocketListen}
	shared := model.Socket{ID: model.SocketID{NetNSInode: 7, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("127.0.0.1:9001"), Inode: 11}, State: model.SocketListen}
	exclude := model.Socket{ID: model.SocketID{NetNSInode: 7, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP, Local: netip.MustParseAddrPort("127.0.0.1:9002"), Inode: 12}, State: model.SocketListen}
	h.dumpSockets = func(ctx context.Context) (model.SocketSnapshot, error) {
		return model.SocketSnapshot{State: model.Measured, ObservedAt: h.clock.Now(), NetNSInode: 7, Sockets: []model.Socket{keep, shared, exclude}}, nil
	}
	h.owners = func(root procfs.Root, snap model.SocketSnapshot, filter sockets.OwnerFilter) model.OwnerMap {
		if filter.PID != target.PID {
			t.Errorf("OwnerFilter.PID = %d, want %d", filter.PID, target.PID)
		}
		return model.OwnerMap{
			keep.ID:    {target},
			shared.ID:  {other, target},
			exclude.ID: {other},
		}
	}
	sess := h.openProcess(t)
	res, rerr := sess.Handle(context.Background(), access.MethodSockets, nil)
	if rerr != nil {
		t.Fatalf("process sockets: %v", rerr)
	}
	result := res.(access.SocketResult)
	if len(result.Snapshot.Sockets) != 2 || result.Snapshot.Sockets[0].ID != keep.ID || result.Snapshot.Sockets[1].ID != shared.ID {
		t.Fatalf("filtered process sockets = %+v", result.Snapshot.Sockets)
	}
	if len(result.Owners[keep.ID]) != 1 || result.Owners[keep.ID][0] != target ||
		len(result.Owners[shared.ID]) != 1 || result.Owners[shared.ID][0] != target {
		t.Fatalf("filtered owners = %+v", result.Owners)
	}
	if _, exists := result.Owners[exclude.ID]; exists {
		t.Fatal("unowned-for-target socket leaked owners")
	}
}
