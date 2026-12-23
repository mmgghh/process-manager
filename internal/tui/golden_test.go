package tui

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/proxy"
)

func goldenSnapshot() model.ProcessSnapshot {
	p1 := testProc(101, 0, "nginx", "www", 12.5, 184<<20, 4<<20, "nginx", "-g", "daemon off;")
	p1.State = model.ProcessRunning
	p1.Exe = measured("/usr/sbin/nginx")
	p1.Threads = measured(4)
	p1.StartTime = testTime.Add(-(2*24*time.Hour + 4*time.Hour + 11*time.Minute))
	p1.Uptime = 2*24*time.Hour + 4*time.Hour + 11*time.Minute
	p1.Unit = model.UnitMembership{State: model.Measured, Unit: "nginx.service", UnitType: "service", Relationship: model.UnitRelationshipOwner, Source: model.UnitSourceSystemd}

	p2 := testProc(102, 101, "worker", "www", 3, 64<<20, 0, "nginx", "worker process")
	p2.State = model.ProcessSleeping
	p2.Exe = measured("/usr/sbin/nginx")
	p2.Threads = measured(2)
	p2.Unit = p1.Unit

	p3 := testProc(201, 0, "sshd", "root", 0, 12<<20, 0, "sshd", "-D")
	p3.State = model.ProcessSleeping
	p3.Exe = measured("/usr/sbin/sshd")
	p3.Threads = measured(1)
	p3.Unit = model.UnitMembership{State: model.Measured, Unit: "ssh.service", UnitType: "service", Relationship: model.UnitRelationshipOwner, Source: model.UnitSourceSystemd}

	p4 := testProc(301, 0, "café", "root", 0.4, 8<<20, 0, "café", "--flag")
	p4.State = model.ProcessStopped
	p4.Exe = measured("/usr/bin/café")
	p4.Threads = measured(1)
	p4.Unit = model.UnitMembership{State: model.Measured, Unit: "user@1000.service", UnitType: "service", Relationship: model.UnitRelationshipMember, Source: model.UnitSourceSystemd}

	return testSnapshot(p1, p2, p3, p4)
}

func goldenApp(width, height int) *App {
	snap := goldenSnapshot()
	return NewApp(AppOptions{
		Width:           width,
		Height:          height,
		Theme:           DefaultTheme(),
		Now:             testClock,
		Hostname:        "debian13",
		InitialSnapshot: &snap,
	})
}

func TestGoldenLayouts(t *testing.T) {
	cases := []struct {
		name          string
		width, height int
	}{
		{"80x24", 80, 24},
		{"120x40", 120, 40},
		{"200x50", 200, 50},
	}
	update := os.Getenv("UPDATE_GOLDEN") == "1"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := goldenApp(tc.width, tc.height)
			s := NewSurface(tc.width, tc.height)
			app.Render(s)
			got := s.Golden()
			path := filepath.Join("testdata", "layout_"+tc.name+".golden")
			if update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden %s: %v", path, err)
			}
			if string(want) != got {
				t.Fatalf("golden mismatch for %s\ngot:\n%s\nwant:\n%s", tc.name, got, string(want))
			}
			for _, line := range strings.Split(s.Text(), "\n") {
				assertSafeDisplay(t, line)
			}
		})
	}
}

func TestGoldenNoColorFixture(t *testing.T) {
	snap := goldenSnapshot()
	app := NewApp(AppOptions{
		Width: 120, Height: 40, Theme: NoColorTheme(), Now: testClock,
		Hostname: "debian13", InitialSnapshot: &snap,
	})
	s := NewSurface(120, 40)
	app.Render(s)
	update := os.Getenv("UPDATE_GOLDEN") == "1"
	path := filepath.Join("testdata", "layout_120x40_nocolor.golden")
	got := s.Golden()
	if update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	if string(want) != got {
		t.Fatalf("no-color golden mismatch\ngot:\n%s\nwant:\n%s", got, string(want))
	}
	for y := 0; y < 40; y++ {
		for x := 0; x < 120; x++ {
			st := s.Cell(x, y).Style
			if st.Fg != ColorDefault || st.Bg != ColorDefault {
				t.Fatalf("no-color golden has colored cell at %d,%d: %#v", x, y, st)
			}
		}
	}
}

