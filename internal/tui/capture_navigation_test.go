package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

func containerFixtureForCapture(clockTime time.Time, proc model.Process, id, name string) model.Container {
	return model.Container{
		ID: id, Name: name, Image: "app:1", State: "running", DataState: model.Measured,
		StartedAt: clockTime.Add(-time.Hour), HostPID: proc.ID.PID, NetworkMode: "bridge",
		CgroupID: 8812, NetNSInode: 4026532628,
	}
}

func TestCaptureModalKeyboardNavigationAndValidation(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "web")
	proc.ContainerID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	alpha := containerFixtureForCapture(clock.Now(), proc, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "alpha-web")
	betaID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	beta := containerFixtureForCapture(clock.Now(), proc, betaID, "beta-db")
	driver := newHookCaptureLauncher(clock)
	rec := &recordingLauncher{inner: driver.launcher}
	app := newCaptureTestApp(t, clock, rec, 120, 40, proc)
	injectContainers(app, model.ContainerSnapshot{
		State: model.Measured, ObservedAt: testTime,
		Engine:     model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
		Containers: []model.Container{alpha, beta},
	}, nil)

	pressRune(app, 'c')
	if app.capture.Field != captureFieldStart || app.capture.TargetKind != CaptureKindProcess {
		t.Fatalf("initial modal field/kind = %d/%v", app.capture.Field, app.capture.TargetKind)
	}
	// Tab from Start wraps to target kind, Right cycles process -> port -> container.
	pressKey(app, KeyTab)
	if app.capture.Field != captureFieldKind {
		t.Fatalf("field after Tab = %d, want kind", app.capture.Field)
	}
	pressKey(app, KeyRight)
	if app.capture.TargetKind != CaptureKindPort {
		t.Fatalf("kind after Right = %v, want port", app.capture.TargetKind)
	}
	pressKey(app, KeyRight)
	if app.capture.TargetKind != CaptureKindContainer {
		t.Fatalf("kind after second Right = %v, want container", app.capture.TargetKind)
	}
	// Tab to container search; type to filter searchable container picker.
	pressKey(app, KeyTab)
	if app.capture.Field != captureFieldContainer {
		t.Fatalf("field after Tab = %d, want container", app.capture.Field)
	}
	for _, ev := range runeEvents("beta") {
		app.Update(ev)
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "beta-db") || strings.Contains(text, "alpha-web") {
		t.Fatalf("container picker filter wrong:\n%s", text)
	}
	pressKey(app, KeyEnter)
	if app.capture.Container.ContainerID != betaID {
		t.Fatalf("selected container = %q, want beta", app.capture.Container.ContainerID)
	}
	if app.capture.Field != captureFieldTCP {
		t.Fatalf("field after container select = %d, want TCP", app.capture.Field)
	}
	// Toggle TCP off then back on; leave UDP on.
	pressRune(app, ' ')
	if app.capture.TCP {
		t.Fatal("space did not toggle TCP off")
	}
	pressRune(app, ' ')
	if !app.capture.TCP {
		t.Fatal("space did not toggle TCP back on")
	}
	pressKey(app, KeyTab)
	if app.capture.Field != captureFieldUDP {
		t.Fatalf("field = %d, want UDP", app.capture.Field)
	}
	pressKey(app, KeyTab)
	for _, ev := range runeEvents("127.0.0.1") {
		app.Update(ev)
	}
	pressKey(app, KeyTab)
	for _, ev := range runeEvents("40000") {
		app.Update(ev)
	}
	pressKey(app, KeyTab)
	if app.capture.Field != captureFieldDuration {
		t.Fatalf("field = %d, want duration", app.capture.Field)
	}
	pressKey(app, KeyBackspace)
	pressKey(app, KeyBackspace)
	pressRune(app, '0')
	pressKey(app, KeyTab)
	pressKey(app, KeyEnter)
	if app.CapturePhase() != CaptureConfig {
		t.Fatalf("zero duration started capture: phase=%v", app.CapturePhase())
	}
	if !strings.Contains(strings.ToLower(app.CaptureState().Error), "duration must be 1-60") {
		t.Fatalf("duration error = %q", app.CaptureState().Error)
	}
	if len(rec.requests()) != 0 {
		t.Fatalf("invalid config opened helper: %+v", rec.requests())
	}
	// Fix duration to 1 and start explicitly.
	pressKey(app, KeyBacktab)
	pressKey(app, KeyBackspace)
	pressRune(app, '1')
	pressKey(app, KeyTab)
	effects := pressKey(app, KeyEnter)
	if !hasEffect[CaptureStartEffect](effects) {
		t.Fatalf("valid config did not start capture: %#v effects=%v", app.CaptureState(), effects)
	}
	driver.waitStarted(t)
	reqs := rec.requests()
	if len(reqs) != 1 || reqs[0].Kind != access.ScopeContainer || reqs[0].Container == nil || reqs[0].Container.ContainerID != betaID {
		t.Fatalf("capture scope request = %+v", reqs)
	}
	params := driver.captureParams()
	if params.Duration != time.Second || params.RemoteAddr != "127.0.0.1" || params.RemotePort != 40000 || len(params.Protocols) != 2 {
		t.Fatalf("capture params = %+v", params)
	}
	if state := app.CaptureState(); state.TargetKind != CaptureKindContainer || state.Duration != time.Second || !strings.Contains(state.ContainerLabel, "beta-db") {
		t.Fatalf("capture state = %+v", state)
	}
	app.Close()

	// Esc cancels configuration without opening a helper session.
	cl := newMutableClock(testTime)
	l := access.NewFakeLauncher(access.FakeAllow)
	l.Now = cl.Now
	rec2 := &recordingLauncher{inner: l}
	app2 := newCaptureTestApp(t, cl, rec2, 80, 24, processForTest(101, "nginx"))
	pressRune(app2, 'c')
	pressKey(app2, KeyEsc)
	if app2.CaptureOpen() {
		t.Fatal("Esc did not close capture config")
	}
	if len(rec2.requests()) != 0 {
		t.Fatal("cancelled config opened helper")
	}
}

