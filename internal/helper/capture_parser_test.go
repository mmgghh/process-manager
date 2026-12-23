package helper

import (
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

func TestParserRejectsMalformedOversizedAndOutOfOrderRecords(t *testing.T) {
	fixed := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	p := newCaptureParser(func() time.Time { return fixed })
	if rec, err := p.parse("PM_READY|v1"); err != nil || rec.Kind != recordReady {
		t.Fatalf("ready = %+v, %v", rec, err)
	}
	ipv6 := "00000000000000000000000000000001"
	valid := "PM_EVT|v1|1000|1234|tcp|sent|6|" + ipv6 + "|8080|" + ipv6 + "|40000|100|77|99"
	rec, err := p.parse(valid)
	if err != nil || rec.Kind != recordEvent || rec.Local.Addr() != netip.MustParseAddr("::1") || rec.Remote.Port() != 40000 {
		t.Fatalf("valid event = %+v, %v", rec, err)
	}
	if rec.At != fixed {
		t.Fatalf("first event At = %v, want %v", rec.At, fixed)
	}
	if _, err := p.parse("Lost 17 events"); err != nil {
		t.Fatalf("lost: %v", err)
	}
	if _, err := p.parse("PM_UNSUP|v1|2000|1234|tcp|recv|50|77|99|7"); err != nil {
		t.Fatalf("unsup: %v", err)
	}

	malformed := []string{
		"PM_READY|v2",
		"PM_READY|v1|extra",
		"PM_EVT|v1|100|1234|tcp|sent|4|127.0.0.1|8080|127.0.0.1|40000|1|77|99|extra",
		"PM_EVT|v1|abc|1234|tcp|sent|4|127.0.0.1|8080|127.0.0.1|40000|1|77|99",
		"PM_EVT|v1|100|-1|tcp|sent|4|127.0.0.1|8080|127.0.0.1|40000|1|77|99",
		"PM_EVT|v1|100|1234|sctp|sent|4|127.0.0.1|8080|127.0.0.1|40000|1|77|99",
		"PM_EVT|v1|100|1234|tcp|other|4|127.0.0.1|8080|127.0.0.1|40000|1|77|99",
		"PM_EVT|v1|100|1234|tcp|sent|9|127.0.0.1|8080|127.0.0.1|40000|1|77|99",
		"PM_EVT|v1|100|1234|tcp|sent|4|999.1.1.1|8080|127.0.0.1|40000|1|77|99",
		"PM_EVT|v1|100|1234|tcp|sent|4|127.0.0.1|70000|127.0.0.1|40000|1|77|99",
		"PM_EVT|v1|100|1234|tcp|sent|4|127.0.0.1|8080|127.0.0.1|40000|0|77|99",
		"PM_EVT|v1|100|1234|tcp|sent|6|zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz|8080|" + ipv6 + "|40000|1|77|99",
		"PM_EVT|v1|100|1234|tcp|sent|6|" + ipv6 + "|8080|" + ipv6 + "|40000|1|77|99|",
		"PM_UNSUP|v1|100|1234|tcp|recv|50|77|99",
		"PM_UNSUP|v1|100|1234|tcp|recv|0|77|99|7",
		"Lost events",
		"Lost x events",
		"Lost 12 dropped",
		strings.Repeat("x", 9000),
		"arbitrary user output",
	}
	for _, line := range malformed {
		if _, err := p.parse(line); err == nil {
			t.Errorf("malformed line accepted: %q", line)
		}
	}

	// Out-of-order timestamps are rejected; equal timestamps from one syscall
	// burst remain ordered and accepted.
	p2 := newCaptureParser(func() time.Time { return fixed })
	if _, err := p2.parse("PM_READY|v1"); err != nil {
		t.Fatal(err)
	}
	first := evRecord(5000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 10, 77, 99)
	second := evRecord(5000, 1234, "tcp", "recv", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 20, 77, 99)
	if _, err := p2.parse(first); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := p2.parse(second); err != nil {
		t.Fatalf("equal timestamp: %v", err)
	}
	older := evRecord(4999, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 10, 77, 99)
	if _, err := p2.parse(older); err != errCaptureOutOfOrder {
		t.Fatalf("older error = %v, want out-of-order", err)
	}

	// Records before ready and duplicate/late ready records are rejected.
	early := newCaptureParser(func() time.Time { return fixed })
	if _, err := early.parse(first); err != errCaptureBeforeReady {
		t.Fatalf("pre-ready error = %v", err)
	}
	if _, err := p.parse("PM_READY|v1"); err == nil {
		t.Fatal("duplicate ready accepted")
	}
}

func TestParserOversizedLineRejectedByBoundedReader(t *testing.T) {
	// The bounded line reader rejects overlong lines before the parser sees
	// them; verify the combined path produces no event.
	lr := capture.NewBoundedLineReader(strings.NewReader("PM_READY|v1\n"+strings.Repeat("a", 100)+"\n"), capture.Limits{MaxLineBytes: 32})
	if _, err := lr.ReadLine(); err != nil {
		t.Fatal(err)
	}
	if _, err := lr.ReadLine(); err == nil {
		t.Fatal("oversized line accepted")
	}
}

func TestParserFixtureRecords(t *testing.T) {
	data, err := os.ReadFile("testdata/capture_records.txt")
	if err != nil {
		t.Fatalf("read parser fixture: %v", err)
	}
	fixed := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	p := newCaptureParser(func() time.Time { return fixed })
	var kinds []captureRecordKind
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		rec, err := p.parse(line)
		if err != nil {
			t.Fatalf("parse fixture line %q: %v", line, err)
		}
		kinds = append(kinds, rec.Kind)
	}
	want := []captureRecordKind{recordReady, recordEvent, recordEvent, recordUnsupported, recordLost}
	if len(kinds) != len(want) {
		t.Fatalf("fixture kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("fixture kind %d = %v, want %v", i, kinds[i], want[i])
		}
	}
}

