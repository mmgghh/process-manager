package tui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
)

func TestPausedSessionKeepsHeartbeatButStopsDataPolling(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher, calls := newScriptedFakeLauncher(helperFakeConfig{clock: clock, process: proc})
	app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
	pressRune(app, 'a')
	clickEnter(app)
	if err := app.RefreshSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	detailCalls := calls.get(access.MethodDetail)
	if detailCalls == 0 {
		t.Fatal("initial refresh did not call detail")
	}
	// Pause keeps the session alive and still sends heartbeats, but no polls.
	pressRune(app, ' ')
	if !app.Paused() || !app.SessionActive() {
		t.Fatalf("pause ended session: paused=%v active=%v", app.Paused(), app.SessionActive())
	}
	later := clock.Advance(6 * time.Second)
	effects := app.Update(TickEvent{Now: later})
	if hasEffect[SessionRefreshEffect](effects) {
		t.Fatalf("paused session emitted data refresh: %#v", effects)
	}
	if !hasEffect[HeartbeatEffect](effects) {
		t.Fatalf("paused session did not emit heartbeat: %#v", effects)
	}
	if err := app.RefreshSession(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls.get(access.MethodDetail) != detailCalls {
		t.Fatalf("paused RefreshSession polled helper: calls %d -> %d", detailCalls, calls.get(access.MethodDetail))
	}
	if err := app.PingSession(context.Background()); err != nil {
		t.Fatalf("PingSession while paused: %v", err)
	}
	if calls.get(access.MethodPing) == 0 {
		t.Fatal("heartbeat ping did not reach helper")
	}
	if !app.SessionActive() {
		t.Fatal("paused session ended after heartbeat")
	}
	// Resuming triggers a fresh refresh on the next tick.
	pressRune(app, ' ')
	if app.Paused() {
		t.Fatal("resume failed")
	}
	later = clock.Advance(1500 * time.Millisecond)
	effects = app.Update(TickEvent{Now: later})
	if !hasEffect[SessionRefreshEffect](effects) {
		t.Fatalf("resumed session did not request refresh: %#v", effects)
	}
}

func TestHelperDeathEndsSession(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher := access.NewFakeLauncher(access.FakeForcedClose)
	launcher.Now = clock.Now
	launcher.ForceCloseAfter = 20 * time.Millisecond
	app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
	pressRune(app, 'a')
	clickEnter(app)
	if !app.SessionActive() {
		t.Fatal("session did not open")
	}
	client := app.session.client
	select {
	case <-client.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("forced helper close did not terminate client")
	}
	later := clock.Advance(1500 * time.Millisecond)
	effects := app.Update(TickEvent{Now: later})
	if app.SessionActive() || app.session != nil {
		t.Fatal("helper death did not end session")
	}
	if hasEffect[SessionRefreshEffect](effects) {
		t.Fatalf("dead helper emitted refresh: %#v", effects)
	}
	if app.SessionReason() == "" {
		t.Fatal("helper death reason missing")
	}
	_, text := renderText(app, 120, 40)
	if !strings.Contains(strings.ToLower(text), "restricted — press a") {
		t.Fatalf("dead helper view missing restricted marker:\n%s", text)
	}
}

func TestHeartbeatFailureEndsSession(t *testing.T) {
	clock := newMutableClock(testTime)
	proc := processForTest(101, "nginx")
	launcher := access.NewFakeLauncher(access.FakeAllow)
	launcher.Now = clock.Now
	launcher.ScriptFunc = func(ctx context.Context, method string, params json.RawMessage) (any, *access.RemoteError) {
		if method == access.MethodPing {
			return nil, &access.RemoteError{Code: access.CodeHelperClosed, Message: "helper closed"}
		}
		return access.PingResult{Version: access.ProtocolVersion, HelperVersion: "fake"}, nil
	}
	app := newApprovalTestApp(t, 120, 40, clock, launcher, proc)
	pressRune(app, 'a')
	clickEnter(app)
	if !app.SessionActive() {
		t.Fatal("session did not open")
	}
	if err := app.PingSession(context.Background()); err == nil {
		t.Fatal("expected heartbeat failure")
	}
	if app.SessionActive() || app.session != nil {
		t.Fatal("heartbeat failure did not end session")
	}
	if !strings.Contains(strings.ToLower(app.SessionReason()), "helper connection lost") {
		t.Fatalf("reason = %q", app.SessionReason())
	}
}
