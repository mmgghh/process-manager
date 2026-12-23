package acceptance

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/helper"
	"github.com/mmgghh/process-manager/internal/model"
)

type liveCaptureResult struct {
	start        access.CaptureStartResult
	observations []capture.Observation
	flows        []capture.Flow
	summary      *capture.CaptureSummary
	summaryAt    time.Time
	agg          *capture.Aggregator
}

func assertBPFTraceLivePrereqs(t *testing.T) string {
	t.Helper()
	path := "/usr/bin/bpftrace"
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		t.Fatalf("capture gate requires executable /usr/bin/bpftrace: %v", err)
	}
	out, err := exec.Command(path, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("/usr/bin/bpftrace --version failed: %v: %s", err, out)
	}
	version := strings.TrimSpace(string(out))
	if version != helper.CaptureBackendVersion {
		t.Fatalf("unsupported bpftrace version %q, want %q", version, helper.CaptureBackendVersion)
	}
	if btf, err := os.Stat(helper.CaptureBTFPath); err != nil || btf.Size() <= 0 {
		t.Fatalf("kernel BTF unavailable at %s: %v", helper.CaptureBTFPath, err)
	}
	if data, err := os.ReadFile(helper.CaptureLockdownPath); err == nil {
		text := strings.TrimSpace(string(data))
		if text != "" && !strings.Contains(text, "[none]") {
			t.Fatalf("kernel lockdown active: %q", text)
		}
	}
	if data, err := os.ReadFile(helper.CaptureCgroupPath); err != nil || len(data) == 0 {
		t.Fatalf("cgroup v2 unavailable: %v", err)
	}
	return version
}

func openLiveHelperClient(t *testing.T, launcher *realHelperLauncher, req access.ScopeRequest) *access.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := launcher.Open(ctx, req, nil)
	if err != nil {
		t.Fatalf("open live helper scope %s: %v", req.Kind, err)
	}
	if client == nil {
		t.Fatal("live helper returned nil client")
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func startLiveCapture(t *testing.T, client *access.Client, params access.CaptureParams) (access.CaptureStartResult, <-chan capture.Event) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start, events, err := client.StartCaptureInfo(ctx, params)
	if err != nil {
		t.Fatalf("StartCaptureInfo(%+v): %v", params, err)
	}
	if !start.Capabilities.Available {
		t.Fatalf("capture provider unavailable: %+v", start.Capabilities)
	}
	if start.Capabilities.Provider != "bpftrace" || start.Capabilities.ByteScope != capture.ByteScopeSocketAppBytes {
		t.Fatalf("capabilities = %+v, want bpftrace/socket_app_bytes", start.Capabilities)
	}
	return start, events
}

func waitCaptureBackendAttached(t *testing.T) procSnapshotEntry {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var found procSnapshotEntry
	for {
		for _, p := range matchingBPFtraceCaptureProcesses() {
			found = p
			break
		}
		if found.PID > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("live bpftrace capture process did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The attach/compile phase is documented as ~1.3-1.5s; wait generously so
	// short exchanges occur inside the active trace window.
	time.Sleep(3 * time.Second)
	t.Logf("capture backend process: pid=%d cmdline=%q", found.PID, found.Cmdline)
	return found
}

func drainLiveCapture(t *testing.T, events <-chan capture.Event, timeout time.Duration) *liveCaptureResult {
	t.Helper()
	res := &liveCaptureResult{agg: capture.NewAggregator()}
	deadline := time.After(timeout)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				if res.summary == nil {
					t.Fatal("capture stream closed without terminal summary")
				}
				res.flows = res.agg.Flows()
				return res
			}
			if ev.Observation != nil {
				obs := *ev.Observation
				res.observations = append(res.observations, obs)
				res.agg.Add(obs)
			}
			if ev.Coverage != nil {
				res.agg.SetCoverage(*ev.Coverage)
			}
			if ev.Summary != nil {
				s := *ev.Summary
				res.summary = &s
				res.summaryAt = time.Now()
			}
		case <-deadline:
			t.Fatalf("timed out waiting for capture stream termination (summary=%+v obs=%d)", res.summary, len(res.observations))
		}
	}
}

