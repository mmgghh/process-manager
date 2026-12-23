package helper

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/sockets"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type fakePidFD struct {
	mu        sync.Mutex
	fd        int
	exited    bool
	closed    bool
	closeCnt  int
	signals   []unix.Signal
	signalErr error
}

func (p *fakePidFD) FD() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fd
}

func (p *fakePidFD) Exited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exited
}

func (p *fakePidFD) SendSignal(sig unix.Signal) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return fmt.Errorf("fake pidfd: closed")
	}
	p.signals = append(p.signals, sig)
	return p.signalErr
}

func (p *fakePidFD) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.closeCnt++
	return nil
}

func (p *fakePidFD) setExited(v bool) {
	p.mu.Lock()
	p.exited = v
	p.mu.Unlock()
}

func (p *fakePidFD) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

type fakeDockerClient struct {
	mu           sync.Mutex
	container    model.Container
	containerErr string
	calls        int
	closed       bool
}

func (f *fakeDockerClient) Container(ctx context.Context, id string) model.Container {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	c := f.container
	if c.Ports != nil {
		c.Ports = append([]model.ContainerPortBinding(nil), c.Ports...)
	}
	return c
}

func (f *fakeDockerClient) Snapshot(ctx context.Context) model.ContainerSnapshot {
	return model.ContainerSnapshot{State: model.Measured, ObservedAt: time.Now(), Containers: []model.Container{f.Container(ctx, "")}}
}

func (f *fakeDockerClient) Close() {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
}

func (f *fakeDockerClient) set(fn func(*model.Container)) {
	f.mu.Lock()
	fn(&f.container)
	f.mu.Unlock()
}

func (f *fakeDockerClient) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

type harness struct {
	t     *testing.T
	root  string
	clock *fakeClock

	mu             sync.Mutex
	pidfds         []*fakePidFD
	pidfdByPID     map[int][]*fakePidFD
	closeFDs       []int
	withNetNSCalls []int

	openPidFDErr error
	hostNetNSFD  int
	hostInode    uint64
	openHostErr  error
	netNSFD      int
	netNSInode   uint64
	openNetNSErr error

	dumpSockets   func(context.Context) (model.SocketSnapshot, error)
	withNetNS     func(int, func() error) error
	owners        func(procfs.Root, model.SocketSnapshot, sockets.OwnerFilter) model.OwnerMap
	dockerFactory func(model.DockerEngine) DockerClient
	lstat         func(string) (os.FileInfo, error)
	resolveCgroup func(procfs.Root, int) (uint64, error)
	provider      capture.Provider
	newReader     func(procfs.Root) *procfs.Reader
	ttl           time.Duration
	idle          time.Duration
	burst         int
	rate          float64
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := filepath.Join(t.TempDir(), "proc")
	copyTree(t, filepath.Join("..", "procfs", "testdata", "proc"), root)
	h := &harness{
		t:           t,
		root:        root,
		clock:       newFakeClock(),
		pidfdByPID:  make(map[int][]*fakePidFD),
		hostNetNSFD: 42,
		hostInode:   4026531840,
		netNSFD:     55,
	}
	return h
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copy fixture tree: %v", err)
	}
}

func (h *harness) writeFile(rel string, data []byte) {
	h.t.Helper()
	path := filepath.Join(h.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		h.t.Fatalf("write fixture: %v", err)
	}
}

func procStatLine(pid int, start uint64) []byte {
	return []byte(fmt.Sprintf("%d (worker) S 1 %d %d 0 -1 4194304 100 0 0 0 25 5 0 0 20 0 4 0 %d 1000000 120 18446744073709551615\n", pid, pid, pid, start))
}

func (h *harness) writeStartTicks(pid int, start uint64) {
	h.writeFile(fmt.Sprintf("%d/stat", pid), procStatLine(pid, start))
}

func (h *harness) processID(pid int) model.ProcessID {
	h.t.Helper()
	id, err := procfs.Root(h.root).ReadProcessID(pid)
	if err != nil {
		h.t.Fatalf("ReadProcessID(%d): %v", pid, err)
	}
	return id
}

