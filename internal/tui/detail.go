package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

func (a *App) renderDetails(dst *Surface, x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	if a.selected.IsZero() {
		dst.PutText(x, y, w, " No process selected", a.theme.Muted)
		return
	}
	proc, hasProc := a.selectedProcess()
	if !hasProc {
		dst.PutText(x, y, w, " Selected process data unavailable", a.theme.Muted)
		return
	}
	title := fmt.Sprintf(" Details · %d %s", proc.ID.PID, displayProcName(proc))
	if c := a.containerLabelForProcess(proc); c != "" {
		title += " · " + c
	}
	segs := []segment{{title, a.theme.Accent}}
	if proc.Unit.State == model.Measured && proc.Unit.Unit != "" {
		segs = append(segs, segment{" · " + proc.Unit.Unit, a.theme.Label})
	}
	putSegments(dst, x, y, w, segs)
	if h <= 1 {
		return
	}
	tabs := []string{"Overview", "Threads", "Sockets", "Docker", "Proxy"}
	cx := x
	for i, name := range tabs {
		if i > 0 {
			n := processSegmentInto(dst, cx, y+1, w-(cx-x), []segment{{" ", a.theme.Text}})
			cx += n
			if cx-x >= w {
				break
			}
		}
		style := a.theme.Muted
		label := name
		if i == a.detailTab {
			style = a.theme.Accent
			if a.focus == focusDetail {
				style = a.theme.Selected
			}
			label = "[" + name + "]"
		}
		n := processSegmentInto(dst, cx, y+1, w-(cx-x), []segment{{label, style}})
		cx += n
		if cx-x >= w {
			break
		}
	}
	if h <= 2 {
		return
	}
	contentY := y + 2
	contentH := h - 2
	switch a.detailTab {
	case detailTabThreads:
		a.renderThreadsTab(dst, x, contentY, w, contentH, proc)
	case detailTabSockets:
		a.clampDetailSocketIndex()
		// Rebuild the process socket rows after clamping so render includes
		// selection and shared owner labels deterministically.
		a.renderSocketsTab(dst, x, contentY, w, contentH, proc)
	case detailTabDocker:
		a.renderDockerTab(dst, x, contentY, w, contentH, proc)
	case detailTabProxy:
		a.renderProxyTab(dst, x, contentY, w, contentH, proc)
	default:
		a.renderOverviewTab(dst, x, contentY, w, contentH, proc)
	}
}

func processSegmentInto(s *Surface, x, y, limit int, segs []segment) int {
	if limit <= 0 {
		return 0
	}
	used := 0
	for _, seg := range segs {
		if seg.text == "" || used >= limit {
			continue
		}
		n := s.PutText(x+used, y, limit-used, seg.text, seg.style)
		used += n
	}
	return used
}

func (a *App) selectedProcess() (model.Process, bool) {
	if a.hasCached && a.cachedSelected.ID == a.selected {
		proc := a.cachedSelected
		if a.detailLoaded && a.detailID == a.selected && a.detail.Process.ID == a.selected {
			detailProc := a.detail.Process
			if detailProc.Name != "" || detailProc.State != "" || detailProc.Exe.State == model.Measured {
				// Detail updates may carry fresher on-demand fields; keep the
				// exited marker from the snapshot when the process has ended.
				if proc.RowState == model.Exited {
					if detailProc.RowState != model.Exited {
						detailProc.RowState = model.Exited
					}
					if detailProc.Reason == "" && proc.Reason != "" {
						detailProc.Reason = proc.Reason
					}
				}
				return detailProc, true
			}
		}
		return proc, true
	}
	if a.detailLoaded && a.detailID == a.selected {
		return a.detail.Process, true
	}
	for _, r := range a.rows {
		if r.proc.ID == a.selected {
			return r.proc, true
		}
	}
	return model.Process{}, false
}

func displayProcName(p model.Process) string {
	if p.Name != "" {
		return p.Name
	}
	if p.Exe.State == model.Measured && p.Exe.Value != "" {
		return p.Exe.Value
	}
	return "?"
}

