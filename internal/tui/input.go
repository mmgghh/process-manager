package tui

import (
	"unicode/utf8"

	"github.com/mmgghh/process-manager/internal/search"
)

var stateCycle = []string{"", "R", "S", "D", "T", "t", "Z", "X", "I", "?"}

func (a *App) handleInputKey(ev KeyEvent) []Effect {
	switch a.inputMode {
	case inputSearch:
		return a.handleSearchKey(ev)
	case inputFilter:
		return a.handleFilterKey(ev)
	default:
		return nil
	}
}

func (a *App) handleSearchKey(ev KeyEvent) []Effect {
	switch ev.Key {
	case KeyRune:
		r := ev.Rune
		switch a.searchField {
		case 0:
			if isInputRune(r) {
				a.query.Text += string(r)
				a.dirty = true
				return a.rebuildRows()
			}
		case 1:
			if r == ' ' || r == 'x' || r == 'X' || r == 'c' || r == 'C' {
				a.query.MatchCase = !a.query.MatchCase
				a.dirty = true
				return a.rebuildRows()
			}
		case 2:
			if r == ' ' || r == 'x' || r == 'X' || r == 'e' || r == 'E' {
				a.query.ExactName = !a.query.ExactName
				a.dirty = true
				return a.rebuildRows()
			}
		}
		return nil
	case KeyBackspace:
		if a.searchField == 0 {
			a.query.Text = removeLastRune(a.query.Text)
			a.dirty = true
			return a.rebuildRows()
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
			a.inputMode = inputNone
			a.dirty = true
			return nil
		case 1:
			a.query.MatchCase = !a.query.MatchCase
			a.dirty = true
			return a.rebuildRows()
		case 2:
			a.query.ExactName = !a.query.ExactName
			a.dirty = true
			return a.rebuildRows()
		}
	case KeyEsc:
		a.query = search.Query{}
		a.inputMode = inputNone
		a.dirty = true
		return a.rebuildRows()
	case KeyLeft, KeyRight:
		if a.searchField == 1 {
			a.query.MatchCase = !a.query.MatchCase
			a.dirty = true
			return a.rebuildRows()
		}
		if a.searchField == 2 {
			a.query.ExactName = !a.query.ExactName
			a.dirty = true
			return a.rebuildRows()
		}
	}
	return nil
}

func (a *App) handleFilterKey(ev KeyEvent) []Effect {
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
		}
		return nil
	case KeyBackspace:
		switch a.filterField {
		case 0:
			a.filters.Owner = removeLastRune(a.filters.Owner)
		case 1:
			a.filters.Unit = removeLastRune(a.filters.Unit)
		}
		a.dirty = true
		return a.rebuildRows()
	case KeyTab:
		a.filterField = (a.filterField + 1) % 4
		a.dirty = true
		return nil
	case KeyBacktab:
		a.filterField = (a.filterField + 3) % 4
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
