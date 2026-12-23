package model

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// SignalName is one allowlisted process signal name. Only the named constants
// are accepted; numeric signal values and shell spellings are not valid.
type SignalName string

const (
	SignalTERM SignalName = "TERM"
	SignalHUP  SignalName = "HUP"
	SignalINT  SignalName = "INT"
	SignalKILL SignalName = "KILL"
)

// Valid reports whether s is an allowlisted signal name.
func (s SignalName) Valid() bool {
	switch s {
	case SignalTERM, SignalHUP, SignalINT, SignalKILL:
		return true
	default:
		return false
	}
}

// Validate checks that s is an allowlisted signal name.
func (s SignalName) Validate() error {
	if !s.Valid() {
		return fmt.Errorf("signal: unsupported signal name")
	}
	return nil
}

// ActionKind identifies the operation requested by an ActionRequest.
type ActionKind string

const (
	ActionSignalProcess    ActionKind = "signal_process"
	ActionRestartUnit      ActionKind = "restart_unit"
	ActionRestartContainer ActionKind = "restart_container"
	ActionRestartUnmanaged ActionKind = "restart_unmanaged"
)

// Valid reports whether k is a defined action kind.
func (k ActionKind) Valid() bool {
	switch k {
	case ActionSignalProcess, ActionRestartUnit, ActionRestartContainer, ActionRestartUnmanaged:
		return true
	default:
		return false
	}
}

// ActionElevation identifies whether an action runs as the operator or through
// the root helper.
type ActionElevation string

const (
	ActionElevationLocal  ActionElevation = "local"
	ActionElevationHelper ActionElevation = "helper"
)

// Valid reports whether e is a defined action elevation.
func (e ActionElevation) Valid() bool {
	return e == ActionElevationLocal || e == ActionElevationHelper
}

// ProcessTarget pins one process instance and the effective UID and signal
// allowed for its action.
type ProcessTarget struct {
	Process ProcessID
	UID     uint32
	Signal  SignalName
}

// Validate checks the target's process identity and allowlisted signal.
func (t ProcessTarget) Validate() error {
	if err := t.Process.Validate(); err != nil {
		return fmt.Errorf("process target: %v", err)
	}
	if err := t.Signal.Validate(); err != nil {
		return fmt.Errorf("process target: %v", err)
	}
	return nil
}

// UnitTarget pins a systemd service and the main process instance that must
// still belong to it.
type UnitTarget struct {
	Manager     UnitManager
	Unit        string
	MainProcess ProcessID
}

// Validate checks the manager identity, service unit name, and main process
// identity.
func (t UnitTarget) Validate() error {
	if !t.Manager.Valid() {
		return fmt.Errorf("unit target: invalid unit manager")
	}
	if !ValidServiceUnitName(t.Unit) {
		return fmt.Errorf("unit target: invalid service unit name")
	}
	if err := t.MainProcess.Validate(); err != nil {
		return fmt.Errorf("unit target: %v", err)
	}
	return nil
}

// ValidServiceUnitName reports whether unit is an allowlisted systemd
// .service unit name. It is the single allowlist shared by model validation
// and systemd D-Bus call boundaries.
func ValidServiceUnitName(unit string) bool {
	const suffix = ".service"
	if len(unit) <= len(suffix) || len(unit) > 255 || !strings.HasSuffix(unit, suffix) {
		return false
	}
	base := unit[:len(unit)-len(suffix)]
	for _, r := range base {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '/' {
			return false
		}
	}
	return true
}

// ContainerTarget pins a local Docker engine socket, container instance, and
// optional init process instance.
type ContainerTarget struct {
	EngineSocket string
	ContainerID  string
	StartedAt    time.Time
	InitProcess  *ProcessID
	CgroupID     uint64
	NetNSInode   uint64
}

// Validate checks the pinned engine socket, full container ID, start time, and
// optional init process identity.
func (t ContainerTarget) Validate() error {
	if strings.TrimSpace(t.EngineSocket) == "" || !strings.HasPrefix(t.EngineSocket, "/") ||
		containsControl(t.EngineSocket) {
		return fmt.Errorf("container target: invalid engine socket")
	}
	if !ValidContainerID(t.ContainerID) {
		return fmt.Errorf("container target: container id must be a full 64-hex id")
	}
	if t.StartedAt.IsZero() {
		return fmt.Errorf("container target: missing start time")
	}
	if t.InitProcess != nil {
		if err := t.InitProcess.Validate(); err != nil {
			return fmt.Errorf("container target: %v", err)
		}
	}
	return nil
}

// UnmanagedTarget pins an operator-owned process and the direct command used
// to restart it without a shell.
type UnmanagedTarget struct {
	Original   ProcessID
	UID        uint32
	Executable string
	Args       []string
	Dir        string
}

const (
	maxUnmanagedArgs      = 64
	maxUnmanagedArgBytes  = 4096
	maxUnmanagedArgsTotal = 32 << 10
)

