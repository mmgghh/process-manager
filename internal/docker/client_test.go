package docker

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func measuredState() model.DataState    { return model.Measured }
func unavailableState() model.DataState { return model.Unavailable }
func deniedState() model.DataState      { return model.Denied }
func incompleteState() model.DataState  { return model.Incomplete }
func modeRootless() model.DockerMode    { return model.DockerModeRootless }
func modeSystem() model.DockerMode      { return model.DockerModeSystem }

func startFakeDocker(t *testing.T, socket string, handler http.Handler) *httptest.Server {
	t.Helper()
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen unix %s: %v", socket, err)
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.Listener = ln
	srv.Start()
	return srv
}

func writeFixture(t *testing.T, w http.ResponseWriter, name string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		http.Error(w, "fixture missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

var (
	nginxID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	webID   = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	hostID  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	stopID  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	badID   = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func engineForSocket(socket string) model.DockerEngine {
	return model.DockerEngine{SocketPath: socket, Mode: model.DockerModeUnknown}
}

func standardHandler(t *testing.T, listFixture string, counters *reqCounters) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			if counters != nil {
				counters.nonGET.Add(1)
			}
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		if counters != nil {
			counters.record(r.URL.RequestURI())
		}
		switch r.URL.Path {
		case "/version":
			writeFixture(t, w, "version.json")
		case "/v1.47/info":
			writeFixture(t, w, "info.json")
		case "/v1.47/containers/json":
			if r.URL.RawQuery != "all=true" {
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			writeFixture(t, w, listFixture)
		default:
			const prefix = "/v1.47/containers/"
			if strings.HasPrefix(r.URL.Path, prefix) && strings.HasSuffix(r.URL.Path, "/json") {
				id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/json")
				switch id {
				case nginxID:
					writeFixture(t, w, "inspect_nginx.json")
				case webID:
					writeFixture(t, w, "inspect_web.json")
				case hostID:
					writeFixture(t, w, "inspect_hostnet.json")
				case stopID:
					writeFixture(t, w, "inspect_stopped.json")
				case badID:
					writeFixture(t, w, "inspect_malformed.json")
				default:
					http.NotFound(w, r)
				}
				return
			}
			http.NotFound(w, r)
		}
	})
}

type reqCounters struct {
	mu       sync.Mutex
	paths    []string
	nonGET   atomic.Int32
	listHits atomic.Int32
	infoHits atomic.Int32
	inspHit  map[string]int
}

func (c *reqCounters) record(uri string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.paths = append(c.paths, uri)
	if uri == "/v1.47/containers/json?all=true" {
		c.listHits.Add(1)
	}
	if uri == "/v1.47/info" {
		c.infoHits.Add(1)
	}
	if strings.HasPrefix(uri, "/v1.47/containers/") && strings.HasSuffix(uri, "/json") {
		id := strings.TrimSuffix(strings.TrimPrefix(uri, "/v1.47/containers/"), "/json")
		if c.inspHit == nil {
			c.inspHit = map[string]int{}
		}
		c.inspHit[id]++
	}
}

func (c *reqCounters) snapshotPaths() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.paths...)
}

func TestSnapshotParsesInspectPortsAndRootlessSecurityOptions(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	counters := &reqCounters{}
	server := startFakeDocker(t, socket, standardHandler(t, "containers.json", counters))
	defer server.Close()

	client := NewClient(engineForSocket(socket))
	snap := client.Snapshot(context.Background())
	if snap.State != model.Measured {
		t.Fatalf("snapshot state = %v reason=%q", snap.State, snap.Reason)
	}
	if snap.Engine.Mode != model.DockerModeRootless {
		t.Fatalf("rootless mode not read from SecurityOptions: %+v", snap.Engine)
	}
	if len(snap.Containers) != 4 {
		t.Fatalf("containers = %d: %+v", len(snap.Containers), snap.Containers)
	}
	nginx := snap.Containers[0]
	if nginx.ID != nginxID || nginx.Name != "nginx-web" || nginx.HostPID != 4321 {
		t.Fatalf("nginx fields = %+v", nginx)
	}
	if nginx.NetworkMode != "bridge" || nginx.SandboxKey == "" || nginx.StartedAt.IsZero() {
		t.Fatalf("nginx inspect fields = %+v", nginx)
	}
	if nginx.Labels["com.example.note"] != "ok" {
		t.Fatalf("labels = %#v", nginx.Labels)
	}
	assertHasPort(t, nginx.Ports, "127.0.0.1", 8080, 80, model.TransportTCP)
	assertHasPort(t, nginx.Ports, "127.0.0.1", 5353, 53, model.TransportUDP)
	assertHasPort(t, nginx.Ports, "::1", 8443, 443, model.TransportTCP)
	assertHasPort(t, nginx.Ports, "127.0.0.1", 0, 9000, model.TransportTCP)

	if counters.nonGET.Load() != 0 {
		t.Fatalf("non-GET requests = %d", counters.nonGET.Load())
	}
	for _, p := range counters.snapshotPaths() {
		if p != "/version" && !strings.HasPrefix(p, "/v1.47/") {
			t.Fatalf("unversioned path %q", p)
		}
	}

	one := client.Container(context.Background(), nginxID)
	if one.DataState != model.Measured || one.Name != "nginx-web" {
		t.Fatalf("Container() = %+v", one)
	}
	invalid := client.Container(context.Background(), "not-hex")
	if invalid.DataState == model.Measured || invalid.Reason == "" {
		t.Fatalf("invalid id result = %+v", invalid)
	}
}

