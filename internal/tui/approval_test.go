package tui

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/model"
)

type mutableClock struct {
	mu  sync.Mutex
	now time.Time
}

func newMutableClock(start time.Time) *mutableClock {
	return &mutableClock{now: start}
}

func (c *mutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *mutableClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

type methodCalls struct {
	mu     sync.Mutex
	counts map[string]int
}

func newMethodCalls() *methodCalls {
	return &methodCalls{counts: make(map[string]int)}
}

func (m *methodCalls) inc(method string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[method]++
}

func (m *methodCalls) get(method string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.counts[method]
}

type helperFakeConfig struct {
	clock          *mutableClock
	process        model.Process
	pss            uint64
	pssSwap        uint64
	threads        []model.Thread
	socketSnapshot *model.SocketSnapshot
	socketOwners   model.OwnerMap
	proxyEnv       *model.ProxyEnvReading
	containers     []model.Container
}

type countingLauncher struct {
	inner access.Launcher
	calls *methodCalls
}

func (c *countingLauncher) Open(ctx context.Context, req access.ScopeRequest, suspend access.SuspendFunc) (*access.Client, error) {
	c.calls.inc(access.MethodOpen)
	return c.inner.Open(ctx, req, suspend)
}

func newScriptedFakeLauncher(cfg helperFakeConfig) (access.Launcher, *methodCalls) {
	calls := newMethodCalls()
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = cfg.clock.Now
	launcher.ScriptFunc = func(ctx context.Context, method string, params json.RawMessage) (any, *access.RemoteError) {
		calls.inc(method)
		now := cfg.clock.Now()
		switch method {
		case access.MethodPing:
			return access.PingResult{Version: access.ProtocolVersion, HelperVersion: "fake"}, nil
		case access.MethodDetail:
			proc := cfg.process
			proc.ID = cfg.process.ID
			return model.ProcessDetail{
				State:      model.Measured,
				ObservedAt: now,
				Process:    proc,
				PSS:        model.Reading[uint64]{Value: cfg.pss, State: model.Measured, ObservedAt: now},
				PSSSwap:    model.Reading[uint64]{Value: cfg.pssSwap, State: model.Measured, ObservedAt: now},
				SmapsSwap:  model.Reading[uint64]{Value: 0, State: model.Measured, ObservedAt: now},
			}, nil
		case access.MethodThreads:
			threads := cfg.threads
			if threads == nil {
				threads = []model.Thread{{TID: cfg.process.ID.PID + 1, Name: "helper-thr", State: model.ProcessSleeping, CPU: measured(1.0)}}
			}
			return model.ThreadList{State: model.Measured, ObservedAt: now, Threads: threads}, nil
		case access.MethodSockets:
			snapshot := model.SocketSnapshot{State: model.Measured, ObservedAt: now}
			if cfg.socketSnapshot != nil {
				snapshot = *cfg.socketSnapshot
				if snapshot.ObservedAt.IsZero() {
					snapshot.ObservedAt = now
				}
			}
			owners := model.OwnerMap{}
			for id, list := range cfg.socketOwners {
				owners[id] = append([]model.ProcessID(nil), list...)
			}
			return access.SocketResult{Snapshot: snapshot, Owners: owners}, nil
		case access.MethodProxy:
			env := model.ProxyEnvReading{State: model.Measured, ObservedAt: now, Settings: []model.ProxySetting{{Key: "HTTP_PROXY", Display: "http://proxy.local:3128", State: model.Measured}}}
			if cfg.proxyEnv != nil {
				env = *cfg.proxyEnv
				if env.ObservedAt.IsZero() {
					env.ObservedAt = now
				}
			}
			return env, nil
		case access.MethodContainer:
			return model.ContainerSnapshot{State: model.Measured, ObservedAt: now, Containers: cfg.containers}, nil
		default:
			return nil, &access.RemoteError{Code: access.CodeInvalidParams, Message: "unsupported method"}
		}
	}
	return &countingLauncher{inner: launcher, calls: calls}, calls
}

func newApprovalTestApp(t *testing.T, width, height int, clock *mutableClock, launcher access.Launcher, procs ...model.Process) *App {
	t.Helper()
	if len(procs) == 0 {
		procs = []model.Process{testProc(101, 0, "nginx", "www", 5, 10<<20, 0, "nginx")}
	}
	snap := testSnapshot(procs...)
	app := NewApp(AppOptions{
		Width:           width,
		Height:          height,
		Theme:           DefaultTheme(),
		Now:             clock.Now,
		Hostname:        "debian13",
		InitialSnapshot: &snap,
		Launcher:        launcher,
	})
	return app
}

func processForTest(pid int, name string) model.Process {
	p := testProc(pid, 0, name, "www", 5, 10<<20, 0, name)
	p.ID = procID(pid)
	return p
}

func clickEnter(app *App) []Effect { return pressKey(app, KeyEnter) }

func assertClientClosed(t *testing.T, client *access.Client) {
	t.Helper()
	if client == nil {
		t.Fatal("nil client")
	}
	select {
	case <-client.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("helper client did not close")
	}
}

func TestApprovalShowsTargetScopeOperationsAndTTL(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher, calls := newScriptedFakeLauncher(helperFakeConfig{clock: clock, process: proc, pss: 42 << 20})
	suspends, resumes := 0, 0
	app := NewApp(AppOptions{
		Width: 80, Height: 24, Theme: DefaultTheme(), Now: clock.Now, Hostname: "debian13",
		InitialSnapshot: ptrSnapshot(testSnapshot(proc)), Launcher: launcher,
		Suspend: func() func() {
			suspends++
			return func() { resumes++ }
		},
	})
	pressRune(app, 'a')
	if opens := calls.get(access.MethodOpen); opens != 0 {
		t.Fatalf("a key opened helper session before confirmation: %d", opens)
	}
	for _, size := range [][2]int{{80, 24}, {120, 40}} {
		_, text := renderText(app, size[0], size[1])
		lower := strings.ToLower(text)
		for _, want := range []string{
			"nginx", "101", "process", "read-only", "metadata", "detail", "threads",
			"sockets", "proxy", "capture.start", "30m", "ttl", "no signals", "no payload", "no writes",
		} {
			if !strings.Contains(lower, strings.ToLower(want)) {
				t.Fatalf("%dx%d approval modal missing %q:\n%s", size[0], size[1], want, text)
			}
		}
	}
	clickEnter(app)
	if !app.SessionActive() {
		t.Fatal("approval did not create active session")
	}
	if suspends != 1 || resumes != 1 {
		t.Fatalf("suspend/resume calls = %d/%d, want 1/1", suspends, resumes)
	}
	grant, ok := app.SessionGrant()
	if !ok || grant.Kind != access.ScopeProcess || grant.Operations == nil || !grant.Allows(access.MethodDetail) {
		t.Fatalf("grant = %+v ok=%v", grant, ok)
	}
	if got := grant.ExpiresAt.Sub(clock.Now()); got != 30*time.Minute {
		t.Fatalf("grant TTL = %s, want 30m", got)
	}
	if calls.get(access.MethodOpen) != 1 {
		t.Fatalf("launcher opens = %d, want 1", calls.get(access.MethodOpen))
	}
}

func TestApprovalDeniedLeavesViewUnchanged(t *testing.T) {
	for _, mode := range []access.FakeMode{access.FakeDeny, access.FakeMissingHelper} {
		t.Run(string(mode), func(t *testing.T) {
			clock := newMutableClock(testTime)
			proc := processForTest(101, "nginx")
			launcher := access.NewFakeLauncher(mode)
			app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
			beforeIDs := app.VisibleIDs()
			beforeSelected := app.SelectedID()
			pressRune(app, 'a')
			clickEnter(app)
			if app.SessionActive() {
				t.Fatal("denied approval created a session")
			}
			if len(app.VisibleIDs()) != len(beforeIDs) || app.SelectedID() != beforeSelected {
				t.Fatalf("denied approval changed view: ids=%v selected=%v", app.VisibleIDs(), app.SelectedID())
			}
			_, text := renderText(app, 120, 40)
			lower := strings.ToLower(text)
			if !strings.Contains(lower, "approval failed") {
				t.Fatalf("denied approval error not shown:\n%s", text)
			}
			if !strings.Contains(lower, "install") && !strings.Contains(lower, "sudo") {
				t.Fatalf("denied approval missing concrete next step:\n%s", text)
			}
			pressKey(app, KeyEsc)
			_, after := renderText(app, 120, 40)
			if !strings.Contains(after, "nginx") || !strings.Contains(after, "101") {
				t.Fatalf("view changed after denied approval closed:\n%s", after)
			}
		})
	}
}

func TestApprovedProcessAutoRefreshesWhileViewActive(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	sockID := portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:8080", "0.0.0.0:0", 10)
	sockSnap := model.SocketSnapshot{State: model.Measured, ObservedAt: testTime, Sockets: []model.Socket{portSocket(sockID, model.SocketListen)}}
	cfg := helperFakeConfig{
		clock: clock, process: proc, pss: 42 << 20,
		socketSnapshot: &sockSnap,
		socketOwners:   model.OwnerMap{sockID: {proc.ID}},
	}
	launcher, calls := newScriptedFakeLauncher(cfg)
	app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
	pressRune(app, 'a')
	effects := clickEnter(app)
	if !hasEffect[SessionRefreshEffect](effects) {
		t.Fatalf("approval did not request initial helper refresh: %#v", effects)
	}
	if err := app.RefreshSession(context.Background()); err != nil {
		t.Fatalf("RefreshSession: %v", err)
	}
	if calls.get(access.MethodDetail) != 1 || calls.get(access.MethodThreads) != 1 || calls.get(access.MethodSockets) != 1 || calls.get(access.MethodProxy) != 1 {
		t.Fatalf("initial helper calls = detail:%d threads:%d sockets:%d proxy:%d",
			calls.get(access.MethodDetail), calls.get(access.MethodThreads), calls.get(access.MethodSockets), calls.get(access.MethodProxy))
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "PSS 42 MiB") {
		t.Fatalf("helper PSS not rendered:\n%s", text)
	}
	if !strings.Contains(strings.ToLower(text), "helper process session active") {
		t.Fatalf("session badge missing:\n%s", text)
	}
	// Threads and sockets tabs use the approved helper overlay.
	pressKey(app, KeyEnter)
	for app.detailTab != detailTabThreads {
		pressKey(app, KeyTab)
	}
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "helper-thr") {
		t.Fatalf("helper threads not rendered:\n%s", text)
	}
	// Tick after one second requests another automatic refresh.
	later := clock.Advance(1500 * time.Millisecond)
	effects = app.Update(TickEvent{Now: later})
	if !hasEffect[SessionRefreshEffect](effects) {
		t.Fatalf("active session did not auto-refresh on tick: %#v", effects)
	}
	if err := app.RefreshSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.get(access.MethodDetail) != 2 {
		t.Fatalf("detail calls after auto refresh = %d, want 2", calls.get(access.MethodDetail))
	}
}

