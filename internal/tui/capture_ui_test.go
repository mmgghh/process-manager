package tui

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

type hookCaptureDriver struct {
	launcher *access.FakeLauncher
	started  chan struct{}
	once     sync.Once
	events   chan capture.Event
	mu       sync.Mutex
	params   access.CaptureParams
}

func newHookCaptureLauncher(clock *mutableClock) *hookCaptureDriver {
	d := &hookCaptureDriver{
		launcher: access.NewFakeLauncher(access.FakeAllow),
		started:  make(chan struct{}),
		events:   make(chan capture.Event, 32),
	}
	d.launcher.Now = clock.Now
	d.launcher.CaptureHook = func(ctx context.Context, params access.CaptureParams, emit func(capture.Event) bool, stop <-chan struct{}) {
		d.mu.Lock()
		d.params = params
		d.mu.Unlock()
		d.once.Do(func() { close(d.started) })
		for {
			select {
			case ev := <-d.events:
				if !emit(ev) {
					return
				}
				if ev.Summary != nil {
					return
				}
			case <-stop:
				emit(capture.Event{Summary: &capture.CaptureSummary{
					Reason:    capture.ReasonCancelled,
					Message:   "capture stopped",
					Provider:  "fake",
					ByteScope: capture.ByteScopeSocketAppBytes,
					StartedAt: clock.Now(),
					EndedAt:   clock.Now(),
					Duration:  time.Second,
				}})
				return
			}
		}
	}
	return d
}

func (d *hookCaptureDriver) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-d.started:
	case <-time.After(2 * time.Second):
		t.Fatal("fake capture hook did not start")
	}
}

func (d *hookCaptureDriver) send(t *testing.T, ev capture.Event) {
	t.Helper()
	select {
	case d.events <- ev:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out sending fake capture event")
	}
}

func (d *hookCaptureDriver) captureParams() access.CaptureParams {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := d.params
	p.Protocols = append([]model.Transport(nil), p.Protocols...)
	return p
}

func captureObs(protocol model.Transport, local, remote string, sent, received uint64, at time.Time) capture.Event {
	return capture.Event{Observation: &capture.Observation{
		At:       at,
		Protocol: protocol,
		Local:    netip.MustParseAddrPort(local),
		Remote:   netip.MustParseAddrPort(remote),
		Sent:     sent,
		Received: received,
		Coverage: capture.CoverageObservedInScope,
	}}
}

func sumEvent(reason capture.CompletionReason, obs, flows uint64, cov capture.Coverage, msg string) capture.Event {
	return capture.Event{Summary: &capture.CaptureSummary{
		Reason:       reason,
		Message:      msg,
		Provider:     "fake",
		ByteScope:    capture.ByteScopeSocketAppBytes,
		StartedAt:    testTime,
		EndedAt:      testTime.Add(time.Second),
		Duration:     time.Second,
		Observations: obs,
		Flows:        flows,
		Coverage:     cov,
	}}
}

func activateStream(t *testing.T, app *App) (<-chan capture.Event, uint64) {
	t.Helper()
	stream, gen, ok := app.ActivateCaptureStream()
	if !ok {
		t.Fatalf("capture stream not available (phase=%v open=%v)", app.CapturePhase(), app.CaptureOpen())
	}
	return stream, gen
}

func pumpCaptureUntilSummary(t *testing.T, app *App, stream <-chan capture.Event, gen uint64) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for app.CaptureSummary() == nil {
		select {
		case ev, ok := <-stream:
			if !ok {
				app.Update(CaptureStreamEvent{Generation: gen, Closed: true})
				if app.CaptureSummary() == nil {
					t.Fatal("capture stream closed without summary")
				}
				return
			}
			app.Update(CaptureStreamEvent{Generation: gen, Event: ev})
			if ev.Summary != nil {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for capture summary (phase=%v)", app.CapturePhase())
		}
	}
}

func pumpOneCaptureEvent(t *testing.T, app *App, stream <-chan capture.Event, gen uint64) capture.Event {
	t.Helper()
	select {
	case ev, ok := <-stream:
		if !ok {
			app.Update(CaptureStreamEvent{Generation: gen, Closed: true})
			t.Fatal("capture stream closed unexpectedly")
		}
		app.Update(CaptureStreamEvent{Generation: gen, Event: ev})
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for capture event")
		return capture.Event{}
	}
}

