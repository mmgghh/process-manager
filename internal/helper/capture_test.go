package helper

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func writeCaptureFixture(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "records.txt")
	data := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func probeOptionsForTest(t *testing.T) (captureOptions, string) {
	t.Helper()
	opts := captureTestBaseOptions(t)
	backend := filepath.Join(t.TempDir(), "bpftrace")
	if err := os.WriteFile(backend, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts.BackendPath = backend
	return opts, backend
}

func TestCapabilitiesDistinguishMissingDeniedUnsupportedAndReady(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		opts, _ := probeOptionsForTest(t)
		opts.Stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
		p := newBpftraceProvider(opts)
		caps, err := p.Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if caps.Available || caps.Provider != "bpftrace" || caps.ByteScope != capture.ByteScopeSocketAppBytes {
			t.Fatalf("caps = %+v", caps)
		}
		if len(caps.Reasons) == 0 || caps.Reasons[0].State != model.Unavailable || caps.Reasons[0].Reason != "missing executable" {
			t.Fatalf("reasons = %+v", caps.Reasons)
		}
	})

	t.Run("denied", func(t *testing.T) {
		opts, _ := probeOptionsForTest(t)
		opts.EUID = func() int { return 1000 }
		calls := 0
		opts.ProbeRunner = func(ctx context.Context, path string, args []string, timeout time.Duration) (probeResult, error) {
			calls++
			return probeResult{ExitCode: 0, Stdout: []byte("bpftrace v0.23.2\n")}, nil
		}
		p := newBpftraceProvider(opts)
		caps, err := p.Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if caps.Available || len(caps.Reasons) == 0 {
			t.Fatalf("caps = %+v", caps)
		}
		if caps.Reasons[0].State != model.Denied || caps.Reasons[0].Reason != "root required for BPF probe" {
			t.Fatalf("denied reasons = %+v", caps.Reasons)
		}
		if calls != 1 {
			t.Fatalf("runner calls = %d, want only version probe before root denial", calls)
		}
	})

	t.Run("unsupported", func(t *testing.T) {
		opts, _ := probeOptionsForTest(t)
		opts.ProbeRunner = func(ctx context.Context, path string, args []string, timeout time.Duration) (probeResult, error) {
			return probeResult{ExitCode: 0, Stdout: []byte("bpftrace v0.23.1\n")}, nil
		}
		p := newBpftraceProvider(opts)
		caps, err := p.Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if caps.Available || caps.Reasons[0].State != model.Unavailable || caps.Reasons[0].Reason != "unsupported bpftrace version" {
			t.Fatalf("unsupported caps = %+v", caps)
		}
	})

	t.Run("btf unavailable", func(t *testing.T) {
		opts, backend := probeOptionsForTest(t)
		opts.Stat = func(path string) (os.FileInfo, error) {
			if path == CaptureBTFPath {
				return nil, os.ErrNotExist
			}
			return os.Stat(backend)
		}
		opts.ProbeRunner = func(ctx context.Context, path string, args []string, timeout time.Duration) (probeResult, error) {
			return probeResult{ExitCode: 0, Stdout: []byte("bpftrace v0.23.2\n")}, nil
		}
		p := newBpftraceProvider(opts)
		caps, err := p.Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if caps.Available || caps.Reasons[0].Reason != "kernel BTF unavailable" {
			t.Fatalf("btf caps = %+v", caps)
		}
	})

	t.Run("lockdown denied", func(t *testing.T) {
		opts, _ := probeOptionsForTest(t)
		opts.ReadFile = func(path string) ([]byte, error) {
			if path == CaptureLockdownPath {
				return []byte("integrity [integrity] confidentiality\n"), nil
			}
			return []byte("cpu memory\n"), nil
		}
		opts.ProbeRunner = func(ctx context.Context, path string, args []string, timeout time.Duration) (probeResult, error) {
			return probeResult{ExitCode: 0, Stdout: []byte("bpftrace v0.23.2\n")}, nil
		}
		p := newBpftraceProvider(opts)
		caps, err := p.Probe(context.Background())
		if err != nil {
			t.Fatalf("Probe: %v", err)
		}
		if caps.Available || caps.Reasons[0].State != model.Denied || caps.Reasons[0].Reason != "kernel lockdown active" {
			t.Fatalf("lockdown caps = %+v", caps)
		}
	})

	t.Run("ready cached", func(t *testing.T) {
		opts, _ := probeOptionsForTest(t)
		calls := 0
		opts.ProbeRunner = func(ctx context.Context, path string, args []string, timeout time.Duration) (probeResult, error) {
			calls++
			if len(args) == 1 && args[0] == "--version" {
				return probeResult{ExitCode: 0, Stdout: []byte("bpftrace v0.23.2\n")}, nil
			}
			if len(args) == 3 && args[0] == "-B" && args[1] == "line" {
				data, err := os.ReadFile(args[2])
				if err != nil || !strings.Contains(string(data), "PM_READY|v1") {
					t.Errorf("smoke script missing ready marker: %q %v", string(data), err)
				}
				for _, a := range args {
					if a == "--unsafe" {
						t.Error("--unsafe passed to smoke probe")
					}
				}
				return probeResult{ExitCode: 0, Stdout: []byte("PM_READY|v1\n")}, nil
			}
			t.Errorf("unexpected probe args %v", args)
			return probeResult{ExitCode: 1}, nil
		}
		p := newBpftraceProvider(opts)
		for i := 0; i < 2; i++ {
			caps, err := p.Probe(context.Background())
			if err != nil {
				t.Fatalf("Probe %d: %v", i, err)
			}
			if !caps.Available || caps.Provider != "bpftrace" || caps.ByteScope != capture.ByteScopeSocketAppBytes {
				t.Fatalf("ready caps = %+v", caps)
			}
			if len(caps.Reasons) == 0 || caps.Reasons[0].State != model.Measured {
				t.Fatalf("ready reasons = %+v", caps.Reasons)
			}
		}
		if calls != 2 {
			t.Fatalf("probe runner calls = %d, want cached 2 (version+smoke once)", calls)
		}
	})
}

