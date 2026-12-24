package main

import (
	"strings"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

func TestResolveAllRunsInParallelAndKeepsOrder(t *testing.T) {
	entries := make([]registry.Entry, 10)
	want := make([]string, len(entries))
	for i := range entries {
		entries[i].Hostname = string(rune('a' + i))
		want[i] = entries[i].Hostname + ".local"
	}
	start := time.Now()
	got := resolveAll(entries, func(fqdn string) string {
		time.Sleep(100 * time.Millisecond)
		return fqdn
	})
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v", got)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("took %v", d)
	}
}