const (
	goldenContainerID = "5555555555555555555555555555555555555555555555555555555555555555"
	goldenStoppedID   = "6666666666666666666666666666666666666666666666666666666666666666"
)

func richGoldenFixture() (model.ProcessSnapshot, model.ContainerSnapshot, []model.DockerEngineStatus, model.SocketSnapshot, model.OwnerMap, model.RateSnapshot, model.ProxyEnvReading) {
	p1 := testProc(101, 0, "nginx", "www", 12.5, 184<<20, 4<<20, "nginx", "-g", "daemon off;")
	p1.State = model.ProcessRunning
	p1.Exe = measured("/usr/sbin/nginx")
	p1.Threads = measured(4)
	p1.StartTime = testTime.Add(-(2*24*time.Hour + 4*time.Hour + 11*time.Minute))
	p1.Uptime = 2*24*time.Hour + 4*time.Hour + 11*time.Minute
	p1.Unit = model.UnitMembership{State: model.Measured, Unit: "nginx.service", UnitType: "service", Relationship: model.UnitRelationshipOwner, Source: model.UnitSourceSystemd}
	p1.ContainerID = goldenContainerID
	p1.NSpid = []int{101, 1}
	p1.ContainerPID = 1

	p2 := testProc(102, 101, "worker", "www", 3, 64<<20, 0, "nginx", "worker process")
	p2.State = model.ProcessSleeping
	p2.Exe = measured("/usr/sbin/nginx")
	p2.Threads = measured(2)
	p2.Unit = p1.Unit
	p2.ContainerID = goldenContainerID
	p2.NSpid = []int{102, 7}
	p2.ContainerPID = 7

	p3 := testProc(201, 0, "sshd", "root", 0, 12<<20, 0, "sshd", "-D")
	p3.State = model.ProcessSleeping
	p3.Exe = measured("/usr/sbin/sshd")
	p3.Threads = measured(1)
	p3.Unit = model.UnitMembership{State: model.Measured, Unit: "ssh.service", UnitType: "service", Relationship: model.UnitRelationshipOwner, Source: model.UnitSourceSystemd}

	snap := testSnapshot(p1, p2, p3)

	containers := model.ContainerSnapshot{
		State: model.Measured, ObservedAt: testTime,
		Engine: model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
		Containers: []model.Container{
			{
				ID: goldenContainerID, Name: "web", Image: "nginx:latest", State: "running", DataState: model.Measured,
				StartedAt: time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC), HostPID: 101, ContainerPID: 1,
				NetworkMode: "bridge", SandboxKey: "/var/run/docker/netns/web", CgroupID: 9001, NetNSInode: 4026532628,
				Labels: map[string]string{"com.example.app": "web"},
				Ports: []model.ContainerPortBinding{
					{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 8080, ContainerPort: 80, Transport: model.TransportTCP},
					{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 5353, ContainerPort: 53, Transport: model.TransportUDP},
				},
			},
			{
				ID: goldenStoppedID, Name: "db", Image: "postgres:16", State: "exited", DataState: model.Measured,
				StartedAt: time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC), NetworkMode: "bridge",
				Ports: []model.ContainerPortBinding{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 5432, ContainerPort: 5432, Transport: model.TransportTCP}},
			},
		},
	}
	statuses := []model.DockerEngineStatus{{Engine: containers.Engine, State: model.Measured, Version: "29.10.1", APIVersion: "1.47"}}

	idListen := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "0.0.0.0:0", 101)
	idEst := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "10.0.0.5:45678", 102)
	idUDP := portID(model.TransportUDP, model.AddressFamilyIPv4, "127.0.0.1:5353", "0.0.0.0:0", 103)
	idV6 := portID(model.TransportTCP, model.AddressFamilyIPv6, "[::]:8443", "[::]:0", 104)
	idShared := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:9090", "0.0.0.0:0", 105)
	sockets := model.SocketSnapshot{
		State: model.Measured, ObservedAt: testTime, NetNSInode: 77,
		Sockets: []model.Socket{
			portSocket(idEst, model.SocketEstablished),
			portSocket(idUDP, model.SocketUnconnected),
			portSocket(idV6, model.SocketListen),
			portSocket(idListen, model.SocketListen),
			portSocket(idShared, model.SocketListen),
		},
	}
	owners := model.OwnerMap{
		idListen: {p1.ID},
		idEst:    {p1.ID, p2.ID},
		idUDP:    {p1.ID},
		idShared: {p2.ID, p3.ID},
	}
	rates := model.RateSnapshot{
		State: model.Incomplete, Reason: "shared socket counters cover all owners",
		ObservedAt: testTime, Window: 2 * time.Second,
		Rates: map[model.SocketID]model.SocketRate{
			idListen: {State: model.Waiting, Reason: "first sample", Sent: model.Reading[uint64]{State: model.Waiting, Reason: "first sample"}, Received: model.Reading[uint64]{State: model.Waiting, Reason: "first sample"}},
			idEst:    {State: model.Incomplete, Reason: "shared socket counters cover all owners", Shared: true, Sent: model.Reading[uint64]{Value: 2048, State: model.Measured}, Received: model.Reading[uint64]{Value: 1024, State: model.Measured}},
			idShared: {State: model.Incomplete, Reason: "shared socket counters cover all owners", Shared: true, Sent: model.Reading[uint64]{Value: 0, State: model.Measured}, Received: model.Reading[uint64]{Value: 0, State: model.Measured}},
		},
	}
	env := model.ProxyEnvReading{
		State: model.Measured, ObservedAt: testTime,
		Settings: []model.ProxySetting{
			{Key: "HTTP_PROXY", Display: "http://proxy.local:3128", State: model.Measured},
			{Key: "HTTPS_PROXY", Display: "http://proxy.local:8443", State: model.Measured},
			{Key: "NO_PROXY", Display: "localhost,127.0.0.1", State: model.Measured},
		},
	}
	return snap, containers, statuses, sockets, owners, rates, env
}

