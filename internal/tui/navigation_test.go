package tui

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/proxy"
)

func TestNavigationPortsInspectOwnerAndBackWithReorderAndExit(t *testing.T) {
	owner := testProc(501, 0, "owner", "www", 4, 10<<20, 0, "owner")
	other := testProc(502, 0, "other", "root", 1, 5<<20, 0, "other")
	app := newTestApp(140, 45, testSnapshot(owner, other))
	sockID := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "0.0.0.0:0", 70)
	pressRune(app, '2')
	injectSockets(app, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, NetNSInode: 77, Sockets: []model.Socket{portSocket(sockID, model.SocketListen)}},
		model.OwnerMap{sockID: {owner.ID}}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	if !app.SelectSocket(sockID) {
		t.Fatal("select socket failed")
	}
	pressKey(app, KeyEnter)
	if app.Lens() != collector.ViewProcesses {
		t.Fatalf("Enter on owned port did not navigate to Processes: %q", app.Lens())
	}
	if app.SelectedID() != owner.ID {
		t.Fatalf("selected owner = %v, want %v", app.SelectedID(), owner.ID)
	}
	_, text := renderText(app, 140, 45)
	if !strings.Contains(text, "Target:") || !strings.Contains(text, "Ports") || !strings.Contains(text, "process 501") {
		t.Fatalf("target breadcrumb missing origin/destination:\n%s", text)
	}

	// Reorder the list and exit the destination process; selection identity survives.
	reordered := testSnapshot(other, owner)
	app.Update(UpdateEvent{Update: collector.Update{View: app.Lens(), Scope: collector.ScopeList, Generation: app.UpdateGeneration(collector.ScopeList) + 1, ObservedAt: testTime, Snapshot: &reordered}})
	if app.SelectedID() != owner.ID {
		t.Fatalf("selection lost on reorder: %v", app.SelectedID())
	}
	exited := owner
	exited.RowState = model.Exited
	exited.Reason = "process exited"
	afterExit := model.ProcessSnapshot{State: model.Measured, ObservedAt: testTime, BootID: "boot-test", Processes: []model.Process{other}, Exited: []model.Process{exited}}
	app.Update(UpdateEvent{Update: collector.Update{View: app.Lens(), Scope: collector.ScopeList, Generation: app.UpdateGeneration(collector.ScopeList) + 1, ObservedAt: testTime, Snapshot: &afterExit}})
	if app.SelectedID() != owner.ID {
		t.Fatalf("selection lost on exit: %v", app.SelectedID())
	}
	_, text = renderText(app, 140, 45)
	if !strings.Contains(strings.ToLower(text), "exited") {
		t.Fatalf("exited target not labeled:\n%s", text)
	}
	pressKey(app, KeyEsc)
	if app.Lens() != collector.ViewPorts {
		t.Fatalf("Esc did not return to originating Ports lens: %q", app.Lens())
	}
	if id, ok := app.SelectedSocketID(); !ok || id != sockID {
		t.Fatalf("Esc did not restore selected socket: %v %v", id, ok)
	}
}

