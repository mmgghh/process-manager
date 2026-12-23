package acceptance

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/proxy"
	"github.com/mmgghh/process-manager/internal/sockets"
	"github.com/mmgghh/process-manager/internal/systemd"
)

func percentile(durations []time.Duration, p float64) time.Duration {
	if len(durations) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), durations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func TestLiveHostProcessAndSocketOracle(t *testing.T) {
	if !gateRequested("PM_TEST_HOST") {
		t.Skip("optional live host oracle not requested (set PM_TEST_HOST=1)")
	}
	psPath := requireCommand(t, "ps")
	ssPath := requireCommand(t, "ss")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	extraArgs := []string{"arg one", "--flag=value", "unicode-π"}
	workload := startWorkloadServer(t, extraArgs...)
	if !workload.alive() {
		t.Fatal("workload server not alive")
	}
	addr := fmt.Sprintf("127.0.0.1:%d", workload.TCPPort)

	// AT01/AT06: compare procfs snapshot fields against ps/procfs oracles with
	// equivalent sampling windows.
	reader := procfs.New(procfs.Options{})
	snap1 := reader.Snapshot(ctx)
	if snap1.State == model.Unavailable || snap1.State == model.Denied {
		t.Fatalf("initial procfs snapshot unavailable/denied: state=%v reason=%q", snap1.State, snap1.Reason)
	}
	var proc1 *model.Process
	for i := range snap1.Processes {
		if snap1.Processes[i].ID.PID == workload.PID {
			p := snap1.Processes[i]
			proc1 = &p
			break
		}
	}
	if proc1 == nil {
		t.Fatalf("workload pid %d missing from procfs snapshot", workload.PID)
	}
	psOut, err := exec.CommandContext(ctx, psPath, "-p", strconv.Itoa(workload.PID),
		"-o", "pid=", "-o", "ppid=", "-o", "user=", "-o", "stat=", "-o", "nlwp=", "-o", "etimes=", "-o", "lstart=").CombinedOutput()
	if err != nil {
		t.Fatalf("ps oracle failed: %v: %s", err, psOut)
	}
	fields := strings.Fields(string(psOut))
	if len(fields) < 11 {
		t.Fatalf("ps output too short: %q", psOut)
	}
	psPID, _ := strconv.Atoi(fields[0])
	psPPID, _ := strconv.Atoi(fields[1])
	psUser := fields[2]
	psState := fields[3]
	psThreads, _ := strconv.Atoi(fields[4])
	psElapsed, _ := strconv.ParseInt(fields[5], 10, 64)
	lstartText := strings.Join(fields[6:11], " ")
	if psPID != proc1.ID.PID || psPPID != proc1.PPID {
		t.Fatalf("PID/PPID mismatch: ps=%d/%d procfs=%d/%d", psPID, psPPID, proc1.ID.PID, proc1.PPID)
	}
	if len(psState) == 0 || string(proc1.State) != psState[:1] {
		t.Fatalf("state mismatch: ps=%q procfs=%q", psState, proc1.State)
	}
	if proc1.UserInfo.State == model.Measured {
		if proc1.UserInfo.Value != psUser {
			t.Fatalf("user mismatch: ps=%q procfs=%q", psUser, proc1.UserInfo.Value)
		}
	} else if proc1.User != psUser {
		t.Fatalf("user fallback mismatch: ps=%q procfs=%q state=%v", psUser, proc1.User, proc1.UserInfo.State)
	}
	if proc1.Threads.State != model.Measured || proc1.Threads.Value != psThreads {
		t.Fatalf("thread count mismatch: ps=%d procfs=%+v", psThreads, proc1.Threads)
	}
	lstart, lerr := time.ParseInLocation("Mon Jan _2 15:04:05 2006", lstartText, time.Local)
	if lerr != nil {
		t.Fatalf("parse ps lstart %q: %v", lstartText, lerr)
	}
	if diff := proc1.StartTime.Sub(lstart); diff > 2*time.Second || diff < -2*time.Second {
		t.Fatalf("start time mismatch: ps=%s procfs=%s diff=%v", lstart, proc1.StartTime, diff)
	}
	if diff := proc1.Uptime - time.Duration(psElapsed)*time.Second; diff > 2*time.Second || diff < -2*time.Second {
		t.Fatalf("uptime mismatch: ps etimes=%ds procfs=%s diff=%v", psElapsed, proc1.Uptime, diff)
	}
	cmdlineData, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", workload.PID))
	if err != nil {
		t.Fatalf("read cmdline oracle: %v", err)
	}
	oracleArgs := procfs.ParseCmdline(cmdlineData)
	if proc1.Args.State != model.Measured {
		t.Fatalf("procfs argv state = %v reason=%q", proc1.Args.State, proc1.Args.Reason)
	}
	if len(proc1.Args.Value) != len(oracleArgs) {
		t.Fatalf("argv boundary count = %d, want %d: %q vs %q", len(proc1.Args.Value), len(oracleArgs), proc1.Args.Value, oracleArgs)
	}
	for i := range oracleArgs {
		if proc1.Args.Value[i] != oracleArgs[i] {
			t.Fatalf("argv[%d] = %q, want oracle %q", i, proc1.Args.Value[i], oracleArgs[i])
		}
	}
	if len(oracleArgs) != len(extraArgs)+1 || oracleArgs[1] != extraArgs[0] || oracleArgs[2] != extraArgs[1] || oracleArgs[3] != extraArgs[2] {
		t.Fatalf("controlled argv boundaries not preserved: %q", oracleArgs)
	}
	exeOracle, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", workload.PID))
	if err != nil {
		t.Fatalf("read exe oracle: %v", err)
	}
	if proc1.Exe.State != model.Measured || proc1.Exe.Value != exeOracle {
		t.Fatalf("exe mismatch: procfs=%+v oracle=%q", proc1.Exe, exeOracle)
	}

	// Second sample provides a measured CPU window and RSS; compare memory
	// against ps RSS oracle.
	time.Sleep(250 * time.Millisecond)
	snap2 := reader.Snapshot(ctx)
	var proc2 *model.Process
	for i := range snap2.Processes {
		if snap2.Processes[i].ID.PID == workload.PID {
			p := snap2.Processes[i]
			proc2 = &p
			break
		}
	}
	if proc2 == nil {
		t.Fatal("workload disappeared from second snapshot")
	}
	if proc1.CPU.State != model.Waiting {
		t.Fatalf("first CPU sample state = %v, want Waiting", proc1.CPU.State)
	}
	if proc2.CPU.State != model.Measured || proc2.CPU.Value < 0 {
		t.Fatalf("second CPU sample = %+v, want non-negative Measured", proc2.CPU)
	}
	psRSSOut, err := exec.CommandContext(ctx, psPath, "-p", strconv.Itoa(workload.PID), "-o", "rss=").Output()
	if err != nil {
		t.Fatalf("ps rss oracle failed: %v", err)
	}
	psRSSKB, err := strconv.ParseUint(strings.TrimSpace(string(psRSSOut)), 10, 64)
	if err != nil {
		t.Fatalf("parse ps rss %q: %v", psRSSOut, err)
	}
	if proc2.RSS.State != model.Measured {
		t.Fatalf("RSS state = %v reason=%q", proc2.RSS.State, proc2.RSS.Reason)
	}
	psRSS := psRSSKB * 1024
	diff := int64(proc2.RSS.Value) - int64(psRSS)
	if diff < 0 {
		diff = -diff
	}
	tolerance := int64(8 << 20)
	if extra := int64(psRSS) / 4; extra > tolerance {
		tolerance = extra
	}
	if diff > tolerance {
		t.Fatalf("RSS mismatch: procfs=%d ps=%d diff=%d tolerance=%d", proc2.RSS.Value, psRSS, diff, tolerance)
	}

	// Detail PSS/SmapsSwap compare against direct smaps_rollup oracle values.
	wantPSS, wantSwap := readSmapsRollupOracle(t, workload.PID)
	detail := reader.Detail(ctx, processIDForPID(t, workload.PID))
	if detail.State == model.Exited {
		t.Fatalf("detail unexpectedly Exited: %+v", detail)
	}
	if wantPSS >= 0 {
		if detail.PSS.State != model.Measured {
			t.Fatalf("PSS state = %v reason=%q", detail.PSS.State, detail.PSS.Reason)
		}
		if d := absDiffU64(detail.PSS.Value, uint64(wantPSS)); d > uint64(4<<20) && detail.PSS.Value < uint64(wantPSS)*3/4 {
			t.Fatalf("PSS mismatch: procfs=%d oracle=%d", detail.PSS.Value, wantPSS)
		}
	}
	if wantSwap >= 0 && detail.SmapsSwap.State == model.Measured {
		if d := absDiffU64(detail.SmapsSwap.Value, uint64(wantSwap)); d > uint64(4<<20) {
			t.Fatalf("SmapsSwap mismatch: procfs=%d oracle=%d", detail.SmapsSwap.Value, wantSwap)
		}
	}

	// systemd membership is typed when available; never claims service
	// ownership without matching MainPID.
	resolver := systemd.NewDBusResolver()
	unit := resolver.Resolve(ctx, workload.PID)
	if unit.State == model.Measured {
		if unit.Unit == "" {
			t.Fatalf("measured systemd membership has empty unit: %+v", unit)
		}
		if unit.Relationship == model.UnitRelationshipOwner && unit.MainPID != workload.PID {
			t.Fatalf("service ownership claimed with MainPID %d != pid %d: %+v", unit.MainPID, workload.PID, unit)
		}
		t.Logf("systemd membership: unit=%q type=%q relationship=%q source=%q", unit.Unit, unit.UnitType, unit.Relationship, unit.Source)
	} else {
		t.Logf("systemd membership unavailable as documented: state=%v reason=%q", unit.State, unit.Reason)
	}

	// AT10/AT12 host socket oracle: compare sockets.Dump and ownership against
	// ss -H -tunap using equivalent windows while the listeners are stable.
	ownerID := processIDForPID(t, workload.PID)
	conn, clientPort, err := openTCPConn(addr)
	if err != nil {
		t.Fatalf("open established TCP connection: %v", err)
	}
	defer conn.Close()
	snapSockets, err := sockets.Dump(ctx)
	if err != nil || snapSockets.State != model.Measured {
		t.Fatalf("sockets.Dump = state %v reason=%q err=%v", snapSockets.State, snapSockets.Reason, err)
	}
	ssOut, err := exec.CommandContext(ctx, ssPath, "-H", "-tunap").CombinedOutput()
	if err != nil {
		t.Fatalf("ss oracle failed: %v: %s", err, ssOut)
	}
	owners := sockets.Owners(procfs.DefaultRoot, snapSockets, sockets.OwnerFilter{})
	var tcpListen, udpBound *model.Socket
	for i := range snapSockets.Sockets {
		sock := snapSockets.Sockets[i]
		if sock.ID.Local.Port() != uint16(workload.TCPPort) || !sock.ID.Local.Addr().IsLoopback() {
			continue
		}
		switch sock.ID.Transport {
		case model.TransportTCP:
			if sock.State == model.SocketListen {
				s := sock
				tcpListen = &s
			}
		case model.TransportUDP:
			s := sock
			udpBound = &s
		}
	}
	if tcpListen == nil || udpBound == nil {
		t.Fatalf("host socket dump missing TCP listener or UDP bound socket on port %d", workload.TCPPort)
	}
	if tcpListen.ID == udpBound.ID {
		t.Fatal("TCP and UDP sockets on same port collided in identity")
	}
	for _, sock := range []model.Socket{*tcpListen, *udpBound} {
		list := owners[sock.ID]
		foundOwner := false
		for _, id := range list {
			if id == ownerID {
				foundOwner = true
			}
		}
		if !foundOwner {
			t.Fatalf("owners for %s/%s = %+v, want workload %+v", sock.ID.Transport, sock.ID.Local, list, ownerID)
		}
	}
	ssText := string(ssOut)
	for _, want := range []string{
		fmt.Sprintf("127.0.0.1:%d", workload.TCPPort),
		fmt.Sprintf("pid=%d", workload.PID),
	} {
		if !strings.Contains(ssText, want) {
			t.Fatalf("ss oracle missing %q for controlled listeners:\n%s", want, ssText)
		}
	}
	if !ssHasTransportEndpoint(ssText, "tcp", fmt.Sprintf("127.0.0.1:%d", workload.TCPPort)) {
		t.Fatalf("ss oracle missing TCP listener 127.0.0.1:%d:\n%s", workload.TCPPort, ssText)
	}
	if !ssHasTransportEndpoint(ssText, "udp", fmt.Sprintf("127.0.0.1:%d", workload.TCPPort)) {
		t.Fatalf("ss oracle missing UDP socket 127.0.0.1:%d:\n%s", workload.TCPPort, ssText)
	}
	// Established connection endpoints must agree between dump and ss.
	clientLocal := fmt.Sprintf("127.0.0.1:%d", clientPort)
	serverLocal := fmt.Sprintf("127.0.0.1:%d", workload.TCPPort)
	estFound := false
	for _, sock := range snapSockets.Sockets {
		if sock.State != model.SocketEstablished || sock.ID.Transport != model.TransportTCP {
			continue
		}
		if sock.ID.Local.String() == clientLocal && sock.ID.Remote.String() == serverLocal {
			estFound = true
		}
	}
	if !estFound {
		t.Fatalf("sockets.Dump missing established client socket %s -> %s", clientLocal, serverLocal)
	}
	if !ssHasEndpoint(ssText, serverLocal) || !ssHasEndpoint(ssText, clientLocal) {
		t.Fatalf("ss oracle missing established endpoints %s / %s:\n%s", clientLocal, serverLocal, ssText)
	}

	// List refresh timing evidence on the live host (recorded separately from
	// fixture numbers in docs/performance.md).
	var refreshDurations []time.Duration
	var lastCount int
	for i := 0; i < 10; i++ {
		start := time.Now()
		snap := reader.Snapshot(ctx)
		refreshDurations = append(refreshDurations, time.Since(start))
		lastCount = len(snap.Processes)
	}
	t.Logf("live host snapshot: processes=%d median=%s p95=%s",
		lastCount, percentile(refreshDurations, 0.5), percentile(refreshDurations, 0.95))

	// AT13 live loopback proxy endpoint integration: operator-supplied numeric
	// endpoint vs real local listener and observed peer, no credentials.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback proxy endpoint: %v", err)
	}
	defer ln.Close()
	proxyPort := ln.Addr().(*net.TCPAddr).Port
	const (
		proxyUserSentinel = "HOSTPROXYUSER_SENTINEL_b71e"
		proxyPassSentinel = "HOSTPROXYPASS_SENTINEL_6a42"
		proxyQuerySent    = "HOSTPROXYQUERY_SENTINEL_2df9"
	)
	settings := []model.ProxySetting{{
		Key:     "HTTP_PROXY",
		Display: fmt.Sprintf("http://%s:%s@proxy.example:3128/?token=%s", proxyUserSentinel, proxyPassSentinel, proxyQuerySent),
		State:   model.Measured,
	}}
	known := []proxy.KnownEndpoint{{Host: "127.0.0.1", Port: uint16(proxyPort)}}
	sockSnap1, err := sockets.Dump(ctx)
	if err != nil || sockSnap1.State != model.Measured {
		t.Fatalf("sockets.Dump for proxy evidence: state=%v reason=%q err=%v", sockSnap1.State, sockSnap1.Reason, err)
	}
	ev := proxy.Evidence(settings, sockSnap1, known)
	if ev.State != model.Measured || len(ev.Endpoints) != 1 {
		t.Fatalf("proxy evidence = %+v", ev)
	}
	ep := ev.Endpoints[0]
	if ep.State != model.Measured || ep.Listener == nil || ep.Listener.Local.Port() != uint16(proxyPort) {
		t.Fatalf("operator endpoint did not associate real local listener: %+v", ep)
	}
	if ep.Protocol != proxy.ProtocolUnknown {
		t.Fatalf("unproven protocol label = %q, want %q", ep.Protocol, proxy.ProtocolUnknown)
	}
	if !strings.Contains(ev.Reason, "request routing unknown") {
		t.Fatalf("evidence did not state request routing unknown: %q", ev.Reason)
	}
	rawEv, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{proxyUserSentinel, proxyPassSentinel, proxyQuerySent} {
		if strings.Contains(string(rawEv), secret) {
			t.Fatalf("proxy evidence leaked credential sentinel %q: %s", secret, rawEv)
		}
	}

	// Real accepted loopback peer produces observed peer evidence as well.
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	clientConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort), 2*time.Second)
	if err != nil {
		t.Fatalf("dial loopback proxy listener: %v", err)
	}
	defer clientConn.Close()
	var serverConn net.Conn
	select {
	case serverConn = <-accepted:
		defer serverConn.Close()
	case <-time.After(2 * time.Second):
		t.Fatal("proxy listener did not accept loopback peer")
	}
	sockSnap2, err := sockets.Dump(ctx)
	if err != nil || sockSnap2.State != model.Measured {
		t.Fatalf("sockets.Dump for proxy peer: %v state=%v", err, sockSnap2.State)
	}
	ev2 := proxy.Evidence(settings, sockSnap2, known)
	if len(ev2.Endpoints) != 1 || ev2.Endpoints[0].ObservedPeers < 1 {
		t.Fatalf("loopback peer not reported as observed evidence: %+v", ev2.Endpoints)
	}
	if len(ev2.Observed) == 0 {
		t.Fatalf("loopback peer produced no observation: %+v", ev2)
	}
	rawEv2, _ := json.Marshal(ev2)
	for _, secret := range []string{proxyUserSentinel, proxyPassSentinel, proxyQuerySent} {
		if strings.Contains(string(rawEv2), secret) {
			t.Fatalf("proxy peer evidence leaked credential sentinel %q", secret)
		}
	}

	// Port 443 alone stays protocol unknown (no endpoint protocol claim).
	ev443 := proxy.Evidence(nil, sockSnap2, []proxy.KnownEndpoint{{Host: "127.0.0.1", Port: 443}})
	if len(ev443.Endpoints) != 1 || ev443.Endpoints[0].Protocol != proxy.ProtocolUnknown {
		t.Fatalf("port 443 without protocol evidence = %+v", ev443.Endpoints)
	}
}

func readSmapsRollupOracle(t *testing.T, pid int) (int64, int64) {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	if err != nil {
		return -1, -1
	}
	var pss, swap int64 = -1, -1
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "Pss:":
			if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				pss = v * 1024
			}
		case "SwapPss:":
			if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				swap = v * 1024
			}
		}
	}
	return pss, swap
}

func absDiffU64(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}

func ssHasTransportEndpoint(output, transport, endpoint string) bool {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		if !strings.HasPrefix(fields[0], transport) {
			continue
		}
		if fields[4] == endpoint || strings.HasSuffix(fields[4], endpoint) {
			return true
		}
	}
	return false
}

func ssHasEndpoint(output, endpoint string) bool {
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, endpoint) {
			return true
		}
	}
	return false
}
