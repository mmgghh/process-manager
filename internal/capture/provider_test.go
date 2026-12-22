package capture_test

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

func validProcessTarget() model.CaptureTarget {
	return model.CaptureTarget{
		Process: &model.ProcessID{
			BootID:     "boot-a",
			PID:        4242,
			StartTicks: 123456,
		},
	}
}

func validContainerID() string {
	return "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}

func validPortTarget() model.CaptureTarget {
	return model.CaptureTarget{
		Port: &model.PortScope{
			NetNSInode: 1,
			Protocols:  []model.Transport{model.TransportTCP, model.TransportUDP},
			LocalPort:  8080,
			BindAddr:   netip.MustParseAddr("127.0.0.1"),
		},
	}
}

func validContainerTarget() model.CaptureTarget {
	return model.CaptureTarget{
		Container: &model.ContainerScope{
			EngineSocket: "/run/user/1000/docker.sock",
			ContainerID:  validContainerID(),
			StartedAt:    time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC),
			InitProcess: model.ProcessID{
				BootID:     "boot-a",
				PID:        900,
				StartTicks: 555,
			},
			CgroupID:   77,
			NetNSInode: 88,
		},
	}
}

func validRequest() capture.CaptureRequest {
	return capture.CaptureRequest{Target: validProcessTarget()}
}

func availableCapabilities() capture.Capabilities {
	return capture.Capabilities{
		Available: true,
		Provider:  "fake",
		ByteScope: capture.ByteScopeNetworkBytes,
	}
}

func collectEvents(t *testing.T, ch <-chan capture.Event) []capture.Event {
	t.Helper()
	if ch == nil {
		t.Fatal("Capture returned a nil channel")
	}
	var events []capture.Event
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return events
			}
			events = append(events, ev)
		case <-deadline:
			t.Fatal("capture stream did not close")
		}
	}
}

func TestCaptureDefaultDuration(t *testing.T) {
	req := validRequest()
	normalized, err := capture.NormalizeRequest(req)
	if err != nil {
		t.Fatalf("NormalizeRequest(valid) error = %v", err)
	}
	if normalized.Duration != 10*time.Second {
		t.Fatalf("default Duration = %v, want 10s", normalized.Duration)
	}
	if !reflect.DeepEqual(normalized.Protocols, []model.Transport{model.TransportTCP, model.TransportUDP}) {
		t.Fatalf("default Protocols = %v, want TCP and UDP", normalized.Protocols)
	}
	if req.Duration != 0 || req.Protocols != nil {
		t.Fatalf("NormalizeRequest mutated its input: %+v", req)
	}

	fake := capture.NewFakeProvider(availableCapabilities())
	stream, err := fake.Capture(context.Background(), req)
	if err != nil {
		t.Fatalf("Capture error = %v", err)
	}
	events := collectEvents(t, stream)
	if len(events) == 0 || events[len(events)-1].Summary == nil {
		t.Fatalf("stream did not end with a Summary: %+v", events)
	}
	last, ok := fake.LastRequest()
	if !ok {
		t.Fatal("FakeProvider did not record the request")
	}
	if last.Duration != 10*time.Second {
		t.Fatalf("FakeProvider received Duration = %v, want 10s", last.Duration)
	}
	if !reflect.DeepEqual(last.Protocols, []model.Transport{model.TransportTCP, model.TransportUDP}) {
		t.Fatalf("FakeProvider received Protocols = %v, want TCP and UDP", last.Protocols)
	}
}

