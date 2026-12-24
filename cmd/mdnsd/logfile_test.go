package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotatingFileRotatesWhileRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mdnsd.log")
	r, err := openRotating(path, 20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { r.f.Close() }() // Windows cannot delete an open file
	for _, line := range []string{"first line\n", "second line\n", "third line\n"} {
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	cur, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".1")
	if string(cur) != "third line\n" || string(old) != "second line\n" {
		t.Fatalf("current=%q rotated=%q", cur, old)
	}
	if strings.Contains(string(cur)+string(old), "first") {
		t.Fatal("only one rotated generation should be kept")
	}
}
