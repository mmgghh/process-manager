package capture

import (
	"net/netip"
	"sort"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

// FlowKey is the comparable identity of a captured flow.
type FlowKey struct {
	Protocol model.Transport
	Local    netip.AddrPort
	Remote   netip.AddrPort
}

// Flow is the aggregated record for one flow. Sent and Received sum distinct
// observations, and FirstAt/LastAt span the observations retained in the
// capture even when they fall between polling intervals.
type Flow struct {
	FlowKey
	FirstAt      time.Time
	LastAt       time.Time
	Sent         uint64
	Received     uint64
	Coverage     ObservationCoverage
	Observations uint64
}

type observationKey struct {
	Protocol   model.Transport
	Local      netip.AddrPort
	Remote     netip.AddrPort
	AtUnixNano int64
	Sent       uint64
	Received   uint64
}

// Aggregator collects capture observations into per-flow totals and
// deduplicates the same observation reported by overlapping scope filters.
// It is safe for concurrent use.
type Aggregator struct {
	mu           sync.Mutex
	seen         map[observationKey]struct{}
	flows        map[FlowKey]*Flow
	coverage     Coverage
	observations uint64
	maxFlows     int
	flowLimited  bool
}

// NewAggregator creates an empty Aggregator.
func NewAggregator() *Aggregator {
	return &Aggregator{
		seen:  make(map[observationKey]struct{}),
		flows: make(map[FlowKey]*Flow),
	}
}

// NewLimitedAggregator creates an Aggregator that retains at most maxFlows
// distinct flow keys. Once the limit is reached, new flows are refused and
// FlowLimitReached reports true instead of growing memory without bound.
func NewLimitedAggregator(maxFlows int) *Aggregator {
	a := NewAggregator()
	a.maxFlows = maxFlows
	return a
}

// FlowLimitReached reports whether a new flow was refused because maxFlows
// was reached.
func (a *Aggregator) FlowLimitReached() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.flowLimited
}

// Add records an observation. It returns false when the same flow
// observation was already recorded through another filter match.
func (a *Aggregator) Add(obs Observation) bool {
	key := FlowKey{
		Protocol: obs.Protocol,
		Local:    obs.Local,
		Remote:   obs.Remote,
	}
	dedupe := observationKey{
		Protocol:   obs.Protocol,
		Local:      obs.Local,
		Remote:     obs.Remote,
		AtUnixNano: obs.At.UnixNano(),
		Sent:       obs.Sent,
		Received:   obs.Received,
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.seen == nil {
		a.seen = make(map[observationKey]struct{})
	}
	if a.flows == nil {
		a.flows = make(map[FlowKey]*Flow)
	}
	if _, duplicate := a.seen[dedupe]; duplicate {
		return false
	}
	a.seen[dedupe] = struct{}{}

	flow, exists := a.flows[key]
	if !exists {
		if a.maxFlows > 0 && len(a.flows) >= a.maxFlows {
			a.flowLimited = true
			delete(a.seen, dedupe)
			return false
		}
		a.flows[key] = &Flow{
			FlowKey:      key,
			FirstAt:      obs.At,
			LastAt:       obs.At,
			Sent:         obs.Sent,
			Received:     obs.Received,
			Coverage:     obs.Coverage,
			Observations: 1,
		}
	} else {
		if obs.At.Before(flow.FirstAt) {
			flow.FirstAt = obs.At
		}
		if obs.At.After(flow.LastAt) {
			flow.LastAt = obs.At
		}
		flow.Sent += obs.Sent
		flow.Received += obs.Received
		flow.Observations++
	}
	a.observations++
	return true
}

// Apply adds an event's observation and/or coverage snapshot.
func (a *Aggregator) Apply(ev Event) {
	if ev.Observation != nil {
		a.Add(*ev.Observation)
	}
	if ev.Coverage != nil {
		a.SetCoverage(*ev.Coverage)
	}
}

// SetCoverage stores the latest provider-reported coverage snapshot.
func (a *Aggregator) SetCoverage(coverage Coverage) {
	a.mu.Lock()
	a.coverage = coverage
	a.mu.Unlock()
}

// Coverage returns the latest provider-reported coverage snapshot.
func (a *Aggregator) Coverage() Coverage {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.coverage
}

// ObservationCount returns the number of distinct observations recorded.
func (a *Aggregator) ObservationCount() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.observations
}

// Flows returns a deterministic snapshot of retained flows, ordered by first
// observation time and then flow identity.
func (a *Aggregator) Flows() []Flow {
	a.mu.Lock()
	flows := make([]Flow, 0, len(a.flows))
	for _, flow := range a.flows {
		flows = append(flows, *flow)
	}
	a.mu.Unlock()

	sort.Slice(flows, func(i, j int) bool {
		if !flows[i].FirstAt.Equal(flows[j].FirstAt) {
			return flows[i].FirstAt.Before(flows[j].FirstAt)
		}
		if flows[i].Protocol != flows[j].Protocol {
			return flows[i].Protocol < flows[j].Protocol
		}
		if localI, localJ := flows[i].Local.String(), flows[j].Local.String(); localI != localJ {
			return localI < localJ
		}
		return flows[i].Remote.String() < flows[j].Remote.String()
	})
	return flows
}
