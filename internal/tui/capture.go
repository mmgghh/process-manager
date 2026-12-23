package tui

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/capture"
	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
)

// CapturePhase is the state of the timed capture modal/result view.
type CapturePhase uint8

const (
	CaptureClosed CapturePhase = iota
	CaptureConfig
	CaptureRunning
	CaptureFinished
	CaptureUnavailable
)

// CaptureTargetKind selects the capture target axis.
type CaptureTargetKind uint8

const (
	CaptureKindProcess CaptureTargetKind = iota
	CaptureKindPort
	CaptureKindContainer
)

const (
	captureFieldKind = iota
	captureFieldContainer
	captureFieldTCP
	captureFieldUDP
	captureFieldRemoteAddr
	captureFieldRemotePort
	captureFieldDuration
	captureFieldStart
)

// CaptureView is the pure capture configuration, running, and result state.
type CaptureView struct {
	Open  bool
	Phase CapturePhase
	Field int

	TargetKind     CaptureTargetKind
	Process        model.ProcessID
	ProcessLabel   string
	Port           model.PortScope
	PortLabel      string
	Container      model.ContainerScope
	ContainerLabel string
	ContainerQuery string
	ContainerIndex int

	TCP               bool
	UDP               bool
	RemoteAddr        string
	RemotePort        string
	DurationText      string
	Duration          time.Duration
	Error             string
	Generation        uint64
	Client            *access.Client
	Grant             access.ScopeGrant
	Capabilities      capture.Capabilities
	StartedAt         time.Time
	EndsAt            time.Time
	Summary           *capture.CaptureSummary
	stream            <-chan capture.Event
	streamClaimed     bool
	agg               *capture.Aggregator
	obsCount          uint64
	coverage          capture.Coverage
	stopPrompt        bool
	stopping          bool
	Scroll            int
	LastEventAt       time.Time
	UnavailableReason string
}

// CaptureResult is the in-memory retained terminal capture result.
type CaptureResult struct {
	TargetKind   CaptureTargetKind
	TargetLabel  string
	ScopeLine    string
	Protocols    string
	Duration     time.Duration
	ByteScope    string
	StartedAt    time.Time
	EndedAt      time.Time
	Summary      capture.CaptureSummary
	Flows        []capture.Flow
	Observations uint64
	Coverage     capture.Coverage
	Unavailable  bool
	Message      string
}

// CaptureStreamEvent delivers one capture stream event or closure tagged with
// the capture generation.
type CaptureStreamEvent struct {
	Generation uint64
	Event      capture.Event
	Closed     bool
}

func (CaptureStreamEvent) isEvent() {}

func (a *App) captureFieldList() []int {
	if a.capture.TargetKind == CaptureKindContainer {
		return []int{captureFieldKind, captureFieldContainer, captureFieldTCP, captureFieldUDP, captureFieldRemoteAddr, captureFieldRemotePort, captureFieldDuration, captureFieldStart}
	}
	return []int{captureFieldKind, captureFieldTCP, captureFieldUDP, captureFieldRemoteAddr, captureFieldRemotePort, captureFieldDuration, captureFieldStart}
}

func (a *App) captureNextField(dir int) {
	fields := a.captureFieldList()
	pos := 0
	for i, f := range fields {
		if f == a.capture.Field {
			pos = i
			break
		}
	}
	pos = (pos + dir + len(fields)) % len(fields)
	a.capture.Field = fields[pos]
}

func (a *App) captureProtocolsSelected() []model.Transport {
	var out []model.Transport
	if a.capture.TCP {
		out = append(out, model.TransportTCP)
	}
	if a.capture.UDP {
		out = append(out, model.TransportUDP)
	}
	return out
}

func (a *App) captureProtocolsLabel() string {
	parts := []string{}
	if a.capture.TCP {
		parts = append(parts, "TCP")
	}
	if a.capture.UDP {
		parts = append(parts, "UDP")
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "+")
}

func (a *App) captureTargetLabel() string {
	switch a.capture.TargetKind {
	case CaptureKindProcess:
		if a.capture.ProcessLabel != "" {
			return a.capture.ProcessLabel
		}
		return fmt.Sprintf("process PID %d", a.capture.Process.PID)
	case CaptureKindPort:
		if a.capture.PortLabel != "" {
			return a.capture.PortLabel
		}
		return fmt.Sprintf("port %d", a.capture.Port.LocalPort)
	case CaptureKindContainer:
		if a.capture.ContainerLabel != "" {
			return a.capture.ContainerLabel
		}
		if a.capture.Container.ContainerID != "" {
			return "container " + shortContainerID(a.capture.Container.ContainerID)
		}
		return "container (none)"
	}
	return "target"
}

