package sockets

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func measuredBytes(v uint64) model.Reading[uint64] {
	return model.Reading[uint64]{Value: v, State: model.Measured}
}

func socketID(transport model.Transport, port uint16, inode uint64) model.SocketID {
	local := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)
	remote := netip.AddrPortFrom(netip.MustParseAddr("10.0.0.5"), 40000)
	if transport == model.TransportUDP {
		remote = netip.AddrPort{}
	}
	return model.SocketID{
		NetNSInode: 1,
		Family:     model.AddressFamilyIPv4,
		Transport:  transport,
		Local:      local,
		Remote:     remote,
		Inode:      inode,
		Cookie:     inode,
	}
}

func socketWithCounters(id model.SocketID, state model.SocketState, acked, received model.Reading[uint64]) model.Socket {
	return model.Socket{ID: id, State: state, BytesAcked: acked, BytesReceived: received}
}

func rateSnapshot(t time.Time, sockets ...model.Socket) model.SocketSnapshot {
	return model.SocketSnapshot{State: model.Measured, ObservedAt: t, NetNSInode: 1, Sockets: sockets}
}

func TestTCPRateDelta(t *testing.T) {
	target := model.ProcessID{BootID: "boot", PID: 100, StartTicks: 10}
	other := model.ProcessID{BootID: "boot", PID: 200, StartTicks: 20}
	id := socketID(model.TransportTCP, 40000, 10)
	base := time.Unix(1700000000, 0)
	prev := rateSnapshot(base, socketWithCounters(id, model.SocketEstablished, measuredBytes(1000), measuredBytes(2000)))
	cur := rateSnapshot(base.Add(2*time.Second), socketWithCounters(id, model.SocketEstablished, measuredBytes(3000), measuredBytes(6000)))
	owners := model.OwnerMap{id: {target}}

	rates := Rates(prev, cur, owners, target)
	if rates.Window != 2*time.Second {
		t.Errorf("window = %v, want 2s", rates.Window)
	}
	if rates.State != model.Measured {
		t.Fatalf("rate snapshot state = %v (%s), want Measured", rates.State, rates.Reason)
	}
	rate, ok := rates.Rates[id]
	if !ok {
		t.Fatal("TCP rate missing")
	}
	if rate.Sent.State != model.Measured || rate.Sent.Value != 1000 {
		t.Errorf("sent rate = %+v, want Measured 1000 B/s", rate.Sent)
	}
	if rate.Received.State != model.Measured || rate.Received.Value != 2000 {
		t.Errorf("received rate = %+v, want Measured 2000 B/s", rate.Received)
	}
	if rate.Sent.Window != 2*time.Second || rate.Received.Window != 2*time.Second {
		t.Errorf("reading windows = %v/%v, want 2s", rate.Sent.Window, rate.Received.Window)
	}
	if rate.Shared || rate.State != model.Measured {
		t.Errorf("rate sharing/state = shared %v state %v", rate.Shared, rate.State)
	}
	if len(rate.Owners) != 1 || rate.Owners[0] != target {
		t.Errorf("rate owners = %+v, want target only", rate.Owners)
	}

	sharedOwners := model.OwnerMap{id: {target, other}}
	shared := Rates(prev, cur, sharedOwners, target)
	sharedRate, ok := shared.Rates[id]
	if !ok || len(shared.Rates) != 1 {
		t.Fatalf("shared socket rate count = %d, want counted once", len(shared.Rates))
	}
	if !sharedRate.Shared {
		t.Error("shared socket not labelled Shared")
	}
	if sharedRate.State != model.Incomplete || sharedRate.Reason == "" {
		t.Errorf("shared rate state/reason = %v/%q, want Incomplete with label", sharedRate.State, sharedRate.Reason)
	}
	if shared.State != model.Incomplete {
		t.Errorf("shared rate snapshot state = %v, want Incomplete", shared.State)
	}
	if len(sharedRate.Owners) != 2 {
		t.Errorf("shared rate owners = %+v, want both", sharedRate.Owners)
	}
}

