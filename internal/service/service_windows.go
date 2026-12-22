//go:build windows

package service

import (
	"fmt"
	"os/exec"
)

const taskName = "mdnsd"

// Install registers a boot-time scheduled task running mdnsd as SYSTEM.
// (Requires an elevated shell; avoids an external SCM dependency.)
func Install(exe string, args []string) (string, error) {
	tr := winCommandLine(append([]string{exe}, args...))
	if len(tr) > 261 {
		return "", fmt.Errorf("schtasks /TR exceeds 261 characters; shorten the arguments or install the task manually")
	}
	out, err := exec.Command("schtasks", "/Create", "/TN", taskName,
		"/TR", tr, "/SC", "ONSTART", "/RU", "SYSTEM", "/RL", "HIGHEST", "/F").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("schtasks create: %v: %s", err, out)
	}
	_, _ = exec.Command("schtasks", "/Run", "/TN", taskName).CombinedOutput()
	return "Task Scheduler: " + taskName, nil
}

// Uninstall removes the scheduled task.
func Uninstall() error {
	out, err := exec.Command("schtasks", "/Delete", "/TN", taskName, "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("schtasks delete: %v: %s", err, out)
	}
	return nil
}