func TestCaptureRejectsInvalidDurationAndFilters(t *testing.T) {
	zoneAddr := netip.MustParseAddr("fe80::1%eth0")
	bothTargets := validProcessTarget()
	bothTargets.Port = validPortTarget().Port

	badProcess := model.CaptureTarget{Process: &model.ProcessID{BootID: "boot-a", PID: 42}}
	badContainer := validContainerTarget()
	badContainer.Container.ContainerID = "abc123"
	badPort := validPortTarget()
	badPort.Port.LocalPort = 0
	badNetNS := validPortTarget()
	badNetNS.Port.NetNSInode = 0
	badBind := validPortTarget()
	badBind.Port.BindAddr = netip.Addr{}

	cases := []struct {
		name string
		req  capture.CaptureRequest
		want error
	}{
		{"missing target", capture.CaptureRequest{}, capture.ErrInvalidTarget},
		{"multiple targets", capture.CaptureRequest{Target: bothTargets}, capture.ErrInvalidTarget},
		{"missing start ticks", capture.CaptureRequest{Target: badProcess}, capture.ErrInvalidTarget},
		{"short container id", capture.CaptureRequest{Target: badContainer}, capture.ErrInvalidTarget},
		{"zero local port", capture.CaptureRequest{Target: badPort}, capture.ErrInvalidTarget},
		{"zero netns", capture.CaptureRequest{Target: badNetNS}, capture.ErrInvalidTarget},
		{"invalid bind addr", capture.CaptureRequest{Target: badBind}, capture.ErrInvalidTarget},
		{"negative duration", capture.CaptureRequest{Target: validProcessTarget(), Duration: -time.Second}, capture.ErrInvalidDuration},
		{"too short duration", capture.CaptureRequest{Target: validProcessTarget(), Duration: 999 * time.Millisecond}, capture.ErrInvalidDuration},
		{"too long duration", capture.CaptureRequest{Target: validProcessTarget(), Duration: 60*time.Second + time.Nanosecond}, capture.ErrInvalidDuration},
		{"unknown protocol", capture.CaptureRequest{Target: validProcessTarget(), Protocols: []model.Transport{"icmp"}}, capture.ErrInvalidProtocol},
		{"duplicate protocol", capture.CaptureRequest{Target: validProcessTarget(), Protocols: []model.Transport{model.TransportTCP, model.TransportTCP}}, capture.ErrInvalidProtocol},
		{"remote address with zone", capture.CaptureRequest{Target: validProcessTarget(), RemoteAddr: zoneAddr}, capture.ErrInvalidFilter},
		{"invalid port scope protocol", capture.CaptureRequest{Target: func() model.CaptureTarget {
			target := validPortTarget()
			target.Port.Protocols = []model.Transport{"sctp"}
			return target
		}()}, capture.ErrInvalidTarget},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := capture.NormalizeRequest(tc.req); !errors.Is(err, tc.want) {
				t.Fatalf("NormalizeRequest error = %v, want %v", err, tc.want)
			}
			fake := capture.NewFakeProvider(availableCapabilities())
			stream, err := fake.Capture(context.Background(), tc.req)
			if !errors.Is(err, tc.want) {
				t.Fatalf("FakeProvider.Capture error = %v, want %v", err, tc.want)
			}
			if stream != nil {
				t.Fatal("FakeProvider.Capture returned a stream for an invalid request")
			}
			if _, ok := fake.LastRequest(); ok {
				t.Fatal("FakeProvider recorded an invalid request")
			}
		})
	}

	validRequests := []capture.CaptureRequest{
		{Target: validProcessTarget(), Duration: time.Second},
		{Target: validProcessTarget(), Duration: 60 * time.Second},
		{Target: validProcessTarget(), Protocols: []model.Transport{model.TransportUDP}},
		{Target: validProcessTarget(), RemoteAddr: netip.MustParseAddr("2001:db8::1"), RemotePort: 443},
		{Target: validPortTarget()},
		{Target: validContainerTarget()},
	}
	for i, req := range validRequests {
		if _, err := capture.NormalizeRequest(req); err != nil {
			t.Errorf("valid request %d rejected: %v", i, err)
		}
	}
}

func TestCaptureCompletionReasons(t *testing.T) {
	reasons := []capture.CompletionReason{
		capture.ReasonCompleted,
		capture.ReasonCancelled,
		capture.ReasonExpired,
		capture.ReasonTargetExited,
		capture.ReasonProviderUnavailable,
		capture.ReasonProviderError,
	}
	seen := make(map[capture.CompletionReason]bool, len(reasons))
	seenText := make(map[string]bool, len(reasons))
	for _, reason := range reasons {
		if seen[reason] {
			t.Errorf("duplicate completion reason %q", reason)
		}
		seen[reason] = true
		if !reason.Valid() {
			t.Errorf("CompletionReason(%q).Valid() = false", reason)
		}
		if string(reason) == "" || reason.String() != string(reason) {
			t.Errorf("CompletionReason.String() = %q, want %q", reason.String(), string(reason))
		}
		if seenText[reason.String()] {
			t.Errorf("duplicate completion reason text %q", reason.String())
		}
		seenText[reason.String()] = true
	}
	if capture.CompletionReason("unknown").Valid() {
		t.Error("unknown completion reason reported Valid")
	}

	for _, reason := range reasons {
		t.Run(string(reason), func(t *testing.T) {
			fake := capture.NewFakeProvider(availableCapabilities(), capture.Event{
				Summary: &capture.CaptureSummary{Reason: reason, Message: "scripted terminal summary"},
			})
			stream, err := fake.Capture(context.Background(), validRequest())
			if err != nil {
				t.Fatalf("Capture error = %v", err)
			}
			events := collectEvents(t, stream)
			if len(events) != 1 || events[0].Summary == nil {
				t.Fatalf("events = %+v, want a single terminal Summary", events)
			}
			if events[0].Summary.Reason != reason {
				t.Fatalf("summary reason = %q, want %q", events[0].Summary.Reason, reason)
			}
		})
	}

	// A script without an explicit summary still ends with a completed summary.
	fake := capture.NewFakeProvider(availableCapabilities())
	stream, err := fake.Capture(context.Background(), validRequest())
	if err != nil {
		t.Fatalf("Capture error = %v", err)
	}
	events := collectEvents(t, stream)
	if len(events) != 1 || events[0].Summary == nil || events[0].Summary.Reason != capture.ReasonCompleted {
		t.Fatalf("default stream = %+v, want terminal completed summary", events)
	}
}

