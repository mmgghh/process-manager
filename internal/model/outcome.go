package model

import "time"

// DataState distinguishes observed values from missing, pending, stale, and
// failed data. The zero value is Measured, never a hidden failure state.
type DataState uint8

const (
	Measured    DataState = iota // value observed for the stated window
	Waiting                      // not enough samples yet; no value implied
	Stale                        // last known value is older than its scope's cadence
	Denied                       // permission or scope refused
	Unavailable                  // feature/provider/tool absent or unsupported
	Exited                       // target known to have ended
	Incomplete                   // some fields absent; see reasons
)

// Valid reports whether s is a defined DataState.
func (s DataState) Valid() bool {
	return s >= Measured && s <= Incomplete
}

// String returns a stable lowercase name for display and diagnostics.
func (s DataState) String() string {
	switch s {
	case Measured:
		return "measured"
	case Waiting:
		return "waiting"
	case Stale:
		return "stale"
	case Denied:
		return "denied"
	case Unavailable:
		return "unavailable"
	case Exited:
		return "exited"
	case Incomplete:
		return "incomplete"
	default:
		return "unknown"
	}
}

// Reading pairs a value with its typed collection state and timing metadata.
// A zero or empty Value never by itself means missing, denied, stale, or failed.
type Reading[T any] struct {
	Value      T
	State      DataState
	Reason     string        // safe explanation or stable reason code
	ObservedAt time.Time     // wall clock for display
	Age        time.Duration // monotonic age at render
	Window     time.Duration // sampling window for rates; zero when not a rate
}
