package mdns

import (
	"net"
	"testing"
	"time"
)

func testIface(t *testing.T) *net.Interface {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, ni := range ifaces {
		if ni.Flags&net.FlagUp == 0 || ni.Flags&net.FlagLoopback != 0 || ni.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, _ := ni.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() && !ipn.IP.IsLinkLocalUnicast() {
				ni := ni
				return &ni
			}
		}
	}
	t.Skip("no multicast interface available")
	return nil
}

func TestResponderQuery(t *testing.T) {
	ifi := testIface(t)
	const port = 15453
	r := NewResponder(ResponderConfig{
		Iface:    ifi,
		Group:    "224.0.0.251",
		Port:     port,
		Hostname: "mdns-unit-test",
		IPs:      []net.IP{net.ParseIP("192.0.2.55")},
		TXT:      []string{"id=abc"},
		SyncPort: 5354,
	})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	recs, err := Query(ifi, "224.0.0.251", port, "mdns-unit-test.local", TypeA, 1500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) == 0 {
		t.Fatalf("no A records received; hostname=%s", r.Hostname())
	}
	if ip := ParseIP(recs[0]); ip.String() != "192.0.2.55" {
		t.Fatalf("ip = %v", ip)
	}
	all, err := Browse(ifi, "224.0.0.251", port, 1500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	var types = map[uint16]bool{}
	for _, rec := range all {
		types[rec.Type] = true
	}
	if !types[TypePTR] || !types[TypeSRV] || !types[TypeTXT] {
		t.Fatalf("browse missing record types, got %v", types)
	}
}

func TestMatchReturnsOnlyRelevantRecords(t *testing.T) {
	r := &Responder{
		cfg: ResponderConfig{
			IPs:      []net.IP{net.ParseIP("192.0.2.55")},
			SyncPort: 5354,
		},
		hostname: "dev-01",
	}
	r.records = r.buildRecords([]string{"id=abc"})

	aOnly := r.match([]Question{{Name: "dev-01.local", Type: TypeA, Class: ClassIN}})
	if len(aOnly) != 1 || aOnly[0].Type != TypeA {
		t.Fatalf("A query should only return A records, got %+v", aOnly)
	}

	browse := r.match([]Question{{Name: ServiceType, Type: TypePTR, Class: ClassIN}})
	types := map[uint16]bool{}
	for _, rec := range browse {
		types[rec.Type] = true
	}
	for _, want := range []uint16{TypePTR, TypeSRV, TypeTXT, TypeA} {
		if !types[want] {
			t.Fatalf("PTR browse missing record type %d: %+v", want, browse)
		}
	}
}
