package acceptance

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/sockets"
	"github.com/mmgghh/process-manager/internal/tui"
)

func TestDockerLiveModeAssertionsWorkloadAndCleanup(t *testing.T) {
	required := dockerGateRequested()
	socketPath, mode := requireDockerGate(t, required)
	if mode != model.DockerModeRootless && mode != model.DockerModeSystem {
		t.Fatalf("unexpected docker mode %q", mode)
	}
	requireCommand(t, "docker")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// Assert the requested mode against /info SecurityOptions through both the
	// product client and the independent Docker CLI oracle before any mutation.
	assertDockerEngineMode(t, socketPath, mode)

	// Register leftover verification before workload cleanup is registered so
	// this cleanup runs after t.Cleanup removes the exact created container.
	var createdID, createdRunID string
	t.Cleanup(func() {
		if createdID == "" || createdRunID == "" {
			return
		}
		if out, err := dockerCLI(socketPath, 10*time.Second, "inspect", createdID); err == nil && len(strings.TrimSpace(string(out))) > 0 {
			t.Errorf("created container %s was not removed", createdID)
		}
		out, err := dockerCLI(socketPath, 10*time.Second, "ps", "-aq", "--filter", "label="+acceptanceRunLabel+"="+createdRunID)
		if err == nil && strings.TrimSpace(string(out)) != "" {
			t.Errorf("leftover containers for run %s: %s", createdRunID, out)
		}
	})

	workload := startDockerWorkload(t, socketPath)
	createdID = workload.containerID
	createdRunID = workload.runID

	// Bounded loopback TCP and UDP traffic through the published mappings.
	tcpLocal, err := exchangeTCP(fmt.Sprintf("127.0.0.1:%d", workload.hostTCPPort), acceptTCPReqBytes, acceptTCPRespBytes)
	if err != nil {
		t.Fatalf("TCP traffic through published port failed: %v", err)
	}
	udpRes, err := exchangeUDP(fmt.Sprintf("127.0.0.1:%d", workload.hostUDPPort), acceptUDPReqBytes, acceptUDPRespBytes)
	if err != nil {
		t.Fatalf("UDP traffic through published port failed: %v", err)
	}
	if tcpLocal <= 0 || udpRes.LocalPort <= 0 {
		t.Fatalf("bounded exchange produced invalid local ports tcp=%d udp=%d", tcpLocal, udpRes.LocalPort)
	}

	client := docker.NewClient(model.DockerEngine{SocketPath: socketPath, Mode: model.DockerModeUnknown})
	defer client.Close()
	container := client.Container(ctx, workload.containerID)
	if container.DataState != model.Measured {
		t.Fatalf("container inspect state=%v reason=%q", container.DataState, container.Reason)
	}
	if container.ID != workload.containerID || container.Name != workload.name {
		t.Fatalf("container identity = %s/%q, want %s/%q", container.ID, container.Name, workload.containerID, workload.name)
	}
	if container.Labels[acceptanceRunLabel] != workload.runID {
		t.Fatalf("container label missing run ID: %+v", container.Labels)
	}
	if container.StartedAt.IsZero() || container.HostPID <= 0 {
		t.Fatalf("container inspect missing StartedAt/HostPID: %+v", container)
	}
	if container.ContainerPID != 1 {
		t.Fatalf("container PID from NSpid = %d, want 1 (host pid %d)", container.ContainerPID, container.HostPID)
	}
	if container.CgroupID == 0 {
		t.Fatalf("procfs-reconciled cgroup missing: cgroup=%d netns=%d", container.CgroupID, container.NetNSInode)
	}
	if container.NetNSInode == 0 {
		// Standard rootful Docker container processes are root-owned; an
		// unprivileged user normally cannot stat /proc/<pid>/ns/net due to
		// ptrace access checks. That must be an explicit unavailable value
		// (0), not a silent failure when procfs is readable.
		if _, err := os.Stat(fmt.Sprintf("/proc/%d/ns/net", container.HostPID)); err == nil {
			t.Fatalf("procfs-reconciled netns missing despite readable /proc/%d/ns/net", container.HostPID)
		}
		if mode != model.DockerModeSystem {
			t.Fatalf("rootless container netns inode missing: cgroup=%d netns=%d", container.CgroupID, container.NetNSInode)
		}
		t.Logf("container netns inode unavailable to unprivileged user (standard Docker); expected explicit 0")
	}
	var sawTCP, sawUDP bool
	for _, p := range container.Ports {
		if p.ContainerPort != uint16(workload.containerPort) || !p.HostIP.IsLoopback() || p.HostPort == 0 {
			continue
		}
		switch p.Transport {
		case model.TransportTCP:
			sawTCP = int(p.HostPort) == workload.hostTCPPort
		case model.TransportUDP:
			sawUDP = int(p.HostPort) == workload.hostUDPPort
		}
	}
	if !sawTCP || !sawUDP {
		t.Fatalf("container mappings missing TCP/UDP loopback bindings: %+v", container.Ports)
	}

	snapshot := client.Snapshot(ctx)
	var snapContainer *model.Container
	for i := range snapshot.Containers {
		if strings.EqualFold(snapshot.Containers[i].ID, workload.containerID) {
			c := snapshot.Containers[i]
			snapContainer = &c
			break
		}
	}
	if snapContainer == nil || snapContainer.DataState != model.Measured {
		t.Fatalf("snapshot missing measured test container: %+v", snapContainer)
	}
	if snapshot.Engine.Mode != mode {
		t.Fatalf("snapshot engine mode = %s, want %s", snapshot.Engine.Mode, mode)
	}

	expectedAttribution := model.AttributionObserved
	if mode == model.DockerModeRootless {
		expectedAttribution = model.AttributionRootlessForwarder
	}
	for _, tc := range []struct {
		transport model.Transport
		hostPort  int
	}{
		{model.TransportTCP, workload.hostTCPPort},
		{model.TransportUDP, workload.hostUDPPort},
	} {
		bindings := docker.Bindings(model.LocalEndpoint{
			Transport: tc.transport,
			Addr:      netip.MustParseAddr("127.0.0.1"),
			Port:      uint16(tc.hostPort),
		}, snapshot)
		found := false
		for _, b := range bindings {
			if strings.EqualFold(b.ContainerID, workload.containerID) {
				found = true
				if b.ContainerPort != uint16(workload.containerPort) || b.ContainerName != workload.name {
					t.Fatalf("%s binding wrong container mapping: %+v", tc.transport, b)
				}
				if b.State != model.Measured || b.Attribution != expectedAttribution {
					t.Fatalf("%s binding state/attribution = %v/%v, want measured/%v (%+v)", tc.transport, b.State, b.Attribution, expectedAttribution, b)
				}
				if mode == model.DockerModeRootless && !strings.Contains(strings.ToLower(b.Reason), "restricted") {
					t.Fatalf("rootless binding missing restricted backend reason: %+v", b)
				}
			}
		}
		if !found {
			t.Fatalf("no docker.Bindings entry for %s 127.0.0.1:%d in %+v", tc.transport, tc.hostPort, bindings)
		}
	}

	// Host socket view must show the published TCP listener and UDP socket
	// without TCP/UDP collision.
	sockSnap, err := sockets.Dump(ctx)
	if err != nil || sockSnap.State != model.Measured {
		t.Fatalf("host sockets.Dump state=%v reason=%q err=%v", sockSnap.State, sockSnap.Reason, err)
	}
	hostTCPFound, hostUDPFound := false, false
	for _, sock := range sockSnap.Sockets {
		if !sock.ID.Local.Addr().IsLoopback() {
			continue
		}
		switch {
		case sock.ID.Transport == model.TransportTCP && sock.State == model.SocketListen && int(sock.ID.Local.Port()) == workload.hostTCPPort:
			hostTCPFound = true
		case sock.ID.Transport == model.TransportUDP && int(sock.ID.Local.Port()) == workload.hostUDPPort:
			hostUDPFound = true
		}
	}
	if !hostTCPFound || !hostUDPFound {
		t.Fatalf("host socket table missing published mappings tcp=%d udp=%d (found tcp=%v udp=%v)", workload.hostTCPPort, workload.hostUDPPort, hostTCPFound, hostUDPFound)
	}
	hostOwners := sockets.Owners(procfs.DefaultRoot, sockSnap, sockets.OwnerFilter{})
	for _, sock := range sockSnap.Sockets {
		if sock.ID.Local.Port() != uint16(workload.hostTCPPort) && sock.ID.Local.Port() != uint16(workload.hostUDPPort) {
			continue
		}
		if !sock.ID.Local.Addr().IsLoopback() {
			continue
		}
		if mode == model.DockerModeRootless {
			// Host published rootless ports are owned by a forwarder, never
			// blindly attributed to the container backend PID.
			for _, owner := range hostOwners[sock.ID] {
				if owner.PID == container.HostPID {
					t.Fatalf("rootless host socket %s incorrectly attributed to container init PID %d", sock.ID.Transport, container.HostPID)
				}
			}
		}
	}

	// PID translation and final TUI Docker/container paths from real procfs +
	// Docker data: host PID from inspect, container PID 1 from NSpid.
	reader := procfs.New(procfs.Options{})
	psnap := reader.Snapshot(ctx)
	var initProc *model.Process
	for i := range psnap.Processes {
		if psnap.Processes[i].ID.PID == container.HostPID {
			p := psnap.Processes[i]
			initProc = &p
			break
		}
	}
	if initProc == nil {
		t.Fatalf("container init host PID %d missing from procfs snapshot", container.HostPID)
	}
	if initProc.ContainerPID != 1 {
		t.Fatalf("procfs NSpid container PID = %d, want 1 (NSpid=%v)", initProc.ContainerPID, initProc.NSpid)
	}
	minimalSnap := model.ProcessSnapshot{
		State:      model.Measured,
		ObservedAt: time.Now(),
		BootID:     psnap.BootID,
		Processes:  []model.Process{*initProc},
	}
	containersForTUI := model.ContainerSnapshot{
		State:      model.Measured,
		ObservedAt: time.Now(),
		Engine:     snapshot.Engine,
		Containers: []model.Container{container},
	}
	app := tui.NewApp(tui.AppOptions{
		Width: 160, Height: 50, Theme: tui.DefaultTheme(), Now: time.Now, Hostname: "debian13",
		InitialSnapshot:   &minimalSnap,
		InitialContainers: &containersForTUI,
	})
	surface := tui.NewSurface(160, 50)
	app.Render(surface)
	text := surface.Text()
	labelPrefix := workload.name
	if len(labelPrefix) > 10 {
		labelPrefix = labelPrefix[:10]
	}
	if !strings.Contains(text, "container "+labelPrefix) {
		t.Fatalf("container label not joined to init process row:\n%s", text)
	}
	app.Update(tui.KeyEvent{Key: tui.KeyRune, Rune: 'C'})
	if !app.ContainerDetailsOpen() {
		t.Fatal("C did not open container detail overlay")
	}
	surface = tui.NewSurface(160, 50)
	app.Render(surface)
	text = surface.Text()
	lower := strings.ToLower(text)
	for _, want := range []string{
		fmt.Sprintf("host pid %d", container.HostPID),
		"container pid 1",
		workload.name,
		fmt.Sprintf("127.0.0.1:%d", workload.hostTCPPort),
		fmt.Sprintf("127.0.0.1:%d", workload.hostUDPPort),
		"18080",
	} {
		if !strings.Contains(lower, strings.ToLower(want)) {
			t.Fatalf("container detail missing %q:\n%s", want, text)
		}
	}
	if mode == model.DockerModeRootless {
		for _, want := range []string{"restricted", "rootless forwarder"} {
			if !strings.Contains(lower, want) {
				t.Fatalf("rootless container detail missing %q:\n%s", want, text)
			}
		}
	}
	// Validate cleanup will run; explicit removal happens in t.Cleanup.
	if _, err := os.Stat(socketPath); err != nil {
		t.Fatalf("docker socket vanished during test: %v", err)
	}
}
