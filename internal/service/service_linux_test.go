//go:build linux

package service

import (
	"strings"
	"testing"
)

var sandbox = []string{
	"DynamicUser=yes",
	"AmbientCapabilities=CAP_NET_BIND_SERVICE",
	"CapabilityBoundingSet=CAP_NET_BIND_SERVICE",
	"NoNewPrivileges=yes",
}

func TestUnitFileRunsWithoutRoot(t *testing.T) {
	unit := unitFile("/usr/local/bin/mdnsd serve --system-dns", true)
	for _, line := range append([]string{
		"ExecStart=/usr/local/bin/mdnsd serve --system-dns",
		"StateDirectory=mdnsd",
		"StateDirectoryMode=0700",
	}, sandbox...) {
		if !strings.Contains(unit, "\n"+line+"\n") {
			t.Errorf("unit lacks %q:\n%s", line, unit)
		}
	}
}

func TestUnitFileWithoutSandbox(t *testing.T) {
	unit := unitFile("/usr/local/bin/mdnsd serve --log-file /var/log/mdnsd.log", false)
	for _, line := range sandbox {
		if strings.Contains(unit, line) {
			t.Errorf("unit has %q:\n%s", line, unit)
		}
	}
	if !strings.Contains(unit, "\nRestartSec=3\nStateDirectory=mdnsd\n") {
		t.Errorf("unit lacks StateDirectory:\n%s", unit)
	}
}

func TestRunsRootless(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"serve", "--system-dns"}, true},
		{[]string{"consume", "--log-file", "/var/log/mdnsd.log"}, false},
		{[]string{"serve", "--state-dir=/srv/mdnsd"}, false},
	} {
		if got := runsRootless(c.args); got != c.want {
			t.Errorf("runsRootless(%q) = %v", c.args, got)
		}
	}
}