func (a *App) captureScopeLine() string {
	switch a.capture.TargetKind {
	case CaptureKindProcess:
		return fmt.Sprintf("process PID %d · boot %s · start %d", a.capture.Process.PID, shortBootID(a.capture.Process.BootID), a.capture.Process.StartTicks)
	case CaptureKindPort:
		protos := make([]string, 0, len(a.capture.Port.Protocols))
		for _, p := range a.capture.Port.Protocols {
			protos = append(protos, string(p))
		}
		return fmt.Sprintf("local port %s:%d %s · host netns %d", a.capture.Port.BindAddr, a.capture.Port.LocalPort, strings.Join(protos, "+"), a.capture.Port.NetNSInode)
	case CaptureKindContainer:
		scope := a.capture.Container
		return fmt.Sprintf("container %s · engine %s · cgroup %d · netns %d", shortContainerID(scope.ContainerID), scope.EngineSocket, scope.CgroupID, scope.NetNSInode)
	}
	return ""
}

func (a *App) captureRemoteFilterLine() string {
	addr := strings.TrimSpace(a.capture.RemoteAddr)
	port := strings.TrimSpace(a.capture.RemotePort)
	if addr == "" && port == "" {
		return "any remote endpoint"
	}
	out := addr
	if out == "" {
		out = "any address"
	}
	if port != "" {
		out += ":" + port
	}
	return out
}

func (a *App) selectedPortScope() (model.PortScope, bool) {
	row, ok := a.selectedPortRow()
	if !ok {
		return model.PortScope{}, false
	}
	scope := model.PortScope{
		NetNSInode: a.sockets.NetNSInode,
		Protocols:  []model.Transport{row.socket.ID.Transport},
		LocalPort:  row.socket.ID.Local.Port(),
		BindAddr:   row.socket.ID.Local.Addr(),
	}
	if row.socket.ID.NetNSInode != 0 {
		scope.NetNSInode = row.socket.ID.NetNSInode
	}
	return scope, scope.Validate() == nil
}

func containerScopeForContainer(a *App, c model.Container) model.ContainerScope {
	engine := a.containers.Engine.SocketPath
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
	if initProc.IsZero() && c.HostPID > 0 {
		initProc = model.ProcessID{PID: c.HostPID, BootID: a.snapshot.BootID}
	}
	return model.ContainerScope{
		EngineSocket: engine,
		ContainerID:  c.ID,
		StartedAt:    c.StartedAt,
		InitProcess:  initProc,
		CgroupID:     c.CgroupID,
		NetNSInode:   c.NetNSInode,
	}
}

func (a *App) captureFilteredContainers() []model.Container {
	query := strings.ToLower(strings.TrimSpace(a.capture.ContainerQuery))
	var out []model.Container
	for _, c := range a.containers.Containers {
		if query == "" || containerMatchesQuery(c, query) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		a.capture.ContainerIndex = 0
	} else {
		if a.capture.ContainerIndex < 0 {
			a.capture.ContainerIndex = 0
		}
		if a.capture.ContainerIndex >= len(out) {
			a.capture.ContainerIndex = len(out) - 1
		}
	}
	return out
}

func (a *App) selectCaptureContainer(c model.Container) {
	scope := containerScopeForContainer(a, c)
	a.capture.Container = scope
	name := c.Name
	if name == "" {
		name = shortContainerID(c.ID)
	}
	a.capture.ContainerLabel = fmt.Sprintf("container %s (%s)", name, shortContainerID(c.ID))
}

func (a *App) syncCaptureContainerPreview() {
	if a.capture.TargetKind != CaptureKindContainer {
		return
	}
	visible := a.captureFilteredContainers()
	if len(visible) > 0 {
		a.selectCaptureContainer(visible[a.capture.ContainerIndex])
	}
}

