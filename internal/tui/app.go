package tui

import (
	"fmt"
	"time"

	"github.com/mmgghh/process-manager/internal/access"
	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/proxy"
	"github.com/mmgghh/process-manager/internal/search"
)

const wideLayoutMinCols = 110

type InputMode int

const (
	inputNone InputMode = iota
	inputSearch
	inputFilter
	inputProxyEndpoint
)

type FocusArea int

const (
	focusList FocusArea = iota
	focusDetail
)

const (
	detailTabOverview = iota
	detailTabThreads
	detailTabSockets
	detailTabDocker
	detailTabProxy
	detailTabCount
)

// SortKey selects the quick sort field.
type SortKey int

const (
	SortCPU SortKey = iota
	SortRAM
	SortSwap
)

func (k SortKey) String() string {
	switch k {
	case SortRAM:
		return "ram"
	case SortSwap:
		return "swap"
	default:
		return "cpu%"
	}
}

// Filters holds the Processes lens filters.
type Filters struct {
	Owner     string
	Unit      string
	State     string
	RecentCPU bool
	Container string
}

// Active reports whether any filter is set.
func (f Filters) Active() bool {
	return f.Owner != "" || f.Unit != "" || f.State != "" || f.RecentCPU || f.Container != ""
}

// AppOptions configures App construction.
type AppOptions struct {
	Width, Height       int
	Theme               Theme
	Now                 func() time.Time
	Hostname            string
	InitialSnapshot     *model.ProcessSnapshot
	InitialSockets      *model.SocketSnapshot
	InitialOwners       model.OwnerMap
	InitialRates        *model.RateSnapshot
	InitialContainers   *model.ContainerSnapshot
	InitialDockerStatus []model.DockerEngineStatus
	InitialProxyEnv     *model.ProxyEnvReading
	ProxyResolver       proxy.HostResolver
	// Launcher opens optional root-only helper scopes after approval.
	Launcher access.Launcher
	// Suspend temporarily releases the terminal during sudo/helper launch and
	// returns the paired resume callback.
	Suspend func() func()
	// OperatorUID overrides the effective UID used for local/helper elevation
	// decisions. Zero uses the current process effective UID.
	OperatorUID uint32
}

// App holds pure interactive UI state. Update consumes events and returns
// effects; Render draws into a Surface without touching a terminal.
type App struct {
	width, height int
	theme         Theme
	clock         func() time.Time
	now           time.Time
	hostname      string

	lens         collector.ViewID
	snapshot     model.ProcessSnapshot
	haveSnapshot bool
	lastObserved time.Time

	paused     bool
	query      search.Query
	filters    Filters
	sortKey    SortKey
	reverse    bool
	tree       bool
	showKernel bool

	selected       model.ProcessID
	cachedSelected model.Process
	hasCached      bool
	selectedPos    int

	detail             model.ProcessDetail
	detailID           model.ProcessID
	detailLoaded       bool
	threads            model.ThreadList
	threadsLoaded      bool
	detailTab          int
	focus              FocusArea
	argvVisible        bool
	threadScroll       int
	listScroll         int
	detailSocketIndex  int
	detailSocketScroll int

	// Network and container snapshots supplied by the async coordinator.
	sockets        model.SocketSnapshot
	haveSockets    bool
	socketOwners   model.OwnerMap
	socketRates    model.RateSnapshot
	haveRates      bool
	containers     model.ContainerSnapshot
	haveContainers bool
	dockerStatuses []model.DockerEngineStatus

	// Ports lens state.
	portQuery           search.Query
	portFilters         PortFilters
	portRows            []portRow
	visibleSockets      []model.SocketID
	socketSelectablePos []int
	selectedSocket      model.SocketID
	hasSelectedSocket   bool
	socketPos           int
	portListScroll      int

	// Proxy evidence and operator-supplied endpoints.
	proxyEnv            model.ProxyEnvReading
	proxyEnvFor         model.ProcessID
	haveProxyEnv        bool
	proxyKnown          []proxy.KnownEndpoint
	proxyEvidence       model.ProxyEvidence
	proxyResolver       proxy.HostResolver
	proxyResolveEnabled bool
	proxyInput          string
	proxyInputErr       string

	// Navigation history, container detail overlay, and container picker.
	history         []navState
	containerOpen   bool
	containerOpenID string
	picker          *ContainerPicker

	// Optional helper approval, scoped active session, and capture UX.
	launcher             access.Launcher
	suspend              func() func()
	approval             ApproveView
	session              *helperSession
	sessionReason        string
	sessionStatus        string
	viewGen              uint64
	sessionFetchInFlight bool
	helperDetail         *model.ProcessDetail
	helperDetailTarget   model.ProcessID
	helperThreads        *model.ThreadList
	helperThreadsTarget  model.ProcessID
	helperProxy          *model.ProxyEnvReading
	helperProxyTarget    model.ProcessID
	helperSockets        *model.SocketSnapshot
	helperOwners         model.OwnerMap
	helperContainers     *model.ContainerSnapshot
	capture              CaptureView
	captureRetained      *CaptureResult

	operatorUID uint32
	action      ActionView

	actionGen               uint64
	actionExecutionPending  bool
	actionTargetKey         string
	actionProcess           model.Process
	actionHasProcess        bool
	actionContainer         model.Container
	actionContainerTarget   model.ContainerTarget
	actionHasContainer      bool
	actionContainerOverlay  bool
	actionContainerComplete bool

	inputMode   InputMode
	searchField int
	filterField int
	helpOpen    bool
	focused     bool

	rows          []tableRow
	visibleIDs    []model.ProcessID
	selectablePos []int
	matchCount    int
	totalCount    int

	seenGen map[collector.Scope]uint64
	dirty   bool
}

