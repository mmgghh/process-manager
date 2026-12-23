package capture

import (
	"errors"
	"fmt"
	"time"
)

// Default capture resource bounds. They apply to every provider stream so a
// noisy or misbehaving backend cannot exhaust helper memory or file output.
const (
	DefaultMaxLineBytes  = 4096
	DefaultMaxRecords    = 100000
	DefaultMaxFlows      = 4096
	DefaultMaxOutputByte = 8 << 20
)

var (
	// ErrLineTooLong reports a backend output line above the configured limit.
	ErrLineTooLong = errors.New("capture: line too long")
	// ErrOutputLimit reports backend output above the configured byte budget.
	ErrOutputLimit = errors.New("capture: output limit exceeded")
	// ErrRecordLimit reports backend output above the configured record count.
	ErrRecordLimit = errors.New("capture: record limit exceeded")
	// ErrElapsedLimit reports a capture duration above the configured maximum.
	ErrElapsedLimit = errors.New("capture: elapsed limit exceeded")
)

// Limits bounds line length, record count, retained flow count, output bytes,
// and elapsed capture time. Zero values select safe defaults.
type Limits struct {
	MaxLineBytes  int
	MaxRecords    uint64
	MaxFlows      int
	MaxOutputByte int64
	MaxElapsed    time.Duration
}

// DefaultLimits returns the bounded defaults for a capture stream.
func DefaultLimits() Limits {
	return Limits{
		MaxLineBytes:  DefaultMaxLineBytes,
		MaxRecords:    DefaultMaxRecords,
		MaxFlows:      DefaultMaxFlows,
		MaxOutputByte: DefaultMaxOutputByte,
		MaxElapsed:    MaxDuration,
	}
}

// Normalize fills unset fields with safe defaults and caps the elapsed bound
// at the maximum capture duration.
func (l Limits) Normalize() Limits {
	d := DefaultLimits()
	if l.MaxLineBytes <= 0 {
		l.MaxLineBytes = d.MaxLineBytes
	}
	if l.MaxRecords == 0 {
		l.MaxRecords = d.MaxRecords
	}
	if l.MaxFlows <= 0 {
		l.MaxFlows = d.MaxFlows
	}
	if l.MaxOutputByte <= 0 {
		l.MaxOutputByte = d.MaxOutputByte
	}
	if l.MaxElapsed <= 0 {
		l.MaxElapsed = d.MaxElapsed
	}
	if l.MaxElapsed > MaxDuration {
		l.MaxElapsed = MaxDuration
	}
	return l
}

// CheckElapsed rejects a capture elapsed duration above the bound.
func (l Limits) CheckElapsed(d time.Duration) error {
	n := l.Normalize()
	if d > n.MaxElapsed {
		return fmt.Errorf("%w: %s", ErrElapsedLimit, n.MaxElapsed)
	}
	return nil
}