func newCaptureTestApp(t *testing.T, clock *mutableClock, launcher access.Launcher, width, height int, procs ...model.Process) *App {
	t.Helper()
	if len(procs) == 0 {
		procs = []model.Process{processForTest(101, "nginx")}
	}
	snap := testSnapshot(procs...)
	return NewApp(AppOptions{
		Width:           width,
		Height:          height,
		Theme:           DefaultTheme(),
		Now:             clock.Now,
		Hostname:        "debian13",
		InitialSnapshot: &snap,
		Launcher:        launcher,
	})
}

func TestCaptureDefaultsTenSecondsAndPrefillsCurrentTarget(t *testing.T) {
	clock := newMutableClock(testTime)
	driver := newHookCaptureLauncher(clock)
	proc := processForTest(101, "nginx")
	app := newCaptureTestApp(t, clock, driver.launcher, 80, 24, proc)
	pressRune(app, 'c')
	if !app.CaptureOpen() || app.CapturePhase() != CaptureConfig {
		t.Fatalf("c did not open capture config: open=%v phase=%v", app.CaptureOpen(), app.CapturePhase())
	}
	for _, size := range [][2]int{{80, 24}, {120, 40}} {
		_, text := renderText(app, size[0], size[1])
		lower := strings.ToLower(text)
		for _, want := range []string{
			"nginx", "101", "process", "10s", "socket_app_bytes", "[x] tcp", "[x] udp",
			"remote address", "remote port", "metadata", "no packet payload", "1-60",
		} {
			if !strings.Contains(lower, want) {
				t.Fatalf("%dx%d capture modal missing %q:\n%s", size[0], size[1], want, text)
			}
		}
	}
	if state := app.CaptureState(); !state.TCP || !state.UDP || state.DurationText != "10" || state.Process != proc.ID {
		t.Fatalf("capture defaults/prefill wrong: %+v", state)
	}
	select {
	case <-driver.started:
		t.Fatal("opening modal started capture before explicit start")
	default:
	}
}

func TestCaptureRequiresExplicitStart(t *testing.T) {
	clock := newMutableClock(testTime)
	driver := newHookCaptureLauncher(clock)
	app := newCaptureTestApp(t, clock, driver.launcher, 120, 40, processForTest(101, "nginx"))
	pressRune(app, 'c')
	select {
	case <-driver.started:
		t.Fatal("capture started without explicit Start action")
	default:
	}
	if app.CapturePhase() != CaptureConfig {
		t.Fatalf("phase before start = %v, want config", app.CapturePhase())
	}
	effects := pressKey(app, KeyEnter)
	if !hasEffect[CaptureStartEffect](effects) {
		t.Fatalf("Enter on Start did not start capture: %#v", effects)
	}
	driver.waitStarted(t)
	if app.CapturePhase() != CaptureRunning {
		t.Fatalf("phase after start = %v, want running", app.CapturePhase())
	}
	_, gen := activateStream(t, app)
	if gen == 0 {
		t.Fatal("capture generation is zero")
	}
}

func TestCaptureEarlyStopShowsCancelledSummary(t *testing.T) {
	clock := newMutableClock(testTime)
	driver := newHookCaptureLauncher(clock)
	app := newCaptureTestApp(t, clock, driver.launcher, 120, 40, processForTest(101, "nginx"))
	pressRune(app, 'c')
	effects := pressKey(app, KeyEnter)
	if !hasEffect[CaptureStartEffect](effects) {
		t.Fatalf("start effect missing: %#v", effects)
	}
	driver.waitStarted(t)
	stream, gen := activateStream(t, app)
	driver.send(t, captureObs(model.TransportTCP, "127.0.0.1:8080", "127.0.0.1:40000", 100, 200, testTime))
	pumpOneCaptureEvent(t, app, stream, gen)
	_, text := renderText(app, 120, 40)
	for _, want := range []string{"running", "socket_app_bytes", "127.0.0.1:8080", "127.0.0.1:40000", "observed_in_scope"} {
		if !strings.Contains(text, want) {
			t.Fatalf("running capture view missing %q:\n%s", want, text)
		}
	}
	// Esc while running asks before stopping instead of closing immediately.
	pressKey(app, KeyEsc)
	_, promptText := renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(promptText), "stop capture") || !app.CaptureOpen() {
		t.Fatalf("Esc did not ask before stopping:\n%s", promptText)
	}
	client := app.capture.Client
	pressRune(app, 'x')
	pumpCaptureUntilSummary(t, app, stream, gen)
	summary := app.CaptureSummary()
	if summary == nil || summary.Reason != capture.ReasonCancelled {
		t.Fatalf("summary = %+v, want cancelled", summary)
	}
	assertClientClosed(t, client)
	_, text = renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(text), "cancelled") || !strings.Contains(strings.ToLower(text), "stopped early") {
		t.Fatalf("cancelled summary not rendered:\n%s", text)
	}
	if strings.Contains(strings.ToLower(text), "zero traffic") {
		t.Fatalf("cancelled capture rendered as zero traffic:\n%s", text)
	}
}