// NewApp creates an App. Zero options select 80x24, DefaultTheme, time.Now,
// and hostname "localhost".
func NewApp(opts AppOptions) *App {
	width, height := opts.Width, opts.Height
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}
	theme := opts.Theme
	if theme.Name() == "" {
		theme = DefaultTheme()
	}
	clock := opts.Now
	if clock == nil {
		clock = time.Now
	}
	hostname := opts.Hostname
	if hostname == "" {
		hostname = "localhost"
	}
	app := &App{
		width:             width,
		height:            height,
		theme:             theme,
		clock:             clock,
		now:               clock(),
		hostname:          hostname,
		lens:              collector.ViewProcesses,
		focused:           true,
		seenGen:           make(map[collector.Scope]uint64),
		selectedPos:       -1,
		socketPos:         -1,
		proxyResolver:     opts.ProxyResolver,
		launcher:          opts.Launcher,
		suspend:           opts.Suspend,
		operatorUID:       opts.OperatorUID,
		viewGen:           1,
		detailSocketIndex: -1,
		dirty:             true,
	}
	if opts.InitialSnapshot != nil {
		_ = app.applySnapshot(*opts.InitialSnapshot)
	}
	if opts.InitialSockets != nil {
		app.sockets = *opts.InitialSockets
		app.haveSockets = true
	}
	if opts.InitialOwners != nil {
		app.socketOwners = opts.InitialOwners
	}
	if opts.InitialRates != nil {
		app.socketRates = *opts.InitialRates
		app.haveRates = true
	}
	if opts.InitialContainers != nil {
		app.containers = *opts.InitialContainers
		app.haveContainers = true
	}
	app.dockerStatuses = append([]model.DockerEngineStatus(nil), opts.InitialDockerStatus...)
	if opts.InitialProxyEnv != nil {
		env := *opts.InitialProxyEnv
		env.Settings = proxy.SanitizeSettings(env.Settings)
		app.proxyEnv = env
		app.proxyEnvFor = app.selected
		app.haveProxyEnv = true
	}
	app.rebuildPortRows()
	app.refreshProxyEvidence()
	return app
}

// Lens returns the active lens.
func (a *App) Lens() collector.ViewID { return a.lens }

// Paused reports whether automatic updates are paused.
func (a *App) Paused() bool { return a.paused }

// InputActive reports whether a search or filter input mode is open.
func (a *App) InputActive() bool { return a.inputMode != inputNone }

// Query returns the active lens search query.
func (a *App) Query() search.Query {
	if a.lens == collector.ViewPorts {
		return a.portQuery
	}
	return a.query
}

// SocketsSnapshot returns the last accepted socket snapshot.
func (a *App) SocketsSnapshot() model.SocketSnapshot { return a.sockets }

// ContainersSnapshot returns the last accepted container snapshot.
func (a *App) ContainersSnapshot() model.ContainerSnapshot { return a.containers }

// DockerStatuses returns the last engine discovery statuses.
func (a *App) DockerStatuses() []model.DockerEngineStatus {
	return append([]model.DockerEngineStatus(nil), a.dockerStatuses...)
}

// Target returns the shared capture target for the current selection.
func (a *App) Target() model.CaptureTarget { return a.CaptureTarget() }

// Picker returns the reusable container picker.
func (a *App) Picker() *ContainerPicker { return a.picker }

// HistoryDepth returns the cross-lens navigation history depth.
func (a *App) HistoryDepth() int { return len(a.history) }

// SelectedID returns the selected process identity.
func (a *App) SelectedID() model.ProcessID { return a.selected }

// VisibleIDs returns the selectable process identities in display order.
func (a *App) VisibleIDs() []model.ProcessID {
	out := make([]model.ProcessID, len(a.visibleIDs))
	copy(out, a.visibleIDs)
	return out
}

// RowCount returns the number of matched selectable rows (excluding tree context).
func (a *App) RowCount() int { return a.matchCount }

// TotalCount returns the number of processes in the current snapshot.
func (a *App) TotalCount() int { return a.totalCount }

// SortName returns a short description of the active sort mode.
func (a *App) SortName() string {
	dir := "desc"
	if a.reverse {
		dir = "asc"
	}
	return a.sortKey.String() + " " + dir
}

// UpdateGeneration returns the highest accepted generation for a scope.
func (a *App) UpdateGeneration(scope collector.Scope) uint64 { return a.seenGen[scope] }

// Dirty reports whether the next frame needs rendering.
func (a *App) Dirty() bool { return a.dirty }

// ClearDirty clears the dirty flag after a render.
func (a *App) ClearDirty() { a.dirty = false }

func (a *App) markDirty() { a.dirty = true }

func (a *App) nowTime() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

// Update consumes one event and returns requested effects.
func (a *App) Update(ev Event) []Effect {
	switch e := ev.(type) {
	case KeyEvent:
		if !e.When.IsZero() {
			a.now = e.When
		} else {
			a.now = a.nowTime()
		}
		return a.handleKey(e)
	case TickEvent:
		if !e.Now.IsZero() {
			a.now = e.Now
		} else {
			a.now = a.nowTime()
		}
		a.dirty = true
		if a.capture.Open && a.capture.Phase == CaptureRunning {
			a.clampCaptureScroll()
		}
		return a.tickSession(a.now)
	case ResizeEvent:
		if e.Width > 0 && e.Height > 0 {
			a.width, a.height = e.Width, e.Height
		}
		a.dirty = true
		return nil
	case FocusEvent:
		a.focused = e.Focused
		if e.Focused {
			a.dirty = true
		}
		return nil
	case UpdateEvent:
		return a.applyCollectorUpdate(e.Update)
	case SessionResultEvent:
		return a.applySessionResult(e)
	case HeartbeatResultEvent:
		return a.applyHeartbeatResult(e)
	case CaptureStreamEvent:
		return a.applyCaptureStreamEvent(e)
	case ActionResultEvent:
		return a.ApplyActionResult(e)
	default:
		return nil
	}
}

