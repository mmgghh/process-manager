package tui

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/model"
)

func (a *App) renderAction(dst *Surface) {
	w, h := dst.Size()
	if w <= 0 || h <= 0 {
		return
	}
	theme := a.theme
	dst.Clear(theme.Text)
	line := 0
	draw := func(text string, style Style, maxLines int) {
		if line >= h-1 {
			return
		}
		remaining := h - 1 - line
		if maxLines > remaining {
			maxLines = remaining
		}
		used := drawWrapped(dst, 0, line, w, maxLines, text, style)
		if used < 1 {
			used = 1
		}
		line += used
	}

	drawTarget := func() {
		draw(" Target: "+a.action.TargetLabel, theme.Text, 2)
		draw(" Identity: "+a.action.TargetIdentity, theme.Muted, 2)
		draw(" Scope: "+a.action.ScopeLine, theme.Muted, 2)
	}
	drawWarnings := func() {
		for _, warning := range a.actionWarnings() {
			draw(" Warning: "+warning, theme.Warning, 3)
		}
	}

	footer := " Esc close · q quit"
	switch a.action.Phase {
	case ActionChoose:
		draw(" Action · confirmed stop/restart", theme.Accent, 2)
		drawTarget()
		draw(" Actions:", theme.Label, 1)
		if len(a.action.Plan.Items) == 0 {
			draw("  No actions available for this target", theme.Warning, 2)
		}
		for i, item := range a.action.Plan.Items {
			prefix := "   "
			style := theme.Text
			if i == a.action.Selected {
				prefix = " > "
				style = theme.Selected
			}
			lineText := fmt.Sprintf("%s%d. %s · %s", prefix, i+1, actionKindLabel(item.Kind), actionElevationLabel(item.Elevation, a.launcher))
			if item.Kind == model.ActionSignalProcess && len(item.Signals) > 0 {
				lineText += " · signal " + string(a.selectedActionSignal(item))
			}
			if item.Kind == model.ActionRestartUnit && a.actionHasProcess {
				lineText += fmt.Sprintf(" · unit %s (%s manager)", a.actionProcess.Unit.Unit, a.actionProcess.Unit.Manager)
			}
			if item.Kind == model.ActionRestartContainer && a.actionContainerOverlay {
				name := a.actionContainer.Name
				if name == "" {
					name = shortContainerID(a.actionContainer.ID)
				}
				lineText += fmt.Sprintf(" · container %s (%s)", name, shortContainerID(a.actionContainer.ID))
			}
			draw(lineText, style, 2)
		}
		if item, ok := a.selectedActionItem(); ok && len(item.Signals) > 0 {
			parts := make([]string, 0, len(item.Signals))
			for i, signal := range item.Signals {
				label := string(signal)
				if i == a.action.SignalIndex {
					label = "[" + label + "]"
				}
				parts = append(parts, label)
			}
			digitHint := ""
			if len(a.action.Plan.Items) == 1 {
				digitHint = fmt.Sprintf(", or 1-%d", len(item.Signals))
			}
			draw(fmt.Sprintf(" Signals: %s (Left/Right or s%s select; default TERM; KILL requires a second confirmation)",
				strings.Join(parts, " "), digitHint), theme.Label, 3)
		}
		if len(a.action.Plan.Unavailable) > 0 {
			draw(" Unavailable:", theme.Label, 1)
			for _, unavailable := range a.action.Plan.Unavailable {
				draw("   "+actionKindLabel(unavailable.Kind)+" — "+unavailable.Reason, theme.Muted, 2)
			}
		}
		drawWarnings()
		if a.action.Error != "" {
			draw(" Error: "+a.action.Error, theme.Warning, 3)
		}
		if a.action.Hint != "" {
			draw(" Next step: "+a.action.Hint, theme.Muted, 2)
		}
		footer = " Enter choose · Tab/arrows select · Left/Right signal · Esc cancel · q quit"

	case ActionConfigUnmanaged:
		draw(" Action · configure unmanaged restart (local elevation, no shell)", theme.Accent, 2)
		drawTarget()
		fieldStyle := func(field int) Style {
			if a.action.Field == field {
				return theme.Accent
			}
			return theme.Text
		}
		marker := func(field int) string {
			if a.action.Field == field {
				return " > "
			}
			return "   "
		}
		cursor := func(field int) string {
			if a.action.Field == field {
				return "_"
			}
			return ""
		}
		draw(" Command fields (Tab/arrows select field; type to edit; Backspace/Delete erase):", theme.Label, 2)
		draw(marker(actionFieldExecutable)+"Executable: "+a.action.UnmanagedExecutable+cursor(actionFieldExecutable), fieldStyle(actionFieldExecutable), 3)
		draw(marker(actionFieldDir)+"Working directory: "+a.action.UnmanagedDir+cursor(actionFieldDir), fieldStyle(actionFieldDir), 3)
		draw(marker(actionFieldArgs)+"Arguments: "+a.action.UnmanagedArgs+cursor(actionFieldArgs), fieldStyle(actionFieldArgs), 4)
		draw(" Arguments are parsed without a shell: quotes and backslash escapes are literal data;", theme.Muted, 2)
		draw(" unquoted pipes, redirection, globbing, and command substitution are rejected.", theme.Muted, 2)
		draw(" The replacement runs as the operator account with the operator environment; it is", theme.Muted, 2)
		draw(" started only after the original process is confirmed exited. No automatic retries.", theme.Muted, 2)
		drawWarnings()
		if a.action.Error != "" {
			draw(" Error: "+a.action.Error, theme.Warning, 3)
		}
		footer = " Tab/arrows field · type edit · Backspace/Delete erase · Enter review · Esc cancel · Ctrl-C quit"

	case ActionConfirm:
		draw(" Action confirmation · "+actionRequestKindLabel(a.action.Request)+" · "+actionRequestElevationLabel(a.action.Request, a.launcher), theme.Accent, 2)
		drawTarget()
		draw(" Request: "+actionRequestSummary(a.action.Request), theme.Text, 3)
		if a.action.Request.Process != nil && a.action.Request.Process.Signal == model.SignalKILL {
			draw(" Warning: SIGKILL cannot be caught; a second explicit confirmation is required.", theme.Warning, 2)
		}
		drawWarnings()
		if a.action.Error != "" {
			draw(" Error: "+a.action.Error, theme.Warning, 3)
		}
		if a.action.Hint != "" {
			draw(" Next step: "+a.action.Hint, theme.Muted, 2)
		}
		footer = " Enter/y confirm · Esc/n cancel · q quit"

	case ActionKillConfirm:
		draw(" Action confirmation · SIGKILL second confirmation", theme.Warning, 2)
		drawTarget()
		draw(" Request: "+actionRequestSummary(a.action.Request), theme.Text, 3)
		draw(" Warning: SIGKILL cannot be caught and kills the pinned process immediately; this is the second explicit confirmation.", theme.Warning, 3)
		drawWarnings()
		if a.action.Error != "" {
			draw(" Error: "+a.action.Error, theme.Warning, 3)
		}
		footer = " Enter/y second confirm SIGKILL · Esc/n cancel · q quit"

	case ActionRunning:
		draw(" Action running · "+actionRequestKindLabel(a.action.Request)+" · "+actionRequestElevationLabel(a.action.Request, a.launcher), theme.Accent, 2)
		drawTarget()
		draw(" Request: "+actionRequestSummary(a.action.Request), theme.Text, 3)
		draw(" Waiting for typed result... Navigation is blocked until the action finishes.", theme.Label, 2)
		if a.action.Request.Elevation == model.ActionElevationHelper {
			draw(" Helper action scope is one-shot; the helper connection closes when the result arrives.", theme.Muted, 2)
		}
		footer = " q quit"

	case ActionResult:
		draw(" Action result · "+actionKindLabel(a.action.Result.Kind), theme.Accent, 2)
		drawTarget()
		a.renderActionOutcome(draw, theme)
		footer = " Esc close · q quit"

	case ActionFailed:
		draw(" Action failed", theme.Warning, 2)
		drawTarget()
		if a.action.Error != "" {
			draw(" Error: "+a.action.Error, theme.Warning, 3)
		}
		if a.action.Hint != "" {
			draw(" Next step: "+a.action.Hint, theme.Muted, 3)
		}
		footer = " Esc close · q quit"

	default:
		draw(" Action closed", theme.Muted, 1)
	}

	if line < h-1 {
		dst.Fill(0, h-1, w, 1, " ", theme.Muted)
	}
	dst.PutText(0, h-1, w, footer, theme.Muted)
}