func TestCaptureResultsRetainedAndNotMixedWithLivePolling(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	events := []capture.Event{
		captureObs(model.TransportTCP, "127.0.0.1:8080", "127.0.0.1:40001", 100, 200, testTime),
		captureObs(model.TransportTCP, "127.0.0.1:8080", "127.0.0.1:40002", 300, 400, testTime.Add(time.Millisecond)),
		captureObs(model.TransportUDP, "127.0.0.1:5353", "127.0.0.1:40003", 50, 60, testTime.Add(2*time.Millisecond)),
	}
	events = append(events, sumEvent(capture.ReasonCompleted, 3, 3, capture.Coverage{ObservedInScope: 3}, ""))
	launcher.CaptureEvents = events
	app := newCaptureTestApp(t, clock, launcher, 120, 40, proc)
	beforeIDs := append([]model.ProcessID(nil), app.VisibleIDs()...)
	beforeSnap := len(app.snapshot.Processes)
	pressRune(app, 'c')
	pressKey(app, KeyEnter)
	stream, gen := activateStream(t, app)
	pumpCaptureUntilSummary(t, app, stream, gen)
	// Results are sorted by total bytes desc (700 TCP first, then 450 UDP).
	flows := app.CaptureFlows()
	if len(flows) != 3 {
		t.Fatalf("retained flows = %d, want 3", len(flows))
	}
	if flows[0].Sent+flows[0].Received != 700 || flows[1].Sent+flows[1].Received != 300 {
		t.Fatalf("flow sort order wrong: %+v", flows)
	}
	// Rendered flow table fits 80x24 and 120x40 and shows required columns.
	for _, size := range [][2]int{{80, 24}, {120, 40}} {
		surface, text := renderText(app, size[0], size[1])
		lower := strings.ToLower(text)
		for _, want := range []string{"first", "last", "proto", "local", "remote", "sent", "recv", "attribution", "observed_in_scope", "socket_app_bytes"} {
			if !strings.Contains(lower, want) {
				t.Fatalf("%dx%d capture results missing %q:\n%s", size[0], size[1], want, text)
			}
		}
		for y := 0; y < size[1]; y++ {
			if displayWidth(surface.RowText(y)) > size[0] {
				t.Fatalf("%dx%d row %d overflowed", size[0], size[1], y)
			}
		}
	}
	// Capture results never mix into the live process polling state.
	if len(app.snapshot.Processes) != beforeSnap {
		t.Fatalf("capture mutated live snapshot: %d -> %d", beforeSnap, len(app.snapshot.Processes))
	}
	if len(app.VisibleIDs()) != len(beforeIDs) || app.VisibleIDs()[0] != beforeIDs[0] {
		t.Fatalf("capture mutated live rows: %v -> %v", beforeIDs, app.VisibleIDs())
	}
	if len(app.SocketsSnapshot().Sockets) != 0 {
		t.Fatalf("capture observations leaked into live sockets: %+v", app.SocketsSnapshot())
	}
	// Scrolling a large virtualized flow list works.
	scroll := app.CaptureState()
	scroll.Scroll = 99
	pressKey(app, KeyEnd)
	if app.CaptureState().Scroll < 0 {
		t.Fatal("capture scroll negative")
	}
	// Esc closes the result overlay and retains results in memory.
	pressKey(app, KeyEsc)
	if app.CaptureOpen() {
		t.Fatal("Esc did not close capture results")
	}
	if retained := app.CaptureRetained(); retained == nil || retained.Summary.Reason != capture.ReasonCompleted || len(retained.Flows) != 3 {
		t.Fatalf("results not retained after Esc: %+v", retained)
	}
	// Clear discards retained results; app exit also clears them.
	app.ClearCaptureResults()
	if app.CaptureRetained() != nil {
		t.Fatal("ClearCaptureResults did not clear retained results")
	}
}

