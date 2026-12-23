package tui

import (
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
)

// ContainerPicker is a keyboard-driven, searchable container selector used
// by Docker detail and (in Phase 5) capture target selection.
type ContainerPicker struct {
	all      []model.Container
	visible  []model.Container
	query    string
	selected int
	open     bool
}

// NewContainerPicker constructs a closed picker over containers.
func NewContainerPicker(containers []model.Container) *ContainerPicker {
	p := &ContainerPicker{}
	p.all = append([]model.Container(nil), containers...)
	p.rebuild()
	return p
}

// Open opens the picker with the latest container list.
func (p *ContainerPicker) Open(containers []model.Container) {
	p.all = append([]model.Container(nil), containers...)
	p.query = ""
	p.selected = 0
	p.open = true
	p.rebuild()
}

// Close closes the picker.
func (p *ContainerPicker) Close() {
	p.open = false
}

// IsOpen reports whether the picker is showing.
func (p *ContainerPicker) IsOpen() bool { return p != nil && p.open }

// Query returns the current keyboard filter text.
func (p *ContainerPicker) Query() string { return p.query }

// Visible returns the filtered containers in stable order.
func (p *ContainerPicker) Visible() []model.Container {
	if p == nil {
		return nil
	}
	return append([]model.Container(nil), p.visible...)
}

// Selected returns the highlighted container.
func (p *ContainerPicker) Selected() (model.Container, bool) {
	if p == nil || len(p.visible) == 0 || p.selected < 0 || p.selected >= len(p.visible) {
		return model.Container{}, false
	}
	return p.visible[p.selected], true
}

func (p *ContainerPicker) rebuild() {
	if p == nil {
		return
	}
	query := strings.ToLower(strings.TrimSpace(p.query))
	p.visible = p.visible[:0]
	for _, c := range p.all {
		if query == "" || containerMatchesQuery(c, query) {
			p.visible = append(p.visible, c)
		}
	}
	if p.selected >= len(p.visible) {
		p.selected = len(p.visible) - 1
	}
	if p.selected < 0 {
		p.selected = 0
	}
}

func containerMatchesQuery(c model.Container, lowerQuery string) bool {
	fields := []string{c.ID, c.Name, c.Image, c.State}
	if strings.HasPrefix(strings.ToLower(c.ID), lowerQuery) || strings.HasPrefix(strings.ToLower(c.Name), lowerQuery) {
		return true
	}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), lowerQuery) {
			return true
		}
	}
	for k, v := range c.Labels {
		if strings.Contains(strings.ToLower(k), lowerQuery) || strings.Contains(strings.ToLower(v), lowerQuery) {
			return true
		}
	}
	return false
}

// Update handles one key event while the picker is open. It returns the
// accepted container ID and true when Enter selected a container, and changed
// reports whether the visible rows or filter changed.
func (p *ContainerPicker) Update(ev KeyEvent) (acceptedID string, accepted bool, changed bool) {
	if !p.IsOpen() {
		return "", false, false
	}
	switch ev.Key {
	case KeyEsc:
		p.Close()
		return "", false, true
	case KeyEnter:
		if c, ok := p.Selected(); ok {
			p.Close()
			return c.ID, true, true
		}
		p.Close()
		return "", false, true
	case KeyUp:
		if p.selected > 0 {
			p.selected--
			return "", false, true
		}
	case KeyDown:
		if p.selected < len(p.visible)-1 {
			p.selected++
			return "", false, true
		}
	case KeyHome:
		p.selected = 0
		return "", false, true
	case KeyEnd:
		if len(p.visible) > 0 {
			p.selected = len(p.visible) - 1
		}
		return "", false, true
	case KeyPgUp:
		p.selected -= 8
		if p.selected < 0 {
			p.selected = 0
		}
		return "", false, true
	case KeyPgDn:
		p.selected += 8
		if p.selected >= len(p.visible) {
			p.selected = len(p.visible) - 1
		}
		if p.selected < 0 {
			p.selected = 0
		}
		return "", false, true
	case KeyBackspace:
		runes := []rune(p.query)
		if len(runes) > 0 {
			p.query = string(runes[:len(runes)-1])
			p.selected = 0
			p.rebuild()
			return "", false, true
		}
	case KeyRune:
		if isInputRune(ev.Rune) && len(p.query) < 128 {
			p.query += string(ev.Rune)
			p.selected = 0
			p.rebuild()
			return "", false, true
		}
	}
	return "", false, false
}

func (a *App) renderPicker(dst *Surface) {
	w, h := dst.Size()
	if w <= 0 || h <= 0 {
		return
	}
	theme := a.theme
	dst.Clear(theme.Text)
	dst.PutText(0, 0, w, " Container picker · searchable Docker containers", theme.Accent)
	query := ""
	if a.picker != nil {
		query = a.picker.query
	}
	dst.PutText(0, 1, w, " Search: "+query+"_", theme.Text)
	if h > 2 {
		dst.Fill(0, 2, w, 1, "-", theme.Rule)
	}
	visible := a.picker.Visible()
	if len(visible) == 0 {
		msg := " No matching containers"
		if len(a.picker.all) == 0 {
			msg = " No containers available"
			if a.haveContainers && a.containers.State != model.Measured {
				msg += " — " + restrictedStateLabel(a.containers.State, a.containers.Reason)
			}
		}
		if h > 3 {
			dst.PutText(0, 3, w, msg, theme.Muted)
		}
	} else {
		selected, _ := a.picker.Selected()
		start := 0
		rows := h - 4
		if rows < 1 {
			rows = 1
		}
		selIdx := 0
		for i, c := range visible {
			if c.ID == selected.ID {
				selIdx = i
				break
			}
		}
		if selIdx >= start+rows {
			start = selIdx - rows + 1
		}
		for i := 0; i < rows && start+i < len(visible); i++ {
			c := visible[start+i]
			style := theme.Text
			marker := "  "
			if start+i == selIdx {
				style = theme.Selected
				marker = "> "
			}
			dst.Fill(0, 3+i, w, 1, " ", style)
			line := marker + c.Name + " · " + shortContainerID(c.ID) + " · " + c.State + " · " + c.Image
			dst.PutText(0, 3+i, w, line, style)
		}
	}
	if h > 1 {
		dst.PutText(0, h-1, w, " Type to filter  arrows move  Enter select  Esc close", theme.Muted)
	}
}
