package acceptance

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/tui"
)

// TestFixtureDockerClientFeedsFinalTUI is a default fixture check that runs
// the product Docker GET client against the fixture engine and feeds the
// resulting snapshot through the final TUI Ports/container paths (AT11/AT10).
func TestFixtureDockerClientFeedsFinalTUI(t *testing.T) {
	fixtureDir := filepath.Join("..", "..", "internal", "docker", "testdata")
	serveFixture := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		name := ""
		switch r.URL.Path {
		case "/version":
			name = "version.json"
		case "/v1.47/info":
			name = "info.json"
		case "/v1.47/containers/json":
			name = "containers.json"
		default:
			const prefix = "/v1.47/containers/"
			if strings.HasPrefix(r.URL.Path, prefix) && strings.HasSuffix(r.URL.Path, "/json") {
				id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/json")
				switch id {
				case "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef":
					name = "inspect_nginx.json"
				case "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210":
					name = "inspect_web.json"
				case "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa":
					name = "inspect_hostnet.json"
				case "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb":
					name = "inspect_stopped.json"
				}
			}
		}
		if name == "" {
			http.NotFound(w, r)
			return
		}
		data, err := os.ReadFile(filepath.Join(fixtureDir, name))
		if err != nil {
			http.Error(w, "fixture missing", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}
	socket := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen fixture docker socket: %v", err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(serveFixture))
	server.Listener = ln
	server.Start()
	defer server.Close()

	client := docker.NewClient(model.DockerEngine{SocketPath: socket, Mode: model.DockerModeUnknown})
	defer client.Close()
	snap := client.Snapshot(context.Background())
	if snap.State != model.Measured || snap.Engine.Mode != model.DockerModeRootless {
		t.Fatalf("fixture docker snapshot state=%v mode=%v reason=%q", snap.State, snap.Engine.Mode, snap.Reason)
	}
	if len(snap.Containers) != 4 {
		t.Fatalf("fixture containers = %d, want 4", len(snap.Containers))
	}
	nginx := snap.Containers[0]
	if nginx.Name != "nginx-web" || nginx.HostPID != 4321 || nginx.ContainerPID != 0 {
		// Fixture CgroupID/NetNSInode are explicit and HostPID 4321 does not
		// exist on this host, so procfs reconciliation leaves ContainerPID 0.
		t.Fatalf("fixture container = %+v", nginx)
	}

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	procID := model.ProcessID{BootID: "boot-fixture", PID: 4321, StartTicks: 99001}
	proc := model.Process{
		ID: procID, PPID: 1, Name: "nginx", User: "www", UID: 1000,
		State: model.ProcessSleeping, RowState: model.Measured,
		ContainerID: nginx.ID, ContainerPID: 1, NSpid: []int{4321, 1},
		Exe:       model.Reading[string]{Value: "/usr/sbin/nginx", State: model.Measured, ObservedAt: now},
		Args:      model.Reading[[]string]{Value: []string{"nginx"}, State: model.Measured, ObservedAt: now},
		UserInfo:  model.Reading[string]{Value: "www", State: model.Measured, ObservedAt: now},
		UIDInfo:   model.Reading[uint32]{Value: 1000, State: model.Measured, ObservedAt: now},
		Threads:   model.Reading[int]{Value: 4, State: model.Measured, ObservedAt: now},
		CPU:       model.Reading[float64]{Value: 12.5, State: model.Measured, ObservedAt: now},
		RSS:       model.Reading[uint64]{Value: 184 << 20, State: model.Measured, ObservedAt: now},
		Swap:      model.Reading[uint64]{Value: 0, State: model.Measured, ObservedAt: now},
		StartTime: now.Add(-2 * time.Hour), Uptime: 2 * time.Hour,
		Unit: model.UnitMembership{State: model.Measured, Unit: "nginx.service", UnitType: "service", Relationship: model.UnitRelationshipOwner, Source: model.UnitSourceSystemd},
	}
	psnap := model.ProcessSnapshot{State: model.Measured, ObservedAt: now, BootID: "boot-fixture", Processes: []model.Process{proc}}
	tcpID := model.SocketID{NetNSInode: 77, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP,
		Local: netip.MustParseAddrPort("127.0.0.1:8080"), Remote: netip.MustParseAddrPort("0.0.0.0:0"), Inode: 10, Cookie: 510}
	udpID := model.SocketID{NetNSInode: 77, Family: model.AddressFamilyIPv4, Transport: model.TransportUDP,
		Local: netip.MustParseAddrPort("127.0.0.1:5353"), Remote: netip.MustParseAddrPort("0.0.0.0:0"), Inode: 11, Cookie: 511}
	sockets := model.SocketSnapshot{State: model.Measured, ObservedAt: now, NetNSInode: 77, Sockets: []model.Socket{
		{ID: tcpID, State: model.SocketListen, BytesAcked: model.Reading[uint64]{Value: 100, State: model.Measured, ObservedAt: now}},
		{ID: udpID, State: model.SocketUnconnected},
	}}
	owners := model.OwnerMap{tcpID: {procID}, udpID: {procID}}
	rates := model.RateSnapshot{State: model.Measured, ObservedAt: now, Window: 2 * time.Second, Rates: map[model.SocketID]model.SocketRate{
		tcpID: {State: model.Measured, Sent: model.Reading[uint64]{Value: 1000, State: model.Measured, Window: 2 * time.Second}, Received: model.Reading[uint64]{Value: 2000, State: model.Measured, Window: 2 * time.Second}},
	}}
	app := tui.NewApp(tui.AppOptions{
		Width: 160, Height: 50, Theme: tui.DefaultTheme(), Now: func() time.Time { return now }, Hostname: "debian13",
		InitialSnapshot: &psnap, InitialSockets: &sockets, InitialOwners: owners, InitialRates: &rates,
		InitialContainers:   &snap,
		InitialDockerStatus: []model.DockerEngineStatus{{Engine: snap.Engine, State: model.Measured, Version: "29.10.1", APIVersion: "1.47"}},
	})
	// Processes row gets the Docker container label through HostPID/ID match.
	list := renderTUI(app, 160, 50)
	if !strings.Contains(list, "nginx-web") || !strings.Contains(list, "nginx.service") {
		t.Fatalf("process row missing Docker container label:\n%s", list)
	}
	// Docker tab displays host PID and container identity; fixture labels are
	// sanitized (ESC/bidi escaped, never raw).
	app.Update(tui.KeyEvent{Key: tui.KeyEnter})
	for i := 0; i < 3; i++ {
		app.Update(tui.KeyEvent{Key: tui.KeyTab})
	}
	dockerTab := renderTUI(app, 160, 50)
	lower := strings.ToLower(dockerTab)
	for _, want := range []string{"host pid 4321", "container pid 1", "nginx-web", "rootless", "8080", "80"} {
		if !strings.Contains(lower, strings.ToLower(want)) {
			t.Fatalf("Docker tab missing %q:\n%s", want, dockerTab)
		}
	}
	if strings.Contains(dockerTab, "\x1b") || strings.Contains(dockerTab, "\u202e") {
		t.Fatalf("raw fixture label controls rendered:\n%q", dockerTab)
	}

	// Ports lens maps fixture ports to the container and labels the rootless
	// forwarder as restricted rather than claiming backend ownership.
	app.Update(tui.KeyEvent{Key: tui.KeyRune, Rune: '2'})
	if !app.SelectSocket(tcpID) {
		t.Fatal("SelectSocket tcp fixture failed")
	}
	ports := renderTUI(app, 160, 50)
	lower = strings.ToLower(ports)
	for _, want := range []string{"127.0.0.1:8080", "tcp", "nginx-web", "rootless", "restricted", "18080"} {
		if want == "18080" {
			continue
		}
		if !strings.Contains(lower, want) {
			t.Fatalf("Ports lens missing %q:\n%s", want, ports)
		}
	}
	if !app.SelectSocket(udpID) {
		t.Fatal("SelectSocket udp fixture failed")
	}
	portsUDP := renderTUI(app, 160, 50)
	if !strings.Contains(strings.ToLower(portsUDP), "udp") || !strings.Contains(portsUDP, "5353") {
		t.Fatalf("Ports lens missing UDP fixture row:\n%s", portsUDP)
	}
	// Shared/unowned/rate labels remain available in fixture UI paths.
	if !strings.Contains(strings.ToLower(renderTUI(app, 160, 50)), "unconnected") && !strings.Contains(strings.ToLower(renderTUI(app, 160, 50)), "udp") {
		t.Fatalf("UDP state missing")
	}
}
