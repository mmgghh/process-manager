package sockets

import (
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func TestPortRatesAllTCPStatesAndUDPExcluded(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	prev := model.SocketSnapshot{State: model.Measured, ObservedAt: t0, Sockets: []model.Socket{
		{ID: model.SocketID{Transport: model.TransportTCP, Inode: 1}, BytesAcked: model.Reading[uint64]{Value: 1000, State: model.Measured}, BytesReceived: model.Reading[uint64]{Value: 2000, State: model.Measured}},
		{ID: model.SocketID{Transport: model.TransportTCP, Inode: 2}, BytesAcked: model.Reading[uint64]{Value: 100, State: model.Measured}, BytesReceived: model.Reading[uint64]{Value: 100, State: model.Measured}},
		{ID: model.SocketID{Transport: model.TransportUDP, Inode: 3}, BytesAcked: model.Reading[uint64]{State: model.Unavailable}, BytesReceived: model.Reading[uint64]{State: model.Unavailable}},
	}}
	cur := model.SocketSnapshot{State: model.Measured, ObservedAt: t0.Add(2 * time.Second), Sockets: []model.Socket{
		{ID: model.SocketID{Transport: model.TransportTCP, Inode: 1}, BytesAcked: model.Reading[uint64]{Value: 3000, State: model.Measured}, BytesReceived: model.Reading[uint64]{Value: 2400, State: model.Measured}},
		{ID: model.SocketID{Transport: model.TransportTCP, Inode: 2}, BytesAcked: model.Reading[uint64]{Value: 50, State: model.Measured}, BytesReceived: model.Reading[uint64]{Value: 150, State: model.Measured}},
		{ID: model.SocketID{Transport: model.TransportUDP, Inode: 3}},
	}}
	owners := model.OwnerMap{}
	id1 := cur.Sockets[0].ID
	id2 := cur.Sockets[1].ID
	owners[id1] = []model.ProcessID{{BootID: "b", PID: 10, StartTicks: 1}, {BootID: "b", PID: 11, StartTicks: 2}}
	rates := SocketRates(prev, cur, owners)
	if rates.State != model.Incomplete {
		t.Fatalf("aggregate state = %v reason=%q", rates.State, rates.Reason)
	}
	r1 := rates.Rates[id1]
	if r1.Sent.Value != 1000 || r1.Received.Value != 200 || !r1.Shared || r1.State != model.Incomplete {
		t.Fatalf("shared rate = %+v", r1)
	}
	r2 := rates.Rates[id2]
	if r2.State != model.Waiting || r2.Reason == "" {
		t.Fatalf("counter reset rate = %+v", r2)
	}
	if _, ok := rates.Rates[cur.Sockets[2].ID]; ok {
		t.Fatalf("UDP socket assigned TCP rate: %+v", rates.Rates)
	}

	first := SocketRates(model.SocketSnapshot{}, cur, owners)
	fr := first.Rates[id1]
	if fr.Sent.State != model.Waiting || !fr.Shared || fr.State == model.Measured {
		t.Fatalf("first sample shared rate = %+v", fr)
	}
	unownedFirst := SocketRates(model.SocketSnapshot{}, cur, model.OwnerMap{})
	if ur := unownedFirst.Rates[id1]; ur.State != model.Waiting || ur.Sent.State != model.Waiting {
		t.Fatalf("first sample rate = %+v", ur)
	}
	none := SocketRates(model.SocketSnapshot{}, model.SocketSnapshot{State: model.Unavailable, Reason: "denied"}, nil)
	if none.State != model.Unavailable || none.Reason != "denied" {
		t.Fatalf("unavailable rates = %+v", none)
	}
}
