package collector

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

type fakeTimer struct {
	clock    *fakeClock
	mu       sync.Mutex
	ch       chan time.Time
	deadline time.Time
	stopped  bool
	fired    bool
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }
func (t *fakeTimer) Stop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	was := !t.stopped && !t.fired
	t.stopped = true
	return was
}
func (t *fakeTimer) Reset(d time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clock.mu.Lock()
	now := t.clock.now
	t.clock.mu.Unlock()
	t.deadline = now.Add(d)
	was := !t.stopped && !t.fired
	t.stopped = false
	t.fired = false
	for {
		select {
		case <-t.ch:
		default:
			return was
		}
	}
}

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
}
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *fakeClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{clock: c, ch: make(chan time.Time, 1), deadline: c.now.Add(d)}
	c.timers = append(c.timers, t)
	return t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var fire []*fakeTimer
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

type controlledSource struct {
	mu sync.Mutex

	snapshotFn func(context.Context) model.ProcessSnapshot
	detailFn   func(context.Context, model.ProcessID) model.ProcessDetail
	threadsFn  func(context.Context, model.ProcessID) model.ThreadList

	snapCalls     int
	detailCalls   int
	threadsCalls  int
	activeSnap    int
	activeDetail  int
	maxActiveSnap int
	maxActiveDet  int
	lastDetailID  model.ProcessID
	lastDetailCtx context.Context
}

func (s *controlledSource) Snapshot(ctx context.Context) model.ProcessSnapshot {
	s.mu.Lock()
	s.snapCalls++
	s.activeSnap++
	if s.activeSnap > s.maxActiveSnap {
		s.maxActiveSnap = s.activeSnap
	}
	fn := s.snapshotFn
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.activeSnap--
		s.mu.Unlock()
	}()
	if fn != nil {
		return fn(ctx)
	}
	return model.ProcessSnapshot{ObservedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
}

func (s *controlledSource) Detail(ctx context.Context, id model.ProcessID) model.ProcessDetail {
	s.mu.Lock()
	s.detailCalls++
	s.activeDetail++
	if s.activeDetail > s.maxActiveDet {
		s.maxActiveDet = s.activeDetail
	}
	s.lastDetailID = id
	s.lastDetailCtx = ctx
	fn := s.detailFn
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.activeDetail--
		s.mu.Unlock()
	}()
	if fn != nil {
		return fn(ctx, id)
	}
	return model.ProcessDetail{State: model.Measured, ObservedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC), Process: model.Process{ID: id}}
}

