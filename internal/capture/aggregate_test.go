package capture_test

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

func TestCaptureShortFlowWithinInterval(t *testing.T) {
	at := time.Date(2026, 12, 23, 3, 0, 0, 250_000_000, time.UTC)
	obs := capture.Observation{
		At:       at,
		Protocol: model.TransportTCP,
		Local:    netip.MustParseAddrPort("127.0.0.1:45678"),
		Remote:   netip.MustParseAddrPort("127.0.0.1:8080"),
		Sent:     120,
		Received: 480,
		Coverage: capture.CoverageObservedInScope,
	}
	fake := capture.NewFakeProvider(availableCapabilities(), capture.Event{Observation: &obs})
	stream, err := fake.Capture(context.Background(), validRequest())
	if err != nil {
		t.Fatalf("Capture error = %v", err)
	}
	events := collectEvents(t, stream)
	if len(events) != 2 {
		t.Fatalf("events = %+v, want observation and completed summary", events)
	}
	got := events[0].Observation
	if got == nil || !got.At.Equal(at) || got.Protocol != model.TransportTCP ||
		got.Local != obs.Local || got.Remote != obs.Remote ||
		got.Sent != 120 || got.Received != 480 || got.Coverage != capture.CoverageObservedInScope {
		t.Fatalf("short flow observation = %+v, want %+v", got, obs)
	}
	summary := events[1].Summary
	if summary == nil || summary.Reason != capture.ReasonCompleted {
		t.Fatalf("summary = %+v, want completed", summary)
	}
	if summary.Observations != 1 || summary.Flows != 1 {
		t.Fatalf("summary counts = %d observations, %d flows; want 1/1", summary.Observations, summary.Flows)
	}

	agg := capture.NewAggregator()
	for _, ev := range events {
		agg.Apply(ev)
	}
	flows := agg.Flows()
	if len(flows) != 1 {
		t.Fatalf("aggregated flows = %+v, want 1 retained flow", flows)
	}
	flow := flows[0]
	if flow.Protocol != model.TransportTCP || flow.Local != obs.Local || flow.Remote != obs.Remote {
		t.Fatalf("flow identity = %+v, want %+v", flow, obs)
	}
	if !flow.FirstAt.Equal(at) || !flow.LastAt.Equal(at) {
		t.Fatalf("flow times = %v..%v, want %v", flow.FirstAt, flow.LastAt, at)
	}
	if flow.Sent != 120 || flow.Received != 480 || flow.Coverage != capture.CoverageObservedInScope {
		t.Fatalf("flow totals = %+v", flow)
	}
}

func TestCaptureDeduplicatesFlowAcrossFilters(t *testing.T) {
	agg := capture.NewAggregator()
	firstAt := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	secondAt := firstAt.Add(500 * time.Millisecond)

	obs := capture.Observation{
		At:       firstAt,
		Protocol: model.TransportUDP,
		Local:    netip.MustParseAddrPort("[2001:db8::1]:5353"),
		Remote:   netip.MustParseAddrPort("[2001:db8::2]:53"),
		Sent:     200,
		Received: 300,
		Coverage: capture.CoverageShared,
	}
	coverage := capture.Coverage{ObservedInScope: 1, Shared: 1, Dropped: 2}
	if !agg.Add(obs) {
		t.Fatal("first observation was rejected as duplicate")
	}
	// The same flow record arriving through a second overlapping filter match
	// must not double-count bytes or observations.
	if agg.Add(obs) {
		t.Fatal("duplicate observation across filters was accepted")
	}
	agg.Apply(capture.Event{Coverage: &coverage})
	if agg.ObservationCount() != 1 {
		t.Fatalf("ObservationCount = %d, want 1", agg.ObservationCount())
	}
	if agg.Coverage() != coverage {
		t.Fatalf("Coverage = %+v, want %+v", agg.Coverage(), coverage)
	}

	firstFlows := agg.Flows()
	if len(firstFlows) != 1 {
		t.Fatalf("flows = %+v, want 1", firstFlows)
	}
	if firstFlows[0].Sent != 200 || firstFlows[0].Received != 300 || firstFlows[0].Observations != 1 {
		t.Fatalf("flow after duplicate = %+v, want bytes counted once", firstFlows[0])
	}

	later := obs
	later.At = secondAt
	later.Sent = 50
	later.Received = 75
	if !agg.Add(later) {
		t.Fatal("distinct later observation was rejected as duplicate")
	}
	other := obs
	other.Remote = netip.MustParseAddrPort("[2001:db8::2]:5354")
	other.Sent = 10
	other.Received = 20
	if !agg.Add(other) {
		t.Fatal("distinct flow was rejected as duplicate")
	}

	flows := agg.Flows()
	if len(flows) != 2 {
		t.Fatalf("flows after adding distinct endpoints = %+v, want 2", flows)
	}
	var shared, otherFlow capture.Flow
	for _, flow := range flows {
		if flow.Remote == other.Remote {
			otherFlow = flow
		} else {
			shared = flow
		}
	}
	if shared.Sent != 250 || shared.Received != 375 || shared.Observations != 2 {
		t.Fatalf("aggregated shared flow = %+v, want 250/375 over 2 observations", shared)
	}
	if !shared.FirstAt.Equal(firstAt) || !shared.LastAt.Equal(secondAt) {
		t.Fatalf("shared flow interval = %v..%v, want %v..%v", shared.FirstAt, shared.LastAt, firstAt, secondAt)
	}
	if otherFlow.Sent != 10 || otherFlow.Received != 20 || otherFlow.Observations != 1 {
		t.Fatalf("other flow = %+v, want 10/20 over 1 observation", otherFlow)
	}
	if agg.ObservationCount() != 3 {
		t.Fatalf("ObservationCount = %d, want 3", agg.ObservationCount())
	}
}
