package tui

import (
	"strings"
	"testing"
)

func TestSurfaceSizeFillAndClear(t *testing.T) {
	s := NewSurface(8, 3)
	if w, h := s.Size(); w != 8 || h != 3 {
		t.Fatalf("Size() = %d,%d want 8,3", w, h)
	}
	s.Fill(0, 0, 8, 3, " ", DefaultTheme().Text)
	if got := s.RowText(0); got != "        " {
		t.Fatalf("filled row = %q", got)
	}
	s.Fill(1, 1, 3, 1, "-", DefaultTheme().Rule)
	if got := s.RowText(1); got != " ---    " {
		t.Fatalf("partial fill row = %q", got)
	}
	if cell := s.Cell(2, 1); cell.Text != "-" || cell.Style != DefaultTheme().Rule {
		t.Fatalf("filled cell = %#v", cell)
	}
	// Out-of-bounds fill must clip safely.
	s.Fill(-2, -2, 4, 4, "x", DefaultTheme().Text)
	if s.Cell(0, 0).Text != "x" {
		t.Fatalf("clipped fill did not overlap origin")
	}
}

func TestSurfacePutTextStoresOnlySanitizedText(t *testing.T) {
	s := NewSurface(24, 2)
	s.Fill(0, 0, 24, 2, " ", DefaultTheme().Text)
	n := s.PutText(0, 0, 20, "a\x1b[2J\u202e\x07b", DefaultTheme().Warning)
	if n > 20 {
		t.Fatalf("PutText wrote %d cells > 20", n)
	}
	row := s.RowText(0)
	if strings.ContainsAny(row, "\x1b\x07\u202e") {
		t.Fatalf("unsafe rune stored in surface: %q", row)
	}
	if !strings.Contains(row, `\x1b`) || !strings.Contains(row, `\u202e`) {
		t.Fatalf("escaped control text missing from surface: %q", row)
	}
	if cell := s.Cell(0, 0); cell.Style != DefaultTheme().Warning {
		t.Fatalf("style = %#v", cell.Style)
	}
}

func TestSurfacePutTextClipsAndHandlesWideAndCombining(t *testing.T) {
	s := NewSurface(6, 2)
	s.Fill(0, 0, 6, 2, " ", DefaultTheme().Text)
	// Wide CJK consumes two cells; next grapheme starts at column 2.
	n := s.PutText(0, 0, 6, "世界abc", DefaultTheme().Text)
	if n != 6 {
		t.Fatalf("PutText wide wrote %d cells, want 6", n)
	}
	if s.Cell(0, 0).Text != "世" || !s.Cell(0, 0).Wide {
		t.Fatalf("cell 0 = %#v", s.Cell(0, 0))
	}
	if !s.Cell(1, 0).Continuation {
		t.Fatalf("cell 1 should be continuation: %#v", s.Cell(1, 0))
	}
	if s.Cell(2, 0).Text != "界" || !s.Cell(2, 0).Wide {
		t.Fatalf("cell 2 = %#v", s.Cell(2, 0))
	}
	if s.Cell(4, 0).Text != "a" || s.Cell(5, 0).Text != "b" {
		t.Fatalf("clipped trailing cells: %q", s.RowText(0))
	}

	// Combining mark stays attached to its base cell.
	s.Fill(0, 1, 6, 1, " ", DefaultTheme().Text)
	s.PutText(0, 1, 6, "e\u0301x", DefaultTheme().Text)
	if got := s.Cell(0, 1).Text; got != "e\u0301" {
		t.Fatalf("combining cell = %q", got)
	}
	if got := s.Cell(1, 1).Text; got != "x" {
		t.Fatalf("cell after combining = %q", got)
	}

	// A wide grapheme that does not fit at the right edge is not split.
	s.Fill(0, 1, 6, 1, " ", DefaultTheme().Text)
	s.PutText(5, 1, 6, "界", DefaultTheme().Text)
	if got := s.RowText(1); got != "      " {
		t.Fatalf("wide char split at edge: %q", got)
	}
}

func TestSurfacePutSingleGrapheme(t *testing.T) {
	s := NewSurface(4, 1)
	s.Fill(0, 0, 4, 1, " ", DefaultTheme().Text)
	w := s.Put(1, 0, "\x1b[31mX", DefaultTheme().Danger)
	if w != 1 {
		t.Fatalf("Put width = %d, want 1", w)
	}
	if got := s.Cell(1, 0).Text; got != `\` {
		t.Fatalf("Put sanitized first cell = %q", got)
	}
	s.Put(2, 0, "界", DefaultTheme().Accent)
	if !s.Cell(2, 0).Wide || !s.Cell(3, 0).Continuation {
		t.Fatalf("wide Put not stored across two cells: %#v %#v", s.Cell(2, 0), s.Cell(3, 0))
	}
	// Overwriting part of a wide grapheme clears the orphaned continuation.
	s.Put(2, 0, "a", DefaultTheme().Text)
	if s.Cell(2, 0).Text != "a" || s.Cell(3, 0).Continuation {
		t.Fatalf("overwrite left stale wide continuation: %#v", s.Cell(3, 0))
	}
}

func TestSurfaceGoldenDumpIsDeterministic(t *testing.T) {
	s := NewSurface(6, 2)
	theme := DefaultTheme()
	s.Fill(0, 0, 6, 2, " ", theme.Text)
	s.PutText(0, 0, 6, "abc", theme.Accent)
	s.PutText(0, 1, 6, "\x1b", theme.Danger)
	a := s.Golden()
	if a != s.Golden() {
		t.Fatalf("Golden not deterministic")
	}
	if !strings.Contains(a, "SIZE 6x2") || !strings.Contains(a, "abc") || !strings.Contains(a, `\x1b`) {
		t.Fatalf("Golden missing content:\n%s", a)
	}
	if !strings.Contains(a, "Accent") && !strings.Contains(a, "fg=") {
		t.Fatalf("Golden missing style information:\n%s", a)
	}
}
