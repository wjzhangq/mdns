//go:build windows

package service

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const taskName = "mdnsd"

// LogFile is where the scheduled task writes its log; a SYSTEM task has no
// console to capture, so install passes --log-file pointing here.
func LogFile() string {
	dir := os.Getenv("ProgramData")
	if dir == "" {
		dir = `C:\ProgramData`
	}
	return filepath.Join(dir, "mdnsd", "mdnsd.log")
}

// logPathFile records the log path chosen at install, so `service logs`
// follows a custom --log-file.
func logPathFile() string {
	return filepath.Join(filepath.Dir(LogFile()), "log-path")
}

func installedLogFile() string {
	if b, err := os.ReadFile(logPathFile()); err == nil {
		if p := strings.TrimSpace(string(b)); p != "" {
			return p
		}
	}
	return LogFile()
}

// Install registers a boot-time scheduled task running mdnsd as SYSTEM.
// (Requires an elevated shell; avoids an external SCM dependency.)
func Install(exe string, args []string) (string, error) {
	logFile, ok := flagValue(args, "log-file")
	if !ok || logFile == "" {
		logFile = LogFile()
	}
	// The task does not start in this shell's directory, so it must get the
	// same absolute path that `service logs` will read.
	if abs, err := filepath.Abs(logFile); err == nil {
		logFile = abs
	}
	args = setFlag(args, "log-file", logFile)
	tr := winCommandLine(append([]string{exe}, args...))
	if len(tr) > 261 {
		return "", fmt.Errorf("schtasks /TR exceeds 261 characters; shorten the arguments or install the task manually")
	}
	if err := os.MkdirAll(filepath.Dir(LogFile()), 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(logPathFile(), []byte(logFile+"\n"), 0o644); err != nil {
		return "", err
	}
	out, err := exec.Command("schtasks", "/Create", "/TN", taskName,
		"/TR", tr, "/SC", "ONSTART", "/RU", "SYSTEM", "/RL", "HIGHEST", "/F").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("schtasks create: %v: %s", err, out)
	}
	_, _ = exec.Command("schtasks", "/Run", "/TN", taskName).CombinedOutput()
	return "Task Scheduler: " + taskName, nil
}

// Status returns the scheduled task details.
func Status() (string, error) {
	out, err := exec.Command("schtasks", "/Query", "/TN", taskName, "/V", "/FO", "LIST").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("schtasks query: %v: %s", err, out)
	}
	return string(out), nil
}

// Restart ends the running task (if any) and starts it again.
func Restart() error {
	_, _ = exec.Command("schtasks", "/End", "/TN", taskName).CombinedOutput()
	if out, err := exec.Command("schtasks", "/Run", "/TN", taskName).CombinedOutput(); err != nil {
		return fmt.Errorf("schtasks run: %v: %s", err, out)
	}
	return nil
}

// Logs prints the task's log file; follow streams until stop is closed.
func Logs(w io.Writer, lines int, follow bool, stop <-chan struct{}) error {
	return TailFile(w, installedLogFile(), lines, follow, stop)
}

// Uninstall removes the scheduled task.
func Uninstall() error {
	out, err := exec.Command("schtasks", "/Delete", "/TN", taskName, "/F").CombinedOutput()
	if err != nil {
		return fmt.Errorf("schtasks delete: %v: %s", err, out)
	}
	return nil
}
