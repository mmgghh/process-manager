package docker

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

var dockerActionFixedNow = time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

const dockerActionNewStartedText = "2026-12-23T04:05:06.789Z"

func dockerActionTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatalf("parse time %q: %v", value, err)
	}
	return parsed
}

func dockerActionTarget(t *testing.T, socket string) model.ContainerTarget {
	t.Helper()
	initProcess := model.ProcessID{BootID: "boot-docker-action", PID: 4321, StartTicks: 777}
	return model.ContainerTarget{
		EngineSocket: socket,
		ContainerID:  nginxID,
		StartedAt:    dockerActionTime(t, "2026-12-23T01:02:03.456789Z"),
		InitProcess:  &initProcess,
		CgroupID:     98765,
		NetNSInode:   4026532628,
	}
}

func dockerActionOptions() actionRestarterOptions {
	return actionRestarterOptions{
		Now:              func() time.Time { return dockerActionFixedNow },
		PollInterval:     time.Millisecond,
		ObserveTimeout:   200 * time.Millisecond,
		CallTimeout:      time.Second,
		MaxResponseBytes: 1 << 20,
	}
}

func dockerActionInspectJSON(id, status string, running bool, pid int, startedAt string, cgroupID, netnsInode uint64) string {
	return `{"Id":` + strconv.Quote(id) +
		`,"Name":"/action-test","Image":"sha256:action"` +
		`,"State":{"Status":` + strconv.Quote(status) +
		`,"Running":` + strconv.FormatBool(running) +
		`,"Pid":` + strconv.Itoa(pid) +
		`,"StartedAt":` + strconv.Quote(startedAt) + `}` +
		`,"Config":{"Image":"action:test","Labels":{}}` +
		`,"HostConfig":{"NetworkMode":"bridge"}` +
		`,"NetworkSettings":{"SandboxKey":"/var/run/docker/netns/action","Ports":{}}` +
		`,"RestartCount":0,"CgroupID":` + strconv.FormatUint(cgroupID, 10) +
		`,"NetNSInode":` + strconv.FormatUint(netnsInode, 10) + `}`
}

func dockerActionFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

type dockerActionRecord struct {
	Method string
	URI    string
	Body   []byte
}

type dockerActionLog struct {
	mu      sync.Mutex
	records []dockerActionRecord
}

func (l *dockerActionLog) record(r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, dockerActionRecord{
		Method: r.Method,
		URI:    r.URL.RequestURI(),
		Body:   append([]byte(nil), body...),
	})
}

func (l *dockerActionLog) snapshot() []dockerActionRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]dockerActionRecord(nil), l.records...)
}

func (l *dockerActionLog) countMethod(method string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	count := 0
	for _, record := range l.records {
		if record.Method == method {
			count++
		}
	}
	return count
}

func dockerActionStatusCounts(l *dockerActionLog) (int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	post, restarts := 0, 0
	for _, record := range l.records {
		if record.Method == http.MethodPost {
			post++
			if strings.HasSuffix(record.URI, "/restart?t=10") {
				restarts++
			}
		}
	}
	return post, restarts
}

