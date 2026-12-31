package platform

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// SystemMDNSStatus is the static OS-level view of native mDNS support.
// Enabled is nil when the platform could not determine it statically.
type SystemMDNSStatus struct {
	Enabled  *bool
	Summary  string
	Evidence []string
	Fix      []string
}

// ConfFile is one resolved.conf or drop-in file, in override order.
type ConfFile struct {
	Name string
	Body string
}

func boolPtr(v bool) *bool { return &v }

// ParseLocalHosts returns non-comment hosts file lines that map a .local name.
// Such entries take precedence over mDNS for the OS resolver.
func ParseLocalHosts(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		for _, h := range fields[1:] {
			hn := strings.ToLower(strings.TrimSuffix(h, "."))
			if strings.HasSuffix(hn, ".local") {
				out = append(out, strings.Join(fields, " "))
				break
			}
		}
	}
	return out
}

// NSSwitchHasMDNS reports whether the hosts line of nsswitch.conf loads an
// mdns NSS module (nss-mdns, mdns4_minimal, ...).
func NSSwitchHasMDNS(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "hosts:") {
			continue
		}
		// The database name may be glued to the colon ("hosts:files" is not
		// valid, but "hosts:" followed by tokens is); inspect tokens after it.
		rest := strings.TrimPrefix(line, fields[0])
		rest = strings.TrimLeft(rest, " \t")
		for _, tok := range append([]string{strings.TrimPrefix(fields[0], "hosts:")}, strings.Fields(rest)...) {
			tok = strings.TrimSpace(tok)
			if tok != "" && strings.HasPrefix(tok, "mdns") {
				return true
			}
		}
	}
	return false
}

// ResolvedMulticastDNS extracts MulticastDNS= from one resolved.conf file.
func ResolvedMulticastDNS(text string) (string, bool) {
	section := ""
	val, ok := "", false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		if section != "resolve" {
			continue
		}
		k, v, found := strings.Cut(line, "=")
		if found && strings.EqualFold(strings.TrimSpace(k), "MulticastDNS") {
			val, ok = strings.TrimSpace(v), true
		}
	}
	return val, ok
}

// ResolvedMulticastSetting returns the last MulticastDNS= in files (drop-ins
// override the main file) and the name of the file that set it.
func ResolvedMulticastSetting(files []ConfFile) (value, source string, ok bool) {
	for _, f := range files {
		if v, found := ResolvedMulticastDNS(f.Body); found {
			value, source, ok = v, f.Name, true
		}
	}
	return value, source, ok
}

// ResolvedMulticastEnabledValue interprets a MulticastDNS= value.
func ResolvedMulticastEnabledValue(v string) (enabled, ok bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "yes", "true", "on", "1", "resolve":
		return true, true
	case "no", "false", "off", "0":
		return false, true
	}
	return false, false
}

// ParseResolvectlStatus looks for per-link "MulticastDNS: yes/no" lines in
// `resolvectl status` output and returns the relevant lines.
func ParseResolvectlStatus(out string) (yes, no bool, lines []string) {
	for _, line := range strings.Split(out, "\n") {
		t := strings.TrimSpace(line)
		lower := strings.ToLower(t)
		if !strings.HasPrefix(lower, "multicastdns:") {
			continue
		}
		val := strings.TrimSpace(lower[len("multicastdns:"):])
		switch val {
		case "yes":
			yes = true
			lines = append(lines, "resolvectl: "+t)
		case "no":
			no = true
			lines = append(lines, "resolvectl: "+t)
		}
	}
	return yes, no, lines
}

// WindowsProfile is one Get-NetConnectionProfile result.
type WindowsProfile struct {
	Alias    string
	Category string
}

// ParseWindowsProfiles parses "alias|category" lines.
func ParseWindowsProfiles(out string) []WindowsProfile {
	var profiles []WindowsProfile
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		i := strings.LastIndexByte(line, '|')
		if i <= 0 {
			continue
		}
		alias := strings.TrimSpace(line[:i])
		cat := strings.TrimSpace(line[i+1:])
		if alias != "" && cat != "" {
			profiles = append(profiles, WindowsProfile{Alias: alias, Category: cat})
		}
	}
	return profiles
}

// ParseRegEnableMulticast parses the value from `reg query ... /v EnableMulticast`.
func ParseRegEnableMulticast(out string) (int, bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || !strings.EqualFold(fields[0], "EnableMulticast") {
			continue
		}
		s := fields[len(fields)-1]
		v, err := strconv.ParseUint(s, 0, 32)
		if err != nil {
			continue
		}
		return int(v), true
	}
	return 0, false
}

func runCommand(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return string(out), err
}