func TestNavigationDockerBindingToContainerAndBack(t *testing.T) {
	app := newTestApp(160, 50, testSnapshot(testProc(510, 0, "docker", "root", 1, 5<<20, 0, "docker")))
	containerID := "1111111111111111111111111111111111111111111111111111111111111111"
	containers := model.ContainerSnapshot{
		State: model.Measured, ObservedAt: testTime,
		Engine: model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
		Containers: []model.Container{{
			ID: containerID, Name: "web-api", Image: "nginx:latest", State: "running", DataState: model.Measured,
			StartedAt: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC), HostPID: 512,
			CgroupID: 777, NetNSInode: 4026532628, NetworkMode: "bridge",
			Ports: []model.ContainerPortBinding{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 8080, ContainerPort: 80, Transport: model.TransportTCP}},
		}},
	}
	sockID := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "0.0.0.0:0", 71)
	pressRune(app, '2')
	injectContainers(app, containers, []model.DockerEngineStatus{{Engine: containers.Engine, State: model.Measured, Version: "29.10.1", APIVersion: "1.47"}})
	injectSockets(app, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, NetNSInode: 77, Sockets: []model.Socket{portSocket(sockID, model.SocketListen)}},
		model.OwnerMap{}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	if !app.SelectSocket(sockID) {
		t.Fatal("select socket failed")
	}
	pressKey(app, KeyEnter)
	if !app.ContainerDetailsOpen() || app.SelectedContainerID() != containerID {
		t.Fatalf("Enter on rootless binding did not open container details open=%v id=%q", app.ContainerDetailsOpen(), app.SelectedContainerID())
	}
	_, text := renderText(app, 160, 50)
	for _, want := range []string{"Container web-api", "Host PID 512", "Network mode bridge", "8080", "Restricted", "helper not installed"} {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(want)) {
			t.Fatalf("container details missing %q:\n%s", want, text)
		}
	}
	pressKey(app, KeyEsc)
	if app.ContainerDetailsOpen() {
		t.Fatal("Esc did not close container details")
	}
	if app.Lens() != collector.ViewPorts {
		t.Fatalf("Esc from container did not return to Ports: %q", app.Lens())
	}
	if id, ok := app.SelectedSocketID(); !ok || id != sockID {
		t.Fatalf("Esc did not restore selected socket: %v %v", id, ok)
	}
}

func TestNavigationProcessSocketsToPortsAndBack(t *testing.T) {
	proc := testProc(520, 0, "worker", "www", 2, 8<<20, 0, "worker")
	app := newTestApp(160, 50, testSnapshot(proc))
	sockID := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:9090", "0.0.0.0:0", 72)
	injectSockets(app, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, NetNSInode: 77, Sockets: []model.Socket{portSocket(sockID, model.SocketListen)}},
		model.OwnerMap{sockID: {proc.ID}}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{
			sockID: {State: model.Measured, Sent: model.Reading[uint64]{Value: 100, State: model.Measured}, Received: model.Reading[uint64]{Value: 200, State: model.Measured}},
		}})
	pressKey(app, KeyEnter)
	for i := 0; i < detailTabSockets; i++ {
		pressKey(app, KeyTab)
	}
	_, text := renderText(app, 160, 50)
	if !strings.Contains(text, "127.0.0.1:9090") {
		t.Fatalf("Sockets tab missing owned socket:\n%s", text)
	}
	pressKey(app, KeyEnter)
	if app.Lens() != collector.ViewPorts || app.PortQuery().Text != "9090" {
		t.Fatalf("socket jump lens=%q query=%q", app.Lens(), app.PortQuery().Text)
	}
	if got := app.VisibleSocketIDs(); len(got) != 1 || got[0] != sockID {
		t.Fatalf("filtered Ports rows = %v", got)
	}
	pressKey(app, KeyEsc)
	if app.Lens() != collector.ViewProcesses || app.SelectedID() != proc.ID {
		t.Fatalf("Esc restore lens=%q selected=%v", app.Lens(), app.SelectedID())
	}
	if app.detailTab != detailTabSockets {
		t.Fatalf("restored detail tab = %d, want Sockets", app.detailTab)
	}
}

