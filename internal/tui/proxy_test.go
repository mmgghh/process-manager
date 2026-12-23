package tui

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/proxy"
)

func goToDetailTab(app *App, tab int) {
	pressKey(app, KeyEnter)
	for i := 0; i < tab; i++ {
		pressKey(app, KeyTab)
	}
}

func TestProxyTabSeparatesLaunchSettingsAndObservedEvidence(t *testing.T) {
	proc := testProc(401, 0, "curl", "www", 2, 8<<20, 0, "curl", "https://secret.example")
	app := newTestApp(160, 50, testSnapshot(proc))
	injectSockets(app, model.SocketSnapshot{
		State: model.Measured, ObservedAt: testTime, NetNSInode: 77,
		Sockets: []model.Socket{
			portSocket(portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:3128", "0.0.0.0:0", 50), model.SocketListen),
			portSocket(portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:50000", "127.0.0.1:3128", 51), model.SocketEstablished),
			portSocket(portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:443", "0.0.0.0:0", 52), model.SocketListen),
		},
	}, model.OwnerMap{
		portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:3128", "0.0.0.0:0", 50): {proc.ID},
	}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	injectProxyEnv(app, proc.ID, model.ProxyEnvReading{
		State: model.Measured, ObservedAt: testTime,
		Settings: []model.ProxySetting{
			{Key: "HTTP_PROXY", Display: "http://user:verysecret@proxy.local:3128", State: model.Measured},
			{Key: "HTTPS_PROXY", Display: "https://proxy.local:443", State: model.Measured},
		},
	})
	app.SetKnownProxyEndpoints([]proxy.KnownEndpoint{
		{Host: "127.0.0.1", Port: 3128},
		{Host: "127.0.0.1", Port: 443},
	})
	goToDetailTab(app, detailTabProxy)
	_, text := renderText(app, 160, 50)
	lower := strings.ToLower(text)
	for _, want := range []string{"launch settings", "observed endpoint evidence", "http_proxy", "http://proxy.local:3128", "127.0.0.1:3128", "protocol unknown", "routing"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("proxy tab missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "verysecret") || strings.Contains(text, "user:") {
		t.Fatalf("credentials rendered:\n%s", text)
	}
	// Port 443 alone must still be protocol unknown.
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "443") && strings.Contains(strings.ToLower(line), "protocol") && !strings.Contains(strings.ToLower(line), "unknown") {
			t.Fatalf("443 protocol claimed: %s", line)
		}
	}
	if len(app.ProxyEvidence().Observed) < 2 {
		t.Fatalf("expected listener and peer evidence: %+v", app.ProxyEvidence())
	}
}

type tuiFakeResolver struct {
	calls int
	addr  netip.Addr
}

func (r *tuiFakeResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	r.calls++
	if r.addr.IsValid() {
		return []netip.Addr{r.addr}, nil
	}
	return nil, context.DeadlineExceeded
}

func TestProxyTabHostnameRequiresExplicitResolutionAndInputEntry(t *testing.T) {
	proc := testProc(402, 0, "web", "www", 1, 2<<20, 0, "web")
	resolver := &tuiFakeResolver{addr: netip.MustParseAddr("127.0.0.1")}
	app := NewApp(AppOptions{Width: 160, Height: 50, Theme: DefaultTheme(), Now: testClock, Hostname: "debian13", InitialSnapshot: ptrSnapshot(testSnapshot(proc)), ProxyResolver: resolver})
	injectSockets(app, model.SocketSnapshot{
		State: model.Measured, ObservedAt: testTime, NetNSInode: 77,
		Sockets: []model.Socket{portSocket(portID(model.TransportTCP, model.AddressFamilyIPv4, "127.0.0.1:3128", "0.0.0.0:0", 60), model.SocketListen)},
	}, model.OwnerMap{}, model.RateSnapshot{State: model.Measured, ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	goToDetailTab(app, detailTabProxy)
	// Enter endpoint through the keyboard input path.
	pressRune(app, 'e')
	if !app.InputActive() {
		t.Fatal("e did not open proxy endpoint input")
	}
	for _, ev := range runeEvents("proxy.example.test:3128") {
		app.Update(ev)
	}
	pressKey(app, KeyEnter)
	if len(app.KnownProxyEndpoints()) != 1 || app.KnownProxyEndpoints()[0].Host != "proxy.example.test" {
		t.Fatalf("known endpoints = %+v", app.KnownProxyEndpoints())
	}
	if resolver.calls != 0 {
		t.Fatalf("hostname resolved without explicit action: %d", resolver.calls)
	}
	_, text := renderText(app, 160, 50)
	if !strings.Contains(text, "hostname") || !strings.Contains(strings.ToLower(text), "incomplete") {
		t.Fatalf("unresolved hostname not labeled:\n%s", text)
	}
	// Explicit resolution action calls the injected resolver and labels evidence.
	ev := app.ResolveProxyEndpoints(context.Background())
	if resolver.calls == 0 || len(ev.Observed) != 1 || !ev.Observed[0].Resolved {
		t.Fatalf("explicit resolution failed calls=%d ev=%+v", resolver.calls, ev)
	}
	_, text = renderText(app, 160, 50)
	if !strings.Contains(strings.ToLower(text), "resolved") || !strings.Contains(text, "127.0.0.1:3128") {
		t.Fatalf("resolved evidence not rendered:\n%s", text)
	}
	// Invalid keyboard input stays in input mode with a visible error.
	pressRune(app, 'e')
	for _, ev := range runeEvents("user:secret@127.0.0.1:9999") {
		app.Update(ev)
	}
	pressKey(app, KeyEnter)
	if !app.InputActive() {
		t.Fatal("invalid proxy endpoint was accepted")
	}
	_, text = renderText(app, 160, 50)
	if strings.Contains(text, "secret@") {
		t.Fatalf("credential-like invalid input echoed:\n%s", text)
	}
	pressKey(app, KeyEsc)
}

func TestProxyTabDeniedAndUnavailableStatesRemainUsable(t *testing.T) {
	proc := testProc(403, 0, "app", "www", 1, 2<<20, 0, "app")
	app := newTestApp(120, 40, testSnapshot(proc))
	injectProxyEnv(app, proc.ID, model.ProxyEnvReading{State: model.Denied, Reason: "permission denied", ObservedAt: testTime})
	injectSockets(app, model.SocketSnapshot{State: model.Denied, Reason: "netlink denied", ObservedAt: testTime}, nil, model.RateSnapshot{State: model.Denied, Reason: "netlink denied", ObservedAt: testTime, Rates: map[model.SocketID]model.SocketRate{}})
	app.SetKnownProxyEndpoints([]proxy.KnownEndpoint{{Host: "127.0.0.1", Port: 8080}})
	goToDetailTab(app, detailTabProxy)
	_, text := renderText(app, 120, 40)
	lower := strings.ToLower(text)
	for _, want := range []string{"restricted", "permission denied", "netlink denied"} {
		if !strings.Contains(lower, want) {
			t.Fatalf("denied proxy evidence missing %q:\n%s", want, text)
		}
	}
	// Processes list/search remain usable after visiting the denied tab.
	pressKey(app, KeyEsc) // leave detail?
	pressKey(app, KeyEsc)
	_, text = renderText(app, 120, 40)
	if !strings.Contains(text, "app") {
		t.Fatalf("process list unusable after degraded proxy tab:\n%s", text)
	}
}