func (a *App) applyCollectorUpdate(up collector.Update) []Effect {
	if up.View != "" && up.View != a.lens {
		return nil
	}
	seen := a.seenGen[up.Scope]
	if up.Generation < seen {
		return nil
	}
	if up.Generation > seen {
		a.seenGen[up.Scope] = up.Generation
	}
	switch up.Scope {
	case collector.ScopeList:
		if up.Snapshot == nil {
			return nil
		}
		snap := *up.Snapshot
		if snap.ObservedAt.IsZero() && !up.ObservedAt.IsZero() {
			snap.ObservedAt = up.ObservedAt
		}
		return a.applySnapshot(snap)
	case collector.ScopeDetail:
		if up.Target.IsZero() || up.Target != a.selected {
			return nil
		}
		if up.Detail != nil {
			a.detail = *up.Detail
			a.detailID = up.Target
			a.detailLoaded = true
			if a.detail.Process.ID == up.Target && (a.detail.Process.Name != "" || a.detail.Process.State != "" || a.detail.Process.Exe.State == model.Measured) {
				a.cachedSelected = a.detail.Process
				a.hasCached = true
			}
		}
		if up.Threads != nil {
			a.threads = *up.Threads
			a.threadsLoaded = true
			a.clampThreadScroll()
		}
		if up.ProxyEnv != nil {
			a.proxyEnv = *up.ProxyEnv
			a.proxyEnv.Settings = proxy.SanitizeSettings(a.proxyEnv.Settings)
			a.proxyEnvFor = up.Target
			a.haveProxyEnv = true
			a.refreshProxyEvidence()
		}
		a.dirty = true
		return nil
	case collector.ScopeSockets:
		if up.Sockets != nil {
			a.sockets = *up.Sockets
			a.haveSockets = true
		}
		if up.Owners != nil {
			a.socketOwners = up.Owners
		} else if up.Sockets != nil {
			a.socketOwners = model.OwnerMap{}
		}
		if up.Rates != nil {
			a.socketRates = *up.Rates
			a.haveRates = true
		} else {
			a.haveRates = false
		}
		a.rebuildPortRows()
		a.refreshProxyEvidence()
		a.dirty = true
		return nil
	case collector.ScopeContainer:
		if up.Containers != nil {
			a.containers = *up.Containers
			a.haveContainers = true
		}
		a.dockerStatuses = append([]model.DockerEngineStatus(nil), up.DockerStatuses...)
		if a.picker != nil && a.picker.IsOpen() {
			a.picker.Open(a.containers.Containers)
		}
		a.rebuildRows()
		a.rebuildPortRows()
		a.refreshProxyEvidence()
		a.dirty = true
		return nil
	default:
		return nil
	}
}

func findExited(slice []model.Process, id model.ProcessID) (model.Process, bool) {
	for _, p := range slice {
		if p.ID == id {
			return p, true
		}
	}
	return model.Process{}, false
}

func (a *App) applySnapshot(snap model.ProcessSnapshot) []Effect {
	live := make(map[model.ProcessID]model.Process, len(snap.Processes))
	for _, p := range snap.Processes {
		live[p.ID] = p
	}
	if !a.selected.IsZero() {
		if p, ok := live[a.selected]; ok {
			a.cachedSelected = p
			a.hasCached = true
		} else if ex, ok := findExited(snap.Exited, a.selected); ok {
			a.cachedSelected = ex
			a.hasCached = true
		} else if a.hasCached && a.cachedSelected.ID == a.selected {
			cached := a.cachedSelected
			cached.RowState = model.Exited
			if cached.Reason == "" {
				cached.Reason = "process exited"
			}
			a.cachedSelected = cached
		}
	}
	a.snapshot = snap
	a.haveSnapshot = true
	if !snap.ObservedAt.IsZero() {
		a.lastObserved = snap.ObservedAt
	} else if !a.now.IsZero() {
		a.lastObserved = a.now
	}
	return a.rebuildRows()
}

func (a *App) detailVisible() bool {
	return a.width >= wideLayoutMinCols || a.focus == focusDetail
}

func (a *App) clearDetail() {
	a.detail = model.ProcessDetail{}
	a.detailID = model.ProcessID{}
	a.detailLoaded = false
	a.threads = model.ThreadList{}
	a.threadsLoaded = false
	a.threadScroll = 0
	a.detailSocketIndex = 0
	a.detailSocketScroll = 0
}

func (a *App) resetProxyForTarget() {
	a.proxyEnv = model.ProxyEnvReading{}
	a.proxyEnvFor = model.ProcessID{}
	a.haveProxyEnv = false
	a.refreshProxyEvidence()
}

func (a *App) handleKey(ev KeyEvent) []Effect {
	if ev.Key == KeyCtrlC {
		a.closeAll("quit")
		return []Effect{QuitEffect{}}
	}
	if a.approval.Open {
		return a.handleApprovalKey(ev)
	}
	if a.capture.Open {
		return a.handleCaptureKey(ev)
	}
	if a.picker != nil && a.picker.IsOpen() {
		id, accepted, changed := a.picker.Update(ev)
		if accepted {
			return a.OpenContainer(id)
		}
		if changed {
			a.dirty = true
		}
		return nil
	}
	if a.helpOpen {
		if ev.Key == KeyEsc || (ev.Key == KeyRune && ev.Rune == '?') {
			a.helpOpen = false
			a.dirty = true
			return nil
		}
		if ev.Key == KeyRune && ev.Rune == 'q' {
			a.closeAll("quit")
			return []Effect{QuitEffect{}}
		}
		return nil
	}
	if a.inputMode != inputNone {
		return a.handleInputKey(ev)
	}
	if a.action.Open {
		return a.handleActionKey(ev)
	}
	if a.containerOpen {
		switch ev.Key {
		case KeyEsc:
			if state, ok := a.popNavState(); ok {
				return a.restoreNavState(state)
			}
			a.noteViewChange("navigation")
			a.containerOpen = false
			a.containerOpenID = ""
			a.dirty = true
			return nil
		case KeyRune:
			switch ev.Rune {
			case '1':
				return a.switchLens(collector.ViewProcesses)
			case '2':
				return a.switchLens(collector.ViewPorts)
			case 'a':
				return a.openApprovalModal()
			case 'c':
				return a.openCaptureModal()
			case 'R':
				if a.session != nil {
					a.endSession("revoked")
				}
				return nil
			case 'x':
				return a.openActionModal()
			case 'q':
				a.closeAll("quit")
				return []Effect{QuitEffect{}}
			}
		}
		return nil
	}
	switch ev.Key {
	case KeyUp:
		return a.handleUp()
	case KeyDown:
		return a.handleDown()
	case KeyPgUp:
		return a.handlePage(-1)
	case KeyPgDn:
		return a.handlePage(1)
	case KeyHome:
		return a.handleHome()
	case KeyEnd:
		return a.handleEnd()
	case KeyEnter:
		return a.handleEnter()
	case KeyEsc:
		return a.handleEscape()
	case KeyTab:
		return a.handleTab(1)
	case KeyBacktab:
		return a.handleTab(-1)
	case KeyRune:
		return a.handleNormalRune(ev.Rune)
	case KeyLeft, KeyRight:
		return nil
	default:
		return nil
	}
}

