package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/action"
	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

const (
	actionUnmanagedFields = 3

	actionFieldExecutable = iota
	actionFieldDir
	actionFieldArgs
)

// ActionPhase tracks the blocking action modal, confirmation, and result
// state machine.
type ActionPhase uint8

const (
	ActionClosed ActionPhase = iota
	ActionChoose
	ActionConfigUnmanaged
	ActionConfirm
	ActionKillConfirm
	ActionRunning
	ActionResult
	ActionFailed
)

// ActionView is the pure blocking action modal and retained result state.
type ActionView struct {
	Open                bool
	Phase               ActionPhase
	TargetLabel         string
	TargetIdentity      string
	ScopeLine           string
	Plan                action.Plan
	Selected            int
	SignalIndex         int
	Field               int
	UnmanagedExecutable string
	UnmanagedDir        string
	UnmanagedArgs       string
	Request             model.ActionRequest
	Generation          uint64
	Client              *access.Client
	Result              model.ActionResult
	Error               string
	Hint                string
}

// ActionExecuteEffect requests asynchronous execution of the confirmed
// action request for the modal generation.
type ActionExecuteEffect struct {
	Generation uint64
}

func (ActionExecuteEffect) isEffect() {}

// ActionResultEvent delivers an asynchronous action result tagged with the
// action generation. Stale generations and targets are ignored.
type ActionResultEvent struct {
	Generation uint64
	Result     model.ActionResult
	Err        error
}

func (ActionResultEvent) isEvent() {}

func defaultOperatorUID() uint32 {
	return uint32(os.Geteuid())
}

func (a *App) actionSelectedProcess() (model.Process, bool) {
	if !a.selected.IsZero() {
		for _, row := range a.rows {
			if !row.context && row.proc.ID == a.selected {
				return row.proc, true
			}
		}
		if p, ok := a.processForID(a.selected); ok {
			return p, true
		}
	}
	return a.selectedProcess()
}

func (a *App) actionOperatorUID() uint32 {
	if a.operatorUID != 0 {
		return a.operatorUID
	}
	return defaultOperatorUID()
}

func actionKindLabel(kind model.ActionKind) string {
	switch kind {
	case model.ActionSignalProcess:
		return "Stop process (signal)"
	case model.ActionRestartUnit:
		return "Restart service"
	case model.ActionRestartContainer:
		return "Restart container"
	case model.ActionRestartUnmanaged:
		return "Restart unmanaged command"
	default:
		return "Unsupported action"
	}
}

func actionElevationLabel(elev model.ActionElevation, launcher access.Launcher) string {
	switch elev {
	case model.ActionElevationLocal:
		return "local elevation (operator account)"
	case model.ActionElevationHelper:
		if launcher == nil {
			return "helper elevation — helper unavailable"
		}
		return "helper elevation (fresh one-shot action scope)"
	default:
		return "elevation unavailable"
	}
}

func (a *App) selectedActionItem() (action.PlanItem, bool) {
	if a.action.Selected < 0 || a.action.Selected >= len(a.action.Plan.Items) {
		return action.PlanItem{}, false
	}
	return a.action.Plan.Items[a.action.Selected], true
}

func (a *App) selectedActionSignal(item action.PlanItem) model.SignalName {
	if len(item.Signals) == 0 {
		return ""
	}
	idx := a.action.SignalIndex
	if idx < 0 {
		idx = 0
	}
	if idx >= len(item.Signals) {
		idx = len(item.Signals) - 1
	}
	return item.Signals[idx]
}

func (a *App) actionContainerPlanInput(container model.Container) (model.ContainerTarget, string, model.DockerMode, bool) {
	scope := containerScopeForContainer(a, container)
	if scope.InitProcess.IsZero() || scope.InitProcess.Validate() != nil {
		return model.ContainerTarget{}, "", "", false
	}
	initProcess := scope.InitProcess
	target := model.ContainerTarget{
		EngineSocket: scope.EngineSocket,
		ContainerID:  scope.ContainerID,
		StartedAt:    scope.StartedAt,
		InitProcess:  &initProcess,
		CgroupID:     scope.CgroupID,
		NetNSInode:   scope.NetNSInode,
	}
	if err := target.Validate(); err != nil {
		return model.ContainerTarget{}, "", "", false
	}
	mode := a.containers.Engine.Mode
	if mode != model.DockerModeSystem && (target.CgroupID == 0 || target.NetNSInode == 0) {
		// Local and rootless container restarts must verify the complete
		// pinned target in the operator session. System Docker helper
		// elevation can resolve root-only cgroup/netns identity inside the
		// helper from privileged procfs/Docker state.
		return model.ContainerTarget{}, "", "", false
	}
	return target, scope.EngineSocket, mode, true
}

