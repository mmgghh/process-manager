package sockets

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
)

func readSocketFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestNetlinkDumpParsesFamiliesAndTransports(t *testing.T) {
	tcp, err := parseNetlinkDump(readSocketFixture(t, "tcp_dump.bin"), 42, model.TransportTCP)
	if err != nil {
		t.Fatalf("parse TCP fixture: %v", err)
	}
	if len(tcp) != 4 {
		t.Fatalf("TCP socket count = %d, want 4", len(tcp))
	}

	listen := tcp[0]
	if listen.ID.Family != model.AddressFamilyIPv4 || listen.ID.Transport != model.TransportTCP {
		t.Errorf("listen family/transport = %v/%v", listen.ID.Family, listen.ID.Transport)
	}
	if listen.State != model.SocketListen {
		t.Errorf("listen state = %v, want LISTEN", listen.State)
	}
	if listen.ID.Local != netip.MustParseAddrPort("127.0.0.1:8080") {
		t.Errorf("listen local = %v, want 127.0.0.1:8080", listen.ID.Local)
	}
	if listen.ID.Remote != netip.MustParseAddrPort("0.0.0.0:0") {
		t.Errorf("listen remote = %v, want 0.0.0.0:0", listen.ID.Remote)
	}
	if listen.ID.Inode != 11111 || listen.UID != 1000 {
		t.Errorf("listen inode/uid = %d/%d", listen.ID.Inode, listen.UID)
	}
	if listen.ID.Cookie != 0x1122334455667788 {
		t.Errorf("listen cookie = %#x, want 0x1122334455667788", listen.ID.Cookie)
	}
	if listen.BytesAcked.State != model.Measured || listen.BytesAcked.Value != 0 ||
		listen.BytesReceived.State != model.Measured || listen.BytesReceived.Value != 0 {
		t.Errorf("listen measured zero counters = %+v / %+v", listen.BytesAcked, listen.BytesReceived)
	}

	est := tcp[1]
	if est.State != model.SocketEstablished {
		t.Errorf("established state = %v", est.State)
	}
	if est.ID.Local != netip.MustParseAddrPort("127.0.0.1:8080") ||
		est.ID.Remote != netip.MustParseAddrPort("10.0.0.5:54321") {
		t.Errorf("established endpoints = %v -> %v", est.ID.Local, est.ID.Remote)
	}
	if est.BytesAcked.State != model.Measured || est.BytesAcked.Value != 1000 {
		t.Errorf("established bytes_acked = %+v, want Measured 1000", est.BytesAcked)
	}
	if est.BytesReceived.State != model.Measured || est.BytesReceived.Value != 2000 {
		t.Errorf("established bytes_received = %+v, want Measured 2000", est.BytesReceived)
	}
	if est.ID.Cookie != 0x0102030405060708 {
		t.Errorf("established cookie = %#x", est.ID.Cookie)
	}

	v6listen := tcp[2]
	if v6listen.ID.Family != model.AddressFamilyIPv6 || v6listen.State != model.SocketListen {
		t.Errorf("IPv6 listener family/state = %v/%v", v6listen.ID.Family, v6listen.State)
	}
	if v6listen.ID.Local != netip.MustParseAddrPort("[::]:9090") {
		t.Errorf("IPv6 listener local = %v", v6listen.ID.Local)
	}
	if v6listen.BytesAcked.State != model.Unavailable || v6listen.BytesAcked.Reason == "" || v6listen.BytesAcked.Value != 0 {
		t.Errorf("short tcp_info bytes_acked = %+v, want typed Unavailable", v6listen.BytesAcked)
	}
	if v6listen.BytesReceived.State != model.Unavailable || v6listen.BytesReceived.Reason == "" {
		t.Errorf("short tcp_info bytes_received = %+v, want typed Unavailable", v6listen.BytesReceived)
	}

	v6est := tcp[3]
	if v6est.ID.Family != model.AddressFamilyIPv6 || v6est.State != model.SocketEstablished {
		t.Errorf("IPv6 established family/state = %v/%v", v6est.ID.Family, v6est.State)
	}
	if v6est.ID.Local != netip.MustParseAddrPort("[::1]:9090") ||
		v6est.ID.Remote != netip.MustParseAddrPort("[2001:db8::1]:44444") {
		t.Errorf("IPv6 established endpoints = %v -> %v", v6est.ID.Local, v6est.ID.Remote)
	}
	if v6est.ID.Cookie != 0 {
		t.Errorf("NOCOOKIE parsed as %#x, want 0", v6est.ID.Cookie)
	}
	if v6est.BytesAcked.Value != 5000 || v6est.BytesReceived.Value != 6000 {
		t.Errorf("IPv6 counters = %d/%d, want 5000/6000", v6est.BytesAcked.Value, v6est.BytesReceived.Value)
	}

	udp, err := parseNetlinkDump(readSocketFixture(t, "udp_dump.bin"), 43, model.TransportUDP)
	if err != nil {
		t.Fatalf("parse UDP fixture: %v", err)
	}
	if len(udp) != 3 {
		t.Fatalf("UDP socket count = %d, want 3", len(udp))
	}
	if udp[0].ID.Family != model.AddressFamilyIPv4 || udp[0].ID.Transport != model.TransportUDP {
		t.Errorf("UDP IPv4 family/transport = %v/%v", udp[0].ID.Family, udp[0].ID.Transport)
	}
	if udp[0].State != model.SocketUnconnected {
		t.Errorf("unconnected UDP state = %v, want UNCONNECTED", udp[0].State)
	}
	if udp[0].ID.Local != netip.MustParseAddrPort("0.0.0.0:5353") {
		t.Errorf("UDP local = %v, want 0.0.0.0:5353", udp[0].ID.Local)
	}
	if udp[0].BytesAcked.State != model.Unavailable || udp[0].BytesAcked.Reason == "" {
		t.Errorf("UDP counter = %+v, want Unavailable (no UDP rate)", udp[0].BytesAcked)
	}
	if udp[1].ID.Family != model.AddressFamilyIPv6 || udp[1].State != model.SocketEstablished {
		t.Errorf("connected IPv6 UDP = %+v", udp[1])
	}
	if udp[1].ID.Local != netip.MustParseAddrPort("[::1]:5353") ||
		udp[1].ID.Remote != netip.MustParseAddrPort("[::1]:60000") {
		t.Errorf("connected UDP endpoints = %v -> %v", udp[1].ID.Local, udp[1].ID.Remote)
	}

	// Same local port, different transport, must not collide.
	if udp[2].State != model.SocketUnconnected || udp[2].ID.Local.Port() != 8080 {
		t.Errorf("UDP same-port row = %+v", udp[2])
	}
	if listen.ID == udp[2].ID {
		t.Error("TCP and UDP socket IDs collided for same local port")
	}
}

