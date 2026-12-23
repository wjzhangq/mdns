package proxy

import (
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/registry"
)

func TestCandidatesSkipsLocalAndLocallyClaimed(t *testing.T) {
	_, lan, _ := net.ParseCIDR("192.168.1.0/24")
	nets := []*net.IPNet{lan}
	entries := []registry.Entry{
		{Hostname: "remote", IPs: []net.IP{net.ParseIP("10.20.0.5")}},
		{Hostname: "onlink", IPs: []net.IP{net.ParseIP("192.168.1.9")}},
		{Hostname: "dual", IPs: []net.IP{net.ParseIP("10.20.0.6"), net.ParseIP("192.168.1.10")}},
		{Hostname: "noip"},
		{Hostname: "contested", IPs: []net.IP{net.ParseIP("10.20.0.7")}, Conflict: &registry.Conflict{
			Reason: registry.ConflictDuplicate,
			Claims: []registry.Claim{{Origin: "a", IPs: []net.IP{net.ParseIP("10.20.0.7")}}, {Origin: "b", IPs: []net.IP{net.ParseIP("192.168.1.11")}}},
		}},
		{Hostname: "remote2", IPs: []net.IP{net.ParseIP("10.20.0.8")}},
	}
	got := Candidates(entries, nets, 10)
	if len(got) != 2 || got[0].Hostname != "remote" || got[1].Hostname != "remote2" {
		t.Fatalf("candidates = %+v", got)
	}
	if got := Candidates(entries, nets, 1); len(got) != 1 {
		t.Fatalf("max not applied: %+v", got)
	}
}

func testIface(t *testing.T) *net.Interface {
	t.Helper()
	ifaces, _ := net.Interfaces()
	for _, ni := range ifaces {
		if ni.Flags&net.FlagUp == 0 || ni.Flags&net.FlagLoopback != 0 || ni.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, _ := ni.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() && !ipn.IP.IsLinkLocalUnicast() {
				ni := ni
				return &ni
			}
		}
	}
	t.Skip("no multicast interface available")
	return nil
}

func TestPublisherAnswersForRemoteHost(t *testing.T) {
	ifi := testIface(t)
	const port = 15462
	reg := registry.New(time.Minute)
	reg.Apply(registry.Entry{Origin: "far", Hostname: "far-host", Seq: 1, IPs: []net.IP{net.ParseIP("203.0.113.7")}}, time.Now())
	p := New(Config{
		Registry: reg, Ifaces: []*net.Interface{ifi}, Group: "224.0.0.251",
		MdnsPort: port, SyncPort: 5354, Origin: "proxy", LocalNets: []*net.IPNet{},
	})
	p.Sync()
	defer p.closeAll()
	if hosts := p.Hostnames(); len(hosts) != 1 || hosts[0] != "far-host" {
		t.Fatalf("hostnames = %v", hosts)
	}
	ips, err := mdns.QueryIPs(ifi, "224.0.0.251", port, "far-host.local", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 1 || ips[0].String() != "203.0.113.7" {
		t.Fatalf("proxied answer = %v", ips)
	}

	reg.RemoveOrigin("far")
	p.Sync()
	if hosts := p.Hostnames(); len(hosts) != 0 {
		t.Fatalf("withdrawn host still proxied: %v", hosts)
	}
}
