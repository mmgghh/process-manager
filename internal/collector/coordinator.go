package collector

import (
	"context"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

var allScopes = []Scope{ScopeList, ScopeDetail, ScopeSockets, ScopeContainer, ScopeCapture}

// Options configures a Coordinator.
type Options struct {
	Source   Source
	Clock    Clock
	Interval time.Duration
}

type scopeRun struct {
	ctx    context.Context
	cancel context.CancelFunc
	gen    uint64
	view   ViewID
	target model.ProcessID
	auto   bool
}

// Coordinator runs asynchronous, generation-tagged refreshes with at most one
// in-flight refresh per scope. Automatic list refresh timers are scheduled one
// interval after the previous scan completes rather than on a fixed ticker.
type Coordinator struct {
	source   Source
	clock    Clock
	interval time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	updates chan Update

	mu          sync.Mutex
	view        ViewID
	target      model.ProcessID
	paused      bool
	closed      bool
	gens        map[Scope]uint64
	running     map[Scope]*scopeRun
	pending     map[Scope]bool
	pendingAuto map[Scope]bool

	timerCancel chan struct{}
	timerEpoch  uint64
	closeOnce   sync.Once
}

// NewCoordinator creates and starts a coordinator. It immediately triggers an
// initial list refresh. Callers must call Close when finished.
func NewCoordinator(opts Options) *Coordinator {
	clock := opts.Clock
	if clock == nil {
		clock = SystemClock{}
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Coordinator{
		source:      opts.Source,
		clock:       clock,
		interval:    interval,
		ctx:         ctx,
		cancel:      cancel,
		done:        make(chan struct{}),
		updates:     make(chan Update, 64),
		view:        ViewProcesses,
		gens:        make(map[Scope]uint64),
		running:     make(map[Scope]*scopeRun),
		pending:     make(map[Scope]bool),
		pendingAuto: make(map[Scope]bool),
	}
	for _, scope := range allScopes {
		c.gens[scope] = 1
	}
	if c.source != nil {
		c.Refresh(ScopeList)
	}
	return c
}

// Updates returns the channel of accepted, generation-tagged updates.
func (c *Coordinator) Updates() <-chan Update { return c.updates }

// Generation returns the current generation counter for a scope.
func (c *Coordinator) Generation(scope Scope) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gens[scope]
}

// Paused reports whether automatic refreshes are paused.
func (c *Coordinator) Paused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused
}

// SetView changes the active lens and invalidates every in-flight result by
// advancing all view generations.
func (c *Coordinator) SetView(view ViewID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.view == view {
		return
	}
	c.view = view
	for _, scope := range allScopes {
		c.gens[scope]++
		c.pending[scope] = false
		c.pendingAuto[scope] = false
		if run := c.running[scope]; run != nil {
			run.cancel()
		}
	}
	c.stopListTimerLocked()
	if view == ViewProcesses && !c.paused {
		c.startLocked(ScopeList, false)
	}
}

// SetTarget changes the pinned detail target and cancels any in-flight detail
// request for the previous target. Results for the old target are discarded.
func (c *Coordinator) SetTarget(id model.ProcessID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.target == id {
		return
	}
	c.target = id
	c.gens[ScopeDetail]++
	c.pending[ScopeDetail] = false
	c.pendingAuto[ScopeDetail] = false
	if run := c.running[ScopeDetail]; run != nil {
		run.cancel()
	}
}

// SetPaused pauses or resumes automatic list refresh. Resuming triggers an
// immediate list refresh.
func (c *Coordinator) SetPaused(paused bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.paused == paused {
		return
	}
	c.paused = paused
	if paused {
		c.stopListTimerLocked()
		c.pending[ScopeList] = false
		c.pendingAuto[ScopeList] = false
		if run := c.running[ScopeList]; run != nil && run.auto {
			run.cancel()
		}
		return
	}
	c.startLocked(ScopeList, false)
}

// Refresh requests an immediate refresh of a scope. If that scope already has
// an in-flight refresh, the request is coalesced into one pending trigger.
func (c *Coordinator) Refresh(scope Scope) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.startLocked(scope, false)
}