func (a *App) openCaptureModal() []Effect {
	a.capture = CaptureView{
		Open:         true,
		Phase:        CaptureConfig,
		Field:        captureFieldStart,
		TCP:          true,
		UDP:          true,
		DurationText: "10",
		TargetKind:   CaptureKindProcess,
	}
	target := a.CaptureTarget()
	if target.Process != nil {
		a.capture.TargetKind = CaptureKindProcess
		a.capture.Process = *target.Process
		if p, ok := a.processForID(*target.Process); ok {
			a.capture.ProcessLabel = fmt.Sprintf("process %d %s", p.ID.PID, displayProcName(p))
		}
	}
	if target.Port != nil {
		a.capture.TargetKind = CaptureKindPort
		a.capture.Port = *target.Port
		a.capture.PortLabel = fmt.Sprintf("local port %s", target.Port.BindAddr.String()+":"+strconv.Itoa(int(target.Port.LocalPort)))
	}
	if target.Container != nil {
		a.capture.TargetKind = CaptureKindContainer
		a.capture.Container = *target.Container
		if c, ok := a.containerByID(target.Container.ContainerID); ok {
			name := c.Name
			if name == "" {
				name = shortContainerID(c.ID)
			}
			a.capture.ContainerLabel = fmt.Sprintf("container %s (%s)", name, shortContainerID(c.ID))
		}
	}
	if a.capture.Process.IsZero() && !a.selected.IsZero() {
		a.capture.Process = a.selected
		if p, ok := a.processForID(a.selected); ok {
			a.capture.ProcessLabel = fmt.Sprintf("process %d %s", p.ID.PID, displayProcName(p))
		}
	}
	if a.lens == collector.ViewPorts && a.capture.TargetKind == CaptureKindProcess {
		if scope, ok := a.selectedPortScope(); ok {
			a.capture.TargetKind = CaptureKindPort
			a.capture.Port = scope
			a.capture.PortLabel = fmt.Sprintf("local port %s", scope.BindAddr.String()+":"+strconv.Itoa(int(scope.LocalPort)))
		}
	}
	if a.capture.TargetKind == CaptureKindContainer && a.capture.Container.ContainerID == "" {
		if visible := a.captureFilteredContainers(); len(visible) > 0 {
			a.selectCaptureContainer(visible[0])
		}
	}
	if a.capture.PortLabel == "" && a.capture.TargetKind == CaptureKindPort && a.capture.Port.LocalPort != 0 {
		a.capture.PortLabel = fmt.Sprintf("local port %s", a.capture.Port.BindAddr.String()+":"+strconv.Itoa(int(a.capture.Port.LocalPort)))
	}
	a.dirty = true
	return nil
}

func (a *App) cycleCaptureKind(dir int) {
	kinds := []CaptureTargetKind{CaptureKindProcess, CaptureKindPort, CaptureKindContainer}
	idx := int(a.capture.TargetKind)
	idx = (idx + dir + len(kinds)) % len(kinds)
	a.capture.TargetKind = kinds[idx]
	switch a.capture.TargetKind {
	case CaptureKindProcess:
		if a.capture.Process.IsZero() && !a.selected.IsZero() {
			a.capture.Process = a.selected
			if p, ok := a.processForID(a.selected); ok {
				a.capture.ProcessLabel = fmt.Sprintf("process %d %s", p.ID.PID, displayProcName(p))
			}
		}
	case CaptureKindPort:
		if a.capture.Port.LocalPort == 0 {
			if scope, ok := a.selectedPortScope(); ok {
				a.capture.Port = scope
				a.capture.PortLabel = fmt.Sprintf("local port %s", scope.BindAddr.String()+":"+strconv.Itoa(int(scope.LocalPort)))
			}
		}
	case CaptureKindContainer:
		if a.capture.Container.ContainerID == "" {
			if visible := a.captureFilteredContainers(); len(visible) > 0 {
				a.selectCaptureContainer(visible[0])
			}
		} else if a.capture.ContainerLabel == "" {
			if c, ok := a.containerByID(a.capture.Container.ContainerID); ok {
				a.selectCaptureContainer(c)
			}
		}
	}
	fields := a.captureFieldList()
	found := false
	for _, f := range fields {
		if f == a.capture.Field {
			found = true
			break
		}
	}
	if !found {
		a.capture.Field = captureFieldStart
	}
	a.capture.Error = ""
}

func (a *App) handleCaptureKey(ev KeyEvent) []Effect {
	if ev.Key == KeyCtrlC {
		a.closeAll("quit")
		return []Effect{QuitEffect{}}
	}
	if ev.Key == KeyRune && ev.Rune == 'q' {
		a.closeAll("quit")
		return []Effect{QuitEffect{}}
	}
	switch a.capture.Phase {
	case CaptureConfig:
		return a.handleCaptureConfigKey(ev)
	case CaptureRunning:
		return a.handleCaptureRunningKey(ev)
	case CaptureFinished, CaptureUnavailable:
		return a.handleCaptureResultKey(ev)
	default:
		return nil
	}
}

