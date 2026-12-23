package proxy

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func testSocket(transport model.Transport, local, remote string, state model.SocketState, inode uint64) model.Socket {
	la := netip.MustParseAddrPort(local)
	ra := netip.MustParseAddrPort(remote)
	return model.Socket{
		ID: model.SocketID{
			NetNSInode: 99,
			Family:     model.AddressFamilyIPv4,
			Transport:  transport,
			Local:      la,
			Remote:     ra,
			Inode:      inode,
			Cookie:     inode + 1000,
		},
		State: state,
	}
}

func TestEvidenceSeparatesLaunchSettingsAndObservedPeersWithoutCredentials(t *testing.T) {
	settings := []model.ProxySetting{
		{Key: "HTTP_PROXY", Display: "http://alice:supersecret@proxy.local:3128/", State: model.Measured, Reason: "http://alice:supersecret@proxy.local"},
		{Key: "https_proxy", Display: "http://bob:topsecret@secure.local:8443", State: model.Measured},
		{Key: "NO_PROXY", Display: "localhost,127.0.0.1,user:pass@internal", State: model.Measured},
		{Key: "ALL_PROXY", Display: "not a url", State: model.Incomplete, Reason: "invalid proxy value"},
	}
	snap := model.SocketSnapshot{
		State:      model.Measured,
		ObservedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC),
		NetNSInode: 99,
		Sockets: []model.Socket{
			testSocket(model.TransportTCP, "127.0.0.1:3128", "0.0.0.0:0", model.SocketListen, 10),
			testSocket(model.TransportTCP, "127.0.0.1:50000", "127.0.0.1:3128", model.SocketEstablished, 20),
			testSocket(model.TransportUDP, "127.0.0.1:3128", "0.0.0.0:0", model.SocketUnconnected, 30),
		},
	}
	ev := Evidence(settings, snap, []KnownEndpoint{{Host: "127.0.0.1", Port: 3128}})
	if ev.State != model.Measured {
		t.Fatalf("evidence state = %v reason=%q", ev.State, ev.Reason)
	}
	if len(ev.LaunchSettings) != 4 {
		t.Fatalf("launch settings = %+v", ev.LaunchSettings)
	}
	if ev.LaunchSettings[0].Display != "http://proxy.local:3128/" {
		t.Fatalf("credentials not stripped from display: %q", ev.LaunchSettings[0].Display)
	}
	if ev.LaunchSettings[1].Display != "http://secure.local:8443" {
		t.Fatalf("lowercase setting not redacted: %q", ev.LaunchSettings[1].Display)
	}
	if ev.LaunchSettings[3].Display != InvalidPlaceholder {
		t.Fatalf("invalid setting display = %q", ev.LaunchSettings[3].Display)
	}
	if len(ev.Observed) < 3 {
		t.Fatalf("expected listener and peer observations, got %+v", ev.Observed)
	}
	foundListener, foundPeer := false, false
	for _, ob := range ev.Observed {
		if ob.Listener == nil {
			t.Fatalf("observation missing listener link: %+v", ob)
		}
		if ob.SocketID.Inode == 10 || ob.SocketID.Inode == 30 {
			foundListener = true
		}
		if ob.SocketID.Inode == 20 {
			foundPeer = true
			if ob.Peer != netip.MustParseAddrPort("127.0.0.1:3128") {
				t.Fatalf("peer = %v", ob.Peer)
			}
		}
		if ob.Protocol != ProtocolUnknown {
			t.Fatalf("port 3128 inferred protocol %q", ob.Protocol)
		}
	}
	if !foundListener || !foundPeer {
		t.Fatalf("listener=%v peer=%v observations=%+v", foundListener, foundPeer, ev.Observed)
	}
	// Stored evidence values must never contain credentials.
	blob := dumpEvidence(ev)
	for _, secret := range []string{"supersecret", "topsecret", "alice", "bob", "user:pass"} {
		if strings.Contains(blob, secret) {
			t.Fatalf("credential %q leaked in evidence: %s", secret, blob)
		}
	}
	if !strings.Contains(strings.ToLower(ev.Reason), "routing unknown") {
		t.Fatalf("evidence must not claim request routes: %q", ev.Reason)
	}
}

