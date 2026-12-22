package tui

import (
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/search"
)

type tableRow struct {
	proc       model.Process
	context    bool
	depth      int
	matchField string
	rank       int
}

func (a *App) rebuildRows() []Effect {
	live := make(map[model.ProcessID]bool, len(a.snapshot.Processes))
	candidates := make([]model.Process, 0, len(a.snapshot.Processes))
	for _, p := range a.snapshot.Processes {
		live[p.ID] = true
		if !a.showKernel && p.KernelThread {
			continue
		}
		if !a.matchesFilters(p) {
			continue
		}
		candidates = append(candidates, p)
	}

	// Keep the selected process's last reading as an explicit Exited row even
	// when it no longer appears in the live scan.
	if !a.selected.IsZero() && a.hasCached && a.cachedSelected.ID == a.selected && !live[a.selected] {
		p := a.cachedSelected
		if (a.showKernel || !p.KernelThread) && a.matchesFilters(p) {
			candidates = append(candidates, p)
		}
	}

	var rows []tableRow
	if a.query.Text != "" {
		results := search.Apply(a.query, model.ProcessSnapshot{Processes: candidates})
		rows = make([]tableRow, 0, len(results))
		for _, res := range results {
			rows = append(rows, tableRow{proc: res.Row, matchField: res.MatchField, rank: res.Rank})
		}
	} else {
		rows = make([]tableRow, 0, len(candidates))
		for _, p := range candidates {
			rows = append(rows, tableRow{proc: p})
		}
	}

	if a.tree {
		rows = a.buildTreeRows(rows)
	} else {
		a.sortRows(rows)
	}
	a.rows = rows

	a.visibleIDs = a.visibleIDs[:0]
	a.selectablePos = a.selectablePos[:0]
	selectedPos := -1
	for i, r := range rows {
		if r.context {
			continue
		}
		a.visibleIDs = append(a.visibleIDs, r.proc.ID)
		a.selectablePos = append(a.selectablePos, i)
		if r.proc.ID == a.selected {
			selectedPos = len(a.selectablePos) - 1
		}
	}
	a.matchCount = len(a.visibleIDs)

	a.totalCount = len(a.snapshot.Processes)
	if !a.selected.IsZero() && a.hasCached && !live[a.selected] {
		a.totalCount++
	}

	var effects []Effect
	changed := false
	if selectedPos >= 0 {
		a.selectedPos = selectedPos
	} else if len(a.selectablePos) > 0 {
		idx := a.selectablePos[0]
		first := a.rows[idx]
		if a.selected != first.proc.ID {
			changed = true
		}
		a.selected = first.proc.ID
		a.selectedPos = 0
		a.cachedSelected = first.proc
		a.hasCached = true
	} else {
		if !a.selected.IsZero() {
			changed = true
		}
		a.selected = model.ProcessID{}
		a.selectedPos = -1
		a.hasCached = false
		a.cachedSelected = model.Process{}
	}
	if changed {
		a.argvVisible = false
		a.clearDetail()
		if !a.selected.IsZero() {
			effects = append(effects, TargetEffect{ID: a.selected})
			if a.detailVisible() {
				effects = append(effects, RefreshEffect{Scope: collector.ScopeDetail})
			}
		}
	}
	a.dirty = true
	return effects
}

func (a *App) matchesFilters(p model.Process) bool {
	f := a.filters
	if f.Owner != "" && !containsFold(userForFilter(p), f.Owner) {
		return false
	}
	if f.Unit != "" && !containsFold(p.Unit.Unit, f.Unit) {
		return false
	}
	if f.State != "" && p.State.String() != f.State {
		return false
	}
	if f.RecentCPU && !(p.CPU.State == model.Measured && p.CPU.Value > 0) {
		return false
	}
	return true
}

func userForFilter(p model.Process) string {
	if p.UserInfo.State == model.Measured && p.UserInfo.Value != "" {
		return p.UserInfo.Value
	}
	if p.User != "" {
		return p.User
	}
	if p.UIDInfo.State == model.Measured {
		return strconv.FormatUint(uint64(p.UIDInfo.Value), 10)
	}
	return ""
}

