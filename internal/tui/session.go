package tui

import (
	"context"
	"fmt"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/proxy"
)

const (
	SessionHeartbeatInterval = 5 * time.Second
	SessionRefreshInterval   = time.Second
)

type helperSession struct {
	client        *access.Client
	grant         access.ScopeGrant
	scope         access.ScopeRequest
	kind          access.ScopeKind
	gen           uint64
	view          interface{}
	key           string
	openedAt      time.Time
	lastRefresh   time.Time
	lastHeartbeat time.Time
	expiresAt     time.Time
	pendingFetch  bool
	fetchInFlight bool
}

// sessionFetch is a snapshot of one approved helper fetch request.
type sessionFetch struct {
	Generation uint64
	Key        string
	Kind       access.ScopeKind
	Scope      access.ScopeRequest
	Client     *access.Client
}

// SessionResultEvent delivers an asynchronous helper result tagged with the
// session generation and target. Stale generations are ignored.
type SessionResultEvent struct {
	Generation uint64
	Target     model.CaptureTarget
	Detail     *model.ProcessDetail
	Threads    *model.ThreadList
	Sockets    *access.SocketResult
	Proxy      *model.ProxyEnvReading
	Container  *model.ContainerSnapshot
	Err        error
}

func (SessionResultEvent) isEvent() {}

// HeartbeatResultEvent reports the outcome of one 5-second helper ping.
type HeartbeatResultEvent struct {
	Generation uint64
	Err        error
}

func (HeartbeatResultEvent) isEvent() {}

func (a *App) clearHelperOverlay() {
	a.helperDetail = nil
	a.helperDetailTarget = model.ProcessID{}
	a.helperThreads = nil
	a.helperThreadsTarget = model.ProcessID{}
	a.helperProxy = nil
	a.helperProxyTarget = model.ProcessID{}
	a.helperSockets = nil
	a.helperOwners = nil
	a.helperContainers = nil
}

func (a *App) endSession(reason string) {
	if a.session != nil {
		client := a.session.client
		a.session = nil
		if client != nil {
			_ = client.Close()
		}
	}
	a.clearHelperOverlay()
	a.sessionReason = reason
	a.sessionFetchInFlight = false
	a.viewGen++
	a.dirty = true
}

// noteViewChange invalidates the view generation and ends any active helper
// session. It is called on navigation and selection changes.
func (a *App) noteViewChange(reason string) {
	if a.session != nil {
		a.endSession(reason)
		return
	}
	a.clearHelperOverlay()
	a.viewGen++
}

func (a *App) helperValid() bool {
	return a.session != nil && a.session.gen == a.viewGen && a.sessionKey() == a.session.key
}

func (a *App) buildSessionFetch() sessionFetch {
	if a.session == nil {
		return sessionFetch{}
	}
	return sessionFetch{
		Generation: a.session.gen,
		Key:        a.session.key,
		Kind:       a.session.kind,
		Scope:      a.session.scope,
		Client:     a.session.client,
	}
}

// TakeSessionFetch consumes the pending fetch request for the active session.
func (a *App) TakeSessionFetch() (sessionFetch, bool) {
	if a.session == nil || !a.helperValid() || a.session.client == nil {
		return sessionFetch{}, false
	}
	if !a.session.pendingFetch {
		return sessionFetch{}, false
	}
	a.session.pendingFetch = false
	a.session.fetchInFlight = true
	a.sessionFetchInFlight = true
	return a.buildSessionFetch(), true
}

