package tui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/mmgghh/process-manager/internal/docker"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/search"
)

// PortFilters holds the Ports lens filters.
type PortFilters struct {
	Transport string // "", "tcp", "udp"
	State     string // "", "listening", "established"
	Owner     string
	Container string
}

// Active reports whether any Ports filter is set.
func (f PortFilters) Active() bool {
	return f.Transport != "" || f.State != "" || f.Owner != "" || f.Container != ""
}

type portRow struct {
	socket     model.Socket
	owners     []model.ProcessID
	bindings   []model.PortBinding
	rate       model.SocketRate
	hasRate    bool
	matchField string
	matchRank  int
}

func (a *App) socketOwnersFor(sock model.Socket) []model.ProcessID {
	if a.helperValid() && a.helperOwners != nil {
		if list, ok := a.helperOwners[sock.ID]; ok {
			return append([]model.ProcessID(nil), list...)
		}
	}
	if a.socketOwners != nil {
		list := a.socketOwners[sock.ID]
		return append([]model.ProcessID(nil), list...)
	}
	return append([]model.ProcessID(nil), sock.Owners...)
}

func (a *App) bindingsForSocket(sock model.Socket) []model.PortBinding {
	if !a.haveContainers || len(a.containers.Containers) == 0 {
		return nil
	}
	addr := sock.ID.Local.Addr()
	port := sock.ID.Local.Port()
	if !addr.IsValid() || port == 0 {
		return nil
	}
	local := model.LocalEndpoint{Transport: sock.ID.Transport, Addr: addr, Port: port}
	return docker.Bindings(local, a.containers)
}

func (a *App) rateForSocket(sock model.Socket) (model.SocketRate, bool) {
	if !a.haveRates {
		return model.SocketRate{}, false
	}
	rate, ok := a.socketRates.Rates[sock.ID]
	return rate, ok
}

func (a *App) rebuildPortRows() {
	snapshot := a.effectiveSocketSnapshot()
	rows := make([]portRow, 0, len(snapshot.Sockets))
	for _, sock := range snapshot.Sockets {
		row := portRow{
			socket:   sock,
			owners:   a.socketOwnersFor(sock),
			bindings: a.bindingsForSocket(sock),
		}
		row.rate, row.hasRate = a.rateForSocket(sock)
		if !a.portRowMatchesFilters(row) {
			continue
		}
		if a.portQuery.Text != "" {
			field, rank, ok := a.matchPortRow(row)
			if !ok {
				continue
			}
			row.matchField = field
			row.matchRank = rank
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		aRow, bRow := rows[i], rows[j]
		if a.portQuery.Text != "" && aRow.matchRank != bRow.matchRank {
			return aRow.matchRank < bRow.matchRank
		}
		return compareSocketOrder(aRow.socket, bRow.socket) < 0
	})
	a.portRows = rows
	a.visibleSockets = a.visibleSockets[:0]
	a.socketSelectablePos = a.socketSelectablePos[:0]
	selectedPos := -1
	for i, row := range rows {
		a.visibleSockets = append(a.visibleSockets, row.socket.ID)
		a.socketSelectablePos = append(a.socketSelectablePos, i)
		if a.hasSelectedSocket && row.socket.ID == a.selectedSocket {
			selectedPos = len(a.socketSelectablePos) - 1
		}
	}
	if selectedPos >= 0 {
		a.socketPos = selectedPos
	} else if len(a.socketSelectablePos) > 0 {
		a.socketPos = 0
		a.selectedSocket = rows[0].socket.ID
		a.hasSelectedSocket = true
	} else {
		a.socketPos = -1
	}
	a.dirty = true
}

func compareSocketOrder(a, b model.Socket) int {
	ap, bp := a.ID.Local.Port(), b.ID.Local.Port()
	if ap != bp {
		if ap < bp {
			return -1
		}
		return 1
	}
	ar, br := socketStateRank(a), socketStateRank(b)
	if ar != br {
		if ar < br {
			return -1
		}
		return 1
	}
	if a.ID.Transport != b.ID.Transport {
		if a.ID.Transport < b.ID.Transport {
			return -1
		}
		return 1
	}
	if a.ID.Family != b.ID.Family {
		if a.ID.Family < b.ID.Family {
			return -1
		}
		return 1
	}
	if c := strings.Compare(a.ID.Local.Addr().String(), b.ID.Local.Addr().String()); c != 0 {
		return c
	}
	if c := strings.Compare(a.ID.Remote.String(), b.ID.Remote.String()); c != 0 {
		return c
	}
	if a.ID.Inode != b.ID.Inode {
		if a.ID.Inode < b.ID.Inode {
			return -1
		}
		return 1
	}
	if a.ID.Cookie != b.ID.Cookie {
		if a.ID.Cookie < b.ID.Cookie {
			return -1
		}
		return 1
	}
	return 0
}

