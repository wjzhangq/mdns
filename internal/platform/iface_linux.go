//go:build linux

package platform

import (
	"bufio"
	"os"
	"strings"
)

var osExtraPatterns = []string{}

// defaultRouteIface reads the default route from /proc/net/route.
func defaultRouteIface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		if fields[1] == "00000000" {
			return fields[0]
		}
	}
	return ""
}

// SystemResolverHints returns Linux-specific advice for mDNS resolution.
func SystemResolverHints() []string {
	return []string{
		"Linux resolves .local via systemd-resolved (MulticastDNS=yes) or nss-mdns",
		"check: resolvectl status | grep -i multicastdns, or /etc/nsswitch.conf hosts line contains mdns",
	}
}