func TestApprovalDoesNotSurviveNavigation(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher, calls := newScriptedFakeLauncher(helperFakeConfig{clock: clock, process: proc})
	app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
	pressRune(app, 'a')
	clickEnter(app)
	if !app.SessionActive() {
		t.Fatal("no active session")
	}
	client := app.session.client
	pressRune(app, '2')
	if app.SessionActive() || app.session != nil {
		t.Fatal("session survived navigation")
	}
	assertClientClosed(t, client)
	if !strings.Contains(app.SessionReason(), "navigation") {
		t.Fatalf("session reason = %q, want navigation", app.SessionReason())
	}
	// No automatic re-authentication on subsequent ticks.
	later := clock.Advance(2 * time.Second)
	effects := app.Update(TickEvent{Now: later})
	if hasEffect[SessionRefreshEffect](effects) || calls.get(access.MethodOpen) != 1 {
		t.Fatalf("unexpected auto re-auth: effects=%#v opens=%d", effects, calls.get(access.MethodOpen))
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "Restricted — press a") {
		t.Fatalf("restricted inline marker missing after navigation:\n%s", text)
	}
}

func TestApprovalDoesNotSurviveSelectionChange(t *testing.T) {
	clock := newMutableClock(testTime)
	p1 := processForTest(101, "nginx")
	p2 := processForTest(102, "worker")
	launcher, _ := newScriptedFakeLauncher(helperFakeConfig{clock: clock, process: p1})
	app := newApprovalTestApp(t, 120, 40, clock, launcher, p1, p2)
	pressRune(app, 'a')
	clickEnter(app)
	if !app.SessionActive() {
		t.Fatal("no active session")
	}
	client := app.session.client
	pressKey(app, KeyDown)
	if app.SessionActive() || app.session != nil {
		t.Fatal("session survived selection change")
	}
	assertClientClosed(t, client)
	if !strings.Contains(app.SessionReason(), "selection") {
		t.Fatalf("session reason = %q, want selection", app.SessionReason())
	}
}