func TestCaptureDefaultsToTenSeconds(t *testing.T) {
	fixture := writeCaptureFixture(t, "PM_READY|v1")
	opts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+fixture)
	p := readyTestProvider(t, opts)
	ch, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234)})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	_, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
	if summary.Reason != capture.ReasonCompleted {
		t.Fatalf("reason = %q, want completed", summary.Reason)
	}
	if summary.Duration != capture.DefaultDuration {
		t.Fatalf("duration = %s, want 10s", summary.Duration)
	}
	if summary.Provider != "bpftrace" || summary.ByteScope != capture.ByteScopeSocketAppBytes {
		t.Fatalf("summary metadata = %+v", summary)
	}
	if summary.StartedAt.IsZero() || summary.EndedAt.IsZero() || summary.EndedAt.Before(summary.StartedAt) {
		t.Fatalf("summary times = %v .. %v", summary.StartedAt, summary.EndedAt)
	}
}

func TestDurationAndRemoteFilterBounds(t *testing.T) {
	fixture := writeCaptureFixture(t,
		"PM_READY|v1",
		evRecord(1000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 99),
		evRecord(1500, 1234, "tcp", "recv", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 200, 77, 99),
		evRecord(1600, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.2", 40000, 111, 77, 99),
		evRecord(1700, 1234, "udp", "recv", "4", "127.0.0.1", 5353, "127.0.0.1", 40001, 150, 77, 99),
		evRecord(1800, 1234, "udp", "recv", "6", "00000000000000000000000000000001", 5353, "00000000000000000000000000000001", 40003, 250, 77, 99),
	)
	opts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+fixture)
	p := readyTestProvider(t, opts)

	// Invalid duration and filter bounds are rejected before any capture runs.
	bad := []capture.CaptureRequest{
		{Target: testProcessTarget(1234), Duration: 500 * time.Millisecond},
		{Target: testProcessTarget(1234), Duration: 61 * time.Second},
		{Target: testProcessTarget(1234), Duration: 2 * time.Second, Protocols: []model.Transport{model.TransportTCP, model.TransportTCP}},
		{Target: testProcessTarget(1234), Duration: 2 * time.Second, RemoteAddr: netip.MustParseAddr("fe80::1%eth0")},
	}
	wantErr := []error{capture.ErrInvalidDuration, capture.ErrInvalidDuration, capture.ErrInvalidProtocol, capture.ErrInvalidFilter}
	for i, req := range bad {
		if _, err := p.Capture(context.Background(), req); !errors.Is(err, wantErr[i]) {
			t.Errorf("request %d error = %v, want %v", i, err, wantErr[i])
		}
	}

	tcpFilter := capture.CaptureRequest{
		Target:     testProcessTarget(1234),
		Protocols:  []model.Transport{model.TransportTCP},
		Duration:   10 * time.Second,
		RemoteAddr: netip.MustParseAddr("127.0.0.1"),
		RemotePort: 40000,
	}
	ch, err := p.Capture(context.Background(), tcpFilter)
	if err != nil {
		t.Fatalf("Capture tcp filter: %v", err)
	}
	obs, _, sum := collectCaptureEvents(t, ch, 3*time.Second)
	if len(obs) != 1 || sum.Observations != 2 || sum.Flows != 1 {
		t.Fatalf("tcp filter observations = %d/%d flows=%d, want 1 event / 2 records / 1 flow", len(obs), sum.Observations, sum.Flows)
	}
	agg := capture.NewAggregator()
	for _, o := range obs {
		agg.Add(o)
	}
	flows := agg.Flows()
	if len(flows) != 1 || flows[0].Sent != 100 || flows[0].Received != 200 || flows[0].Protocol != model.TransportTCP {
		t.Fatalf("tcp filtered flow = %+v", flows)
	}

	udpV6Filter := capture.CaptureRequest{
		Target:     testProcessTarget(1234),
		Protocols:  []model.Transport{model.TransportUDP},
		Duration:   10 * time.Second,
		RemoteAddr: netip.MustParseAddr("::1"),
		RemotePort: 40003,
	}
	ch, err = p.Capture(context.Background(), udpV6Filter)
	if err != nil {
		t.Fatalf("Capture udp v6 filter: %v", err)
	}
	obs, _, sum = collectCaptureEvents(t, ch, 3*time.Second)
	if len(obs) != 1 || sum.Observations != 1 || sum.Flows != 1 {
		t.Fatalf("udp v6 filter observations=%d summary=%+v", len(obs), sum)
	}
	if obs[0].Remote != netip.MustParseAddrPort("[::1]:40003") || obs[0].Received != 250 {
		t.Fatalf("udp v6 filtered observation = %+v", obs[0])
	}
}