func stopLiveCapture(t *testing.T, client *access.Client) time.Time {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.StopCapture(ctx); err != nil {
		t.Fatalf("StopCapture: %v", err)
	}
	return time.Now()
}

func flowByteTotals(res *liveCaptureResult, transport model.Transport, ipv6 bool, localPort int) (sent, received uint64, n int) {
	for _, f := range res.flows {
		if f.Protocol != transport || int(f.Local.Port()) != localPort {
			continue
		}
		if ipv6 != f.Local.Addr().Is6() {
			continue
		}
		sent += f.Sent
		received += f.Received
		n++
	}
	return sent, received, n
}

func assertFlowBytes(t *testing.T, res *liveCaptureResult, label string, transport model.Transport, ipv6 bool, localPort int, wantSent, wantReceived uint64) {
	t.Helper()
	sent, received, n := flowByteTotals(res, transport, ipv6, localPort)
	if n == 0 || sent != wantSent || received != wantReceived {
		t.Fatalf("%s: flows=%d sent=%d received=%d, want sent=%d received=%d (all flows=%+v)", label, n, sent, received, wantSent, wantReceived, res.flows)
	}
}

func TestLiveCaptureScopesShortFlowsAndFilters(t *testing.T) {
	if !gateRequested("PM_TEST_CAPTURE") {
		t.Skip("optional live capture gate not requested (set PM_TEST_CAPTURE=1)")
	}
	assertHelperInstalled(t)
	version := assertBPFTraceLivePrereqs(t)
	dockerSocket, dockerMode := requireDockerGate(t, true)
	t.Logf("capture live evidence: bpftrace=%s byte_scope=%s euid=%d uid=%d docker_mode=%s",
		version, capture.ByteScopeSocketAppBytes, os.Geteuid(), os.Getuid(), dockerMode)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	launcher := newRealHelperLauncher()

	w := startWorkloadServerMode(t, "tcpudp-server-dual")
	decoy := startWorkloadServer(t)
	if w.TCP6Port == 0 || w.UDP6Port == 0 {
		t.Fatalf("dual workload did not expose IPv6 ports: %+v", w)
	}
	targetV4 := fmt.Sprintf("127.0.0.1:%d", w.TCPPort)
	targetV6 := fmt.Sprintf("[::1]:%d", w.TCP6Port)
	decoyV4 := fmt.Sprintf("127.0.0.1:%d", decoy.TCPPort)

	// --- Process scope (AT15): short IPv4+IPv6 TCP/UDP exchanges, decoy excluded ---
	t.Run("process scope", func(t *testing.T) {
		id := processIDForPID(t, w.PID)
		client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeProcess, Process: &id})
		grant, ok := client.Grant()
		if !ok || grant.Kind != access.ScopeProcess || !grant.Allows(access.MethodCaptureStart) || grant.Allows(access.MethodContainer) {
			t.Fatalf("process grant = %+v", grant)
		}
		start, events := startLiveCapture(t, client, access.CaptureParams{
			Protocols: []model.Transport{model.TransportTCP, model.TransportUDP},
			Duration:  6 * time.Second,
		})
		if start.Duration != 6*time.Second || start.Capabilities.ByteScope != capture.ByteScopeSocketAppBytes {
			t.Fatalf("capture start = %+v", start)
		}
		waitCaptureBackendAttached(t)

		// Decoy traffic on an unrelated process/port must be excluded.
		if _, err := exchangeTCP(decoyV4, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("decoy TCP exchange: %v", err)
		}
		if _, err := exchangeUDP(decoyV4, acceptUDPReqBytes, acceptUDPRespBytes); err != nil {
			t.Fatalf("decoy UDP exchange: %v", err)
		}
		// Controlled short exchanges (<1s each) starting and finishing between
		// 1s list refreshes.
		startExchange := time.Now()
		if _, err := exchangeTCP(targetV4, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("target IPv4 TCP exchange: %v", err)
		}
		tcp4Elapsed := time.Since(startExchange)
		startExchange = time.Now()
		if _, err := exchangeUDP(targetV4, acceptUDPReqBytes, acceptUDPRespBytes); err != nil {
			t.Fatalf("target IPv4 UDP exchange: %v", err)
		}
		udp4Elapsed := time.Since(startExchange)
		startExchange = time.Now()
		if _, err := exchangeTCP(targetV6, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("target IPv6 TCP exchange: %v", err)
		}
		tcp6Elapsed := time.Since(startExchange)
		startExchange = time.Now()
		if _, err := exchangeUDP(targetV6, acceptUDPReqBytes, acceptUDPRespBytes); err != nil {
			t.Fatalf("target IPv6 UDP exchange: %v", err)
		}
		udp6Elapsed := time.Since(startExchange)
		for name, elapsed := range map[string]time.Duration{
			"ipv4 tcp": tcp4Elapsed, "ipv4 udp": udp4Elapsed, "ipv6 tcp": tcp6Elapsed, "ipv6 udp": udp6Elapsed,
		} {
			if elapsed >= time.Second {
				t.Fatalf("%s exchange took %s, must finish under 1s between list refreshes", name, elapsed)
			}
		}
		time.Sleep(750 * time.Millisecond) // let bpftrace flush ring records before stop
		stopAt := stopLiveCapture(t, client)
		res := drainLiveCapture(t, events, 15*time.Second)
		teardown := res.summaryAt.Sub(stopAt)
		if res.summary == nil || res.summary.Reason != capture.ReasonCancelled {
			t.Fatalf("summary = %+v, want cancelled", res.summary)
		}
		if res.summary.Duration != 6*time.Second || res.summary.Provider != "bpftrace" || res.summary.ByteScope != capture.ByteScopeSocketAppBytes {
			t.Fatalf("summary metadata = %+v", res.summary)
		}
		t.Logf("process scope raw flows=%+v coverage=%+v obs_events=%d", res.flows, res.summary.Coverage, len(res.observations))
		if res.summary.Coverage.ObservedInScope < 8 {
			t.Fatalf("observed_in_scope = %d, want >= 8 events for four flows", res.summary.Coverage.ObservedInScope)
		}
		if res.summary.Coverage.OutOfScope != 0 {
			t.Fatalf("process scope out-of-scope records = %d, want 0", res.summary.Coverage.OutOfScope)
		}
		assertFlowBytes(t, res, "process ipv4 tcp", model.TransportTCP, false, w.TCPPort, acceptTCPRespBytes, acceptTCPReqBytes)
		assertFlowBytes(t, res, "process ipv4 udp", model.TransportUDP, false, w.UDPPort, acceptUDPRespBytes, acceptUDPReqBytes)
		assertFlowBytes(t, res, "process ipv6 tcp", model.TransportTCP, true, w.TCP6Port, acceptTCPRespBytes, acceptTCPReqBytes)
		assertFlowBytes(t, res, "process ipv6 udp", model.TransportUDP, true, w.UDP6Port, acceptUDPRespBytes, acceptUDPReqBytes)
		for _, f := range res.flows {
			if int(f.Local.Port()) == decoy.TCPPort || int(f.Local.Port()) == decoy.UDPPort {
				t.Fatalf("decoy flow leaked into process scope capture: %+v", f)
			}
		}
		t.Logf("process scope flows=%d obs=%d dropped=%d exchanges tcp4=%s udp4=%s tcp6=%s udp6=%s stop_teardown=%s",
			len(res.flows), len(res.observations), res.summary.Coverage.Dropped, tcp4Elapsed, udp4Elapsed, tcp6Elapsed, udp6Elapsed, teardown)
		_ = client.Close()
		assertNoResidualPrivilegedProcesses(t)
	})

	// --- Remote address/port filters (AT15) ---
	t.Run("remote filters", func(t *testing.T) {
		id := processIDForPID(t, w.PID)
		client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeProcess, Process: &id})
		conn, clientPort, err := openTCPConn(targetV4)
		if err != nil {
			t.Fatalf("open pre-connected TCP: %v", err)
		}
		defer conn.Close()
		_, events := startLiveCapture(t, client, access.CaptureParams{
			Protocols:  []model.Transport{model.TransportTCP},
			Duration:   4 * time.Second,
			RemoteAddr: "127.0.0.1",
			RemotePort: uint16(clientPort),
		})
		waitCaptureBackendAttached(t)
		if err := exchangeTCPConn(conn, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("filtered TCP exchange: %v", err)
		}
		// Unrelated UDP and another TCP remote port must be filtered out.
		if _, err := exchangeUDP(targetV4, acceptUDPReqBytes, acceptUDPRespBytes); err != nil {
			t.Fatalf("unfiltered UDP exchange: %v", err)
		}
		if _, err := exchangeTCP(targetV4, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("other TCP exchange: %v", err)
		}
		time.Sleep(750 * time.Millisecond)
		stopLiveCapture(t, client)
		res := drainLiveCapture(t, events, 15*time.Second)
		if res.summary == nil || res.summary.Reason != capture.ReasonCancelled {
			t.Fatalf("remote filter summary = %+v", res.summary)
		}
		if len(res.flows) != 1 {
			t.Fatalf("remote filter flows = %+v, want exactly 1 matching flow", res.flows)
		}
		f := res.flows[0]
		if f.Protocol != model.TransportTCP || int(f.Remote.Port()) != clientPort || f.Sent != acceptTCPRespBytes || f.Received != acceptTCPReqBytes {
			t.Fatalf("remote filter flow = %+v, want TCP remote port %d sent=%d received=%d", f, clientPort, acceptTCPRespBytes, acceptTCPReqBytes)
		}
		t.Logf("remote filter matched flow=%+v", f)
		_ = client.Close()
		assertNoResidualPrivilegedProcesses(t)

		// Wrong remote port yields a successful empty capture, not an error.
		client2 := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeProcess, Process: &id})
		_, events2 := startLiveCapture(t, client2, access.CaptureParams{
			Protocols:  []model.Transport{model.TransportTCP},
			Duration:   3 * time.Second,
			RemoteAddr: "127.0.0.1",
			RemotePort: 1,
		})
		waitCaptureBackendAttached(t)
		if _, err := exchangeTCP(targetV4, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("wrong-filter exchange: %v", err)
		}
		time.Sleep(750 * time.Millisecond)
		stopLiveCapture(t, client2)
		empty := drainLiveCapture(t, events2, 15*time.Second)
		if empty.summary == nil || empty.summary.Reason != capture.ReasonCancelled {
			t.Fatalf("wrong filter summary = %+v", empty.summary)
		}
		if empty.summary.Observations != 0 || len(empty.flows) != 0 || len(empty.observations) != 0 || empty.summary.Coverage.Dropped != 0 {
			t.Fatalf("wrong remote filter retained traffic/drops: summary=%+v flows=%+v", empty.summary, empty.flows)
		}
		t.Logf("wrong remote filter: cancelled with 0 observations/flows/dropped (distinct from provider error)")
		_ = client2.Close()
		assertNoResidualPrivilegedProcesses(t)
	})

	// --- Local-port scope (AT15) on host netns ---
	t.Run("local port scope", func(t *testing.T) {
		portScope := model.PortScope{
			NetNSInode: hostNetNSInode(t),
			Protocols:  []model.Transport{model.TransportTCP, model.TransportUDP},
			LocalPort:  uint16(w.TCPPort),
			BindAddr:   modelAddr("127.0.0.1"),
		}
		client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopePort, Port: &portScope})
		grant, ok := client.Grant()
		if !ok || grant.Kind != access.ScopePort || grant.Allows(access.MethodDetail) || !grant.Allows(access.MethodSockets) {
			t.Fatalf("port grant = %+v", grant)
		}
		if _, err := client.Detail(ctx); access.ErrorCode(err) != access.CodeOutOfScope {
			t.Fatalf("live port scope detail error = %v, want out_of_scope", err)
		}
		_, events := startLiveCapture(t, client, access.CaptureParams{
			Protocols: []model.Transport{model.TransportTCP, model.TransportUDP},
			Duration:  6 * time.Second,
		})
		waitCaptureBackendAttached(t)
		if _, err := exchangeTCP(decoyV4, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("port scope decoy TCP: %v", err)
		}
		if _, err := exchangeTCP(targetV4, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("port scope TCP exchange: %v", err)
		}
		if _, err := exchangeUDP(targetV4, acceptUDPReqBytes, acceptUDPRespBytes); err != nil {
			t.Fatalf("port scope UDP exchange: %v", err)
		}
		time.Sleep(750 * time.Millisecond)
		stopLiveCapture(t, client)
		res := drainLiveCapture(t, events, 15*time.Second)
		if res.summary == nil || res.summary.Reason != capture.ReasonCancelled {
			t.Fatalf("port scope summary = %+v", res.summary)
		}
		t.Logf("port scope raw flows=%+v coverage=%+v obs_events=%d", res.flows, res.summary.Coverage, len(res.observations))
		assertFlowBytes(t, res, "port tcp", model.TransportTCP, false, w.TCPPort, acceptTCPRespBytes, acceptTCPReqBytes)
		assertFlowBytes(t, res, "port udp", model.TransportUDP, false, w.UDPPort, acceptUDPRespBytes, acceptUDPReqBytes)
		for _, f := range res.flows {
			if int(f.Local.Port()) == decoy.TCPPort {
				t.Fatalf("decoy flow leaked into port scope: %+v", f)
			}
		}
		t.Logf("local-port scope flows=%d obs=%d dropped=%d", len(res.flows), len(res.observations), res.summary.Coverage.Dropped)
		_ = client.Close()
		assertNoResidualPrivilegedProcesses(t)
	})

	// --- Container scope and rootless published-port scope (AT15) ---
	t.Run("container scope and rootless published port", func(t *testing.T) {
		var dw *dockerWorkload
		t.Cleanup(func() {
			if dw == nil {
				return
			}
			if out, err := dockerCLI(dockerSocket, 10*time.Second, "inspect", dw.containerID); err == nil && len(strings.TrimSpace(string(out))) > 0 {
				t.Errorf("capture test container %s was not removed", dw.containerID)
			}
		})
		dw = startDockerWorkload(t, dockerSocket)
		dclient := docker.NewClient(model.DockerEngine{SocketPath: dockerSocket, Mode: model.DockerModeUnknown})
		defer dclient.Close()
		scope, container := containerScopeForLive(ctx, dclient, dw.containerID, dockerSocket)
		if err := scope.Validate(); err != nil {
			t.Fatalf("live container scope incomplete: %v (container=%+v)", err, container)
		}
		t.Logf("container scope: id=%s host_pid=%d container_pid=%d cgroup=%d netns=%d started=%s",
			dw.containerID, container.HostPID, container.ContainerPID, scope.CgroupID, scope.NetNSInode, container.StartedAt)
		client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeContainer, Container: &scope})
		grant, ok := client.Grant()
		if !ok || grant.Kind != access.ScopeContainer || !grant.Allows(access.MethodContainer) || grant.Allows(access.MethodDetail) {
			t.Fatalf("container grant = %+v", grant)
		}
		snap, err := client.Container(ctx)
		if err != nil || snap.State != model.Measured || len(snap.Containers) != 1 || snap.Containers[0].ID != scope.ContainerID {
			t.Fatalf("live container scope Container() = %+v err=%v", snap, err)
		}
		if _, err := client.Detail(ctx); access.ErrorCode(err) != access.CodeOutOfScope {
			t.Fatalf("live container scope detail error = %v, want out_of_scope", err)
		}
		_, events := startLiveCapture(t, client, access.CaptureParams{
			Protocols: []model.Transport{model.TransportTCP, model.TransportUDP},
			Duration:  6 * time.Second,
		})
		waitCaptureBackendAttached(t)
		hostV4TCP := fmt.Sprintf("127.0.0.1:%d", dw.hostTCPPort)
		hostV4UDP := fmt.Sprintf("127.0.0.1:%d", dw.hostUDPPort)
		if _, err := exchangeTCP(hostV4TCP, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
			t.Fatalf("container published TCP exchange: %v", err)
		}
		if _, err := exchangeUDP(hostV4UDP, acceptUDPReqBytes, acceptUDPRespBytes); err != nil {
			t.Fatalf("container published UDP exchange: %v", err)
		}
		time.Sleep(750 * time.Millisecond)
		stopLiveCapture(t, client)
		res := drainLiveCapture(t, events, 15*time.Second)
		if res.summary == nil || res.summary.Reason != capture.ReasonCancelled {
			t.Fatalf("container scope summary = %+v", res.summary)
		}
		t.Logf("container scope raw flows=%+v coverage=%+v obs_events=%d", res.flows, res.summary.Coverage, len(res.observations))
		if res.summary.Coverage.ObservedInScope < 4 {
			t.Fatalf("container scope observed_in_scope = %d, want >=4", res.summary.Coverage.ObservedInScope)
		}
		assertFlowBytes(t, res, "container tcp", model.TransportTCP, false, acceptanceContainerPt, acceptTCPRespBytes, acceptTCPReqBytes)
		assertFlowBytes(t, res, "container udp", model.TransportUDP, false, acceptanceContainerPt, acceptUDPRespBytes, acceptUDPReqBytes)
		t.Logf("container scope flows=%d obs=%d dropped=%d out_of_scope=%d (attributed to container cgroup/netns)",
			len(res.flows), len(res.observations), res.summary.Coverage.Dropped, res.summary.Coverage.OutOfScope)
		_ = client.Close()
		assertNoResidualPrivilegedProcesses(t)

		if dockerMode == model.DockerModeRootless {
			if dw.hostUDPPort != dw.hostTCPPort {
				t.Fatalf("rootless workload host ports differ tcp=%d udp=%d; test expects shared port scope", dw.hostTCPPort, dw.hostUDPPort)
			}
			portScope := model.PortScope{
				NetNSInode: hostNetNSInode(t),
				Protocols:  []model.Transport{model.TransportTCP, model.TransportUDP},
				LocalPort:  uint16(dw.hostTCPPort),
				BindAddr:   modelAddr("127.0.0.1"),
			}
			hostClient := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopePort, Port: &portScope})
			_, hostEvents := startLiveCapture(t, hostClient, access.CaptureParams{
				Protocols: []model.Transport{model.TransportTCP, model.TransportUDP},
				Duration:  6 * time.Second,
			})
			waitCaptureBackendAttached(t)
			if _, err := exchangeTCP(hostV4TCP, acceptTCPReqBytes, acceptTCPRespBytes); err != nil {
				t.Fatalf("rootless published TCP exchange: %v", err)
			}
			if _, err := exchangeUDP(hostV4UDP, acceptUDPReqBytes, acceptUDPRespBytes); err != nil {
				t.Fatalf("rootless published UDP exchange: %v", err)
			}
			time.Sleep(750 * time.Millisecond)
			stopLiveCapture(t, hostClient)
			hostRes := drainLiveCapture(t, hostEvents, 15*time.Second)
			if hostRes.summary == nil || hostRes.summary.Reason != capture.ReasonCancelled {
				t.Fatalf("rootless published-port summary = %+v", hostRes.summary)
			}
			assertFlowBytes(t, hostRes, "rootless published tcp", model.TransportTCP, false, dw.hostTCPPort, acceptTCPRespBytes, acceptTCPReqBytes)
			assertFlowBytes(t, hostRes, "rootless published udp", model.TransportUDP, false, dw.hostUDPPort, acceptUDPRespBytes, acceptUDPReqBytes)
			t.Logf("rootless published-port scope flows=%d obs=%d dropped=%d (host forwarder attribution split from container backend)",
				len(hostRes.flows), len(hostRes.observations), hostRes.summary.Coverage.Dropped)
			_ = hostClient.Close()
			assertNoResidualPrivilegedProcesses(t)
		} else {
			t.Logf("standard Docker host published port scope not separately asserted in this run (container scope verified)")
		}
	})
}

