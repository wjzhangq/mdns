//go:build darwin

package platform

import (
	"os/exec"
	"strings"
)

var osExtraPatterns = []string{}

// defaultRouteIface asks the routing table for the default interface.
func defaultRouteIface() string {
	out, err := exec.Command("route", "-n", "get", "default").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "interface:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "interface:"))
		}
	}
	return ""
}

// SystemResolverHints returns macOS-specific advice for mDNS resolution.
func SystemResolverHints() []string {
	return []string{
		"macOS resolves .local through Bonjour (mDNSResponder) out of the box",
		"check: dns-sd -B _mdnsreg._udp  or  dscacheutil -q host -a name <host>.local",
	}
}