func containsFold(haystack, needle string) bool {
	if haystack == "" || needle == "" {
		return false
	}
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func (a *App) buildTreeRows(matching []tableRow) []tableRow {
	procMap := make(map[int]model.Process, len(a.snapshot.Processes)+1)
	for _, p := range a.snapshot.Processes {
		procMap[p.ID.PID] = p
	}
	if !a.selected.IsZero() && a.hasCached && a.cachedSelected.ID == a.selected {
		if _, ok := procMap[a.selected.PID]; !ok {
			procMap[a.selected.PID] = a.cachedSelected
		}
	}
	matchByPID := make(map[int]tableRow, len(matching))
	for _, r := range matching {
		procMap[r.proc.ID.PID] = r.proc
		matchByPID[r.proc.ID.PID] = r
	}

	needed := make(map[int]bool, len(matching)*2)
	for _, r := range matching {
		pid := r.proc.ID.PID
		needed[pid] = true
		seen := map[int]bool{pid: true}
		cur := procMap[pid]
		for {
			parent := cur.PPID
			if parent <= 0 || parent == cur.ID.PID {
				break
			}
			if needed[parent] {
				break
			}
			parentProc, ok := procMap[parent]
			if !ok {
				break
			}
			if seen[parent] {
				break
			}
			seen[parent] = true
			needed[parent] = true
			cur = parentProc
		}
	}

	children := make(map[int][]int, len(needed))
	roots := make([]int, 0, len(needed))
	for pid := range needed {
		p := procMap[pid]
		parent := p.PPID
		if parent > 0 && parent != pid && needed[parent] {
			children[parent] = append(children[parent], pid)
		} else {
			roots = append(roots, pid)
		}
	}
	sort.Ints(roots)
	for pid := range children {
		sort.Ints(children[pid])
	}

	out := make([]tableRow, 0, len(rowsOrZero(matching)))
	visited := make(map[int]bool, len(needed))
	var visit func(pid, depth int)
	visit = func(pid, depth int) {
		if visited[pid] {
			return
		}
		visited[pid] = true
		proc, ok := procMap[pid]
		if !ok {
			return
		}
		if mr, matched := matchByPID[pid]; matched {
			mr.depth = depth
			mr.context = false
			out = append(out, mr)
		} else {
			out = append(out, tableRow{proc: proc, context: true, depth: depth})
		}
		for _, child := range children[pid] {
			visit(child, depth+1)
		}
	}
	for _, root := range roots {
		visit(root, 0)
	}
	// Any needed nodes in a cycle without a root.
	rest := make([]int, 0, len(needed))
	for pid := range needed {
		if !visited[pid] {
			rest = append(rest, pid)
		}
	}
	sort.Ints(rest)
	for _, pid := range rest {
		visit(pid, 0)
	}
	return out
}

func rowsOrZero(rows []tableRow) []tableRow {
	if rows == nil {
		return []tableRow{}
	}
	return rows
}

func (a *App) sortRows(rows []tableRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		ri, rj := rows[i], rows[j]
		if a.query.Text != "" && ri.rank != rj.rank {
			return ri.rank < rj.rank
		}
		vi, oki := sortValue(ri.proc, a.sortKey)
		vj, okj := sortValue(rj.proc, a.sortKey)
		if oki != okj {
			return oki
		}
		if oki && vi != vj {
			if a.reverse {
				return vi < vj
			}
			return vi > vj
		}
		return compareProcessIDOrder(ri.proc.ID, rj.proc.ID) < 0
	})
}

func sortValue(p model.Process, key SortKey) (float64, bool) {
	switch key {
	case SortRAM:
		if p.RSS.State != model.Measured {
			return 0, false
		}
		return float64(p.RSS.Value), true
	case SortSwap:
		if p.Swap.State != model.Measured {
			return 0, false
		}
		return float64(p.Swap.Value), true
	default:
		if p.CPU.State != model.Measured {
			return 0, false
		}
		return p.CPU.Value, true
	}
}

func compareProcessIDOrder(a, b model.ProcessID) int {
	if a.PID != b.PID {
		if a.PID < b.PID {
			return -1
		}
		return 1
	}
	if a.StartTicks != b.StartTicks {
		if a.StartTicks < b.StartTicks {
			return -1
		}
		return 1
	}
	return strings.Compare(a.BootID, b.BootID)
}

type colKind int

const (
	colPID colKind = iota
	colCPU
	colRSS
	colSwap
	colUser
	colState
	colUnit
	colCommand
)