func (h *harness) deps() Deps {
	return Deps{
		ProcRoot: procfs.Root(h.root),
		NewReader: func(root procfs.Root) *procfs.Reader {
			if h.newReader != nil {
				return h.newReader(root)
			}
			return procfs.New(procfs.Options{Root: string(root)})
		},
		Now:               h.clock.Now,
		TTL:               h.ttl,
		IdleTimeout:       h.idle,
		RequestBurst:      h.burst,
		RequestsPerSecond: h.rate,
		OpenPidFD: func(pid int) (PidFD, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.openPidFDErr != nil {
				return nil, h.openPidFDErr
			}
			fd := &fakePidFD{fd: 1000 + pid}
			h.pidfds = append(h.pidfds, fd)
			h.pidfdByPID[pid] = append(h.pidfdByPID[pid], fd)
			return fd, nil
		},
		OpenHostNetNS: func() (int, uint64, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.openHostErr != nil {
				return -1, 0, h.openHostErr
			}
			return h.hostNetNSFD, h.hostInode, nil
		},
		OpenNetNS: func(pid int) (int, uint64, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.openNetNSErr != nil {
				return -1, 0, h.openNetNSErr
			}
			fd := h.netNSFD
			h.netNSFD++
			return fd, h.netNSInode, nil
		},
		CloseFD: func(fd int) error {
			h.mu.Lock()
			h.closeFDs = append(h.closeFDs, fd)
			h.mu.Unlock()
			return nil
		},
		WithNetNS: func(fd int, fn func() error) error {
			h.mu.Lock()
			h.withNetNSCalls = append(h.withNetNSCalls, fd)
			custom := h.withNetNS
			h.mu.Unlock()
			if custom != nil {
				return custom(fd, fn)
			}
			return fn()
		},
		DumpSockets: func(ctx context.Context) (model.SocketSnapshot, error) {
			h.mu.Lock()
			fn := h.dumpSockets
			h.mu.Unlock()
			if fn != nil {
				return fn(ctx)
			}
			return model.SocketSnapshot{State: model.Measured, ObservedAt: h.clock.Now()}, nil
		},
		Owners: func(root procfs.Root, snap model.SocketSnapshot, filter sockets.OwnerFilter) model.OwnerMap {
			h.mu.Lock()
			fn := h.owners
			h.mu.Unlock()
			if fn != nil {
				return fn(root, snap, filter)
			}
			return model.OwnerMap{}
		},
		DockerFactory: func(engine model.DockerEngine) DockerClient {
			h.mu.Lock()
			fn := h.dockerFactory
			h.mu.Unlock()
			if fn != nil {
				return fn(engine)
			}
			return nil
		},
		Lstat: func(path string) (os.FileInfo, error) {
			h.mu.Lock()
			fn := h.lstat
			h.mu.Unlock()
			if fn != nil {
				return fn(path)
			}
			return os.Lstat(path)
		},
		ResolveCgroupID: func(root procfs.Root, pid int) (uint64, error) {
			h.mu.Lock()
			fn := h.resolveCgroup
			h.mu.Unlock()
			if fn != nil {
				return fn(root, pid)
			}
			return 0, fmt.Errorf("no resolver")
		},
		CaptureProvider: h.provider,
		PrepareServing:  func() error { return nil },
	}
}

func (h *harness) lastPidFD(pid int) *fakePidFD {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.pidfdByPID[pid]
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

func (h *harness) closeFDSnapshot() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int(nil), h.closeFDs...)
}

func (h *harness) withNetNSSnapshot() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int(nil), h.withNetNSCalls...)
}

func (h *harness) processRequest() access.ScopeRequest {
	id := h.processID(100)
	return access.ScopeRequest{Kind: access.ScopeProcess, Process: &id}
}

func (h *harness) openProcess(t *testing.T) Session {
	t.Helper()
	sess, rerr := OpenScope(context.Background(), h.processRequest(), h.deps())
	if rerr != nil {
		t.Fatalf("OpenScope(process): %v", rerr)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func portScopeFor(inode uint64, port uint16, addr string, protocols ...model.Transport) model.PortScope {
	parsed := mustAddr(addr)
	if len(protocols) == 0 {
		protocols = []model.Transport{model.TransportTCP}
	}
	return model.PortScope{
		NetNSInode: inode,
		Protocols:  protocols,
		LocalPort:  port,
		BindAddr:   parsed,
	}
}

func mustAddr(raw string) netip.Addr {
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		panic(err)
	}
	return addr
}

func makeContainerScope(t *testing.T, h *harness) (model.ContainerScope, func()) {
	t.Helper()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "docker.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: sockPath, Net: "unix"})
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	listener.SetUnlinkOnClose(false)
	initID := h.processID(100)
	scope := model.ContainerScope{
		EngineSocket: sockPath,
		ContainerID:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		StartedAt:    time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC),
		InitProcess:  initID,
		CgroupID:     77,
		NetNSInode:   88,
	}
	return scope, func() { _ = listener.Close() }
}

func matchingContainer(scope model.ContainerScope) model.Container {
	return model.Container{
		ID:         scope.ContainerID,
		StartedAt:  scope.StartedAt,
		HostPID:    scope.InitProcess.PID,
		State:      "running",
		CgroupID:   scope.CgroupID,
		NetNSInode: scope.NetNSInode,
		DataState:  model.Measured,
	}
}

func appendFrameRaw(conn io.Writer, raw string) error {
	return access.WriteFrame(conn, []byte(raw), access.MaxRequestBytes)
}

func mustEnvelopeFrame(t *testing.T, env access.Envelope) []byte {
	t.Helper()
	frame, err := access.EncodeEnvelope(env)
	if err != nil {
		t.Fatalf("EncodeEnvelope: %v", err)
	}
	return frame
}

func marshalParams(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	return data
}