func TestCaptureTimeoutShowsExpiredSummary(t *testing.T) {
	clock := newMutableClock(testTime)
	driver := newHookCaptureLauncher(clock)
	app := newCaptureTestApp(t, clock, driver.launcher, 120, 40, processForTest(101, "nginx"))
	pressRune(app, 'c')
	pressKey(app, KeyEnter)
	driver.waitStarted(t)
	stream, gen := activateStream(t, app)
	// Countdown and scope are visible while running.
	_, runningText := renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(runningText), "remaining") || !strings.Contains(runningText, "10s") {
		t.Fatalf("running countdown not rendered:\n%s", runningText)
	}
	driver.send(t, sumEvent(capture.ReasonExpired, 0, 0, capture.Coverage{}, "capture duration elapsed"))
	pumpCaptureUntilSummary(t, app, stream, gen)
	summary := app.CaptureSummary()
	if summary == nil || summary.Reason != capture.ReasonExpired {
		t.Fatalf("summary = %+v, want expired", summary)
	}
	_, text := renderText(app, 120, 40)
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "expired") || !strings.Contains(lower, "duration") {
		t.Fatalf("expired summary not rendered:\n%s", text)
	}
	if strings.Contains(lower, "zero traffic") {
		t.Fatalf("expired empty capture rendered as zero traffic:\n%s", text)
	}
	if app.capture.Client != nil {
		t.Fatal("capture client not released after expiry")
	}
}

func TestCloseOrQuitDuringCaptureReleasesSession(t *testing.T) {
	clock := newMutableClock(testTime)
	driver := newHookCaptureLauncher(clock)
	app := newCaptureTestApp(t, clock, driver.launcher, 120, 40, processForTest(101, "nginx"))
	pressRune(app, 'c')
	pressKey(app, KeyEnter)
	driver.waitStarted(t)
	_, _ = activateStream(t, app)
	client := app.capture.Client
	if client == nil {
		t.Fatal("no capture client")
	}
	effects := pressRune(app, 'q')
	if !hasEffect[QuitEffect](effects) {
		t.Fatalf("q did not quit during capture: %#v", effects)
	}
	assertClientClosed(t, client)
	if app.capture.Client != nil {
		t.Fatal("capture session client retained after quit")
	}
	if app.CaptureOpen() {
		t.Fatal("capture view remained open after quit")
	}
	if app.CaptureRetained() != nil {
		t.Fatal("capture results retained after app exit")
	}
	// A running capture can also be closed on app Close().
	clock2 := newMutableClock(testTime)
	driver2 := newHookCaptureLauncher(clock2)
	app2 := newCaptureTestApp(t, clock2, driver2.launcher, 120, 40, processForTest(101, "nginx"))
	pressRune(app2, 'c')
	pressKey(app2, KeyEnter)
	driver2.waitStarted(t)
	_, _ = activateStream(t, app2)
	client2 := app2.capture.Client
	app2.Close()
	assertClientClosed(t, client2)
}

func TestCaptureRenderEscapesProviderFields(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "evil\x1b[2Jnginx")
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	evil := "\x1b[2J\u202e\nlabel\x07"
	launcher.CaptureEvents = []capture.Event{sumEvent(capture.ReasonCompleted, 0, 0, capture.Coverage{}, evil)}
	app := newCaptureTestApp(t, clock, launcher, 120, 40, proc)
	pressRune(app, 'c')
	// Modal sanitizes the process-supplied name.
	surface, text := renderText(app, 120, 40)
	for _, line := range strings.Split(text, "\n") {
		assertSafeDisplay(t, line)
	}
	if strings.Contains(text, "\x1b") || strings.Contains(text, "\u202e") || strings.Contains(text, "\x07") {
		t.Fatalf("raw control bytes in capture modal:\n%q", text)
	}
	_ = surface
	pressKey(app, KeyEnter)
	stream, gen := activateStream(t, app)
	pumpCaptureUntilSummary(t, app, stream, gen)
	surface, text = renderText(app, 120, 40)
	for _, line := range strings.Split(text, "\n") {
		assertSafeDisplay(t, line)
	}
	for y := 0; y < 40; y++ {
		for x := 0; x < 120; x++ {
			assertSafeDisplay(t, surface.Cell(x, y).Text)
		}
	}
	if strings.Contains(text, "\x1b") || strings.Contains(text, "\u202e") || strings.Contains(text, "\x07") {
		t.Fatalf("raw provider text escaped to terminal:\n%q", text)
	}
	if !strings.Contains(text, `\x1b`) && !strings.Contains(text, `\u202e`) {
		t.Fatalf("escaped provider text missing:\n%s", text)
	}
}