func TestCaptureReportsDropsAndUnavailable(t *testing.T) {
	unavailable := capture.NewFakeProvider(capture.Capabilities{
		Available: false,
		Provider:  "fake",
		ByteScope: capture.ByteScopeSocketAppBytes,
		Reasons: []model.Reading[string]{
			{State: model.Unavailable, Reason: "backend tool missing"},
			{State: model.Denied, Reason: "insufficient privileges"},
		},
	})
	caps, err := unavailable.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe error = %v", err)
	}
	if caps.Available {
		t.Fatal("unavailable provider reported Available")
	}
	if len(caps.Reasons) != 2 || caps.Reasons[0].State != model.Unavailable || caps.Reasons[1].State != model.Denied {
		t.Fatalf("capability reasons not preserved: %+v", caps.Reasons)
	}

	stream, err := unavailable.Capture(context.Background(), validRequest())
	if err != nil {
		t.Fatalf("Capture unavailable error = %v", err)
	}
	events := collectEvents(t, stream)
	if len(events) == 0 {
		t.Fatal("unavailable provider produced no events")
	}
	for _, ev := range events {
		if ev.Observation != nil {
			t.Fatal("unavailable provider emitted an observation")
		}
	}
	summary := events[len(events)-1].Summary
	if summary == nil || summary.Reason != capture.ReasonProviderUnavailable {
		t.Fatalf("unavailable terminal summary = %+v, want provider_unavailable", summary)
	}
	if summary.Reason == capture.ReasonCompleted {
		t.Fatal("unavailable provider produced a successful completion")
	}

	probeErr := errors.New("probe failed")
	failingProbe := capture.NewFakeProvider(availableCapabilities())
	failingProbe.ProbeErr = probeErr
	if _, err := failingProbe.Probe(context.Background()); !errors.Is(err, probeErr) {
		t.Fatalf("Probe error = %v, want %v", err, probeErr)
	}

	local := netip.MustParseAddrPort("127.0.0.1:41000")
	remote := netip.MustParseAddrPort("127.0.0.1:443")
	obs := capture.Observation{
		At:       time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC),
		Protocol: model.TransportTCP,
		Local:    local,
		Remote:   remote,
		Sent:     64,
		Received: 128,
		Coverage: capture.CoverageObservedInScope,
	}
	coverage := capture.Coverage{
		ObservedInScope: 1,
		Shared:          2,
		Unowned:         3,
		Aggregated:      4,
		Dropped:         5,
	}
	dropping := capture.NewFakeProvider(availableCapabilities(),
		capture.Event{Observation: &obs},
		capture.Event{Coverage: &coverage},
	)
	stream, err = dropping.Capture(context.Background(), validRequest())
	if err != nil {
		t.Fatalf("Capture error = %v", err)
	}
	events = collectEvents(t, stream)
	if len(events) != 3 {
		t.Fatalf("events = %+v, want observation, coverage, summary", events)
	}
	if events[0].Observation == nil || events[0].Observation.Sent != 64 || events[0].Observation.Received != 128 {
		t.Fatalf("observation event = %+v", events[0])
	}
	if events[1].Coverage == nil || *events[1].Coverage != coverage {
		t.Fatalf("coverage event = %+v, want %+v", events[1].Coverage, coverage)
	}
	summary = events[2].Summary
	if summary == nil || summary.Reason != capture.ReasonCompleted {
		t.Fatalf("summary = %+v, want completed", summary)
	}
	if summary.Coverage.Dropped != 5 || summary.Coverage.Unowned != 3 || summary.Coverage.Shared != 2 {
		t.Fatalf("summary coverage = %+v, want dropped/shared/unowned preserved", summary.Coverage)
	}
	if summary.Observations != 1 || summary.Flows != 1 {
		t.Fatalf("summary counts = observations %d flows %d, want 1/1", summary.Observations, summary.Flows)
	}
}

func TestCaptureCancellationClosesStream(t *testing.T) {
	fake := capture.NewFakeProvider(availableCapabilities())
	fake.HoldUntilCancel = true

	ctx, cancel := context.WithCancel(context.Background())
	stream, err := fake.Capture(ctx, validRequest())
	if err != nil {
		t.Fatalf("Capture error = %v", err)
	}

	done := make(chan []capture.Event, 1)
	go func() {
		var events []capture.Event
		for ev := range stream {
			events = append(events, ev)
		}
		done <- events
	}()

	cancel()
	var events []capture.Event
	select {
	case events = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not close the capture stream")
	}
	if len(events) == 0 || events[len(events)-1].Summary == nil {
		t.Fatalf("cancelled stream events = %+v, want terminal summary", events)
	}
	if events[len(events)-1].Summary.Reason != capture.ReasonCancelled {
		t.Fatalf("cancelled summary reason = %q, want cancelled", events[len(events)-1].Summary.Reason)
	}

	alreadyCancelled, stop := context.WithCancel(context.Background())
	stop()
	if stream, err := fake.Capture(alreadyCancelled, validRequest()); err == nil || stream != nil {
		t.Fatalf("Capture with cancelled context = (%v, %v), want nil stream and context error", stream, err)
	}
}
