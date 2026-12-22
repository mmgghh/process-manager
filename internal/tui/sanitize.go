package tui

import (
	"strings"
	"unicode/utf8"

	"github.com/clipperhouse/displaywidth"
	"github.com/clipperhouse/uax29/v2/graphemes"
)

// MaxSanitizeInputBytes bounds the amount of untrusted input inspected by
// SanitizeDisplay. Longer strings are truncated at this boundary.
const MaxSanitizeInputBytes = 1 << 20

// SanitizeDisplay converts untrusted process, socket, Docker, or capture text
// into inert printable display text. Control characters, ESC sequences, C1
// controls, DEL, line breaks, and bidi overrides are escaped visibly; invalid
// UTF-8 bytes become U+FFFD. The result is truncated to at most maxCells
// display cells without splitting grapheme clusters. A non-positive maxCells
// returns the empty string.
func SanitizeDisplay(s string, maxCells int) string {
	if maxCells <= 0 || s == "" {
		return ""
	}
	if len(s) > MaxSanitizeInputBytes {
		s = trimIncompleteRuneTail(s[:MaxSanitizeInputBytes])
	}

	clean := sanitizeString(s)
	if clean == "" {
		return ""
	}
	if isPrintableASCII(clean) {
		if len(clean) <= maxCells {
			return clean
		}
		return clean[:maxCells]
	}

	var b strings.Builder
	b.Grow(len(clean))
	total := 0
	g := graphemes.FromString(clean)
	for g.Next() {
		cluster := g.Value()
		w := displaywidth.String(cluster)
		if w < 0 {
			w = 0
		}
		if total+w > maxCells {
			break
		}
		b.WriteString(cluster)
		total += w
	}
	return b.String()
}

func displayWidth(s string) int {
	return displaywidth.String(s)
}

// trimIncompleteRuneTail drops an incomplete UTF-8 sequence at the end of a
// byte slice (for example, a multi-byte rune cut by the 1 MiB cap).
func trimIncompleteRuneTail(b string) string {
	if len(b) == 0 {
		return b
	}
	limit := 4
	if len(b) < limit {
		limit = len(b)
	}
	for back := 1; back <= limit; back++ {
		idx := len(b) - back
		if !utf8.RuneStart(b[idx]) {
			continue
		}
		if !utf8.FullRuneInString(b[idx:]) {
			return b[:idx]
		}
		return b
	}
	return b
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func sanitizeString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteRune(utf8.RuneError)
			i++
			continue
		}
		if esc, unsafe := escapeUnsafeRune(r); unsafe {
			b.WriteString(esc)
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

func escapeUnsafeRune(r rune) (string, bool) {
	switch r {
	case '\n':
		return `\n`, true
	case '\r':
		return `\r`, true
	case '\t':
		return `\t`, true
	}
	if r < 0x20 || r == 0x7f {
		return `\x` + hexDigits(r, 2), true
	}
	if r >= 0x80 && r <= 0x9f {
		return `\u` + hexDigits(r, 4), true
	}
	if isBidiControl(r) || r == 0x2028 || r == 0x2029 {
		return `\u` + hexDigits(r, 4), true
	}
	return "", false
}

func isBidiControl(r rune) bool {
	switch {
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r >= 0x206a && r <= 0x206f:
		return true
	case r == 0x200e || r == 0x200f || r == 0x061c:
		return true
	default:
		return false
	}
}

func hexDigits(r rune, width int) string {
	const digits = "0123456789abcdef"
	out := make([]byte, width)
	v := uint32(r)
	for i := width - 1; i >= 0; i-- {
		out[i] = digits[v&0xf]
		v >>= 4
	}
	return string(out)
}
