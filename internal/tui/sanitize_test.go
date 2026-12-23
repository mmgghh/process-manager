package tui

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func isForbiddenRune(r rune) bool {
	if r == '\t' || r == '\n' || r == '\r' {
		return true
	}
	if r < 0x20 || r == 0x7f {
		return true
	}
	if r >= 0x80 && r <= 0x9f {
		return true
	}
	// Bidi overrides and isolates (plus directional marks and ALM).
	switch {
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x200e || r == 0x200f || r == 0x061c:
		return true
	}
	if unicode.IsControl(r) {
		return true
	}
	return false
}

func assertSafeDisplay(t *testing.T, s string) {
	t.Helper()
	if !utf8.ValidString(s) {
		t.Fatalf("sanitized string is not valid UTF-8: %q", s)
	}
	for _, r := range s {
		if isForbiddenRune(r) {
			t.Fatalf("sanitized string contains forbidden rune %U: %q", r, s)
		}
	}
}

func TestSanitizedTextHasNoControlOrBidiRunes(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"esc csi erase", "\x1b[2Jclear"},
		{"osc 8 hyperlink", "\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\"},
		{"osc 52 clipboard", "\x1b]52;c;c2VjcmV0\x07"},
		{"c1 csi", "\u009b31mred\u009b0m"},
		{"c1 osc st", "\u009d0;title\u009c"},
		{"raw c0", "a\x00b\x07c\x1fd"},
		{"del", "a\x7fb"},
		{"newline tab carriage return", "line1\nline2\tcol\rrewind"},
		{"bidi overrides", "safe\u202esafe\u202csafe\u2066iso\u2069"},
		{"bidi all ranges", "a\u202ab\u202bb\u202cb\u202db\u202eb\u2066c\u2067c\u2068c\u2069c"},
		{"directional marks", "a\u200eb\u200fc\u061cd"},
		{"invalid utf8", "bad\xff\xfe\xc3end"},
		{"esc at end", "tail\x1b"},
		{"escape all controls", string([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 27, 31, 127})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := SanitizeDisplay(tc.in, 400)
			assertSafeDisplay(t, out)
			if strings.ContainsRune(out, '\x1b') || strings.ContainsAny(out, "\u202a\u202e\u2066\u2069") {
				t.Fatalf("raw unsafe sequence survived: %q", out)
			}
		})
	}

	// Unsafe code points are escaped visibly rather than silently dropped.
	if got := SanitizeDisplay("a\x1bb", 100); !strings.Contains(got, `\x1b`) {
		t.Fatalf("ESC should be escaped visibly, got %q", got)
	}
	if got := SanitizeDisplay("a\nb", 100); !strings.Contains(got, `\n`) {
		t.Fatalf("newline should be escaped visibly, got %q", got)
	}
	if got := SanitizeDisplay("a\u202eb", 100); !strings.Contains(got, `\u202e`) {
		t.Fatalf("bidi override should be escaped visibly, got %q", got)
	}
	if got := SanitizeDisplay("a\tb\rc", 100); got != `a\tb\rc` {
		t.Fatalf("tab/CR escaping = %q", got)
	}
	if got := SanitizeDisplay("a\x7fb", 100); !strings.Contains(got, `\x7f`) {
		t.Fatalf("DEL should be escaped visibly, got %q", got)
	}
	if got := SanitizeDisplay("a\u009bb", 100); !strings.Contains(got, `\u009b`) {
		t.Fatalf("C1 control should be escaped visibly, got %q", got)
	}
}

func TestSanitizePreservesPrintableUnicode(t *testing.T) {
	printable := []string{
		"plain ASCII 123 !@#",
		"héllo wörld",
		"日本語のテキスト",
		"emoji 😀 🚀",
		"e\u0301 combining",
		"👨\u200d👩\u200d👧\u200d👦 family",
		"Ω≈ç√∫˜µ≤≥÷",
	}
	for _, in := range printable {
		out := SanitizeDisplay(in, 200)
		if out != in {
			t.Fatalf("SanitizeDisplay(%q) = %q, want unchanged", in, out)
		}
		assertSafeDisplay(t, out)
	}

	invalid := SanitizeDisplay("ok\xffok", 100)
	if !strings.ContainsRune(invalid, utf8.RuneError) {
		t.Fatalf("invalid UTF-8 should be replaced with U+FFFD, got %q", invalid)
	}
	if strings.ContainsRune(invalid, '\xff') {
		t.Fatalf("raw invalid byte survived: %q", invalid)
	}
}