func modelAddr(raw string) netip.Addr {
	return netip.MustParseAddr(raw)
}

func TestLiveCaptureDefaultEarlyStopTimeoutAndTargetExit(t *testing.T) {
	if !gateRequested("PM_TEST_CAPTURE") {
		t.Skip("optional live capture gate not requested (set PM_TEST_CAPTURE=1)")
	}
	assertHelperInstalled(t)
	version := assertBPFTraceLivePrereqs(t)
	t.Logf("capture lifecycle live evidence: bpftrace=%s byte_scope=%s", version, capture.ByteScopeSocketAppBytes)
	launcher := newRealHelperLauncher()
	w := startWorkloadServer(t)

	// Default duration is 10s and early stop terminates promptly.
	t.Run("default duration and early stop", func(t *testing.T) {
		id := processIDForPID(t, w.PID)
		client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeProcess, Process: &id})
		start, events := startLiveCapture(t, client, access.CaptureParams{})
		if start.Duration != capture.DefaultDuration {
			t.Fatalf("default capture duration = %s, want %s", start.Duration, capture.DefaultDuration)
		}
		waitCaptureBackendAttached(t)
		stopAt := stopLiveCapture(t, client)
		res := drainLiveCapture(t, events, 15*time.Second)
		teardown := res.summaryAt.Sub(stopAt)
		if res.summary == nil || res.summary.Reason != capture.ReasonCancelled || res.summary.Duration != capture.DefaultDuration {
			t.Fatalf("early stop summary = %+v", res.summary)
		}
		if teardown > 8*time.Second {
			t.Fatalf("early stop teardown took %s", teardown)
		}
		if len(res.observations) != 0 || res.summary.Observations != 0 {
			t.Fatalf("no-traffic early stop retained observations: %+v", res.summary)
		}
		t.Logf("default early-stop: duration=%s reason=%s stop_teardown=%s observations=0", res.summary.Duration, res.summary.Reason, teardown)
		_ = client.Close()
		assertNoResidualPrivilegedProcesses(t)
	})

	// Helper-side duration expiry with a silent frontend (no traffic, no stop).
	t.Run("helper-side timeout with silent frontend", func(t *testing.T) {
		id := processIDForPID(t, w.PID)
		client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeProcess, Process: &id})
		started := time.Now()
		start, events := startLiveCapture(t, client, access.CaptureParams{Duration: time.Second})
		if start.Duration != time.Second {
			t.Fatalf("explicit duration = %s, want 1s", start.Duration)
		}
		// Wait for backend to attach; then remain silent and wait for expiry.
		waitCaptureBackendAttached(t)
		res := drainLiveCapture(t, events, 15*time.Second)
		if res.summary == nil || res.summary.Reason != capture.ReasonExpired || res.summary.Duration != time.Second {
			t.Fatalf("silent timeout summary = %+v", res.summary)
		}
		elapsed := time.Since(started)
		if res.summary.EndedAt.Sub(res.summary.StartedAt) < 900*time.Millisecond {
			t.Fatalf("capture active window %s shorter than 1s", res.summary.EndedAt.Sub(res.summary.StartedAt))
		}
		t.Logf("silent-frontend expiry: reason=%s duration=%s observed_window=%s wall_elapsed=%s observations=%d",
			res.summary.Reason, res.summary.Duration, res.summary.EndedAt.Sub(res.summary.StartedAt), elapsed, len(res.observations))
		_ = client.Close()
		assertNoResidualPrivilegedProcesses(t)
	})

	// Target exit ends capture with target_exited and cleans up the backend.
	t.Run("target exit cleanup", func(t *testing.T) {
		target := startWorkloadServer(t)
		id := processIDForPID(t, target.PID)
		client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeProcess, Process: &id})
		_, events := startLiveCapture(t, client, access.CaptureParams{Duration: 5 * time.Second})
		waitCaptureBackendAttached(t)
		target.stop()
		res := drainLiveCapture(t, events, 12*time.Second)
		if res.summary == nil || res.summary.Reason != capture.ReasonTargetExited {
			t.Fatalf("target exit summary = %+v, want target_exited", res.summary)
		}
		t.Logf("target exit: reason=%s observations=%d", res.summary.Reason, res.summary.Observations)
		_ = client.Close()
		assertNoResidualPrivilegedProcesses(t)
	})

	// Closing the helper connection during an active capture tears down the
	// backend process group and helper promptly (frontend disconnect).
	t.Run("disconnect cleanup", func(t *testing.T) {
		id := processIDForPID(t, w.PID)
		client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeProcess, Process: &id})
		_, _ = startLiveCapture(t, client, access.CaptureParams{Duration: 10 * time.Second})
		backend := waitCaptureBackendAttached(t)
		if err := client.Close(); err != nil {
			t.Fatalf("close helper client during capture: %v", err)
		}
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(fmt.Sprintf("/proc/%d", backend.PID)); err != nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", backend.PID)); err == nil {
			t.Fatalf("capture backend pid %d survived helper disconnect", backend.PID)
		}
		assertNoResidualPrivilegedProcesses(t)
		t.Logf("disconnect cleanup: backend pid=%d removed and helper exited", backend.PID)
	})
}