func TestCaptureResultsRetainedUntilAppExit(t *testing.T) {
	clock := newMutableClock(testTime)
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	launcher.CaptureEvents = []capture.Event{
		captureObs(model.TransportTCP, "[::1]:8080", "[::1]:40000", 10, 20, testTime),
		sumEvent(capture.ReasonCompleted, 1, 1, capture.Coverage{ObservedInScope: 1}, ""),
	}
	app := newCaptureTestApp(t, clock, launcher, 80, 24, processForTest(101, "nginx"))
	pressRune(app, 'c')
	pressKey(app, KeyEnter)
	stream, gen := activateStream(t, app)
	pumpCaptureUntilSummary(t, app, stream, gen)
	pressKey(app, KeyEsc)
	if app.CaptureRetained() == nil {
		t.Fatal("results not retained")
	}
	app.Close()
	if app.CaptureRetained() != nil {
		t.Fatal("App.Close did not release retained results")
	}
}

func TestCaptureFlowListVirtualizedWithManyFlows(t *testing.T) {
	clock := newMutableClock(testTime)
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	var events []capture.Event
	for i := 0; i < 40; i++ {
		port := 41000 + i
		events = append(events, captureObs(model.TransportTCP, "127.0.0.1:8080", "127.0.0.1:"+itoa(port), uint64(100+i), uint64(200+i), testTime.Add(time.Duration(i)*time.Millisecond)))
	}
	events = append(events, sumEvent(capture.ReasonCompleted, 40, 40, capture.Coverage{ObservedInScope: 40}, ""))
	launcher.CaptureEvents = events
	app := newCaptureTestApp(t, clock, launcher, 80, 24, processForTest(101, "nginx"))
	pressRune(app, 'c')
	pressKey(app, KeyEnter)
	stream, gen := activateStream(t, app)
	pumpCaptureUntilSummary(t, app, stream, gen)
	if len(app.CaptureFlows()) != 40 {
		t.Fatalf("flows = %d, want 40", len(app.CaptureFlows()))
	}
	_, text := renderText(app, 80, 24)
	// Highest total bytes row is 239+339 and must appear; lower ones are
	// virtualized off-screen.
	if !strings.Contains(text, "127.0.0.1:41039") {
		t.Fatalf("top flow missing:\n%s", text)
	}
	if strings.Contains(text, "127.0.0.1:41000") {
		t.Fatalf("offscreen flow was not virtualized:\n%s", text)
	}
	pressKey(app, KeyPgDn)
	pressKey(app, KeyDown)
	_, scrolled := renderText(app, 80, 24)
	lowerScrolled := strings.ToLower(scrolled)
	if !strings.Contains(scrolled, "127.0.0.1:") || (!strings.Contains(lowerScrolled, "sent") && !strings.Contains(lowerScrolled, "recv")) {
		t.Fatalf("scroll render lost columns:\n%s", scrolled)
	}
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
