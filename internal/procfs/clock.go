package procfs

import "time"

// Clock supplies wall time and a monotonic elapsed-time reference. CPU windows
// always use Monotonic, never wall-clock differences.
type Clock interface {
	Now() time.Time
	Monotonic() time.Duration
}

var systemClockOrigin = time.Now()

// SystemClock is the production clock backed by Go's monotonic clock.
type SystemClock struct{}

// Now returns the current wall time.
func (SystemClock) Now() time.Time { return time.Now() }

// Monotonic returns elapsed monotonic time since process start.
func (SystemClock) Monotonic() time.Duration { return time.Since(systemClockOrigin) }
