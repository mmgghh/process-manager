package model

import (
	"fmt"
	"strings"
	"time"
)

// ProcessID is the continuity key for a process instance. PID reuse is
// detected by comparing BootID and StartTicks along with PID.
type ProcessID struct {
	BootID     string `json:"boot_id"`
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
}

// Equal reports whether id and other identify the same process instance.
func (id ProcessID) Equal(other ProcessID) bool {
	return id == other
}

// IsZero reports whether id is the zero value.
func (id ProcessID) IsZero() bool {
	return id == (ProcessID{})
}

// Validate checks the identity fields required to pin a process instance.
func (id ProcessID) Validate() error {
	if strings.TrimSpace(id.BootID) == "" {
		return fmt.Errorf("process id: missing boot id")
	}
	if len(id.BootID) > 128 || strings.ContainsAny(id.BootID, "\x00\r\n\t") {
		return fmt.Errorf("process id: invalid boot id")
	}
	if id.PID <= 0 {
		return fmt.Errorf("process id: pid must be positive")
	}
	if id.StartTicks == 0 {
		return fmt.Errorf("process id: start ticks must be positive")
	}
	return nil
}

// ProcessState is the Linux process state letter reported by procfs.
type ProcessState string

const (
	ProcessRunning     ProcessState = "R"
	ProcessSleeping    ProcessState = "S"
	ProcessDiskSleep   ProcessState = "D"
	ProcessStopped     ProcessState = "T"
	ProcessTracingStop ProcessState = "t"
	ProcessZombie      ProcessState = "Z"
	ProcessDead        ProcessState = "X"
	ProcessIdle        ProcessState = "I"
	ProcessUnknown     ProcessState = "?"
)

// String returns the state letter, or "?" for an unknown value.
func (s ProcessState) String() string {
	if s == "" {
		return string(ProcessUnknown)
	}
	return string(s)
}

// UnitRelationship distinguishes unit membership from confirmed service
// ownership of a process.
type UnitRelationship string

const (
	UnitRelationshipUnknown UnitRelationship = ""
	UnitRelationshipMember  UnitRelationship = "member"
	UnitRelationshipOwner   UnitRelationship = "owner"
)

// UnitManager identifies which systemd manager owns a unit.
type UnitManager string

const (
	UnitManagerSystem UnitManager = "system"
	UnitManagerUser   UnitManager = "user"
)

// Valid reports whether m is a known unit manager.
func (m UnitManager) Valid() bool {
	return m == UnitManagerSystem || m == UnitManagerUser
}

const (
	UnitSourceSystemd = "systemd"
	UnitSourceCgroup  = "cgroup"
)

// UnitMembership describes a process's systemd unit relationship.
type UnitMembership struct {
	State        DataState
	Reason       string
	Unit         string
	UnitType     string
	Relationship UnitRelationship
	MainPID      int
	Source       string
	Manager      UnitManager
}

// Process contains the lightweight per-row process fields.
type Process struct {
	ID           ProcessID
	PPID         int
	Name         string
	Exe          Reading[string]
	Args         Reading[[]string]
	UID          uint32
	User         string
	UIDInfo      Reading[uint32]
	UserInfo     Reading[string]
	State        ProcessState
	KernelThread bool
	StartTime    time.Time
	Uptime       time.Duration
	Threads      Reading[int]
	CPU          Reading[float64] // percent; 100% per fully used logical CPU
	RSS          Reading[uint64]  // bytes
	Swap         Reading[uint64]  // bytes (quick estimate)
	Unit         UnitMembership
	ContainerID  string
	NSpid        []int // full NSpid list from status, outer to inner
	ContainerPID int   // innermost NSpid when it differs from the host PID
	RowState     DataState
	Reason       string
}

// ProcessSnapshot is one list scan of all visible processes.
type ProcessSnapshot struct {
	State      DataState
	Reason     string
	ObservedAt time.Time
	Age        time.Duration
	BootID     string
	Processes  []Process
	Exited     []Process // last known rows for selected identities that ended
}

// ProcessDetail contains on-demand fields for one pinned process.
type ProcessDetail struct {
	State      DataState
	Reason     string
	ObservedAt time.Time
	Age        time.Duration
	Process    Process
	PSS        Reading[uint64] // bytes
	PSSSwap    Reading[uint64] // bytes
	SmapsSwap  Reading[uint64] // bytes from smaps_rollup
}

// Thread is one task entry in a process thread list.
type Thread struct {
	TID   int
	Name  string
	State ProcessState
	CPU   Reading[float64] // percent
}

// ThreadList is the on-demand thread scan for one process.
type ThreadList struct {
	State      DataState
	Reason     string
	ObservedAt time.Time
	Age        time.Duration
	Threads    []Thread
	Truncated  bool
}
