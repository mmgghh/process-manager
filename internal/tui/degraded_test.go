package tui

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

func testContainerFor(id, name string, hostPID int) model.Container {
	return model.Container{
		ID: id, Name: name, Image: "app:1", State: "running", DataState: model.Measured,
		StartedAt: time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC),
		HostPID:   hostPID, NetworkMode: "bridge",
		Ports: []model.ContainerPortBinding{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 8080, ContainerPort: 80, Transport: model.TransportTCP}},
	}
}

func openDockerTab(app *App) {
	pressKey(app, KeyEnter)
	for app.detailTab != detailTabDocker {
		pressKey(app, KeyTab)
	}
}

func exerciseProcessesSearch(t *testing.T, app *App) {
	t.Helper()
	for i := 0; i < 6 && app.focus == focusDetail; i++ {
		pressKey(app, KeyEsc)
	}
	if app.Lens() != collector.ViewProcesses {
		// Manual lens key restores Processes without navigating away from test state.
		pressRune(app, '1')
	}
	if app.InputActive() {
		pressKey(app, KeyEsc)
	}
	pressRune(app, '/')
	for _, ev := range runeEvents("proc") {
		app.Update(ev)
	}
	if len(app.VisibleIDs()) == 0 {
		t.Fatalf("process search unusable after degraded state")
	}
	pressKey(app, KeyEsc)
}

func TestDegradedDockerNoSocketAndDenied(t *testing.T) {
	proc := testProc(601, 0, "proc-a", "www", 1, 4<<20, 0, "proc-a")
	containerID := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	proc.ContainerID = containerID
	cases := []struct {
		name       string
		state      model.DataState
		reason     string
		wantLabels []string
	}{
		{"no socket", model.Unavailable, "no docker socket", []string{"Unavailable", "no docker socket"}},
		{"denied", model.Denied, "engine socket permission denied", []string{"Restricted", "permission denied"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newTestApp(160, 50, testSnapshot(proc))
			injectContainers(app, model.ContainerSnapshot{State: tc.state, Reason: tc.reason, ObservedAt: testTime}, []model.DockerEngineStatus{{State: tc.state, Reason: tc.reason}})
			openDockerTab(app)
			_, text := renderText(app, 160, 50)
			for _, want := range tc.wantLabels {
				if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
					t.Fatalf("Docker tab missing %q:\n%s", want, text)
				}
			}
			// Ports lens still works and shows typed Docker state.
			app2 := newTestApp(140, 45, testSnapshot(proc))
			sockID := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "0.0.0.0:0", 90)
			pressRune(app2, '2')
			injectContainers(app2, model.ContainerSnapshot{State: tc.state, Reason: tc.reason, ObservedAt: testTime}, nil)
			injectSockets(app2, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, Sockets: []model.Socket{portSocket(sockID, model.SocketListen)}}, model.OwnerMap{}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
			_, portsText := renderText(app2, 140, 45)
			if !strings.Contains(strings.ToLower(portsText), strings.ToLower(tc.wantLabels[0])) {
				t.Fatalf("Ports lens lost Docker typed state:\n%s", portsText)
			}
			exerciseProcessesSearch(t, app)
		})
	}
}

func TestDegradedStaleAndStoppedContainer(t *testing.T) {
	containerID := "1111111111111111111111111111111111111111111111111111111111111111"
	proc := testProc(602, 0, "proc-api", "www", 1, 4<<20, 0, "proc-api")
	proc.ContainerID = containerID
	container := testContainerFor(containerID, "api", 602)

	t.Run("stale snapshot", func(t *testing.T) {
		app := newTestApp(160, 50, testSnapshot(proc))
		injectContainers(app, model.ContainerSnapshot{
			State: model.Stale, Reason: "stale container snapshot: engine unavailable",
			ObservedAt: testTime, Engine: model.DockerEngine{SocketPath: "/var/run/docker.sock", Mode: model.DockerModeSystem},
			Containers: []model.Container{container},
		}, nil)
		openDockerTab(app)
		_, text := renderText(app, 160, 50)
		lower := strings.ToLower(text)
		for _, want := range []string{"stale", "engine unavailable", "host pid 602"} {
			if !strings.Contains(lower, want) {
				t.Fatalf("stale Docker tab missing %q:\n%s", want, text)
			}
		}
		exerciseProcessesSearch(t, app)
	})

	t.Run("stopped container", func(t *testing.T) {
		stopped := container
		stopped.State = "exited"
		stopped.HostPID = 0
		app := newTestApp(160, 50, testSnapshot(proc))
		injectContainers(app, model.ContainerSnapshot{
			State: model.Measured, ObservedAt: testTime,
			Engine:     model.DockerEngine{SocketPath: "/var/run/docker.sock", Mode: model.DockerModeSystem},
			Containers: []model.Container{stopped},
		}, nil)
		openDockerTab(app)
		_, text := renderText(app, 160, 50)
		if !strings.Contains(strings.ToLower(text), "stopped") {
			t.Fatalf("stopped container not labeled:\n%s", text)
		}
		// Ports binding shows stopped/exited state for the published port.
		appPorts := newTestApp(140, 45, testSnapshot(proc))
		sockID := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "0.0.0.0:0", 91)
		pressRune(appPorts, '2')
		injectContainers(appPorts, model.ContainerSnapshot{
			State: model.Measured, ObservedAt: testTime,
			Engine:     model.DockerEngine{SocketPath: "/var/run/docker.sock", Mode: model.DockerModeSystem},
			Containers: []model.Container{stopped},
		}, nil)
		injectSockets(appPorts, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, Sockets: []model.Socket{portSocket(sockID, model.SocketListen)}},
			model.OwnerMap{}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
		appPorts.SelectSocket(sockID)
		_, portsText := renderText(appPorts, 140, 45)
		if !strings.Contains(strings.ToLower(portsText), "stopped") || !strings.Contains(strings.ToLower(portsText), "exited") {
			t.Fatalf("Ports stopped container not labeled:\n%s", portsText)
		}
		exerciseProcessesSearch(t, app)
	})
}