func buildRichGoldenApp(width, height int, theme Theme, scenario string) *App {
	snap, containers, statuses, sockets, owners, rates, env := richGoldenFixture()
	app := NewApp(AppOptions{Width: width, Height: height, Theme: theme, Now: testClock, Hostname: "debian13", InitialSnapshot: &snap})
	injectContainers(app, containers, statuses)
	app.SetKnownProxyEndpoints([]proxy.KnownEndpoint{{Host: "127.0.0.1", Port: 8080}})
	injectSockets(app, sockets, owners, rates)
	injectProxyEnv(app, app.SelectedID(), env)
	detail := model.ProcessDetail{
		State: model.Measured, ObservedAt: testTime, Process: snap.Processes[0],
		PSS: measured(uint64(100 << 20)), PSSSwap: measured(uint64(0)), SmapsSwap: measured(uint64(0)),
	}
	threads := model.ThreadList{State: model.Measured, ObservedAt: testTime, Threads: []model.Thread{
		{TID: 101, Name: "nginx", State: model.ProcessRunning, CPU: measured(7.5)},
		{TID: 102, Name: "worker", State: model.ProcessSleeping, CPU: waiting[float64]("first sample")},
	}}
	detailUpdate(app, app.SelectedID(), detail, threads)
	injectProxyEnv(app, app.SelectedID(), env)

	switch scenario {
	case "processes_threads":
		pressKey(app, KeyEnter)
		for i := 0; i < detailTabThreads; i++ {
			if i == 0 {
				pressKey(app, KeyEnter)
			}
			pressKey(app, KeyTab)
		}
	case "processes_sockets":
		pressKey(app, KeyEnter)
		for app.detailTab != detailTabSockets {
			pressKey(app, KeyTab)
		}
	case "processes_docker":
		pressKey(app, KeyEnter)
		for app.detailTab != detailTabDocker {
			pressKey(app, KeyTab)
		}
	case "processes_proxy":
		pressKey(app, KeyEnter)
		for app.detailTab != detailTabProxy {
			pressKey(app, KeyTab)
		}
	case "ports", "ports_detail":
		pressRune(app, '2')
		if scenario == "ports_detail" {
			app.focus = focusDetail
		}
	case "container":
		app.OpenContainer(goldenContainerID)
	case "picker":
		app.OpenContainerPicker()
		for _, ev := range runeEvents("web") {
			app.Update(ev)
		}
	}
	return app
}