func (a *App) handleCaptureConfigKey(ev KeyEvent) []Effect {
	switch ev.Key {
	case KeyEsc:
		a.capture = CaptureView{}
		a.dirty = true
		return nil
	case KeyTab:
		a.captureNextField(1)
		a.dirty = true
		return nil
	case KeyBacktab:
		a.captureNextField(-1)
		a.dirty = true
		return nil
	case KeyUp, KeyDown, KeyHome, KeyEnd, KeyPgUp, KeyPgDn:
		if a.capture.Field == captureFieldContainer {
			visible := a.captureFilteredContainers()
			switch ev.Key {
			case KeyUp:
				a.capture.ContainerIndex--
			case KeyDown:
				a.capture.ContainerIndex++
			case KeyHome:
				a.capture.ContainerIndex = 0
			case KeyEnd:
				a.capture.ContainerIndex = len(visible) - 1
			case KeyPgUp:
				a.capture.ContainerIndex -= 8
			case KeyPgDn:
				a.capture.ContainerIndex += 8
			}
			if a.capture.ContainerIndex < 0 {
				a.capture.ContainerIndex = 0
			}
			if len(visible) > 0 && a.capture.ContainerIndex >= len(visible) {
				a.capture.ContainerIndex = len(visible) - 1
			}
			a.syncCaptureContainerPreview()
			a.dirty = true
		}
		return nil
	case KeyLeft, KeyRight:
		if a.capture.Field == captureFieldKind {
			if ev.Key == KeyLeft {
				a.cycleCaptureKind(-1)
			} else {
				a.cycleCaptureKind(1)
			}
			a.dirty = true
		} else if a.capture.Field == captureFieldTCP || a.capture.Field == captureFieldUDP {
			if ev.Key == KeyLeft {
				a.captureNextField(-1)
			} else {
				a.captureNextField(1)
			}
			a.dirty = true
		}
		return nil
	case KeyEnter:
		switch a.capture.Field {
		case captureFieldKind:
			a.cycleCaptureKind(1)
		case captureFieldContainer:
			visible := a.captureFilteredContainers()
			if len(visible) > 0 {
				a.selectCaptureContainer(visible[a.capture.ContainerIndex])
			}
			a.capture.Field = captureFieldTCP
		case captureFieldTCP:
			a.capture.TCP = !a.capture.TCP
		case captureFieldUDP:
			a.capture.UDP = !a.capture.UDP
		case captureFieldRemoteAddr:
			a.captureNextField(1)
		case captureFieldRemotePort:
			a.captureNextField(1)
		case captureFieldDuration:
			a.captureNextField(1)
		case captureFieldStart:
			return a.startCapture()
		}
		a.dirty = true
		return nil
	case KeyBackspace:
		a.captureBackspace()
		a.dirty = true
		return nil
	case KeyDelete:
		return nil
	case KeyRune:
		if a.capture.Field == captureFieldStart && (ev.Rune == ' ' || ev.Rune == 's' || ev.Rune == 'S') {
			return a.startCapture()
		}
		a.handleCaptureConfigRune(ev.Rune)
		a.dirty = true
		return nil
	}
	return nil
}

func (a *App) captureBackspace() {
	remove := func(s string) string { return removeLastRune(s) }
	switch a.capture.Field {
	case captureFieldContainer:
		a.capture.ContainerQuery = remove(a.capture.ContainerQuery)
		a.capture.ContainerIndex = 0
		a.syncCaptureContainerPreview()
	case captureFieldRemoteAddr:
		a.capture.RemoteAddr = remove(a.capture.RemoteAddr)
	case captureFieldRemotePort:
		a.capture.RemotePort = remove(a.capture.RemotePort)
	case captureFieldDuration:
		a.capture.DurationText = remove(a.capture.DurationText)
	}
	a.capture.Error = ""
}

func isCaptureAddrRune(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') || r == '.' || r == ':'
}

