//go:build linux

package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitFileSystemDNS(t *testing.T) {
	unit := unitFile("/usr/local/bin/mdnsd serve --system-dns", true, true)
	for _, line := range []string{
		"ExecStart=/usr/local/bin/mdnsd serve --system-dns",
		"StateDirectory=mdnsd",
		"StateDirectoryMode=0700",
		"DynamicUser=yes",
		"AmbientCapabilities=CAP_NET_BIND_SERVICE",
		"CapabilityBoundingSet=CAP_NET_BIND_SERVICE",
		"NoNewPrivileges=yes",
	} {
		if !strings.Contains(unit, "\n"+line+"\n") {
			t.Errorf("unit lacks %q:\n%s", line, unit)
		}
	}
}

func TestUnitFileWithoutCapabilities(t *testing.T) {
	unit := unitFile("/usr/local/bin/mdnsd consume", true, false)
	for _, line := range []string{"DynamicUser=yes", "CapabilityBoundingSet=", "NoNewPrivileges=yes"} {
		if !strings.Contains(unit, "\n"+line+"\n") {
			t.Errorf("unit lacks %q:\n%s", line, unit)
		}
	}
	if strings.Contains(unit, "CAP_NET_BIND_SERVICE") {
		t.Errorf("unit grants a capability:\n%s", unit)
	}
}

func TestUnitFileWithoutSandbox(t *testing.T) {
	unit := unitFile("/usr/local/bin/mdnsd serve --log-file /var/log/mdnsd.log", false, true)
	for _, line := range []string{"DynamicUser", "Capabilit", "NoNewPrivileges"} {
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

func TestCheckRootlessExe(t *testing.T) {
	base := t.TempDir()
	for _, d := range []string{filepath.Dir(base), base} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkOtherExec(base); err != nil {
		t.Skipf("temp dir is not traversable by other users: %v", err)
	}
	mk := func(dirMode, exeMode os.FileMode) (string, string) {
		dir, err := os.MkdirTemp(base, "d")
		if err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(dir, "mdnsd")
		if err := os.WriteFile(exe, nil, exeMode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(exe, exeMode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, dirMode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		return dir, exe
	}
	for _, c := range []struct {
		name             string
		dirMode, exeMode os.FileMode
		bad              string
	}{
		{"traversable", 0o755, 0o755, ""},
		{"dir 0711", 0o711, 0o711, ""},
		{"dir 0750", 0o750, 0o755, "dir"},
		{"dir 0700", 0o700, 0o755, "dir"},
		{"binary 0750", 0o755, 0o750, "exe"},
	} {
		dir, exe := mk(c.dirMode, c.exeMode)
		err := checkOtherExec(exe)
		switch {
		case c.bad == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.bad == "dir" && (err == nil || !strings.Contains(err.Error(), "directory "+dir+" ")):
			t.Errorf("%s: err = %v, want it to name %s", c.name, err, dir)
		case c.bad == "exe" && (err == nil || !strings.Contains(err.Error(), "binary "+exe+" ")):
			t.Errorf("%s: err = %v, want it to name %s", c.name, err, exe)
		}
	}
	_, exe := mk(0o750, 0o755)
	link := filepath.Join(base, "link")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	if err := checkOtherExec(link); err == nil {
		t.Error("symlink into a 0750 directory accepted")
	}
	for _, exe := range []string{"/tmp/mdnsd", "/var/tmp/x/mdnsd"} {
		if err := checkRootlessExe(exe); err == nil || !strings.Contains(err.Error(), "private /tmp") {
			t.Errorf("checkRootlessExe(%s) = %v", exe, err)
		}
	}
}

func TestHasFlag(t *testing.T) {
	if !hasFlag([]string{"consume", "--system-dns"}, "system-dns") || !hasFlag([]string{"-system-dns"}, "system-dns") {
		t.Error("--system-dns not found")
	}
	if hasFlag([]string{"serve", "system-dns", "--system-dns-x"}, "system-dns") {
		t.Error("positional or longer flag counted as --system-dns")
	}
}