func (a *App) actionWarningTarget() (model.ActionKind, model.ActionElevation) {
	switch a.action.Phase {
	case ActionChoose:
		if item, ok := a.selectedActionItem(); ok {
			return item.Kind, item.Elevation
		}
		return "", ""
	case ActionConfigUnmanaged:
		return model.ActionRestartUnmanaged, model.ActionElevationLocal
	case ActionConfirm, ActionKillConfirm, ActionRunning, ActionResult, ActionFailed:
		return a.action.Request.Kind, a.action.Request.Elevation
	default:
		return "", ""
	}
}

func (a *App) actionWarnings() []string {
	kind, elevation := a.actionWarningTarget()
	var warnings []string
	if a.actionIsContainerMainProcess() && (kind == model.ActionSignalProcess || kind == model.ActionRestartUnmanaged) {
		warnings = append(warnings,
			"container main process — stopping or restarting it affects all processes in the container/PID namespace.")
	}
	if a.actionHasContainer && kind == model.ActionRestartContainer &&
		(a.actionContainerOverlay || a.actionContainerComplete) {
		warnings = append(warnings,
			"Container restart stops all processes in the container; fixed 10s grace (Docker restart t=10).")
	}
	if elevation == model.ActionElevationHelper {
		if a.launcher == nil {
			warnings = append(warnings,
				"helper unavailable — install process-manager-helper and configure /etc/sudoers.d/process-manager; no elevated mutation can run.")
		} else {
			warnings = append(warnings,
				"helper elevation runs exactly one action through a fresh one-shot action scope and is never retried automatically.")
		}
	}
	if a.actionHasProcess && kind == model.ActionRestartUnmanaged {
		warnings = append(warnings,
			"unmanaged restart depends on operator-provided executable, directory, and parsed arguments; it never invokes a shell or escalates to the helper.")
	}
	return warnings
}