func TestIPv4AndIPv6FlowsAggregate(t *testing.T) {
	fixture := writeCaptureFixture(t,
		"PM_READY|v1",
		evRecord(1000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 99),
		evRecord(1500, 1234, "tcp", "recv", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 200, 77, 99),
		evRecord(2000, 1234, "udp", "recv", "4", "127.0.0.1", 5353, "127.0.0.1", 40001, 150, 77, 99),
		evRecord(2500, 1234, "tcp", "sent", "6", "00000000000000000000000000000001", 8080, "00000000000000000000000000000001", 40002, 300, 77, 99),
		evRecord(3000, 1234, "udp", "recv", "6", "00000000000000000000000000000001", 5353, "00000000000000000000000000000001", 40003, 250, 77, 99),
	)
	opts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+fixture)
	p := readyTestProvider(t, opts)
	ch, err := p.Capture(context.Background(), capture.CaptureRequest{
		Target:   testProcessTarget(1234),
		Duration: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	obs, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
	if summary.Reason != capture.ReasonCompleted || summary.Observations != 5 || summary.Flows != 4 {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.Coverage.ObservedInScope != 5 || summary.Coverage.Dropped != 0 {
		t.Fatalf("coverage = %+v", summary.Coverage)
	}
	agg := capture.NewAggregator()
	for _, o := range obs {
		agg.Add(o)
	}
	flows := agg.Flows()
	if len(flows) != 4 {
		t.Fatalf("flows = %d, want 4 (%+v)", len(flows), flows)
	}
	foundV6TCP, foundV6UDP, foundTCP, foundUDP := false, false, false, false
	for _, f := range flows {
		switch {
		case f.Protocol == model.TransportTCP && f.Local.Addr().Is4() && f.Local.Port() == 8080:
			foundTCP = true
			if f.Sent != 100 || f.Received != 200 {
				t.Errorf("tcp v4 flow bytes = sent %d recv %d", f.Sent, f.Received)
			}
		case f.Protocol == model.TransportUDP && f.Local.Addr().Is4() && f.Local.Port() == 5353:
			foundUDP = true
			if f.Received != 150 {
				t.Errorf("udp v4 flow bytes = %+v", f)
			}
		case f.Protocol == model.TransportTCP && f.Local.Addr() == netip.MustParseAddr("::1"):
			foundV6TCP = true
			if f.Sent != 300 || f.Remote != netip.MustParseAddrPort("[::1]:40002") {
				t.Errorf("tcp v6 flow = %+v", f)
			}
		case f.Protocol == model.TransportUDP && f.Local.Addr() == netip.MustParseAddr("::1"):
			foundV6UDP = true
			if f.Received != 250 || f.Remote != netip.MustParseAddrPort("[::1]:40003") {
				t.Errorf("udp v6 flow = %+v", f)
			}
		}
	}
	if !foundV6TCP || !foundV6UDP || !foundTCP || !foundUDP {
		t.Fatalf("missing aggregated flows: v6tcp=%v v6udp=%v tcp=%v udp=%v", foundV6TCP, foundV6UDP, foundTCP, foundUDP)
	}
}

func TestScriptContainsNoUserControlledText(t *testing.T) {
	sentinel := "SENTINEL;touch /tmp/pwn|$(id)'\"<script>"
	params := captureScriptParams{PID: 1234, CgroupID: 77, Port: 8080, NetNS: 99, Protocol: 0}
	script, err := renderCaptureScript(params)
	if err != nil {
		t.Fatalf("renderCaptureScript: %v", err)
	}
	if strings.Contains(script, sentinel) || strings.Contains(script, "__PID__") || strings.Contains(script, "__CGROUP_ID__") {
		t.Fatalf("script contains sentinel or unreplaced placeholder")
	}
	for _, want := range []string{"1234", "77", "8080", "99", "PM_READY|v1", "PM_EVT|v1", "udpv6_sendmsg", "__skb_try_recv_from_queue", "skc_v6_daddr"} {
		if !strings.Contains(script, want) {
			t.Errorf("rendered script missing %q", want)
		}
	}
	for _, invalid := range []captureScriptParams{
		{PID: -1},
		{Protocol: 3},
	} {
		if _, err := renderCaptureScript(invalid); err == nil {
			t.Errorf("invalid params accepted: %+v", invalid)
		}
	}

	// The provider never passes boot IDs, engine socket paths, names, or
	// shell metacharacters in the script or argv.
	dir := t.TempDir()
	argvDump := filepath.Join(dir, "argv")
	scriptDump := filepath.Join(dir, "script")
	fixture := writeCaptureFixture(t, "PM_READY|v1")
	opts := fakeCaptureOptions(t, "records-exit",
		"PM_FAKE_RECORDS_FILE="+fixture,
		"PM_FAKE_ARGV_FILE="+argvDump,
		"PM_FAKE_SCRIPT_DUMP="+scriptDump,
	)
	p := readyTestProvider(t, opts)
	procID := model.ProcessID{BootID: sentinel, PID: 1234, StartTicks: 5000}
	ch, err := p.Capture(context.Background(), capture.CaptureRequest{
		Target:   model.CaptureTarget{Process: &procID},
		Duration: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Capture process target with sentinel boot: %v", err)
	}
	if _, _, sum := collectCaptureEvents(t, ch, 3*time.Second); sum.Reason != capture.ReasonCompleted {
		t.Fatalf("sentinel process capture summary = %+v", sum)
	}

	containerID := strings.Repeat("a", 64)
	initProc := model.ProcessID{BootID: sentinel, PID: 4321, StartTicks: 6000}
	container := model.ContainerScope{
		EngineSocket: "/run/" + sentinel + "/docker.sock",
		ContainerID:  containerID,
		StartedAt:    time.Unix(100, 0),
		InitProcess:  initProc,
		CgroupID:     88,
		NetNSInode:   111,
	}
	ch, err = p.Capture(context.Background(), capture.CaptureRequest{
		Target:   model.CaptureTarget{Container: &container},
		Duration: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Capture container target with sentinel socket: %v", err)
	}
	if _, _, sum := collectCaptureEvents(t, ch, 3*time.Second); sum.Reason != capture.ReasonCompleted {
		t.Fatalf("sentinel container capture summary = %+v", sum)
	}
	argvData, err := os.ReadFile(argvDump)
	if err != nil {
		t.Fatalf("read argv dump: %v", err)
	}
	scriptData, err := os.ReadFile(scriptDump)
	if err != nil {
		t.Fatalf("read script dump: %v", err)
	}
	argv := strings.Split(string(argvData), "\n")
	if len(argv) != 4 || argv[1] != "-B" || argv[2] != "line" {
		t.Fatalf("unexpected backend argv: %q", argv)
	}
	if !strings.Contains(filepath.Base(argv[3]), "process-manager-capture-") {
		t.Fatalf("script arg path = %q", argv[3])
	}
	for _, text := range []string{string(argvData), string(scriptData)} {
		for _, forbidden := range []string{
			sentinel, "SENTINEL", "touch /tmp/pwn", "$(id)", "--unsafe",
			"/run/", "run/", containerID, initProc.BootID,
		} {
			if strings.Contains(text, forbidden) {
				t.Errorf("user-controlled text %q leaked into script/argv", forbidden)
			}
		}
	}
	if string(scriptData) != script {
		// The second capture used container placeholders, not process ones.
		if !strings.Contains(string(scriptData), "88") || !strings.Contains(string(scriptData), "111") {
			t.Errorf("container script did not use numeric pinned scope placeholders")
		}
	}
}

func TestDropsReportedSeparately(t *testing.T) {
	fixture := writeCaptureFixture(t,
		"PM_READY|v1",
		evRecord(1000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 99),
		"Lost 4000 events",
		"Lost 100 events",
		"PM_UNSUP|v1|2000|1234|tcp|recv|50|77|99|7",
	)
	opts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+fixture)
	p := readyTestProvider(t, opts)
	c, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	obs, coverageEvents, summary := collectCaptureEvents(t, c, 3*time.Second)
	if summary.Reason != capture.ReasonCompleted {
		t.Fatalf("summary reason = %q, want completed", summary.Reason)
	}
	if summary.Coverage.Dropped != 4100 || summary.Coverage.Unsupported != 1 {
		t.Fatalf("coverage = %+v, want dropped=4100 unsupported=1", summary.Coverage)
	}
	if summary.Observations != 1 || len(obs) != 1 {
		t.Fatalf("observations = %d/%d, want 1", summary.Observations, len(obs))
	}
	if len(coverageEvents) == 0 {
		t.Fatal("no intermediate coverage event reported")
	}
	lastCov := coverageEvents[len(coverageEvents)-1]
	if lastCov.Dropped != 4100 || lastCov.Unsupported != 1 {
		t.Fatalf("coverage event = %+v", lastCov)
	}
	// A clean completion with zero observations is distinct from drops.
	cleanFixture := writeCaptureFixture(t, "PM_READY|v1")
	cleanOpts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+cleanFixture)
	cleanProvider := readyTestProvider(t, cleanOpts)
	ch, err := cleanProvider.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	obs, _, clean := collectCaptureEvents(t, ch, 3*time.Second)
	if clean.Reason != capture.ReasonCompleted || clean.Observations != 0 || len(obs) != 0 || clean.Coverage.Dropped != 0 {
		t.Fatalf("clean summary = %+v obs=%d", clean, len(obs))
	}
	// Missing provider is unavailable, not an empty successful capture.
	unavailable := newBpftraceProvider(opts)
	unavailable.probed = true
	unavailable.probeCaps = capabilityFailure(model.Unavailable, "missing executable")
	ch, err = unavailable.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	obs, _, failSummary := collectCaptureEvents(t, ch, 3*time.Second)
	if failSummary.Reason != capture.ReasonProviderUnavailable || len(obs) != 0 || failSummary.Message != "missing executable" {
		t.Fatalf("unavailable summary = %+v obs=%d", failSummary, len(obs))
	}
}

func TestFlowLimitBoundsMemory(t *testing.T) {
	lines := []string{"PM_READY|v1"}
	for i := 0; i < 10; i++ {
		lines = append(lines, evRecord(uint64(1000+i), 1234, "tcp", "sent", "4", "127.0.0.1", 8080,
			"127.0.0.1", 40000+i, 10, 77, 99))
	}
	fixture := writeCaptureFixture(t, lines...)
	opts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+fixture)
	opts.Limits.MaxFlows = 2
	p := readyTestProvider(t, opts)
	ch, err := p.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	obs, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
	if summary.Reason != capture.ReasonProviderError || !strings.Contains(summary.Message, "flow limit") {
		t.Fatalf("flow limit summary = %+v", summary)
	}
	if summary.Flows > 2 {
		t.Fatalf("retained flows = %d, want <= 2", summary.Flows)
	}
	agg := capture.NewAggregator()
	for _, o := range obs {
		agg.Add(o)
	}
	if len(agg.Flows()) > 2 {
		t.Fatalf("emitted flows = %d, want <= 2", len(agg.Flows()))
	}

	// Record count and output byte limits also terminate with provider_error.
	recOpts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+fixture)
	recOpts.Limits.MaxRecords = 3
	recProvider := readyTestProvider(t, recOpts)
	ch, err = recProvider.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, _, recSummary := collectCaptureEvents(t, ch, 3*time.Second)
	if recSummary.Reason != capture.ReasonProviderError || !strings.Contains(recSummary.Message, "record limit") {
		t.Fatalf("record limit summary = %+v", recSummary)
	}
	outOpts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+fixture)
	outOpts.Limits.MaxOutputByte = 40
	outProvider := readyTestProvider(t, outOpts)
	ch, err = outProvider.Capture(context.Background(), capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, _, outSummary := collectCaptureEvents(t, ch, 3*time.Second)
	if outSummary.Reason != capture.ReasonProviderError || !strings.Contains(outSummary.Message, "output limit") {
		t.Fatalf("output limit summary = %+v", outSummary)
	}
}