func (a *App) renderOverviewTab(dst *Surface, x, y, w, h int, proc model.Process) {
	theme := a.theme
	detail, haveDetail := a.effectiveDetail()
	line := 0
	draw := func(text string, style Style, maxLines int) {
		if line >= h {
			return
		}
		remaining := h - line
		if maxLines > remaining {
			maxLines = remaining
		}
		used := drawWrapped(dst, x, y+line, w, maxLines, text, style)
		if used < 1 {
			used = 1
		}
		line += used
	}

	stateText := " State " + proc.State.String()
	if proc.RowState != model.Measured {
		label := AbsentLabel(proc.RowState, proc.Reason)
		if label != "" {
			stateText += " · " + label
		}
	}
	if haveDetail && detail.State != model.Measured {
		label := AbsentLabel(detail.State, detail.Reason)
		if open := strings.Index(label, " ("); open > 0 && strings.HasSuffix(label, ")") {
			label = label[:open] + ": " + label[open+2:len(label)-1]
		}
		if label != "" {
			stateText += " · " + label
		}
	}
	stateStyle := theme.Text
	if proc.RowState == model.Exited || proc.RowState == model.Denied || (haveDetail && detail.State == model.Denied) {
		stateStyle = theme.Warning
	}
	draw(stateText, stateStyle, 2)
	if a.launcher != nil {
		if a.SessionActive() {
			draw(" "+a.sessionBadge(), theme.Label, 2)
		} else if a.sessionReason != "" {
			draw(" Restricted — press a ("+a.sessionReason+")", theme.Warning, 2)
		} else {
			draw(" Restricted — press a · helper approval needed for restricted details, threads, sockets, proxy, and container data", theme.Warning, 2)
		}
	}

	// RSS
	rssText := " RSS "
	if proc.RSS.State == model.Measured {
		rssText += FormatBytes(proc.RSS.Value)
	} else {
		rssText += AbsentLabel(proc.RSS.State, proc.RSS.Reason)
	}
	// PSS
	var pssText string
	if haveDetail {
		if detail.PSS.State == model.Measured {
			pssText = " PSS " + FormatBytes(detail.PSS.Value)
		} else {
			pssText = " PSS " + AbsentLabel(detail.PSS.State, detail.PSS.Reason)
		}
	} else if a.detailLoaded && a.detailID == a.selected {
		if a.detail.PSS.State == model.Measured {
			pssText = " PSS " + FormatBytes(a.detail.PSS.Value)
		} else {
			pssText = " PSS " + AbsentLabel(a.detail.PSS.State, a.detail.PSS.Reason)
		}
	} else {
		pssText = " PSS loading..."
	}
	draw(rssText+" ·"+pssText, theme.Text, 2)

	swapText := " Swap "
	if proc.Swap.State == model.Measured {
		swapText += FormatBytes(proc.Swap.Value)
	} else {
		swapText += AbsentLabel(proc.Swap.State, proc.Swap.Reason)
	}
	pssSwapText := " PSSSwap loading..."
	smapsText := " SmapsSwap loading..."
	if haveDetail {
		if detail.PSSSwap.State == model.Measured {
			pssSwapText = " PSSSwap " + FormatBytes(detail.PSSSwap.Value)
		} else {
			pssSwapText = " PSSSwap " + AbsentLabel(detail.PSSSwap.State, detail.PSSSwap.Reason)
		}
		if detail.SmapsSwap.State == model.Measured {
			smapsText = " SmapsSwap " + FormatBytes(detail.SmapsSwap.Value)
		} else {
			smapsText = " SmapsSwap " + AbsentLabel(detail.SmapsSwap.State, detail.SmapsSwap.Reason)
		}
	} else if a.detailLoaded && a.detailID == a.selected {
		if a.detail.PSSSwap.State == model.Measured {
			pssSwapText = " PSSSwap " + FormatBytes(a.detail.PSSSwap.Value)
		} else {
			pssSwapText = " PSSSwap " + AbsentLabel(a.detail.PSSSwap.State, a.detail.PSSSwap.Reason)
		}
		if a.detail.SmapsSwap.State == model.Measured {
			smapsText = " SmapsSwap " + FormatBytes(a.detail.SmapsSwap.Value)
		} else {
			smapsText = " SmapsSwap " + AbsentLabel(a.detail.SmapsSwap.State, a.detail.SmapsSwap.Reason)
		}
	}
	draw(swapText+" ·"+pssSwapText+" ·"+smapsText, theme.Text, 3)

	threadsText := " Threads "
	if proc.Threads.State == model.Measured {
		threadsText += fmt.Sprintf("%d", proc.Threads.Value)
	} else {
		threadsText += AbsentLabel(proc.Threads.State, proc.Threads.Reason)
	}
	draw(threadsText, theme.Text, 1)

	userText := userDisplay(proc)
	started := "-"
	if !proc.StartTime.IsZero() {
		started = proc.StartTime.UTC().Format("2006-01-02 15:04")
	}
	uptime := "-"
	if proc.Uptime > 0 {
		uptime = FormatUptime(proc.Uptime)
	}
	identity := fmt.Sprintf(" PID %d · PPID %d · user %s · started %s · uptime %s",
		proc.ID.PID, proc.PPID, userText, started, uptime)
	draw(identity, theme.Text, 2)

	exeText := " Executable "
	if proc.Exe.State == model.Measured {
		exeText += proc.Exe.Value
	} else {
		exeText += AbsentLabel(proc.Exe.State, proc.Exe.Reason)
	}
	draw(exeText, theme.Text, 2)

	if a.argvVisible {
		argsText := " Arguments "
		if proc.Args.State == model.Measured || len(proc.Args.Value) > 0 {
			argsText += strings.Join(proc.Args.Value, " ")
			if proc.Args.State != model.Measured && proc.Args.State != model.Incomplete {
				if label := AbsentLabel(proc.Args.State, proc.Args.Reason); label != "" {
					argsText += " [" + label + "]"
				}
			}
		} else {
			argsText += AbsentLabel(proc.Args.State, proc.Args.Reason)
		}
		draw(argsText, theme.Text, 4)
	} else {
		draw(" Arguments hidden — press v to reveal (may contain secrets)", theme.Muted, 2)
	}

	unitText := " Unit "
	if proc.Unit.State == model.Measured && proc.Unit.Unit != "" {
		unitText += proc.Unit.Unit
		if proc.Unit.Relationship == model.UnitRelationshipOwner {
			unitText += " (service owner)"
		} else if proc.Unit.Relationship == model.UnitRelationshipMember {
			unitText += " (membership)"
		}
		if proc.Unit.Reason != "" {
			unitText += " — " + proc.Unit.Reason
		}
	} else if proc.Unit.State != model.Measured {
		unitText += AbsentLabel(proc.Unit.State, proc.Unit.Reason)
	} else {
		unitText += "-"
	}
	draw(unitText, theme.Text, 2)

	if matched, ok := a.containerForProcess(proc); ok {
		hostPID := matched.HostPID
		if hostPID == 0 {
			hostPID = proc.ID.PID
		}
		containerPID := proc.ContainerPID
		if containerPID == 0 {
			containerPID = matched.ContainerPID
		}
		line := fmt.Sprintf(" Container %s (%s) · host PID %d", matched.Name, shortContainerID(matched.ID), hostPID)
		if containerPID > 0 {
			line += fmt.Sprintf(" · container PID %d", containerPID)
		} else {
			line += " · container PID unavailable"
		}
		if !containerIsRunning(matched) {
			line += " · stopped"
		}
		draw(line, theme.Label, 2)
	} else if proc.ContainerPID > 0 || proc.ContainerID != "" {
		container := fmt.Sprintf(" Container host PID %d", proc.ID.PID)
		if proc.ContainerPID > 0 {
			container += fmt.Sprintf(" · container PID %d", proc.ContainerPID)
		}
		if proc.ContainerID != "" {
			container += " · " + proc.ContainerID
		}
		draw(container, theme.Label, 2)
	}

	if field := a.selectedMatchField(); field != "" {
		draw(" Search match: "+field, theme.Label, 1)
	}
	if proc.Reason != "" && proc.RowState != model.Exited {
		draw(" Status: "+proc.Reason, theme.Muted, 2)
	}
}

