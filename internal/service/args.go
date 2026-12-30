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

// hasFlag reports whether the boolean flag --name is present.
func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if k := strings.TrimLeft(a, "-"); k != a && k == name {
			return true
		}
	}
	return false
}

// flagValue returns the value of --name value or --name=value (last wins).
func flagValue(args []string, name string) (string, bool) {
	val, found := "", false
	for i, a := range args {
		k := strings.TrimLeft(a, "-")
		if k == a {
			continue
		}
		if k == name && i+1 < len(args) {
			val, found = args[i+1], true
		} else if strings.HasPrefix(k, name+"=") {
			val, found = strings.TrimPrefix(k, name+"="), true
		}
	}
	return val, found
}

// setFlag returns a copy of args with every --name value / --name=value
// removed and "--name value" appended.
func setFlag(args []string, name, value string) []string {
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		k := strings.TrimLeft(args[i], "-")
		if k != args[i] {
			if k == name {
				i++
				continue
			}
			if strings.HasPrefix(k, name+"=") {
				continue
			}
		}
		out = append(out, args[i])
	}
	return append(out, "--"+name, value)
}

// winCommandLine builds a command line string from argv, quoting every arg.
func winCommandLine(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = winArg(a)
	}
	return strings.Join(parts, " ")
}