func TestDockerRestartUsesExactPOSTEndpoint(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	oldInspect := dockerActionFixture(t, "inspect_nginx.json")
	newInspect := []byte(dockerActionInspectJSON(nginxID, "running", true, 5432, dockerActionNewStartedText, 98765, 4026532628))

	var mu sync.Mutex
	restarted := false
	log := &dockerActionLog{}
	server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.record(r)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/version":
			writeFixture(t, w, "version.json")
		case r.Method == http.MethodGet && r.URL.Path == "/v1.47/containers/"+nginxID+"/json":
			mu.Lock()
			body := oldInspect
			if restarted {
				body = newInspect
			}
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		case r.Method == http.MethodPost && r.URL.Path == "/v1.47/containers/"+nginxID+"/restart" && r.URL.RawQuery == "t=10":
			mu.Lock()
			restarted = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// A proxy listener must never see connections from the action client.
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	var proxyHits atomic.Int32
	proxyDone := make(chan struct{})
	go func() {
		defer close(proxyDone)
		for {
			conn, err := proxyLn.Accept()
			if err != nil {
				return
			}
			proxyHits.Add(1)
			_ = conn.Close()
		}
	}()
	defer func() {
		_ = proxyLn.Close()
		<-proxyDone
	}()
	proxyURL := "http://" + proxyLn.Addr().String()
	t.Setenv("HTTP_PROXY", proxyURL)
	t.Setenv("http_proxy", proxyURL)
	t.Setenv("HTTPS_PROXY", proxyURL)
	t.Setenv("ALL_PROXY", proxyURL)

	target := dockerActionTarget(t, socket)
	restarter := newActionRestarterWithOptions(engineForSocket(socket), dockerActionOptions())
	obs := restarter.RestartContainer(context.Background(), target)

	if obs.State != model.Measured || !obs.Accepted {
		t.Fatalf("observation = %+v, want Measured accepted", obs)
	}
	wantStarted := dockerActionTime(t, dockerActionNewStartedText)
	if obs.HostPID != 5432 || !obs.StartedAt.Equal(wantStarted) {
		t.Fatalf("replacement fields = pid %d started %v, want 5432 %v", obs.HostPID, obs.StartedAt, wantStarted)
	}
	if obs.ObservedAt.IsZero() {
		t.Fatal("ObservedAt is zero")
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("proxy consulted: %d connections", proxyHits.Load())
	}

	records := log.snapshot()
	posts := 0
	for _, record := range records {
		if record.Method == http.MethodPost {
			posts++
			wantURI := "/v1.47/containers/" + nginxID + "/restart?t=10"
			if record.URI != wantURI {
				t.Fatalf("POST URI = %q, want %q", record.URI, wantURI)
			}
			if len(record.Body) != 0 {
				t.Fatalf("POST body = %q, want empty", record.Body)
			}
		}
	}
	if posts != 1 {
		t.Fatalf("POST count = %d, want 1; records=%+v", posts, records)
	}
	if log.countMethod(http.MethodGet) < 2 {
		t.Fatalf("expected version and inspect GETs: %+v", records)
	}
}

func TestDockerRestartRejectsRedirectsAndOversizeBody(t *testing.T) {
	t.Run("redirect on inspect", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		log := &dockerActionLog{}
		var evilHits atomic.Int32
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.record(r)
			switch r.URL.Path {
			case "/version":
				writeFixture(t, w, "version.json")
			case "/v1.47/containers/" + nginxID + "/json":
				http.Redirect(w, r, "/evil", http.StatusFound)
			case "/evil":
				evilHits.Add(1)
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		restarter := newActionRestarterWithOptions(engineForSocket(socket), dockerActionOptions())
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
		if obs.Accepted || obs.State == model.Measured || obs.Reason == "" {
			t.Fatalf("redirect observation = %+v, want rejected", obs)
		}
		if obs.Reason != "engine redirect refused" {
			t.Fatalf("redirect reason = %q", obs.Reason)
		}
		if evilHits.Load() != 0 {
			t.Fatal("redirect target was followed")
		}
		if post, restarts := dockerActionStatusCounts(log); post != 0 || restarts != 0 {
			t.Fatalf("POSTs after redirect: post=%d restarts=%d", post, restarts)
		}
	})

	t.Run("redirect on post", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		oldInspect := dockerActionFixture(t, "inspect_nginx.json")
		log := &dockerActionLog{}
		var evilHits atomic.Int32
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.record(r)
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/version":
				writeFixture(t, w, "version.json")
			case r.Method == http.MethodGet && r.URL.Path == "/v1.47/containers/"+nginxID+"/json":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(oldInspect)
			case r.Method == http.MethodPost && r.URL.Path == "/v1.47/containers/"+nginxID+"/restart":
				http.Redirect(w, r, "/evil", http.StatusFound)
			case r.URL.Path == "/evil":
				evilHits.Add(1)
				w.WriteHeader(http.StatusOK)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		restarter := newActionRestarterWithOptions(engineForSocket(socket), dockerActionOptions())
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
		if obs.Accepted || obs.State == model.Measured || obs.Reason != "engine redirect refused" {
			t.Fatalf("POST redirect observation = %+v, want rejected redirect", obs)
		}
		if evilHits.Load() != 0 {
			t.Fatal("POST redirect target was followed")
		}
	})

	t.Run("oversize preflight response", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		log := &dockerActionLog{}
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.record(r)
			switch r.URL.Path {
			case "/version":
				writeFixture(t, w, "version.json")
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(strings.Repeat("x", 2048)))
			}
		}))
		defer server.Close()

		opts := dockerActionOptions()
		opts.MaxResponseBytes = 512
		restarter := newActionRestarterWithOptions(engineForSocket(socket), opts)
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
		if obs.Accepted || obs.State != model.Incomplete || obs.Reason != "response too large" {
			t.Fatalf("oversize preflight observation = %+v, want Incomplete response too large", obs)
		}
		if post, restarts := dockerActionStatusCounts(log); post != 0 || restarts != 0 {
			t.Fatalf("POSTs after oversize preflight: post=%d restarts=%d", post, restarts)
		}
	})

	t.Run("oversize post response", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		oldInspect := dockerActionFixture(t, "inspect_nginx.json")
		log := &dockerActionLog{}
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.record(r)
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/version":
				writeFixture(t, w, "version.json")
			case r.Method == http.MethodGet && r.URL.Path == "/v1.47/containers/"+nginxID+"/json":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(oldInspect)
			case r.Method == http.MethodPost && r.URL.Path == "/v1.47/containers/"+nginxID+"/restart":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(strings.Repeat("y", 2048)))
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		opts := dockerActionOptions()
		opts.MaxResponseBytes = 1024
		restarter := newActionRestarterWithOptions(engineForSocket(socket), opts)
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
		if obs.State != model.Incomplete || obs.Reason != "response too large" {
			t.Fatalf("oversize post observation = %+v, want Incomplete response too large", obs)
		}
		if !obs.Accepted {
			t.Fatal("2xx POST with oversized body was not recorded as accepted")
		}
		if post, restarts := dockerActionStatusCounts(log); post != 1 || restarts != 1 {
			t.Fatalf("POST count = %d/%d, want 1/1", post, restarts)
		}
	})
}