func TestDegradedRootlessHostNetworkAndHelperMissing(t *testing.T) {
	proc := testProc(603, 0, "proc-host", "root", 1, 4<<20, 0, "proc-host")
	containerID := "2222222222222222222222222222222222222222222222222222222222222222"
	container := model.Container{
		ID: containerID, Name: "host-net", Image: "app:1", State: "running", DataState: model.Measured,
		StartedAt: testTime, HostPID: 603, NetworkMode: "host",
	}
	app := newTestApp(160, 50, testSnapshot(proc))
	injectContainers(app, model.ContainerSnapshot{
		State: model.Measured, ObservedAt: testTime,
		Engine:     model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
		Containers: []model.Container{container},
	}, nil)
	openDockerTab(app)
	_, text := renderText(app, 160, 50)
	lower := strings.ToLower(text)
	for _, want := range []string{"restricted", "rootless host network", "not visible on host"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("rootless host network Docker tab missing %q:\n%s", want, text)
		}
	}
	// Ports binding for host network rootless is unavailable/restricted.
	appPorts := newTestApp(150, 45, testSnapshot(proc))
	sockID := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:9999", "0.0.0.0:0", 92)
	pressRune(appPorts, '2')
	injectContainers(appPorts, model.ContainerSnapshot{
		State: model.Measured, ObservedAt: testTime,
		Engine:     model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
		Containers: []model.Container{container},
	}, nil)
	injectSockets(appPorts, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, Sockets: []model.Socket{portSocket(sockID, model.SocketListen)}},
		model.OwnerMap{}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	appPorts.SelectSocket(sockID)
	_, portsText := renderText(appPorts, 150, 45)
	lower = strings.ToLower(portsText)
	for _, want := range []string{"restricted", "rootless host network", "not visible"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("rootless host network Ports missing %q:\n%s", want, portsText)
		}
	}
	exerciseProcessesSearch(t, app)

	// Helper-not-installed marker on rootless port forwarder bindings.
	webID := "3333333333333333333333333333333333333333333333333333333333333333"
	web := testContainerFor(webID, "web", 0)
	appHelper := newTestApp(150, 45, testSnapshot(proc))
	sock2 := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "0.0.0.0:0", 93)
	pressRune(appHelper, '2')
	injectContainers(appHelper, model.ContainerSnapshot{
		State: model.Measured, ObservedAt: testTime,
		Engine:     model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
		Containers: []model.Container{web},
	}, nil)
	injectSockets(appHelper, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, Sockets: []model.Socket{portSocket(sock2, model.SocketListen)}},
		model.OwnerMap{}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	appHelper.SelectSocket(sock2)
	_, helperText := renderText(appHelper, 150, 45)
	lower = strings.ToLower(helperText)
	for _, want := range []string{"restricted", "helper not installed"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("helper missing marker absent:\n%s", helperText)
		}
	}
	pressRune(appHelper, '?')
	_, helpText := renderText(appHelper, 150, 45)
	if !strings.Contains(strings.ToLower(helpText), "helper") || !strings.Contains(helpText, "not installed") {
		t.Fatalf("help overlay missing helper status:\n%s", helpText)
	}
}

func TestDegradedCorruptContainerLabelsRenderInert(t *testing.T) {
	proc := testProc(604, 0, "proc-bad", "www", 1, 4<<20, 0, "proc-bad")
	containerID := "4444444444444444444444444444444444444444444444444444444444444444"
	proc.ContainerID = containerID
	bad := testContainerFor(containerID, "evil\x1b[2J\u202e\nname", 604)
	bad.Image = "img\x1b]8;;http://evil\x07"
	bad.Labels = map[string]string{
		"com.example.escape":  "\x1b[31mred\x1b[0m",
		"com.example.c1":      "\u009b2J",
		"com.example.bidi":    "\u202e\u2066",
		"com.example.newline": "line1\nline2\tcol",
	}
	app := newTestApp(160, 50, testSnapshot(proc))
	injectContainers(app, model.ContainerSnapshot{
		State: model.Measured, ObservedAt: testTime,
		Engine:     model.DockerEngine{SocketPath: "/var/run/docker.sock", Mode: model.DockerModeSystem},
		Containers: []model.Container{bad},
	}, nil)
	openDockerTab(app)
	surface, text := renderText(app, 160, 50)
	for i, line := range strings.Split(text, "\n") {
		assertSafeDisplay(t, line)
		_ = i
	}
	if strings.Contains(text, "\x1b") || strings.Contains(text, "\u202e") || strings.Contains(text, "\u009b") {
		t.Fatalf("raw control bytes rendered:\n%s", text)
	}
	for y := 0; y < 50; y++ {
		for x := 0; x < 160; x++ {
			assertSafeDisplay(t, surface.Cell(x, y).Text)
		}
	}
	if !strings.Contains(text, `\x1b[31mred`) && !strings.Contains(text, `\x1b`) {
		t.Fatalf("escaped label missing:\n%s", text)
	}
	// Container details overlay is also sanitized.
	pressKey(app, KeyEnter) // Docker tab Enter opens matched container
	if app.ContainerDetailsOpen() {
		_, detail := renderText(app, 160, 50)
		for _, line := range strings.Split(detail, "\n") {
			assertSafeDisplay(t, line)
		}
		if strings.Contains(detail, "\x1b") {
			t.Fatalf("raw control in container detail:\n%s", detail)
		}
	}
	exerciseProcessesSearch(t, app)
}