func (a *App) handleNormalRune(r rune) []Effect {
	switch r {
	case '1':
		return a.switchLens(collector.ViewProcesses)
	case '2':
		return a.switchLens(collector.ViewPorts)
	case '/':
		a.inputMode = inputSearch
		a.searchField = 0
		a.dirty = true
		return nil
	case 'f':
		a.inputMode = inputFilter
		a.filterField = 0
		a.dirty = true
		return nil
	case 's':
		if a.lens != collector.ViewProcesses {
			return nil
		}
		a.sortKey = (a.sortKey + 1) % 3
		a.dirty = true
		return a.rebuildRows()
	case 'j':
		if a.lens == collector.ViewPorts {
			return a.movePortSelection(1)
		}
		if a.focus == focusDetail && a.detailTab == detailTabThreads {
			return a.handleDown()
		}
		if a.focus == focusDetail && a.detailTab == detailTabSockets {
			return a.handleDown()
		}
		return a.moveSelection(1)
	case 'k':
		if a.lens == collector.ViewPorts {
			return a.movePortSelection(-1)
		}
		if a.focus == focusDetail && (a.detailTab == detailTabThreads || a.detailTab == detailTabSockets) {
			return a.handleUp()
		}
		if a.showKernel || a.hasKernelThreads() {
			a.showKernel = !a.showKernel
			a.dirty = true
			return a.rebuildRows()
		}
		return a.moveSelection(-1)
	case 'K':
		if a.lens != collector.ViewProcesses {
			return nil
		}
		a.showKernel = !a.showKernel
		a.dirty = true
		return a.rebuildRows()
	case 'S':
		if a.lens != collector.ViewProcesses {
			return nil
		}
		a.reverse = !a.reverse
		a.dirty = true
		return a.rebuildRows()
	case 't':
		if a.lens != collector.ViewProcesses {
			return nil
		}
		a.tree = !a.tree
		a.dirty = true
		return a.rebuildRows()
	case ' ':
		a.paused = !a.paused
		a.dirty = true
		return []Effect{PauseEffect{Paused: a.paused}}
	case 'r':
		if a.lens == collector.ViewPorts {
			a.dirty = true
			return []Effect{RefreshEffect{Scope: collector.ScopeSockets}, RefreshEffect{Scope: collector.ScopeContainer}}
		}
		effects := []Effect{RefreshEffect{Scope: collector.ScopeList}}
		if a.detailVisible() && !a.selected.IsZero() {
			effects = append(effects, RefreshEffect{Scope: collector.ScopeDetail})
		}
		effects = append(effects, RefreshEffect{Scope: collector.ScopeSockets}, RefreshEffect{Scope: collector.ScopeContainer})
		a.dirty = true
		return effects
	case 'a':
		return a.openApprovalModal()
	case 'c':
		return a.openCaptureModal()
	case 'x':
		return a.openActionModal()
	case 'R':
		if a.session != nil {
			a.endSession("revoked")
			return nil
		}
		return nil
	case 'v':
		if a.lens == collector.ViewProcesses && !a.selected.IsZero() {
			a.argvVisible = !a.argvVisible
			a.dirty = true
		}
		return nil
	case 'C':
		return a.openContainerForSelectedProcess()
	case 'e':
		if a.lens == collector.ViewProcesses && a.focus == focusDetail && a.detailTab == detailTabProxy && !a.selected.IsZero() {
			a.inputMode = inputProxyEndpoint
			a.proxyInput = ""
			a.proxyInputErr = ""
			a.dirty = true
		}
		return nil
	case 'd':
		if a.lens == collector.ViewProcesses && a.focus == focusDetail && a.detailTab == detailTabProxy && !a.selected.IsZero() {
			a.ResolveProxyEndpoints(nil)
		}
		return nil
	case '?':
		a.helpOpen = true
		a.dirty = true
		return nil
	case 'q':
		a.closeAll("quit")
		return []Effect{QuitEffect{}}
	}
	return nil
}

func (a *App) switchLens(view collector.ViewID) []Effect {
	if a.lens == view {
		return nil
	}
	a.noteViewChange("navigation")
	a.lens = view
	a.focus = focusList
	a.argvVisible = false
	a.helpOpen = false
	a.containerOpen = false
	a.containerOpenID = ""
	a.history = nil
	if a.picker != nil {
		a.picker.Close()
	}
	a.clearDetail()
	if view == collector.ViewPorts {
		a.rebuildPortRows()
	}
	a.dirty = true
	return []Effect{ViewEffect{View: view}}
}

func (a *App) hasKernelThreads() bool {
	for _, p := range a.snapshot.Processes {
		if p.KernelThread {
			return true
		}
	}
	return false
}

