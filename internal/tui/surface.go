package tui

import (
	"fmt"
	"strings"
)

// Cell is one display cell in a Surface. Continuation cells belong to the
// wide grapheme stored in the cell immediately to their left.
type Cell struct {
	Text         string
	Style        Style
	Wide         bool
	Continuation bool
}

// Surface is a fixed-size cell buffer that stores only sanitized text. It is
// independent of tcell so layouts, golden fixtures, and tests are deterministic.
type Surface struct {
	width  int
	height int
	cells  []Cell
}

// NewSurface creates a blank surface filled with spaces.
func NewSurface(width, height int) *Surface {
	if width < 0 {
		width = 0
	}
	if height < 0 {
		height = 0
	}
	s := &Surface{width: width, height: height, cells: make([]Cell, width*height)}
	s.Clear(Style{})
	return s
}

// Size returns the surface dimensions in cells.
func (s *Surface) Size() (width, height int) {
	if s == nil {
		return 0, 0
	}
	return s.width, s.height
}

// Clear resets every cell to a space with the given style.
func (s *Surface) Clear(style Style) {
	if s == nil {
		return
	}
	for i := range s.cells {
		s.cells[i] = Cell{Text: " ", Style: style}
	}
}

func (s *Surface) inBounds(x, y int) bool {
	return s != nil && x >= 0 && x < s.width && y >= 0 && y < s.height
}

func (s *Surface) index(x, y int) int { return y*s.width + x }

// Cell returns the cell at x,y, or a blank cell when out of bounds.
func (s *Surface) Cell(x, y int) Cell {
	if !s.inBounds(x, y) {
		return Cell{Text: " "}
	}
	return s.cells[s.index(x, y)]
}

// RowText returns the visible text of row y. Wide grapheme cells contribute
// their grapheme once; continuation cells contribute nothing.
func (s *Surface) RowText(y int) string {
	if s == nil || y < 0 || y >= s.height {
		return ""
	}
	var b strings.Builder
	b.Grow(s.width)
	for x := 0; x < s.width; x++ {
		c := s.cells[s.index(x, y)]
		if c.Continuation {
			continue
		}
		b.WriteString(c.Text)
	}
	return b.String()
}

// Text returns all rows joined by newlines.
func (s *Surface) Text() string {
	if s == nil {
		return ""
	}
	rows := make([]string, s.height)
	for y := 0; y < s.height; y++ {
		rows[y] = s.RowText(y)
	}
	return strings.Join(rows, "\n")
}

// Fill writes a single sanitized grapheme repeated across a rectangle,
// clipping to surface bounds.
func (s *Surface) Fill(x, y, w, h int, text string, style Style) {
	if s == nil || w <= 0 || h <= 0 {
		return
	}
	cluster := firstGrapheme(SanitizeDisplay(text, 2))
	if cluster == "" {
		cluster = " "
	}
	gw := graphemeWidth(cluster)
	if gw <= 0 {
		cluster = " "
		gw = 1
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > s.width {
		x1 = s.width
	}
	if y1 > s.height {
		y1 = s.height
	}
	for row := y0; row < y1; row++ {
		for col := x0; col < x1; col++ {
			if gw == 2 && (col-x)%2 != 0 {
				continue
			}
			if gw == 2 && col+1 >= x1 {
				continue
			}
			s.writeGrapheme(col, row, cluster, style, gw, " ")
		}
	}
}

// Put writes the first sanitized grapheme of text at x,y and returns the
// number of cells it occupies (0 if it does not fit).
func (s *Surface) Put(x, y int, text string, style Style) int {
	if !s.inBounds(x, y) {
		return 0
	}
	cluster := firstGrapheme(SanitizeDisplay(text, 2))
	if cluster == "" {
		return 0
	}
	gw := graphemeWidth(cluster)
	if gw <= 0 {
		return 0
	}
	if x+gw > s.width {
		return 0
	}
	s.writeGrapheme(x, y, cluster, style, gw, " ")
	return gw
}

// PutText writes sanitized text starting at x,y, clipped to maxWidth display
// cells and the surface bounds. It returns the number of cells written.
func (s *Surface) PutText(x, y, maxWidth int, text string, style Style) int {
	if s == nil || !s.inBounds(x, y) || maxWidth <= 0 {
		return 0
	}
	limit := maxWidth
	if x+limit > s.width {
		limit = s.width - x
	}
	if limit <= 0 {
		return 0
	}
	clean := SanitizeDisplay(text, limit)
	if clean == "" {
		return 0
	}
	total := 0
	g := graphemesFromString(clean)
	for g.Next() {
		cluster := g.Value()
		gw := graphemeWidth(cluster)
		if gw == 0 {
			// Attach standalone zero-width graphemes to the previous cell.
			if total > 0 {
				cx := x + total - 1
				cell := s.cells[s.index(cx, y)]
				if cell.Wide {
					cx++
				}
				idx := s.index(cx, y)
				if idx >= 0 && idx < len(s.cells) && !s.cells[idx].Continuation {
					s.cells[idx].Text += cluster
				}
			}
			continue
		}
		if total+gw > limit || x+total+gw > s.width {
			break
		}
		writeStyle := style
		if x+total >= s.width {
			break
		}
		s.writeGrapheme(x+total, y, cluster, writeStyle, gw, " ")
		total += gw
	}
	return total
}

func (s *Surface) writeGrapheme(x, y int, cluster string, style Style, width int, blank string) {
	if !s.inBounds(x, y) {
		return
	}
	// Clear any wide grapheme overlapped by the new cells.
	for dx := 0; dx < width; dx++ {
		cx := x + dx
		if !s.inBounds(cx, y) {
			continue
		}
		old := s.cells[s.index(cx, y)]
		if old.Continuation && cx > 0 {
			prev := &s.cells[s.index(cx-1, y)]
			*prev = Cell{Text: blank, Style: style}
		}
		if old.Wide && cx+1 < s.width {
			next := &s.cells[s.index(cx+1, y)]
			if next.Continuation {
				*next = Cell{Text: blank, Style: style}
			}
		}
	}
	cell := Cell{Text: cluster, Style: style, Wide: width > 1}
	s.cells[s.index(x, y)] = cell
	for dx := 1; dx < width && x+dx < s.width; dx++ {
		s.cells[s.index(x+dx, y)] = Cell{Text: "", Style: style, Continuation: true}
	}
}

// Golden returns a deterministic serialization of cell content and styles.
func (s *Surface) Golden() string {
	if s == nil {
		return "NIL\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "SIZE %dx%d\n", s.width, s.height)
	for y := 0; y < s.height; y++ {
		fmt.Fprintf(&b, "ROW %d TEXT %q\n", y, s.RowText(y))
		b.WriteString("ROW ")
		fmt.Fprintf(&b, "%d STYLES", y)
		x := 0
		for x < s.width {
			style := s.cells[s.index(x, y)].Style
			start := x
			for x < s.width && s.cells[s.index(x, y)].Style == style {
				x++
			}
			fmt.Fprintf(&b, " %d:%d=%s", start, x-start, style)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
