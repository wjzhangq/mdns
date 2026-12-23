//go:build darwin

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

const label = "com.wjzhangq.mdnsd"

// Legacy log paths written by installs before the log moved under ~/Library/Logs.
const (
	legacyErrLog = "/tmp/mdnsd.err.log"
	legacyOutLog = "/tmp/mdnsd.out.log"
)

func logPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "Logs", "mdnsd.log"), nil
}

// Install writes a LaunchAgent plist and loads it.
func Install(exe string, args []string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	logFile, err := logPath()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "Library", "LaunchAgents")
	path := filepath.Join(dir, label+".plist")
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>` + label + `</string>
  <key>ProgramArguments</key>
  <array>
`)
	b.WriteString("    <string>" + xmlEscape(exe) + "</string>\n")
	for _, a := range args {
		b.WriteString("    <string>" + xmlEscape(a) + "</string>\n")
	}
	b.WriteString(`  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardErrorPath</key><string>` + xmlEscape(logFile) + `</string>
  <key>StandardOutPath</key><string>` + xmlEscape(logFile) + `</string>
</dict>
</plist>
`)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err != nil {
		return "", err
	}
	_ = exec.Command("launchctl", "unload", path).Run()
	if err := writeFile(path, []byte(b.String())); err != nil {
		return "", err
	}
	if out, err := exec.Command("launchctl", "load", "-w", path).CombinedOutput(); err != nil {
		return "", fmt.Errorf("launchctl load: %v: %s", err, out)
	}
	return path, nil
}

func target() string {
	return "gui/" + strconv.Itoa(os.Getuid()) + "/" + label
}

// Status returns `launchctl print` output for the LaunchAgent.
func Status() (string, error) {
	out, err := exec.Command("launchctl", "print", target()).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("launchctl print %s: %v: %s", target(), err, out)
	}
	return string(out), nil
}

// Restart kills and restarts the LaunchAgent.
func Restart() error {
	if out, err := exec.Command("launchctl", "kickstart", "-k", target()).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl kickstart: %v: %s", err, out)
	}
	return nil
}

// Logs prints the LaunchAgent log file; follow streams until stop is closed.
func Logs(w io.Writer, lines int, follow bool, stop <-chan struct{}) error {
	logFile, err := logPath()
	if err != nil {
		return err
	}
	path, err := firstExisting(logFile, legacyErrLog, legacyOutLog)
	if err != nil {
		return err
	}
	return TailFile(w, path, lines, follow, stop)
}

// Uninstall unloads and removes the LaunchAgent plist.
func Uninstall() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	_, _ = exec.Command("launchctl", "unload", "-w", path).CombinedOutput()
	_ = removeFile(path)
	return nil
}

func xmlEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}
