package tui

import (
	"strings"
	"unicode/utf8"

	"github.com/mmgghh/process-manager/internal/collector"
	"github.com/mmgghh/process-manager/internal/search"
)

var stateCycle = []string{"", "R", "S", "D", "T", "t", "Z", "X", "I", "?"}
var transportCycle = []string{"", "tcp", "udp"}
var portStateCycle = []string{"", "listening", "established"}

func (a *App) handleInputKey(ev KeyEvent) []Effect {
	switch a.inputMode {
	case inputSearch:
		return a.handleSearchKey(ev)
	case inputFilter:
		return a.handleFilterKey(ev)
	case inputProxyEndpoint:
		return a.handleProxyEndpointKey(ev)
	default:
		return nil
	}
}

func (a *App) activeSearchQuery() *search.Query {
	if a.lens == collector.ViewPorts {
		return &a.portQuery
	}
	return &a.query
}

func (a *App) applyActiveSearchChange() []Effect {
	if a.lens == collector.ViewPorts {
		a.rebuildPortRows()
		return nil
	}
	return a.rebuildRows()
}

func (a *App) handleSearchKey(ev KeyEvent) []Effect {
	q := a.activeSearchQuery()
	closeInput := func() {
		a.inputMode = inputNone
		a.dirty = true
	}
	switch ev.Key {
	case KeyRune:
		r := ev.Rune
		switch a.searchField {
		case 0:
			if isInputRune(r) {
				q.Text += string(r)
				a.dirty = true
				return a.applyActiveSearchChange()
			}
		case 1:
			if r == ' ' || r == 'x' || r == 'X' || r == 'c' || r == 'C' {
				q.MatchCase = !q.MatchCase
				a.dirty = true
				return a.applyActiveSearchChange()
			}
		case 2:
			if r == ' ' || r == 'x' || r == 'X' || r == 'e' || r == 'E' {
				q.ExactName = !q.ExactName
				a.dirty = true
				return a.applyActiveSearchChange()
			}
		}
		return nil
	case KeyBackspace:
		if a.searchField == 0 {
			q.Text = removeLastRune(q.Text)
			a.dirty = true
			return a.applyActiveSearchChange()
		}
		return nil
	case KeyTab:
		a.searchField = (a.searchField + 1) % 3
		a.dirty = true
		return nil
	case KeyBacktab:
		a.searchField = (a.searchField + 2) % 3
		a.dirty = true
		return nil
	case KeyEnter:
		switch a.searchField {
		case 0:
			closeInput()
			return nil
		case 1:
			q.MatchCase = !q.MatchCase
			a.dirty = true
			return a.applyActiveSearchChange()
		case 2:
			q.ExactName = !q.ExactName
			a.dirty = true
			return a.applyActiveSearchChange()
		}
	case KeyEsc:
		*q = search.Query{}
		closeInput()
		return a.applyActiveSearchChange()
	case KeyLeft, KeyRight:
		if a.searchField == 1 {
			q.MatchCase = !q.MatchCase
			a.dirty = true
			return a.applyActiveSearchChange()
		}
		if a.searchField == 2 {
			q.ExactName = !q.ExactName
			a.dirty = true
			return a.applyActiveSearchChange()
		}
	}
	return nil
}

func (a *App) handleFilterKey(ev KeyEvent) []Effect {
	if a.lens == collector.ViewPorts {
		return a.handlePortFilterKey(ev)
	}
	return a.handleProcessFilterKey(ev)
}

func (a *App) handleProcessFilterKey(ev KeyEvent) []Effect {
	const fields = 5
	switch ev.Key {
	case KeyRune:
		r := ev.Rune
		switch a.filterField {
		case 0:
			if isInputRune(r) {
				a.filters.Owner += string(r)
				a.dirty = true
				return a.rebuildRows()
			}
		case 1:
			if isInputRune(r) {
				a.filters.Unit += string(r)
				a.dirty = true
				return a.rebuildRows()
			}
		case 2:
			if r == ' ' || r == 'x' || r == 'X' {
				a.cycleState(1)
				a.dirty = true
				return a.rebuildRows()
			}
		case 3:
			if r == ' ' || r == 'x' || r == 'X' {
				a.filters.RecentCPU = !a.filters.RecentCPU
				a.dirty = true
				return a.rebuildRows()
			}
		case 4:
			if isInputRune(r) {
				a.filters.Container += string(r)
				a.dirty = true
				return a.rebuildRows()
			}
		}
		return nil
	case KeyBackspace:
		switch a.filterField {
		case 0:
			a.filters.Owner = removeLastRune(a.filters.Owner)
		case 1:
			a.filters.Unit = removeLastRune(a.filters.Unit)
		case 4:
			a.filters.Container = removeLastRune(a.filters.Container)
		}
		a.dirty = true
		return a.rebuildRows()
	case KeyTab:
		a.filterField = (a.filterField + 1) % fields
		a.dirty = true
		return nil
	case KeyBacktab:
		a.filterField = (a.filterField + fields - 1) % fields
		a.dirty = true
		return nil
	case KeyEnter:
		a.inputMode = inputNone
		a.dirty = true
		return nil
	case KeyEsc:
		a.filters = Filters{}
		a.inputMode = inputNone
		a.dirty = true
		return a.rebuildRows()
	case KeyLeft:
		if a.filterField == 2 {
			a.cycleState(-1)
			a.dirty = true
			return a.rebuildRows()
		}
		if a.filterField == 3 {
			a.filters.RecentCPU = !a.filters.RecentCPU
			a.dirty = true
			return a.rebuildRows()
		}
	case KeyRight:
		if a.filterField == 2 {
			a.cycleState(1)
			a.dirty = true
			return a.rebuildRows()
		}
		if a.filterField == 3 {
			a.filters.RecentCPU = !a.filters.RecentCPU
			a.dirty = true
			return a.rebuildRows()
		}
	}
	return nil
}