// Validate performs structural checks only; filesystem checks for executable
// and directory availability are performed by the action package.
func (t UnmanagedTarget) Validate() error {
	if err := t.Original.Validate(); err != nil {
		return fmt.Errorf("unmanaged target: %v", err)
	}
	if strings.TrimSpace(t.Executable) == "" || !strings.HasPrefix(t.Executable, "/") ||
		containsControl(t.Executable) {
		return fmt.Errorf("unmanaged target: executable must be an absolute path")
	}
	if strings.TrimSpace(t.Dir) == "" || !strings.HasPrefix(t.Dir, "/") ||
		containsControl(t.Dir) {
		return fmt.Errorf("unmanaged target: working directory must be an absolute path")
	}
	if len(t.Args) > maxUnmanagedArgs {
		return fmt.Errorf("unmanaged target: too many arguments")
	}
	total := 0
	for _, arg := range t.Args {
		if containsControl(arg) {
			return fmt.Errorf("unmanaged target: argument contains control characters")
		}
		if len(arg) > maxUnmanagedArgBytes {
			return fmt.Errorf("unmanaged target: argument too long")
		}
		total += len(arg)
		if total > maxUnmanagedArgsTotal {
			return fmt.Errorf("unmanaged target: arguments too large")
		}
	}
	return nil
}

func containsControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// ActionRequest is one pinned action request. Exactly one target field must be
// populated and match Kind; Validate is structural and performs no system
// access.
type ActionRequest struct {
	Kind      ActionKind
	Elevation ActionElevation
	Process   *ProcessTarget
	Unit      *UnitTarget
	Container *ContainerTarget
	Unmanaged *UnmanagedTarget
}

// Validate checks that the request has a valid kind and elevation, exactly one
// target matching the kind, and a valid target. Helper requests must also pass
// ValidateHelper before use by the elevated helper.
func (r ActionRequest) Validate() error {
	if !r.Kind.Valid() {
		return fmt.Errorf("action request: invalid action kind")
	}
	if !r.Elevation.Valid() {
		return fmt.Errorf("action request: invalid action elevation")
	}
	switch r.Kind {
	case ActionSignalProcess:
		if r.Process == nil || r.Unit != nil || r.Container != nil || r.Unmanaged != nil {
			return fmt.Errorf("action request: process action requires only a process target")
		}
		if err := r.Process.Validate(); err != nil {
			return fmt.Errorf("action request: %v", err)
		}
	case ActionRestartUnit:
		if r.Unit == nil || r.Process != nil || r.Container != nil || r.Unmanaged != nil {
			return fmt.Errorf("action request: unit action requires only a unit target")
		}
		if err := r.Unit.Validate(); err != nil {
			return fmt.Errorf("action request: %v", err)
		}
	case ActionRestartContainer:
		if r.Container == nil || r.Process != nil || r.Unit != nil || r.Unmanaged != nil {
			return fmt.Errorf("action request: container action requires only a container target")
		}
		if err := r.Container.Validate(); err != nil {
			return fmt.Errorf("action request: %v", err)
		}
	case ActionRestartUnmanaged:
		if r.Unmanaged == nil || r.Process != nil || r.Unit != nil || r.Container != nil {
			return fmt.Errorf("action request: unmanaged action requires only an unmanaged target")
		}
		if r.Elevation != ActionElevationLocal {
			return fmt.Errorf("action request: unmanaged action requires local elevation")
		}
		if err := r.Unmanaged.Validate(); err != nil {
			return fmt.Errorf("action request: %v", err)
		}
	}
	return nil
}

// ValidateHelper checks that the request is a managed action allowed to run
// through the elevated helper. Unmanaged restarts and local elevation are
// rejected.
func (r ActionRequest) ValidateHelper() error {
	switch r.Kind {
	case ActionSignalProcess, ActionRestartUnit, ActionRestartContainer:
	default:
		return fmt.Errorf("action request: helper requires a managed action kind")
	}
	if r.Elevation != ActionElevationHelper {
		return fmt.Errorf("action request: helper elevation required")
	}
	return r.Validate()
}

// ProcessPresence is an independent observation of an original process at
// ObservedAt. When State is Measured and Present is nil the process is
// confirmed absent, never missing data; non-Measured states never carry a
// Present pointer.
type ProcessPresence struct {
	State      DataState
	Reason     string
	ObservedAt time.Time
	Present    *ProcessID
}

// Validate checks the presence state and optional observed process identity.
func (p ProcessPresence) Validate() error {
	if !p.State.Valid() {
		return fmt.Errorf("process presence: invalid data state")
	}
	if p.Present != nil {
		if p.State != Measured {
			return fmt.Errorf("process presence: non-measured presence must not carry a process id")
		}
		if err := p.Present.Validate(); err != nil {
			return fmt.Errorf("process presence: %v", err)
		}
	}
	return nil
}

// ActionResult reports an action's execution state and the independent
// postcondition observation of the original process. State is the action
// execution/acceptance state; Presence is a separate observation at
// ObservedAt. A Measured Presence with Present == nil means the original is
// confirmed absent, never missing data.
type ActionResult struct {
	Kind                 ActionKind
	State                DataState
	Reason               string
	Accepted             bool
	Sent                 bool
	ObservedAt           time.Time
	Presence             ProcessPresence
	Replacement          *ProcessID
	ReplacementStartedAt time.Time
	Started              bool
}

// Validate checks the action kind, result state, presence observation, and
// optional replacement process identity.
func (r ActionResult) Validate() error {
	if !r.Kind.Valid() {
		return fmt.Errorf("action result: invalid action kind")
	}
	if !r.State.Valid() {
		return fmt.Errorf("action result: invalid data state")
	}
	if err := r.Presence.Validate(); err != nil {
		return fmt.Errorf("action result: %v", err)
	}
	if r.Replacement != nil {
		if err := r.Replacement.Validate(); err != nil {
			return fmt.Errorf("action result: %v", err)
		}
	}
	return nil
}