func actionRequestKindLabel(req model.ActionRequest) string {
	if req.Kind == "" {
		return "action"
	}
	return actionKindLabel(req.Kind)
}

func actionRequestElevationLabel(req model.ActionRequest, launcher access.Launcher) string {
	switch req.Elevation {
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

func actionRequestSummary(req model.ActionRequest) string {
	switch {
	case req.Process != nil:
		return fmt.Sprintf("signal %s to PID %d (effective UID %d) · boot %s · start %d",
			req.Process.Signal, req.Process.Process.PID, req.Process.UID,
			shortBootID(req.Process.Process.BootID), req.Process.Process.StartTicks)
	case req.Unit != nil:
		return fmt.Sprintf("restart unit %s (%s manager) · main PID %d · start %d",
			req.Unit.Unit, req.Unit.Manager, req.Unit.MainProcess.PID, req.Unit.MainProcess.StartTicks)
	case req.Container != nil:
		return fmt.Sprintf("restart container %s · engine %s · cgroup %d · netns %d",
			shortContainerID(req.Container.ContainerID), req.Container.EngineSocket,
			req.Container.CgroupID, req.Container.NetNSInode)
	case req.Unmanaged != nil:
		return fmt.Sprintf("unmanaged restart of PID %d · executable %s · dir %s · args: %s",
			req.Unmanaged.Original.PID, req.Unmanaged.Executable, req.Unmanaged.Dir, actionArgsDisplay(req.Unmanaged.Args))
	}
	return "no request"
}

func actionArgsDisplay(args []string) string {
	if len(args) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "" {
			parts = append(parts, "''")
			continue
		}
		needsQuote := false
		for _, r := range arg {
			if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\'' || r == '"' || r == '\\' {
				needsQuote = true
				break
			}
		}
		if needsQuote {
			parts = append(parts, strconv.Quote(arg))
		} else {
			parts = append(parts, arg)
		}
	}
	return strings.Join(parts, " ")
}

func (a *App) renderActionOutcome(draw func(string, Style, int), theme Theme) {
	r := a.action.Result
	state := actionStateLabel(r.State, r.Reason)
	accepted := "no"
	if r.Accepted {
		accepted = "yes"
	}
	sent := "no"
	if r.Sent {
		sent = "yes"
	}
	started := "no"
	if r.Started {
		started = "yes"
	}
	if r.Accepted && r.State == model.Measured {
		style := theme.Label
		if r.Presence.State == model.Measured && r.Presence.Present != nil {
			style = theme.Warning
		}
		if started == "yes" {
			draw(fmt.Sprintf(" Accepted: yes · sent: %s · state: %s · started: %s", sent, state, started), style, 2)
		} else {
			draw(fmt.Sprintf(" Accepted: yes · sent: %s · state: %s", sent, state), style, 2)
		}
	} else {
		draw(fmt.Sprintf(" Typed failure: %s · accepted: %s · sent: %s · started: %s", state, accepted, sent, started), theme.Warning, 3)
	}
	if r.Reason != "" {
		draw(" Reason: "+r.Reason, theme.Text, 2)
	}
	p := r.Presence
	switch {
	case p.State == model.Measured && p.Present == nil:
		draw(" Original process: exited (confirmed absent)", theme.Text, 2)
	case p.State == model.Measured && p.Present != nil:
		original, known := a.actionOriginalProcessID()
		switch {
		case known && p.Present.Equal(original):
			draw(fmt.Sprintf(" Original process: still present (PID %d) — successor not observed", p.Present.PID), theme.Warning, 2)
		case known:
			draw(fmt.Sprintf(" Original process: exited; successor observed (PID %d · boot %s · start %d)",
				p.Present.PID, p.Present.BootID, p.Present.StartTicks), theme.Warning, 2)
		default:
			draw(fmt.Sprintf(" Original process: still present (PID %d)", p.Present.PID), theme.Text, 2)
		}
	case p.State == model.Measured:
		draw(" Original process: not observed", theme.Warning, 1)
	default:
		label := AbsentLabel(p.State, p.Reason)
		if label == "" {
			label = "incomplete"
		}
		draw(" Original process presence: "+label, theme.Warning, 2)
	}
	if isRestartActionKind(r.Kind) {
		switch {
		case r.Replacement != nil:
			line := fmt.Sprintf(" Replacement observed: PID %d · boot %s · start %d",
				r.Replacement.PID, r.Replacement.BootID, r.Replacement.StartTicks)
			if !r.ReplacementStartedAt.IsZero() {
				line += " · started " + r.ReplacementStartedAt.UTC().Format("2006-01-02 15:04:05 UTC")
			}
			draw(line, theme.Label, 2)
		case r.Started:
			line := " Replacement: started · identity unavailable"
			if r.Reason != "" {
				line += " (" + r.Reason + ")"
			}
			draw(line, theme.Warning, 2)
		case r.Kind == model.ActionRestartUnmanaged:
			draw(" Replacement not started", theme.Warning, 2)
		case r.Accepted:
			line := " Replacement not observed"
			if r.Reason != "" {
				line += " (" + r.Reason + ")"
			}
			draw(line, theme.Warning, 2)
		default:
			line := " Replacement not started"
			if r.Reason != "" {
				line += " (" + r.Reason + ")"
			}
			draw(line, theme.Warning, 2)
		}
	}
	if !r.ObservedAt.IsZero() {
		draw(" Observed at: "+r.ObservedAt.UTC().Format("2006-01-02 15:04:05 UTC"), theme.Muted, 1)
	}
}

func isRestartActionKind(kind model.ActionKind) bool {
	switch kind {
	case model.ActionRestartUnit, model.ActionRestartContainer, model.ActionRestartUnmanaged:
		return true
	default:
		return false
	}
}

func actionStateLabel(state model.DataState, reason string) string {
	switch state {
	case model.Measured:
		return "measured"
	case model.Waiting:
		return "waiting"
	case model.Stale:
		return "stale"
	case model.Denied:
		return "denied"
	case model.Unavailable:
		return "unavailable"
	case model.Exited:
		return "exited"
	case model.Incomplete:
		if strings.Contains(strings.ToLower(reason), "missing") {
			return "missing"
		}
		return "incomplete"
	default:
		return "unknown"
	}
}
