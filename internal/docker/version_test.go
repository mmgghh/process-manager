package docker

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestVersionNegotiatesAndUsesPrefix(t *testing.T) {
	var pathsMu sync.Mutex
	var paths []string
	var nonGET atomic.Int32
	socket := filepath.Join(t.TempDir(), "docker.sock")
	server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			nonGET.Add(1)
			http.Error(w, "read only", http.StatusMethodNotAllowed)
			return
		}
		pathsMu.Lock()
		paths = append(paths, r.URL.RequestURI())
		pathsMu.Unlock()
		switch r.URL.Path {
		case "/version":
			writeFixture(t, w, "version.json")
		case "/v1.47/info":
			writeFixture(t, w, "info.json")
		case "/v1.47/containers/json":
			if r.URL.RawQuery != "all=true" {
				http.Error(w, "missing all=true", http.StatusBadRequest)
				return
			}
			writeFixture(t, w, "containers.json")
		default:
			if strings.HasPrefix(r.URL.Path, "/v1.47/containers/") && strings.HasSuffix(r.URL.Path, "/json") {
				id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1.47/containers/"), "/json")
				switch id {
				case nginxID:
					writeFixture(t, w, "inspect_nginx.json")
				case webID:
					writeFixture(t, w, "inspect_web.json")
				case hostID:
					writeFixture(t, w, "inspect_hostnet.json")
				case stopID:
					writeFixture(t, w, "inspect_stopped.json")
				default:
					http.NotFound(w, r)
				}
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	statuses := Discover(context.Background(), 999999, "unix://"+socket)
	if len(statuses) == 0 {
		t.Fatal("discover returned no candidates")
	}
	first := statuses[0]
	if first.Engine.SocketPath != socket {
		t.Fatalf("explicit candidate not first: %#v", statuses)
	}
	if first.State != measuredState() {
		t.Fatalf("explicit status state = %v reason=%q", first.State, first.Reason)
	}
	if first.Version != "29.10.1" || first.APIVersion != "1.47" {
		t.Fatalf("version negotiation fields = %+v", first)
	}
	client := NewClient(engineForSocket(socket))
	snap := client.Snapshot(context.Background())
	client.Close()
	if snap.State != measuredState() || len(snap.Containers) != 4 {
		t.Fatalf("snapshot = state %v len %d reason %q", snap.State, len(snap.Containers), snap.Reason)
	}
	if nonGET.Load() != 0 {
		t.Fatalf("client sent non-GET request: %d", nonGET.Load())
	}
	pathsMu.Lock()
	gotPaths := append([]string(nil), paths...)
	pathsMu.Unlock()
	if len(gotPaths) < 3 || gotPaths[0] != "/version" {
		t.Fatalf("paths = %v", gotPaths)
	}
	sawList, sawInspect, sawInfo := false, false, false
	for _, p := range gotPaths {
		if p == "/version" {
			continue
		}
		if !strings.HasPrefix(p, "/v1.47/") {
			t.Fatalf("path not version-prefixed: %q", p)
		}
		if strings.HasPrefix(p, "/v1.47/containers/json") {
			sawList = true
		}
		if strings.HasPrefix(p, "/v1.47/containers/") && strings.HasSuffix(p, "/json") {
			sawInspect = true
		}
		if p == "/v1.47/info" {
			sawInfo = true
		}
	}
	if !sawList || !sawInspect || !sawInfo {
		t.Fatalf("missing endpoints list=%v inspect=%v info=%v paths=%v", sawList, sawInspect, sawInfo, gotPaths)
	}
}

func TestVersionRejectsMalformedAndRedirect(t *testing.T) {
	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantState  interface{ String() string }
		wantReason string
	}{
		{
			name: "malformed",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"Version":"x","ApiVersion":"not-a-version!!"}`))
			},
		},
		{
			name: "redirect",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "http://example.invalid/evil", http.StatusFound)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "docker.sock")
			var redirectHits atomic.Int32
			server := startFakeDocker(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/evil" {
					redirectHits.Add(1)
				}
				tc.handler(w, r)
			}))
			defer server.Close()
			client := NewClient(engineForSocket(socket))
			snap := client.Snapshot(context.Background())
			if snap.State == measuredState() {
				t.Fatalf("malformed/redirect response measured: %+v", snap)
			}
			if snap.Reason == "" {
				t.Fatalf("missing typed reason: %+v", snap)
			}
			if redirectHits.Load() != 0 {
				t.Fatal("client followed redirect")
			}
		})
	}
}