func TestSanitizeTruncatesByDisplayCells(t *testing.T) {
	cases := []struct {
		in    string
		cells int
		want  string
	}{
		{"hello world", 5, "hello"},
		{"hello", 5, "hello"},
		{"hello", 4, "hell"},
		{"hello", 0, ""},
		{"hello", -1, ""},
		{"世界", 4, "世界"},
		{"世界", 3, "世"},
		{"世界", 1, ""},
		{"a界b", 2, "a"},
		{"a界b", 3, "a界"},
		{"e\u0301x", 1, "e\u0301"},
		{"e\u0301x", 2, "e\u0301x"},
		{"👨\u200d👩\u200d👧\u200d👦x", 2, "👨\u200d👩\u200d👧\u200d👦"},
		{"😀x", 2, "😀"},
		{"😀x", 1, ""},
		{"ab界cd", 5, "ab界c"},
		{"\x1b[2J", 4, `\x1b`},
	}
	for _, tc := range cases {
		out := SanitizeDisplay(tc.in, tc.cells)
		if out != tc.want {
			t.Errorf("SanitizeDisplay(%q, %d) = %q, want %q", tc.in, tc.cells, out, tc.want)
		}
		if tc.cells >= 0 && displayWidth(out) > tc.cells {
			t.Errorf("SanitizeDisplay(%q, %d) width = %d, exceeds budget", tc.in, tc.cells, displayWidth(out))
		}
		assertSafeDisplay(t, out)
	}

	// Truncation never splits a grapheme cluster or multi-byte rune sequence.
	out := SanitizeDisplay("ab"+"e\u0301"+"界", 3)
	if out != "abe\u0301" {
		t.Fatalf("grapheme truncation = %q", out)
	}
	if !utf8.ValidString(out) {
		t.Fatalf("truncated output invalid UTF-8: %q", out)
	}
}

func TestSanitizeCapsMegabyteInput(t *testing.T) {
	input := strings.Repeat("a", 1<<20) + strings.Repeat("b", 4096)
	out := SanitizeDisplay(input, 1<<22)
	if len(out) > 1<<20 {
		t.Fatalf("output length = %d, want <= 1 MiB cap", len(out))
	}
	if !strings.HasPrefix(out, strings.Repeat("a", 1024)) {
		t.Fatalf("output prefix unexpectedly changed")
	}
	assertSafeDisplay(t, out)

	// A multi-byte rune cut at the cap must not produce invalid UTF-8.
	wideInput := strings.Repeat("界", (1<<20)/3+100)
	wideOut := SanitizeDisplay(wideInput, 1<<22)
	if !utf8.ValidString(wideOut) {
		t.Fatalf("cap split a UTF-8 sequence")
	}
	assertSafeDisplay(t, wideOut)
}

func TestSanitizeIsIdempotent(t *testing.T) {
	inputs := []string{
		"\x1b[31mred\x1b[0m\n",
		"bad\xffbytes\u202e",
		"plain 世界 e\u0301",
	}
	for _, in := range inputs {
		once := SanitizeDisplay(in, 120)
		twice := SanitizeDisplay(once, 120)
		if twice != once {
			t.Fatalf("not idempotent: %q -> %q -> %q", in, once, twice)
		}
	}
}

func FuzzSanitizeDisplay(f *testing.F) {
	seeds := []string{
		"",
		"hello",
		"\x1b[2J\x1b]8;;https://example.com\x07link",
		"line\nbreak\ttab\rreturn",
		"bidi \u202e test \u2066",
		"bad \xff utf8 \xc3",
		"世界 😀 e\u0301 👨\u200d👩\u200d👧\u200d👦",
		"\x00\x01\x7f\u0080\u009b",
		"\x1b]52;c;c2VjcmV0\x07\x1b]8;;https://evil.test\x1b\\x",
		"mixed 世界\u202e\x1b[2J\n\t\x00\xff end",
		strings.Repeat("wide 世界 \x1b[31m", 100),
		"\ufeffzero-width\u200b\u200d\u2060",
	}
	for _, s := range seeds {
		f.Add(s, 40)
		f.Add(s, 0)
		f.Add(s, 200)
	}
	f.Fuzz(func(t *testing.T, s string, maxCells int) {
		if maxCells < 0 {
			maxCells = -maxCells
		}
		if maxCells > 4096 {
			maxCells = maxCells % 4096
		}
		out := SanitizeDisplay(s, maxCells)
		if !utf8.ValidString(out) {
			t.Fatalf("invalid UTF-8 output %q", out)
		}
		for _, r := range out {
			if isForbiddenRune(r) {
				t.Fatalf("forbidden rune %U in %q", r, out)
			}
		}
		if w := displayWidth(out); w > maxCells {
			t.Fatalf("width %d exceeds maxCells %d for %q", w, maxCells, out)
		}
		if again := SanitizeDisplay(out, maxCells); again != out {
			t.Fatalf("not idempotent: %q vs %q", out, again)
		}
	})
}
