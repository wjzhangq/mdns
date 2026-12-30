package mdns

import (
	"bytes"
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
	"github.com/wjzhangq/mdns/internal/testnet"
)

func TestResponderQuery(t *testing.T) {
	ifi := testnet.Iface(t)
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

	start := time.Now()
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
	if d := time.Since(start); d > time.Second {
		t.Fatalf("query took %v although it was answered", d)
	}
	browseStart := time.Now()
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
	if d := time.Since(browseStart); d > time.Second {
		t.Fatalf("browse took %v although it was answered", d)
	}
}

func TestPrepareDefersPublishing(t *testing.T) {
	ifi := testnet.Iface(t)
	const port = 15475
	r := NewResponder(ResponderConfig{
		Iface: ifi, Group: "224.0.0.251", Port: port,
		Hostname: "deferred-publish", IPs: []net.IP{net.ParseIP("192.0.2.59")}, SyncPort: 5354,
	})
	if err := r.Prepare(); err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if recs, err := Query(ifi, "224.0.0.251", port, "deferred-publish.local", TypeA, 250*time.Millisecond); err != nil {
		t.Fatal(err)
	} else if len(recs) != 0 {
		t.Fatalf("prepared responder answered before Publish: %+v", recs)
	}
	r.Publish([]string{"id=test"})
	recs, err := Query(ifi, "224.0.0.251", port, "deferred-publish.local", TypeA, 1500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) == 0 || ParseIP(recs[0]).String() != "192.0.2.59" {
		t.Fatalf("records after Publish = %+v", recs)
	}
}

func TestSendQuestionsTriggersMulticastAnswer(t *testing.T) {
	ifi := testnet.Iface(t)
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
	listener, err := netutil.ListenGroup(ifi, gaddr)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := SendQuestions(ifi, "224.0.0.251", port, []string{r.Hostname() + ".local", "absent-host.local"}); err != nil {
		t.Fatal(err)
	}
	recs, err := collect(listener, 1500*time.Millisecond, answerGrace, func(rec Record) bool {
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
	for _, rec := range r.match([]Question{{Name: "dev-01.local", Type: TypeAAAA, Class: ClassIN}}) {
		if rec.Type == TypeAAAA {
			t.Fatalf("AAAA query returned an AAAA record: %+v", rec)
		}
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

func TestNegativeAnswerForMissingTypes(t *testing.T) {
	r := &Responder{cfg: ResponderConfig{IPs: []net.IP{net.ParseIP("192.0.2.55"), net.ParseIP("192.0.2.56")}}, hostname: "dev-01"}
	r.records = r.buildRecords(nil)
	got := r.match([]Question{{Name: "dev-01.local", Type: TypeA}, {Name: "dev-01.local", Type: TypeAAAA}})
	if len(got) != 3 || got[0].Type != TypeA || got[1].Type != TypeA || got[2].Type != TypeNSEC {
		t.Fatalf("answers = %+v, want both addresses and NSEC", got)
	}
	// Next name, window 0, one byte, only the bit for type 1.
	name, off, err := decodeName(got[2].Data, 0)
	if err != nil || name != "dev-01.local" || !bytes.Equal(got[2].Data[off:], []byte{0, 1, 0x40}) {
		t.Fatalf("nsec = %x", got[2].Data)
	}
	if got := r.match([]Question{{Name: "other.local", Type: TypeAAAA}}); len(got) != 0 {
		t.Fatalf("answered for another name: %+v", got)
	}
}

func TestLegacyUnicastReply(t *testing.T) {
	ifi := testnet.Iface(t)
	const port = 15465
	r := NewResponder(ResponderConfig{
		Iface: ifi, Group: "224.0.0.251", Port: port, Hostname: "legacy-test",
		IPs: []net.IP{net.ParseIP("192.0.2.58")}, SyncPort: 5354,
	})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := netutil.SetMulticastInterface(conn, ifi); err != nil {
		t.Fatal(err)
	}
	q := &Message{ID: 0x1234, Questions: []Question{{Name: r.Hostname() + ".local", Type: TypeA, Class: ClassIN}}}
	pkt, _ := q.Marshal()
	if _, err := conn.WriteToUDP(pkt, &net.UDPAddr{IP: net.ParseIP("224.0.0.251"), Port: port}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1500)
	n, _, err := conn.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Unmarshal(buf[:n])
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != q.ID || len(m.Questions) != 1 || m.Questions[0] != q.Questions[0] {
		t.Fatalf("reply does not match the query: %+v", m)
	}
	if len(m.Answers) != 1 || m.Answers[0].TTL != legacyTTL {
		t.Fatalf("answers = %+v", m.Answers)
	}
	// Unmarshal hides the flush bit; the class follows the record's name.
	if bytes.Contains(buf[:n], []byte{0, 1, 0x80, 1}) {
		t.Fatal("cache-flush bit set in a legacy reply")
	}
}
