package docker

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverCandidatesOrderDedupAndModes(t *testing.T) {
	cands := discoverCandidates(1000, "")
	if len(cands) != 2 {
		t.Fatalf("default candidates = %#v", cands)
	}
	if cands[0].SocketPath != "/run/user/1000/docker.sock" || cands[0].Mode != modeRootless() {
		t.Fatalf("rootless candidate = %#v", cands[0])
	}
	if cands[1].SocketPath != "/var/run/docker.sock" || cands[1].Mode != modeSystem() {
		t.Fatalf("system candidate = %#v", cands[1])
	}

	explicit := discoverCandidates(1000, "unix:///tmp/explicit.sock")
	if len(explicit) != 3 {
		t.Fatalf("explicit candidates = %#v", explicit)
	}
	if explicit[0].SocketPath != "/tmp/explicit.sock" {
		t.Fatalf("explicit not first: %#v", explicit)
	}
	if explicit[0].Mode == modeRootless() {
		t.Fatalf("custom explicit socket unexpectedly rootless: %#v", explicit[0])
	}

	dedupSystem := discoverCandidates(1000, "unix:///var/run/docker.sock")
	if len(dedupSystem) != 2 {
		t.Fatalf("dedup system = %#v", dedupSystem)
	}
	if dedupSystem[0].SocketPath != "/var/run/docker.sock" || dedupSystem[0].Mode != modeSystem() {
		t.Fatalf("dedup first = %#v", dedupSystem[0])
	}
	seen := map[string]int{}
	for _, c := range dedupSystem {
		seen[c.SocketPath]++
	}
	if seen["/var/run/docker.sock"] != 1 {
		t.Fatalf("system socket duplicated: %#v", dedupSystem)
	}

	dedupRootless := discoverCandidates(1000, "unix:///run/user/1000/docker.sock")
	if len(dedupRootless) != 2 || dedupRootless[0].Mode != modeRootless() {
		t.Fatalf("dedup rootless = %#v", dedupRootless)
	}

	for _, host := range []string{"tcp://127.0.0.1:2375", "http://localhost:2375", "ssh://user@host", "unix://relative.sock", "unix:///tmp/a\x00b"} {
		got := discoverCandidates(1000, host)
		for _, c := range got {
			if strings.Contains(c.SocketPath, "2375") || strings.Contains(c.SocketPath, "ssh") || strings.Contains(c.SocketPath, "relative") || strings.Contains(c.SocketPath, "\x00") {
				t.Fatalf("unsupported host %q accepted as candidate: %#v", host, got)
			}
		}
		if len(got) != 2 {
			t.Fatalf("unsupported host %q should leave only defaults, got %#v", host, got)
		}
	}
}

func TestDiscoverRejectsTCPDockerHost(t *testing.T) {
	statuses := Discover(context.Background(), 999999, "tcp://127.0.0.1:2375")
	for _, s := range statuses {
		if s.Engine.SocketPath != "" && !strings.HasPrefix(s.Engine.SocketPath, "/") {
			t.Fatalf("non-unix candidate leaked: %#v", s)
		}
		if s.State == measuredState() && strings.Contains(s.Engine.SocketPath, "2375") {
			t.Fatalf("TCP DOCKER_HOST treated as engine: %#v", s)
		}
	}
	foundReject := false
	for _, s := range statuses {
		if s.State == unavailableState() && strings.Contains(strings.ToLower(s.Reason), "unix") {
			foundReject = true
		}
	}
	if !foundReject {
		t.Fatalf("no typed rejection for TCP DOCKER_HOST: %#v", statuses)
	}
}

func TestDiscoverFakeEngineAndMissingSocket(t *testing.T) {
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
		http.NotFound(w, r)
	}))
	defer server.Close()

	statuses := Discover(context.Background(), 999999, "unix://"+socket)
	if statuses[0].State != measuredState() || statuses[0].Version != "29.10.1" {
		t.Fatalf("fake engine status = %+v", statuses[0])
	}
	missing := Discover(context.Background(), 999999, "unix://"+filepath.Join(t.TempDir(), "missing.sock"))
	if missing[0].State != unavailableState() || missing[0].Reason == "" {
		t.Fatalf("missing socket status = %+v", missing[0])
	}
}