func (a *App) actionIsContainerMainProcess() bool {
	if !a.actionHasProcess || !a.actionHasContainer {
		return false
	}
	p, c := a.actionProcess, a.actionContainer
	if c.HostPID <= 0 || c.HostPID != p.ID.PID {
		return false
	}
	if p.ContainerID == "" {
		return true
	}
	pc := strings.ToLower(p.ContainerID)
	cc := strings.ToLower(c.ID)
	return pc == cc || (len(pc) >= 12 && strings.HasPrefix(cc, pc))
}

func (a *App) openActionModal() []Effect {
	// Only Processes lens and the container overlay offer lifecycle actions.
	if !a.containerOpen && a.lens != collector.ViewProcesses {
		return nil
	}
	a.resetActionTarget()
	input := action.PlanInput{OperatorUID: a.actionOperatorUID()}
	var (
		targetLabel    string
		targetIdentity string
		scopeLine      string
		targetKey      string
	)
	if a.containerOpen {
		container, ok := a.containerByID(a.containerOpenID)
		if !ok {
			a.action = ActionView{Error: "Container target unavailable — refresh and select a container first"}
			a.dirty = true
			return nil
		}
		containerCopy := container
		input.Container = &containerCopy
		a.actionContainer = containerCopy
		a.actionHasContainer = true
		a.actionContainerOverlay = true
		target, engineSocket, dockerMode, complete := a.actionContainerPlanInput(container)
		if complete {
			input.ContainerTarget = &target
			input.EngineSocket = engineSocket
			input.DockerMode = dockerMode
			a.actionContainerTarget = target
			a.actionContainerComplete = true
		}

		name := container.Name
		if name == "" {
			name = shortContainerID(container.ID)
		}
		engineSocketDisplay := a.containers.Engine.SocketPath
		if complete {
			engineSocketDisplay = engineSocket
		}
		targetLabel = fmt.Sprintf("container %s (%s)", name, shortContainerID(container.ID))
		targetIdentity = fmt.Sprintf("container %s · engine %s · started %s · host PID %d",
			container.ID, engineSocketDisplay, container.StartedAt.UTC().Format("2006-01-02 15:04:05"), container.HostPID)
		if container.CgroupID == 0 || container.NetNSInode == 0 {
			scopeLine = "container network namespace · cgroup/netns resolved by helper at scope open · fixed 10s restart grace"
		} else {
			scopeLine = fmt.Sprintf("container network namespace · cgroup %d · netns %d · fixed 10s restart grace",
				container.CgroupID, container.NetNSInode)
		}
		targetKey = "container:" + strings.ToLower(a.containerOpenID)
	} else {
		proc, ok := a.actionSelectedProcess()
		if !ok || proc.ID.IsZero() || a.selected.IsZero() {
			a.action = ActionView{Error: "No complete target selected — select a process before using x"}
			a.dirty = true
			return nil
		}
		procCopy := proc
		input.Process = &procCopy
		a.actionProcess = procCopy
		a.actionHasProcess = true
		if container, ok := a.containerForProcess(proc); ok {
			if procCopy.ContainerID == "" {
				procCopy.ContainerID = container.ID
				a.actionProcess.ContainerID = container.ID
			}
			containerCopy := container
			input.Container = &containerCopy
			a.actionContainer = containerCopy
			a.actionHasContainer = true
			target, engineSocket, dockerMode, complete := a.actionContainerPlanInput(container)
			if complete {
				input.ContainerTarget = &target
				input.EngineSocket = engineSocket
				input.DockerMode = dockerMode
				a.actionContainerTarget = target
				a.actionContainerComplete = true
			}
		}
		targetLabel = fmt.Sprintf("process PID %d %s", proc.ID.PID, displayProcName(proc))
		targetIdentity = fmt.Sprintf("process PID %d · boot %s · start %d · effective UID %d",
			proc.ID.PID, proc.ID.BootID, proc.ID.StartTicks, proc.UID)
		scopeLine = fmt.Sprintf("host PID namespace · host network namespace · operator UID %d", a.actionOperatorUID())
		targetKey = fmt.Sprintf("process:%s:%d:%d", proc.ID.BootID, proc.ID.PID, proc.ID.StartTicks)
	}
	plan := action.BuildPlan(input)
	if !a.containerOpen && a.actionHasContainer && !a.actionContainerComplete {
		plan.Unavailable = filterActionUnavailable(plan.Unavailable, model.ActionRestartContainer)
	}
	a.action = ActionView{
		Open:           true,
		Phase:          ActionChoose,
		TargetLabel:    targetLabel,
		TargetIdentity: targetIdentity,
		ScopeLine:      scopeLine,
		Plan:           plan,
		Selected:       0,
		SignalIndex:    0,
		Field:          0,
	}
	a.actionTargetKey = targetKey
	a.actionExecutionPending = false
	a.dirty = true
	return nil
}