func socketStateRank(s model.Socket) int {
	if s.State == model.SocketListen || s.State == model.SocketUnconnected {
		return 0
	}
	if s.State == model.SocketEstablished {
		return 1
	}
	return 2
}

func (a *App) processForID(id model.ProcessID) (model.Process, bool) {
	for _, p := range a.snapshot.Processes {
		if p.ID == id {
			return p, true
		}
	}
	for _, p := range a.snapshot.Exited {
		if p.ID == id {
			return p, true
		}
	}
	if a.hasCached && a.cachedSelected.ID == id {
		return a.cachedSelected, true
	}
	return model.Process{}, false
}

func (a *App) containerForProcess(p model.Process) (model.Container, bool) {
	if len(a.containers.Containers) == 0 {
		return model.Container{}, false
	}
	if p.ContainerID != "" {
		cid := strings.ToLower(p.ContainerID)
		for _, c := range a.containers.Containers {
			lc := strings.ToLower(c.ID)
			if lc == cid || (len(cid) >= 12 && strings.HasPrefix(lc, cid)) || (len(lc) >= 12 && strings.HasPrefix(cid, lc)) {
				return c, true
			}
		}
	}
	if p.ID.PID > 0 {
		for _, c := range a.containers.Containers {
			if c.HostPID == p.ID.PID {
				return c, true
			}
		}
	}
	return model.Container{}, false
}

func (a *App) containerByID(id string) (model.Container, bool) {
	id = strings.ToLower(id)
	for _, c := range a.containers.Containers {
		lc := strings.ToLower(c.ID)
		if lc == id || strings.HasPrefix(lc, id) || strings.HasPrefix(id, lc) {
			return c, true
		}
	}
	return model.Container{}, false
}

func shortContainerID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func (a *App) containerLabelForProcess(p model.Process) string {
	if c, ok := a.containerForProcess(p); ok {
		if c.Name != "" {
			return c.Name
		}
		return shortContainerID(c.ID)
	}
	if p.ContainerID != "" {
		return shortContainerID(p.ContainerID)
	}
	return ""
}

func (a *App) formatUnitContainer(p model.Process) string {
	unit := ""
	if p.Unit.State == model.Measured {
		unit = p.Unit.Unit
	}
	container := a.containerLabelForProcess(p)
	switch {
	case unit != "" && container != "":
		return unit + " · " + container
	case unit != "":
		return unit
	case container != "":
		return "container " + container
	case p.Unit.State != model.Measured && p.Unit.State != model.Waiting:
		return CompactAbsentLabel(p.Unit.State, p.Unit.Reason)
	case p.Unit.State == model.Waiting:
		return "waiting"
	default:
		return "-"
	}
}