func (c *Coordinator) startLocked(scope Scope, auto bool) {
	if c.closed {
		return
	}
	if scope == ScopeList {
		if c.view != ViewProcesses {
			return
		}
		if auto && c.paused {
			return
		}
		c.stopListTimerLocked()
	}
	if scope == ScopeDetail {
		if c.target.IsZero() {
			return
		}
	}
	if run := c.running[scope]; run != nil {
		if !c.pending[scope] {
			c.pending[scope] = true
			c.pendingAuto[scope] = auto
		} else {
			// A manual trigger takes precedence over an automatic one.
			c.pendingAuto[scope] = c.pendingAuto[scope] && auto
		}
		return
	}
	ctx, cancel := context.WithCancel(c.ctx)
	run := &scopeRun{
		ctx:    ctx,
		cancel: cancel,
		gen:    c.gens[scope],
		view:   c.view,
		target: c.target,
		auto:   auto,
	}
	c.running[scope] = run
	go c.runScope(scope, run)
}

func (c *Coordinator) runScope(scope Scope, run *scopeRun) {
	upd := c.collect(scope, run)

	c.mu.Lock()
	if c.closed {
		if c.running[scope] == run {
			delete(c.running, scope)
		}
		run.cancel()
		c.mu.Unlock()
		return
	}
	valid := c.gens[scope] == run.gen && c.view == run.view
	if scope == ScopeDetail && c.target != run.target {
		valid = false
	}
	if scope == ScopeDetail && c.target.IsZero() {
		valid = false
	}
	if scope == ScopeList && run.auto && c.paused {
		valid = false
	}
	if scope == ScopeList && c.view == ViewProcesses && !c.paused && !c.pending[scope] {
		// Schedule the next automatic refresh relative to completion.
		c.armListTimerLocked()
	}
	c.mu.Unlock()

	if valid {
		select {
		case c.updates <- upd:
		case <-c.ctx.Done():
		}
	}

	c.mu.Lock()
	if c.running[scope] == run {
		delete(c.running, scope)
	}
	run.cancel()
	if !c.closed && c.pending[scope] {
		auto := c.pendingAuto[scope]
		c.pending[scope] = false
		c.pendingAuto[scope] = false
		c.startLocked(scope, auto)
	}
	c.mu.Unlock()
}

func (c *Coordinator) collect(scope Scope, run *scopeRun) Update {
	now := c.clock.Now()
	upd := Update{
		View:       run.view,
		Scope:      scope,
		Generation: run.gen,
		Target:     run.target,
		ObservedAt: now,
	}
	if c.source == nil {
		return upd
	}
	switch scope {
	case ScopeList:
		snap := c.source.Snapshot(run.ctx)
		if snap.ObservedAt.IsZero() {
			snap.ObservedAt = now
		}
		upd.ObservedAt = snap.ObservedAt
		upd.Snapshot = &snap
	case ScopeDetail:
		detail := c.source.Detail(run.ctx, run.target)
		if detail.ObservedAt.IsZero() {
			detail.ObservedAt = now
		}
		threads := model.ThreadList{ObservedAt: now}
		if run.ctx.Err() == nil {
			threads = c.source.Threads(run.ctx, run.target)
			if threads.ObservedAt.IsZero() {
				threads.ObservedAt = now
			}
		} else {
			threads.State = model.Incomplete
			threads.Reason = "cancelled"
		}
		upd.Detail = &detail
		upd.Threads = &threads
		upd.ObservedAt = now
	default:
		// Sockets, container, and capture scopes are populated in later phases;
		// the coordinator still tags and bounds them.
	}
	return upd
}

func (c *Coordinator) stopListTimerLocked() {
	c.timerEpoch++
	if c.timerCancel != nil {
		close(c.timerCancel)
		c.timerCancel = nil
	}
}

func (c *Coordinator) armListTimerLocked() {
	c.stopListTimerLocked()
	if c.closed || c.paused || c.view != ViewProcesses || c.interval <= 0 {
		return
	}
	epoch := c.timerEpoch
	cancel := make(chan struct{})
	c.timerCancel = cancel
	timer := c.clock.NewTimer(c.interval)
	go func() {
		defer timer.Stop()
		select {
		case <-timer.C():
			c.onAutoListTimer(epoch)
		case <-cancel:
		case <-c.done:
		}
	}()
}

func (c *Coordinator) onAutoListTimer(epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.paused || epoch != c.timerEpoch || c.view != ViewProcesses {
		return
	}
	c.timerCancel = nil
	c.startLocked(ScopeList, true)
}

// Close cancels in-flight work, stops timers, and prevents new refreshes.
func (c *Coordinator) Close() {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.stopListTimerLocked()
		for _, run := range c.running {
			run.cancel()
		}
		for _, scope := range allScopes {
			c.pending[scope] = false
			c.pendingAuto[scope] = false
		}
		c.cancel()
		close(c.done)
		c.mu.Unlock()
	})
}
