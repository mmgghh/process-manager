package tui

import (
	"fmt"
	"strings"

	"github.com/clipperhouse/displaywidth"
	"github.com/clipperhouse/uax29/v2/graphemes"
)

// Color is a named 16-color terminal color or the terminal default.
type Color uint8

const (
	ColorDefault Color = iota
	ColorBlack
	ColorRed
	ColorGreen
	ColorYellow
	ColorBlue
	ColorMagenta
	ColorCyan
	ColorWhite
	ColorBrightBlack
	ColorBrightRed
	ColorBrightGreen
	ColorBrightYellow
	ColorBrightBlue
	ColorBrightMagenta
	ColorBrightCyan
	ColorBrightWhite
)

func (c Color) String() string {
	switch c {
	case ColorBlack:
		return "black"
	case ColorRed:
		return "red"
	case ColorGreen:
		return "green"
	case ColorYellow:
		return "yellow"
	case ColorBlue:
		return "blue"
	case ColorMagenta:
		return "magenta"
	case ColorCyan:
		return "cyan"
	case ColorWhite:
		return "white"
	case ColorBrightBlack:
		return "bright-black"
	case ColorBrightRed:
		return "bright-red"
	case ColorBrightGreen:
		return "bright-green"
	case ColorBrightYellow:
		return "bright-yellow"
	case ColorBrightBlue:
		return "bright-blue"
	case ColorBrightMagenta:
		return "bright-magenta"
	case ColorBrightCyan:
		return "bright-cyan"
	case ColorBrightWhite:
		return "bright-white"
	default:
		return "default"
	}
}

// Style describes a cell's foreground/background color and text attributes.
type Style struct {
	Fg        Color
	Bg        Color
	Bold      bool
	Dim       bool
	Italic    bool
	Reverse   bool
	Underline bool
}

// String returns a stable readable encoding used by golden surface fixtures.
func (s Style) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "fg=%s bg=%s", s.Fg, s.Bg)
	if s.Bold {
		b.WriteString(" bold")
	}
	if s.Dim {
		b.WriteString(" dim")
	}
	if s.Italic {
		b.WriteString(" italic")
	}
	if s.Reverse {
		b.WriteString(" reverse")
	}
	if s.Underline {
		b.WriteString(" underline")
	}
	return b.String()
}

// Token names semantic style roles used by the interface.
type Token uint8

const (
	TokenText Token = iota
	TokenMuted
	TokenAccent
	TokenSelected
	TokenWarning
	TokenDanger
	TokenLabel
	TokenRule
	tokenCount
)

func (t Token) String() string {
	switch t {
	case TokenText:
		return "Text"
	case TokenMuted:
		return "Muted"
	case TokenAccent:
		return "Accent"
	case TokenSelected:
		return "Selected"
	case TokenWarning:
		return "Warning"
	case TokenDanger:
		return "Danger"
	case TokenLabel:
		return "Label"
	case TokenRule:
		return "Rule"
	default:
		return "Unknown"
	}
}

// Theme maps semantic tokens to styles. A theme is immutable by value.
type Theme struct {
	name    string
	noColor bool

	Text     Style
	Muted    Style
	Accent   Style
	Selected Style
	Warning  Style
	Danger   Style
	Label    Style
	Rule     Style
}

// Style returns the style for a semantic token.
func (t Theme) Style(token Token) Style {
	switch token {
	case TokenText:
		return t.Text
	case TokenMuted:
		return t.Muted
	case TokenAccent:
		return t.Accent
	case TokenSelected:
		return t.Selected
	case TokenWarning:
		return t.Warning
	case TokenDanger:
		return t.Danger
	case TokenLabel:
		return t.Label
	case TokenRule:
		return t.Rule
	default:
		return Style{}
	}
}

// IsNoColor reports whether this theme avoids colors.
func (t Theme) IsNoColor() bool { return t.noColor }

// Name returns the theme's stable name.
func (t Theme) Name() string { return t.name }

// DefaultTheme returns the 16-color theme.
func DefaultTheme() Theme {
	return Theme{
		name:     "default",
		Text:     Style{Fg: ColorDefault, Bg: ColorDefault},
		Muted:    Style{Fg: ColorBrightBlack, Bg: ColorDefault, Dim: true},
		Accent:   Style{Fg: ColorCyan, Bg: ColorDefault, Bold: true},
		Selected: Style{Fg: ColorBrightWhite, Bg: ColorBlue, Bold: true},
		Warning:  Style{Fg: ColorYellow, Bg: ColorDefault, Bold: true},
		Danger:   Style{Fg: ColorRed, Bg: ColorDefault, Bold: true},
		Label:    Style{Fg: ColorCyan, Bg: ColorDefault},
		Rule:     Style{Fg: ColorBrightBlack, Bg: ColorDefault},
	}
}

// NoColorTheme returns the monochrome/no-color theme used when NO_COLOR is
// set or the terminal lacks color support. Hierarchy and selection are
// communicated with text labels and attributes.
func NoColorTheme() Theme {
	return Theme{
		name:     "no-color",
		noColor:  true,
		Text:     Style{},
		Muted:    Style{Dim: true},
		Accent:   Style{Bold: true},
		Selected: Style{Reverse: true},
		Warning:  Style{Underline: true},
		Danger:   Style{Bold: true, Underline: true},
		Label:    Style{Italic: true},
		Rule:     Style{Dim: true, Italic: true},
	}
}

// ThemeForEnv selects a theme from environment values. NO_COLOR with a
// non-empty value (per no-color.org) and TERM=dumb disable color.
func ThemeForEnv(getenv func(string) string) Theme {
	if getenv == nil {
		return DefaultTheme()
	}
	if getenv("NO_COLOR") != "" || getenv("TERM") == "dumb" {
		return NoColorTheme()
	}
	return DefaultTheme()
}

func graphemeWidth(cluster string) int {
	return displaywidth.String(cluster)
}

func firstGrapheme(s string) string {
	if s == "" {
		return ""
	}
	g := graphemes.FromString(s)
	if !g.Next() {
		return ""
	}
	return g.Value()
}