func assertHasPort(t *testing.T, ports []model.ContainerPortBinding, host string, hostPort uint16, containerPort uint16, tr model.Transport) {
	t.Helper()
	for _, p := range ports {
		if p.HostIP.String() == host && p.HostPort == hostPort && p.ContainerPort == containerPort && p.Transport == tr {
			return
		}
	}
	t.Fatalf("missing binding %s:%d->%d/%s in %+v", host, hostPort, containerPort, tr, ports)
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func testClient(engine model.DockerEngine, now func() time.Time) *Client {
	return newClientWithOptions(engine, ClientOptions{
		Now:              now,
		ListTTL:          3 * time.Second,
		InspectTTL:       5 * time.Second,
		CallTimeout:      2 * time.Second,
		MaxResponseBytes: 4 << 20,
		MaxContainers:    64,
	})
}

func TestSnapshotCacheTTLAndSingleFlight(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	counters := &reqCounters{}
	server := startFakeDocker(t, socket, standardHandler(t, "containers_small.json", counters))
	defer server.Close()
	clk := &fakeClock{now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	client := testClient(engineForSocket(socket), clk.Now)

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			snap := client.Snapshot(context.Background())
			if snap.State != model.Measured {
				t.Errorf("concurrent snapshot state = %v %q", snap.State, snap.Reason)
			}
		}()
	}
	wg.Wait()
	if got := counters.listHits.Load(); got != 1 {
		t.Fatalf("single-flight list hits = %d, want 1", got)
	}
	if got := counters.inspHit[nginxID]; got != 1 {
		t.Fatalf("single-flight inspect hits = %d, want 1", got)
	}
	_ = client.Snapshot(context.Background())
	if got := counters.listHits.Load(); got != 1 {
		t.Fatalf("cached list hits = %d, want 1", got)
	}
	clk.Advance(3500 * time.Millisecond)
	_ = client.Snapshot(context.Background())
	if got := counters.listHits.Load(); got != 2 {
		t.Fatalf("list after list TTL = %d, want 2", got)
	}
	if got := counters.inspHit[nginxID]; got != 1 {
		t.Fatalf("inspect before inspect TTL = %d, want 1", got)
	}
	clk.Advance(2 * time.Second) // total 5.5s
	_ = client.Snapshot(context.Background())
	if got := counters.inspHit[nginxID]; got != 2 {
		t.Fatalf("inspect after inspect TTL = %d, want 2", got)
	}
}

func TestInspectConcurrencyBoundedToFour(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	var mu sync.Mutex
	active, maxActive := 0, 0
	var inspectCount atomic.Int32
	server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "no", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/version":
			writeFixture(t, w, "version.json")
		case "/v1.47/info":
			writeFixture(t, w, "info.json")
		case "/v1.47/containers/json":
			var sb strings.Builder
			sb.WriteString("[")
			for i := 0; i < 12; i++ {
				if i > 0 {
					sb.WriteString(",")
				}
				id := fmt.Sprintf("%064x", i+1)
				fmt.Fprintf(&sb, `{"Id":%q,"Names":["/c%d"],"Image":"img","State":"running","Labels":{}}`, id, i)
			}
			sb.WriteString("]")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(sb.String()))
		default:
			const prefix = "/v1.47/containers/"
			if strings.HasPrefix(r.URL.Path, prefix) && strings.HasSuffix(r.URL.Path, "/json") {
				id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/json")
				inspectCount.Add(1)
				mu.Lock()
				active++
				if active > maxActive {
					maxActive = active
				}
				mu.Unlock()
				time.Sleep(15 * time.Millisecond)
				mu.Lock()
				active--
				mu.Unlock()
				fmt.Fprintf(w, `{"Id":%q,"Name":"/c","State":{"Status":"running","Running":true,"Pid":1,"StartedAt":"2026-12-23T12:00:00Z"},"Config":{"Image":"img","Labels":{}},"HostConfig":{"NetworkMode":"bridge"},"NetworkSettings":{"Ports":{}}}`, id)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := testClient(engineForSocket(socket), time.Now)
	snap := client.Snapshot(context.Background())
	if snap.State != model.Measured || len(snap.Containers) != 12 {
		t.Fatalf("snapshot = state %v len %d reason %q", snap.State, len(snap.Containers), snap.Reason)
	}
	if inspectCount.Load() != 12 {
		t.Fatalf("inspect count = %d", inspectCount.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if maxActive > 4 {
		t.Fatalf("max concurrent inspects = %d, want <=4", maxActive)
	}
}

func TestResponseCapTimeoutAndRedirectRefusal(t *testing.T) {
	t.Run("body cap", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				http.Error(w, "no", http.StatusMethodNotAllowed)
				return
			}
			if r.URL.Path == "/version" {
				writeFixture(t, w, "version.json")
				return
			}
			if r.URL.Path == "/v1.47/info" {
				writeFixture(t, w, "info.json")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("["))
			blob := strings.Repeat(" ", 4<<20)
			_, _ = w.Write([]byte(blob))
			_, _ = w.Write([]byte("]"))
		}))
		defer server.Close()
		client := NewClient(engineForSocket(socket))
		snap := client.Snapshot(context.Background())
		if snap.State == model.Measured || !strings.Contains(strings.ToLower(snap.Reason), "large") {
			t.Fatalf("body cap result = state %v reason %q", snap.State, snap.Reason)
		}
	})

	t.Run("call timeout", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		release := make(chan struct{})
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer server.Close()
		defer close(release)
		client := newClientWithOptions(engineForSocket(socket), ClientOptions{CallTimeout: 80 * time.Millisecond})
		start := time.Now()
		snap := client.Snapshot(context.Background())
		if snap.State == model.Measured || snap.Reason == "" {
			t.Fatalf("timeout result = %+v", snap)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("timeout took %v", elapsed)
		}
	})

	t.Run("redirect", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		var followed atomic.Int32
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				http.Error(w, "no", http.StatusMethodNotAllowed)
				return
			}
			if r.URL.Path == "/version" {
				writeFixture(t, w, "version.json")
				return
			}
			if r.URL.Path == "/evil" {
				followed.Add(1)
				_, _ = w.Write([]byte("[]"))
				return
			}
			http.Redirect(w, r, "/evil", http.StatusTemporaryRedirect)
		}))
		defer server.Close()
		client := NewClient(engineForSocket(socket))
		snap := client.Snapshot(context.Background())
		if snap.State == model.Measured || !strings.Contains(strings.ToLower(snap.Reason), "redirect") {
			t.Fatalf("redirect result = state %v reason %q", snap.State, snap.Reason)
		}
		if followed.Load() != 0 {
			t.Fatal("redirect followed")
		}
	})
}