func TestApprovalExpiryStopsUpdates(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher, calls := newScriptedFakeLauncher(helperFakeConfig{clock: clock, process: proc})
	app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
	pressRune(app, 'a')
	clickEnter(app)
	if !app.SessionActive() {
		t.Fatal("no active session")
	}
	client := app.session.client
	grant, _ := app.SessionGrant()
	expires := grant.ExpiresAt
	later := clock.Advance(31 * time.Minute)
	effects := app.Update(TickEvent{Now: later})
	if app.SessionActive() || app.session != nil {
		t.Fatal("expired session still active")
	}
	if hasEffect[SessionRefreshEffect](effects) {
		t.Fatalf("expired session emitted refresh: %#v", effects)
	}
	assertClientClosed(t, client)
	if !strings.Contains(app.SessionReason(), "expired") {
		t.Fatalf("expiry reason = %q", app.SessionReason())
	}
	if calls.get(access.MethodOpen) != 1 {
		t.Fatalf("auto re-auth opened %d sessions", calls.get(access.MethodOpen))
	}
	if !expires.Equal(testTime.Add(30 * time.Minute)) {
		t.Fatalf("grant expiry = %v", expires)
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "Restricted — press a") {
		t.Fatalf("expired session not rendered restricted:\n%s", text)
	}
}

