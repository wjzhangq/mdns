//go:build linux

package service

import (
	"fmt"
	"io"
	"os/exec"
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
	if err := writeFile(unitPath, []byte(unitFile(execStart))); err != nil {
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

// unitFile renders the systemd unit. System services have no $HOME, so
// StateDirectory gives the node ID a place that survives restarts. The daemon
// runs as a transient user and keeps only the capability to bind port 53 for
// --system-dns; a custom --log-file must be writable by that user.
func unitFile(execStart string) string {
	return fmt.Sprintf(`[Unit]
Description=mdnsd - LAN hostname registration daemon
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s
Restart=always
RestartSec=3
DynamicUser=yes
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
StateDirectory=mdnsd
StateDirectoryMode=0700

[Install]
WantedBy=multi-user.target
`, execStart)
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