type colSpec struct {
	kind  colKind
	title string
	width int
	right bool
	flex  bool
}

func allColumns() []colSpec {
	return []colSpec{
		{kind: colPID, title: "PID", width: 6, right: true},
		{kind: colCPU, title: "CPU%", width: 8, right: true},
		{kind: colRSS, title: "RSS", width: 7, right: true},
		{kind: colSwap, title: "SWAP", width: 6, right: true},
		{kind: colUser, title: "USER", width: 8},
		{kind: colState, title: "STATE", width: 5},
		{kind: colUnit, title: "UNIT", width: 14},
		{kind: colCommand, title: "COMMAND", width: 0, flex: true},
	}
}

func chooseColumns(width int) []colSpec {
	if width < 6 {
		if width < 1 {
			width = 1
		}
		return []colSpec{{kind: colCommand, title: "COMMAND", width: width, flex: true}}
	}
	const minCommand = 18
	reqWidths := map[colKind]int{colPID: 6, colCPU: 8, colRSS: 7, colState: 5}
	required := []colKind{colPID, colCPU, colRSS, colState}
	occFor := func(kinds []colKind) int {
		occ := 0
		for i, k := range kinds {
			if i > 0 {
				occ++
			}
			occ += reqWidths[k]
		}
		return occ
	}
	for len(required) > 1 {
		if occFor(required)+1+minCommand <= width {
			break
		}
		required = required[:len(required)-1]
	}
	baseOcc := occFor(required)
	include := map[colKind]bool{colCommand: true}
	for _, k := range required {
		include[k] = true
	}
	optional := []colDescriptor{
		{colUser, 8},
		{colUnit, 14},
		{colSwap, 6},
	}
	for _, c := range optional {
		newOcc := baseOcc + 1 + c.width
		if newOcc+1+minCommand <= width {
			include[c.kind] = true
			baseOcc = newOcc
		}
	}
	cols := make([]colSpec, 0, len(allColumns()))
	occ := 0
	for _, spec := range allColumns() {
		if spec.kind == colCommand || !include[spec.kind] {
			continue
		}
		if occ > 0 {
			occ++
		}
		occ += spec.width
		cols = append(cols, spec)
	}
	cmdWidth := width - occ
	if len(cols) > 0 {
		cmdWidth--
	}
	if cmdWidth < 1 {
		cmdWidth = 1
	}
	cols = append(cols, colSpec{kind: colCommand, title: "COMMAND", width: cmdWidth, flex: true})
	return cols
}

type colDescriptor struct {
	kind  colKind
	width int
}

func (a *App) renderList(dst *Surface, x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	markerW := 2
	if w < 30 {
		markerW = 0
	}
	tableW := w - markerW
	if tableW < 1 {
		tableW = 1
	}
	cols := chooseColumns(tableW)

	// Header row.
	dst.Fill(x, y, w, 1, " ", a.theme.Label)
	cx := x + markerW
	for i, c := range cols {
		if i > 0 {
			cx++
		}
		title := alignText(c.title, c.width, c.right)
		dst.PutText(cx, y, c.width, title, a.theme.Label)
		cx += c.width
	}

	visibleRows := h - 1
	if visibleRows <= 0 {
		return
	}
	if len(a.rows) == 0 {
		dst.Fill(x, y+1, w, 1, " ", a.theme.Text)
		msg := " No matching processes"
		if !a.haveSnapshot {
			msg = " Loading processes..."
		} else if !a.filters.Active() && a.query.Text == "" {
			msg = " No processes visible"
		}
		dst.PutText(x, y+1, w, msg, a.theme.Muted)
		return
	}

	selIdx := -1
	if a.selectedPos >= 0 && a.selectedPos < len(a.selectablePos) {
		selIdx = a.selectablePos[a.selectedPos]
	}
	if selIdx >= 0 {
		if selIdx < a.listScroll {
			a.listScroll = selIdx
		}
		if selIdx >= a.listScroll+visibleRows {
			a.listScroll = selIdx - visibleRows + 1
		}
	}
	maxScroll := len(a.rows) - visibleRows
	if maxScroll < 0 {
		maxScroll = 0
	}
	if a.listScroll > maxScroll {
		a.listScroll = maxScroll
	}
	if a.listScroll < 0 {
		a.listScroll = 0
	}

	for rowIdx := a.listScroll; rowIdx < len(a.rows) && rowIdx < a.listScroll+visibleRows; rowIdx++ {
		row := a.rows[rowIdx]
		ry := y + 1 + (rowIdx - a.listScroll)
		selected := !row.context && row.proc.ID == a.selected
		rowStyle := a.theme.Text
		switch {
		case selected:
			rowStyle = a.theme.Selected
		case row.context:
			rowStyle = a.theme.Muted
		case row.proc.RowState == model.Exited || row.proc.RowState == model.Denied || row.proc.RowState == model.Unavailable:
			rowStyle = a.theme.Warning
		case row.proc.KernelThread:
			rowStyle = a.theme.Muted
		}
		dst.Fill(x, ry, w, 1, " ", rowStyle)
		marker := "  "
		if selected {
			marker = "> "
		}
		if markerW == 2 {
			dst.PutText(x, ry, 2, marker, rowStyle)
		}
		cx = x + markerW
		for i, c := range cols {
			if i > 0 {
				cx++
			}
			text := formatColumnValue(c.kind, row, a.theme)
			dst.PutText(cx, ry, c.width, alignText(text, c.width, c.right), rowStyle)
			cx += c.width
		}
	}
}