func TestContainerPickerKeyboardFilteringAndSelection(t *testing.T) {
	app := newTestApp(120, 40, testSnapshot(testProc(530, 0, "app", "root", 1, 2<<20, 0, "app")))
	c1 := model.Container{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "alpha-web", Image: "nginx:latest", State: "running", DataState: model.Measured, StartedAt: testTime, HostPID: 600}
	c2 := model.Container{ID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Name: "beta-db", Image: "postgres:16", State: "running", DataState: model.Measured, StartedAt: testTime, HostPID: 601}
	injectContainers(app, model.ContainerSnapshot{State: model.Measured, ObservedAt: testTime, Engine: model.DockerEngine{SocketPath: "/var/run/docker.sock", Mode: model.DockerModeSystem}, Containers: []model.Container{c1, c2}}, nil)
	app.OpenContainerPicker()
	picker := app.ContainerPickerState()
	if picker == nil || !picker.IsOpen() || len(picker.Visible()) != 2 {
		t.Fatalf("picker not open with containers: %+v", picker)
	}
	for _, r := range "beta" {
		app.Update(KeyEvent{Key: KeyRune, Rune: r})
	}
	if got := picker.Visible(); len(got) != 1 || got[0].ID != c2.ID {
		t.Fatalf("picker filter = %+v", got)
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "Container picker") || !strings.Contains(text, "beta-db") || strings.Contains(text, "alpha-web") {
		t.Fatalf("picker render wrong:\n%s", text)
	}
	pressKey(app, KeyEnter)
	if !app.ContainerDetailsOpen() || app.SelectedContainerID() != c2.ID {
		t.Fatalf("picker selection did not open details: open=%v id=%q", app.ContainerDetailsOpen(), app.SelectedContainerID())
	}
	pressKey(app, KeyEsc)
	if app.ContainerDetailsOpen() || app.Lens() != collector.ViewProcesses {
		t.Fatalf("Esc from container did not return: open=%v lens=%q", app.ContainerDetailsOpen(), app.Lens())
	}
}

func TestSharedCaptureTargetModel(t *testing.T) {
	proc := testProc(540, 0, "api", "www", 2, 4<<20, 0, "api")
	proc.NSpid = []int{540, 1}
	proc.ContainerPID = 1
	proc.ContainerID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	containers := model.ContainerSnapshot{State: model.Measured, ObservedAt: testTime, Engine: model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless}, Containers: []model.Container{{
		ID: proc.ContainerID, Name: "api", State: "running", DataState: model.Measured,
		StartedAt: time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC), HostPID: 540,
		CgroupID: 8812, NetNSInode: 4026532628, NetworkMode: "bridge",
	}}}
	app := newTestApp(160, 50, testSnapshot(proc))
	injectContainers(app, containers, nil)
	ct := app.CaptureTarget()
	if ct.Kind() != model.CaptureTargetProcess || ct.Process == nil || *ct.Process != proc.ID {
		t.Fatalf("process capture target = %+v", ct)
	}

	sockID := portID(model.TransportUDP, model.AddressFamilyIPv4, "127.0.0.1:5353", "0.0.0.0:0", 80)
	pressRune(app, '2')
	injectSockets(app, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, NetNSInode: 77, Sockets: []model.Socket{portSocket(sockID, model.SocketUnconnected)}},
		model.OwnerMap{sockID: {proc.ID}}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	app.SelectSocket(sockID)
	ct = app.CaptureTarget()
	if ct.Kind() != model.CaptureTargetPort || ct.Port == nil || ct.Port.LocalPort != 5353 || len(ct.Port.Protocols) != 1 || ct.Port.Protocols[0] != model.TransportUDP {
		t.Fatalf("port capture target = %+v", ct)
	}
	if err := ct.Validate(); err != nil {
		t.Fatalf("port capture target invalid: %v", err)
	}

	app.OpenContainer(proc.ContainerID)
	ct = app.CaptureTarget()
	if ct.Kind() != model.CaptureTargetContainer || ct.Container == nil || ct.Container.ContainerID != proc.ContainerID {
		t.Fatalf("container capture target = %+v", ct)
	}
	if err := ct.Validate(); err != nil {
		t.Fatalf("container capture target invalid: %+v err=%v", ct.Container, err)
	}
}

