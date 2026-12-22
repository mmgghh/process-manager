package capture

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

// FakeProvider is a deterministic, scripted Provider for contract tests.
// Configure it before starting captures; fields other than the unexported
// request log are read when Capture starts.
type FakeProvider struct {
	Capabilities    Capabilities
	ProbeErr        error
	Script          []Event
	HoldUntilCancel bool
	// CaptureFunc, when set, drives the output channel for a capture instead
	// of Script. It is responsible for honoring ctx and emitting a terminal
	// summary before returning; FakeProvider closes the channel afterward.
	CaptureFunc func(ctx context.Context, req CaptureRequest, out chan<- Event)

	mu       sync.Mutex
	requests []CaptureRequest
}

// NewFakeProvider builds a fake provider with a copied capabilities value and
// scripted events.
func NewFakeProvider(caps Capabilities, script ...Event) *FakeProvider {
	clonedScript := make([]Event, len(script))
	for i := range script {
		clonedScript[i] = cloneEvent(script[i])
	}
	return &FakeProvider{
		Capabilities: cloneCapabilities(caps),
		Script:       clonedScript,
	}
}

// Probe returns the configured capabilities or probe error.
func (f *FakeProvider) Probe(ctx context.Context) (Capabilities, error) {
	if err := ctx.Err(); err != nil {
		return Capabilities{}, err
	}
	if f.ProbeErr != nil {
		return Capabilities{}, f.ProbeErr
	}
	return cloneCapabilities(f.Capabilities), nil
}

// Capture validates and normalizes req, then streams the configured script.
// Unavailable capabilities yield a provider_unavailable terminal summary, not
// a successful empty capture.
func (f *FakeProvider) Capture(ctx context.Context, req CaptureRequest) (<-chan Event, error) {
	normalized, err := NormalizeRequest(req)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	f.mu.Lock()
	f.requests = append(f.requests, cloneRequest(normalized))
	f.mu.Unlock()

	caps := cloneCapabilities(f.Capabilities)
	probeErr := f.ProbeErr
	script := make([]Event, len(f.Script))
	for i := range f.Script {
		script[i] = cloneEvent(f.Script[i])
	}
	hold := f.HoldUntilCancel
	hook := f.CaptureFunc

	out := make(chan Event)
	go func() {
		defer close(out)

		started := time.Now()
		summary := func(reason CompletionReason, agg *Aggregator, message string) *CaptureSummary {
			var coverage Coverage
			var observations, flows uint64
			if agg != nil {
				coverage = agg.Coverage()
				observations = agg.ObservationCount()
				flows = uint64(len(agg.Flows()))
			}
			ended := time.Now()
			return &CaptureSummary{
				Reason:       reason,
				Message:      message,
				Provider:     caps.Provider,
				ByteScope:    caps.ByteScope,
				StartedAt:    started,
				EndedAt:      ended,
				Duration:     normalized.Duration,
				Observations: observations,
				Flows:        flows,
				Coverage:     coverage,
			}
		}

		if probeErr != nil {
			out <- Event{Summary: summary(ReasonProviderError, nil, "capture provider probe failed")}
			return
		}
		if !caps.Available {
			out <- Event{Summary: summary(ReasonProviderUnavailable, nil, "capture provider unavailable")}
			return
		}

		if hook != nil {
			hook(ctx, normalized, out)
			return
		}

		agg := NewAggregator()
		emit := func(ev Event) bool {
			select {
			case out <- ev:
				if ev.Observation != nil {
					agg.Add(*ev.Observation)
				}
				if ev.Coverage != nil {
					agg.SetCoverage(*ev.Coverage)
				}
				return true
			case <-ctx.Done():
				return false
			}
		}

		for _, ev := range script {
			if ev.Summary != nil {
				select {
				case out <- cloneEvent(ev):
				case <-ctx.Done():
					out <- Event{Summary: summary(cancelReason(ctx), agg, "capture stopped")}
				}
				return
			}
			if !emit(cloneEvent(ev)) {
				out <- Event{Summary: summary(cancelReason(ctx), agg, "capture stopped")}
				return
			}
		}

		if hold {
			<-ctx.Done()
			out <- Event{Summary: summary(cancelReason(ctx), agg, "capture stopped")}
			return
		}
		if err := ctx.Err(); err != nil {
			out <- Event{Summary: summary(cancelReason(ctx), agg, "capture stopped")}
			return
		}

		out <- Event{Summary: summary(ReasonCompleted, agg, "")}
	}()

	return out, nil
}

// Requests returns the normalized requests accepted by Capture, in order.
func (f *FakeProvider) Requests() []CaptureRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]CaptureRequest, len(f.requests))
	for i := range f.requests {
		out[i] = cloneRequest(f.requests[i])
	}
	return out
}

// LastRequest returns the most recently accepted normalized request.
func (f *FakeProvider) LastRequest() (CaptureRequest, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return CaptureRequest{}, false
	}
	return cloneRequest(f.requests[len(f.requests)-1]), true
}

func cancelReason(ctx context.Context) CompletionReason {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ReasonExpired
	}
	return ReasonCancelled
}

func cloneCapabilities(capabilities Capabilities) Capabilities {
	out := capabilities
	if capabilities.Reasons != nil {
		out.Reasons = append([]model.Reading[string](nil), capabilities.Reasons...)
	}
	return out
}

func cloneRequest(req CaptureRequest) CaptureRequest {
	out := req
	if req.Protocols != nil {
		out.Protocols = append([]model.Transport(nil), req.Protocols...)
	}
	return out
}

func cloneEvent(ev Event) Event {
	var out Event
	if ev.Observation != nil {
		observation := *ev.Observation
		out.Observation = &observation
	}
	if ev.Coverage != nil {
		coverage := *ev.Coverage
		out.Coverage = &coverage
	}
	if ev.Summary != nil {
		summary := *ev.Summary
		out.Summary = &summary
	}
	return out
}