func TestDockerRestartValidatesTargetIdentityBeforeMutation(t *testing.T) {
	oldInspect := dockerActionFixture(t, "inspect_nginx.json")
	oldStartedText := "2026-12-23T01:02:03.456789Z"
	nonRunningInspect := []byte(dockerActionInspectJSON(nginxID, "exited", false, 4321, oldStartedText, 98765, 4026532628))

	cases := []struct {
		name      string
		inspect   []byte
		mutate    func(*model.ContainerTarget)
		wantState model.DataState
		noHTTP    bool
	}{
		{
			name:    "mismatched container id",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.ContainerID = webID
			},
			wantState: model.Incomplete,
		},
		{
			name:    "mismatched started at",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.StartedAt = target.StartedAt.Add(time.Second)
			},
			wantState: model.Denied,
		},
		{
			name:    "mismatched init process",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				initProcess := *target.InitProcess
				initProcess.PID = 4322
				target.InitProcess = &initProcess
			},
			wantState: model.Denied,
		},
		{
			name:    "mismatched cgroup",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.CgroupID = 12345
			},
			wantState: model.Denied,
		},
		{
			name:    "mismatched netns",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.NetNSInode = 42
			},
			wantState: model.Denied,
		},
		{
			name:      "non-running state",
			inspect:   nonRunningInspect,
			mutate:    func(*model.ContainerTarget) {},
			wantState: model.Denied,
		},
		{
			name:    "missing init process",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.InitProcess = nil
			},
			wantState: model.Denied,
			noHTTP:    true,
		},
		{
			name:    "missing cgroup",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.CgroupID = 0
			},
			wantState: model.Denied,
			noHTTP:    true,
		},
		{
			name:    "missing netns",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.NetNSInode = 0
			},
			wantState: model.Denied,
			noHTTP:    true,
		},
		{
			name:    "short container id",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.ContainerID = nginxID[:12]
			},
			wantState: model.Denied,
			noHTTP:    true,
		},
		{
			name:    "engine socket mismatch",
			inspect: oldInspect,
			mutate: func(target *model.ContainerTarget) {
				target.EngineSocket = filepath.Join(t.TempDir(), "other.sock")
			},
			wantState: model.Denied,
			noHTTP:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "docker.sock")
			log := &dockerActionLog{}
			server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				log.record(r)
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/version":
					writeFixture(t, w, "version.json")
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1.47/containers/") && strings.HasSuffix(r.URL.Path, "/json"):
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(tc.inspect)
				case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1.47/containers/") && strings.HasSuffix(r.URL.Path, "/restart"):
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			target := dockerActionTarget(t, socket)
			tc.mutate(&target)
			opts := dockerActionOptions()
			opts.ObserveTimeout = 30 * time.Millisecond
			restarter := newActionRestarterWithOptions(engineForSocket(socket), opts)
			obs := restarter.RestartContainer(context.Background(), target)

			if obs.Accepted {
				t.Fatalf("observation = %+v, want not accepted", obs)
			}
			if obs.State == model.Measured || !obs.State.Valid() || obs.Reason == "" {
				t.Fatalf("observation = %+v, want typed failure with reason", obs)
			}
			if tc.wantState != 0 && obs.State != tc.wantState {
				t.Fatalf("State = %v (%s), want %v", obs.State, obs.Reason, tc.wantState)
			}
			post, restarts := dockerActionStatusCounts(log)
			if post != 0 || restarts != 0 {
				t.Fatalf("POST occurred before validation: post=%d restarts=%d", post, restarts)
			}
			if tc.noHTTP && len(log.snapshot()) != 0 {
				t.Fatalf("HTTP requests before structural target rejection: %+v", log.snapshot())
			}
		})
	}
}

