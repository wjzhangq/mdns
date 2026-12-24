package proxy

import (
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/testnet"
)

// TestRejoinPublishesOnRecoveredInterface has one interface that cannot be
// opened when the host is first published.
func TestRejoinPublishesOnRecoveredInterface(t *testing.T) {
	if !testnet.InNamespace(t) {
		return
	}
	testnet.IP(t, "link", "set", "lo", "up")
	a := testnet.AddLink(t, "ta", "192.0.2.1/24")
	late := net.Interface{Index: 99, Name: "late"}
	reg := registry.New(time.Minute)
	reg.Apply(registry.Entry{Origin: "far", Hostname: "far-host", Seq: 1, IPs: []net.IP{net.ParseIP("203.0.113.7")}}, time.Now())
	p := New(Config{
		Registry: reg, Ifaces: []*net.Interface{&late, &a}, Group: "224.0.0.251",
		MdnsPort: 15463, SyncPort: 5354, Origin: "proxy", LocalNets: []*net.IPNet{},
	})
	defer p.closeAll()
	p.Sync()
	first := p.active["far-host"].responders[a.Index]
	if first == nil || len(p.active["far-host"].responders) != 1 {
		t.Fatalf("published on %v, want only %d", p.active["far-host"].responders, a.Index)
	}

	testnet.IP(t, "link", "add", "late", "index", "99", "type", "veth", "peer", "name", "latep")
	testnet.IP(t, "addr", "add", "198.51.100.1/24", "dev", "late")
	testnet.IP(t, "link", "set", "late", "up")
	p.Rejoin()
	got := p.active["far-host"].responders
	if got[late.Index] == nil {
		t.Fatal("not published on the recovered interface")
	}
	if got[a.Index] != first {
		t.Fatal("published again on the interface that worked")
	}
}