func userDisplay(p model.Process) string {
	if p.UserInfo.State != model.Measured {
		return AbsentLabel(p.UserInfo.State, p.UserInfo.Reason)
	}
	if p.UserInfo.Value != "" {
		return p.UserInfo.Value
	}
	if p.User != "" {
		return p.User
	}
	if p.UIDInfo.State == model.Measured {
		return fmt.Sprintf("%d", p.UIDInfo.Value)
	}
	return "-"
}

func drawWrapped(dst *Surface, x, y, w, maxLines int, text string, style Style) int {
	if w <= 0 || maxLines <= 0 {
		return 0
	}
	if text == "" {
		return 1
	}
	clean := SanitizeDisplay(text, w*maxLines)
	if clean == "" {
		return 1
	}
	lines := splitDisplayLines(clean, w, maxLines)
	used := len(lines)
	if used == 0 {
		return 1
	}
	for i, line := range lines {
		dst.PutText(x, y+i, w, line, style)
	}
	return used
}

func splitDisplayLines(clean string, width, maxLines int) []string {
	words := strings.Fields(clean)
	if len(words) == 0 {
		return []string{""}
	}
	var lines []string
	cur := ""
	curW := 0
	flush := func() {
		if cur != "" {
			lines = append(lines, cur)
			cur = ""
			curW = 0
		}
	}
	for _, word := range words {
		if len(lines) >= maxLines {
			break
		}
		ww := displayWidth(word)
		if ww <= width {
			switch {
			case cur == "":
				cur = word
				curW = ww
			case curW+1+ww <= width:
				cur += " " + word
				curW += 1 + ww
			default:
				flush()
				cur = word
				curW = ww
			}
			continue
		}
		// Very long token without spaces: split by grapheme cluster.
		if cur != "" {
			flush()
			if len(lines) >= maxLines {
				break
			}
		}
		g := graphemesFromString(word)
		chunk := ""
		chunkW := 0
		for g.Next() {
			cluster := g.Value()
			gw := graphemeWidth(cluster)
			if gw <= 0 {
				chunk += cluster
				continue
			}
			if chunkW+gw > width && chunk != "" {
				lines = append(lines, chunk)
				chunk = ""
				chunkW = 0
				if len(lines) >= maxLines {
					return lines
				}
			}
			if gw > width {
				continue
			}
			chunk += cluster
			chunkW += gw
		}
		if chunk != "" {
			cur = chunk
			curW = chunkW
		}
	}
	flush()
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	if len(lines) == 0 {
		lines = append(lines, "")
	}
	return lines
}

