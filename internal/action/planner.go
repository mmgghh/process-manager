package action

import (
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

// PlanInput is the pure, supplied model state used to build an action plan.
type PlanInput struct {
	OperatorUID     uint32
	Process         *model.Process
	Container       *model.Container
	ContainerTarget *model.ContainerTarget
	EngineSocket    string
	DockerMode      model.DockerMode
}

// PlanItem is one action offered by the planner with its fixed elevation.
type PlanItem struct {
	Kind      model.ActionKind
	Elevation model.ActionElevation
	Signals   []model.SignalName
}

// UnavailableAction reports why an action cannot be offered. Reason is always
// a fixed safe string and never contains untrusted display text.
type UnavailableAction struct {
	Kind   model.ActionKind
	Reason string
}

// Plan lists offered and unavailable actions in deterministic action-kind
// order.
type Plan struct {
	Items       []PlanItem
	Unavailable []UnavailableAction
}

// BuildPlan evaluates action availability and elevation purely from the
// supplied model values. It performs no filesystem, D-Bus, or Docker access
// and never infers identity from display names.
func BuildPlan(in PlanInput) Plan {
	var plan Plan
	if in.Process != nil {
		if elevation, ok, reason := planProcessSignal(in); ok {
			plan.Items = append(plan.Items, PlanItem{
				Kind:      model.ActionSignalProcess,
				Elevation: elevation,
				Signals: []model.SignalName{
					model.SignalTERM,
					model.SignalHUP,
					model.SignalINT,
					model.SignalKILL,
				},
			})
		} else {
			plan.Unavailable = append(plan.Unavailable, UnavailableAction{
				Kind:   model.ActionSignalProcess,
				Reason: reason,
			})
		}
		if elevation, ok, reason := planUnitRestart(in); ok {
			plan.Items = append(plan.Items, PlanItem{
				Kind:      model.ActionRestartUnit,
				Elevation: elevation,
			})
		} else {
			plan.Unavailable = append(plan.Unavailable, UnavailableAction{
				Kind:   model.ActionRestartUnit,
				Reason: reason,
			})
		}
	}
	if in.Container != nil || in.ContainerTarget != nil {
		if elevation, ok, reason := planContainerRestart(in); ok {
			plan.Items = append(plan.Items, PlanItem{
				Kind:      model.ActionRestartContainer,
				Elevation: elevation,
			})
		} else {
			plan.Unavailable = append(plan.Unavailable, UnavailableAction{
				Kind:   model.ActionRestartContainer,
				Reason: reason,
			})
		}
	}
	if in.Process != nil {
		if ok, reason := planUnmanagedRestart(in); ok {
			plan.Items = append(plan.Items, PlanItem{
				Kind:      model.ActionRestartUnmanaged,
				Elevation: model.ActionElevationLocal,
			})
		} else {
			plan.Unavailable = append(plan.Unavailable, UnavailableAction{
				Kind:   model.ActionRestartUnmanaged,
				Reason: reason,
			})
		}
	}
	return plan
}

func planProcessSignal(in PlanInput) (model.ActionElevation, bool, string) {
	p := in.Process
	if p == nil {
		return "", false, "process unavailable"
	}
	if ok, reason := processCurrent(p); !ok {
		return "", false, reason
	}
	if p.UID == in.OperatorUID {
		return model.ActionElevationLocal, true, ""
	}
	return model.ActionElevationHelper, true, ""
}

func processCurrent(p *model.Process) (bool, string) {
	if p == nil {
		return false, "process unavailable"
	}
	switch p.RowState {
	case model.Measured, model.Incomplete:
	case model.Exited:
		return false, "process exited"
	case model.Stale:
		return false, "process state stale"
	default:
		return false, "process state unavailable"
	}
	if p.UIDInfo.State != model.Measured {
		return false, "effective uid unavailable"
	}
	switch p.State {
	case model.ProcessZombie:
		return false, "zombie process"
	case model.ProcessDead:
		return false, "process exited"
	}
	if err := p.ID.Validate(); err != nil {
		return false, "invalid process identity"
	}
	return true, ""
}

func planUnitRestart(in PlanInput) (model.ActionElevation, bool, string) {
	p := in.Process
	if p == nil {
		return "", false, "unit restart unavailable"
	}
	if err := p.ID.Validate(); err != nil {
		return "", false, "invalid process identity"
	}
	u := p.Unit
	if u.State != model.Measured {
		return "", false, "unit membership unavailable"
	}
	if u.Source != model.UnitSourceSystemd {
		return "", false, "systemd membership not confirmed"
	}
	if u.Relationship != model.UnitRelationshipOwner {
		return "", false, "not a confirmed systemd service owner"
	}
	if !model.ValidServiceUnitName(u.Unit) {
		return "", false, "invalid service unit"
	}
	switch u.Manager {
	case model.UnitManagerUser:
		return model.ActionElevationLocal, true, ""
	case model.UnitManagerSystem:
		return model.ActionElevationHelper, true, ""
	default:
		return "", false, "unit manager unavailable"
	}
}

func planContainerRestart(in PlanInput) (model.ActionElevation, bool, string) {
	target := in.ContainerTarget
	if target == nil {
		return "", false, "complete container target required"
	}
	if err := target.Validate(); err != nil {
		return "", false, "invalid container target"
	}
	if target.StartedAt.IsZero() || target.InitProcess == nil {
		return "", false, "complete container target required"
	}
	if in.EngineSocket == "" || target.EngineSocket != in.EngineSocket {
		return "", false, "engine socket mismatch"
	}
	if in.Container != nil {
		if !sameFullContainerID(in.Container.ID, target.ContainerID) {
			return "", false, "container identity mismatch"
		}
		if !in.Container.StartedAt.IsZero() && !in.Container.StartedAt.Equal(target.StartedAt) {
			return "", false, "container start time mismatch"
		}
	}
	switch in.DockerMode {
	case model.DockerModeRootless:
		if target.CgroupID == 0 || target.NetNSInode == 0 {
			return "", false, "complete container target required"
		}
		return model.ActionElevationLocal, true, ""
	case model.DockerModeSystem:
		// Root-only cgroup/netns fields may be unreadable by an ordinary
		// TUI session; the helper resolves and pins them at scope open.
		return model.ActionElevationHelper, true, ""
	default:
		return "", false, "docker engine mode unavailable"
	}
}

func planUnmanagedRestart(in PlanInput) (bool, string) {
	p := in.Process
	if p == nil {
		return false, "process unavailable"
	}
	if ok, reason := processCurrent(p); !ok {
		return false, reason
	}
	if p.UID != in.OperatorUID {
		return false, "operator-owned process required"
	}
	if confirmedServiceOwner(p.Unit) {
		return false, "systemd service owner"
	}
	if containerMainProcess(in) {
		return false, "container main process"
	}
	return true, ""
}

func confirmedServiceOwner(u model.UnitMembership) bool {
	return u.State == model.Measured &&
		u.Source == model.UnitSourceSystemd &&
		u.Relationship == model.UnitRelationshipOwner &&
		model.ValidServiceUnitName(u.Unit) &&
		u.Manager.Valid()
}

func containerMainProcess(in PlanInput) bool {
	p, c := in.Process, in.Container
	if p == nil || c == nil {
		return false
	}
	if c.HostPID <= 0 || c.HostPID != p.ID.PID {
		return false
	}
	if p.ContainerID == "" {
		// Non-test snapshots do not always populate Process.ContainerID;
		// a valid container whose host PID matches the process still
		// identifies the container main process.
		return model.ValidContainerID(c.ID)
	}
	return sameFullContainerID(p.ContainerID, c.ID)
}

func sameFullContainerID(a, b string) bool {
	return model.ValidContainerID(a) && model.ValidContainerID(b) && strings.EqualFold(a, b)
}
