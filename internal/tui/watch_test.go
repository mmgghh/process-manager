package tui

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

type watchTimer struct {
	clock    *watchClock
	mu       sync.Mutex
	ch       chan time.Time
	deadline time.Time
	stopped  bool
	fired    bool
}

func (t *watchTimer) C() <-chan time.Time { return t.ch }
func (t *watchTimer) Stop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	was := !t.stopped && !t.fired
	t.stopped = true
	return was
}
func (t *watchTimer) Reset(d time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clock.mu.Lock()
	now := t.clock.now
	t.clock.mu.Unlock()
	t.deadline = now.Add(d)
	t.stopped = false
	t.fired = false
	return true
}

type watchClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*watchTimer
}

func newWatchClock() *watchClock {
	return &watchClock{now: testTime}
}
func (c *watchClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *watchClock) NewTimer(d time.Duration) collector.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &watchTimer{clock: c, ch: make(chan time.Time, 1), deadline: c.now.Add(d)}
	c.timers = append(c.timers, t)
	return t
}
func (c *watchClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var fire []*watchTimer
	for _, t := range c.timers {
		t.mu.Lock()
		if !t.stopped && !t.fired && !t.deadline.After(now) {
			t.fired = true
			fire = append(fire, t)
		}
		t.mu.Unlock()
	}
	c.mu.Unlock()
	for _, t := range fire {
		select {
		case t.ch <- now:
		default:
		}
	}
}

type watchSource struct {
	mu            sync.Mutex
	snapFn        func(ctx context.Context, call int) model.ProcessSnapshot
	detailFn      func(ctx context.Context, id model.ProcessID) model.ProcessDetail
	threadsFn     func(ctx context.Context, id model.ProcessID) model.ThreadList
	snapshotCalls atomic.Int32
	detailStarted chan model.ProcessID
}

func (s *watchSource) Snapshot(ctx context.Context) model.ProcessSnapshot {
	call := int(s.snapshotCalls.Add(1))
	s.mu.Lock()
	fn := s.snapFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, call)
	}
	return testSnapshot()
}
func (s *watchSource) Detail(ctx context.Context, id model.ProcessID) model.ProcessDetail {
	s.mu.Lock()
	fn := s.detailFn
	s.mu.Unlock()
	if s.detailStarted != nil {
		select {
		case s.detailStarted <- id:
		default:
		}
	}
	if fn != nil {
		return fn(ctx, id)
	}
	return model.ProcessDetail{State: model.Measured, ObservedAt: testTime, Process: model.Process{ID: id}}
}
func (s *watchSource) Threads(ctx context.Context, id model.ProcessID) model.ThreadList {
	s.mu.Lock()
	fn := s.threadsFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return model.ThreadList{State: model.Measured, ObservedAt: testTime}
}

func waitScreen(t *testing.T, scr *fakeScreen, desc string, cond func(string) bool) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var last string
	for {
		last = scr.text()
		if cond(last) {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for screen %s; last:\n%s", desc, last)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func startWatchedRun(t *testing.T, scr *fakeScreen, deps Deps) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, scr, deps)
	}()
	return cancel, done
}

func stopWatchedRun(t *testing.T, cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Run did not stop after cancel")
	}
}

func selectedLineFor(text, name string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, name) {
			return line
		}
	}
	return ""
}

