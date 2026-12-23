package collector

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
	"github.com/mmgghh/process-manager/internal/sockets"
)

var ownerID = model.ProcessID{BootID: "b", PID: 10, StartTicks: 1}

func TestNetworkCollectorSocketsRatesAndErrors(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	var calls int
	var mu sync.Mutex
	now := t0
	dump := func(ctx context.Context) (model.SocketSnapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 3 {
			return model.SocketSnapshot{State: model.Denied, Reason: "netlink denied", ObservedAt: now}, errors.New("denied")
		}
		base := uint64(1000 * (calls - 1))
		sock := model.Socket{
			ID:            model.SocketID{NetNSInode: 7, Transport: model.TransportTCP, Local: mustAddrPort("127.0.0.1:8080"), Inode: 42},
			State:         model.SocketListen,
			BytesAcked:    model.Reading[uint64]{Value: base + 1000, State: model.Measured, ObservedAt: now},
			BytesReceived: model.Reading[uint64]{Value: base + 500, State: model.Measured, ObservedAt: now},
		}
		udp := model.Socket{ID: model.SocketID{NetNSInode: 7, Transport: model.TransportUDP, Local: mustAddrPort("127.0.0.1:8080"), Inode: 43}, State: model.SocketUnconnected}
		return model.SocketSnapshot{State: model.Measured, ObservedAt: now, NetNSInode: 7, Sockets: []model.Socket{sock, udp}}, nil
	}
	owners := func(root procfs.Root, snap model.SocketSnapshot, filter sockets.OwnerFilter) model.OwnerMap {
		out := model.OwnerMap{}
		for _, s := range snap.Sockets {
			if s.ID.Transport == model.TransportTCP {
				out[s.ID] = []model.ProcessID{ownerID}
			}
		}
		return out
	}
	netc := NewNetworkCollector(NetworkOptions{Dump: dump, Owners: owners, Now: func() time.Time { return now }})

	snap1, owner1, rate1 := netc.Sockets(context.Background())
	if snap1.State != model.Measured || len(owner1) != 1 {
		t.Fatalf("first sockets = %+v owners=%+v", snap1, owner1)
	}
	if rate1.Rates[snap1.Sockets[0].ID].State != model.Waiting {
		t.Fatalf("first rate = %+v", rate1)
	}
	if _, ok := rate1.Rates[snap1.Sockets[1].ID]; ok {
		t.Fatalf("UDP received rate entry: %+v", rate1.Rates)
	}

	now = t0.Add(2 * time.Second)
	snap2, _, rate2 := netc.Sockets(context.Background())
	if rate2.Rates[snap2.Sockets[0].ID].Sent.Value != 500 {
		t.Fatalf("second rate = %+v", rate2.Rates[snap2.Sockets[0].ID])
	}

	now = t0.Add(4 * time.Second)
	snap3, _, rate3 := netc.Sockets(context.Background())
	if snap3.State != model.Denied || rate3.State != model.Denied || rate3.Reason == "" {
		t.Fatalf("error states snap=%+v rate=%+v", snap3, rate3)
	}
}

func mustAddrPort(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }

type fakeNetworkSource struct {
	sockets    model.SocketSnapshot
	owners     model.OwnerMap
	rates      model.RateSnapshot
	containers model.ContainerSnapshot
	statuses   []model.DockerEngineStatus
}

func (f *fakeNetworkSource) Sockets(ctx context.Context) (model.SocketSnapshot, model.OwnerMap, model.RateSnapshot) {
	return f.sockets, f.owners, f.rates
}

func (f *fakeNetworkSource) Containers(ctx context.Context) (model.ContainerSnapshot, []model.DockerEngineStatus) {
	return f.containers, f.statuses
}

func TestNetworkCollectorContainersAndCoordinatorIntegration(t *testing.T) {
	clk := newFakeClock()
	src := &controlledSource{}
	netSrc := &fakeNetworkSource{}
	netSrc.sockets = model.SocketSnapshot{State: model.Measured, ObservedAt: clk.Now(), Sockets: []model.Socket{{ID: model.SocketID{Transport: model.TransportTCP, Local: mustAddrPort("127.0.0.1:80"), Inode: 1}, State: model.SocketListen}}}
	netSrc.owners = model.OwnerMap{netSrc.sockets.Sockets[0].ID: []model.ProcessID{ownerID}}
	netSrc.rates = model.RateSnapshot{State: model.Measured, ObservedAt: clk.Now(), Rates: map[model.SocketID]model.SocketRate{}}
	netSrc.containers = model.ContainerSnapshot{State: model.Measured, ObservedAt: clk.Now(), Engine: model.DockerEngine{SocketPath: "/run/user/1000/docker.sock", Mode: model.DockerModeRootless}, Containers: []model.Container{{ID: "c", Name: "web", DataState: model.Measured}}}
	netSrc.statuses = []model.DockerEngineStatus{{Engine: netSrc.containers.Engine, State: model.Measured, Version: "29.10.1", APIVersion: "1.47"}}
	c := NewCoordinator(Options{Source: src, Network: netSrc, Clock: clk, Interval: time.Hour})
	defer c.Close()

	seenSockets, seenContainers := false, false
	deadline := time.After(2 * time.Second)
	for !(seenSockets && seenContainers) {
		select {
		case upd := <-c.Updates():
			if upd.Scope == ScopeSockets && upd.Sockets != nil {
				seenSockets = true
				if len(upd.Owners) != 1 || upd.Rates == nil {
					t.Fatalf("socket update = %+v", upd)
				}
			}
			if upd.Scope == ScopeContainer && upd.Containers != nil {
				seenContainers = true
				if len(upd.DockerStatuses) != 1 {
					t.Fatalf("container update statuses = %+v", upd.DockerStatuses)
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for network updates sockets=%v containers=%v", seenSockets, seenContainers)
		}
	}
	c.SetView(ViewPorts)
	deadline = time.After(2 * time.Second)
	for {
		select {
		case upd := <-c.Updates():
			if upd.Scope == ScopeSockets {
				return
			}
		case <-deadline:
			t.Fatal("Ports view did not refresh sockets")
		}
	}
}
