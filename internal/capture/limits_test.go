package capture

import (
	"bytes"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func TestLimitsDefaultsAndElapsedBounds(t *testing.T) {
	l := Limits{}.Normalize()
	d := DefaultLimits()
	if l != d {
		t.Fatalf("zero limits normalized to %+v, want %+v", l, d)
	}
	if l.MaxLineBytes != DefaultMaxLineBytes || l.MaxFlows != DefaultMaxFlows {
		t.Fatalf("unexpected defaults: %+v", l)
	}
	if err := l.CheckElapsed(time.Second); err != nil {
		t.Fatalf("1s elapsed rejected: %v", err)
	}
	if err := l.CheckElapsed(DefaultDuration); err != nil {
		t.Fatalf("default duration rejected: %v", err)
	}
	if err := l.CheckElapsed(MaxDuration); err != nil {
		t.Fatalf("max duration rejected: %v", err)
	}
	if err := l.CheckElapsed(MaxDuration + time.Millisecond); !errors.Is(err, ErrElapsedLimit) {
		t.Fatalf("elapsed over max error = %v, want ErrElapsedLimit", err)
	}
	// Elapsed limits cannot be configured beyond the product maximum.
	huge := Limits{MaxElapsed: 24 * time.Hour}.Normalize()
	if huge.MaxElapsed != MaxDuration {
		t.Fatalf("MaxElapsed = %s, want capped %s", huge.MaxElapsed, MaxDuration)
	}
}

func TestBoundedLineReaderRejectsOversizedLinesAndOutput(t *testing.T) {
	reader := NewBoundedLineReader(strings.NewReader("ok\n"+strings.Repeat("x", 20)+"\n"), Limits{MaxLineBytes: 10})
	line, err := reader.ReadLine()
	if err != nil || string(line) != "ok" {
		t.Fatalf("first line = %q, %v", line, err)
	}
	if _, err := reader.ReadLine(); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("oversized line error = %v, want ErrLineTooLong", err)
	}
	// Terminal error remains stable and no huge allocation occurs for a very
	// long unterminated line.
	huge := NewBoundedLineReader(bytes.NewReader(bytes.Repeat([]byte("a"), 1<<20)), Limits{MaxLineBytes: 32})
	if _, err := huge.ReadLine(); !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("huge line error = %v, want ErrLineTooLong", err)
	}
	// Total output bytes accumulate across lines.
	out := NewBoundedLineReader(strings.NewReader("12345\n67890\n"), Limits{MaxOutputByte: 8})
	if _, err := out.ReadLine(); err != nil {
		t.Fatalf("first line: %v", err)
	}
	if _, err := out.ReadLine(); !errors.Is(err, ErrOutputLimit) {
		t.Fatalf("output limit error = %v, want ErrOutputLimit", err)
	}
	// Record count includes blank lines and stops further reads.
	recs := NewBoundedLineReader(strings.NewReader("a\n\nb\n"), Limits{MaxRecords: 2})
	if _, err := recs.ReadLine(); err != nil {
		t.Fatalf("record 1: %v", err)
	}
	if _, err := recs.ReadLine(); err != nil {
		t.Fatalf("record 2: %v", err)
	}
	if _, err := recs.ReadLine(); !errors.Is(err, ErrRecordLimit) {
		t.Fatalf("record limit error = %v, want ErrRecordLimit", err)
	}
	// Final unterminated line is returned before EOF.
	last := NewBoundedLineReader(strings.NewReader("only"), DefaultLimits())
	line, err = last.ReadLine()
	if err != nil || string(line) != "only" {
		t.Fatalf("unterminated line = %q, %v", line, err)
	}
	if _, err := last.ReadLine(); err != io.EOF {
		t.Fatalf("eof error = %v", err)
	}
}

func TestFlowLimitBoundsMemory(t *testing.T) {
	agg := NewLimitedAggregator(2)
	mk := func(port uint16, at int64) Observation {
		return Observation{
			At:       time.Unix(0, at),
			Protocol: model.TransportTCP,
			Local:    netip.MustParseAddrPort("127.0.0.1:8080"),
			Remote:   netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port),
			Sent:     1,
			Coverage: CoverageObservedInScope,
		}
	}
	if !agg.Add(mk(1001, 1)) || !agg.Add(mk(1002, 2)) {
		t.Fatal("flows under limit rejected")
	}
	if agg.Add(mk(1003, 3)) {
		t.Fatal("flow over limit accepted")
	}
	if !agg.FlowLimitReached() {
		t.Fatal("FlowLimitReached false after refusal")
	}
	if flows := agg.Flows(); len(flows) != 2 {
		t.Fatalf("retained flows = %d, want 2", len(flows))
	}
	// Existing flows remain updatable after the limit is reached.
	if !agg.Add(mk(1001, 4)) {
		t.Fatal("existing flow rejected after limit")
	}
}
