package action

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxCommandArgs      = 64
	maxCommandArgBytes  = 4096
	maxCommandArgsBytes = 32 << 10
)

var (
	errCommandArgsInvalidUTF8    = errors.New("command args: invalid utf-8")
	errCommandArgsControl        = errors.New("command args: control character")
	errCommandArgsShellSyntax    = errors.New("command args: unsupported shell syntax")
	errCommandArgsUnterminated   = errors.New("command args: unterminated quote")
	errCommandArgsDanglingEscape = errors.New("command args: dangling escape")
	errCommandArgsTooMany        = errors.New("command args: too many arguments")
	errCommandArgsTooLong        = errors.New("command args: argument too long")
	errCommandArgsTooLarge       = errors.New("command args: arguments too large")
)

// ParseCommandArgs splits a command argument line without invoking a shell.
// Space and tab separate unquoted arguments; single and double quotes group
// literal text; a backslash escapes the following character as literal data.
// Unquoted shell metacharacters are rejected, quoted or escaped ones are
// ordinary argument bytes. Listed errors are fixed and never echo input.
func ParseCommandArgs(input string) ([]string, error) {
	if !utf8.ValidString(input) {
		return nil, errCommandArgsInvalidUTF8
	}

	const (
		plain = iota
		singleQuote
		doubleQuote
	)

	var (
		args       []string
		cur        strings.Builder
		started    bool
		state      = plain
		totalBytes int
	)

	start := func() error {
		if started {
			return nil
		}
		if len(args) >= maxCommandArgs {
			return errCommandArgsTooMany
		}
		started = true
		return nil
	}
	add := func(r rune) error {
		n := utf8.RuneLen(r)
		if n < 0 {
			return errCommandArgsInvalidUTF8
		}
		if cur.Len()+n > maxCommandArgBytes {
			return errCommandArgsTooLong
		}
		if totalBytes+n > maxCommandArgsBytes {
			return errCommandArgsTooLarge
		}
		cur.WriteRune(r)
		totalBytes += n
		return nil
	}
	finish := func() {
		args = append(args, cur.String())
		cur.Reset()
		started = false
	}

	for i := 0; i < len(input); {
		r, size := utf8.DecodeRuneInString(input[i:])
		if r == utf8.RuneError && size == 1 {
			return nil, errCommandArgsInvalidUTF8
		}
		if r != '\t' && unicode.IsControl(r) {
			return nil, errCommandArgsControl
		}

		switch state {
		case singleQuote:
			if r == '\'' {
				state = plain
				i += size
				continue
			}
			if r == '\t' {
				return nil, errCommandArgsControl
			}
			if err := start(); err != nil {
				return nil, err
			}
			if err := add(r); err != nil {
				return nil, err
			}
			i += size

		case doubleQuote:
			if r == '"' {
				state = plain
				i += size
				continue
			}
			if r == '\\' {
				if i+size < len(input) {
					next, nextSize := utf8.DecodeRuneInString(input[i+size:])
					if unicode.IsControl(next) {
						return nil, errCommandArgsControl
					}
					if next == '"' || next == '\\' {
						if err := start(); err != nil {
							return nil, err
						}
						if err := add(next); err != nil {
							return nil, err
						}
						i += size + nextSize
						continue
					}
				}
				if err := start(); err != nil {
					return nil, err
				}
				if err := add('\\'); err != nil {
					return nil, err
				}
				i += size
				continue
			}
			if r == '\t' {
				return nil, errCommandArgsControl
			}
			if err := start(); err != nil {
				return nil, err
			}
			if err := add(r); err != nil {
				return nil, err
			}
			i += size

		default:
			switch {
			case r == ' ' || r == '\t':
				if started {
					finish()
				}
				i += size
			case r == '\'':
				if err := start(); err != nil {
					return nil, err
				}
				state = singleQuote
				i += size
			case r == '"':
				if err := start(); err != nil {
					return nil, err
				}
				state = doubleQuote
				i += size
			case r == '\\':
				if i+size >= len(input) {
					return nil, errCommandArgsDanglingEscape
				}
				next, nextSize := utf8.DecodeRuneInString(input[i+size:])
				if next == utf8.RuneError && nextSize == 1 {
					return nil, errCommandArgsInvalidUTF8
				}
				if unicode.IsControl(next) {
					return nil, errCommandArgsControl
				}
				if err := start(); err != nil {
					return nil, err
				}
				if err := add(next); err != nil {
					return nil, err
				}
				i += size + nextSize
			case isUnquotedShellMeta(r):
				return nil, errCommandArgsShellSyntax
			default:
				if err := start(); err != nil {
					return nil, err
				}
				if err := add(r); err != nil {
					return nil, err
				}
				i += size
			}
		}
	}

	if state != plain {
		return nil, errCommandArgsUnterminated
	}
	if started {
		finish()
	}
	return args, nil
}

func isUnquotedShellMeta(r rune) bool {
	switch r {
	case '|', '&', ';', '<', '>', '(', ')', '{', '}', '[', ']', '*', '?', '$', '`':
		return true
	default:
		return false
	}
}
