//go:build windows

package service

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var recordRun = flag.String("record-run", "", "append a line to this file and exit")

func TestMain(m *testing.M) {
	flag.Parse()
	if *recordRun == "" {
		os.Exit(m.Run())
	}
	f, err := os.OpenFile(*recordRun, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		os.Exit(1)
	}
	fmt.Fprintln(f, "run")
	f.Close()
}

// TestScheduledTaskRestartsProcess registers a real SYSTEM task, so it only
// runs where that is wanted (CI) and needs an elevated shell.
func TestScheduledTaskRestartsProcess(t *testing.T) {
	if os.Getenv("MDNS_TEST_SCHTASKS") == "" {
		t.Skip("set MDNS_TEST_SCHTASKS=1 to register a real scheduled task")
	}
	name := fmt.Sprintf("mdnsd-test-%d", os.Getpid())
	out := filepath.Join(t.TempDir(), "runs.txt")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Each run appends a line and exits at once, like a crashing daemon.
	if err := createTask(name, exe, []string{"-record-run", out}); err != nil {
		t.Fatal(err)
	}
	defer exec.Command("schtasks", "/Delete", "/TN", name, "/F").Run()
	if b, err := exec.Command("schtasks", "/Run", "/TN", name).CombinedOutput(); err != nil {
		t.Fatalf("run: %v: %s", err, b)
	}
	deadline := time.Now().Add(150 * time.Second)
	for {
		b, _ := os.ReadFile(out)
		if n := strings.Count(string(b), "run"); n >= 2 {
			return
		}
		if time.Now().After(deadline) {
			q, _ := exec.Command("schtasks", "/Query", "/TN", name, "/V", "/FO", "LIST").CombinedOutput()
			t.Fatalf("task was not started again; output %q\n%s", b, q)
		}
		time.Sleep(time.Second)
	}
}
