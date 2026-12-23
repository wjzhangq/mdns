package main

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/client"
	"github.com/wjzhangq/mdns/internal/registry"
)

func TestPrintTableUpdatedColumn(t *testing.T) {
	updated := time.Date(2026, 12, 23, 10, 30, 0, 0, time.Local)
	entries := client.Wrap([]registry.Entry{{
		Hostname:  "dev-01",
		Domain:    "dev-01.corp",
		IPs:       []net.IP{net.ParseIP("192.168.1.20")},
		UpdatedAt: updated,
		Services:  []registry.Service{{Port: 8080, Types: []string{"http"}, State: "open"}},
	}})

	var plain bytes.Buffer
	printTable(&plain, entries, false)
	if strings.Contains(plain.String(), "UPDATED") {
		t.Fatalf("plain table should not include UPDATED: %s", plain.String())
	}
	if !strings.Contains(plain.String(), "dev-01.local") {
		t.Fatalf("plain table missing host: %s", plain.String())
	}

	var updatedOut bytes.Buffer
	printTable(&updatedOut, entries, true)
	out := updatedOut.String()
	if !strings.Contains(out, "UPDATED") {
		t.Fatalf("monitor table missing UPDATED column: %s", out)
	}
	if !strings.Contains(out, "2026-12-23 10:30:00") {
		t.Fatalf("monitor table missing update time: %s", out)
	}
}

func TestPrintTableMarksReachabilityAndConflict(t *testing.T) {
	row := client.ListEntry{
		Entry: registry.Entry{
			Hostname: "dev-02",
			IPs:      []net.IP{net.ParseIP("192.168.1.21"), net.ParseIP("10.0.0.21")},
			Services: []registry.Service{{Port: 22, State: "open"}},
			Conflict: &registry.Conflict{Reason: registry.ConflictDuplicate},
		},
		Reachability: []client.IPReach{
			{IP: net.ParseIP("192.168.1.21"), State: client.ReachOK},
			{IP: net.ParseIP("10.0.0.21"), State: client.ReachFailed},
		},
	}
	var out bytes.Buffer
	printTable(&out, []client.ListEntry{row}, false)
	s := out.String()
	if !strings.Contains(s, "192.168.1.21*,10.0.0.21") {
		t.Fatalf("missing reachability marks: %s", s)
	}
	if !strings.Contains(s, "open CONFLICT") {
		t.Fatalf("missing conflict marker: %s", s)
	}
}