func (a *App) handleCaptureConfigRune(r rune) {
	switch a.capture.Field {
	case captureFieldKind:
		switch r {
		case ' ', 't', 'T':
			a.cycleCaptureKind(1)
		case '1':
			a.cycleCaptureKind(-int(a.capture.TargetKind) + int(CaptureKindProcess))
		case '2':
			a.cycleCaptureKind(-int(a.capture.TargetKind) + int(CaptureKindPort))
		case '3':
			a.cycleCaptureKind(-int(a.capture.TargetKind) + int(CaptureKindContainer))
		}
	case captureFieldContainer:
		if isInputRune(r) && len(a.capture.ContainerQuery) < 96 {
			a.capture.ContainerQuery += string(r)
			a.capture.ContainerIndex = 0
			a.syncCaptureContainerPreview()
			a.capture.Error = ""
		}
	case captureFieldTCP:
		if r == ' ' || r == 'x' || r == 'X' || r == 't' || r == 'T' {
			a.capture.TCP = !a.capture.TCP
		}
	case captureFieldUDP:
		if r == ' ' || r == 'x' || r == 'X' || r == 'u' || r == 'U' {
			a.capture.UDP = !a.capture.UDP
		}
	case captureFieldRemoteAddr:
		if isCaptureAddrRune(r) && len(a.capture.RemoteAddr) < 64 {
			a.capture.RemoteAddr += string(r)
			a.capture.Error = ""
		}
	case captureFieldRemotePort:
		if r >= '0' && r <= '9' && len(a.capture.RemotePort) < 5 {
			a.capture.RemotePort += string(r)
			a.capture.Error = ""
		}
	case captureFieldDuration:
		if r >= '0' && r <= '9' && len(a.capture.DurationText) < 3 {
			a.capture.DurationText += string(r)
			a.capture.Error = ""
		}
	case captureFieldStart:
	}
}

func (a *App) handleCaptureRunningKey(ev KeyEvent) []Effect {
	switch ev.Key {
	case KeyRune:
		switch ev.Rune {
		case 'x', 'X':
			a.stopCapture()
		}
	case KeyEsc:
		a.capture.stopPrompt = !a.capture.stopPrompt
		a.dirty = true
	case KeyUp:
		a.capture.Scroll--
		a.clampCaptureScroll()
	case KeyDown:
		a.capture.Scroll++
		a.clampCaptureScroll()
	case KeyHome:
		a.capture.Scroll = 0
		a.dirty = true
	case KeyEnd:
		a.capture.Scroll = len(a.captureFlowList())
		a.clampCaptureScroll()
	case KeyPgUp:
		a.capture.Scroll -= 8
		a.clampCaptureScroll()
	case KeyPgDn:
		a.capture.Scroll += 8
		a.clampCaptureScroll()
	}
	return nil
}

func (a *App) handleCaptureResultKey(ev KeyEvent) []Effect {
	switch ev.Key {
	case KeyEsc:
		a.closeCaptureView(true)
	case KeyBackspace, KeyDelete:
		a.clearCaptureResults()
		a.closeCaptureView(false)
	case KeyUp:
		a.capture.Scroll--
		a.clampCaptureScroll()
	case KeyDown:
		a.capture.Scroll++
		a.clampCaptureScroll()
	case KeyHome:
		a.capture.Scroll = 0
		a.dirty = true
	case KeyEnd:
		a.capture.Scroll = len(a.captureFlowList())
		a.clampCaptureScroll()
	case KeyPgUp:
		a.capture.Scroll -= 8
		a.clampCaptureScroll()
	case KeyPgDn:
		a.capture.Scroll += 8
		a.clampCaptureScroll()
	}
	return nil
}

func (a *App) clampCaptureScroll() {
	max := len(a.captureFlowList()) - 1
	if max < 0 {
		max = 0
	}
	if a.capture.Scroll < 0 {
		a.capture.Scroll = 0
	}
	if a.capture.Scroll > max {
		a.capture.Scroll = max
	}
	a.dirty = true
}

func sortCaptureFlows(flows []capture.Flow) {
	sort.SliceStable(flows, func(i, j int) bool {
		ti := flows[i].Sent + flows[i].Received
		tj := flows[j].Sent + flows[j].Received
		if ti != tj {
			return ti > tj
		}
		if flows[i].Protocol != flows[j].Protocol {
			return flows[i].Protocol < flows[j].Protocol
		}
		if ls, lj := flows[i].Local.String(), flows[j].Local.String(); ls != lj {
			return ls < lj
		}
		return flows[i].Remote.String() < flows[j].Remote.String()
	})
}