func TestLiveCaptureDeniedAndDropsDistinction(t *testing.T) {
	if !gateRequested("PM_TEST_CAPTURE") {
		t.Skip("optional live capture gate not requested (set PM_TEST_CAPTURE=1)")
	}
	assertHelperInstalled(t)
	assertBPFTraceLivePrereqs(t)
	launcher := newRealHelperLauncher()

	// Denied (non-root) live capability probe is distinct from unavailable and
	// from a successful zero-traffic capture.
	if os.Geteuid() == 0 {
		t.Fatal("live denied capability test expects an ordinary non-root invoking user")
	}
	provider := helper.NewCaptureProvider(helper.Deps{})
	caps, err := provider.Probe(context.Background())
	if err != nil {
		t.Fatalf("unprivileged capability probe returned error: %v", err)
	}
	if caps.Available || caps.ByteScope != capture.ByteScopeSocketAppBytes || len(caps.Reasons) == 0 {
		t.Fatalf("unprivileged capabilities = %+v, want unavailable/denied reasons", caps)
	}
	reason := caps.Reasons[0]
	if reason.State != model.Denied || reason.Reason != "root required for BPF probe" {
		t.Fatalf("unprivileged probe reason = %+v, want Denied root required for BPF probe", reason)
	}
	t.Logf("live denied distinction: available=%v provider=%s byte_scope=%s reason_state=%s reason=%q (not a zero capture)",
		caps.Available, caps.Provider, caps.ByteScope, reason.State, reason.Reason)

	// Live burst under capture exercises drop accounting vs successful zero.
	w := startWorkloadServer(t)
	selfID := processIDForPID(t, os.Getpid())
	client := openLiveHelperClient(t, launcher, access.ScopeRequest{Kind: access.ScopeProcess, Process: &selfID})
	_, events := startLiveCapture(t, client, access.CaptureParams{
		Protocols: []model.Transport{model.TransportUDP},
		Duration:  6 * time.Second,
	})
	waitCaptureBackendAttached(t)
	udpAddr := fmt.Sprintf("127.0.0.1:%d", w.UDPPort)
	conn, err := dialUDPForBurst(udpAddr)
	if err != nil {
		t.Fatalf("dial UDP burst workload: %v", err)
	}
	const burst = 20000
	start := time.Now()
	req := []byte{1}
	for i := 0; i < burst; i++ {
		if _, err := conn.Write(req); err != nil {
			t.Fatalf("burst write %d: %v", i, err)
		}
	}
	burstElapsed := time.Since(start)
	_ = conn.Close()
	time.Sleep(1500 * time.Millisecond)
	stopLiveCapture(t, client)
	res := drainLiveCapture(t, events, 15*time.Second)
	if res.summary == nil || res.summary.Reason != capture.ReasonCancelled {
		t.Fatalf("burst capture summary = %+v", res.summary)
	}
	if res.summary.Observations == 0 && res.summary.Coverage.Dropped == 0 {
		t.Fatalf("burst capture produced neither observations nor drops: %+v", res.summary)
	}
	// Dropped observations, when present, must be surfaced separately and never
	// be presented as a clean successful zero capture.
	if res.summary.Coverage.Dropped > 0 {
		if res.summary.Reason == capture.ReasonCompleted && res.summary.Observations == 0 {
			t.Fatalf("dropped capture mislabeled as successful zero: %+v", res.summary)
		}
	}
	t.Logf("live burst: exchanges=%d elapsed=%s observations=%d flows=%d dropped=%d unsupported=%d out_of_scope=%d",
		burst, burstElapsed, res.summary.Observations, res.summary.Flows,
		res.summary.Coverage.Dropped, res.summary.Coverage.Unsupported, res.summary.Coverage.OutOfScope)
	_ = client.Close()
	assertNoResidualPrivilegedProcesses(t)
}

func dialUDPForBurst(addr string) (net.Conn, error) {
	return net.DialTimeout("udp", addr, 3*time.Second)
}