func TestParserAcceptsBPFtraceAttachPreambleBeforeReady(t *testing.T) {
	fixed := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	p := newCaptureParser(func() time.Time { return fixed })
	if rec, err := p.parse("Attaching 16 probes..."); err != nil || rec.Kind != recordBlank {
		t.Fatalf("attach preamble = %+v, %v; want ignored blank record", rec, err)
	}
	if _, err := p.parse("PM_READY|v1"); err != nil {
		t.Fatalf("PM_READY after preamble: %v", err)
	}
	line := evRecord(1000, 1234, "tcp", "sent", "4", "127.0.0.1", 8080, "127.0.0.1", 40000, 100, 77, 99)
	if rec, err := p.parse(line); err != nil || rec.Kind != recordEvent {
		t.Fatalf("event after preamble = %+v, %v", rec, err)
	}
	// Preamble grammar is strict and only accepted before ready.
	for _, bad := range []string{
		"Attaching probes...",
		"Attaching 16 probes...extra",
		"Attaching -1 probes...",
		"Attaching 16 probes",
	} {
		pb := newCaptureParser(func() time.Time { return fixed })
		if _, err := pb.parse(bad); err == nil {
			t.Errorf("malformed preamble %q accepted", bad)
		}
	}
	pAfter := newCaptureParser(func() time.Time { return fixed })
	if _, err := pAfter.parse("PM_READY|v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := pAfter.parse("Attaching 16 probes..."); err == nil {
		t.Fatal("attach preamble after PM_READY accepted")
	}
}

func FuzzCaptureParser(f *testing.F) {
	seeds := []string{
		"PM_READY|v1",
		"PM_EVT|v1|100|1234|tcp|sent|4|127.0.0.1|8080|127.0.0.1|40000|100|77|99",
		"PM_EVT|v1|100|1234|udp|recv|6|00000000000000000000000000000001|5353|00000000000000000000000000000001|40001|50|77|99",
		"PM_UNSUP|v1|100|1234|tcp|recv|50|77|99|7",
		"Lost 12 events",
		"",
		"garbage",
		"PM_EVT|v1|100|1234|tcp|sent|4|127.0.0.1",
		"PM_READY|v1",
		"Attaching 16 probes...",
		"Attaching 0 probes...",
		"Attaching 16 probes...",
		"PM_READY|v1\r",
		"PM_READY|v1 ",
		"Lost 0 events",
		"Lost 18446744073709551615 events",
		"Lost -1 events",
		"PM_EVT|v1|18446744073709551615|2147483647|udp|sent|4|255.255.255.255|65535|0.0.0.0|65535|18446744073709551615|18446744073709551615|18446744073709551615",
		"PM_EVT|v1|0001|0|tcp|recv|6|FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF|0|00000000000000000000000000000000|1|1|0|0",
		"PM_UNSUP|v1|100|1234|udp|recv|1|77|99|4294967295",
		"PM_EVT|v1||1234|tcp|sent|4|127.0.0.1|8080|127.0.0.1|40000|100|77|99",
		"PM_EVT|v1|100|1234|icmp|sent|4|127.0.0.1|8080|127.0.0.1|40000|100|77|99",
		"PM_EVT|v1|100|1234|tcp|sent|4|127.0.0.1|65536|127.0.0.1|40000|100|77|99",
		"PM_EVT|v1|100|1234|tcp|sent|4|127.0.0.1|8080|127.0.0.1|40000|0|77|99",
		strings.Repeat("A", 4096),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		if len(line) > 4096 {
			return
		}
		p := newCaptureParser(func() time.Time { return time.Unix(0, 0) })
		_, _ = p.parse("PM_READY|v1")
		rec, err := p.parse(line)
		if err != nil {
			return
		}
		if rec.Kind == recordEvent {
			if !rec.Local.IsValid() || !rec.Remote.IsValid() || rec.Bytes == 0 {
				t.Fatalf("accepted invalid event: %+v", rec)
			}
			if rec.Protocol != model.TransportTCP && rec.Protocol != model.TransportUDP {
				t.Fatalf("accepted invalid proto: %+v", rec)
			}
		}
	})
}
