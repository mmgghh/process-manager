package tui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/search"
)

type navState struct {
	lens              collector.ViewID
	originLabel       string
	selected          model.ProcessID
	cachedSelected    model.Process
	hasCached         bool
	query             search.Query
	filters           Filters
	portQuery         search.Query
	portFilters       PortFilters
	selectedSocket    model.SocketID
	hasSocket         bool
	focus             FocusArea
	detailTab         int
	argvVisible       bool
	detailSocketIndex int
}

func (a *App) currentTargetLabel() string {
	if a.containerOpen {
		name := a.containerOpenID
		if c, ok := a.containerByID(a.containerOpenID); ok && c.Name != "" {
			name = c.Name
		}
		return "container " + name + " (" + shortContainerID(a.containerOpenID) + ")"
	}
	if a.lens == collector.ViewPorts {
		if row, ok := a.selectedPortRow(); ok {
			return fmt.Sprintf("port %s/%s", row.socket.ID.Local.String(), row.socket.ID.Transport)
		}
		return "port (none)"
	}
	if !a.selected.IsZero() {
		name := "?"
		if p, ok := a.selectedProcess(); ok {
			name = displayProcName(p)
		}
		return fmt.Sprintf("process %d %s", a.selected.PID, name)
	}
	return "process (none)"
}

func (a *App) pushNavState() {
	const maxHistory = 32
	state := navState{
		lens:              a.lens,
		originLabel:       a.currentTargetLabel(),
		selected:          a.selected,
		cachedSelected:    a.cachedSelected,
		hasCached:         a.hasCached,
		query:             a.query,
		filters:           a.filters,
		portQuery:         a.portQuery,
		portFilters:       a.portFilters,
		selectedSocket:    a.selectedSocket,
		hasSocket:         a.hasSelectedSocket,
		focus:             a.focus,
		detailTab:         a.detailTab,
		argvVisible:       a.argvVisible,
		detailSocketIndex: a.detailSocketIndex,
	}
	if len(a.history) >= maxHistory {
		copy(a.history, a.history[len(a.history)-maxHistory+1:])
		a.history = a.history[:maxHistory-1]
	}
	a.history = append(a.history, state)
}

func (a *App) popNavState() (navState, bool) {
	if len(a.history) == 0 {
		return navState{}, false
	}
	state := a.history[len(a.history)-1]
	a.history = a.history[:len(a.history)-1]
	return state, true
}

func (a *App) restoreNavState(state navState) []Effect {
	a.lens = state.lens
	a.selected = state.selected
	a.cachedSelected = state.cachedSelected
	a.hasCached = state.hasCached
	a.query = state.query
	a.filters = state.filters
	a.portQuery = state.portQuery
	a.portFilters = state.portFilters
	a.selectedSocket = state.selectedSocket
	a.hasSelectedSocket = state.hasSocket
	a.focus = state.focus
	a.detailTab = state.detailTab
	a.argvVisible = false
	a.detailSocketIndex = state.detailSocketIndex
	a.containerOpen = false
	a.containerOpenID = ""
	if a.picker != nil {
		a.picker.Close()
	}
	a.rebuildRows()
	a.rebuildPortRows()
	a.refreshProxyEvidence()
	a.dirty = true
	effects := []Effect{ViewEffect{View: a.lens}}
	if !a.selected.IsZero() {
		effects = append(effects, TargetEffect{ID: a.selected})
	}
	return effects
}

func (a *App) navigateToProcess(id model.ProcessID) []Effect {
	if id.IsZero() {
		return nil
	}
	a.pushNavState()
	a.lens = collector.ViewProcesses
	a.focus = focusList
	a.query = search.Query{}
	a.filters = Filters{}
	a.detailTab = detailTabOverview
	a.argvVisible = false
	a.selected = id
	a.argvVisible = false
	a.selectedPos = -1
	var found model.Process
	var ok bool
	if p, exists := a.processForID(id); exists {
		found = p
		ok = true
	}
	if !ok {
		found = model.Process{ID: id, RowState: model.Exited, Reason: "process exited or unavailable"}
	}
	a.cachedSelected = found
	a.hasCached = true
	a.clearDetail()
	a.rebuildRows()
	a.refreshProxyEvidence()
	a.dirty = true
	effects := []Effect{ViewEffect{View: a.lens}, TargetEffect{ID: id}}
	return effects
}