func executeSessionFetch(ctx context.Context, fetch sessionFetch) SessionResultEvent {
	res := SessionResultEvent{Generation: fetch.Generation}
	if fetch.Client == nil {
		res.Err = fmt.Errorf("helper session closed")
		return res
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	switch fetch.Kind {
	case access.ScopeProcess:
		detail, err := fetch.Client.Detail(fetchCtx)
		if err != nil {
			res.Err = err
			return res
		}
		threads, err := fetch.Client.Threads(fetchCtx)
		if err != nil {
			res.Err = err
			return res
		}
		sockets, err := fetch.Client.Sockets(fetchCtx)
		if err != nil {
			res.Err = err
			return res
		}
		proxyEnv, err := fetch.Client.Proxy(fetchCtx)
		if err != nil {
			res.Err = err
			return res
		}
		res.Detail = &detail
		res.Threads = &threads
		res.Sockets = &sockets
		res.Proxy = &proxyEnv
	case access.ScopePort:
		sockets, err := fetch.Client.Sockets(fetchCtx)
		if err != nil {
			res.Err = err
			return res
		}
		res.Sockets = &sockets
	case access.ScopeContainer:
		snapshot, err := fetch.Client.Container(fetchCtx)
		if err != nil {
			res.Err = err
			return res
		}
		sockets, err := fetch.Client.Sockets(fetchCtx)
		if err != nil {
			res.Err = err
			return res
		}
		res.Container = &snapshot
		res.Sockets = &sockets
	default:
		res.Err = fmt.Errorf("unsupported helper scope")
	}
	return res
}

// RefreshSession performs one synchronous approved helper refresh. It is a no-op
// while paused, and never calls the helper for another view or target.
func (a *App) RefreshSession(ctx context.Context) error {
	if a.session == nil || a.paused {
		return nil
	}
	if !a.helperValid() {
		a.endSession("target changed")
		return nil
	}
	fetch := a.buildSessionFetch()
	a.session.pendingFetch = false
	a.session.fetchInFlight = true
	a.sessionFetchInFlight = true
	res := executeSessionFetch(ctx, fetch)
	a.applySessionResult(res)
	return res.Err
}

// applySessionResult applies a tagged helper result only when it still matches
// the active session generation, view identity, and target.
func (a *App) applySessionResult(res SessionResultEvent) []Effect {
	if a.session == nil {
		return nil
	}
	if res.Generation != a.viewGen || res.Generation != a.session.gen || a.sessionKey() != a.session.key {
		return nil
	}
	a.session.fetchInFlight = false
	a.sessionFetchInFlight = false
	if res.Err != nil {
		a.endSession("helper connection lost")
		return nil
	}
	target := model.ProcessID{}
	if a.session.scope.Process != nil {
		target = *a.session.scope.Process
	}
	if res.Detail != nil {
		d := *res.Detail
		if d.Process.ID.IsZero() {
			d.Process.ID = target
		}
		a.helperDetail = &d
		a.helperDetailTarget = target
		if !target.IsZero() && d.Process.ID == target {
			a.helperDetailTarget = target
		}
		if d.Process.ID != (model.ProcessID{}) {
			a.helperDetailTarget = d.Process.ID
		}
	}
	if res.Threads != nil {
		th := *res.Threads
		a.helperThreads = &th
		a.helperThreadsTarget = target
	}
	if res.Proxy != nil {
		p := *res.Proxy
		p.Settings = proxy.SanitizeSettings(p.Settings)
		a.helperProxy = &p
		a.helperProxyTarget = target
	}
	if res.Sockets != nil {
		sock := res.Sockets.Snapshot
		a.helperSockets = &sock
		owners := model.OwnerMap{}
		for id, list := range res.Sockets.Owners {
			owners[id] = append([]model.ProcessID(nil), list...)
		}
		a.helperOwners = owners
		a.rebuildPortRows()
		a.refreshProxyEvidence()
	}
	if res.Container != nil {
		c := *res.Container
		a.helperContainers = &c
	}
	a.dirty = true
	return nil
}

func (a *App) tickSession(now time.Time) []Effect {
	if a.session == nil {
		return nil
	}
	if !a.helperValid() {
		a.endSession("target changed")
		return nil
	}
	if !now.Before(a.session.expiresAt) {
		a.endSession("session expired")
		return nil
	}
	if a.session.client != nil {
		select {
		case <-a.session.client.Done():
			a.endSession("helper connection lost")
			return nil
		default:
		}
	}
	var effects []Effect
	if now.Sub(a.session.lastHeartbeat) >= SessionHeartbeatInterval {
		a.session.lastHeartbeat = now
		effects = append(effects, HeartbeatEffect{Generation: a.session.gen})
	}
	if !a.paused && now.Sub(a.session.lastRefresh) >= SessionRefreshInterval && !a.session.fetchInFlight {
		a.session.lastRefresh = now
		a.session.pendingFetch = true
		effects = append(effects, SessionRefreshEffect{Generation: a.session.gen})
	}
	return effects
}

// PingSession sends the 5-second helper heartbeat synchronously (used by the
// runtime and deterministic tests). A ping failure ends the scoped session.
func (a *App) PingSession(ctx context.Context) error {
	if a.session == nil || a.session.client == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	gen := a.session.gen
	_, err := a.session.client.Ping(pingCtx)
	a.Update(HeartbeatResultEvent{Generation: gen, Err: err})
	return err
}

func (a *App) takeSessionHeartbeat(gen uint64) (*access.Client, uint64, bool) {
	if a.session == nil || !a.helperValid() || a.session.client == nil || a.session.gen != gen {
		return nil, 0, false
	}
	return a.session.client, gen, true
}

func (a *App) applyHeartbeatResult(ev HeartbeatResultEvent) []Effect {
	if a.session == nil || ev.Generation != a.session.gen || ev.Generation != a.viewGen {
		return nil
	}
	if ev.Err != nil {
		a.endSession("helper connection lost")
	}
	return nil
}

func (a *App) effectiveDetail() (model.ProcessDetail, bool) {
	base := a.detail
	haveBase := a.detailLoaded && a.detailID == a.selected
	if a.helperValid() && a.helperDetail != nil && a.helperDetailTarget == a.selected {
		d := *a.helperDetail
		if d.Process.ID.IsZero() || d.Process.ID != a.selected {
			if haveBase {
				d.Process = base.Process
			} else if p, ok := a.selectedProcess(); ok {
				d.Process = p
			}
			d.Process.ID = a.selected
		}
		return d, true
	}
	if haveBase {
		return base, true
	}
	return model.ProcessDetail{}, false
}

func (a *App) effectiveThreads() (model.ThreadList, bool) {
	if a.helperValid() && a.helperThreads != nil && (a.helperThreadsTarget.IsZero() || a.helperThreadsTarget == a.selected) {
		return *a.helperThreads, true
	}
	if a.threadsLoaded {
		return a.threads, true
	}
	return model.ThreadList{}, false
}

func (a *App) effectiveProxyEnv(proc model.Process) (model.ProxyEnvReading, bool) {
	if a.helperValid() && a.helperProxy != nil && (a.helperProxyTarget.IsZero() || a.helperProxyTarget == proc.ID) {
		env := *a.helperProxy
		env.Settings = proxy.SanitizeSettings(env.Settings)
		return env, true
	}
	if a.haveProxyEnv && a.proxyEnvFor == proc.ID {
		return a.proxyEnv, true
	}
	return model.ProxyEnvReading{}, false
}

func (a *App) effectiveSocketSnapshot() model.SocketSnapshot {
	if a.helperValid() && a.helperSockets != nil {
		return *a.helperSockets
	}
	return a.sockets
}