func dumpEvidence(ev model.ProxyEvidence) string {
	var b strings.Builder
	b.WriteString(ev.Reason)
	for _, s := range ev.LaunchSettings {
		b.WriteString("|")
		b.WriteString(s.Key)
		b.WriteString("|")
		b.WriteString(s.Display)
		b.WriteString("|")
		b.WriteString(s.Reason)
	}
	for _, o := range ev.Observed {
		b.WriteString("|")
		b.WriteString(o.Protocol)
		b.WriteString("|")
		b.WriteString(o.Endpoint)
		b.WriteString("|")
		b.WriteString(o.Reason)
	}
	for _, e := range ev.Endpoints {
		b.WriteString("|")
		b.WriteString(e.Endpoint)
		b.WriteString("|")
		b.WriteString(e.Reason)
	}
	return b.String()
}

func TestEvidenceAssociatesLoopbackLocalAndWildcardListeners(t *testing.T) {
	snap := model.SocketSnapshot{
		State:      model.Measured,
		ObservedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC),
		Sockets: []model.Socket{
			testSocket(model.TransportTCP, "0.0.0.0:8080", "0.0.0.0:0", model.SocketListen, 1),
			testSocket(model.TransportTCP, "127.0.0.1:8443", "0.0.0.0:0", model.SocketListen, 2),
			testSocket(model.TransportTCP, "[::1]:8443", "0.0.0.0:0", model.SocketListen, 5),
			testSocket(model.TransportUDP, "127.0.0.1:5353", "0.0.0.0:0", model.SocketUnconnected, 3),
			testSocket(model.TransportTCP, "127.0.0.1:9999", "127.0.0.1:8443", model.SocketEstablished, 4),
		},
	}
	cases := []struct {
		name  string
		host  string
		port  uint16
		inode uint64
	}{
		{"loopback to wildcard listener", "127.0.0.1", 8080, 1},
		{"localhost alias", "localhost", 8443, 2},
		{"local alias", "local", 8443, 2},
		{"ipv6 loopback localhost", "::1", 8443, 5},
		{"udp unconnected", "127.0.0.1", 5353, 3},
		{"wildcard endpoint matches any listener", "0.0.0.0", 8080, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := Evidence(nil, snap, []KnownEndpoint{{Host: tc.host, Port: tc.port}})
			if ev.State != model.Measured {
				t.Fatalf("state = %v reason=%q", ev.State, ev.Reason)
			}
			found := false
			for _, ob := range ev.Observed {
				if ob.Listener != nil && ob.Listener.Inode == tc.inode {
					found = true
				}
			}
			if !found {
				t.Fatalf("listener inode %d not associated: %+v", tc.inode, ev.Observed)
			}
		})
	}
}

func TestEvidenceDoesNotResolveHostnamesByDefault(t *testing.T) {
	snap := model.SocketSnapshot{
		State:      model.Measured,
		ObservedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC),
		Sockets: []model.Socket{
			testSocket(model.TransportTCP, "127.0.0.1:3128", "0.0.0.0:0", model.SocketListen, 1),
		},
	}
	ev := Evidence(nil, snap, []KnownEndpoint{{Host: "proxy.example.test", Port: 3128}})
	if ev.State != model.Incomplete || !strings.Contains(strings.ToLower(ev.Reason), "hostname") {
		t.Fatalf("hostname default evidence = state %v reason=%q", ev.State, ev.Reason)
	}
	if len(ev.Observed) != 0 {
		t.Fatalf("hostname resolved without explicit action: %+v", ev.Observed)
	}
	if len(ev.Endpoints) != 1 || ev.Endpoints[0].State != model.Incomplete {
		t.Fatalf("endpoint evidence = %+v", ev.Endpoints)
	}
}

type fakeResolver struct {
	calls atomic.Int32
	fn    func(ctx context.Context, host string) ([]netip.Addr, error)
}

func (r *fakeResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	r.calls.Add(1)
	return r.fn(ctx, host)
}

func TestEvidenceExplicitHostnameResolutionIsLabeledAndBounded(t *testing.T) {
	snap := model.SocketSnapshot{
		State:      model.Measured,
		ObservedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC),
		Sockets: []model.Socket{
			testSocket(model.TransportTCP, "127.0.0.1:3128", "0.0.0.0:0", model.SocketListen, 1),
		},
	}
	endpoint := []KnownEndpoint{{Host: "proxy.example.test", Port: 3128}}
	resolver := &fakeResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}}
	ev := EvidenceWithResolver(context.Background(), nil, snap, endpoint, resolver, 100*time.Millisecond)
	if ev.State != model.Measured {
		t.Fatalf("resolved evidence state = %v reason=%q", ev.State, ev.Reason)
	}
	if len(ev.Observed) != 1 || !ev.Observed[0].Resolved {
		t.Fatalf("resolved observation = %+v", ev.Observed)
	}
	if len(ev.Endpoints) != 1 || !ev.Endpoints[0].Resolved || ev.Endpoints[0].State != model.Measured {
		t.Fatalf("resolved endpoint evidence = %+v", ev.Endpoints)
	}
	if resolver.calls.Load() != 1 {
		t.Fatalf("resolver calls = %d", resolver.calls.Load())
	}
}