func TestTypedDeniedUnavailableMalformedAndStaleStates(t *testing.T) {
	t.Run("denied", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "forbidden", http.StatusForbidden)
		}))
		defer server.Close()
		client := NewClient(engineForSocket(socket))
		snap := client.Snapshot(context.Background())
		if snap.State != model.Denied {
			t.Fatalf("denied state = %v reason=%q", snap.State, snap.Reason)
		}
	})

	t.Run("missing socket", func(t *testing.T) {
		client := NewClient(engineForSocket(filepath.Join(t.TempDir(), "none.sock")))
		snap := client.Snapshot(context.Background())
		if snap.State != model.Unavailable || snap.Reason == "" {
			t.Fatalf("missing socket state = %v reason=%q", snap.State, snap.Reason)
		}
	})

	t.Run("malformed inspect partial", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		server := startFakeDocker(t, socket, standardHandler(t, "containers_bad.json", nil))
		defer server.Close()
		client := NewClient(engineForSocket(socket))
		snap := client.Snapshot(context.Background())
		if snap.State != model.Incomplete {
			t.Fatalf("partial malformed state = %v reason=%q", snap.State, snap.Reason)
		}
		var bad *model.Container
		for i := range snap.Containers {
			if snap.Containers[i].ID == badID {
				bad = &snap.Containers[i]
			}
		}
		if bad == nil || bad.DataState == model.Measured || bad.Reason == "" {
			t.Fatalf("malformed container not marked: %+v", snap.Containers)
		}
	})

	t.Run("stale on refresh failure", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		var fail atomic.Bool
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if fail.Load() {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			standardHandler(t, "containers_small.json", nil).ServeHTTP(w, r)
		}))
		defer server.Close()
		clk := &fakeClock{now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
		client := testClient(engineForSocket(socket), clk.Now)
		if snap := client.Snapshot(context.Background()); snap.State != model.Measured || len(snap.Containers) != 1 {
			t.Fatalf("initial snapshot = %+v", snap)
		}
		fail.Store(true)
		clk.Advance(4 * time.Second)
		stale := client.Snapshot(context.Background())
		if stale.State != model.Stale || stale.Reason == "" || len(stale.Containers) != 1 {
			t.Fatalf("stale snapshot = state %v len %d reason %q", stale.State, len(stale.Containers), stale.Reason)
		}
		if stale.Age <= 0 {
			t.Fatalf("stale age = %v", stale.Age)
		}
	})
}

func TestClientIgnoresDockerConfigAndProxyEnvironment(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".docker"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".docker", "config.json"), []byte(`{"credsStore":"evil","proxies":{"default":{"httpProxy":"tcp://evil:2375"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:2375")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	socket := filepath.Join(t.TempDir(), "docker.sock")
	server := startFakeDocker(t, socket, standardHandler(t, "containers_small.json", nil))
	defer server.Close()
	client := NewClient(engineForSocket(socket))
	if snap := client.Snapshot(context.Background()); snap.State != model.Measured {
		t.Fatalf("snapshot failed despite unix socket: state %v reason %q", snap.State, snap.Reason)
	}
}