func (a *App) jumpToPortsForSocket(socketID model.SocketID, localPort uint16) []Effect {
	a.pushNavState()
	a.lens = collector.ViewPorts
	a.focus = focusList
	a.argvVisible = false
	a.portQuery = search.Query{Text: strconv.Itoa(int(localPort))}
	a.portFilters = PortFilters{}
	if socketID != (model.SocketID{}) {
		a.selectedSocket = socketID
		a.hasSelectedSocket = true
	} else {
		a.hasSelectedSocket = false
	}
	a.rebuildPortRows()
	if socketID != (model.SocketID{}) {
		a.SelectSocket(socketID)
	}
	a.dirty = true
	return []Effect{ViewEffect{View: a.lens}, RefreshEffect{Scope: collector.ScopeSockets}}
}

func (a *App) inspectSelectedPort() []Effect {
	row, ok := a.selectedPortRow()
	if !ok {
		return nil
	}
	if len(row.bindings) > 0 {
		b := row.bindings[0]
		if len(row.owners) == 0 || b.Attribution == model.AttributionRootlessForwarder || b.Attribution == model.AttributionRestricted || b.State == model.Exited || b.State == model.Stale || b.State == model.Incomplete {
			return a.OpenContainer(b.ContainerID)
		}
	}
	if len(row.owners) > 0 {
		return a.navigateToProcess(row.owners[0])
	}
	if len(row.bindings) > 0 {
		return a.OpenContainer(row.bindings[0].ContainerID)
	}
	return nil
}

// OpenContainer opens the container details overlay for id, recording the
// current selection as navigation origin so Esc restores it.
func (a *App) OpenContainer(id string) []Effect {
	if id == "" {
		return nil
	}
	a.pushNavState()
	a.argvVisible = false
	a.containerOpen = true
	a.containerOpenID = id
	if a.picker != nil {
		a.picker.Close()
	}
	a.dirty = true
	return nil
}

func (a *App) openContainerForSelectedProcess() []Effect {
	if p, ok := a.selectedProcess(); ok {
		if c, matched := a.containerForProcess(p); matched {
			return a.OpenContainer(c.ID)
		}
	}
	a.OpenContainerPicker()
	return nil
}

// OpenContainerPicker opens the searchable container picker.
func (a *App) OpenContainerPicker() {
	if a.picker == nil {
		a.picker = NewContainerPicker(nil)
	}
	a.picker.Open(a.containers.Containers)
	a.dirty = true
}

// ContainerPickerState returns the container picker (nil when unused).
func (a *App) ContainerPickerState() *ContainerPicker { return a.picker }

// ContainerDetailsOpen reports whether the container detail overlay is open.
func (a *App) ContainerDetailsOpen() bool { return a.containerOpen }

// SelectedContainerID returns the container detail overlay target.
func (a *App) SelectedContainerID() string { return a.containerOpenID }

// CaptureTarget returns the shared model capture target for the current
// selection (container detail, selected port, or selected process).
func (a *App) CaptureTarget() model.CaptureTarget {
	if a.containerOpen {
		c, ok := a.containerByID(a.containerOpenID)
		if !ok {
			c = model.Container{ID: a.containerOpenID}
		}
		procPID := c.HostPID
		var initProc model.ProcessID
		for _, p := range a.snapshot.Processes {
			if c.HostPID > 0 && p.ID.PID == c.HostPID {
				initProc = p.ID
				break
			}
			if c.ID != "" && p.ContainerID != "" && (strings.EqualFold(p.ContainerID, c.ID) || strings.HasPrefix(strings.ToLower(c.ID), strings.ToLower(p.ContainerID))) {
				if initProc.IsZero() || p.ContainerPID == 0 {
					initProc = p.ID
				}
			}
		}
		if initProc.IsZero() && procPID > 0 {
			initProc = model.ProcessID{PID: procPID, BootID: a.snapshot.BootID}
		}
		scope := model.ContainerScope{
			EngineSocket: a.containers.Engine.SocketPath,
			ContainerID:  c.ID,
			StartedAt:    c.StartedAt,
			InitProcess:  initProc,
			CgroupID:     c.CgroupID,
			NetNSInode:   c.NetNSInode,
		}
		return model.CaptureTarget{Container: &scope}
	}
	if a.lens == collector.ViewPorts {
		if row, ok := a.selectedPortRow(); ok {
			scope := model.PortScope{
				NetNSInode: a.sockets.NetNSInode,
				Protocols:  []model.Transport{row.socket.ID.Transport},
				LocalPort:  row.socket.ID.Local.Port(),
				BindAddr:   row.socket.ID.Local.Addr(),
			}
			if row.socket.ID.NetNSInode != 0 {
				scope.NetNSInode = row.socket.ID.NetNSInode
			}
			return model.CaptureTarget{Port: &scope}
		}
	}
	if !a.selected.IsZero() {
		id := a.selected
		return model.CaptureTarget{Process: &id}
	}
	return model.CaptureTarget{}
}

