package tui

import (
	"context"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/systemd"
)

type unitCacheEntry struct {
	membership model.UnitMembership
	at         time.Time
	ttl        time.Duration
}

// unitSource augments process snapshots and details with bounded, cached
// systemd membership resolution. It never blocks list scans for long.
type unitSource struct {
	base     collector.Source
	resolver systemd.Resolver

	mu    sync.Mutex
	cache map[model.ProcessID]unitCacheEntry
}

func newUnitSource(base collector.Source, resolver systemd.Resolver) collector.Source {
	if base == nil || resolver == nil {
		return base
	}
	return &unitSource{
		base:     base,
		resolver: resolver,
		cache:    make(map[model.ProcessID]unitCacheEntry),
	}
}

func (s *unitSource) lookup(id model.ProcessID, now time.Time) (model.UnitMembership, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.cache[id]
	if !ok || now.After(entry.at.Add(entry.ttl)) {
		return model.UnitMembership{}, false
	}
	return entry.membership, true
}

func (s *unitSource) store(id model.ProcessID, m model.UnitMembership, now time.Time) {
	ttl := time.Minute
	if m.State != model.Measured {
		ttl = 5 * time.Minute
	}
	s.mu.Lock()
	s.cache[id] = unitCacheEntry{membership: m, at: now, ttl: ttl}
	s.mu.Unlock()
}

func (s *unitSource) Snapshot(ctx context.Context) model.ProcessSnapshot {
	snap := s.base.Snapshot(ctx)
	if s.resolver == nil {
		return snap
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	var missing []model.ProcessID
	for _, p := range snap.Processes {
		if p.KernelThread {
			continue
		}
		if _, ok := s.lookup(p.ID, now); ok {
			continue
		}
		missing = append(missing, p.ID)
		if len(missing) >= 2 {
			break
		}
	}
	if len(missing) > 0 && ctx.Err() == nil {
		rctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		for _, id := range missing {
			if rctx.Err() != nil {
				break
			}
			m := s.resolver.Resolve(rctx, id.PID)
			s.store(id, m, time.Now())
		}
		cancel()
	}
	for i := range snap.Processes {
		p := &snap.Processes[i]
		if p.Unit.Unit != "" && p.Unit.State == model.Measured {
			continue
		}
		if m, ok := s.lookup(p.ID, now); ok {
			p.Unit = m
		}
	}
	return snap
}

func (s *unitSource) Detail(ctx context.Context, id model.ProcessID) model.ProcessDetail {
	detail := s.base.Detail(ctx, id)
	if s.resolver == nil || detail.Process.ID != id {
		return detail
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	if m, ok := s.lookup(id, now); ok {
		detail.Process.Unit = m
		return detail
	}
	if ctx.Err() != nil {
		return detail
	}
	rctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	m := s.resolver.Resolve(rctx, id.PID)
	cancel()
	s.store(id, m, time.Now())
	detail.Process.Unit = m
	return detail
}

func (s *unitSource) Threads(ctx context.Context, id model.ProcessID) model.ThreadList {
	return s.base.Threads(ctx, id)
}

func (s *unitSource) ProxyEnv(ctx context.Context, id model.ProcessID) model.ProxyEnvReading {
	if src, ok := s.base.(collector.ProxyEnvSource); ok {
		return src.ProxyEnv(ctx, id)
	}
	return model.ProxyEnvReading{
		State:      model.Unavailable,
		Reason:     "proxy environment collector unavailable",
		ObservedAt: time.Now(),
	}
}
