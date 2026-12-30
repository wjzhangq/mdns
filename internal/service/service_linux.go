//go:build linux

package service

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const unitPath = "/etc/systemd/system/mdnsd.service"

// Install writes a systemd unit and enables it.
func Install(exe string, args []string) (string, error) {
	argv := append([]string{exe}, args...)
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = systemdArg(a)
	}
	execStart := strings.Join(quoted, " ")
	rootless := runsRootless(args)
	if rootless {
		if err := checkRootlessExe(exe); err != nil {
			return "", err
		}
	}
	unit := unitFile(execStart, rootless, hasFlag(args, "system-dns"))
	if err := writeFile(unitPath, []byte(unit)); err != nil {
		return "", err
	}
	// enable --now would leave a running service on its previous arguments.
	for _, a := range [][]string{{"daemon-reload"}, {"enable", "mdnsd.service"}, {"restart", "mdnsd.service"}} {
		if out, err := exec.Command("systemctl", a...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("systemctl %s: %v: %s", a[0], err, out)
		}
	}
	return unitPath, nil
}

// checkRootlessExe returns an error when the DynamicUser unit could not exec
// exe. The service gets a private /tmp, and the transient user owns nothing,
// so only the "other" permission bits count: every directory on the path and
// the binary need o+x.
func checkRootlessExe(exe string) error {
	paths := exePaths(exe)
	for _, p := range paths {
		if strings.HasPrefix(p, "/tmp/") || strings.HasPrefix(p, "/var/tmp/") {
			return fmt.Errorf("the service gets a private /tmp and cannot run %s; move mdnsd to e.g. /usr/local/bin first", exe)
		}
	}
	return checkOtherExec(exe)
}

// exePaths returns exe and, if different, its symlink target.
func exePaths(exe string) []string {
	paths := []string{filepath.Clean(exe)}
	if real, err := filepath.EvalSymlinks(exe); err == nil && real != paths[0] {
		paths = append(paths, real)
	}
	return paths
}

// checkOtherExec returns an error naming the first directory or file on the
// way to exe that other users cannot execute.
func checkOtherExec(exe string) error {
	for _, p := range exePaths(exe) {
		for dir := p; ; dir = filepath.Dir(dir) {
			fi, err := os.Stat(dir)
			if err != nil {
				return err
			}
			if fi.Mode().Perm()&0o001 == 0 {
				what := "directory"
				if dir == p {
					what = "binary"
				}
				return fmt.Errorf("the service runs as a transient non-root user and cannot run %s: %s %s has mode %04o and is not executable by other users; move mdnsd to e.g. /usr/local/bin first", exe, what, dir, fi.Mode().Perm())
			}
			if dir == "/" || dir == "." {
				break
			}
		}
	}
	return nil
}

// runsRootless reports whether the unit can use DynamicUser. Its sandbox makes
// everything but StateDirectory read-only, so a custom --log-file or
// --state-dir keeps the service running as root.
func runsRootless(args []string) bool {
	_, logFile := flagValue(args, "log-file")
	_, stateDir := flagValue(args, "state-dir")
	return !logFile && !stateDir
}

// unitFile renders the systemd unit. System services have no $HOME, so
// StateDirectory gives the node ID a place that survives restarts. A rootless
// unit runs as a transient user with no capabilities, except the one to bind
// port 53 when systemDNS is set.
func unitFile(execStart string, rootless, systemDNS bool) string {
	sandbox := ""
	if rootless {
		sandbox = "DynamicUser=yes\nCapabilityBoundingSet=\n"
		if systemDNS {
			sandbox = "DynamicUser=yes\nAmbientCapabilities=CAP_NET_BIND_SERVICE\nCapabilityBoundingSet=CAP_NET_BIND_SERVICE\n"
		}
		sandbox += "NoNewPrivileges=yes\n"
	}
	return fmt.Sprintf(`[Unit]
Description=mdnsd - LAN hostname registration daemon
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s
Restart=always
RestartSec=3
%sStateDirectory=mdnsd
StateDirectoryMode=0700

[Install]
WantedBy=multi-user.target
`, execStart, sandbox)
}

// Status returns `systemctl status` output. An inactive unit is not an error.
func Status() (string, error) {
	out, err := exec.Command("systemctl", "status", "mdnsd.service", "--no-pager").CombinedOutput()
	if len(out) > 0 {
		return string(out), nil
	}
	return "", fmt.Errorf("systemctl status: %v", err)
}

// Restart restarts the unit.
func Restart() error {
	if out, err := exec.Command("systemctl", "restart", "mdnsd.service").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl restart: %v: %s", err, out)
	}
	return nil
}

// Logs prints the unit's journal; follow streams until stop is closed.
func Logs(w io.Writer, lines int, follow bool, stop <-chan struct{}) error {
	args := []string{"-u", "mdnsd.service", "-n", strconv.Itoa(lines), "--no-pager"}
	if follow {
		args = append(args, "-f")
	}
	cmd := exec.Command("journalctl", args...)
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("journalctl: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-stop:
		_ = cmd.Process.Kill()
		<-done
		return nil
	}
}

// Uninstall stops, disables and removes the unit.
func Uninstall() error {
	_, _ = exec.Command("systemctl", "disable", "--now", "mdnsd.service").CombinedOutput()
	if err := removeFile(unitPath); err != nil {
		return err
	}
	_, _ = exec.Command("systemctl", "daemon-reload").CombinedOutput()
	return nil
}
