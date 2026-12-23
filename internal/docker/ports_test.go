package docker

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func local(tr model.Transport, addr string, port uint16) model.LocalEndpoint {
	return model.LocalEndpoint{Transport: tr, Addr: netip.MustParseAddr(addr), Port: port}
}

func TestBindingsJoinProtocolsAddressesAndEmptyHostPort(t *testing.T) {
	snap := model.ContainerSnapshot{
		State:  model.Measured,
		Engine: model.DockerEngine{SocketPath: "/var/run/docker.sock", Mode: model.DockerModeSystem},
		Containers: []model.Container{{
			ID:          nginxID,
			Name:        "nginx-web",
			State:       "running",
			DataState:   model.Measured,
			Image:       "nginx:latest",
			StartedAt:   time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC),
			HostPID:     4321,
			NetworkMode: "bridge",
			Ports: []model.ContainerPortBinding{
				{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 8080, ContainerPort: 80, Transport: model.TransportTCP},
				{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 5353, ContainerPort: 53, Transport: model.TransportUDP},
				{HostIP: netip.MustParseAddr("::1"), HostPort: 8443, ContainerPort: 443, Transport: model.TransportTCP},
				{HostIP: netip.MustParseAddr("0.0.0.0"), HostPort: 9000, ContainerPort: 9000, Transport: model.TransportTCP},
				{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 6000, ContainerPort: 6000, Transport: model.TransportTCP},
				{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 6000, ContainerPort: 6001, Transport: model.TransportUDP},
				{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 0, ContainerPort: 7000, Transport: model.TransportTCP},
			},
		}},
	}

	got := Bindings(local(model.TransportTCP, "127.0.0.1", 8080), snap)
	if len(got) != 1 {
		t.Fatalf("tcp 8080 bindings = %+v", got)
	}
	if got[0].ContainerPort != 80 || got[0].ContainerID != nginxID || got[0].Attribution != model.AttributionObserved {
		t.Fatalf("tcp 8080 binding = %+v", got[0])
	}
	if got[0].State != model.Measured || got[0].Engine.Mode != model.DockerModeSystem {
		t.Fatalf("binding state/engine = %+v", got[0])
	}

	udp := Bindings(local(model.TransportUDP, "127.0.0.1", 5353), snap)
	if len(udp) != 1 || udp[0].ContainerPort != 53 || udp[0].Local.Transport != model.TransportUDP {
		t.Fatalf("udp binding = %+v", udp)
	}
	if len(Bindings(local(model.TransportTCP, "127.0.0.1", 5353), snap)) != 0 {
		t.Fatal("tcp matched udp-only binding")
	}
	if len(Bindings(local(model.TransportUDP, "127.0.0.1", 8080), snap)) != 0 {
		t.Fatal("udp matched tcp-only binding")
	}

	v6 := Bindings(local(model.TransportTCP, "::1", 8443), snap)
	if len(v6) != 1 || v6[0].ContainerPort != 443 {
		t.Fatalf("ipv6 binding = %+v", v6)
	}
	if len(Bindings(local(model.TransportTCP, "127.0.0.1", 8443), snap)) != 0 {
		t.Fatal("ipv4 matched ipv6-only binding")
	}

	wildcard := Bindings(local(model.TransportTCP, "127.0.0.1", 9000), snap)
	if len(wildcard) != 1 || wildcard[0].ContainerPort != 9000 {
		t.Fatalf("wildcard host bind = %+v", wildcard)
	}

	tcp6000 := Bindings(local(model.TransportTCP, "127.0.0.1", 6000), snap)
	udp6000 := Bindings(local(model.TransportUDP, "127.0.0.1", 6000), snap)
	if len(tcp6000) != 1 || tcp6000[0].ContainerPort != 6000 {
		t.Fatalf("tcp6000 = %+v", tcp6000)
	}
	if len(udp6000) != 1 || udp6000[0].ContainerPort != 6001 {
		t.Fatalf("udp6000 = %+v", udp6000)
	}
	if len(Bindings(local(model.TransportTCP, "127.0.0.1", 7000), snap)) != 0 {
		t.Fatal("empty HostPort routed mapping should not join arbitrary host port")
	}
}