func TestSudoCacheDoesNotExtendHelperSession(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher, calls := newScriptedFakeLauncher(helperFakeConfig{clock: clock, process: proc})
	app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
	pressRune(app, 'a')
	clickEnter(app)
	grant, _ := app.SessionGrant()
	if calls.get(access.MethodOpen) != 1 {
		t.Fatal("session did not open")
	}
	// Activity and sudo cache timestamps do not move the absolute helper TTL.
	clock.Advance(29 * time.Minute)
	if err := app.PingSession(context.Background()); err != nil {
		t.Fatalf("ping: %v", err)
	}
	afterPing, _ := app.SessionGrant()
	if !afterPing.ExpiresAt.Equal(grant.ExpiresAt) {
		t.Fatalf("ping extended helper session from %v to %v", grant.ExpiresAt, afterPing.ExpiresAt)
	}
	later := clock.Advance(2 * time.Minute)
	app.Update(TickEvent{Now: later})
	if app.SessionActive() {
		t.Fatal("session outlived absolute helper TTL despite sudo cache")
	}
	if calls.get(access.MethodOpen) != 1 {
		t.Fatalf("session auto-reopened: opens=%d", calls.get(access.MethodOpen))
	}
}

func TestStaleHelperResultCannotPaintNewView(t *testing.T) {
	clock := newMutableClock(testTime)
	p1 := processForTest(101, "nginx")
	p2 := processForTest(102, "worker")
	launcher, _ := newScriptedFakeLauncher(helperFakeConfig{clock: clock, process: p1, pss: 777 << 20})
	app := newApprovalTestApp(t, 120, 40, clock, launcher, p1, p2)
	pressRune(app, 'a')
	clickEnter(app)
	fetch, ok := app.TakeSessionFetch()
	if !ok {
		t.Fatal("no pending session fetch")
	}
	stale := executeSessionFetch(context.Background(), fetch)
	if stale.Err != nil || stale.Detail == nil {
		t.Fatalf("stale fetch failed: %v", stale.Err)
	}
	oldGen := stale.Generation
	// Navigate before the result is applied.
	pressKey(app, KeyDown)
	if app.SelectedID().PID != 102 {
		t.Fatalf("selection did not change: %+v", app.SelectedID())
	}
	app.Update(stale)
	if app.helperDetail != nil {
		t.Fatalf("stale helper detail painted new view: %+v", app.helperDetail.PSS)
	}
	_, text := renderText(app, 120, 40)
	if strings.Contains(text, "777.0 MiB") || strings.Contains(text, "Details · 101") {
		t.Fatalf("stale helper result painted older target:\n%s", text)
	}
	if !strings.Contains(text, "Details · 102") {
		t.Fatalf("new target detail missing:\n%s", text)
	}
	// An untagged/current-generation result after navigation is also ignored.
	app.Update(SessionResultEvent{Generation: oldGen, Detail: stale.Detail})
	if app.helperDetail != nil {
		t.Fatal("stale generation result applied")
	}
}

func TestRevokeKeyEndsSession(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher, calls := newScriptedFakeLauncher(helperFakeConfig{clock: clock, process: proc})
	app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
	pressRune(app, 'a')
	clickEnter(app)
	if !app.SessionActive() {
		t.Fatal("no active session")
	}
	client := app.session.client
	pressRune(app, 'R')
	if app.SessionActive() || app.session != nil {
		t.Fatal("R did not revoke session")
	}
	assertClientClosed(t, client)
	if !strings.Contains(app.SessionReason(), "revoked") {
		t.Fatalf("revoke reason = %q", app.SessionReason())
	}
	if calls.get(access.MethodOpen) != 1 {
		t.Fatalf("revoke re-opened session")
	}
	later := clock.Advance(1500 * time.Millisecond)
	effects := app.Update(TickEvent{Now: later})
	if hasEffect[SessionRefreshEffect](effects) {
		t.Fatalf("revoked session still refreshes: %#v", effects)
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(text, "Restricted — press a") || !strings.Contains(strings.ToLower(text), "revoked") {
		t.Fatalf("revoked view not restricted with reason:\n%s", text)
	}
}