func TestCaptureShowsZeroTrafficOnlyForCleanCompletion(t *testing.T) {
	clock := newMutableClock(testTime)
	// Clean completion with no observations shows zero traffic.
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	app := newCaptureTestApp(t, clock, launcher, 120, 40, processForTest(101, "nginx"))
	pressRune(app, 'c')
	pressKey(app, KeyEnter)
	stream, gen := activateStream(t, app)
	pumpCaptureUntilSummary(t, app, stream, gen)
	_, text := renderText(app, 120, 40)
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "zero traffic") || !strings.Contains(lower, "clean") {
		t.Fatalf("clean empty completion did not show zero traffic:\n%s", text)
	}
	if !strings.Contains(lower, "observed 0") || !strings.Contains(lower, "dropped 0") {
		t.Fatalf("clean coverage missing:\n%s", text)
	}

	// Cancelled, timed out, and failed captures never claim zero traffic.
	for _, reason := range []capture.CompletionReason{capture.ReasonCancelled, capture.ReasonExpired, capture.ReasonProviderError, capture.ReasonProviderUnavailable, capture.ReasonTargetExited} {
		t.Run(string(reason), func(t *testing.T) {
			cl := newMutableClock(testTime)
			l := access.NewFakeLauncher(access.FakeAllow)
			l.Now = cl.Now
			l.CaptureEvents = []capture.Event{sumEvent(reason, 0, 0, capture.Coverage{}, "no observations")}
			a := newCaptureTestApp(t, cl, l, 120, 40, processForTest(101, "nginx"))
			pressRune(a, 'c')
			pressKey(a, KeyEnter)
			st, g := activateStream(t, a)
			pumpCaptureUntilSummary(t, a, st, g)
			_, txt := renderText(a, 120, 40)
			lo := strings.ToLower(txt)
			if strings.Contains(lo, "zero traffic") {
				t.Fatalf("%s rendered as zero traffic:\n%s", reason, txt)
			}
			if !strings.Contains(lo, strings.ToLower(string(reason))) && !strings.Contains(lo, "provider") {
				t.Fatalf("%s summary missing reason:\n%s", reason, txt)
			}
		})
	}
}

func TestMissingToolIsNotShownAsEmptyCapture(t *testing.T) {
	clock := newMutableClock(testTime)
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	launcher.CaptureCapabilities = &capture.Capabilities{
		Available: false,
		Provider:  "bpftrace",
		ByteScope: capture.ByteScopeSocketAppBytes,
		Reasons:   []model.Reading[string]{{State: model.Unavailable, Reason: "missing executable"}},
	}
	app := newCaptureTestApp(t, clock, launcher, 120, 40, processForTest(101, "nginx"))
	pressRune(app, 'c')
	effects := pressKey(app, KeyEnter)
	if hasEffect[CaptureStartEffect](effects) {
		t.Fatalf("unavailable provider still started capture stream: %#v", effects)
	}
	if app.CapturePhase() != CaptureUnavailable {
		t.Fatalf("phase = %v, want unavailable", app.CapturePhase())
	}
	if app.CaptureSummary() != nil {
		t.Fatalf("unavailable capture has synthetic summary: %+v", app.CaptureSummary())
	}
	_, text := renderText(app, 120, 40)
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "capture unavailable") || !strings.Contains(lower, "missing executable") {
		t.Fatalf("missing tool unavailable state not shown:\n%s", text)
	}
	for _, forbidden := range []string{"zero traffic", "no matching observations", "observed 1", "flows 0"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("missing tool rendered as empty capture (%q):\n%s", forbidden, text)
		}
	}
}

