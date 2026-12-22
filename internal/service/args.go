package service

import (
	"strings"
	"unicode"
)

// systemdArg quotes one ExecStart argument for systemd unit syntax, escaping
// specifier (%) and environment ($) expansion as well as quotes/backslashes.
func systemdArg(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")
	s = strings.ReplaceAll(s, "$", "$$")
	needsQuote := s == ""
	if !needsQuote {
		for _, r := range s {
			if unicode.IsSpace(r) || r == '"' || r == '\\' || r == '\'' {
				needsQuote = true
				break
			}
		}
	}
	if !needsQuote {
		return s
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// winArg quotes one argument according to the Windows command-line parsing
// rules (always quoted so paths and aliases with spaces survive intact).
func winArg(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for _, r := range s {
		switch r {
		case '\\':
			backslashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, backslashes*2+1))
			b.WriteByte('"')
			backslashes = 0
		default:
			b.WriteString(strings.Repeat(`\`, backslashes))
			backslashes = 0
			b.WriteRune(r)
		}
	}
	b.WriteString(strings.Repeat(`\`, backslashes*2))
	b.WriteByte('"')
	return b.String()
}

// winCommandLine builds a command line string from argv, quoting every arg.
func winCommandLine(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = winArg(a)
	}
	return strings.Join(parts, " ")
}
