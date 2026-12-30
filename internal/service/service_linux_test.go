//go:build linux

package service

import (
	"strings"
	"testing"
)

func TestUnitFileRunsWithoutRoot(t *testing.T) {
	unit := unitFile("/usr/local/bin/mdnsd serve --system-dns")
	for _, line := range []string{
		"ExecStart=/usr/local/bin/mdnsd serve --system-dns",
		"DynamicUser=yes",
		"AmbientCapabilities=CAP_NET_BIND_SERVICE",
		"CapabilityBoundingSet=CAP_NET_BIND_SERVICE",
		"NoNewPrivileges=yes",
		"StateDirectory=mdnsd",
		"StateDirectoryMode=0700",
	} {
		if !strings.Contains(unit, "\n"+line+"\n") {
			t.Errorf("unit lacks %q:\n%s", line, unit)
		}
	}
	if strings.Contains(unit, "User=root") {
		t.Errorf("unit runs as root:\n%s", unit)
	}
}