func (a *App) detailSockets() []portRow {
	proc, ok := a.selectedProcess()
	if !ok {
		return nil
	}
	return a.processSocketRows(proc)
}

func (a *App) clampDetailSocketIndex() {
	rows := a.detailSockets()
	if len(rows) == 0 {
		a.detailSocketIndex = 0
		a.detailSocketScroll = 0
		return
	}
	if a.detailSocketIndex < 0 {
		a.detailSocketIndex = 0
	}
	if a.detailSocketIndex >= len(rows) {
		a.detailSocketIndex = len(rows) - 1
	}
}

func (a *App) moveDetailSocket(delta int) []Effect {
	rows := a.detailSockets()
	if len(rows) == 0 {
		return nil
	}
	a.clampDetailSocketIndex()
	a.detailSocketIndex += delta
	if a.detailSocketIndex < 0 {
		a.detailSocketIndex = 0
	}
	if a.detailSocketIndex >= len(rows) {
		a.detailSocketIndex = len(rows) - 1
	}
	a.dirty = true
	return nil
}

func (a *App) handleUp() []Effect {
	if a.focus == focusDetail {
		switch a.detailTab {
		case detailTabThreads:
			a.threadScroll--
			a.clampThreadScroll()
			a.dirty = true
			return nil
		case detailTabSockets:
			return a.moveDetailSocket(-1)
		}
	}
	if a.lens == collector.ViewPorts {
		return a.movePortSelection(-1)
	}
	return a.moveSelection(-1)
}

func (a *App) handleDown() []Effect {
	if a.focus == focusDetail {
		switch a.detailTab {
		case detailTabThreads:
			a.threadScroll++
			a.clampThreadScroll()
			a.dirty = true
			return nil
		case detailTabSockets:
			return a.moveDetailSocket(1)
		}
	}
	if a.lens == collector.ViewPorts {
		return a.movePortSelection(1)
	}
	return a.moveSelection(1)
}

func (a *App) handlePage(dir int) []Effect {
	if a.focus == focusDetail {
		switch a.detailTab {
		case detailTabThreads:
			page := a.threadPage()
			a.threadScroll += dir * page
			a.clampThreadScroll()
			a.dirty = true
			return nil
		case detailTabSockets:
			return a.moveDetailSocket(dir * 8)
		}
	}
	if a.lens == collector.ViewPorts {
		return a.movePortPage(dir)
	}
	page := a.listPageRows()
	if page < 1 {
		page = 1
	}
	if len(a.selectablePos) > 0 {
		newPos := a.selectedPos + dir*page
		if newPos < 0 {
			newPos = 0
		}
		if newPos >= len(a.selectablePos) {
			newPos = len(a.selectablePos) - 1
		}
		return a.selectPos(newPos)
	}
	return nil
}

func (a *App) handleHome() []Effect {
	if a.focus == focusDetail {
		switch a.detailTab {
		case detailTabThreads:
			a.threadScroll = 0
			a.dirty = true
			return nil
		case detailTabSockets:
			a.detailSocketIndex = 0
			a.detailSocketScroll = 0
			a.dirty = true
			return nil
		}
	}
	if a.lens == collector.ViewPorts {
		return a.selectPortHome()
	}
	if len(a.selectablePos) > 0 {
		return a.selectPos(0)
	}
	return nil
}

func (a *App) handleEnd() []Effect {
	if a.focus == focusDetail {
		switch a.detailTab {
		case detailTabThreads:
			a.threadScroll = len(a.threads.Threads)
			a.clampThreadScroll()
			a.dirty = true
			return nil
		case detailTabSockets:
			rows := a.detailSockets()
			if len(rows) > 0 {
				a.detailSocketIndex = len(rows) - 1
			}
			a.dirty = true
			return nil
		}
	}
	if a.lens == collector.ViewPorts {
		return a.selectPortEnd()
	}
	if len(a.selectablePos) > 0 {
		return a.selectPos(len(a.selectablePos) - 1)
	}
	return nil
}

func (a *App) handleEnter() []Effect {
	if a.lens == collector.ViewPorts {
		return a.inspectSelectedPort()
	}
	if a.focus == focusDetail {
		switch a.detailTab {
		case detailTabSockets:
			rows := a.detailSockets()
			a.clampDetailSocketIndex()
			if len(rows) == 0 {
				return nil
			}
			row := rows[a.detailSocketIndex]
			return a.jumpToPortsForSocket(row.socket.ID, row.socket.ID.Local.Port())
		case detailTabDocker:
			return a.openContainerForSelectedProcess()
		}
		return nil
	}
	if a.selected.IsZero() {
		return nil
	}
	a.focus = focusDetail
	a.dirty = true
	effects := []Effect{}
	if !a.detailLoaded || a.detailID != a.selected || !a.threadsLoaded {
		effects = append(effects, RefreshEffect{Scope: collector.ScopeDetail})
	}
	if a.detailTab == detailTabSockets {
		effects = append(effects, RefreshEffect{Scope: collector.ScopeSockets})
	} else if a.detailTab == detailTabDocker {
		effects = append(effects, RefreshEffect{Scope: collector.ScopeContainer})
	}
	return effects
}

func (a *App) handleEscape() []Effect {
	if state, ok := a.popNavState(); ok {
		return a.restoreNavState(state)
	}
	if a.lens == collector.ViewPorts {
		if a.portQuery.Text != "" || a.portQuery.MatchCase || a.portQuery.ExactName || a.portFilters.Active() {
			a.portQuery = search.Query{}
			a.portFilters = PortFilters{}
			a.dirty = true
			return a.rebuildPortRowsEffects()
		}
	} else if a.query.Text != "" || a.query.MatchCase || a.query.ExactName || a.filters.Active() {
		a.query = search.Query{}
		a.filters = Filters{}
		a.dirty = true
		return a.rebuildRows()
	}
	if a.focus == focusDetail {
		a.focus = focusList
		a.argvVisible = false
		a.dirty = true
		return nil
	}
	if a.lens != collector.ViewProcesses {
		return a.switchLens(collector.ViewProcesses)
	}
	return nil
}