func filterActionUnavailable(unavailable []action.UnavailableAction, kind model.ActionKind) []action.UnavailableAction {
	if len(unavailable) == 0 {
		return unavailable
	}
	out := make([]action.UnavailableAction, 0, len(unavailable))
	for _, entry := range unavailable {
		if entry.Kind == kind {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func (a *App) resetActionTarget() {
	a.actionExecutionPending = false
	a.actionTargetKey = ""
	a.actionProcess = model.Process{}
	a.actionHasProcess = false
	a.actionContainer = model.Container{}
	a.actionContainerTarget = model.ContainerTarget{}
	a.actionHasContainer = false
	a.actionContainerOverlay = false
	a.actionContainerComplete = false
}

func (a *App) actionTargetKeyNow() string {
	if a.containerOpen {
		return "container:" + strings.ToLower(a.containerOpenID)
	}
	if a.lens == collector.ViewProcesses && !a.selected.IsZero() {
		return fmt.Sprintf("process:%s:%d:%d", a.selected.BootID, a.selected.PID, a.selected.StartTicks)
	}
	return ""
}

// Action returns a defensive copy of the blocking action modal state.
func (a *App) Action() ActionView {
	v := a.action
	v.Plan.Items = make([]action.PlanItem, len(a.action.Plan.Items))
	for i, item := range a.action.Plan.Items {
		v.Plan.Items[i] = item
		v.Plan.Items[i].Signals = append([]model.SignalName(nil), item.Signals...)
	}
	v.Plan.Unavailable = append([]action.UnavailableAction(nil), a.action.Plan.Unavailable...)
	v.Request = cloneActionRequest(a.action.Request)
	return v
}

// TakeActionExecution atomically hands the pending confirmed execution to the
// watch loop. It returns false when no execution is pending.
func (a *App) TakeActionExecution() (model.ActionRequest, *access.Client, uint64, bool) {
	if !a.actionExecutionPending || !a.action.Open || a.action.Phase != ActionRunning {
		return model.ActionRequest{}, nil, 0, false
	}
	a.actionExecutionPending = false
	return cloneActionRequest(a.action.Request), a.action.Client, a.action.Generation, true
}

func cloneActionRequest(r model.ActionRequest) model.ActionRequest {
	out := r
	if r.Process != nil {
		v := *r.Process
		out.Process = &v
	}
	if r.Unit != nil {
		v := *r.Unit
		out.Unit = &v
	}
	if r.Container != nil {
		v := *r.Container
		if r.Container.InitProcess != nil {
			id := *r.Container.InitProcess
			v.InitProcess = &id
		}
		out.Container = &v
	}
	if r.Unmanaged != nil {
		v := *r.Unmanaged
		v.Args = append([]string(nil), r.Unmanaged.Args...)
		out.Unmanaged = &v
	}
	return out
}

func (a *App) resetActionView() {
	if a.action.Client != nil {
		_ = a.action.Client.Close()
	}
	a.action = ActionView{}
	a.resetActionTarget()
	a.dirty = true
}

func (a *App) closeActionResources() {
	if a.action.Client != nil {
		_ = a.action.Client.Close()
	}
	a.action = ActionView{}
	a.resetActionTarget()
}

func (a *App) closeActionModal() {
	a.resetActionView()
}

func (a *App) chooseSelectedAction() []Effect {
	item, ok := a.selectedActionItem()
	if !ok {
		a.action.Error = "No available action selected"
		a.dirty = true
		return nil
	}
	if item.Kind == model.ActionRestartUnmanaged {
		exe := ""
		if a.actionHasProcess && a.actionProcess.Exe.State == model.Measured {
			exe = a.actionProcess.Exe.Value
		}
		dir := "/"
		a.action.UnmanagedExecutable = exe
		a.action.UnmanagedDir = dir
		a.action.UnmanagedArgs = ""
		a.action.Field = actionFieldExecutable
		a.action.Request = model.ActionRequest{}
		a.action.Error = ""
		a.action.Hint = ""
		a.action.Phase = ActionConfigUnmanaged
		a.dirty = true
		return nil
	}
	req, err := a.buildActionRequest(item)
	if err != nil {
		a.action.Phase = ActionFailed
		a.action.Error = "Action unavailable — " + err.Error()
		a.action.Hint = "Refresh the view, select a complete target, and try again."
		a.dirty = true
		return nil
	}
	a.action.Request = req
	a.action.Error = ""
	a.action.Hint = ""
	a.action.Phase = ActionConfirm
	a.dirty = true
	return nil
}

func (a *App) buildActionRequest(item action.PlanItem) (model.ActionRequest, error) {
	req := model.ActionRequest{Kind: item.Kind, Elevation: item.Elevation}
	switch item.Kind {
	case model.ActionSignalProcess:
		if !a.actionHasProcess {
			return model.ActionRequest{}, errors.New("process target unavailable")
		}
		sig := a.selectedActionSignal(item)
		if sig == "" {
			return model.ActionRequest{}, errors.New("no signal selected")
		}
		target := model.ProcessTarget{
			Process: a.actionProcess.ID,
			UID:     a.actionProcess.UID,
			Signal:  sig,
		}
		req.Process = &target
	case model.ActionRestartUnit:
		if !a.actionHasProcess {
			return model.ActionRequest{}, errors.New("unit target unavailable")
		}
		target := model.UnitTarget{
			Manager:     a.actionProcess.Unit.Manager,
			Unit:        a.actionProcess.Unit.Unit,
			MainProcess: a.actionProcess.ID,
		}
		req.Unit = &target
	case model.ActionRestartContainer:
		if !a.actionHasContainer {
			return model.ActionRequest{}, errors.New("container target unavailable")
		}
		target := a.actionContainerTarget
		if target.InitProcess != nil {
			id := *target.InitProcess
			target.InitProcess = &id
		}
		req.Container = &target
	case model.ActionRestartUnmanaged:
		if !a.actionHasProcess {
			return model.ActionRequest{}, errors.New("process target unavailable")
		}
		args, err := action.ParseCommandArgs(a.action.UnmanagedArgs)
		if err != nil {
			return model.ActionRequest{}, fmt.Errorf("invalid arguments: %s", err.Error())
		}
		target := model.UnmanagedTarget{
			Original:   a.actionProcess.ID,
			UID:        a.actionProcess.UID,
			Executable: strings.TrimSpace(a.action.UnmanagedExecutable),
			Dir:        strings.TrimSpace(a.action.UnmanagedDir),
			Args:       args,
		}
		if err := target.Validate(); err != nil {
			return model.ActionRequest{}, err
		}
		req.Elevation = model.ActionElevationLocal
		req.Unmanaged = &target
	default:
		return model.ActionRequest{}, errors.New("unsupported action kind")
	}
	if err := req.Validate(); err != nil {
		return model.ActionRequest{}, err
	}
	return req, nil
}

func (a *App) handleActionKey(ev KeyEvent) []Effect {
	if ev.Key == KeyCtrlC {
		a.closeAll("quit")
		return []Effect{QuitEffect{}}
	}
	if ev.Key == KeyRune && ev.Rune == 'q' && a.action.Phase != ActionConfigUnmanaged {
		a.closeAll("quit")
		return []Effect{QuitEffect{}}
	}
	switch a.action.Phase {
	case ActionChoose:
		return a.handleActionChooseKey(ev)
	case ActionConfigUnmanaged:
		return a.handleActionConfigKey(ev)
	case ActionConfirm:
		return a.handleActionConfirmKey(ev, false)
	case ActionKillConfirm:
		return a.handleActionConfirmKey(ev, true)
	case ActionRunning:
		// Navigation and repeated confirmation are blocked while the action
		// executes; only quit keys (handled above) are accepted.
		return nil
	case ActionResult, ActionFailed:
		switch ev.Key {
		case KeyEsc:
			a.closeActionModal()
		case KeyRune:
			if ev.Rune == 'n' || ev.Rune == 'N' {
				a.closeActionModal()
			}
		}
		return nil
	default:
		if ev.Key == KeyEsc {
			a.closeActionModal()
		}
		return nil
	}
}

func (a *App) handleActionChooseKey(ev KeyEvent) []Effect {
	switch ev.Key {
	case KeyEsc:
		a.closeActionModal()
		return nil
	case KeyEnter:
		return a.chooseSelectedAction()
	case KeyUp:
		a.moveActionChoice(-1)
		return nil
	case KeyDown:
		a.moveActionChoice(1)
		return nil
	case KeyTab:
		a.moveActionChoice(1)
		return nil
	case KeyBacktab:
		a.moveActionChoice(-1)
		return nil
	case KeyLeft:
		a.cycleActionSignal(-1)
		return nil
	case KeyRight:
		a.cycleActionSignal(1)
		return nil
	case KeyRune:
		r := ev.Rune
		switch {
		case r == 'y' || r == 'Y':
			return a.chooseSelectedAction()
		case r == 'n' || r == 'N':
			a.closeActionModal()
			return nil
		case r == 'j':
			a.moveActionChoice(1)
			return nil
		case r == 'k':
			a.moveActionChoice(-1)
			return nil
		case r == 's' || r == 'S':
			a.cycleActionSignal(1)
			return nil
		case r >= '1' && r <= '9':
			a.selectActionByDigit(int(r - '0'))
			return nil
		}
	}
	return nil
}

func (a *App) moveActionChoice(delta int) {
	n := len(a.action.Plan.Items)
	if n == 0 {
		return
	}
	a.action.Selected = (a.action.Selected + delta + n) % n
	a.action.SignalIndex = 0
	a.action.Error = ""
	a.dirty = true
}

func (a *App) cycleActionSignal(delta int) {
	item, ok := a.selectedActionItem()
	if !ok || len(item.Signals) == 0 {
		return
	}
	n := len(item.Signals)
	a.action.SignalIndex = (a.action.SignalIndex + delta + n) % n
	a.action.Error = ""
	a.dirty = true
}

func (a *App) selectActionByDigit(d int) {
	items := a.action.Plan.Items
	if len(items) == 0 || d < 1 {
		return
	}
	if len(items) == 1 {
		item := items[0]
		if len(item.Signals) > 0 && d <= len(item.Signals) {
			a.action.Selected = 0
			a.action.SignalIndex = d - 1
			a.action.Error = ""
			a.dirty = true
		}
		return
	}
	if d <= len(items) {
		a.action.Selected = d - 1
		a.action.SignalIndex = 0
		a.action.Error = ""
		a.dirty = true
	}
}

func (a *App) handleActionConfigKey(ev KeyEvent) []Effect {
	switch ev.Key {
	case KeyEsc:
		a.closeActionModal()
		return nil
	case KeyTab, KeyDown, KeyRight:
		a.action.Field = (a.action.Field + 1) % actionUnmanagedFields
		a.action.Error = ""
		a.dirty = true
		return nil
	case KeyBacktab, KeyUp, KeyLeft:
		a.action.Field = (a.action.Field + actionUnmanagedFields - 1) % actionUnmanagedFields
		a.action.Error = ""
		a.dirty = true
		return nil
	case KeyBackspace, KeyDelete:
		a.editActionField("", true)
		return nil
	case KeyEnter:
		item, ok := a.selectedActionItem()
		if !ok || item.Kind != model.ActionRestartUnmanaged {
			a.action.Phase = ActionFailed
			a.action.Error = "Action unavailable — unmanaged restart is not selected"
			a.dirty = true
			return nil
		}
		req, err := a.buildActionRequest(item)
		if err != nil {
			a.action.Error = err.Error()
			a.dirty = true
			return nil
		}
		a.action.Error = ""
		a.action.Hint = ""
		a.action.Request = req
		a.action.Phase = ActionConfirm
		a.dirty = true
		return nil
	case KeyRune:
		if ev.Rune == ' ' || isInputRune(ev.Rune) {
			if !unicode.IsControl(ev.Rune) {
				a.editActionField(string(ev.Rune), false)
			}
		}
		return nil
	}
	return nil
}

const (
	maxActionExecutableBytes = 4096
	maxActionDirBytes        = 4096
	maxActionArgsBytes       = 32 << 10
)

func (a *App) editActionField(text string, eraseLast bool) {
	target := &a.action.UnmanagedArgs
	limit := maxActionArgsBytes
	switch a.action.Field {
	case actionFieldExecutable:
		target = &a.action.UnmanagedExecutable
		limit = maxActionExecutableBytes
	case actionFieldDir:
		target = &a.action.UnmanagedDir
		limit = maxActionDirBytes
	}
	if eraseLast {
		*target = removeLastRune(*target)
	} else if len(*target)+len(text) <= limit {
		*target += text
	}
	a.action.Error = ""
	a.dirty = true
}

func (a *App) handleActionConfirmKey(ev KeyEvent, killConfirm bool) []Effect {
	switch ev.Key {
	case KeyEsc:
		a.closeActionModal()
		return nil
	case KeyEnter:
		return a.confirmActionStep(killConfirm)
	case KeyRune:
		switch ev.Rune {
		case 'y', 'Y':
			return a.confirmActionStep(killConfirm)
		case 'n', 'N':
			a.closeActionModal()
			return nil
		}
	}
	return nil
}

func (a *App) confirmActionStep(killConfirm bool) []Effect {
	req := a.action.Request
	if req.Validate() != nil {
		a.failAction("Action failed — invalid action request", "Reopen the action modal and choose the target again.")
		return nil
	}
	if !killConfirm && req.Process != nil && req.Process.Signal == model.SignalKILL {
		a.action.Phase = ActionKillConfirm
		a.action.Error = ""
		a.action.Hint = ""
		a.dirty = true
		return nil
	}
	return a.executeActionRequest()
}

func (a *App) failAction(message, hint string) {
	if a.action.Client != nil {
		_ = a.action.Client.Close()
		a.action.Client = nil
	}
	a.actionExecutionPending = false
	a.action.Phase = ActionFailed
	a.action.Error = message
	a.action.Hint = hint
	a.dirty = true
}

func (a *App) executeActionRequest() []Effect {
	req := a.action.Request
	if err := req.Validate(); err != nil {
		a.failAction("Action failed — invalid action request", "Reopen the action modal and choose the target again.")
		return nil
	}
	if a.actionTargetKey == "" || a.actionTargetKey != a.actionTargetKeyNow() {
		a.failAction("Target changed — no action sent", "Reopen the action modal and confirm the current target.")
		return nil
	}
	var client *access.Client
	if req.Elevation == model.ActionElevationHelper {
		if err := req.ValidateHelper(); err != nil {
			a.failAction("Action failed — helper elevation is not allowed for this request", "Local-only unmanaged restarts and local actions never use the helper.")
			return nil
		}
		if a.launcher == nil {
			a.failAction(actionHelperUnavailableMessage, actionHelperUnavailableHint)
			return nil
		}
		requestCopy := cloneActionRequest(req)
		scope := access.ScopeRequest{Kind: access.ScopeAction, Action: &requestCopy}
		if err := scope.Validate(); err != nil {
			a.failAction("Action rejected — the pinned helper action scope is incomplete", "Refresh the view, select a complete target, and try again.")
			return nil
		}
		var suspend access.SuspendFunc
		if a.suspend != nil {
			suspend = access.SuspendFunc(a.suspend)
		}
		opened, err := a.launcher.Open(context.Background(), scope, suspend)
		if err != nil {
			msg, hint := actionErrorDetails(err)
			a.failAction(msg, hint)
			return nil
		}
		if opened == nil {
			a.failAction("Action failed — helper did not return an action session", "Verify helper installation and sudoers configuration.")
			return nil
		}
		grant, ok := opened.Grant()
		if !ok || grant.Session == "" || grant.Kind != access.ScopeAction ||
			grant.ExpiresAt.IsZero() || !grant.Allows(access.MethodActionExecute) {
			_ = opened.Close()
			a.failAction("Action failed — invalid helper action grant", "Reinstall matching process-manager and helper versions.")
			return nil
		}
		client = opened
	} else if req.Elevation != model.ActionElevationLocal {
		a.failAction("Action failed — unsupported elevation", "Reopen the action modal and try again.")
		return nil
	}

	a.actionGen++
	gen := a.actionGen
	a.action.Client = client
	a.action.Request = req
	a.action.Generation = gen
	a.action.Phase = ActionRunning
	a.action.Error = ""
	a.action.Hint = ""
	a.actionExecutionPending = true
	a.actionTargetKey = a.actionTargetKeyNow()
	a.dirty = true
	return []Effect{ActionExecuteEffect{Generation: gen}}
}

const (
	actionHelperUnavailableMessage = "Helper unavailable — install process-manager-helper and configure /etc/sudoers.d/process-manager"
	actionHelperUnavailableHint    = "Ask an administrator to install process-manager-helper and configure the no-argument sudoers rule."
)

func actionKnownRemoteErrorDetails(message string) (string, string, bool) {
	switch message {
	case "process already exited", "process exited":
		return "Action rejected — process already exited", "Refresh the view and select the current process target before retrying.", true
	case "process unavailable":
		return "Action rejected — process unavailable", "Refresh the view and select the current process target before retrying.", true
	case "process identity mismatch", "process identity changed", "process uid mismatch", "process uid unavailable":
		return "Action rejected — process identity changed", "Refresh the view and verify the pinned process identity before retrying.", true
	case "container init process mismatch", "container identity mismatch", "container start time mismatch",
		"container cgroup mismatch", "container network namespace mismatch":
		return "Action rejected — container identity changed", "Refresh the view and verify the pinned container identity before retrying.", true
	case "container is not running":
		return "Action rejected — container is not running", "Refresh the view, select a running container target, and confirm again.", true
	case "container inspect incomplete", "container unavailable", "container engine unavailable":
		return "Action unavailable — container unavailable", "Verify Docker engine access, refresh the view, and retry.", true
	case "container cgroup unavailable", "container network namespace unavailable":
		return "Action unavailable — container identity unavailable", "Verify helper procfs/Docker access to the container identity, then retry.", true
	case "engine socket identity changed":
		return "Action rejected — engine socket identity changed", "Verify the Docker engine socket, refresh the view, and confirm again.", true
	case "engine socket must not be a symlink", "engine socket is not a unix socket", "engine socket unavailable":
		return "Action unavailable — engine socket unavailable", "Verify the configured local Docker Unix socket and retry.", true
	case "engine socket permission denied", "engine permission denied":
		return "Action denied — engine socket permission denied", "Verify Docker socket permissions or use an authorized helper session.", true
	case "unit mismatch", "main process mismatch":
		return "Action rejected — service identity changed", "Refresh the view and verify the pinned service target before retrying.", true
	case "unit permission denied":
		return "Action denied — service permission denied", "Verify service permissions or use an authorized helper session.", true
	case "unit service unavailable", "unit unavailable", "unit verification failed", "unit verification unavailable":
		return "Action unavailable — service unavailable", "Verify systemd service access, refresh the view, and retry.", true
	}
	return "", "", false
}

func actionErrorDetails(err error) (message, hint string) {
	if err == nil {
		return "", ""
	}
	code := access.ErrorCode(err)
	if code == access.CodeOutOfScope || code == access.CodeUnavailable || code == access.CodeInvalidParams {
		var remote *access.RemoteError
		if errors.As(err, &remote) {
			if knownMessage, knownHint, ok := actionKnownRemoteErrorDetails(remote.Message); ok {
				return knownMessage, knownHint
			}
		}
	}
	switch code {
	case access.CodeHelperUnavailable:
		return actionHelperUnavailableMessage, actionHelperUnavailableHint
	case access.CodeAccessDenied:
		return "Authorization denied — check sudo access and retry", "Run sudo -v in a terminal or ask an administrator to grant sudo access."
	case access.CodeOutOfScope:
		return "Action denied — target scope is no longer valid", "Refresh the view and verify the target identity before retrying."
	case access.CodeUnavailable:
		return "Action unavailable — required service or permission unavailable", "Verify the target service/engine and permissions, then retry."
	case access.CodeCanceled:
		return "Action incomplete — cancelled", "Check the target state before retrying."
	case access.CodeSessionClosed:
		return "Action incomplete — helper action session closed", "Verify the target state before retrying; action scopes are one-shot."
	case access.CodeSessionExpired:
		return "Action expired — helper action session expired", "Reopen the action modal and confirm the pinned target again."
	case access.CodeHelperClosed:
		return "Action incomplete — helper closed before returning a result", "Check the target state and refresh before retrying."
	case access.CodeProtocolVersion:
		return "Helper protocol mismatch — reinstall matching process-manager and helper packages", "Install matching process-manager and process-manager-helper versions."
	case access.CodeInvalidParams:
		return "Action rejected — invalid action request", "Refresh the view, select a complete target, and try again."
	case access.CodeInvalidResponse:
		return "Action failed — invalid helper response", "Reinstall matching process-manager and helper versions."
	case access.CodeRequestTooLarge:
		return "Action rejected — action request too large", "Reduce the operator command arguments or select a different target."
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "Action incomplete — cancelled or timed out", "Check the target state before retrying."
	}
	return "Action failed — execution error", "Refresh the view and verify the target state before retrying."
}

// ApplyActionResult applies a generation-tagged async result. Stale
// generations or targets are ignored without closing or refreshing the
// current view.
func (a *App) ApplyActionResult(ev ActionResultEvent) []Effect {
	if !a.action.Open || a.action.Phase != ActionRunning {
		return nil
	}
	if ev.Generation == 0 || ev.Generation != a.action.Generation {
		return nil
	}
	if a.actionTargetKey == "" || a.actionTargetKey != a.actionTargetKeyNow() {
		if a.action.Client != nil {
			_ = a.action.Client.Close()
			a.action.Client = nil
		}
		a.actionExecutionPending = false
		a.action.Result = model.ActionResult{}
		a.action.Phase = ActionFailed
		a.action.Error = "Action result stale — target changed before the result arrived"
		a.action.Hint = "Refresh the view, select the current target, and confirm again if needed."
		a.dirty = true
		return nil
	}
	if a.action.Client != nil {
		_ = a.action.Client.Close()
		a.action.Client = nil
	}
	a.actionExecutionPending = false
	if ev.Err != nil {
		msg, hint := actionErrorDetails(ev.Err)
		a.action.Phase = ActionFailed
		a.action.Result = model.ActionResult{}
		a.action.Error = msg
		a.action.Hint = hint
		a.dirty = true
		return a.actionRefreshEffects()
	}
	if err := ev.Result.Validate(); err != nil {
		a.action.Phase = ActionFailed
		a.action.Result = model.ActionResult{}
		a.action.Error = "Action failed — invalid typed result"
		a.action.Hint = "Refresh the view and verify the target state before retrying."
		a.dirty = true
		return nil
	}
	a.action.Result = ev.Result
	a.action.Error = ""
	a.action.Hint = ""
	a.action.Phase = ActionResult
	a.dirty = true
	return a.actionRefreshEffects()
}

func (a *App) actionRefreshEffects() []Effect {
	effects := []Effect{RefreshEffect{Scope: collector.ScopeList}}
	if a.lens == collector.ViewProcesses && !a.selected.IsZero() {
		effects = append(effects, RefreshEffect{Scope: collector.ScopeDetail})
	}
	effects = append(effects,
		RefreshEffect{Scope: collector.ScopeSockets},
		RefreshEffect{Scope: collector.ScopeContainer},
	)
	return effects
}

func (a *App) actionOriginalProcessID() (model.ProcessID, bool) {
	req := a.action.Request
	switch {
	case req.Process != nil:
		return req.Process.Process, true
	case req.Unit != nil:
		return req.Unit.MainProcess, true
	case req.Container != nil && req.Container.InitProcess != nil:
		return *req.Container.InitProcess, true
	case req.Unmanaged != nil:
		return req.Unmanaged.Original, true
	}
	return model.ProcessID{}, false
}

func actionFailureResult(kind model.ActionKind, state model.DataState, reason string, now time.Time) model.ActionResult {
	if !kind.Valid() {
		kind = model.ActionSignalProcess
	}
	if !state.Valid() {
		state = model.Unavailable
	}
	if now.IsZero() {
		now = time.Now()
	}
	return model.ActionResult{
		Kind:       kind,
		State:      state,
		Reason:     reason,
		ObservedAt: now,
		Presence: model.ProcessPresence{
			State:      model.Incomplete,
			Reason:     "not observed",
			ObservedAt: now,
		},
	}
}