func TestListenerAndUnconnectedUDPSortFirst(t *testing.T) {
	tcp, err := parseNetlinkDump(readSocketFixture(t, "tcp_dump.bin"), 42, model.TransportTCP)
	if err != nil {
		t.Fatal(err)
	}
	udp, err := parseNetlinkDump(readSocketFixture(t, "udp_dump.bin"), 43, model.TransportUDP)
	if err != nil {
		t.Fatal(err)
	}
	all := append(append([]model.Socket{}, tcp...), udp...)
	sortSockets(all)
	if len(all) != 7 {
		t.Fatalf("socket count = %d, want 7", len(all))
	}
	seenEstablished := false
	for i, s := range all {
		first := s.State == model.SocketListen || s.State == model.SocketUnconnected
		if !first {
			seenEstablished = true
		} else if seenEstablished {
			t.Fatalf("socket %d (%v %v) sorted after established rows", i, s.State, s.ID.Local)
		}
	}
	var listenerIdx, establishedIdx, udpIdx = -1, -1, -1
	for i, s := range all {
		if s.ID.Local == netip.MustParseAddrPort("127.0.0.1:8080") {
			switch {
			case s.ID.Transport == model.TransportTCP && s.State == model.SocketListen:
				listenerIdx = i
			case s.ID.Transport == model.TransportTCP && s.State == model.SocketEstablished:
				establishedIdx = i
			case s.ID.Transport == model.TransportUDP && s.State == model.SocketUnconnected:
				udpIdx = i
			}
		}
	}
	if listenerIdx < 0 || establishedIdx < 0 || udpIdx < 0 {
		t.Fatalf("same-port rows missing: listener=%d established=%d udp=%d", listenerIdx, establishedIdx, udpIdx)
	}
	if listenerIdx > establishedIdx {
		t.Errorf("TCP listener index %d after established index %d", listenerIdx, establishedIdx)
	}
	if udpIdx > establishedIdx {
		t.Errorf("unconnected UDP index %d after established index %d", udpIdx, establishedIdx)
	}
}

