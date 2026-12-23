// Package collector provides asynchronous, generation-tagged snapshots for
// the TUI. One refresh may be in flight per scope; stale generations are
// discarded before they reach the interface.
package collector

import (
	"context"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

// Timer is a resettable one-shot timer abstraction used for deterministic
// watch scheduling in tests.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
	Reset(d time.Duration) bool
}

// Clock provides wall time and timers to the coordinator.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

// SystemClock is the production Clock backed by the time package.
type SystemClock struct{}

// Now returns the current wall clock time.
func (SystemClock) Now() time.Time { return time.Now() }

// NewTimer creates a real timer.
func (SystemClock) NewTimer(d time.Duration) Timer {
	return &systemTimer{timer: time.NewTimer(d)}
}

type systemTimer struct {
	timer *time.Timer
}

func (t *systemTimer) C() <-chan time.Time        { return t.timer.C }
func (t *systemTimer) Stop() bool                 { return t.timer.Stop() }
func (t *systemTimer) Reset(d time.Duration) bool { return t.timer.Reset(d) }

// ViewID identifies a top-level lens. It is also used to tag updates and to
// invalidate in-flight work when the active view changes.
type ViewID string

const (
	ViewProcesses ViewID = "processes"
	ViewPorts     ViewID = "ports"
)

// Scope identifies an independently refreshed data scope.
type Scope string

const (
	ScopeList      Scope = "list"
	ScopeDetail    Scope = "detail"
	ScopeSockets   Scope = "sockets"
	ScopeContainer Scope = "container"
	ScopeCapture   Scope = "capture"
)

// Source supplies host inspection data to the coordinator. A real
// *procfs.Reader satisfies Source; tests use deterministic fakes.
type Source interface {
	Snapshot(ctx context.Context) model.ProcessSnapshot
	Detail(ctx context.Context, id model.ProcessID) model.ProcessDetail
	Threads(ctx context.Context, id model.ProcessID) model.ThreadList
}

// Update carries one collection result tagged with its view, scope, target,
// and generation. List updates populate Snapshot; detail updates populate
// Detail and Threads.
type Update struct {
	View       ViewID
	Scope      Scope
	Generation uint64
	Target     model.ProcessID
	ObservedAt time.Time
	Snapshot   *model.ProcessSnapshot
	Detail     *model.ProcessDetail
	Threads    *model.ThreadList

	Sockets        *model.SocketSnapshot
	Owners         model.OwnerMap
	Rates          *model.RateSnapshot
	Containers     *model.ContainerSnapshot
	DockerStatuses []model.DockerEngineStatus
	ProxyEnv       *model.ProxyEnvReading
}