func TestFirstSampleAndResetAreWaiting(t *testing.T) {
	target := model.ProcessID{BootID: "boot", PID: 100, StartTicks: 10}
	id := socketID(model.TransportTCP, 40000, 10)
	base := time.Unix(1700000000, 0)
	cur := rateSnapshot(base, socketWithCounters(id, model.SocketEstablished, measuredBytes(1000), measuredBytes(2000)))
	owners := model.OwnerMap{id: {target}}

	first := Rates(model.SocketSnapshot{}, cur, owners, target)
	if first.State != model.Waiting {
		t.Errorf("first sample snapshot state = %v (%s), want Waiting", first.State, first.Reason)
	}
	firstRate, ok := first.Rates[id]
	if !ok {
		t.Fatal("first sample socket rate missing (waiting must be explicit)")
	}
	if firstRate.Sent.State != model.Waiting || firstRate.Sent.Value != 0 || firstRate.Sent.Reason == "" {
		t.Errorf("first sample sent = %+v, want Waiting zero with reason", firstRate.Sent)
	}
	if firstRate.Received.State != model.Waiting || firstRate.Received.Value != 0 {
		t.Errorf("first sample received = %+v, want Waiting", firstRate.Received)
	}
	if firstRate.State != model.Waiting {
		t.Errorf("first sample per-socket state = %v, want Waiting", firstRate.State)
	}

	prev := rateSnapshot(base, socketWithCounters(id, model.SocketEstablished, measuredBytes(5000), measuredBytes(6000)))
	resetCur := rateSnapshot(base.Add(time.Second), socketWithCounters(id, model.SocketEstablished, measuredBytes(100), measuredBytes(200)))
	reset := Rates(prev, resetCur, owners, target)
	if reset.State != model.Waiting {
		t.Errorf("reset snapshot state = %v (%s), want Waiting", reset.State, reset.Reason)
	}
	resetRate := reset.Rates[id]
	if resetRate.Sent.State != model.Waiting || resetRate.Sent.Value != 0 ||
		!strings.Contains(strings.ToLower(resetRate.Sent.Reason), "reset") {
		t.Errorf("reset sent = %+v, want Waiting reset label", resetRate.Sent)
	}
	if resetRate.Received.State != model.Waiting || resetRate.Received.Value != 0 ||
		!strings.Contains(strings.ToLower(resetRate.Received.Reason), "reset") {
		t.Errorf("reset received = %+v, want Waiting reset label", resetRate.Received)
	}
	if resetRate.State != model.Waiting {
		t.Errorf("reset per-socket state = %v, want Waiting", resetRate.State)
	}
}

func TestCounterUnavailableIsNotZero(t *testing.T) {
	target := model.ProcessID{BootID: "boot", PID: 100, StartTicks: 10}
	id := socketID(model.TransportTCP, 40000, 10)
	base := time.Unix(1700000000, 0)
	prev := rateSnapshot(base, socketWithCounters(id, model.SocketEstablished, measuredBytes(1000), measuredBytes(2000)))
	cur := rateSnapshot(base.Add(time.Second), socketWithCounters(id, model.SocketEstablished,
		model.Reading[uint64]{State: model.Unavailable, Reason: "inet_diag_info unavailable"},
		measuredBytes(3000)))
	owners := model.OwnerMap{id: {target}}

	rates := Rates(prev, cur, owners, target)
	if rates.State != model.Incomplete {
		t.Errorf("snapshot state = %v (%s), want Incomplete", rates.State, rates.Reason)
	}
	rate := rates.Rates[id]
	if rate.Sent.State != model.Unavailable || rate.Sent.Value != 0 || rate.Sent.Reason == "" {
		t.Errorf("unavailable sent = %+v, want Unavailable zero with reason", rate.Sent)
	}
	if rate.Received.State != model.Measured || rate.Received.Value != 1000 {
		t.Errorf("available received = %+v, want Measured 1000", rate.Received)
	}
	if rate.State != model.Unavailable || rate.Reason == "" {
		t.Errorf("per-socket state = %v (%q), want Unavailable label", rate.State, rate.Reason)
	}
}

func TestNoUDPRate(t *testing.T) {
	target := model.ProcessID{BootID: "boot", PID: 100, StartTicks: 10}
	tcpID := socketID(model.TransportTCP, 40000, 10)
	udpID := socketID(model.TransportUDP, 5353, 20)
	base := time.Unix(1700000000, 0)
	prev := rateSnapshot(base,
		socketWithCounters(tcpID, model.SocketEstablished, measuredBytes(100), measuredBytes(100)),
		socketWithCounters(udpID, model.SocketEstablished, measuredBytes(100), measuredBytes(100)),
	)
	cur := rateSnapshot(base.Add(time.Second),
		socketWithCounters(tcpID, model.SocketEstablished, measuredBytes(1100), measuredBytes(2100)),
		socketWithCounters(udpID, model.SocketEstablished, measuredBytes(1000), measuredBytes(2000)),
	)
	owners := model.OwnerMap{tcpID: {target}, udpID: {target}}
	rates := Rates(prev, cur, owners, target)
	if _, ok := rates.Rates[udpID]; ok {
		t.Error("UDP socket got a rate entry; missing UDP rate must not appear as zero")
	}
	if _, ok := rates.Rates[tcpID]; !ok {
		t.Error("TCP socket rate missing")
	}
	if len(rates.Rates) != 1 {
		t.Errorf("rate map size = %d, want only TCP socket", len(rates.Rates))
	}
}

func TestRatesRequirePinnedOwnerIdentity(t *testing.T) {
	oldTarget := model.ProcessID{BootID: "boot", PID: 100, StartTicks: 10}
	newTarget := model.ProcessID{BootID: "boot", PID: 100, StartTicks: 99}
	id := socketID(model.TransportTCP, 40000, 10)
	base := time.Unix(1700000000, 0)
	prev := rateSnapshot(base, socketWithCounters(id, model.SocketEstablished, measuredBytes(100), measuredBytes(100)))
	cur := rateSnapshot(base.Add(time.Second), socketWithCounters(id, model.SocketEstablished, measuredBytes(200), measuredBytes(300)))
	owners := model.OwnerMap{id: {oldTarget}}

	if stale := Rates(prev, cur, owners, newTarget); len(stale.Rates) != 0 {
		t.Errorf("rates attached to reused-PID target: %+v", stale.Rates)
	}
}