func TestEvidenceHostnameResolutionTimeoutAndFailure(t *testing.T) {
	snap := model.SocketSnapshot{State: model.Measured, ObservedAt: time.Now()}
	endpoint := []KnownEndpoint{{Host: "slow.example.test", Port: 3128}}

	slow := &fakeResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	start := time.Now()
	ev := EvidenceWithResolver(context.Background(), nil, snap, endpoint, slow, 40*time.Millisecond)
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("resolution timeout not bounded: %v", time.Since(start))
	}
	if ev.State != model.Incomplete || !strings.Contains(strings.ToLower(ev.Reason), "timed out") {
		t.Fatalf("timeout evidence = state %v reason=%q", ev.State, ev.Reason)
	}

	bad := &fakeResolver{fn: func(ctx context.Context, host string) ([]netip.Addr, error) {
		return nil, errors.New("no such host")
	}}
	ev = EvidenceWithResolver(context.Background(), nil, snap, endpoint, bad, time.Second)
	if ev.State != model.Incomplete || !strings.Contains(strings.ToLower(ev.Reason), "failed") {
		t.Fatalf("failure evidence = state %v reason=%q", ev.State, ev.Reason)
	}
}

func TestEvidencePort443AloneStaysProtocolUnknownAndUnavailableSocketsHonest(t *testing.T) {
	snap := model.SocketSnapshot{
		State:      model.Measured,
		ObservedAt: time.Now(),
		Sockets: []model.Socket{
			testSocket(model.TransportTCP, "127.0.0.1:443", "0.0.0.0:0", model.SocketListen, 1),
		},
	}
	ev := Evidence([]model.ProxySetting{{Key: "HTTPS_PROXY", Display: "https://proxy.local:443", State: model.Measured}}, snap, []KnownEndpoint{{Host: "127.0.0.1", Port: 443}})
	if len(ev.Observed) != 1 || ev.Observed[0].Protocol != "protocol unknown" {
		t.Fatalf("443 protocol inferred: %+v", ev.Observed)
	}
	if len(ev.Endpoints) != 1 || ev.Endpoints[0].Protocol != "protocol unknown" {
		t.Fatalf("endpoint protocol inferred: %+v", ev.Endpoints)
	}

	denied := Evidence(nil, model.SocketSnapshot{State: model.Denied, Reason: "netlink denied"}, []KnownEndpoint{{Host: "127.0.0.1", Port: 8080}})
	if denied.State != model.Denied || !strings.Contains(denied.Reason, "netlink denied") {
		t.Fatalf("denied socket evidence = state %v reason=%q", denied.State, denied.Reason)
	}
	unavail := Evidence(nil, model.SocketSnapshot{State: model.Unavailable, Reason: "no sockets"}, []KnownEndpoint{{Host: "127.0.0.1", Port: 8080}})
	if unavail.State != model.Unavailable || unavail.Reason == "" {
		t.Fatalf("unavailable socket evidence = state %v reason=%q", unavail.State, unavail.Reason)
	}
}

func TestEvidenceExplicitProtocolAllowedAndNoMatchStaysMeasured(t *testing.T) {
	snap := model.SocketSnapshot{State: model.Measured, ObservedAt: time.Now()}
	ev := Evidence(nil, snap, []KnownEndpoint{{Host: "127.0.0.1", Port: 1080, Protocol: "socks5"}})
	if ev.State != model.Measured {
		t.Fatalf("no-match evidence state = %v reason=%q", ev.State, ev.Reason)
	}
	if len(ev.Observed) != 0 {
		t.Fatalf("unexpected observed = %+v", ev.Observed)
	}
	if len(ev.Endpoints) != 1 || ev.Endpoints[0].Protocol != "socks5" || ev.Endpoints[0].State != model.Measured {
		t.Fatalf("no-match endpoint = %+v", ev.Endpoints)
	}
}
