package client

import (
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/testnet"
)

func TestFetchFallsBackToMdnsWithoutWaitingTwice(t *testing.T) {
	ifi := testnet.Iface(t)
	const mdnsPort = 15469
	r := mdns.NewResponder(mdns.ResponderConfig{
		Iface: ifi, Group: "224.0.0.251", Port: mdnsPort,
		Hostname: "mdns-fallback", IPs: []net.IP{net.ParseIP("192.0.2.66")},
		TXT: []string{"id=fb", "os=box"}, SyncPort: 5354,
	})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	start := time.Now()
	entries, err := Fetch(Options{
		Iface: ifi, Group: "224.0.0.251", MdnsPort: mdnsPort, SyncPort: 15468, Timeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 700*time.Millisecond {
		t.Fatalf("fallback waited sequentially: %v", d)
	}
	if len(entries) != 1 || entries[0].Hostname != "mdns-fallback" {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestParseServicesCompact(t *testing.T) {
	got := parseServicesCompact("8080:openai-compatible+http:o,5173:video:c,22::o")
	if len(got) != 3 {
		t.Fatalf("got %d services: %+v", len(got), got)
	}
	if got[0].Port != 8080 || !reflect.DeepEqual(got[0].Types, []string{"openai-compatible", "http"}) || got[0].State != "open" {
		t.Fatalf("first service = %+v", got[0])
	}
	if got[1].Port != 5173 || !reflect.DeepEqual(got[1].Types, []string{"video"}) || got[1].State != "closed" {
		t.Fatalf("second service = %+v", got[1])
	}
	if got[2].Port != 22 || len(got[2].Types) != 0 || got[2].State != "open" {
		t.Fatalf("third service = %+v", got[2])
	}
}

func TestParsePortsCompact(t *testing.T) {
	got := parsePortsCompact("8080:o,3000:c")
	if len(got) != 2 || got[0].State != "open" || got[1].State != "closed" || len(got[0].Types) != 0 {
		t.Fatalf("unexpected services: %+v", got)
	}
}

func TestFilterEntries(t *testing.T) {
	entries := []registry.Entry{
		{Hostname: "a", Services: []registry.Service{
			{Port: 8080, Types: []string{"openai-compatible", "http"}, State: "open"},
			{Port: 5173, Types: []string{"video"}, State: "closed"},
		}},
		{Hostname: "b"},
		{Hostname: "c", Domain: "dev.corp", Services: []registry.Service{
			{Port: 22, Types: []string{"ssh"}, State: "open"},
		}},
	}

	// Type filter narrows types on the kept service.
	got := FilterEntries(entries, FilterOptions{Types: []string{"HTTP"}})
	if len(got) != 1 || got[0].Hostname != "a" || len(got[0].Services) != 1 || !reflect.DeepEqual(got[0].Services[0].Types, []string{"http"}) {
		t.Fatalf("type filter = %+v", got)
	}

	// Comma-separated type filter with open-only.
	got = FilterEntries(entries, FilterOptions{Types: []string{"video,ssh"}, OnlyOpen: true})
	if len(got) != 1 || got[0].Hostname != "c" {
		t.Fatalf("open type filter = %+v", got)
	}

	// Domain filter without service filters keeps all services.
	got = FilterEntries(entries, FilterOptions{Domain: "DEV.CORP"})
	if len(got) != 1 || got[0].Hostname != "c" || len(got[0].Services) != 1 {
		t.Fatalf("domain filter = %+v", got)
	}

	// Open-only drops hosts without matching services and untyped hosts.
	got = FilterEntries(entries, FilterOptions{OnlyOpen: true})
	if len(got) != 2 {
		t.Fatalf("open filter = %+v", got)
	}

	// No filter keeps everything, including hosts without services.
	if got := FilterEntries(entries, FilterOptions{}); len(got) != 3 {
		t.Fatalf("unfiltered = %+v", got)
	}
}