func TestSlowScanKeepsInputResponsiveAndShowsAge(t *testing.T) {
	clk := newWatchClock()
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	src := &watchSource{}
	src.snapFn = func(ctx context.Context, call int) model.ProcessSnapshot {
		if call == 1 {
			return testSnapshot(
				testProc(10, 0, "alpha", "root", 20, 10<<20, 0, "alpha"),
				testProc(20, 0, "beta", "root", 10, 8<<20, 0, "beta"),
			)
		}
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		snap := testSnapshot(
			testProc(10, 0, "alpha", "root", 20, 10<<20, 0, "alpha"),
			testProc(20, 0, "beta", "root", 10, 8<<20, 0, "beta"),
			testProc(30, 0, "gamma", "root", 5, 4<<20, 0, "gamma"),
		)
		snap.ObservedAt = clk.Now()
		return snap
	}
	tick := make(chan time.Time, 4)
	scr := newFakeScreen(120, 40)
	theme := DefaultTheme()
	cancel, done := startWatchedRun(t, scr, Deps{
		Source: src, Clock: clk, Now: clk.Now, Tick: tick, Hostname: "h", Theme: &theme,
	})
	defer stopWatchedRun(t, cancel, done)
	waitScreen(t, scr, "initial rows", func(s string) bool {
		return strings.Contains(s, "alpha") && strings.Contains(s, "beta")
	})

	// Trigger automatic refresh; the slow scan blocks on release.
	clk.Advance(time.Second)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("slow scan did not start after 1s tick")
	}
	// Input must remain responsive while the scan is blocked.
	before := time.Now()
	scr.events <- tcell.NewEventKey(tcell.KeyDown, "", tcell.ModNone)
	text := waitScreen(t, scr, "selection update while slow scan blocked", func(s string) bool {
		line := selectedLineFor(s, "beta")
		return line != "" && strings.HasPrefix(line, "> ")
	})
	if elapsed := time.Since(before); elapsed > 100*time.Millisecond {
		t.Fatalf("input-to-render while scan blocked = %v, want <= 100ms", elapsed)
	}
	if !strings.Contains(text, "data 1.3s old") {
		t.Fatalf("age of previous data not shown during slow scan:\n%s", text)
	}
	if strings.Contains(text, "gamma") {
		t.Fatalf("slow scan result appeared before completion")
	}
	close(release)
	text = waitScreen(t, scr, "slow scan completion", func(s string) bool {
		return strings.Contains(s, "gamma")
	})
	if strings.Contains(text, "data 1.3s old") {
		t.Fatalf("age label did not update after refresh:\n%s", text)
	}
}

func TestPauseStopsAutomaticRefreshButAdvancesAgeLabel(t *testing.T) {
	clk := newWatchClock()
	src := &watchSource{snapFn: func(ctx context.Context, call int) model.ProcessSnapshot {
		return testSnapshot(testProc(10, 0, "alpha", "root", 20, 10<<20, 0, "alpha"))
	}}
	tick := make(chan time.Time, 4)
	scr := newFakeScreen(120, 40)
	theme := DefaultTheme()
	cancel, done := startWatchedRun(t, scr, Deps{
		Source: src, Clock: clk, Now: clk.Now, Tick: tick, Hostname: "h", Theme: &theme,
	})
	defer stopWatchedRun(t, cancel, done)
	waitScreen(t, scr, "initial row", func(s string) bool { return strings.Contains(s, "alpha") })
	calls := src.snapshotCalls.Load()

	scr.events <- tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone)
	waitScreen(t, scr, "paused marker", func(s string) bool { return strings.Contains(s, "PAUSED") })
	clk.Advance(3 * time.Second)
	tick <- clk.Now()
	text := waitScreen(t, scr, "advanced age while paused", func(s string) bool {
		return strings.Contains(s, "data 3.3s old") && strings.Contains(s, "PAUSED")
	})
	if strings.Count(text, "alpha") < 1 {
		t.Fatalf("previous data disappeared while paused:\n%s", text)
	}
	if got := src.snapshotCalls.Load(); got != calls {
		t.Fatalf("automatic refresh ran while paused: calls %d -> %d", calls, got)
	}
}