// captureFlowList returns terminal or live flows sorted by total bytes desc.
func (a *App) captureFlowList() []capture.Flow {
	var flows []capture.Flow
	if a.capture.Summary != nil && a.captureRetained != nil && a.captureRetained.Summary.Reason == a.capture.Summary.Reason {
		flows = append(flows, a.captureRetained.Flows...)
	} else if a.capture.agg != nil {
		flows = a.capture.agg.Flows()
	}
	sortCaptureFlows(flows)
	return flows
}

func validateCaptureConfig(a *App) (capture.CaptureRequest, access.ScopeRequest, error) {
	var target model.CaptureTarget
	switch a.capture.TargetKind {
	case CaptureKindProcess:
		id := a.capture.Process
		if id.IsZero() {
			return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("No process selected for capture")
		}
		target.Process = &id
	case CaptureKindPort:
		scope := a.capture.Port
		scope.Protocols = append([]model.Transport(nil), a.capture.Port.Protocols...)
		if scope.LocalPort == 0 || scope.NetNSInode == 0 || len(scope.Protocols) == 0 || !scope.BindAddr.IsValid() {
			return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("No local port selected for capture")
		}
		target.Port = &scope
	case CaptureKindContainer:
		scope := a.capture.Container
		if err := scope.Validate(); err != nil {
			return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("Container capture requires its own complete container scope")
		}
		target.Container = &scope
	default:
		return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("No capture target selected")
	}
	protocols := a.captureProtocolsSelected()
	if len(protocols) == 0 {
		return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("Select TCP and/or UDP")
	}
	durationText := strings.TrimSpace(a.capture.DurationText)
	if durationText == "" {
		durationText = "10"
	}
	secs, err := strconv.Atoi(durationText)
	if err != nil || secs < 1 || secs > 60 {
		return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("Duration must be 1-60 seconds")
	}
	var remoteAddr netip.Addr
	if raw := strings.TrimSpace(a.capture.RemoteAddr); raw != "" {
		addr, perr := netip.ParseAddr(raw)
		if perr != nil || addr.Zone() != "" {
			return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("Remote address must be a numeric IPv4 or IPv6 address")
		}
		remoteAddr = addr
	}
	var remotePort uint16
	if raw := strings.TrimSpace(a.capture.RemotePort); raw != "" {
		port, perr := strconv.ParseUint(raw, 10, 16)
		if perr != nil || port > 65535 {
			return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("Remote port must be 0-65535")
		}
		remotePort = uint16(port)
	}
	req := capture.CaptureRequest{
		Target:     target,
		Protocols:  protocols,
		Duration:   time.Duration(secs) * time.Second,
		RemoteAddr: remoteAddr,
		RemotePort: remotePort,
	}
	normalized, nerr := capture.NormalizeRequest(req)
	if nerr != nil {
		return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("Capture filters are invalid")
	}
	scopeReq, serr := scopeRequestForTarget(normalized.Target)
	if serr != nil {
		return capture.CaptureRequest{}, access.ScopeRequest{}, fmt.Errorf("Capture scope is incomplete")
	}
	return normalized, scopeReq, nil
}