func (a *App) handlePortFilterKey(ev KeyEvent) []Effect {
	const fields = 4
	switch ev.Key {
	case KeyRune:
		r := ev.Rune
		switch a.filterField {
		case 0:
			if r == ' ' || r == 'x' || r == 'X' || r == 't' || r == 'T' || r == 'u' || r == 'U' {
				a.cyclePortTransport(1)
				a.dirty = true
				return a.rebuildPortRowsEffects()
			}
		case 1:
			if r == ' ' || r == 'x' || r == 'X' {
				a.cyclePortState(1)
				a.dirty = true
				return a.rebuildPortRowsEffects()
			}
		case 2:
			if isInputRune(r) {
				a.portFilters.Owner += string(r)
				a.dirty = true
				return a.rebuildPortRowsEffects()
			}
		case 3:
			if isInputRune(r) {
				a.portFilters.Container += string(r)
				a.dirty = true
				return a.rebuildPortRowsEffects()
			}
		}
		return nil
	case KeyBackspace:
		switch a.filterField {
		case 2:
			a.portFilters.Owner = removeLastRune(a.portFilters.Owner)
		case 3:
			a.portFilters.Container = removeLastRune(a.portFilters.Container)
		}
		a.dirty = true
		return a.rebuildPortRowsEffects()
	case KeyTab:
		a.filterField = (a.filterField + 1) % fields
		a.dirty = true
		return nil
	case KeyBacktab:
		a.filterField = (a.filterField + fields - 1) % fields
		a.dirty = true
		return nil
	case KeyEnter:
		a.inputMode = inputNone
		a.dirty = true
		return nil
	case KeyEsc:
		a.portFilters = PortFilters{}
		a.inputMode = inputNone
		a.dirty = true
		return a.rebuildPortRowsEffects()
	case KeyLeft:
		if a.filterField == 0 {
			a.cyclePortTransport(-1)
			a.dirty = true
			return a.rebuildPortRowsEffects()
		}
		if a.filterField == 1 {
			a.cyclePortState(-1)
			a.dirty = true
			return a.rebuildPortRowsEffects()
		}
	case KeyRight:
		if a.filterField == 0 {
			a.cyclePortTransport(1)
			a.dirty = true
			return a.rebuildPortRowsEffects()
		}
		if a.filterField == 1 {
			a.cyclePortState(1)
			a.dirty = true
			return a.rebuildPortRowsEffects()
		}
	}
	return nil
}

func (a *App) handleProxyEndpointKey(ev KeyEvent) []Effect {
	switch ev.Key {
	case KeyRune:
		if isInputRune(ev.Rune) && len(a.proxyInput) < 300 {
			a.proxyInput += string(ev.Rune)
			a.proxyInputErr = ""
			a.dirty = true
		}
	case KeyBackspace:
		a.proxyInput = removeLastRune(a.proxyInput)
		a.proxyInputErr = ""
		a.dirty = true
	case KeyEsc:
		a.inputMode = inputNone
		a.proxyInput = ""
		a.proxyInputErr = ""
		a.dirty = true
	case KeyEnter:
		endpoint, err := parseProxyEndpointInput(a.proxyInput)
		if err != nil {
			a.proxyInputErr = err.Error()
			a.dirty = true
			return nil
		}
		duplicate := false
		for _, existing := range a.proxyKnown {
			if existing.Host == endpoint.Host && existing.Port == endpoint.Port && existing.Transport == endpoint.Transport {
				duplicate = true
				break
			}
		}
		if !duplicate {
			a.proxyKnown = append(a.proxyKnown, endpoint)
		}
		a.proxyResolveEnabled = false
		a.refreshProxyEvidence()
		a.inputMode = inputNone
		a.proxyInput = ""
		a.proxyInputErr = ""
		a.dirty = true
	}
	return nil
}

func (a *App) cycleState(dir int) {
	idx := 0
	for i, v := range stateCycle {
		if v == a.filters.State {
			idx = i
			break
		}
	}
	idx = (idx + dir + len(stateCycle)) % len(stateCycle)
	a.filters.State = stateCycle[idx]
}

func (a *App) cyclePortTransport(dir int) {
	idx := 0
	for i, v := range transportCycle {
		if v == a.portFilters.Transport {
			idx = i
			break
		}
	}
	idx = (idx + dir + len(transportCycle)) % len(transportCycle)
	a.portFilters.Transport = transportCycle[idx]
}

func (a *App) cyclePortState(dir int) {
	idx := 0
	for i, v := range portStateCycle {
		if v == a.portFilters.State {
			idx = i
			break
		}
	}
	idx = (idx + dir + len(portStateCycle)) % len(portStateCycle)
	a.portFilters.State = portStateCycle[idx]
}

func isInputRune(r rune) bool {
	return r >= 0x20 && r != 0x7f
}

func removeLastRune(s string) string {
	if s == "" {
		return ""
	}
	_, size := utf8.DecodeLastRuneInString(s)
	if size <= 0 || size > len(s) {
		return s[:len(s)-1]
	}
	return s[:len(s)-size]
}

var _ = strings.TrimSpace