func TestDroppedObservationsAreSurfaced(t *testing.T) {
	clock := newMutableClock(testTime)
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	launcher.CaptureEvents = []capture.Event{
		captureObs(model.TransportTCP, "127.0.0.1:8080", "127.0.0.1:40000", 300, 500, testTime),
		{Coverage: &capture.Coverage{ObservedInScope: 1, Dropped: 12345}},
		sumEvent(capture.ReasonCompleted, 1, 1, capture.Coverage{ObservedInScope: 1, Dropped: 12345}, ""),
	}
	app := newCaptureTestApp(t, clock, launcher, 120, 40, processForTest(101, "nginx"))
	pressRune(app, 'c')
	pressKey(app, KeyEnter)
	stream, gen := activateStream(t, app)
	pumpCaptureUntilSummary(t, app, stream, gen)
	_, text := renderText(app, 120, 40)
	lower := strings.ToLower(text)
	for _, want := range []string{"dropped", "12345", "127.0.0.1:8080", "127.0.0.1:40000", "observed_in_scope", "completed"} {
		if !strings.Contains(lower, strings.ToLower(want)) {
			t.Fatalf("dropped capture view missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(lower, "zero traffic") {
		t.Fatalf("dropped capture rendered as zero traffic:\n%s", text)
	}
	if !strings.Contains(lower, "coverage is incomplete") {
		t.Fatalf("dropped coverage warning missing:\n%s", text)
	}
}

type recordingLauncher struct {
	inner access.Launcher
	mu    sync.Mutex
	reqs  []access.ScopeRequest
}

func (r *recordingLauncher) Open(ctx context.Context, req access.ScopeRequest, suspend access.SuspendFunc) (*access.Client, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	return r.inner.Open(ctx, req, suspend)
}

func (r *recordingLauncher) requests() []access.ScopeRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]access.ScopeRequest, len(r.reqs))
	copy(out, r.reqs)
	return out
}

func TestContainerCaptureRequiresItsOwnScope(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "web")
	cid := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	proc.ContainerID = cid
	container := model.Container{
		ID: cid, Name: "web-api", Image: "app:1", State: "running", DataState: model.Measured,
		StartedAt: time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC),
		HostPID:   proc.ID.PID, NetworkMode: "bridge", CgroupID: 8812, NetNSInode: 4026532628,
	}
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	rec := &recordingLauncher{inner: launcher}
	app := newCaptureTestApp(t, clock, rec, 140, 45, proc)
	injectContainers(app, model.ContainerSnapshot{
		State: model.Measured, ObservedAt: testTime,
		Engine:     model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
		Containers: []model.Container{container},
	}, nil)
	app.OpenContainer(cid)
	pressRune(app, 'c')
	if app.CaptureState().TargetKind != CaptureKindContainer {
		t.Fatalf("capture target kind = %v, want container", app.CaptureState().TargetKind)
	}
	_, text := renderText(app, 140, 45)
	if !strings.Contains(text, "web-api") || !strings.Contains(text, "container") {
		t.Fatalf("container capture modal missing target:\n%s", text)
	}
	pressKey(app, KeyEnter)
	reqs := rec.requests()
	if len(reqs) != 1 {
		t.Fatalf("launcher requests = %d, want 1", len(reqs))
	}
	if reqs[0].Kind != access.ScopeContainer || reqs[0].Container == nil || reqs[0].Container.ContainerID != cid || reqs[0].Process != nil || reqs[0].Port != nil {
		t.Fatalf("container capture scope request = %+v", reqs[0])
	}
	stream, gen := activateStream(t, app)
	pumpCaptureUntilSummary(t, app, stream, gen)
	if app.CaptureSummary() == nil || app.CaptureSummary().Reason != capture.ReasonCompleted {
		t.Fatalf("container capture summary = %+v", app.CaptureSummary())
	}

	// Incomplete container metadata is rejected and never falls back to process scope.
	t.Run("incomplete container scope rejected", func(t *testing.T) {
		cl := newMutableClock(testTime)
		p := processForTest(101, "web")
		p.ContainerID = cid
		bad := container
		bad.CgroupID = 0
		bad.NetNSInode = 0
		l := access.NewFakeLauncher(access.FakeAllow)
		l.Now = cl.Now
		r := &recordingLauncher{inner: l}
		a := newCaptureTestApp(t, cl, r, 120, 40, p)
		injectContainers(a, model.ContainerSnapshot{
			State: model.Measured, ObservedAt: testTime,
			Engine:     model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless},
			Containers: []model.Container{bad},
		}, nil)
		a.OpenContainer(cid)
		pressRune(a, 'c')
		pressKey(a, KeyEnter)
		if len(r.requests()) != 0 {
			t.Fatalf("invalid container scope opened session: %+v", r.requests())
		}
		if a.CapturePhase() != CaptureConfig {
			t.Fatalf("phase = %v, want config with error", a.CapturePhase())
		}
		st := a.CaptureState()
		if !strings.Contains(strings.ToLower(st.Error), "container capture requires its own") {
			t.Fatalf("error = %q", st.Error)
		}
		_, txt := renderText(a, 120, 40)
		if !strings.Contains(strings.ToLower(txt), "own complete container scope") {
			t.Fatalf("container scope error not rendered:\n%s", txt)
		}
	})
}