func (a *App) startCapture() []Effect {
	normalized, scopeReq, err := validateCaptureConfig(a)
	if err != nil {
		a.capture.Error = err.Error()
		a.dirty = true
		return nil
	}
	if a.launcher == nil {
		a.capture.Error = "Helper unavailable — install process-manager-helper and configure /etc/sudoers.d/process-manager"
		a.dirty = true
		return nil
	}
	var suspend access.SuspendFunc
	if a.suspend != nil {
		suspend = access.SuspendFunc(a.suspend)
	}
	client, err := a.launcher.Open(context.Background(), scopeReq, suspend)
	if err != nil {
		msg, _ := approvalErrorDetails(err)
		a.capture.Error = msg
		a.dirty = true
		return nil
	}
	if client == nil {
		a.capture.Error = "Capture start failed — helper returned no session"
		a.dirty = true
		return nil
	}
	params := access.CaptureParams{
		Protocols:  append([]model.Transport(nil), normalized.Protocols...),
		Duration:   normalized.Duration,
		RemotePort: normalized.RemotePort,
	}
	if normalized.RemoteAddr.IsValid() {
		params.RemoteAddr = normalized.RemoteAddr.String()
	}
	startCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	startResult, events, err := client.StartCaptureInfo(startCtx, params)
	if err != nil {
		_ = client.Close()
		msg, _ := approvalErrorDetails(err)
		a.capture.Error = msg
		a.dirty = true
		return nil
	}
	if !startResult.Capabilities.Available {
		_ = client.Close()
		reason := "capture provider unavailable"
		if len(startResult.Capabilities.Reasons) > 0 && startResult.Capabilities.Reasons[0].Reason != "" {
			reason = startResult.Capabilities.Reasons[0].Reason
		}
		a.capture.Phase = CaptureUnavailable
		a.capture.Capabilities = startResult.Capabilities
		a.capture.UnavailableReason = reason
		a.capture.Error = ""
		a.capture.Client = nil
		a.capture.stream = nil
		a.capture.Summary = nil
		a.capture.Generation++
		a.dirty = true
		return nil
	}
	grant, _ := client.Grant()
	a.capture.Generation++
	gen := a.capture.Generation
	a.capture.Phase = CaptureRunning
	a.capture.Client = client
	a.capture.Grant = grant
	a.capture.Capabilities = startResult.Capabilities
	a.capture.Duration = startResult.Duration
	if a.capture.Duration <= 0 {
		a.capture.Duration = normalized.Duration
	}
	now := a.now
	if now.IsZero() {
		now = a.nowTime()
	}
	a.capture.StartedAt = now
	a.capture.EndsAt = now.Add(a.capture.Duration)
	a.capture.Summary = nil
	a.capture.Error = ""
	a.capture.UnavailableReason = ""
	a.capture.stream = events
	a.capture.streamClaimed = false
	a.capture.agg = capture.NewLimitedAggregator(capture.DefaultMaxFlows)
	a.capture.obsCount = 0
	a.capture.coverage = capture.Coverage{}
	a.capture.stopPrompt = false
	a.capture.stopping = false
	a.capture.Scroll = 0
	a.capture.LastEventAt = time.Time{}
	a.dirty = true
	return []Effect{CaptureStartEffect{Generation: gen}}
}

func (a *App) stopCapture() {
	if a.capture.Phase != CaptureRunning || a.capture.Client == nil || a.capture.stopping {
		return
	}
	a.capture.stopping = true
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.capture.Client.StopCapture(ctx); err != nil {
		a.capture.Error = "Could not request capture stop"
	}
	a.dirty = true
}

// ActivateCaptureStream hands the active capture event stream to the runtime
// (or a deterministic test) exactly once.
func (a *App) ActivateCaptureStream() (<-chan capture.Event, uint64, bool) {
	if a.capture.stream == nil || a.capture.streamClaimed || a.capture.Phase != CaptureRunning {
		return nil, 0, false
	}
	a.capture.streamClaimed = true
	return a.capture.stream, a.capture.Generation, true
}

func (a *App) applyCaptureStreamEvent(ev CaptureStreamEvent) []Effect {
	if !a.capture.Open || ev.Generation != a.capture.Generation {
		return nil
	}
	if ev.Closed {
		if a.capture.Phase == CaptureRunning && a.capture.Summary == nil {
			now := a.now
			if now.IsZero() {
				now = a.nowTime()
			}
			a.finishCapture(&capture.CaptureSummary{
				Reason:    capture.ReasonProviderError,
				Message:   "capture stream ended without summary",
				Provider:  a.capture.Capabilities.Provider,
				ByteScope: a.capture.Capabilities.ByteScope,
				StartedAt: a.capture.StartedAt,
				EndedAt:   now,
				Duration:  a.capture.Duration,
				Coverage:  a.capture.coverage,
			})
		}
		return nil
	}
	event := ev.Event
	if event.Summary != nil {
		a.finishCapture(event.Summary)
		return nil
	}
	if event.Observation != nil {
		if a.capture.agg == nil {
			a.capture.agg = capture.NewLimitedAggregator(capture.DefaultMaxFlows)
		}
		a.capture.agg.Add(*event.Observation)
		a.capture.obsCount++
		a.capture.LastEventAt = event.Observation.At
		a.dirty = true
	}
	if event.Coverage != nil {
		a.capture.coverage = *event.Coverage
		a.dirty = true
	}
	return nil
}