func (a *App) rebuildPortRowsEffects() []Effect {
	a.rebuildPortRows()
	return nil
}

func (a *App) handleTab(dir int) []Effect {
	if a.focus != focusDetail {
		return nil
	}
	a.detailTab = (a.detailTab + dir + detailTabCount) % detailTabCount
	a.dirty = true
	if a.selected.IsZero() {
		return nil
	}
	var effects []Effect
	if !a.detailLoaded || a.detailID != a.selected || (a.detailTab == detailTabThreads && !a.threadsLoaded) {
		effects = append(effects, RefreshEffect{Scope: collector.ScopeDetail})
	}
	switch a.detailTab {
	case detailTabSockets:
		effects = append(effects, RefreshEffect{Scope: collector.ScopeSockets})
		a.clampDetailSocketIndex()
	case detailTabDocker:
		effects = append(effects, RefreshEffect{Scope: collector.ScopeContainer})
	case detailTabProxy:
		effects = append(effects, RefreshEffect{Scope: collector.ScopeDetail})
	}
	return effects
}

func (a *App) moveSelection(delta int) []Effect {
	if len(a.selectablePos) == 0 {
		return nil
	}
	pos := a.selectedPos
	if pos < 0 {
		pos = 0
	}
	pos += delta
	if pos < 0 {
		pos = 0
	}
	if pos >= len(a.selectablePos) {
		pos = len(a.selectablePos) - 1
	}
	return a.selectPos(pos)
}

func (a *App) selectPos(pos int) []Effect {
	if len(a.selectablePos) == 0 || pos < 0 || pos >= len(a.selectablePos) {
		return nil
	}
	idx := a.selectablePos[pos]
	if idx < 0 || idx >= len(a.rows) {
		return nil
	}
	row := a.rows[idx]
	id := row.proc.ID
	a.selectedPos = pos
	if id == a.selected {
		return nil
	}
	a.noteViewChange("selection changed")
	a.selected = id
	a.cachedSelected = row.proc
	a.hasCached = true
	a.argvVisible = false
	a.clearDetail()
	a.resetProxyForTarget()
	a.dirty = true
	effects := []Effect{TargetEffect{ID: id}}
	if a.detailVisible() {
		effects = append(effects, RefreshEffect{Scope: collector.ScopeDetail})
	}
	return effects
}

func (a *App) listPageRows() int {
	if a.width >= wideLayoutMinCols {
		n := a.height - 6
		if n < 1 {
			n = 1
		}
		return n
	}
	n := a.height - 7
	if n < 1 {
		n = 1
	}
	return n
}

func (a *App) mainHeight() int {
	h := a.height - 5
	if h < 0 {
		h = 0
	}
	return h
}

func (a *App) threadPage() int {
	if n := a.visibleThreadRows(); n > 0 {
		return n
	}
	return 1
}

func (a *App) visibleThreadRows() int {
	n := a.height - 10
	if n < 1 {
		n = 1
	}
	return n
}

func (a *App) clampThreadScroll() {
	max := len(a.threads.Threads) - a.visibleThreadRows()
	if max < 0 {
		max = 0
	}
	if a.threadScroll < 0 {
		a.threadScroll = 0
	}
	if a.threadScroll > max {
		a.threadScroll = max
	}
}

// Render draws the current UI state into dst. Layout is deterministic and
// uses only Surface methods.
func (a *App) Render(dst *Surface) {
	if dst == nil {
		return
	}
	w, h := dst.Size()
	if w <= 0 || h <= 0 {
		return
	}
	if w != a.width || h != a.height {
		a.width, a.height = w, h
	}
	dst.Clear(a.theme.Text)
	if a.helpOpen {
		a.renderHelp(dst)
		return
	}
	if a.approval.Open {
		a.renderApproval(dst)
		return
	}
	if a.capture.Open {
		a.renderCapture(dst)
		return
	}
	if a.picker != nil && a.picker.IsOpen() {
		a.renderPicker(dst)
		return
	}
	if a.action.Open {
		a.renderAction(dst)
		return
	}
	a.renderHeader(dst)
	if h > 1 {
		a.renderBar(dst)
	}
	if h > 2 {
		a.renderTargetBar(dst, 2, w)
	}
	if h > 3 {
		dst.Fill(0, 3, w, 1, "-", a.theme.Rule)
		a.renderFooter(dst)
	}
	mainY := 4
	mainH := h - 5
	if mainH < 0 {
		mainH = 0
	}
	if mainH == 0 {
		return
	}
	if a.containerOpen {
		a.renderContainerDetail(dst, 0, mainY, w, mainH)
		return
	}
	if a.lens == collector.ViewPorts {
		a.renderPorts(dst, mainY, w, mainH)
		return
	}
	if w >= wideLayoutMinCols {
		listW := w * 67 / 100
		if listW < 50 {
			listW = 50
		}
		if listW > w-39 {
			listW = w - 39
		}
		if listW < 20 {
			listW = w / 2
		}
		detailX := listW + 1
		if detailX < w {
			dst.Fill(listW, mainY, 1, mainH, "|", a.theme.Rule)
		}
		a.renderList(dst, 0, mainY, listW, mainH)
		a.renderDetails(dst, detailX, mainY, w-detailX, mainH)
		return
	}
	if a.focus == focusDetail {
		a.renderDetails(dst, 0, mainY, w, mainH)
		return
	}
	a.renderList(dst, 0, mainY, w, mainH)
}

type segment struct {
	text  string
	style Style
}

