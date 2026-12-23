package access

import (
	"fmt"
	"time"

	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/model"
)

// ScopeKind identifies the single target kind pinned by a helper session.
type ScopeKind string

const (
	ScopeProcess   ScopeKind = "process"
	ScopePort      ScopeKind = "port"
	ScopeContainer ScopeKind = "container"
	ScopeAction    ScopeKind = "action"
)

// ScopeRequest asks the helper to open one immutable scope. Exactly one
// target field matching Kind must be present and complete.
type ScopeRequest struct {
	Kind      ScopeKind             `json:"kind"`
	Process   *model.ProcessID      `json:"process,omitempty"`
	Port      *model.PortScope      `json:"port,omitempty"`
	Container *model.ContainerScope `json:"container,omitempty"`
	Action    *model.ActionRequest  `json:"action,omitempty"`
}

// Validate checks that the request names exactly one complete target.
func (r ScopeRequest) Validate() error {
	count := 0
	if r.Process != nil {
		count++
	}
	if r.Port != nil {
		count++
	}
	if r.Container != nil {
		count++
	}
	if r.Action != nil {
		count++
	}
	if count != 1 {
		return fmt.Errorf("access: exactly one scope target is required")
	}
	switch r.Kind {
	case ScopeProcess:
		if r.Process == nil || r.Port != nil || r.Container != nil || r.Action != nil {
			return fmt.Errorf("access: process scope must contain only a process target")
		}
		if err := r.Process.Validate(); err != nil {
			return fmt.Errorf("access: %v", err)
		}
	case ScopePort:
		if r.Port == nil || r.Process != nil || r.Container != nil || r.Action != nil {
			return fmt.Errorf("access: port scope must contain only a port target")
		}
		if err := r.Port.Validate(); err != nil {
			return fmt.Errorf("access: %v", err)
		}
	case ScopeContainer:
		if r.Container == nil || r.Process != nil || r.Port != nil || r.Action != nil {
			return fmt.Errorf("access: container scope must contain only a container target")
		}
		if err := r.Container.Validate(); err != nil {
			return fmt.Errorf("access: %v", err)
		}
	case ScopeAction:
		if r.Action == nil || r.Process != nil || r.Port != nil || r.Container != nil {
			return fmt.Errorf("access: action scope must contain only an action target")
		}
		if err := r.Action.ValidateHelper(); err != nil {
			return fmt.Errorf("access: %v", err)
		}
	default:
		return fmt.Errorf("access: unsupported scope kind")
	}
	return nil
}

// Target returns the model capture target represented by this scope.
func (r ScopeRequest) Target() model.CaptureTarget {
	switch {
	case r.Process != nil && r.Port == nil && r.Container == nil:
		return model.CaptureTarget{Process: r.Process}
	case r.Port != nil && r.Process == nil && r.Container == nil:
		return model.CaptureTarget{Port: r.Port}
	case r.Container != nil && r.Process == nil && r.Port == nil:
		return model.CaptureTarget{Container: r.Container}
	default:
		return model.CaptureTarget{}
	}
}

// Operation is an allowlisted helper method name.
type Operation string

const (
	OperationDetail        Operation = "detail"
	OperationThreads       Operation = "threads"
	OperationSockets       Operation = "sockets"
	OperationProxy         Operation = "proxy"
	OperationContainer     Operation = "container"
	OperationCaptureStart  Operation = "capture.start"
	OperationCaptureStop   Operation = "capture.stop"
	OperationActionExecute Operation = "action.execute"
	OperationPing          Operation = "ping"
	OperationClose         Operation = "close"
)

// Method constants for allowlisted helper methods.
const (
	MethodOpen          = "open"
	MethodDetail        = string(OperationDetail)
	MethodThreads       = string(OperationThreads)
	MethodSockets       = string(OperationSockets)
	MethodProxy         = string(OperationProxy)
	MethodContainer     = string(OperationContainer)
	MethodCaptureStart  = string(OperationCaptureStart)
	MethodCaptureStop   = string(OperationCaptureStop)
	MethodActionExecute = string(OperationActionExecute)
	MethodPing          = string(OperationPing)
	MethodClose         = string(OperationClose)
)

// ScopeGrant is returned by open and identifies the immutable session scope.
type ScopeGrant struct {
	Session    string      `json:"session"`
	Kind       ScopeKind   `json:"kind"`
	ExpiresAt  time.Time   `json:"expires_at"`
	Operations []Operation `json:"operations"`
}

// Allows reports whether method is in the grant's operation allowlist.
func (g ScopeGrant) Allows(method string) bool {
	for _, op := range g.Operations {
		if string(op) == method {
			return true
		}
	}
	return false
}

// OperationsForKind returns the complete method allowlist for a scope kind.
func OperationsForKind(kind ScopeKind) []Operation {
	switch kind {
	case ScopeProcess:
		return []Operation{
			OperationDetail,
			OperationThreads,
			OperationSockets,
			OperationProxy,
			OperationCaptureStart,
			OperationCaptureStop,
			OperationPing,
			OperationClose,
		}
	case ScopePort:
		return []Operation{
			OperationSockets,
			OperationCaptureStart,
			OperationCaptureStop,
			OperationPing,
			OperationClose,
		}
	case ScopeContainer:
		return []Operation{
			OperationContainer,
			OperationSockets,
			OperationCaptureStart,
			OperationCaptureStop,
			OperationPing,
			OperationClose,
		}
	case ScopeAction:
		return []Operation{
			OperationActionExecute,
			OperationPing,
			OperationClose,
		}
	default:
		return nil
	}
}

var allowlistedMethods = map[string]bool{
	MethodOpen:          true,
	MethodDetail:        true,
	MethodThreads:       true,
	MethodSockets:       true,
	MethodProxy:         true,
	MethodContainer:     true,
	MethodCaptureStart:  true,
	MethodCaptureStop:   true,
	MethodActionExecute: true,
	MethodPing:          true,
	MethodClose:         true,
}

// IsAllowlistedMethod reports whether method is part of the fixed wire
// allowlist. Unknown methods never reach a scope handler.
func IsAllowlistedMethod(method string) bool {
	return allowlistedMethods[method]
}

// PingResult is the helper version handshake response.
type PingResult struct {
	Version       int    `json:"version"`
	HelperVersion string `json:"helper_version,omitempty"`
}

// SocketResult is the scoped socket response. Owners contains only entries
// for retained sockets.
type SocketResult struct {
	Snapshot model.SocketSnapshot `json:"snapshot"`
	Owners   model.OwnerMap       `json:"owners,omitempty"`
}

// CaptureParams carries only capture filters/duration. The session owns the
// immutable capture target; no target identifier is accepted from the client.
type CaptureParams struct {
	Protocols  []model.Transport `json:"protocols,omitempty"`
	Duration   time.Duration     `json:"duration,omitempty"`
	RemoteAddr string            `json:"remote_addr,omitempty"`
	RemotePort uint16            `json:"remote_port,omitempty"`
}

// CaptureStartResult reports capabilities before capture events are streamed.
type CaptureStartResult struct {
	Capabilities capture.Capabilities `json:"capabilities"`
	Duration     time.Duration        `json:"duration"`
}

// CaptureStopResult acknowledges a capture stop request.
type CaptureStopResult struct {
	Stopped bool `json:"stopped"`
}

// CloseResult acknowledges a session close request.
type CloseResult struct {
	Closed bool `json:"closed"`
}