func TestNetlinkParseRejectsMalformedDumpsWithTypedErrors(t *testing.T) {
	_, err := parseNetlinkDump(readSocketFixture(t, "truncated_attr.bin"), 44, model.TransportTCP)
	if !errors.Is(err, ErrTruncated) {
		t.Errorf("truncated attr error = %v, want ErrTruncated", err)
	}
	_, err = parseNetlinkDump(readSocketFixture(t, "missing_done.bin"), 45, model.TransportTCP)
	if !errors.Is(err, ErrTruncated) && !errors.Is(err, ErrProtocol) {
		t.Errorf("missing terminator error = %v, want truncated/protocol error", err)
	}
	_, err = parseNetlinkDump(readSocketFixture(t, "error_eperm.bin"), 46, model.TransportTCP)
	if !errors.Is(err, ErrPermission) {
		t.Errorf("EPERM message error = %v, want ErrPermission", err)
	}
	_, err = parseNetlinkDump(readSocketFixture(t, "bad_seq.bin"), 47, model.TransportTCP)
	if !errors.Is(err, ErrProtocol) {
		t.Errorf("bad sequence error = %v, want ErrProtocol", err)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"short header", []byte{1, 2, 3}},
		{"zero length header", make([]byte, 16)},
		{"huge length", func() []byte {
			b := make([]byte, 16)
			b[0] = 0xff
			b[1] = 0xff
			b[2] = 0xff
			b[3] = 0x7f
			return b
		}()},
	} {
		if _, err := parseNetlinkDump(tc.data, 1, model.TransportTCP); err == nil {
			t.Errorf("%s accepted", tc.name)
		}
	}
}

func TestBuildDiagRequestUsesVerifiedLayout(t *testing.T) {
	req := buildDiagRequest(0x1234, model.AddressFamilyIPv4, model.TransportTCP)
	if len(req) != 72 {
		t.Fatalf("request length = %d, want 72 (16 header + 56 req_v2)", len(req))
	}
	if typ := uint16(req[4]) | uint16(req[5])<<8; typ != 0x14 {
		t.Errorf("request type = %#x, want SOCK_DIAG_BY_FAMILY", typ)
	}
	if flags := uint16(req[6]) | uint16(req[7])<<8; flags != 0x301 {
		t.Errorf("request flags = %#x, want REQUEST|DUMP", flags)
	}
	if req[16] != 2 || req[17] != 6 {
		t.Errorf("family/protocol = %d/%d, want AF_INET/TCP", req[16], req[17])
	}
	if req[18]&(1<<(2-1)) == 0 {
		t.Errorf("INET_DIAG_INFO bit not set in ext mask %#x", req[18])
	}
	udp6 := buildDiagRequest(0x5678, model.AddressFamilyIPv6, model.TransportUDP)
	if udp6[16] != 10 || udp6[17] != 17 {
		t.Errorf("IPv6 UDP family/protocol = %d/%d", udp6[16], udp6[17])
	}
}

func FuzzNetlinkParse(f *testing.F) {
	for _, name := range []string{
		"tcp_dump.bin", "udp_dump.bin", "truncated_attr.bin",
		"missing_done.bin", "error_eperm.bin", "bad_seq.bin",
	} {
		if data, err := os.ReadFile("testdata/" + name); err == nil {
			f.Add(data)
		}
	}
	f.Add([]byte{})
	f.Add([]byte{0x10, 0, 0, 0, 0x14, 0, 0x02, 0, 1, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0x14, 0, 0x02, 0, 1, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0x14, 0, 0, 0, 0x10, 0, 0x02, 0, 42, 0, 0, 0, 0, 0, 0, 0})
	f.Add(append([]byte{0x1c, 0, 0, 0, 0x14, 0, 0x02, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0}, bytes.Repeat([]byte{0xff}, 16)...))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = parseNetlinkDump(data, 42, model.TransportTCP)
		_, _ = parseNetlinkDump(data, 43, model.TransportUDP)
	})
}