func (a *App) renderThreadsTab(dst *Surface, x, y, w, h int, proc model.Process) {
	if h <= 0 {
		return
	}
	threads, okThreads := a.effectiveThreads()
	if !okThreads {
		msg := " Threads loading..."
		if a.launcher != nil && !a.SessionActive() {
			msg = " Threads · Restricted — press a (helper approval needed)"
		}
		dst.PutText(x, y, w, msg, a.theme.Muted)
		return
	}
	title := fmt.Sprintf(" Threads · %d · %d threads", proc.ID.PID, len(threads.Threads))
	if a.launcher != nil && !a.SessionActive() {
		title += " · Restricted — press a"
	}
	if threads.Truncated {
		title += " · truncated"
	}
	style := a.theme.Label
	if threads.State == model.Denied || threads.State == model.Exited {
		style = a.theme.Warning
	}
	dst.PutText(x, y, w, title, style)
	if h <= 1 {
		return
	}
	if threads.State != model.Measured {
		if label := AbsentLabel(threads.State, threads.Reason); label != "" {
			dst.PutText(x, y+1, w, " "+label, style)
		}
	}
	if h <= 2 {
		return
	}
	header := " TID      STATE  NAME                 CPU%"
	dst.PutText(x, y+2, w, header, a.theme.Label)
	if h <= 3 {
		return
	}
	if len(threads.Threads) == 0 {
		msg := " No threads listed"
		if threads.State != model.Measured {
			msg = " " + AbsentLabel(threads.State, threads.Reason)
		}
		dst.PutText(x, y+3, w, msg, a.theme.Muted)
		return
	}
	visible := h - 3
	if visible < 1 {
		visible = 1
	}
	maxScroll := len(threads.Threads) - visible
	if maxScroll < 0 {
		maxScroll = 0
	}
	if a.threadScroll < 0 {
		a.threadScroll = 0
	}
	if a.threadScroll > maxScroll {
		a.threadScroll = maxScroll
	}
	tidW, stateW, cpuW := 8, 6, 10
	nameW := w - (1 + tidW + 1 + stateW + 1 + cpuW + 1)
	if nameW < 4 {
		nameW = 4
	}
	for i := 0; i < visible && a.threadScroll+i < len(threads.Threads); i++ {
		th := threads.Threads[a.threadScroll+i]
		ry := y + 3 + i
		tid := alignText(fmt.Sprintf("%d", th.TID), tidW, true)
		state := alignText(th.State.String(), stateW, false)
		name := alignText(th.Name, nameW, false)
		cpu := "waiting"
		if th.CPU.State == model.Measured {
			cpu = FormatCPU(th.CPU.Value)
		} else {
			cpu = CompactAbsentLabel(th.CPU.State, th.CPU.Reason)
		}
		cpu = alignText(cpu, cpuW, true)
		putSegments(dst, x, ry, w, []segment{
			{" " + tid, a.theme.Text},
			{" " + state, a.theme.Text},
			{" " + name, a.theme.Text},
			{" " + cpu, a.theme.Text},
		})
	}
}