func TestNavigationWithClosedProxyInputAndNoPanicOnMissingTargets(t *testing.T) {
	app := newTestApp(120, 40, testSnapshot(testProc(550, 0, "p", "www", 1, 1<<20, 0, "p")))
	injectContainers(app, model.ContainerSnapshot{State: model.Measured, ObservedAt: testTime, Engine: model.DockerEngine{Mode: model.DockerModeUnknown}}, nil)
	app.OpenContainer("dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd")
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "Container") || !strings.Contains(text, "not present") {
		t.Fatalf("missing container detail not labeled:\n%s", text)
	}
	pressKey(app, KeyEsc)
	// Filtered search in Processes still works after navigation.
	pressRune(app, '/')
	for _, ev := range runeEvents("p") {
		app.Update(ev)
	}
	if len(app.VisibleIDs()) != 1 {
		t.Fatalf("process search after navigation failed: %v", app.VisibleIDs())
	}
	var _ = proxy.ProtocolUnknown
}

func TestContainerLabelKeyCOpensDetailsAndEscRestores(t *testing.T) {
	proc := testProc(560, 0, "api", "www", 1, 2<<20, 0, "api")
	cid := "7777777777777777777777777777777777777777777777777777777777777777"
	proc.ContainerID = cid
	app := newTestApp(140, 45, testSnapshot(proc))
	injectContainers(app, model.ContainerSnapshot{State: model.Measured, ObservedAt: testTime, Engine: model.DockerEngine{SocketPath: "/var/run/docker.sock", Mode: model.DockerModeSystem}, Containers: []model.Container{{
		ID: cid, Name: "api", Image: "app:1", State: "running", DataState: model.Measured, StartedAt: testTime, HostPID: 560, NetworkMode: "bridge",
	}}}, nil)
	pressRune(app, 'C')
	if !app.ContainerDetailsOpen() || app.SelectedContainerID() != cid {
		t.Fatalf("C did not open container details: open=%v id=%q", app.ContainerDetailsOpen(), app.SelectedContainerID())
	}
	_, text := renderText(app, 140, 45)
	if !strings.Contains(text, "Container api") || !strings.Contains(text, "Host PID 560") {
		t.Fatalf("container details missing expected fields:\n%s", text)
	}
	pressKey(app, KeyEsc)
	if app.ContainerDetailsOpen() || app.SelectedID() != proc.ID || app.Lens() != collector.ViewProcesses {
		t.Fatalf("Esc did not restore origin: open=%v id=%v lens=%q", app.ContainerDetailsOpen(), app.SelectedID(), app.Lens())
	}
}

func TestProcessSocketsSharedOwnersAndRatesRendering(t *testing.T) {
	p1 := testProc(570, 0, "one", "www", 1, 2<<20, 0, "one")
	p2 := testProc(571, 0, "two", "www", 1, 2<<20, 0, "two")
	app := newTestApp(160, 50, testSnapshot(p1, p2))
	sid := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8123", "0.0.0.0:0", 301)
	injectSockets(app, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, Sockets: []model.Socket{portSocket(sid, model.SocketListen)}},
		model.OwnerMap{sid: {p1.ID, p2.ID}}, model.RateSnapshot{State: model.Incomplete, ObservedAt: testTime, Window: 2 * time.Second, Rates: map[model.SocketID]model.SocketRate{
			sid: {State: model.Incomplete, Reason: "shared socket counters cover all owners", Shared: true, Sent: model.Reading[uint64]{Value: 1024, State: model.Measured}, Received: model.Reading[uint64]{Value: 2048, State: model.Measured}},
		}})
	pressKey(app, KeyEnter)
	for app.detailTab != detailTabSockets {
		pressKey(app, KeyTab)
	}
	_, text := renderText(app, 160, 50)
	lower := strings.ToLower(text)
	for _, want := range []string{"127.0.0.1:8123", "shared", "570 one", "571 two"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("Sockets tab missing %q:\n%s", want, text)
		}
	}
	var _ = proxy.ProtocolUnknown
}