func (a *App) portRowMatchesFilters(row portRow) bool {
	f := a.portFilters
	if f.Transport != "" && string(row.socket.ID.Transport) != f.Transport {
		return false
	}
	switch f.State {
	case "listening":
		if !(row.socket.State == model.SocketListen || row.socket.State == model.SocketUnconnected) {
			return false
		}
	case "established":
		if row.socket.State != model.SocketEstablished {
			return false
		}
	}
	if f.Owner != "" {
		matched := false
		for _, id := range row.owners {
			if p, ok := a.processForID(id); ok {
				fields := []string{strconv.Itoa(id.PID), p.Name, p.User, userDisplay(p), p.Unit.Unit, a.containerLabelForProcess(p)}
				for _, field := range fields {
					if containsFold(field, f.Owner) {
						matched = true
						break
					}
				}
			} else if containsFold(strconv.Itoa(id.PID), f.Owner) {
				matched = true
			}
			if matched {
				break
			}
		}
		if !matched {
			return false
		}
	}
	if f.Container != "" {
		matched := false
		for _, b := range row.bindings {
			if containsFold(b.ContainerName, f.Container) || containsFold(b.ContainerID, f.Container) || containsFold(shortContainerID(b.ContainerID), f.Container) {
				matched = true
				break
			}
		}
		if !matched {
			for _, id := range row.owners {
				if p, ok := a.processForID(id); ok {
					if containsFold(p.ContainerID, f.Container) || containsFold(a.containerLabelForProcess(p), f.Container) {
						matched = true
						break
					}
				}
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func (a *App) matchPortRow(row portRow) (string, int, bool) {
	query := a.portQuery.Text
	lowerQuery := strings.ToLower(query)
	match := func(field string) bool {
		if field == "" {
			return false
		}
		if a.portQuery.MatchCase {
			if a.portQuery.ExactName {
				return field == query
			}
			return strings.Contains(field, query)
		}
		fieldLower := strings.ToLower(field)
		if a.portQuery.ExactName {
			return fieldLower == lowerQuery
		}
		return strings.Contains(fieldLower, lowerQuery)
	}
	local := row.socket.ID.Local
	proto := string(row.socket.ID.Transport)
	fam := familyProto(row.socket)
	candidates := []struct {
		field string
		rank  int
		text  string
	}{
		{"local port", 0, strconv.Itoa(int(local.Port()))},
		{"protocol", 1, proto},
		{"protocol", 1, fam},
		{"local address", 2, local.Addr().String()},
		{"local address", 2, local.String()},
	}
	for _, c := range candidates {
		if match(c.text) {
			return c.field, c.rank, true
		}
	}
	for _, id := range row.owners {
		if match(strconv.Itoa(id.PID)) {
			return "owner", 3, true
		}
		if p, ok := a.processForID(id); ok {
			for _, field := range []string{p.Name, p.User, userDisplay(p), p.Unit.Unit, a.containerLabelForProcess(p)} {
				if match(field) {
					if field == p.Name || field == p.User || field == userDisplay(p) || field == p.Unit.Unit {
						return "owner", 3, true
					}
					return "container", 4, true
				}
			}
		}
	}
	for _, b := range row.bindings {
		for _, field := range []string{b.ContainerName, b.ContainerID, shortContainerID(b.ContainerID), strconv.Itoa(int(b.ContainerPort)), strconv.Itoa(int(b.Local.Port))} {
			if match(field) {
				if field == b.ContainerName || field == b.ContainerID || field == shortContainerID(b.ContainerID) {
					return "container", 4, true
				}
				return "binding", 5, true
			}
		}
	}
	return "", 0, false
}

func familyProto(sock model.Socket) string {
	base := string(sock.ID.Transport)
	if sock.ID.Family == model.AddressFamilyIPv6 {
		return base + "6"
	}
	if sock.ID.Family == model.AddressFamilyIPv4 {
		return base + "4"
	}
	return base
}

func (a *App) visibleSocketIDs() []model.SocketID {
	out := make([]model.SocketID, len(a.visibleSockets))
	copy(out, a.visibleSockets)
	return out
}

// VisibleSocketIDs returns the visible Ports lens socket identities.
func (a *App) VisibleSocketIDs() []model.SocketID { return a.visibleSocketIDs() }

// SelectSocket selects the visible Ports row with the given identity.
func (a *App) SelectSocket(id model.SocketID) bool {
	for _, row := range a.portRows {
		if row.socket.ID == id {
			if a.hasSelectedSocket && a.selectedSocket != id {
				a.noteViewChange("selection changed")
			}
			a.selectedSocket = id
			a.hasSelectedSocket = true
			a.socketPos = -1
			for i, candidate := range a.visibleSockets {
				if candidate == id {
					a.socketPos = i
					break
				}
			}
			a.dirty = true
			return true
		}
	}
	return false
}

// SelectedSocketID returns the selected Ports socket identity.
func (a *App) SelectedSocketID() (model.SocketID, bool) {
	return a.selectedSocket, a.hasSelectedSocket
}

// PortQuery returns the active Ports lens search query.
func (a *App) PortQuery() search.Query { return a.portQuery }

// PortFilters returns the active Ports lens filters.
func (a *App) PortFilters() PortFilters { return a.portFilters }

func (a *App) selectedPortRow() (portRow, bool) {
	if !a.hasSelectedSocket {
		return portRow{}, false
	}
	for _, row := range a.portRows {
		if row.socket.ID == a.selectedSocket {
			return row, true
		}
	}
	return portRow{}, false
}

func (a *App) selectPortPos(pos int) []Effect {
	if len(a.socketSelectablePos) == 0 || pos < 0 || pos >= len(a.socketSelectablePos) {
		return nil
	}
	rowIdx := a.socketSelectablePos[pos]
	if rowIdx < 0 || rowIdx >= len(a.portRows) {
		return nil
	}
	id := a.portRows[rowIdx].socket.ID
	a.socketPos = pos
	if a.hasSelectedSocket && id == a.selectedSocket {
		return nil
	}
	if a.hasSelectedSocket {
		a.noteViewChange("selection changed")
	}
	a.selectedSocket = id
	a.hasSelectedSocket = true
	a.dirty = true
	return nil
}

func (a *App) movePortSelection(delta int) []Effect {
	if len(a.socketSelectablePos) == 0 {
		return nil
	}
	pos := a.socketPos
	if pos < 0 {
		pos = 0
	}
	pos += delta
	if pos < 0 {
		pos = 0
	}
	if pos >= len(a.socketSelectablePos) {
		pos = len(a.socketSelectablePos) - 1
	}
	return a.selectPortPos(pos)
}

func (a *App) selectPortHome() []Effect {
	if len(a.socketSelectablePos) > 0 {
		return a.selectPortPos(0)
	}
	return nil
}

func (a *App) selectPortEnd() []Effect {
	if len(a.socketSelectablePos) > 0 {
		return a.selectPortPos(len(a.socketSelectablePos) - 1)
	}
	return nil
}

func (a *App) movePortPage(dir int) []Effect {
	page := a.portsVisibleRows()
	if page < 1 {
		page = 1
	}
	if len(a.socketSelectablePos) == 0 {
		return nil
	}
	pos := a.socketPos + dir*page
	if pos < 0 {
		pos = 0
	}
	if pos >= len(a.socketSelectablePos) {
		pos = len(a.socketSelectablePos) - 1
	}
	return a.selectPortPos(pos)
}

func (a *App) portsVisibleRows() int {
	h := a.mainHeight()
	n := h - 2
	if h > 0 && a.sockets.State != model.Measured {
		n--
	}
	if n < 1 {
		n = 1
	}
	return n
}

// renderPorts renders the Ports lens list and detail into the main area.
func (a *App) renderPorts(dst *Surface, y, w, h int) {
	if h <= 0 {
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
			dst.Fill(listW, y, 1, h, "|", a.theme.Rule)
		}
		a.renderPortsList(dst, 0, y, listW, h)
		a.renderPortsDetail(dst, detailX, y, w-detailX, h)
		return
	}
	if a.focus == focusDetail {
		a.renderPortsDetail(dst, 0, y, w, h)
		return
	}
	a.renderPortsList(dst, 0, y, w, h)
}

type portColumn struct {
	key   string
	title string
	width int
	flex  bool
}

func choosePortColumns(tableW int) []portColumn {
	cols := []portColumn{
		{key: "local", title: "LOCAL", width: 21},
		{key: "proto", title: "PROTO", width: 5},
		{key: "fam", title: "FAM", width: 4},
		{key: "state", title: "STATE", width: 11},
		{key: "owner", title: "OWNER", width: 8, flex: true},
		{key: "container", title: "CONTAINER", width: 12},
		{key: "rate", title: "RATE", width: 10},
	}
	drop := func(key string) {
		for i, c := range cols {
			if c.key == key {
				cols = append(cols[:i], cols[i+1:]...)
				return
			}
		}
	}
	fixed := func() int {
		total := 0
		for _, c := range cols {
			total += c.width
			if total > 0 {
				total++
			}
		}
		return total
	}
	// Drop lower-priority columns to preserve required LOCAL/PROTO/STATE/OWNER.
	for _, key := range []string{"rate", "container", "fam"} {
		if fixed() <= tableW+1 {
			break
		}
		drop(key)
	}
	// Final fallback for very narrow panes.
	for len(cols) > 2 && fixed() > tableW+1 {
		drop(cols[len(cols)-2].key)
	}
	fixedTotal := 0
	for _, c := range cols {
		fixedTotal += c.width + 1
	}
	for i := range cols {
		if cols[i].flex {
			extra := tableW - (fixedTotal - 1)
			if extra < 4 {
				extra = 4
			}
			cols[i].width = extra
		}
	}
	return cols
}

func (a *App) renderPortsList(dst *Surface, x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	markerW := 2
	if w < 20 {
		markerW = 0
	}
	tableW := w - markerW
	if tableW < 4 {
		tableW = 4
	}
	cols := choosePortColumns(tableW)
	dst.Fill(x, y, w, 1, " ", a.theme.Label)
	cx := x + markerW
	for i, c := range cols {
		if i > 0 {
			cx++
		}
		dst.PutText(cx, y, c.width, alignText(c.title, c.width, false), a.theme.Label)
		cx += c.width
	}
	rowY := y + 1
	visibleRows := h - 1
	if a.haveSockets && a.sockets.State != model.Measured {
		label := a.socketStateLabel()
		style := a.theme.Warning
		dst.PutText(x, rowY, w, " "+label, style)
		rowY++
		visibleRows--
	}
	if visibleRows <= 0 {
		return
	}
	if len(a.portRows) == 0 {
		msg := " No sockets visible"
		if !a.haveSockets {
			msg = " Loading sockets..."
		} else if a.sockets.State == model.Denied || a.sockets.State == model.Unavailable {
			msg = " " + a.socketStateLabel()
		} else if a.sockets.State == model.Measured {
			msg = " No sockets match"
		}
		dst.PutText(x, rowY, w, msg, a.theme.Muted)
		return
	}
	selIdx := -1
	if a.socketPos >= 0 && a.socketPos < len(a.socketSelectablePos) {
		selIdx = a.socketSelectablePos[a.socketPos]
	}
	if selIdx >= 0 {
		if selIdx < a.portListScroll {
			a.portListScroll = selIdx
		}
		if selIdx >= a.portListScroll+visibleRows {
			a.portListScroll = selIdx - visibleRows + 1
		}
	}
	maxScroll := len(a.portRows) - visibleRows
	if maxScroll < 0 {
		maxScroll = 0
	}
	if a.portListScroll > maxScroll {
		a.portListScroll = maxScroll
	}
	if a.portListScroll < 0 {
		a.portListScroll = 0
	}
	for i := 0; i < visibleRows && a.portListScroll+i < len(a.portRows); i++ {
		row := a.portRows[a.portListScroll+i]
		ry := rowY + i
		selected := a.hasSelectedSocket && row.socket.ID == a.selectedSocket
		style := a.theme.Text
		if selected {
			style = a.theme.Selected
		} else if len(row.owners) > 1 {
			style = a.theme.Label
		}
		dst.Fill(x, ry, w, 1, " ", style)
		marker := "  "
		if selected {
			marker = "> "
		}
		if markerW == 2 {
			dst.PutText(x, ry, 2, marker, style)
		}
		cx = x + markerW
		for ci, c := range cols {
			if ci > 0 {
				cx++
			}
			val := formatPortColumn(c.key, row, a)
			dst.PutText(cx, ry, c.width, alignText(val, c.width, false), style)
			cx += c.width
		}
	}
}

func (a *App) socketStateLabel() string {
	return restrictedStateLabel(a.sockets.State, a.sockets.Reason)
}

func restrictedStateLabel(state model.DataState, reason string) string {
	var base string
	switch state {
	case model.Denied:
		base = "Restricted — denied"
	case model.Unavailable:
		base = "Unavailable"
	case model.Stale:
		base = "Stale"
	case model.Incomplete:
		base = "Incomplete"
	case model.Waiting:
		base = "Waiting"
	case model.Exited:
		base = "Exited"
	default:
		return ""
	}
	if reason != "" {
		return base + ": " + reason
	}
	return base
}

func formatPortColumn(key string, row portRow, a *App) string {
	switch key {
	case "local":
		return row.socket.ID.Local.String()
	case "proto":
		return string(row.socket.ID.Transport)
	case "fam":
		return familyProto(row.socket)
	case "state":
		return row.socket.State.String()
	case "owner":
		if len(row.owners) == 0 {
			return "unowned"
		}
		if len(row.owners) == 1 {
			id := row.owners[0]
			if p, ok := a.processForID(id); ok && p.Name != "" {
				return fmt.Sprintf("%d %s", id.PID, p.Name)
			}
			return fmt.Sprintf("%d", id.PID)
		}
		first := strconv.Itoa(row.owners[0].PID)
		if p, ok := a.processForID(row.owners[0]); ok && p.Name != "" {
			first = p.Name
		}
		return fmt.Sprintf("shared %d: %s+%d", len(row.owners), first, len(row.owners)-1)
	case "container":
		if len(row.bindings) == 0 {
			return "-"
		}
		b := row.bindings[0]
		name := b.ContainerName
		if name == "" {
			name = shortContainerID(b.ContainerID)
		}
		if b.State == model.Exited {
			name += " stopped"
		} else if b.State == model.Stale {
			name += " stale"
		}
		if b.Attribution == model.AttributionRootlessForwarder || b.Attribution == model.AttributionRestricted {
			return "Restricted " + name
		}
		return name
	case "rate":
		return compactPortRate(row, a)
	}
	return ""
}

func compactPortRate(row portRow, a *App) string {
	if row.socket.ID.Transport == model.TransportUDP {
		return "UDP n/a"
	}
	if !row.hasRate {
		if a.haveRates && a.socketRates.State != model.Measured {
			return CompactAbsentLabel(a.socketRates.State, a.socketRates.Reason)
		}
		return "waiting"
	}
	rate := row.rate
	prefix := ""
	if rate.Shared {
		prefix = "*"
	}
	if rate.Sent.State == model.Measured && rate.Received.State == model.Measured {
		return prefix + FormatByteRateCompact(rate.Sent.Value) + "/" + FormatByteRateCompact(rate.Received.Value)
	}
	if rate.State == model.Unavailable || rate.State == model.Denied {
		return "unavail"
	}
	if rate.State == model.Stale {
		return "stale"
	}
	if rate.State == model.Waiting {
		if strings.Contains(strings.ToLower(rate.Reason), "reset") {
			return "waiting(reset)"
		}
		return "waiting"
	}
	if rate.State == model.Incomplete {
		if rate.Shared {
			return prefix + FormatByteRateCompact(rate.Sent.Value) + "/" + FormatByteRateCompact(rate.Received.Value)
		}
		return "incomp"
	}
	return rate.State.String()
}

// FormatByteRateCompact formats a byte-per-second value compactly.
func FormatByteRateCompact(n uint64) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	return FormatBytesCompact(n)
}

func formatRateReading(r model.Reading[uint64], shared bool) string {
	switch r.State {
	case model.Measured:
		return FormatByteRate(r.Value)
	case model.Waiting:
		if r.Reason != "" {
			return "waiting (" + r.Reason + ")"
		}
		return "waiting"
	case model.Denied:
		return "restricted (denied)"
	case model.Stale:
		return "stale"
	case model.Unavailable:
		if r.Reason != "" {
			return "unavailable (" + r.Reason + ")"
		}
		return "unavailable"
	default:
		if r.Reason != "" {
			return r.State.String() + " (" + r.Reason + ")"
		}
		return r.State.String()
	}
}

// FormatByteRate formats a per-second byte rate.
func FormatByteRate(n uint64) string {
	return FormatByteRateCompact(n) + "/s"
}

func (a *App) renderPortsDetail(dst *Surface, x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	row, ok := a.selectedPortRow()
	if !ok {
		msg := " Select a port"
		if !a.haveSockets {
			msg = " Loading sockets..."
		} else if a.sockets.State != model.Measured {
			msg = " " + a.socketStateLabel()
		}
		dst.PutText(x, y, w, msg, a.theme.Muted)
		return
	}
	line := 0
	theme := a.theme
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
	proto := string(row.socket.ID.Transport)
	fam := familyProto(row.socket)
	title := fmt.Sprintf("Port %s · %s · %s", row.socket.ID.Local.String(), proto, row.socket.State.String())
	draw(title, theme.Accent, 2)
	remote := "-"
	if row.socket.ID.Remote.Addr().IsValid() && row.socket.ID.Remote.Port() != 0 {
		remote = row.socket.ID.Remote.String()
	}
	draw(fmt.Sprintf("Local %s · Remote %s · State %s", row.socket.ID.Local.String(), remote, row.socket.State.String()), theme.Text, 2)
	familyText := "IPv4"
	if row.socket.ID.Family == model.AddressFamilyIPv6 {
		familyText = "IPv6"
	}
	draw(fmt.Sprintf("Protocol %s · Family %s (%s)", proto, fam, familyText), theme.Text, 1)
	if a.sockets.State != model.Measured {
		label := a.socketStateLabel()
		if a.launcher != nil && !a.SessionActive() {
			label += " — Restricted — press a"
		}
		draw(label, theme.Warning, 2)
	} else if a.launcher != nil && !a.SessionActive() {
		draw(" Restricted — press a · helper approval needed for restricted ownership/container data", theme.Warning, 2)
	}

	if len(row.owners) == 0 {
		draw("Owner unowned — no visible process owns this socket", theme.Muted, 2)
	} else {
		heading := fmt.Sprintf("Owners (%d):", len(row.owners))
		if len(row.owners) > 1 {
			heading = fmt.Sprintf("Owners shared (%d):", len(row.owners))
		}
		draw(heading, theme.Label, 1)
		for _, id := range row.owners {
			if p, ok := a.processForID(id); ok {
				parts := []string{fmt.Sprintf("PID %d", id.PID), displayProcName(p)}
				if u := userDisplay(p); u != "" && u != "-" {
					parts = append(parts, "user "+u)
				}
				if p.Unit.State == model.Measured && p.Unit.Unit != "" {
					parts = append(parts, "unit "+p.Unit.Unit)
				}
				if c := a.containerLabelForProcess(p); c != "" {
					parts = append(parts, "container "+c)
				}
				draw("  "+strings.Join(parts, " · "), theme.Text, 2)
			} else {
				draw(fmt.Sprintf("  PID %d (process details unavailable)", id.PID), theme.Muted, 1)
			}
		}
	}

	// Rate evidence.
	if row.socket.ID.Transport == model.TransportUDP {
		msg := "Rate n/a — UDP has no sampled TCP rate counter"
		if a.haveRates && a.socketRates.State != model.Measured {
			msg += " · " + restrictedStateLabel(a.socketRates.State, a.socketRates.Reason)
		}
		draw(msg, theme.Muted, 2)
	} else if !a.haveRates {
		draw("Rate waiting — socket rates not sampled yet", theme.Muted, 2)
	} else if a.socketRates.State != model.Measured && !row.hasRate {
		draw("Rate "+restrictedStateLabel(a.socketRates.State, a.socketRates.Reason), theme.Warning, 2)
	} else if !row.hasRate {
		draw("Rate waiting — no TCP sample yet", theme.Muted, 2)
	} else {
		rate := row.rate
		draw(fmt.Sprintf("Rate sent %s · received %s", formatRateReading(rate.Sent, rate.Shared), formatRateReading(rate.Received, rate.Shared)), theme.Text, 2)
		var notes []string
		if a.socketRates.Window > 0 {
			notes = append(notes, "window "+FormatAge(a.socketRates.Window.Seconds()))
		}
		if rate.Shared {
			notes = append(notes, "shared socket — counters cover all owners")
		} else {
			notes = append(notes, "rate state "+rate.State.String())
		}
		if rate.Reason != "" {
			notes = append(notes, rate.Reason)
		}
		draw("  "+strings.Join(notes, " · "), theme.Muted, 2)
	}
	if row.socket.ID.Transport != model.TransportUDP && row.hasRate && row.rate.State != model.Measured && row.rate.Reason != "" {
		draw("Rate label: "+row.rate.State.String()+" ("+row.rate.Reason+")", theme.Warning, 1)
	}

	// Docker mappings/bindings.
	if !a.haveContainers {
		draw("Docker mappings: loading...", theme.Muted, 1)
	} else if a.containers.State == model.Denied || a.containers.State == model.Unavailable || a.containers.State == model.Stale || a.containers.State == model.Incomplete {
		draw("Docker: "+restrictedStateLabel(a.containers.State, a.containers.Reason), theme.Warning, 2)
	}
	if len(row.bindings) == 0 {
		if a.haveContainers && a.containers.State == model.Measured {
			draw("Docker binding: none", theme.Muted, 1)
		}
	} else {
		for _, b := range row.bindings {
			name := b.ContainerName
			if name == "" {
				name = shortContainerID(b.ContainerID)
			}
			style := theme.Text
			if b.State != model.Measured || b.Attribution == model.AttributionRootlessForwarder || b.Attribution == model.AttributionRestricted {
				style = theme.Warning
			}
			hostBinding := b.Local.AddrPort().String()
			if !b.Local.AddrPort().IsValid() {
				hostBinding = fmt.Sprintf(":%d", b.Local.Port)
			}
			draw(fmt.Sprintf("Binding: %s (%s) · %s -> %d/%s", name, shortContainerID(b.ContainerID), hostBinding, b.ContainerPort, b.Local.Transport), style, 3)
			switch b.Attribution {
			case model.AttributionRootlessForwarder:
				if a.launcher != nil {
					draw("  Backend: Restricted — press a (helper approval required)", theme.Warning, 1)
				} else {
					draw("  Backend: Restricted — helper not installed", theme.Warning, 1)
				}
				draw("  rootless forwarder; backend process restricted", theme.Warning, 2)
			case model.AttributionRestricted:
				if a.launcher != nil {
					draw("  Backend: Restricted — press a (helper approval required)", theme.Warning, 1)
				} else {
					draw("  Backend: Restricted — helper not installed", theme.Warning, 1)
				}
			case model.AttributionHostNetwork:
				if b.State == model.Unavailable {
					draw("  Backend: Restricted — rootless host network", theme.Warning, 1)
					draw("  namespace not visible on host", theme.Warning, 1)
				} else {
					draw("  Backend: host network namespace", style, 1)
				}
			case model.AttributionObserved:
				draw("  Attribution: standard binding observed", style, 1)
			default:
				draw("  Attribution: unknown", style, 1)
			}
			if b.State != model.Measured {
				draw("  State: "+stateTextForBinding(b), style, 2)
			}
		}
	}

	if len(row.owners) > 0 || len(row.bindings) > 0 {
		hint := "Enter Inspect owner"
		if len(row.owners) == 0 && len(row.bindings) > 0 {
			hint = "Enter Open container"
		}
		draw(hint, theme.Label, 1)
	}
}

func attributionLabel(b model.PortBinding) string {
	switch b.Attribution {
	case model.AttributionObserved:
		return "standard binding observed"
	case model.AttributionRootlessForwarder:
		return "rootless forwarder — Restricted: backend process restricted; helper not installed"
	case model.AttributionRestricted:
		return "Restricted: backend process requires helper scope (helper not installed)"
	case model.AttributionHostNetwork:
		return "host network"
	default:
		return "unknown attribution"
	}
}

func stateTextForBinding(b model.PortBinding) string {
	switch b.State {
	case model.Exited:
		return "exited (container stopped)"
	case model.Stale:
		return "stale (" + b.Reason + ")"
	case model.Incomplete:
		return "incomplete (" + b.Reason + ")"
	case model.Denied:
		return "Restricted — " + b.Reason
	case model.Unavailable:
		return "unavailable (" + b.Reason + ")"
	default:
		if b.Reason != "" {
			return b.State.String() + " (" + b.Reason + ")"
		}
		return b.State.String()
	}
}

func (a *App) processSocketRows(proc model.Process) []portRow {
	var rows []portRow
	snapshot := a.effectiveSocketSnapshot()
	for _, sock := range snapshot.Sockets {
		owners := a.socketOwnersFor(sock)
		if !containsProcessID(owners, proc.ID) {
			continue
		}
		row := portRow{
			socket:   sock,
			owners:   owners,
			bindings: a.bindingsForSocket(sock),
		}
		row.rate, row.hasRate = a.rateForSocket(sock)
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return compareSocketOrder(rows[i].socket, rows[j].socket) < 0
	})
	return rows
}

func containsProcessID(list []model.ProcessID, target model.ProcessID) bool {
	for _, id := range list {
		if id == target {
			return true
		}
	}
	return false
}

func (a *App) renderSocketsTab(dst *Surface, x, y, w, h int, proc model.Process) {
	if h <= 0 {
		return
	}
	rows := a.processSocketRows(proc)
	title := fmt.Sprintf("Sockets · PID %d · %d sockets", proc.ID.PID, len(rows))
	if a.haveSockets && a.sockets.State != model.Measured {
		title += " · " + a.sockets.State.String()
	}
	if a.launcher != nil && !a.SessionActive() {
		title += " · Restricted — press a"
	}
	dst.PutText(x, y, w, " "+title, a.theme.Label)
	if h <= 1 {
		return
	}
	lineOffset := 1
	if !a.haveSockets {
		dst.PutText(x, y+lineOffset, w, " Loading sockets...", a.theme.Muted)
		return
	}
	if a.sockets.State == model.Denied || a.sockets.State == model.Unavailable {
		dst.PutText(x, y+lineOffset, w, " "+a.socketStateLabel(), a.theme.Warning)
		return
	}
	if a.sockets.State != model.Measured {
		dst.PutText(x, y+lineOffset, w, " "+a.socketStateLabel(), a.theme.Warning)
		lineOffset++
	}
	if len(rows) == 0 {
		if lineOffset < h {
			dst.PutText(x, y+lineOffset, w, " No sockets visible for this process", a.theme.Muted)
		}
		return
	}
	if a.detailSocketIndex < 0 {
		a.detailSocketIndex = 0
	}
	if a.detailSocketIndex >= len(rows) {
		a.detailSocketIndex = len(rows) - 1
	}
	availLines := h - lineOffset
	if availLines < 4 {
		availLines = 4
	}
	visible := availLines / 4
	if visible < 1 {
		visible = 1
	}
	if a.detailSocketIndex < a.detailSocketScroll {
		a.detailSocketScroll = a.detailSocketIndex
	}
	if a.detailSocketIndex >= a.detailSocketScroll+visible {
		a.detailSocketScroll = a.detailSocketIndex - visible + 1
	}
	if a.detailSocketScroll < 0 {
		a.detailSocketScroll = 0
	}
	ry := y + lineOffset
	for i := 0; i < visible && a.detailSocketScroll+i < len(rows); i++ {
		idx := a.detailSocketScroll + i
		row := rows[idx]
		selected := idx == a.detailSocketIndex && a.focus == focusDetail
		style := a.theme.Text
		marker := "  "
		if selected {
			style = a.theme.Selected
			marker = "> "
		}
		local := row.socket.ID.Local.String()
		remote := "-"
		if row.socket.ID.Remote.Addr().IsValid() && row.socket.ID.Remote.Port() != 0 {
			remote = row.socket.ID.Remote.String()
		}
		state := row.socket.State.String()
		rateText := compactPortRate(row, a)
		if row.rate.Shared {
			rateText = "*" + rateText
		}
		ownerParts := make([]string, 0, len(row.owners))
		for _, id := range row.owners {
			if p, ok := a.processForID(id); ok {
				ownerParts = append(ownerParts, fmt.Sprintf("%d %s", id.PID, displayProcName(p)))
			} else {
				ownerParts = append(ownerParts, strconv.Itoa(id.PID))
			}
		}
		dst.PutText(x, ry, w, fmt.Sprintf("%s%s · %s%s · %s", marker, local, row.socket.ID.Transport, familySuffix(row.socket), state), style)
		if ry+1 < y+h {
			dst.PutText(x, ry+1, w, fmt.Sprintf("  remote %s · proto %s", remote, familyProto(row.socket)), style)
		}
		if ry+2 < y+h {
			dst.PutText(x, ry+2, w, "  rate "+rateText, style)
		}
		if ry+3 < y+h {
			owners := strings.Join(ownerParts, ", ")
			if len(row.owners) > 1 {
				owners = fmt.Sprintf("shared %d: %s", len(row.owners), owners)
			}
			dst.PutText(x, ry+3, w, "  owners "+owners, style)
		}
		ry += 4
	}
	if h > 2 && a.focus == focusDetail {
		bottom := y + h - 1
		dst.PutText(x, bottom, w, " Enter -> Ports filtered by local port", a.theme.Muted)
	}
}

func familySuffix(sock model.Socket) string {
	if sock.ID.Family == model.AddressFamilyIPv6 {
		return " (ipv6)"
	}
	return ""
}

func stateLabel(state model.DataState, reason string) string {
	if state == model.Measured {
		return ""
	}
	return AbsentLabel(state, reason)
}
