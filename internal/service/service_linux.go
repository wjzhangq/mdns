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
	unit := fmt.Sprintf(`[Unit]
Description=mdnsd - LAN hostname registration daemon
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
`, execStart)
	if err := writeFile(unitPath, []byte(unit)); err != nil {
		return "", err
	}
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return "", fmt.Errorf("systemctl daemon-reload: %v: %s", err, out)
	}
	if out, err := exec.Command("systemctl", "enable", "--now", "mdnsd.service").CombinedOutput(); err != nil {
		return "", fmt.Errorf("systemctl enable: %v: %s", err, out)
	}
	return unitPath, nil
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