func formatColumnValue(kind colKind, row tableRow, theme Theme) string {
	p := row.proc
	switch kind {
	case colPID:
		return strconv.Itoa(p.ID.PID)
	case colCPU:
		if p.CPU.State == model.Measured {
			return FormatCPU(p.CPU.Value)
		}
		return CompactAbsentLabel(p.CPU.State, p.CPU.Reason)
	case colRSS:
		if p.RSS.State == model.Measured {
			return FormatBytesCompact(p.RSS.Value)
		}
		return CompactAbsentLabel(p.RSS.State, p.RSS.Reason)
	case colSwap:
		if p.Swap.State == model.Measured {
			return FormatBytesCompact(p.Swap.Value)
		}
		return CompactAbsentLabel(p.Swap.State, p.Swap.Reason)
	case colUser:
		if p.UserInfo.State == model.Measured && p.UserInfo.Value != "" {
			return p.UserInfo.Value
		}
		if p.UserInfo.State != model.Measured {
			return CompactAbsentLabel(p.UserInfo.State, p.UserInfo.Reason)
		}
		if p.User != "" {
			return p.User
		}
		if p.UIDInfo.State == model.Measured {
			return strconv.FormatUint(uint64(p.UIDInfo.Value), 10)
		}
		return "-"
	case colState:
		return p.State.String()
	case colUnit:
		if p.Unit.State != model.Measured && p.Unit.State != model.Waiting {
			return CompactAbsentLabel(p.Unit.State, p.Unit.Reason)
		}
		if p.Unit.Unit != "" {
			return p.Unit.Unit
		}
		if p.ContainerID != "" {
			id := p.ContainerID
			if len(id) > 12 {
				id = id[:12]
			}
			return "container " + id
		}
		return "-"
	case colCommand:
		name := p.Name
		if name == "" && p.Exe.Value != "" {
			name = filepath.Base(p.Exe.Value)
		}
		if name == "" {
			name = "?"
		}
		indent := ""
		if row.depth > 0 {
			indent = strings.Repeat("  ", row.depth)
		}
		text := indent + name
		if !row.context {
			switch p.RowState {
			case model.Exited:
				text += " [exited]"
			case model.Denied:
				text += " [denied]"
			case model.Unavailable:
				text += " [unavailable]"
			case model.Stale:
				text += " [stale]"
			case model.Incomplete:
				if strings.Contains(strings.ToLower(p.Reason), "missing") {
					text += " [missing]"
				} else {
					text += " [incomplete]"
				}
			}
		}
		return text
	}
	return ""
}

func alignText(text string, width int, right bool) string {
	if width <= 0 {
		return ""
	}
	clean := SanitizeDisplay(text, width)
	if clean == "" {
		return strings.Repeat(" ", width)
	}
	cw := displayWidth(clean)
	pad := width - cw
	if pad < 0 {
		pad = 0
	}
	if right {
		return strings.Repeat(" ", pad) + clean
	}
	return clean + strings.Repeat(" ", pad)
}