func putSegments(s *Surface, x, y, limit int, segs []segment) int {
	if limit <= 0 {
		return 0
	}
	used := 0
	for _, seg := range segs {
		if seg.text == "" {
			continue
		}
		if used >= limit {
			break
		}
		n := s.PutText(x+used, y, limit-used, seg.text, seg.style)
		if n <= 0 {
			break
		}
		used += n
	}
	return used
}

func checkbox(checked bool, label string) string {
	if checked {
		return "[x] " + label
	}
	return "[ ] " + label
}

func (a *App) renderHeader(dst *Surface) {
	w, _ := dst.Size()
	if w <= 0 {
		return
	}
	age := "waiting"
	if a.haveSnapshot {
		secs := a.now.Sub(a.lastObserved).Seconds()
		if secs < 0 {
			secs = 0
		}
		age = FormatAge(secs)
	}
	var segs []segment
	segs = append(segs, segment{" Process Inspector", a.theme.Accent})
	segs = append(segs,
		segment{" · " + a.hostname, a.theme.Label},
		segment{" · watch 1s", a.theme.Muted},
		segment{" · data " + age + " old", a.theme.Text},
		segment{" · sort " + a.SortName(), a.theme.Muted},
	)
	if a.paused {
		segs = append(segs, segment{" · PAUSED", a.theme.Warning})
	}
	if a.tree {
		segs = append(segs, segment{" · tree", a.theme.Label})
	}
	if a.showKernel {
		segs = append(segs, segment{" · kernel:on", a.theme.Label})
	}
	if badge := a.sessionBadge(); badge != "" {
		segs = append(segs, segment{" ·" + badge, a.theme.Label})
	} else if a.sessionStatus != "" {
		segs = append(segs, segment{" · " + a.sessionStatus, a.theme.Warning})
	}
	count := fmt.Sprintf("%d/%d", a.matchCount, a.totalCount)
	if a.lens == collector.ViewPorts {
		count = fmt.Sprintf("%d/%d sockets", len(a.visibleSockets), len(a.sockets.Sockets))
	}
	countW := displayWidth(count)
	limit := w - countW - 1
	if limit < 0 {
		limit = 0
	}
	putSegments(dst, 0, 0, limit, segs)
	dst.PutText(w-countW, 0, countW, count, a.theme.Label)
}

func (a *App) renderBar(dst *Surface) {
	w, _ := dst.Size()
	activeStyle := a.theme.Accent
	inactiveStyle := a.theme.Muted
	segs := make([]segment, 0, 16)
	if a.lens == collector.ViewProcesses {
		segs = append(segs, segment{"[1 Processes]", activeStyle}, segment{" ", a.theme.Text})
	} else {
		segs = append(segs, segment{"[1 Processes]", inactiveStyle}, segment{" ", a.theme.Text})
	}
	if a.lens == collector.ViewPorts {
		segs = append(segs, segment{"[2 Ports]", activeStyle})
	} else {
		segs = append(segs, segment{"[2 Ports]", inactiveStyle})
	}
	if a.lens == collector.ViewProcesses {
		if a.inputMode == inputSearch || a.query.Text != "" || a.query.MatchCase || a.query.ExactName {
			segs = append(segs, segment{"  / ", a.theme.Label})
			qstyle := a.theme.Text
			if a.inputMode == inputSearch && a.searchField == 0 {
				qstyle = a.theme.Accent
			}
			qtext := a.query.Text
			if a.inputMode == inputSearch && a.searchField == 0 {
				qtext += "_"
			}
			segs = append(segs, segment{qtext, qstyle})
			mcStyle := a.theme.Text
			if a.inputMode == inputSearch && a.searchField == 1 {
				mcStyle = a.theme.Selected
			}
			exStyle := a.theme.Text
			if a.inputMode == inputSearch && a.searchField == 2 {
				exStyle = a.theme.Selected
			}
			segs = append(segs,
				segment{"  " + checkbox(a.query.MatchCase, "Match case"), mcStyle},
				segment{"  " + checkbox(a.query.ExactName, "Exact name"), exStyle},
			)
			if field := a.selectedMatchField(); field != "" {
				segs = append(segs, segment{"  match: " + field, a.theme.Label})
			}
		}
		if a.inputMode == inputFilter || a.filters.Active() {
			segs = append(segs, segment{"  Filters", a.theme.Label})
			fieldStyle := func(idx int) Style {
				if a.inputMode == inputFilter && a.filterField == idx {
					return a.theme.Accent
				}
				return a.theme.Text
			}
			owner := a.filters.Owner
			if a.inputMode == inputFilter && a.filterField == 0 {
				owner += "_"
			}
			unit := a.filters.Unit
			if a.inputMode == inputFilter && a.filterField == 1 {
				unit += "_"
			}
			state := a.filters.State
			if state == "" {
				state = "all"
			}
			recent := "off"
			if a.filters.RecentCPU {
				recent = "on"
			}
			container := a.filters.Container
			if a.inputMode == inputFilter && a.filterField == 4 {
				container += "_"
			}
			segs = append(segs,
				segment{"  owner:" + owner, fieldStyle(0)},
				segment{"  unit:" + unit, fieldStyle(1)},
				segment{"  state:" + state, fieldStyle(2)},
				segment{"  recent CPU:" + recent, fieldStyle(3)},
				segment{"  container:" + container, fieldStyle(4)},
			)
		}
		if len(segs) == 2 && a.inputMode == inputNone {
			segs = append(segs, segment{"  / search · f filters · s sort · ? help", a.theme.Muted})
		}
	} else {
		if a.inputMode == inputSearch || a.portQuery.Text != "" || a.portQuery.MatchCase || a.portQuery.ExactName {
			segs = append(segs, segment{"  / ", a.theme.Label})
			qstyle := a.theme.Text
			if a.inputMode == inputSearch && a.searchField == 0 {
				qstyle = a.theme.Accent
			}
			qtext := a.portQuery.Text
			if a.inputMode == inputSearch && a.searchField == 0 {
				qtext += "_"
			}
			segs = append(segs, segment{qtext, qstyle})
			mcStyle := a.theme.Text
			if a.inputMode == inputSearch && a.searchField == 1 {
				mcStyle = a.theme.Selected
			}
			exStyle := a.theme.Text
			if a.inputMode == inputSearch && a.searchField == 2 {
				exStyle = a.theme.Selected
			}
			segs = append(segs,
				segment{"  " + checkbox(a.portQuery.MatchCase, "Match case"), mcStyle},
				segment{"  " + checkbox(a.portQuery.ExactName, "Exact name"), exStyle},
			)
			if row, ok := a.selectedPortRow(); ok && row.matchField != "" {
				segs = append(segs, segment{"  match: " + row.matchField, a.theme.Label})
			}
		}
		if a.inputMode == inputFilter || a.portFilters.Active() {
			segs = append(segs, segment{"  Filters", a.theme.Label})
			fieldStyle := func(idx int) Style {
				if a.inputMode == inputFilter && a.filterField == idx {
					return a.theme.Accent
				}
				return a.theme.Text
			}
			proto := a.portFilters.Transport
			if proto == "" {
				proto = "all"
			}
			state := a.portFilters.State
			if state == "" {
				state = "any"
			}
			owner := a.portFilters.Owner
			if a.inputMode == inputFilter && a.filterField == 2 {
				owner += "_"
			}
			container := a.portFilters.Container
			if a.inputMode == inputFilter && a.filterField == 3 {
				container += "_"
			}
			segs = append(segs,
				segment{"  proto:" + proto, fieldStyle(0)},
				segment{"  state:" + state, fieldStyle(1)},
				segment{"  owner:" + owner, fieldStyle(2)},
				segment{"  container:" + container, fieldStyle(3)},
			)
		}
		if len(segs) == 2 && a.inputMode == inputNone {
			segs = append(segs, segment{"  / search · f filters · Enter inspect", a.theme.Muted})
		}
	}
	if a.inputMode == inputProxyEndpoint {
		segs = append(segs, segment{"  Proxy endpoint: " + displayProxyInput(a.proxyInput) + "_", a.theme.Accent})
		if a.proxyInputErr != "" {
			segs = append(segs, segment{"  " + a.proxyInputErr, a.theme.Warning})
		}
	}
	putSegments(dst, 0, 1, w, segs)
}