func TestDockerRestartRejectsSymlinkAndNonSocketEngine(t *testing.T) {
	t.Run("symlink engine socket", func(t *testing.T) {
		dir := t.TempDir()
		realSocket := filepath.Join(dir, "real.sock")
		linkSocket := filepath.Join(dir, "link.sock")
		log := &dockerActionLog{}
		server := startFakeDocker(t, realSocket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.record(r)
			http.NotFound(w, r)
		}))
		defer server.Close()
		if err := os.Symlink(realSocket, linkSocket); err != nil {
			t.Fatalf("symlink engine socket: %v", err)
		}

		restarter := newActionRestarterWithOptions(engineForSocket(linkSocket), dockerActionOptions())
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, linkSocket))
		if obs.Accepted || obs.State == model.Measured || obs.Reason == "" {
			t.Fatalf("symlink observation = %+v, want rejected", obs)
		}
		if obs.State != model.Denied || !strings.Contains(obs.Reason, "symlink") {
			t.Fatalf("symlink state/reason = %v/%q", obs.State, obs.Reason)
		}
		if strings.Contains(obs.Reason, dir) {
			t.Fatalf("reason leaked path: %q", obs.Reason)
		}
		if len(log.snapshot()) != 0 {
			t.Fatalf("HTTP request sent for symlink engine socket: %+v", log.snapshot())
		}
	})

	t.Run("non-socket engine path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "docker.sock")
		if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
			t.Fatalf("write regular file: %v", err)
		}
		restarter := newActionRestarterWithOptions(engineForSocket(path), dockerActionOptions())
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, path))
		if obs.Accepted || obs.State == model.Measured || obs.Reason == "" {
			t.Fatalf("non-socket observation = %+v, want rejected", obs)
		}
		if !strings.Contains(obs.Reason, "unix socket") {
			t.Fatalf("non-socket reason = %q", obs.Reason)
		}
	})

	t.Run("missing engine socket", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "missing.sock")
		restarter := newActionRestarterWithOptions(engineForSocket(path), dockerActionOptions())
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, path))
		if obs.Accepted || obs.State == model.Measured || obs.Reason == "" {
			t.Fatalf("missing socket observation = %+v, want rejected", obs)
		}
	})
}