func (a *App) renderTargetBar(dst *Surface, y, w int) {
	if w <= 0 {
		return
	}
	text := " Target: " + a.currentTargetLabel()
	if len(a.history) > 0 {
		origin := a.history[len(a.history)-1].originLabel
		text += "  ·  Path: " + origin + " > " + a.currentTargetLabel() + " (Esc back)"
	}
	dst.Fill(0, y, w, 1, " ", a.theme.Label)
	dst.PutText(0, y, w, text, a.theme.Label)
}

func (a *App) renderContainerDetail(dst *Surface, x, y, w, h int) {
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
	container, ok := a.containerByID(a.containerOpenID)
	if !ok {
		draw("Container "+shortContainerID(a.containerOpenID), theme.Accent, 1)
		if a.haveContainers && a.containers.State != model.Measured {
			draw(restrictedStateLabel(a.containers.State, a.containers.Reason), theme.Warning, 2)
		} else if !a.haveContainers {
			draw("Container details loading...", theme.Muted, 1)
		} else {
			draw("Container not present in the current Docker snapshot", theme.Warning, 2)
		}
		if h > 1 {
			dst.PutText(x, y+h-1, w, " Esc back", theme.Muted)
		}
		return
	}
	name := container.Name
	if name == "" {
		name = shortContainerID(container.ID)
	}
	title := fmt.Sprintf("Container %s · %s · %s", name, shortContainerID(container.ID), container.State)
	if !containerIsRunning(container) {
		title += " (stopped)"
	}
	draw(title, theme.Accent, 2)
	if a.haveContainers && a.containers.State != model.Measured {
		draw(restrictedStateLabel(a.containers.State, a.containers.Reason), theme.Warning, 2)
	}
	engineMode := a.containers.Engine.Mode
	if engineMode == "" {
		engineMode = model.DockerModeUnknown
	}
	draw(fmt.Sprintf("Engine %s · mode %s · image %s", a.containers.Engine.SocketPath, engineMode, container.Image), theme.Text, 2)
	draw(fmt.Sprintf("Host PID %d (Docker inspect)", container.HostPID), theme.Text, 1)
	containerPID := container.ContainerPID
	if containerPID == 0 {
		for _, p := range a.snapshot.Processes {
			if p.ID.PID == container.HostPID || (container.ID != "" && p.ContainerID != "" && strings.EqualFold(p.ContainerID, container.ID)) {
				if p.ContainerPID > 0 {
					containerPID = p.ContainerPID
					break
				}
			}
		}
	}
	if containerPID > 0 {
		draw(fmt.Sprintf("Container PID %d (NSpid/namespace reconciliation)", containerPID), theme.Text, 1)
	} else {
		draw("Container PID unavailable (no NSpid/namespace reconciliation)", theme.Warning, 1)
	}
	draw(fmt.Sprintf("Network mode %s · started %s · restarts %d",
		container.NetworkMode, container.StartedAt.UTC().Format("2006-01-02 15:04"), container.RestartCount), theme.Text, 2)
	if strings.EqualFold(container.NetworkMode, "host") && a.containers.Engine.Mode == model.DockerModeRootless {
		draw("Host network: Restricted — rootless host network namespace not visible on host", theme.Warning, 4)
	}
	if container.SandboxKey != "" {
		draw("Sandbox "+container.SandboxKey, theme.Muted, 2)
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
	if len(container.Ports) > 0 {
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
			if a.containers.Engine.Mode == model.DockerModeRootless {
				lineText += " · rootless forwarder — Restricted: backend process restricted; helper not installed"
			}
			draw(lineText, theme.Text, 2)
		}
	}
	if h > 1 {
		dst.PutText(x, y+h-1, w, " Esc back", theme.Muted)
	}
}

func containerIsRunning(c model.Container) bool {
	state := strings.ToLower(strings.TrimSpace(c.State))
	switch state {
	case "running", "paused":
		return true
	case "":
		return c.HostPID > 0
	default:
		return false
	}
}
