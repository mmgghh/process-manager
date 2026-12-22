// Package capture defines the backend-neutral metadata-only traffic capture
// contract, a scripted fake provider, and flow aggregation.
package capture

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

const (
	// DefaultDuration is the default capture length.
	DefaultDuration = 10 * time.Second
	// MinDuration is the shortest allowed capture.
	MinDuration = time.Second
	// MaxDuration is the longest allowed capture.
	MaxDuration = 60 * time.Second
)

const (
	// ByteScopeSocketAppBytes counts application bytes copied through sockets.
	ByteScopeSocketAppBytes = "socket_app_bytes"
	// ByteScopeNetworkBytes counts network bytes observed on the wire path.
	ByteScopeNetworkBytes = "network_bytes"
)

var (
	// ErrInvalidTarget reports an incomplete or ambiguous capture target.
	ErrInvalidTarget = errors.New("capture: invalid target")
	// ErrInvalidDuration reports a duration outside the allowed bounds.
	ErrInvalidDuration = errors.New("capture: invalid duration")
	// ErrInvalidProtocol reports an unsupported or duplicate transport filter.
	ErrInvalidProtocol = errors.New("capture: invalid protocol")
	// ErrInvalidFilter reports an invalid remote endpoint filter.
	ErrInvalidFilter = errors.New("capture: invalid remote filter")
)

// Capabilities describes a provider's readiness and byte accounting scope.
type Capabilities struct {
	Available bool
	Provider  string
	ByteScope string // "socket_app_bytes" or "network_bytes"
	Reasons   []model.Reading[string]
}

// CaptureRequest describes a bounded capture request. Validate and normalize
// it with NormalizeRequest before passing it to a provider.
type CaptureRequest struct {
	Target     model.CaptureTarget // exactly one of process/port/container
	Protocols  []model.Transport   // TCP and/or UDP; empty means both
	Duration   time.Duration       // default 10s, allowed 1s..60s
	RemoteAddr netip.Addr          // optional numeric filter
	RemotePort uint16              // optional
}

// ObservationCoverage labels how well an observation is attributed to scope.
type ObservationCoverage string

const (
	CoverageObservedInScope ObservationCoverage = "observed_in_scope"
	CoverageShared          ObservationCoverage = "shared"
	CoverageUnowned         ObservationCoverage = "unowned"
	CoverageAggregated      ObservationCoverage = "aggregated"
)

// Valid reports whether c is a defined coverage label.
func (c ObservationCoverage) Valid() bool {
	switch c {
	case CoverageObservedInScope, CoverageShared, CoverageUnowned, CoverageAggregated:
		return true
	default:
		return false
	}
}

// Observation is one retained flow observation at a timestamp. Sent and
// Received are metadata byte counts for that observation.
type Observation struct {
	At       time.Time
	Protocol model.Transport
	Local    netip.AddrPort
	Remote   netip.AddrPort
	Sent     uint64
	Received uint64
	Coverage ObservationCoverage
}

// Coverage carries provider coverage and loss counters. Counters are
// snapshots reported by the provider, not values to be synthesized from zero.
type Coverage struct {
	ObservedInScope uint64
	Shared          uint64
	Unowned         uint64
	Aggregated      uint64
	Dropped         uint64
}

// CompletionReason is the terminal outcome of a capture stream.
type CompletionReason string

const (
	ReasonCompleted           CompletionReason = "completed"
	ReasonCancelled           CompletionReason = "cancelled"
	ReasonExpired             CompletionReason = "expired"
	ReasonTargetExited        CompletionReason = "target_exited"
	ReasonProviderUnavailable CompletionReason = "provider_unavailable"
	ReasonProviderError       CompletionReason = "provider_error"
)

// Valid reports whether r is a defined terminal completion reason.
func (r CompletionReason) Valid() bool {
	switch r {
	case ReasonCompleted, ReasonCancelled, ReasonExpired, ReasonTargetExited,
		ReasonProviderUnavailable, ReasonProviderError:
		return true
	default:
		return false
	}
}

// String returns the stable completion reason code.
func (r CompletionReason) String() string {
	return string(r)
}

// CaptureSummary is the terminal event summary. It is present only on the
// final event of a stream.
type CaptureSummary struct {
	Reason       CompletionReason
	Message      string // safe explanation
	Provider     string
	ByteScope    string
	StartedAt    time.Time
	EndedAt      time.Time
	Duration     time.Duration
	Observations uint64
	Flows        uint64
	Coverage     Coverage
}

// Event carries an observation, coverage/drop counters, or the terminal
// summary. Summary is present only as the final event.
type Event struct {
	Observation *Observation
	Coverage    *Coverage
	Summary     *CaptureSummary
}

// Provider is the backend-neutral capture interface. Capture validates req
// before starting a stream; context cancellation ends the stream with a
// terminal summary and closes the channel.
type Provider interface {
	Probe(ctx context.Context) (Capabilities, error)
	Capture(ctx context.Context, req CaptureRequest) (<-chan Event, error)
}

// NormalizeRequest applies defaults and validates a capture request without
// mutating the caller's slices.
func NormalizeRequest(req CaptureRequest) (CaptureRequest, error) {
	if err := req.Target.Validate(); err != nil {
		return CaptureRequest{}, fmt.Errorf("%w: %v", ErrInvalidTarget, err)
	}

	normalized := req
	if req.Protocols != nil {
		normalized.Protocols = append([]model.Transport(nil), req.Protocols...)
	}

	switch {
	case req.Duration == 0:
		normalized.Duration = DefaultDuration
	case req.Duration < MinDuration || req.Duration > MaxDuration:
		return CaptureRequest{}, fmt.Errorf("%w: allowed range is %s to %s", ErrInvalidDuration, MinDuration, MaxDuration)
	}

	if len(normalized.Protocols) == 0 {
		normalized.Protocols = []model.Transport{model.TransportTCP, model.TransportUDP}
	} else {
		seen := make(map[model.Transport]bool, len(normalized.Protocols))
		for _, protocol := range normalized.Protocols {
			if !protocol.Valid() {
				return CaptureRequest{}, fmt.Errorf("%w: unsupported transport", ErrInvalidProtocol)
			}
			if seen[protocol] {
				return CaptureRequest{}, fmt.Errorf("%w: duplicate transport", ErrInvalidProtocol)
			}
			seen[protocol] = true
		}
	}

	if req.RemoteAddr.IsValid() {
		if req.RemoteAddr.Zone() != "" {
			return CaptureRequest{}, fmt.Errorf("%w: address must be numeric without a zone", ErrInvalidFilter)
		}
	} else if req.RemoteAddr != (netip.Addr{}) {
		return CaptureRequest{}, fmt.Errorf("%w: invalid remote address", ErrInvalidFilter)
	}

	return normalized, nil
}
