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

func TestSendQuestionsTriggersMulticastAnswer(t *testing.T) {
	ifi := testIface(t)
	const port = 15461
	r := NewResponder(ResponderConfig{
		Iface:    ifi,
		Group:    "224.0.0.251",
		Port:     port,
		Hostname: "send-questions-test",
		IPs:      []net.IP{net.ParseIP("192.0.2.57")},
		SyncPort: 5354,
	})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	gaddr := &net.UDPAddr{IP: net.ParseIP("224.0.0.251"), Port: port}
	listener, err := net.ListenMulticastUDP("udp4", ifi, gaddr)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := SendQuestions(ifi, "224.0.0.251", port, []string{r.Hostname() + ".local", "absent-host.local"}); err != nil {
		t.Fatal(err)
	}
	recs, err := collect(listener, 1500*time.Millisecond, func(rec Record) bool {
		return rec.Name == r.Hostname()+".local" && rec.Type == TypeA
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) == 0 || ParseIP(recs[0]).String() != "192.0.2.57" {
		t.Fatalf("expected multicast A answer, got %+v", recs)
	}
}

func TestPublishedNameHasNoAAAA(t *testing.T) {
	r := &Responder{
		cfg: ResponderConfig{
			IPs: []net.IP{
				net.ParseIP("192.0.2.55"),
				net.ParseIP("fd20::1"),
			},
			SyncPort: 5354,
		},
		hostname: "dev-01",
	}
	r.records = r.buildRecords([]string{"id=abc"})
	var aRecords int
	for _, rec := range r.records {
		if rec.Type == TypeAAAA {
			t.Fatalf("published records include AAAA: %+v", rec)
		}
		if rec.Name != "dev-01.local" {
			continue
		}
		if rec.Type != TypeA {
			t.Fatalf("published name has non-A record: %+v", rec)
		}
		aRecords++
		if ParseIP(rec).String() != "192.0.2.55" {
			t.Fatalf("A record = %v", ParseIP(rec))
		}
	}
	if aRecords != 1 {
		t.Fatalf("A records for published name = %d, want 1", aRecords)
	}
	if got := r.match([]Question{{Name: "dev-01.local", Type: TypeAAAA, Class: ClassIN}}); len(got) != 0 {
		t.Fatalf("AAAA query returned records: %+v", got)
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