func (a *App) finishCapture(summary *capture.CaptureSummary) {
	if a.capture.Phase != CaptureRunning && a.capture.Phase != CaptureConfig {
		return
	}
	s := *summary
	if s.StartedAt.IsZero() {
		s.StartedAt = a.capture.StartedAt
	}
	if s.EndedAt.IsZero() {
		s.EndedAt = a.now
		if s.EndedAt.IsZero() {
			s.EndedAt = a.nowTime()
		}
	}
	if s.Duration == 0 {
		s.Duration = a.capture.Duration
	}
	if s.Provider == "" {
		s.Provider = a.capture.Capabilities.Provider
	}
	if s.ByteScope == "" {
		s.ByteScope = a.capture.Capabilities.ByteScope
	}
	a.capture.Summary = &s
	a.capture.coverage = s.Coverage
	a.capture.Phase = CaptureFinished
	a.capture.stopPrompt = false
	a.capture.stopping = false
	if a.capture.Client != nil {
		_ = a.capture.Client.Close()
		a.capture.Client = nil
	}
	a.capture.stream = nil
	var flows []capture.Flow
	if a.capture.agg != nil {
		flows = a.capture.agg.Flows()
	}
	sortCaptureFlows(flows)
	obs := a.capture.obsCount
	if s.Observations > obs {
		obs = s.Observations
	}
	a.captureRetained = &CaptureResult{
		TargetKind:   a.capture.TargetKind,
		TargetLabel:  a.captureTargetLabel(),
		ScopeLine:    a.captureScopeLine(),
		Protocols:    a.captureProtocolsLabel(),
		Duration:     s.Duration,
		ByteScope:    s.ByteScope,
		StartedAt:    s.StartedAt,
		EndedAt:      s.EndedAt,
		Summary:      s,
		Flows:        append([]capture.Flow(nil), flows...),
		Observations: obs,
		Coverage:     s.Coverage,
		Message:      s.Message,
	}
	a.dirty = true
}

func (a *App) closeCaptureView(retain bool) {
	if a.capture.Client != nil {
		_ = a.capture.Client.Close()
	}
	if retain && a.captureRetained != nil {
		// Retained result remains available in memory until app exit or Clear.
	}
	a.capture = CaptureView{}
	a.dirty = true
}

// clearCaptureResults discards the retained in-memory capture results.
func (a *App) clearCaptureResults() {
	a.captureRetained = nil
	a.capture.agg = nil
	a.dirty = true
}

// ClearCaptureResults discards retained results (Clear action/API).
func (a *App) ClearCaptureResults() { a.clearCaptureResults() }

// closeAll releases camera/helper sessions on app quit or exit.
func (a *App) closeAll(reason string) {
	if a.capture.Client != nil {
		_ = a.capture.Client.Close()
		a.capture.Client = nil
	}
	a.capture.stream = nil
	if a.capture.Open {
		a.capture.Open = false
		a.capture.Phase = CaptureClosed
	}
	a.clearCaptureResults()
	if a.session != nil {
		a.endSession(reason)
	}
	a.approval.Open = false
	a.approval.Phase = ApprovalClosed
	a.closeActionResources()
	a.dirty = true
}

// Close releases all helper/capture resources on app exit.
func (a *App) Close() { a.closeAll("app exit") }

// CaptureState returns a shallow copy of the capture state for display/tests.
func (a *App) CaptureState() CaptureView { return a.capture }

// CaptureOpen reports whether the capture modal/result view is active.
func (a *App) CaptureOpen() bool { return a.capture.Open }

// CapturePhase returns the current capture phase.
func (a *App) CapturePhase() CapturePhase { return a.capture.Phase }

// CaptureSummary returns the terminal capture summary if present.
func (a *App) CaptureSummary() *capture.CaptureSummary {
	if a.capture.Summary == nil {
		return nil
	}
	s := *a.capture.Summary
	return &s
}

// CaptureFlows returns the retained flows sorted by total bytes desc.
func (a *App) CaptureFlows() []capture.Flow {
	if a.captureRetained != nil {
		flows := append([]capture.Flow(nil), a.captureRetained.Flows...)
		sortCaptureFlows(flows)
		return flows
	}
	return a.captureFlowList()
}

// CaptureRetained returns the last retained result, even after closing the view.
func (a *App) CaptureRetained() *CaptureResult {
	if a.captureRetained == nil {
		return nil
	}
	out := *a.captureRetained
	out.Flows = append([]capture.Flow(nil), a.captureRetained.Flows...)
	return &out
}

// CaptureCapabilities returns capabilities reported before capture started.
func (a *App) CaptureCapabilities() capture.Capabilities {
	c := a.capture.Capabilities
	c.Reasons = append([]model.Reading[string](nil), c.Reasons...)
	return c
}
