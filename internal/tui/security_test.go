package tui

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

func assertNoForbiddenSentinels(t *testing.T, label, text string, forbidden ...string) {
	t.Helper()
	for _, secret := range forbidden {
		if strings.Contains(text, secret) {
			t.Fatalf("%s leaked sentinel %q:\n%s", label, secret, text)
		}
	}
}

func assertAllCellsSafe(t *testing.T, s *Surface, label string) {
	t.Helper()
	w, h := s.Size()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := s.Cell(x, y)
			assertSafeDisplay(t, c.Text)
			if strings.ContainsAny(c.Text, "\x1b\r\n") {
				t.Fatalf("%s rendered raw control in cell (%d,%d): %q", label, x, y, c.Text)
			}
		}
	}
}

func TestSecuritySentinelSecretsAndControlsNeverLeakInRenderedCells(t *testing.T) {
	const (
		argvSecret   = "ARGV_SENTINEL_9f3a7c"
		proxyUser    = "PROXYUSER_SENTINEL_4b2e"
		proxyPass    = "PROXYPASS_SENTINEL_8d1c"
		querySecret  = "QUERYSECRET_SENTINEL_e6a0"
		envSecret    = "ENV_SENTINEL_1c7f"
		invalidProxy = "INVALIDPROXY_SENTINEL_55aa"
	)
	control := "\x1b[2J\x1b]52;c;c2VjcmV0\x07\u009b31m\u202e\u2066\n\r\t\xff"
	containerID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	p1 := testProc(701, 0, "worker"+control, "www", 12, 64<<20, 4<<20, "worker", "--token="+argvSecret, control)
	p1.ContainerID = containerID
	p1.Exe = measured("/usr/bin/worker" + control)
	p2 := testProc(702, 0, "second", "www", 1, 8<<20, 0, "second")

	container := model.Container{
		ID: containerID, Name: "web" + control, Image: "img" + control,
		State: "running", DataState: model.Measured, StartedAt: testTime,
		HostPID: 701, NetworkMode: "bridge",
		Labels: map[string]string{
			"com.example.escape": control,
			"com.example.bidi":   "\u202e\u2066",
		},
		Ports: []model.ContainerPortBinding{{
			HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 8080, ContainerPort: 80, Transport: model.TransportTCP,
		}},
	}
	sockID := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "0.0.0.0:0", 10)

	proxyEnv := model.ProxyEnvReading{
		State: model.Measured, ObservedAt: testTime,
		Settings: []model.ProxySetting{
			{Key: "HTTP_PROXY", Display: "http://" + proxyUser + ":" + proxyPass + "@proxy.local:3128/?token=" + querySecret, State: model.Measured},
			{Key: "HTTPS_PROXY", Display: "not a url " + invalidProxy, State: model.Measured},
			{Key: "NO_PROXY", Display: "internal@" + envSecret, State: model.Measured},
		},
	}
	clock := newMutableClock(testTime)
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	launcher.CaptureEvents = []capture.Event{{Summary: &capture.CaptureSummary{
		Reason:       capture.ReasonCompleted,
		Message:      "provider " + control,
		Provider:     "fake",
		ByteScope:    capture.ByteScopeSocketAppBytes,
		StartedAt:    testTime,
		EndedAt:      testTime.Add(time.Second),
		Duration:     time.Second,
		Observations: 0,
	}}}
	app := NewApp(AppOptions{
		Width: 120, Height: 40, Theme: DefaultTheme(), Now: clock.Now, Hostname: "debian13",
		InitialSnapshot: ptrSnapshot(testSnapshot(p1, p2)),
		InitialProxyEnv: &proxyEnv,
		Launcher:        launcher,
	})
	injectSockets(app, model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, NetNSInode: 77,
		Sockets: []model.Socket{portSocket(sockID, model.SocketListen)}},
		model.OwnerMap{sockID: {p1.ID}},
		model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	injectContainers(app, model.ContainerSnapshot{State: model.Measured, ObservedAt: testTime,
		Engine:     model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
		Containers: []model.Container{container},
	}, nil)

	secrets := []string{proxyUser, proxyPass, querySecret, envSecret, invalidProxy}
	check := func(label string, surface *Surface, text string, allowArgv bool) {
		t.Helper()
		assertAllCellsSafe(t, surface, label)
		for _, line := range strings.Split(text, "\n") {
			assertSafeDisplay(t, line)
		}
		assertNoForbiddenSentinels(t, label, text, secrets...)
		if !allowArgv {
			assertNoForbiddenSentinels(t, label, text, argvSecret)
		}
	}

	// Processes list and detail tabs at all documented viewport sizes.
	for _, size := range [][2]int{{80, 24}, {120, 40}, {160, 50}} {
		s, text := renderText(app, size[0], size[1])
		check("process list", s, text, false)
		if size[0] >= wideLayoutMinCols && !strings.Contains(text, "Arguments hidden") {
			t.Fatalf("argv hidden hint missing:\n%s", text)
		}
		pressKey(app, KeyEnter)
		s, text = renderText(app, size[0], size[1])
		check("detail overview", s, text, false)
		if !strings.Contains(text, "Arguments hidden") {
			t.Fatalf("argv hidden hint missing in detail:\n%s", text)
		}
		for tab := 0; tab < detailTabCount; tab++ {
			s, text = renderText(app, size[0], size[1])
			check("detail tab", s, text, false)
			pressKey(app, KeyTab)
		}
		// Return to Overview and reveal argv; the sentinel is expected only on
		// the explicit reveal path, and controls stay inert.
		for app.detailTab != detailTabOverview {
			pressKey(app, KeyTab)
		}
		pressRune(app, 'v')
		s, text = renderText(app, size[0], size[1])
		check("revealed argv", s, text, true)
		if !strings.Contains(text, argvSecret) {
			t.Fatalf("explicit reveal did not show argv:\n%s", text)
		}
		pressRune(app, 'v')
		s, text = renderText(app, size[0], size[1])
		check("re-hidden argv", s, text, false)
		pressKey(app, KeyEsc)
	}

	// Proxy tab shows launch settings but never credentials or unrelated env.
	pressKey(app, KeyEnter)
	for app.detailTab != detailTabProxy {
		pressKey(app, KeyTab)
	}
	s, text := renderText(app, 160, 50)
	check("proxy tab", s, text, false)
	if !strings.Contains(text, "proxy.local:3128") {
		t.Fatalf("redacted proxy endpoint not shown:\n%s", text)
	}
	if !strings.Contains(strings.ToLower(text), "launch settings") {
		t.Fatalf("proxy launch settings label missing:\n%s", text)
	}
	pressKey(app, KeyEsc)

	// Selection change hides argv and never leaks secrets.
	pressKey(app, KeyDown)
	s, text = renderText(app, 120, 40)
	check("second selection", s, text, false)

	// Ports lens and container detail sanitize untrusted names/labels.
	pressRune(app, '1')
	pressKey(app, KeyHome)
	pressRune(app, '2')
	s, text = renderText(app, 160, 50)
	check("ports lens", s, text, false)
	pressRune(app, '1')
	pressKey(app, KeyHome)
	pressRune(app, 'C')
	if !app.ContainerDetailsOpen() {
		t.Fatal("C did not open container details")
	}
	s, text = renderText(app, 160, 50)
	check("container details", s, text, false)
	pressKey(app, KeyEsc)

	// Capture modal/config and provider result fields with injected controls.
	pressRune(app, 'c')
	s, text = renderText(app, 120, 40)
	check("capture config", s, text, false)
	pressKey(app, KeyEnter)
	stream, gen := activateStream(t, app)
	pumpCaptureUntilSummary(t, app, stream, gen)
	s, text = renderText(app, 120, 40)
	check("capture result", s, text, false)
	if !strings.Contains(text, `\x1b`) {
		t.Fatalf("escaped control sequence missing from capture provider message:\n%s", text)
	}
	pressRune(app, 'q')
}
