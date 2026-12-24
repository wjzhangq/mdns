package service

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestTaskXML(t *testing.T) {
	src := taskXML(`C:\Program Files\R&D\mdnsd.exe`, []string{"serve", "--name", `构建机 "01"`})
	var task struct {
		Settings struct {
			ExecutionTimeLimit         string
			StopIfGoingOnBatteries     bool
			DisallowStartIfOnBatteries bool
			MultipleInstancesPolicy    string
		}
		Actions struct {
			Exec struct{ Command, Arguments string }
		}
	}
	// encoding/xml only reads UTF-8, so drop the declaration.
	_, body, _ := strings.Cut(src, "?>")
	if err := xml.Unmarshal([]byte(body), &task); err != nil {
		t.Fatal(err)
	}
	if got := task.Actions.Exec.Command; got != `C:\Program Files\R&D\mdnsd.exe` {
		t.Errorf("command = %q", got)
	}
	if got := task.Actions.Exec.Arguments; got != `"serve" "--name" "构建机 \"01\""` {
		t.Errorf("arguments = %q", got)
	}
	if s := task.Settings; s.ExecutionTimeLimit != "PT0S" || s.StopIfGoingOnBatteries || s.DisallowStartIfOnBatteries || s.MultipleInstancesPolicy != "IgnoreNew" {
		t.Errorf("settings = %+v", s)
	}
	if b := utf16File("a机"); string(b) != "\xff\xfea\x00\x3a\x67" {
		t.Errorf("utf16 = %x", b)
	}
}
