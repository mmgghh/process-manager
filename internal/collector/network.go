package collector

import (
	"context"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/sockets"
)

// NetworkSource supplies socket and container snapshots to the coordinator.
type NetworkSource interface {
	Sockets(ctx context.Context) (model.SocketSnapshot, model.OwnerMap, model.RateSnapshot)
	Containers(ctx context.Context) (model.ContainerSnapshot, []model.DockerEngineStatus)
}

// ProxyEnvSource is optionally implemented by a process Source to read
// redacted launch proxy settings for the pinned detail target.
type ProxyEnvSource interface {
	ProxyEnv(ctx context.Context, id model.ProcessID) model.ProxyEnvReading
}

// NetworkOptions configures a NetworkCollector. Dump/Containers/Owners are
// injectable for deterministic tests; production wiring uses sockets.Dump,
// procfs ownership scanning, and the GET-only Docker client.
type NetworkOptions struct {
	Root       procfs.Root
	Dump       func(ctx context.Context) (model.SocketSnapshot, error)
	Owners     func(root procfs.Root, snap model.SocketSnapshot, filter sockets.OwnerFilter) model.OwnerMap
	Containers func(ctx context.Context) (model.ContainerSnapshot, []model.DockerEngineStatus)
	Now        func() time.Time
}

// NetworkCollector coordinates socket dumps, ownership joins, TCP rate deltas,
// and Docker container snapshots while keeping prior samples for rates.
type NetworkCollector struct {
	opts NetworkOptions

	mu       chan struct{}
	prev     model.SocketSnapshot
	havePrev bool
}

// NewNetworkCollector creates a NetworkCollector.
func NewNetworkCollector(opts NetworkOptions) *NetworkCollector {
	lock := make(chan struct{}, 1)
	lock <- struct{}{}
	return &NetworkCollector{opts: opts, mu: lock}
}

func (n *NetworkCollector) lock()   { <-n.mu }
func (n *NetworkCollector) unlock() { n.mu <- struct{}{} }

func (n *NetworkCollector) now() time.Time {
	if n.opts.Now != nil {
		return n.opts.Now()
	}
	return time.Now()
}

// Sockets dumps sockets, resolves visible owners, and computes TCP rate deltas
// against the previous dump. UDP sockets never receive a TCP rate entry.
func (n *NetworkCollector) Sockets(ctx context.Context) (model.SocketSnapshot, model.OwnerMap, model.RateSnapshot) {
	dump := n.opts.Dump
	if dump == nil {
		dump = sockets.Dump
	}
	now := n.now()
	snap, err := dump(ctx)
	if snap.ObservedAt.IsZero() {
		snap.ObservedAt = now
	}
	if err != nil || snap.State != model.Measured {
		if snap.State == model.Measured {
			snap.State = model.Incomplete
		}
		if snap.Reason == "" {
			if err != nil {
				snap.Reason = err.Error()
			} else {
				snap.Reason = "socket dump unavailable"
			}
		}
		rate := model.RateSnapshot{
			State:      snap.State,
			Reason:     snap.Reason,
			ObservedAt: snap.ObservedAt,
			Rates:      map[model.SocketID]model.SocketRate{},
		}
		return snap, nil, rate
	}
	ownersFn := n.opts.Owners
	if ownersFn == nil {
		ownersFn = sockets.Owners
	}
	root := n.opts.Root
	if root == "" {
		root = procfs.Root("/proc")
	}
	owners := ownersFn(root, snap, sockets.OwnerFilter{})
	if owners == nil {
		owners = model.OwnerMap{}
	}
	n.lock()
	prev := n.prev
	havePrev := n.havePrev
	n.prev = snap
	n.havePrev = true
	n.unlock()
	if !havePrev {
		prev = model.SocketSnapshot{}
	}
	rates := sockets.SocketRates(prev, snap, owners)
	return snap, owners, rates
}

// Containers returns the current Docker container snapshot and discovery
// statuses from the configured container source.
func (n *NetworkCollector) Containers(ctx context.Context) (model.ContainerSnapshot, []model.DockerEngineStatus) {
	if n.opts.Containers == nil {
		return model.ContainerSnapshot{
			State:      model.Unavailable,
			Reason:     "docker engine not configured",
			ObservedAt: n.now(),
		}, nil
	}
	snap, statuses := n.opts.Containers(ctx)
	if snap.ObservedAt.IsZero() {
		snap.ObservedAt = n.now()
	}
	return snap, statuses
}