func TestBindingsRootlessHostNetworkAndStoppedLabels(t *testing.T) {
	base := model.Container{
		ID:          nginxID,
		Name:        "web",
		State:       "running",
		DataState:   model.Measured,
		NetworkMode: "bridge",
		StartedAt:   time.Now().Add(-time.Hour),
		HostPID:     100,
		Ports: []model.ContainerPortBinding{
			{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 8080, ContainerPort: 80, Transport: model.TransportTCP},
		},
	}

	rootless := model.ContainerSnapshot{State: model.Measured, Engine: model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless}, Containers: []model.Container{base}}
	b := Bindings(local(model.TransportTCP, "127.0.0.1", 8080), rootless)
	if len(b) != 1 || b[0].Attribution != model.AttributionRootlessForwarder {
		t.Fatalf("rootless binding = %+v", b)
	}
	if !strings.Contains(strings.ToLower(b[0].Reason), "restricted") {
		t.Fatalf("rootless restriction not labeled: %+v", b[0])
	}

	hostnet := base
	hostnet.NetworkMode = "host"
	hostnet.Ports = nil
	systemHost := model.ContainerSnapshot{State: model.Measured, Engine: model.DockerEngine{SocketPath: "/var/run/docker.sock", Mode: model.DockerModeSystem}, Containers: []model.Container{hostnet}}
	hb := Bindings(local(model.TransportTCP, "127.0.0.1", 9999), systemHost)
	if len(hb) != 1 || hb[0].Attribution != model.AttributionHostNetwork || hb[0].ContainerPort != 9999 {
		t.Fatalf("host network binding = %+v", hb)
	}
	rootlessHost := systemHost
	rootlessHost.Engine.Mode = model.DockerModeRootless
	rhb := Bindings(local(model.TransportTCP, "127.0.0.1", 9999), rootlessHost)
	if len(rhb) != 1 || rhb[0].Attribution != model.AttributionHostNetwork {
		t.Fatalf("rootless host network binding = %+v", rhb)
	}
	if rhb[0].State != model.Unavailable || !strings.Contains(strings.ToLower(rhb[0].Reason), "not visible") {
		t.Fatalf("rootless host network state not honest: %+v", rhb[0])
	}

	stopped := base
	stopped.State = "exited"
	snapStopped := model.ContainerSnapshot{State: model.Measured, Engine: model.DockerEngine{Mode: model.DockerModeSystem}, Containers: []model.Container{stopped}}
	sb := Bindings(local(model.TransportTCP, "127.0.0.1", 8080), snapStopped)
	if len(sb) != 1 || sb[0].State != model.Exited || !strings.Contains(strings.ToLower(sb[0].Reason), "stopped") {
		t.Fatalf("stopped binding = %+v", sb)
	}

	unknown := base
	unknown.NetworkMode = ""
	unknown.DataState = model.Incomplete
	unknown.Reason = "malformed port mapping"
	snapUnknown := model.ContainerSnapshot{State: model.Incomplete, Reason: "partial", Engine: model.DockerEngine{Mode: model.DockerModeUnknown}, Containers: []model.Container{unknown}}
	ub := Bindings(local(model.TransportTCP, "127.0.0.1", 8080), snapUnknown)
	if len(ub) != 1 || ub[0].Attribution != model.AttributionUnknown {
		t.Fatalf("unknown binding = %+v", ub)
	}
	if ub[0].State != model.Incomplete || ub[0].Reason == "" {
		t.Fatalf("unknown binding state = %+v", ub[0])
	}

	staleSnap := model.ContainerSnapshot{State: model.Stale, Reason: "engine unavailable", Engine: model.DockerEngine{Mode: model.DockerModeSystem}, Containers: []model.Container{base}}
	st := Bindings(local(model.TransportTCP, "127.0.0.1", 8080), staleSnap)
	if len(st) != 1 || st[0].State != model.Stale || !strings.Contains(st[0].Reason, "stale") && !strings.Contains(st[0].Reason, "unavailable") {
		t.Fatalf("stale binding = %+v", st)
	}
}
