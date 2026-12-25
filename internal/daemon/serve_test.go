package daemon

import (
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/registry"
)

func TestReconcileAllRespondersFail(t *testing.T) {
	// Invalid ports force bind failures without relying on multicast support.
	d := newRunner(config.Config{
		Hostname: "host", Group: "224.0.0.251", MdnsPort: -1, SyncPort: -1, SyncInterval: time.Minute,
	}, t.Logf)
	d.origin = "test-origin"
	node := d.newNode(true)
	defer node.Close()
	prev := node.SetLocal(registry.Entry{
		Hostname: "host-2", IPs: []net.IP{net.IPv4(192, 0, 2, 1)}, StartedAt: time.Now(),
	}, time.Now())
	s := &serviceRuntime{runner: d, node: node, entry: prev}
	defer s.close()
	want := []net.IP{net.IPv4(192, 0, 2, 2)}
	ifaces := []platform.Iface{{Net: net.Interface{Name: "replacement", Index: 1}, IPs: want}}
	s.reconcile(ifaces, false)
	if len(s.responders) != 0 || len(s.ifaceIPs) != 0 || s.linkErr == "" {
		t.Fatal("failed responders must remain pending for retry")
	}
	if got := s.currentEntry(); !sameIPs(got.IPs, want) || got.Hostname != prev.Hostname || got.Seq != prev.Seq+1 {
		t.Errorf("local entry after failed rebind: %+v", got)
	}
	if got, ok := d.reg.Lookup(prev.Hostname, time.Now()); !ok || !sameIPs(got, want) {
		t.Errorf("registered addresses %v, want %v", got, want)
	}
	s.reconcile(ifaces, false)
	if got := s.currentEntry().Seq; got != prev.Seq+1 {
		t.Errorf("sequence after retry = %d, want %d", got, prev.Seq+1)
	}
}
