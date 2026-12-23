package action_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/mmgghh/process-manager/internal/action"
)

func TestParseCommandArgsQuotesAndEscapes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "empty input",
			input: "",
			want:  nil,
		},
		{
			name:  "whitespace only",
			input: " \t  ",
			want:  nil,
		},
		{
			name:  "simple words",
			input: "--flag value",
			want:  []string{"--flag", "value"},
		},
		{
			name:  "quotes preserve spaces and empty arguments",
			input: `run "two words" 'three words' ""`,
			want:  []string{"run", "two words", "three words", ""},
		},
		{
			name:  "empty quoted argument in the middle",
			input: `a "" b`,
			want:  []string{"a", "", "b"},
		},
		{
			name:  "adjacent quoted and bare fragments concatenate",
			input: `a"b c"'d e'`,
			want:  []string{"ab cd e"},
		},
		{
			name:  "escaped quotes and backslashes",
			input: `"say \"hi\"" "back\\slash"`,
			want:  []string{`say "hi"`, `back\slash`},
		},
		{
			name:  "single quotes are literal",
			input: `'a "b" \c'`,
			want:  []string{`a "b" \c`},
		},
		{
			name:  "quoted metacharacters are literal data",
			input: `"$()" '|' ">file" "$HOME" "` + "`id`" + `"`,
			want:  []string{"$()", "|", ">file", "$HOME", "`id`"},
		},
		{
			name:  "escaped metacharacters are literal data",
			input: `\* \| \" \\ \$ \;`,
			want:  []string{"*", "|", `"`, `\`, "$", ";"},
		},
		{
			name:  "escaped space stays in the argument",
			input: `one\ two`,
			want:  []string{"one two"},
		},
		{
			name:  "tilde has no expansion",
			input: `~ ~/x`,
			want:  []string{"~", "~/x"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := action.ParseCommandArgs(tc.input)
			if err != nil {
				t.Fatalf("ParseCommandArgs(%q) error = %v, want nil", tc.input, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ParseCommandArgs(%q) = %#v, want %#v", tc.input, got, tc.want)
			}
		})
	}
}

func TestParseCommandArgsRejectsShellSyntax(t *testing.T) {
	t.Parallel()

	marker := filepath.Join(t.TempDir(), "shell-ran")
	inputs := []struct {
		name  string
		input string
	}{
		{name: "command substitution", input: "$(touch " + marker + ")"},
		{name: "backtick substitution", input: "echo `touch " + marker + "`"},
		{name: "pipe", input: "left | right"},
		{name: "and list", input: "left && right"},
		{name: "and background", input: "left &"},
		{name: "semicolon", input: "left ; right"},
		{name: "redirect out", input: "left > " + marker},
		{name: "redirect in", input: "left < input"},
		{name: "glob star", input: "left *"},
		{name: "glob question", input: "left ?"},
		{name: "variable expansion", input: "left $HOME"},
		{name: "subshell parens", input: "left (right)"},
		{name: "brace group", input: "left {right}"},
		{name: "bracket", input: "left [right]"},
		{name: "unquoted newline", input: "left\nright"},
		{name: "quoted newline", input: `"left` + "\n" + `right"`},
		{name: "carriage return", input: "left\rright"},
		{name: "nul byte", input: "left\x00right"},
		{name: "delete control", input: "left\x7fright"},
		{name: "c1 control", input: "left\u0085right"},
		{name: "tab inside quotes", input: "\"left\tright\""},
		{name: "unterminated double quote", input: `"left right`},
		{name: "unterminated single quote", input: `'left right`},
		{name: "dangling escape", input: `left \`},
		{name: "invalid utf8", input: string([]byte{'a', 0xff, 'b'})},
	}

	for _, tc := range inputs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args, err := action.ParseCommandArgs(tc.input)
			if err == nil {
				t.Fatalf("ParseCommandArgs(%q) = %#v, want error", tc.input, args)
			}
			if args != nil {
				t.Fatalf("ParseCommandArgs(%q) args = %#v, want nil on error", tc.input, args)
			}
		})
	}

	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("shell marker exists or stat failed unexpectedly: %v", err)
	}
}

func TestParseCommandArgsBounds(t *testing.T) {
	t.Parallel()

	const (
		maxArgs      = 64
		maxArgBytes  = 4096
		maxTotalByte = 32 << 10
	)

	t.Run("argument count boundary", func(t *testing.T) {
		okInput := strings.TrimSpace(strings.Repeat("a ", maxArgs))
		args, err := action.ParseCommandArgs(okInput)
		if err != nil {
			t.Fatalf("ParseCommandArgs(max args) error = %v, want nil", err)
		}
		if len(args) != maxArgs {
			t.Fatalf("len(args) = %d, want %d", len(args), maxArgs)
		}
		if _, err := action.ParseCommandArgs(strings.TrimSpace(strings.Repeat("a ", maxArgs+1))); err == nil {
			t.Fatal("ParseCommandArgs(too many args) error = nil, want error")
		}
	})

	t.Run("argument length boundary", func(t *testing.T) {
		okArg := strings.Repeat("a", maxArgBytes)
		args, err := action.ParseCommandArgs(okArg)
		if err != nil {
			t.Fatalf("ParseCommandArgs(max arg) error = %v, want nil", err)
		}
		if len(args) != 1 || len(args[0]) != maxArgBytes {
			t.Fatalf("ParseCommandArgs(max arg) = %#v, want one %d-byte arg", args, maxArgBytes)
		}
		if _, err := action.ParseCommandArgs(strings.Repeat("a", maxArgBytes+1)); err == nil {
			t.Fatal("ParseCommandArgs(too long arg) error = nil, want error")
		}
		quoted := `"` + strings.Repeat("a", maxArgBytes+1) + `"`
		if _, err := action.ParseCommandArgs(quoted); err == nil {
			t.Fatal("ParseCommandArgs(quoted too long arg) error = nil, want error")
		}
	})

	t.Run("total size boundary", func(t *testing.T) {
		part := strings.Repeat("a", maxArgBytes)
		okArgs := make([]string, 8)
		for i := range okArgs {
			okArgs[i] = part
		}
		args, err := action.ParseCommandArgs(strings.Join(okArgs, " "))
		if err != nil {
			t.Fatalf("ParseCommandArgs(max total) error = %v, want nil", err)
		}
		if len(args) != len(okArgs) {
			t.Fatalf("len(args) = %d, want %d", len(args), len(okArgs))
		}
		total := 0
		for _, arg := range args {
			total += len(arg)
		}
		if total != maxTotalByte {
			t.Fatalf("total bytes = %d, want %d", total, maxTotalByte)
		}
		if _, err := action.ParseCommandArgs(strings.Join(okArgs, " ") + " b"); err == nil {
			t.Fatal("ParseCommandArgs(over total) error = nil, want error")
		}
	})
}

func FuzzParseCommandArgs(f *testing.F) {
	f.Add("")
	f.Add(`run --flag "two words" 'three words' ""`)
	f.Add(`$(command) | other && echo > file`)
	f.Add(`\* \" \\ \|`)
	f.Add(string([]byte{0xff, 0xfe, 0x00}))
	f.Add(strings.Repeat("a", 4096))
	maxArgs := make([]string, 64)
	for i := range maxArgs {
		maxArgs[i] = strings.Repeat("b", 512)
	}
	f.Add(strings.Join(maxArgs, " "))

	f.Fuzz(func(t *testing.T, input string) {
		args, err := action.ParseCommandArgs(input)
		if err != nil {
			return
		}
		if len(args) > 64 {
			t.Fatalf("ParseCommandArgs returned %d args, want <= 64", len(args))
		}
		total := 0
		for _, arg := range args {
			if !utf8.ValidString(arg) {
				t.Fatalf("ParseCommandArgs returned invalid UTF-8 arg %q", arg)
			}
			if len(arg) > 4096 {
				t.Fatalf("ParseCommandArgs returned %d-byte arg, want <= 4096", len(arg))
			}
			if strings.IndexFunc(arg, unicode.IsControl) >= 0 {
				t.Fatalf("ParseCommandArgs returned control characters in arg %q", arg)
			}
			total += len(arg)
			if total > 32<<10 {
				t.Fatalf("ParseCommandArgs returned %d total bytes, want <= %d", total, 32<<10)
			}
		}
	})
}