func (a *App) renderDockerTab(dst *Surface, x, y, w, h int, proc model.Process) {
	if w <= 0 || h <= 0 {
		return
	}
	theme := a.theme
	line := 0
	draw := func(text string, style Style, maxLines int) {
		if line >= h {
			return
		}
		remaining := h - line
		if maxLines > remaining {
			maxLines = remaining
		}
		used := drawWrapped(dst, x, y+line, w, maxLines, text, style)
		if used < 1 {
			used = 1
		}
		line += used
	}
	if a.launcher != nil && !a.SessionActive() {
		draw(" Restricted — press a · helper approval needed for container names, labels, and mappings", theme.Warning, 2)
	}
	if !a.haveContainers {
		draw("Docker: loading...", theme.Muted, 1)
		for _, status := range a.dockerStatuses {
			if status.State != model.Measured {
				draw(fmt.Sprintf("Engine %s: %s", status.Engine.SocketPath, restrictedStateLabel(status.State, status.Reason)), theme.Warning, 2)
			}
		}
		return
	}
	snap := a.containers
	switch snap.State {
	case model.Denied, model.Unavailable:
		label := restrictedStateLabel(snap.State, snap.Reason)
		if label == "" {
			label = "Unavailable"
		}
		draw("Docker "+label, theme.Warning, 3)
		for _, status := range a.dockerStatuses {
			if status.State != model.Measured {
				draw(fmt.Sprintf("Engine %s: %s", status.Engine.SocketPath, restrictedStateLabel(status.State, status.Reason)), theme.Warning, 2)
			} else if status.Version != "" {
				draw(fmt.Sprintf("Engine %s: version %s · API %s", status.Engine.SocketPath, status.Version, status.APIVersion), theme.Muted, 1)
			}
		}
		draw("Processes, Sockets, and Ports remain usable without Docker.", theme.Muted, 2)
		return
	case model.Stale, model.Incomplete:
		word := "Stale"
		if snap.State == model.Incomplete {
			word = "Incomplete"
		}
		draw("Docker "+word, theme.Warning, 1)
		if snap.Reason != "" {
			draw("Reason: "+snap.Reason, theme.Warning, 3)
		}
	}
	engine := snap.Engine
	if engine.SocketPath != "" || engine.Mode != "" {
		draw(fmt.Sprintf("Engine %s · mode %s", engine.SocketPath, engine.Mode), theme.Label, 2)
	}
	for _, status := range a.dockerStatuses {
		if status.Version != "" {
			draw(fmt.Sprintf("Engine version %s · API %s", status.Version, status.APIVersion), theme.Muted, 1)
			break
		}
	}
	container, matched := a.containerForProcess(proc)
	if !matched {
		if proc.ContainerID != "" {
			draw(fmt.Sprintf("Container %s not present in the current Docker snapshot", shortContainerID(proc.ContainerID)), theme.Warning, 2)
		} else {
			draw("No Docker container matched by container ID or host PID (names are not used).", theme.Muted, 2)
		}
		draw("Press C to choose a container.", theme.Muted, 1)
		return
	}
	name := container.Name
	if name == "" {
		name = shortContainerID(container.ID)
	}
	stateLine := fmt.Sprintf("Container %s (%s) · state %s", name, shortContainerID(container.ID), container.State)
	if !containerIsRunning(container) {
		stateLine += " (stopped)"
	}
	draw(stateLine, theme.Accent, 2)
	draw(fmt.Sprintf("Image %s · network mode %s", container.Image, container.NetworkMode), theme.Text, 2)
	how := "Docker inspect"
	if container.HostPID > 0 {
		draw(fmt.Sprintf("Host PID %d (%s)", container.HostPID, how), theme.Text, 1)
	} else {
		draw("Host PID unavailable (Docker inspect)", theme.Warning, 1)
	}
	containerPID := proc.ContainerPID
	if containerPID == 0 {
		containerPID = container.ContainerPID
	}
	if containerPID > 0 {
		matchedNote := "NSpid/namespace reconciliation"
		if container.ContainerPID > 0 && container.ContainerPID == containerPID && proc.ContainerPID == 0 {
			matchedNote = "container metadata"
		}
		draw(fmt.Sprintf("Container PID %d (%s)", containerPID, matchedNote), theme.Text, 1)
	} else {
		draw("Container PID unavailable (no NSpid/namespace reconciliation)", theme.Warning, 1)
	}
	draw(fmt.Sprintf("Started %s · restarts %d", container.StartedAt.UTC().Format("2006-01-02 15:04"), container.RestartCount), theme.Text, 1)
	if container.SandboxKey != "" {
		draw("Sandbox "+container.SandboxKey, theme.Muted, 2)
	}
	if strings.EqualFold(container.NetworkMode, "host") && snap.Engine.Mode == model.DockerModeRootless {
		draw("Host network: Restricted — rootless host network namespace not visible on host", theme.Warning, 4)
	}
	if len(container.Labels) > 0 {
		keys := make([]string, 0, len(container.Labels))
		for k := range container.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		draw("Labels:", theme.Label, 1)
		for _, k := range keys {
			draw("  "+k+"="+container.Labels[k], theme.Text, 2)
		}
	}
	if len(container.Ports) == 0 {
		draw("Port mappings: none", theme.Muted, 1)
	} else {
		draw("Port mappings:", theme.Label, 1)
		for _, p := range container.Ports {
			if p.HostPort == 0 {
				draw(fmt.Sprintf("  container %d/%s -> routed (no fixed host port)", p.ContainerPort, p.Transport), theme.Text, 1)
				continue
			}
			host := p.HostIP.String()
			if !p.HostIP.IsValid() {
				host = "0.0.0.0"
			}
			lineText := fmt.Sprintf("  %s:%d -> %d/%s", host, p.HostPort, p.ContainerPort, p.Transport)
			if snap.Engine.Mode == model.DockerModeRootless {
				if a.launcher != nil {
					lineText += " · rootless forwarder — Restricted — press a (helper approval required)"
				} else {
					lineText += " · rootless forwarder — Restricted: backend process restricted; helper not installed"
				}
			}
			draw(lineText, theme.Text, 2)
		}
	}
}