func (s *controlledSource) Threads(ctx context.Context, id model.ProcessID) model.ThreadList {
	s.mu.Lock()
	s.threadsCalls++
	fn := s.threadsFn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return model.ThreadList{State: model.Measured, ObservedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
}

func (s *controlledSource) stats() (snapCalls, detailCalls, activeSnap, maxSnap, activeDet, maxDet int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapCalls, s.detailCalls, s.activeSnap, s.maxActiveSnap, s.activeDetail, s.maxActiveDet
}

func waitCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitUpdate(t *testing.T, ch <-chan Update) Update {
	t.Helper()
	select {
	case upd := <-ch:
		return upd
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for collector update")
		return Update{}
	}
}

func expectNoUpdate(t *testing.T, ch <-chan Update, d time.Duration) {
	t.Helper()
	select {
	case upd := <-ch:
		t.Fatalf("unexpected collector update: %+v", upd)
	case <-time.After(d):
	}
}

func TestOneInFlightRefreshPerScope(t *testing.T) {
	clk := newFakeClock()
	started := make(chan struct{}, 8)
	release := make(chan struct{}, 8)
	src := &controlledSource{}
	src.snapshotFn = func(ctx context.Context) model.ProcessSnapshot {
		started <- struct{}{}
		<-release
		return model.ProcessSnapshot{State: model.Measured, ObservedAt: clk.Now()}
	}
	c := NewCoordinator(Options{Source: src, Clock: clk, Interval: time.Hour})
	defer c.Close()

	<-started // initial refresh from NewCoordinator
	c.Refresh(ScopeList)
	c.Refresh(ScopeList)
	c.Refresh(ScopeList)
	time.Sleep(20 * time.Millisecond)
	_, _, active, max, _, _ := src.stats()
	if active != 1 || max != 1 {
		t.Fatalf("in-flight list refreshes active=%d max=%d, want 1", active, max)
	}

	release <- struct{}{}
	waitUpdate(t, c.Updates())
	// A capacity-one trigger coalesces all pending manual refreshes into one follow-up.
	<-started
	if _, _, active, max, _, _ = src.stats(); active != 1 || max != 1 {
		t.Fatalf("follow-up active=%d max=%d, want 1", active, max)
	}
	release <- struct{}{}
	waitUpdate(t, c.Updates())
	time.Sleep(20 * time.Millisecond)
	calls, _, _, max, _, _ := src.stats()
	if calls != 2 {
		t.Fatalf("snapshot calls = %d, want 2 (initial + one coalesced pending)", calls)
	}
	if max != 1 {
		t.Fatalf("max concurrent snapshot calls = %d, want 1", max)
	}
}

func TestRefreshDoesNotOverlapAfterSlowTick(t *testing.T) {
	clk := newFakeClock()
	started := make(chan int, 16)
	release := make(chan struct{}, 16)
	var calls int
	var mu sync.Mutex
	src := &controlledSource{}
	src.snapshotFn = func(ctx context.Context) model.ProcessSnapshot {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		started <- n
		<-release
		return model.ProcessSnapshot{State: model.Measured, ObservedAt: clk.Now()}
	}
	c := NewCoordinator(Options{Source: src, Clock: clk, Interval: time.Second})
	defer c.Close()

	if n := <-started; n != 1 {
		t.Fatalf("initial call = %d", n)
	}
	// Advancing the clock during a slow in-flight scan must not overlap or
	// create catch-up bursts (the timer starts after completion).
	clk.Advance(5 * time.Second)
	time.Sleep(20 * time.Millisecond)
	if sc, _, _, _, _, _ := src.stats(); sc != 1 {
		t.Fatalf("overlap/catch-up while initial scan in flight: calls=%d", sc)
	}
	release <- struct{}{}
	waitUpdate(t, c.Updates())

	// Next automatic refresh is scheduled one second after completion.
	clk.Advance(500 * time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if sc, _, _, _, _, _ := src.stats(); sc != 1 {
		t.Fatalf("auto refresh too early: calls=%d", sc)
	}
	clk.Advance(500 * time.Millisecond)
	select {
	case n := <-started:
		if n != 2 {
			t.Fatalf("second call = %d", n)
		}
	case <-time.After(time.Second):
		t.Fatalf("auto refresh did not start one second after completion")
	}
	// While the second scan is slow, extra elapsed time must not start a third.
	clk.Advance(5 * time.Second)
	time.Sleep(20 * time.Millisecond)
	if sc, _, active, max, _, _ := src.stats(); sc != 2 || active != 1 || max != 1 {
		t.Fatalf("slow tick overlapped: calls=%d active=%d max=%d", sc, active, max)
	}
	release <- struct{}{}
	waitUpdate(t, c.Updates())
	_, _, _, max, _, _ := src.stats()
	if max != 1 {
		t.Fatalf("max overlap = %d, want 1", max)
	}
}

func TestStaleGenerationCannotUpdateCurrentView(t *testing.T) {
	clk := newFakeClock()
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	src := &controlledSource{}
	src.snapshotFn = func(ctx context.Context) model.ProcessSnapshot {
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return model.ProcessSnapshot{State: model.Measured, ObservedAt: clk.Now()}
	}
	c := NewCoordinator(Options{Source: src, Clock: clk, Interval: time.Hour})
	defer c.Close()
	<-started
	genBefore := c.Generation(ScopeList)
	c.SetView(ViewPorts)
	if c.Generation(ScopeList) <= genBefore {
		t.Fatalf("SetView did not advance list generation: %d -> %d", genBefore, c.Generation(ScopeList))
	}
	for _, scope := range []Scope{ScopeDetail, ScopeSockets, ScopeContainer, ScopeCapture} {
		if c.Generation(scope) <= 1 {
			t.Fatalf("SetView did not advance %s generation: %d", scope, c.Generation(scope))
		}
	}
	close(release)
	expectNoUpdate(t, c.Updates(), 100*time.Millisecond)
}

func TestViewGenerationCountersAdvanceOnTargetChange(t *testing.T) {
	clk := newFakeClock()
	src := &controlledSource{}
	c := NewCoordinator(Options{Source: src, Clock: clk, Interval: time.Hour})
	defer c.Close()
	waitUpdate(t, c.Updates())
	gen := c.Generation(ScopeDetail)
	idA := model.ProcessID{BootID: "b", PID: 10, StartTicks: 1}
	idB := model.ProcessID{BootID: "b", PID: 20, StartTicks: 2}
	c.SetTarget(idA)
	if c.Generation(ScopeDetail) <= gen {
		t.Fatalf("SetTarget did not advance detail generation")
	}
	gen = c.Generation(ScopeDetail)
	c.SetTarget(idB)
	if c.Generation(ScopeDetail) <= gen {
		t.Fatalf("target change did not advance detail generation")
	}
}

func TestCancelDetailOnTargetChange(t *testing.T) {
	clk := newFakeClock()
	started := make(chan model.ProcessID, 4)
	canceled := make(chan model.ProcessID, 4)
	release := make(chan struct{}, 4)
	src := &controlledSource{}
	src.detailFn = func(ctx context.Context, id model.ProcessID) model.ProcessDetail {
		started <- id
		if id.PID == 10 {
			select {
			case <-ctx.Done():
				canceled <- id
			case <-release:
			}
		}
		return model.ProcessDetail{State: model.Measured, ObservedAt: clk.Now(), Process: model.Process{ID: id}}
	}
	c := NewCoordinator(Options{Source: src, Clock: clk, Interval: time.Hour})
	defer c.Close()
	waitUpdate(t, c.Updates()) // initial list
	idA := model.ProcessID{BootID: "b", PID: 10, StartTicks: 1}
	idB := model.ProcessID{BootID: "b", PID: 20, StartTicks: 2}
	c.SetTarget(idA)
	c.Refresh(ScopeDetail)
	select {
	case id := <-started:
		if id != idA {
			t.Fatalf("detail started for %v", id)
		}
	case <-time.After(time.Second):
		t.Fatalf("detail did not start")
	}
	c.SetTarget(idB)
	select {
	case id := <-canceled:
		if id != idA {
			t.Fatalf("canceled wrong target %v", id)
		}
	case <-time.After(time.Second):
		t.Fatalf("detail context for old target was not canceled")
	}
	// Old result must not arrive after target changed.
	expectNoUpdate(t, c.Updates(), 50*time.Millisecond)
	c.Refresh(ScopeDetail)
	select {
	case id := <-started:
		if id != idB {
			t.Fatalf("new detail started for %v", id)
		}
	case <-time.After(time.Second):
		t.Fatalf("new detail did not start")
	}
	upd := waitUpdate(t, c.Updates())
	if upd.Scope != ScopeDetail || upd.Target != idB {
		t.Fatalf("update = %+v, want detail for %v", upd, idB)
	}
}

func TestSlowDetailDoesNotBlockListRefresh(t *testing.T) {
	clk := newFakeClock()
	detailStarted := make(chan struct{}, 2)
	detailRelease := make(chan struct{})
	src := &controlledSource{}
	src.detailFn = func(ctx context.Context, id model.ProcessID) model.ProcessDetail {
		detailStarted <- struct{}{}
		select {
		case <-detailRelease:
		case <-ctx.Done():
		}
		return model.ProcessDetail{State: model.Measured, ObservedAt: clk.Now(), Process: model.Process{ID: id}}
	}
	c := NewCoordinator(Options{Source: src, Clock: clk, Interval: time.Second})
	defer c.Close()
	waitUpdate(t, c.Updates()) // initial list completion arms 1s timer
	id := model.ProcessID{BootID: "b", PID: 10, StartTicks: 1}
	c.SetTarget(id)
	c.Refresh(ScopeDetail)
	<-detailStarted
	// List auto refresh at 1s must still run while detail is blocked.
	clk.Advance(time.Second)
	upd := waitUpdate(t, c.Updates())
	if upd.Scope != ScopeList || upd.Snapshot == nil {
		t.Fatalf("expected list update while detail blocked, got %+v", upd)
	}
	_, _, _, _, activeDet, _ := src.stats()
	if activeDet != 1 {
		t.Fatalf("detail should still be in flight, active=%d", activeDet)
	}
	close(detailRelease)
	upd = waitUpdate(t, c.Updates())
	if upd.Scope != ScopeDetail || upd.Target != id {
		t.Fatalf("detail update = %+v", upd)
	}
}

func TestNewCoordinatorInitializesNetworkScopesUnderLock(t *testing.T) {
	// Regression test for the startLocked/runScope race: initial network
	// scopes must be registered under the coordinator mutex before their
	// goroutines can read the running map.
	for i := 0; i < 40; i++ {
		clk := newFakeClock()
		netSrc := &fakeNetworkSource{
			sockets: model.SocketSnapshot{State: model.Measured, ObservedAt: clk.Now(),
				Sockets: []model.Socket{{ID: model.SocketID{Transport: model.TransportTCP, Local: mustAddrPort("127.0.0.1:80"), Inode: 1}, State: model.SocketListen}}},
			owners: model.OwnerMap{},
			rates:  model.RateSnapshot{State: model.Measured, ObservedAt: clk.Now(), Rates: map[model.SocketID]model.SocketRate{}},
			containers: model.ContainerSnapshot{State: model.Measured, ObservedAt: clk.Now(),
				Engine: model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless}},
		}
		c := NewCoordinator(Options{Network: netSrc, Clock: clk, Interval: time.Hour})
		seen := map[Scope]bool{}
		deadline := time.After(2 * time.Second)
		for !(seen[ScopeSockets] && seen[ScopeContainer]) {
			select {
			case upd := <-c.Updates():
				seen[upd.Scope] = true
			case <-deadline:
				c.Close()
				t.Fatalf("iteration %d: timed out waiting for initial network updates: %v", i, seen)
			}
		}
		c.Close()
	}
}

func TestCoordinatorPauseStopsAutoRefreshAndResumeRefreshesImmediately(t *testing.T) {
	clk := newFakeClock()
	src := &controlledSource{}
	c := NewCoordinator(Options{Source: src, Clock: clk, Interval: time.Second})
	defer c.Close()
	waitUpdate(t, c.Updates())
	before, _, _, _, _, _ := src.stats()
	c.SetPaused(true)
	clk.Advance(10 * time.Second)
	time.Sleep(30 * time.Millisecond)
	after, _, _, _, _, _ := src.stats()
	if after != before {
		t.Fatalf("paused coordinator refreshed: calls %d -> %d", before, after)
	}
	c.SetPaused(false)
	waitCond(t, "immediate refresh after resume", func() bool {
		calls, _, _, _, _, _ := src.stats()
		return calls > after
	})
	upd := waitUpdate(t, c.Updates())
	if upd.Scope != ScopeList {
		t.Fatalf("resume update scope = %s", upd.Scope)
	}
}
