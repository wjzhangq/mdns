//go:build linux

package service

import (
	"fmt"
	"os/exec"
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

// Uninstall stops, disables and removes the unit.
func Uninstall() error {
	_, _ = exec.Command("systemctl", "disable", "--now", "mdnsd.service").CombinedOutput()
	if err := removeFile(unitPath); err != nil {
		return err
	}
	_, _ = exec.Command("systemctl", "daemon-reload").CombinedOutput()
	return nil
}
