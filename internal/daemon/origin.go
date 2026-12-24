// Package daemon holds the mdnsd runtime.
package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// systemStateDir is used by a root daemon on Linux that has neither
// $STATE_DIRECTORY nor $HOME, such as one started by a unit file that an older
// version installed.
const systemStateDir = "/var/lib/mdnsd"

// stateDirs lists where the origin may be stored, in order of preference.
func stateDirs(explicit string) []string {
	if explicit != "" {
		return []string{explicit}
	}
	var dirs []string
	// systemd sets this for units with StateDirectory=; it may list several.
	if d, _, _ := strings.Cut(os.Getenv("STATE_DIRECTORY"), ":"); d != "" {
		dirs = append(dirs, d)
	}
	if d, err := os.UserConfigDir(); err == nil {
		dirs = append(dirs, filepath.Join(d, "mdnsd"))
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		dirs = append(dirs, systemStateDir)
	}
	return dirs
}

// LoadOrigin returns this node's stable ID, creating it on first use. A non-nil
// error means the returned ID could not be stored, so the next start will get a
// different one and other nodes will take it for a second host.
func LoadOrigin(stateDir string) (string, error) {
	return loadOrigin(stateDirs(stateDir))
}

func loadOrigin(dirs []string) (string, error) {
	for _, dir := range dirs {
		b, err := os.ReadFile(filepath.Join(dir, "origin"))
		if err != nil {
			continue
		}
		if s := strings.TrimSpace(string(b)); len(s) >= 8 {
			return s, nil
		}
	}
	id := newOrigin()
	errs := []error{}
	for _, dir := range dirs {
		err := os.MkdirAll(dir, 0o700)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "origin"), []byte(id), 0o600)
		}
		if err == nil {
			return id, nil
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return id, errors.New("no state directory available")
	}
	return id, fmt.Errorf("cannot store node ID: %w", errors.Join(errs...))
}

func newOrigin() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}