func TestCaptureScopedToOneTarget(t *testing.T) {
	fixture := writeCaptureFixture(t,
		"PM_READY|v1",
		evRecord(1000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 99),
		evRecord(1100, 9999, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 99),
		evRecord(1200, 1234, "tcp", "recv", "4", "127.0.0.1", 8081, "127.0.0.1", 40000, 100, 77, 99),
		evRecord(1300, 1234, "tcp", "recv", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 78, 99),
		evRecord(1400, 1234, "tcp", "recv", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 98),
	)
	opts := fakeCaptureOptions(t, "records-exit", "PM_FAKE_RECORDS_FILE="+fixture)
	p := readyTestProvider(t, opts)
	run := func(req capture.CaptureRequest) ([]capture.Observation, *capture.CaptureSummary) {
		t.Helper()
		ch, err := p.Capture(context.Background(), req)
		if err != nil {
			t.Fatalf("Capture: %v", err)
		}
		obs, _, sum := collectCaptureEvents(t, ch, 3*time.Second)
		return obs, sum
	}

	// Process scope only accepts the pinned PID.
	obs, sum := run(capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
	if len(obs) != 2 || sum.Observations != 4 || sum.Coverage.OutOfScope != 1 || sum.Flows != 2 {
		t.Fatalf("process scope events=%d summary=%+v", len(obs), sum)
	}

	// Port scope accepts only the pinned netns, port, protocol, and bind address.
	portScope := model.PortScope{
		NetNSInode: 99,
		Protocols:  []model.Transport{model.TransportTCP},
		LocalPort:  8080,
		BindAddr:   netip.MustParseAddr("127.0.0.1"),
	}
	obs, sum = run(capture.CaptureRequest{Target: model.CaptureTarget{Port: &portScope}, Duration: 10 * time.Second})
	if len(obs) != 1 || sum.Observations != 3 || sum.Coverage.OutOfScope != 2 || sum.Flows != 1 {
		t.Fatalf("port scope events=%d summary=%+v", len(obs), sum)
	}

	// Container scope accepts only the pinned cgroup and network namespace.
	Init := model.ProcessID{BootID: "boot-test", PID: 1234, StartTicks: 5000}
	container := model.ContainerScope{
		EngineSocket: "/run/docker.sock",
		ContainerID:  strings.Repeat("b", 64),
		StartedAt:    time.Unix(1000, 0),
		InitProcess:  Init,
		CgroupID:     77,
		NetNSInode:   99,
	}
	obs, sum = run(capture.CaptureRequest{Target: model.CaptureTarget{Container: &container}, Duration: 10 * time.Second})
	if len(obs) != 2 || sum.Observations != 3 || sum.Coverage.OutOfScope != 2 || sum.Flows != 2 {
		t.Fatalf("container scope events=%d summary=%+v", len(obs), sum)
	}
}

func TestCaptureStopIsIdempotent(t *testing.T) {
	fixture := writeCaptureFixture(t, "PM_READY|v1")
	opts := fakeCaptureOptions(t, "hang", "PM_FAKE_RECORDS_FILE="+fixture)
	opts.KillGrace = 100 * time.Millisecond
	p := readyTestProvider(t, opts)
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := p.Capture(ctx, capture.CaptureRequest{Target: testProcessTarget(1234), Duration: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	// Let the backend start and emit ready before cancelling.
	time.Sleep(80 * time.Millisecond)
	cancel()
	cancel()
	_, _, summary := collectCaptureEvents(t, ch, 3*time.Second)
	if summary.Reason != capture.ReasonCancelled {
		t.Fatalf("cancelled summary = %+v", summary)
	}
	if _, ok := <-ch; ok {
		t.Fatal("capture stream emitted after summary")
	}
}

func TestTargetExitEndsCapture(t *testing.T) {
	h := newHarness(t)
	target := h.processID(100)
	fixture := writeCaptureFixture(t,
		"PM_READY|v1",
		evRecord(1000, 100, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 99),
	)
	opts := fakeCaptureOptions(t, "hang", "PM_FAKE_RECORDS_FILE="+fixture)
	opts.KillGrace = 100 * time.Millisecond
	opts.TargetPoll = 20 * time.Millisecond
	root := procfs.Root(h.root)
	opts.TargetAlive = func(target model.CaptureTarget) bool {
		return targetProcessAlive(root, target)
	}
	p := readyTestProvider(t, opts)
	ch, err := p.Capture(context.Background(), capture.CaptureRequest{
		Target:   model.CaptureTarget{Process: &target},
		Duration: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Wait for the first observation, then remove the target's proc entry.
	deadline := time.After(3 * time.Second)
	sawObs := false
	var summary *capture.CaptureSummary
	for summary == nil {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatal("stream closed before summary")
			}
			if ev.Observation != nil && !sawObs {
				sawObs = true
				if err := os.Remove(filepath.Join(h.root, "100", "stat")); err != nil {
					t.Fatal(err)
				}
			}
			if ev.Summary != nil {
				s := *ev.Summary
				summary = &s
			}
		case <-deadline:
			t.Fatalf("capture did not end on target exit (sawObs=%v)", sawObs)
		}
	}
	if !sawObs {
		t.Fatal("fixture observation was not delivered before target exit")
	}
	if summary.Reason != capture.ReasonTargetExited {
		t.Fatalf("summary reason = %q, want target_exited (%+v)", summary.Reason, summary)
	}
}