func goldenScenarioNames() []string {
	return []string{
		"processes_overview", "processes_threads", "processes_sockets",
		"processes_docker", "processes_proxy", "ports", "ports_detail", "container", "picker",
	}
}

func writeGoldenFixture(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	if string(want) != got {
		t.Fatalf("golden mismatch for %s", name)
	}
}

func TestGoldenEveryLensAndDetailTab80And160(t *testing.T) {
	for _, size := range []struct {
		name          string
		width, height int
	}{{"80x24", 80, 24}, {"160x50", 160, 50}} {
		for _, scenario := range goldenScenarioNames() {
			t.Run(size.name+"/"+scenario, func(t *testing.T) {
				app := buildRichGoldenApp(size.width, size.height, NoColorThemeForGolden(false), scenario)
				s := NewSurface(size.width, size.height)
				app.Render(s)
				for _, line := range strings.Split(s.Text(), "\n") {
					assertSafeDisplay(t, line)
				}
				writeGoldenFixture(t, "phase4_"+size.name+"_"+scenario+".golden", s.Golden())
			})
		}
	}
}

// NoColorThemeForGolden preserves color styling for the default fixture.
func NoColorThemeForGolden(noColor bool) Theme {
	if noColor {
		return NoColorTheme()
	}
	return DefaultTheme()
}

func TestGoldenNoColorEveryLensAndDetailTab(t *testing.T) {
	for _, size := range []struct {
		name          string
		width, height int
	}{{"80x24", 80, 24}, {"160x50", 160, 50}} {
		for _, scenario := range goldenScenarioNames() {
			t.Run(size.name+"/"+scenario, func(t *testing.T) {
				app := buildRichGoldenApp(size.width, size.height, NoColorTheme(), scenario)
				s := NewSurface(size.width, size.height)
				app.Render(s)
				for y := 0; y < size.height; y++ {
					for x := 0; x < size.width; x++ {
						st := s.Cell(x, y).Style
						if st.Fg != ColorDefault || st.Bg != ColorDefault {
							t.Fatalf("no-color golden has color at %d,%d: %#v", x, y, st)
						}
					}
				}
				writeGoldenFixture(t, "phase4_"+size.name+"_"+scenario+"_nocolor.golden", s.Golden())
			})
		}
	}
}

func TestFooterFits80ColumnsAndTruncationRules(t *testing.T) {
	for _, scenario := range goldenScenarioNames() {
		app := buildRichGoldenApp(80, 24, DefaultTheme(), scenario)
		s, text := renderText(app, 80, 24)
		lines := strings.Split(text, "\n")
		if len(lines) == 0 {
			t.Fatal("no rendered lines")
		}
		if (app.picker != nil && app.picker.IsOpen()) || app.containerOpen {
			_ = s
			continue
		}
		footer := strings.TrimRight(lines[len(lines)-1], " ")
		if displayWidth(footer) > 80 {
			t.Fatalf("footer overflows 80 columns (%d): %q", displayWidth(footer), footer)
		}
		for _, want := range []string{"? help", "q quit"} {
			if !strings.Contains(footer, want) {
				t.Fatalf("footer missing %q: %q", want, footer)
			}
		}
		if app.Lens() == collector.ViewProcesses {
			// Return to list focus before opening the help overlay.
			for app.focus == focusDetail {
				pressKey(app, KeyEsc)
			}
			pressRune(app, '?')
			_, help := renderText(app, 80, 24)
			for _, want := range []string{"Proxy", "Container", "helper", "Refresh"} {
				if !strings.Contains(help, want) {
					t.Fatalf("help overlay missing moved shortcut %q:\n%s", want, help)
				}
			}
		}
		_ = s
	}

	// Narrow widths truncate without overflowing or panicking.
	for _, width := range []int{40, 60, 80, 109, 110, 160} {
		for _, scenario := range goldenScenarioNames() {
			height := 24
			if width >= 110 {
				height = 40
			}
			app := buildRichGoldenApp(width, height, DefaultTheme(), scenario)
			s := NewSurface(width, height)
			app.Render(s)
			for y := 0; y < height; y++ {
				row := s.RowText(y)
				if displayWidth(row) > width {
					t.Fatalf("width %d %s row %d overflowed: %d", width, scenario, y, displayWidth(row))
				}
			}
		}
	}
}