func TestDockerRestartPollsForNewStartedAtAndHostPID(t *testing.T) {
	oldInspect := dockerActionFixture(t, "inspect_nginx.json")
	newInspect := []byte(dockerActionInspectJSON(nginxID, "running", true, 5432, dockerActionNewStartedText, 98765, 4026532628))

	t.Run("poll until replacement", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		var mu sync.Mutex
		posted := false
		postInspects := 0
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/version":
				writeFixture(t, w, "version.json")
			case r.Method == http.MethodGet && r.URL.Path == "/v1.47/containers/"+nginxID+"/json":
				mu.Lock()
				body := oldInspect
				if posted {
					postInspects++
					if postInspects >= 2 {
						body = newInspect
					}
				}
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			case r.Method == http.MethodPost && r.URL.Path == "/v1.47/containers/"+nginxID+"/restart":
				mu.Lock()
				posted = true
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		restarter := newActionRestarterWithOptions(engineForSocket(socket), dockerActionOptions())
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
		wantStarted := dockerActionTime(t, dockerActionNewStartedText)
		if obs.State != model.Measured || !obs.Accepted || obs.Reason != "" {
			t.Fatalf("observation = %+v, want Measured accepted", obs)
		}
		if obs.HostPID != 5432 || !obs.StartedAt.Equal(wantStarted) {
			t.Fatalf("replacement = pid %d started %v, want 5432 %v", obs.HostPID, obs.StartedAt, wantStarted)
		}
		if !obs.ObservedAt.Equal(dockerActionFixedNow) {
			t.Fatalf("ObservedAt = %v, want %v", obs.ObservedAt, dockerActionFixedNow)
		}
		mu.Lock()
		polls := postInspects
		mu.Unlock()
		if polls < 2 {
			t.Fatalf("post-restart inspect polls = %d, want at least 2", polls)
		}
	})

	oldStartedText := "2026-12-23T01:02:03.456789Z"
	timeoutVariants := []struct {
		name    string
		inspect string
	}{
		{name: "unchanged", inspect: string(oldInspect)},
		{name: "started at unchanged", inspect: dockerActionInspectJSON(nginxID, "running", true, 5432, oldStartedText, 98765, 4026532628)},
		{name: "host pid unchanged", inspect: dockerActionInspectJSON(nginxID, "running", true, 4321, dockerActionNewStartedText, 98765, 4026532628)},
	}
	for _, tc := range timeoutVariants {
		t.Run("timeout "+tc.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "docker.sock")
			var mu sync.Mutex
			posted := false
			postInspects := 0
			posts := 0
			server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/version":
					writeFixture(t, w, "version.json")
				case r.Method == http.MethodGet && r.URL.Path == "/v1.47/containers/"+nginxID+"/json":
					mu.Lock()
					body := string(oldInspect)
					if posted {
						postInspects++
						body = tc.inspect
					}
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(body))
				case r.Method == http.MethodPost && r.URL.Path == "/v1.47/containers/"+nginxID+"/restart":
					mu.Lock()
					posted = true
					posts++
					mu.Unlock()
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			opts := dockerActionOptions()
			opts.PollInterval = 2 * time.Millisecond
			opts.ObserveTimeout = 30 * time.Millisecond
			restarter := newActionRestarterWithOptions(engineForSocket(socket), opts)
			obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
			if obs.State != model.Incomplete || !obs.Accepted || obs.Reason != "replacement not yet observed" {
				t.Fatalf("timeout observation = %+v, want Incomplete accepted replacement not yet observed", obs)
			}
			if obs.HostPID != 0 || !obs.StartedAt.IsZero() {
				t.Fatalf("timeout leaked replacement fields: %+v", obs)
			}
			if obs.ObservedAt.IsZero() {
				t.Fatal("timeout ObservedAt is zero")
			}
			mu.Lock()
			polls, postCount := postInspects, posts
			mu.Unlock()
			if postCount != 1 {
				t.Fatalf("POST count = %d, want 1", postCount)
			}
			if polls < 2 {
				t.Fatalf("post-restart inspect polls = %d, want at least 2", polls)
			}
		})
	}
}

func TestDockerRestartMaps401403And5xxToTypedStates(t *testing.T) {
	oldInspect := dockerActionFixture(t, "inspect_nginx.json")
	const sentinel = "secret-response-body-must-not-leak"

	cases := []struct {
		status     int
		wantState  model.DataState
		wantReason string
	}{
		{status: http.StatusUnauthorized, wantState: model.Denied, wantReason: "engine permission denied"},
		{status: http.StatusForbidden, wantState: model.Denied, wantReason: "engine permission denied"},
		{status: http.StatusInternalServerError, wantState: model.Unavailable, wantReason: "engine returned HTTP 500"},
		{status: http.StatusServiceUnavailable, wantState: model.Unavailable, wantReason: "engine returned HTTP 503"},
	}
	for _, tc := range cases {
		t.Run("post "+strconv.Itoa(tc.status), func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "docker.sock")
			posts := 0
			server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/version":
					writeFixture(t, w, "version.json")
				case r.Method == http.MethodGet && r.URL.Path == "/v1.47/containers/"+nginxID+"/json":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(oldInspect)
				case r.Method == http.MethodPost && r.URL.Path == "/v1.47/containers/"+nginxID+"/restart":
					posts++
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(sentinel))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			restarter := newActionRestarterWithOptions(engineForSocket(socket), dockerActionOptions())
			obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
			if obs.Accepted || obs.State != tc.wantState || obs.Reason != tc.wantReason {
				t.Fatalf("observation = %+v, want %v %q rejected", obs, tc.wantState, tc.wantReason)
			}
			if strings.Contains(obs.Reason, sentinel) {
				t.Fatalf("reason leaked response body: %q", obs.Reason)
			}
			if posts != 1 {
				t.Fatalf("POST count = %d, want 1", posts)
			}
		})
	}

	t.Run("preflight forbidden", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		posts := 0
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/version":
				writeFixture(t, w, "version.json")
			default:
				if r.Method == http.MethodPost {
					posts++
				}
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(sentinel))
			}
		}))
		defer server.Close()

		restarter := newActionRestarterWithOptions(engineForSocket(socket), dockerActionOptions())
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
		if obs.Accepted || obs.State != model.Denied || obs.Reason != "engine permission denied" {
			t.Fatalf("forbidden observation = %+v, want Denied permission denied", obs)
		}
		if strings.Contains(obs.Reason, sentinel) {
			t.Fatalf("reason leaked response body: %q", obs.Reason)
		}
		if posts != 0 {
			t.Fatalf("POST count = %d, want 0", posts)
		}
	})
}