func (a *App) selectedMatchField() string {
	if a.selectedPos < 0 || a.selectedPos >= len(a.selectablePos) {
		return ""
	}
	idx := a.selectablePos[a.selectedPos]
	if idx < 0 || idx >= len(a.rows) {
		return ""
	}
	return a.rows[idx].matchField
}

func (a *App) renderFooter(dst *Surface) {
	w, h := dst.Size()
	if w <= 0 || h <= 0 {
		return
	}
	full := " 1/2  / search  f filter  s sort  t tree  Space pause  x Stop/restart (confirmed)  r refresh  Enter detail  ? help  q quit"
	compact := " 1/2 / f Enter x Stop/restart (confirmed) ? help q quit"
	if a.launcher != nil {
		full = " 1/2  / search  f filter  x Stop/restart (confirmed)  Enter detail  a approve  c capture  R revoke  ? help  q quit"
		compact = " 1/2 / f x Stop/restart (confirmed) ? help q quit"
	}
	text := compact
	if w > len(full)+1 {
		text = full
	}
	if displayWidth(text) > w {
		text = SanitizeDisplay(text, w)
	}
	dst.PutText(0, h-1, w, text, a.theme.Muted)
}

func (a *App) renderHelp(dst *Surface) {
	w, h := dst.Size()
	lines := []segment{
		{" Help — Process Inspector", a.theme.Accent},
		{"", a.theme.Text},
		{" 1 Processes lens    2 Ports lens    / Search (Tab: text, Match case, Exact name)", a.theme.Text},
		{" f Filters (Processes: owner, unit, state, recent CPU, container)", a.theme.Text},
		{"            (Ports: protocol, state, owner, container)   Esc clear", a.theme.Text},
		{" s Cycle sort (CPU, RAM, swap)    S Reverse sort    t Tree view", a.theme.Text},
		{" k/K Kernel threads toggle (k moves up when none shown)", a.theme.Text},
		{" Up/Down j/k PgUp/PgDn Home/End Navigate rows, threads, or sockets", a.theme.Text},
		{" Enter Inspect details / Inspect owner / jump to Ports on a socket", a.theme.Text},
		{" Tab/Shift-Tab Detail tabs: Overview, Threads, Sockets, Docker, Proxy", a.theme.Text},
		{" v Reveal/hide arguments (resets whenever the target changes)", a.theme.Text},
		{" C Container details or searchable container picker", a.theme.Text},
		{" x Stop/restart (confirmed) — Processes lens and container overlay", a.theme.Text},
		{"    Signals TERM/HUP/INT/KILL; SIGKILL requires a second explicit confirmation", a.theme.Text},
		{" e Proxy endpoint entry (host:port)    d Resolve hostname explicitly", a.theme.Text},
		{" Space Pause/resume watch    r Refresh now    Esc back/clear", a.theme.Text},
		{" ? Toggle help    q or Ctrl-C quit", a.theme.Text},
		{"", a.theme.Text},
		{" Restricted details need the optional helper (not installed in this build).", a.theme.Muted},
		{" Press ? or Esc to close · q or Ctrl-C to quit", a.theme.Muted},
	}
	if a.launcher != nil {
		lines = append(lines,
			segment{"", a.theme.Text},
			segment{" a Approve scoped helper session (read-only metadata, 30m TTL)", a.theme.Text},
			segment{" c Timed capture (default 10s, metadata only, explicit start)", a.theme.Text},
			segment{" R Revoke active helper session; x stops running capture", a.theme.Text},
		)
	}
	for i, line := range lines {
		if i >= h {
			break
		}
		putSegments(dst, 0, i, w, []segment{line})
	}
}