func TestResumeTriggersImmediateRefresh(t *testing.T) {
	clk := newWatchClock()
	src := &watchSource{snapFn: func(ctx context.Context, call int) model.ProcessSnapshot {
		if call == 1 {
			return testSnapshot(testProc(10, 0, "alpha", "root", 20, 10<<20, 0, "alpha"))
		}
		return testSnapshot(
			testProc(10, 0, "alpha", "root", 20, 10<<20, 0, "alpha"),
			testProc(20, 0, "resumed", "root", 5, 4<<20, 0, "resumed"),
		)
	}}
	tick := make(chan time.Time, 4)
	scr := newFakeScreen(120, 40)
	theme := DefaultTheme()
	cancel, done := startWatchedRun(t, scr, Deps{
		Source: src, Clock: clk, Now: clk.Now, Tick: tick, Hostname: "h", Theme: &theme,
	})
	defer stopWatchedRun(t, cancel, done)
	waitScreen(t, scr, "initial row", func(s string) bool { return strings.Contains(s, "alpha") })
	scr.events <- tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone)
	waitScreen(t, scr, "paused", func(s string) bool { return strings.Contains(s, "PAUSED") })
	clk.Advance(2 * time.Second)
	time.Sleep(30 * time.Millisecond)
	if got := src.snapshotCalls.Load(); got != 1 {
		t.Fatalf("paused refresh count = %d, want 1", got)
	}
	// Resume must refresh immediately without advancing the clock.
	scr.events <- tcell.NewEventKey(tcell.KeyRune, " ", tcell.ModNone)
	text := waitScreen(t, scr, "resumed refresh", func(s string) bool {
		return strings.Contains(s, "resumed") && !strings.Contains(s, "PAUSED")
	})
	if strings.Contains(text, "PAUSED") {
		t.Fatalf("still paused after resume:\n%s", text)
	}
	if got := src.snapshotCalls.Load(); got < 2 {
		t.Fatalf("resume did not trigger refresh: calls=%d", got)
	}
}

func TestSelectionSurvivesReorderByProcessID(t *testing.T) {
	clk := newWatchClock()
	p1 := testProc(10, 0, "alpha", "root", 20, 10<<20, 0, "alpha")
	p2 := testProc(20, 0, "beta", "root", 10, 8<<20, 0, "beta")
	var mu sync.Mutex
	phase := 0
	src := &watchSource{snapFn: func(ctx context.Context, call int) model.ProcessSnapshot {
		mu.Lock()
		defer mu.Unlock()
		if call == 1 {
			return testSnapshot(p1, p2)
		}
		phase++
		// Reorder: beta now has higher CPU and appears first, but the selected
		// process identity alpha must remain selected.
		p1b := testProc(10, 0, "alpha", "root", 1, 10<<20, 0, "alpha")
		p2b := testProc(20, 0, "beta", "root", 99, 8<<20, 0, "beta")
		return testSnapshot(p2b, p1b)
	}}
	_ = phase
	scr := newFakeScreen(120, 40)
	theme := DefaultTheme()
	cancel, done := startWatchedRun(t, scr, Deps{
		Source: src, Clock: clk, Now: clk.Now, Hostname: "h", Theme: &theme,
	})
	defer stopWatchedRun(t, cancel, done)
	waitScreen(t, scr, "initial alpha", func(s string) bool { return strings.Contains(s, "alpha") })
	scr.events <- tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModNone)
	text := waitScreen(t, scr, "reordered rows", func(s string) bool {
		line := selectedLineFor(s, "beta")
		return strings.Contains(s, "alpha") && strings.HasPrefix(line, "> ") == false && strings.Contains(s, "beta")
	})
	// Ensure refresh actually happened by checking source calls.
	deadline := time.Now().Add(2 * time.Second)
	for src.snapshotCalls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if src.snapshotCalls.Load() < 2 {
		t.Fatalf("refresh did not run")
	}
	// Give the update a moment to render, then verify alpha (PID 10) is selected.
	deadline = time.Now().Add(2 * time.Second)
	for {
		text = scr.text()
		alphaLine := selectedLineFor(text, "alpha")
		if strings.HasPrefix(alphaLine, "> ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("selection did not remain on alpha after reorder:\n%s", text)
		}
		time.Sleep(2 * time.Millisecond)
	}
	betaLine := selectedLineFor(text, "beta")
	if strings.HasPrefix(betaLine, "> ") {
		t.Fatalf("selection moved to beta after reorder:\n%s", text)
	}
}