func TestDockerActionClientDoesNotCacheAcrossTargets(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	const (
		nginxOldStarted = "2026-12-23T01:02:03.456789Z"
		nginxNewStarted = "2026-12-23T04:05:06.789Z"
		webOldStarted   = "2026-12-23T02:03:04Z"
		webNewStarted   = "2026-12-23T03:03:04Z"
	)
	type containerState struct {
		posted     bool
		oldStarted string
		newStarted string
		oldPID     int
		newPID     int
		cgroupID   uint64
		netnsInode uint64
	}
	states := map[string]*containerState{
		nginxID: {oldStarted: nginxOldStarted, newStarted: nginxNewStarted, oldPID: 4321, newPID: 5432, cgroupID: 98765, netnsInode: 4026532628},
		webID:   {oldStarted: webOldStarted, newStarted: webNewStarted, oldPID: 7000, newPID: 8000, cgroupID: 555, netnsInode: 777},
	}
	var mu sync.Mutex
	log := &dockerActionLog{}
	server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.record(r)
		if r.Method == http.MethodGet && r.URL.Path == "/version" {
			writeFixture(t, w, "version.json")
			return
		}
		const prefix = "/v1.47/containers/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, prefix)
		if r.Method == http.MethodGet && strings.HasSuffix(rest, "/json") {
			id := strings.TrimSuffix(rest, "/json")
			mu.Lock()
			state := states[id]
			var body string
			if state != nil {
				started, pid := state.oldStarted, state.oldPID
				if state.posted {
					started, pid = state.newStarted, state.newPID
				}
				body = dockerActionInspectJSON(id, "running", true, pid, started, state.cgroupID, state.netnsInode)
			}
			mu.Unlock()
			if state == nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(rest, "/restart") && r.URL.RawQuery == "t=10" {
			id := strings.TrimSuffix(rest, "/restart")
			mu.Lock()
			state := states[id]
			if state != nil {
				state.posted = true
			}
			mu.Unlock()
			if state == nil {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	targetA := dockerActionTarget(t, socket)
	initB := model.ProcessID{BootID: "boot-docker-action-b", PID: 7000, StartTicks: 888}
	targetB := model.ContainerTarget{
		EngineSocket: socket,
		ContainerID:  webID,
		StartedAt:    dockerActionTime(t, webOldStarted),
		InitProcess:  &initB,
		CgroupID:     555,
		NetNSInode:   777,
	}

	restarter := NewActionRestarter(engineForSocket(socket))
	obsA := restarter.RestartContainer(context.Background(), targetA)
	wantAStarted := dockerActionTime(t, nginxNewStarted)
	if obsA.State != model.Measured || !obsA.Accepted || obsA.HostPID != 5432 || !obsA.StartedAt.Equal(wantAStarted) {
		t.Fatalf("target A observation = %+v", obsA)
	}
	obsB := restarter.RestartContainer(context.Background(), targetB)
	wantBStarted := dockerActionTime(t, webNewStarted)
	if obsB.State != model.Measured || !obsB.Accepted || obsB.HostPID != 8000 || !obsB.StartedAt.Equal(wantBStarted) {
		t.Fatalf("target B observation = %+v", obsB)
	}

	records := log.snapshot()
	wantPostA := "/v1.47/containers/" + nginxID + "/restart?t=10"
	wantPostB := "/v1.47/containers/" + webID + "/restart?t=10"
	postA, postB := 0, 0
	for _, record := range records {
		if record.Method == http.MethodPost {
			switch record.URI {
			case wantPostA:
				postA++
			case wantPostB:
				postB++
			default:
				t.Fatalf("unexpected POST URI %q", record.URI)
			}
		}
		if strings.Contains(record.URI, "nginx-web") || strings.Contains(record.URI, "/web") {
			t.Fatalf("request URI used name instead of full id: %q", record.URI)
		}
		const prefix = "/v1.47/containers/"
		if strings.HasPrefix(record.URI, prefix) {
			rest := strings.TrimPrefix(record.URI, prefix)
			id := rest
			if idx := strings.IndexByte(rest, '/'); idx >= 0 {
				id = rest[:idx]
			}
			if id != nginxID && id != webID {
				t.Fatalf("container request used non-full id %q in %q", id, record.URI)
			}
		}
	}
	if postA != 1 || postB != 1 {
		t.Fatalf("POST counts = A %d B %d, want 1/1; records=%+v", postA, postB, records)
	}

	before := len(log.snapshot())
	for _, badID := range []string{nginxID[:12], "nginx-web", strings.Repeat("g", 64)} {
		badTarget := targetA
		badTarget.ContainerID = badID
		obs := restarter.RestartContainer(context.Background(), badTarget)
		if obs.Accepted || obs.State == model.Measured || obs.Reason == "" {
			t.Fatalf("invalid ID %q observation = %+v, want rejected", badID, obs)
		}
	}
	if after := len(log.snapshot()); after != before {
		t.Fatalf("invalid target IDs reached engine: %d new requests", after-before)
	}
}

func dockerActionInspectJSONWithoutProcFields(id, status string, running bool, pid int, startedAt string) string {
	return `{"Id":` + strconv.Quote(id) +
		`,"Name":"/action-test","Image":"sha256:action"` +
		`,"State":{"Status":` + strconv.Quote(status) +
		`,"Running":` + strconv.FormatBool(running) +
		`,"Pid":` + strconv.Itoa(pid) +
		`,"StartedAt":` + strconv.Quote(startedAt) + `}` +
		`,"Config":{"Image":"action:test","Labels":{}}` +
		`,"HostConfig":{"NetworkMode":"bridge"}` +
		`,"NetworkSettings":{"SandboxKey":"/var/run/docker/netns/action","Ports":{}}` +
		`,"RestartCount":0}`
}

func writeDockerActionProcFixture(t *testing.T, procRoot, cgroupRoot string, pid int) (uint64, uint64) {
	t.Helper()
	pidDir := filepath.Join(procRoot, strconv.Itoa(pid))
	if err := os.MkdirAll(filepath.Join(pidDir, "ns"), 0o755); err != nil {
		t.Fatalf("mkdir proc fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "status"), []byte("Name:\taction\nNSpid:\t"+strconv.Itoa(pid)+"\t17\n"), 0o644); err != nil {
		t.Fatalf("write proc status fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "cgroup"), []byte("0::/user.slice/docker-action.scope\n"), 0o644); err != nil {
		t.Fatalf("write proc cgroup fixture: %v", err)
	}
	cgDir := filepath.Join(cgroupRoot, "user.slice", "docker-action.scope")
	if err := os.MkdirAll(cgDir, 0o755); err != nil {
		t.Fatalf("mkdir cgroup fixture: %v", err)
	}
	nsFile := filepath.Join(pidDir, "ns", "net")
	if err := os.WriteFile(nsFile, []byte("netns"), 0o644); err != nil {
		t.Fatalf("write proc netns fixture: %v", err)
	}
	cgInfo, err := os.Stat(cgDir)
	if err != nil {
		t.Fatalf("stat cgroup fixture: %v", err)
	}
	nsInfo, err := os.Stat(nsFile)
	if err != nil {
		t.Fatalf("stat netns fixture: %v", err)
	}
	wantCG := uint64(cgInfo.Sys().(*syscall.Stat_t).Ino)
	wantNS := uint64(nsInfo.Sys().(*syscall.Stat_t).Ino)
	if wantCG == 0 || wantNS == 0 {
		t.Fatal("proc fixture inodes unavailable")
	}
	return wantCG, wantNS
}

func TestDockerRestartEnrichesInspectFromProcfs(t *testing.T) {
	procRoot := t.TempDir()
	cgroupRoot := t.TempDir()
	wantCG, wantNS := writeDockerActionProcFixture(t, procRoot, cgroupRoot, 4321)
	oldInspect := []byte(dockerActionInspectJSONWithoutProcFields(nginxID, "running", true, 4321, "2026-12-23T01:02:03.456789Z"))
	newInspect := []byte(dockerActionInspectJSONWithoutProcFields(nginxID, "running", true, 5432, dockerActionNewStartedText))

	run := func(t *testing.T, target model.ContainerTarget) (RestartObservation, int) {
		t.Helper()
		socket := filepath.Join(t.TempDir(), "docker.sock")
		var mu sync.Mutex
		posted := false
		posts := 0
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/version":
				writeFixture(t, w, "version.json")
			case r.Method == http.MethodGet && r.URL.Path == "/v1.47/containers/"+nginxID+"/json":
				mu.Lock()
				body := oldInspect
				if posted {
					body = newInspect
				}
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			case r.Method == http.MethodPost && r.URL.Path == "/v1.47/containers/"+nginxID+"/restart":
				mu.Lock()
				posted = true
				posts++
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		opts := dockerActionOptions()
		opts.ProcRoot = procRoot
		opts.CgroupRoot = cgroupRoot
		restarter := newActionRestarterWithOptions(engineForSocket(socket), opts)
		target.EngineSocket = socket
		obs := restarter.RestartContainer(context.Background(), target)
		mu.Lock()
		postCount := posts
		mu.Unlock()
		return obs, postCount
	}

	t.Run("missing inspect fields resolved from procfs before POST", func(t *testing.T) {
		target := dockerActionTarget(t, "/unused")
		target.CgroupID = wantCG
		target.NetNSInode = wantNS
		obs, posts := run(t, target)
		if obs.State != model.Measured || !obs.Accepted || obs.HostPID != 5432 {
			t.Fatalf("observation = %+v, want measured accepted replacement", obs)
		}
		if posts != 1 {
			t.Fatalf("POST count = %d, want 1", posts)
		}
	})

	t.Run("provided cgroup mismatch rejected before POST", func(t *testing.T) {
		target := dockerActionTarget(t, "/unused")
		target.CgroupID = wantCG + 1
		target.NetNSInode = wantNS
		obs, posts := run(t, target)
		if obs.State != model.Denied || obs.Accepted || obs.Reason != "container cgroup mismatch" {
			t.Fatalf("observation = %+v, want denied cgroup mismatch", obs)
		}
		if posts != 0 {
			t.Fatalf("POST count = %d, want 0", posts)
		}
	})

	t.Run("missing procfs identity fails concretely", func(t *testing.T) {
		target := dockerActionTarget(t, "/unused")
		target.CgroupID = wantCG
		target.NetNSInode = wantNS
		emptyProc := t.TempDir()
		socket := filepath.Join(t.TempDir(), "docker.sock")
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/version":
				writeFixture(t, w, "version.json")
			case "/v1.47/containers/" + nginxID + "/json":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(oldInspect)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		opts := dockerActionOptions()
		opts.ProcRoot = emptyProc
		opts.CgroupRoot = cgroupRoot
		target.EngineSocket = socket
		obs := newActionRestarterWithOptions(engineForSocket(socket), opts).RestartContainer(context.Background(), target)
		if obs.State != model.Incomplete || obs.Accepted || obs.Reason != "container cgroup unavailable" {
			t.Fatalf("observation = %+v, want incomplete cgroup unavailable", obs)
		}
	})
}

func TestDockerRestartPOSTOutlivesGETCallTimeout(t *testing.T) {
	oldInspect := dockerActionFixture(t, "inspect_nginx.json")
	newInspect := []byte(dockerActionInspectJSON(nginxID, "running", true, 5432, dockerActionNewStartedText, 98765, 4026532628))

	t.Run("delayed POST response within restart grace is accepted", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		var mu sync.Mutex
		posted := false
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/version":
				writeFixture(t, w, "version.json")
			case r.Method == http.MethodGet && r.URL.Path == "/v1.47/containers/"+nginxID+"/json":
				mu.Lock()
				body := oldInspect
				if posted {
					body = newInspect
				}
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			case r.Method == http.MethodPost && r.URL.Path == "/v1.47/containers/"+nginxID+"/restart":
				time.Sleep(250 * time.Millisecond)
				mu.Lock()
				posted = true
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		opts := dockerActionOptions()
		opts.CallTimeout = 80 * time.Millisecond
		opts.ObserveTimeout = time.Second
		restarter := newActionRestarterWithOptions(engineForSocket(socket), opts)
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
		if obs.State != model.Measured || !obs.Accepted || obs.HostPID != 5432 || !obs.StartedAt.Equal(dockerActionTime(t, dockerActionNewStartedText)) {
			t.Fatalf("observation = %+v, want measured accepted despite delayed POST", obs)
		}
	})

	t.Run("delayed GET still bounded by call timeout", func(t *testing.T) {
		socket := filepath.Join(t.TempDir(), "docker.sock")
		release := make(chan struct{})
		server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/version" {
				<-release
				return
			}
			http.NotFound(w, r)
		}))
		defer server.Close()
		defer close(release)
		opts := dockerActionOptions()
		opts.CallTimeout = 80 * time.Millisecond
		restarter := newActionRestarterWithOptions(engineForSocket(socket), opts)
		start := time.Now()
		obs := restarter.RestartContainer(context.Background(), dockerActionTarget(t, socket))
		if time.Since(start) > 2*time.Second {
			t.Fatalf("delayed GET took %v, want bounded by call timeout", time.Since(start))
		}
		if obs.Accepted || obs.State != model.Unavailable || obs.Reason != "engine request timed out" {
			t.Fatalf("observation = %+v, want typed GET timeout rejection", obs)
		}
	})
}
