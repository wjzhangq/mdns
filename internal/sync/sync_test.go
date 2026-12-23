package sync

import (
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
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

func TestSnapshotAcrossNodes(t *testing.T) {
	ifi := testIface(t)
	const port = 15454
	regA := registry.New(30 * time.Second)
	regB := registry.New(30 * time.Second)
	trA, err := NewTransport(ifi, "224.0.0.251", port)
	if err != nil {
		t.Fatal(err)
	}
	defer trA.Close()
	trB, err := NewTransport(ifi, "224.0.0.251", port)
	if err != nil {
		t.Fatal(err)
	}
	defer trB.Close()

	nodeA := NewNode("origin-a", regA, trA, true, 2*time.Second, 30*time.Second)
	defer nodeA.Close()
	nodeB := NewNode("origin-b", regB, trB, true, 2*time.Second, 30*time.Second)
	defer nodeB.Close()

	now := time.Now()
	nodeA.SetLocal(registry.Entry{Hostname: "dev-a", IPs: []net.IP{net.ParseIP("192.0.2.1")}}, now)
	nodeB.SetLocal(registry.Entry{Hostname: "dev-b", Domain: "b.corp", IPs: []net.IP{net.ParseIP("192.0.2.2")}}, now)

	// Give announcements time to propagate, then request a fresh snapshot.
	time.Sleep(800 * time.Millisecond)
	entries, err := RequestSnapshot(ifi, "224.0.0.251", port, 800*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d: %+v", len(entries), entries)
	}
	// Each registry should also have learned the other node via announce.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(regA.List()) == 2 && len(regB.List()) == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(regA.List()) != 2 || len(regB.List()) != 2 {
		t.Fatalf("announce propagation failed: A=%d B=%d", len(regA.List()), len(regB.List()))
	}
}

func TestConsumerDoesNotRespondAndByeRemoves(t *testing.T) {
	ifi := testIface(t)
	const port = 15455
	reg := registry.New(30 * time.Second)
	tr, err := NewTransport(ifi, "224.0.0.251", port)
	if err != nil {
		t.Fatal(err)
	}
	consumer := NewNode("consumer", reg, tr, false, 2*time.Second, 30*time.Second)
	defer consumer.Close()
	entries, err := RequestSnapshot(ifi, "224.0.0.251", port, 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("consumer must not answer snapshot requests, got %+v", entries)
	}

	// Service node: snapshot visible, then removed by bye.
	regS := registry.New(30 * time.Second)
	trS, err := NewTransport(ifi, "224.0.0.251", port)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewNode("svc", regS, trS, true, 2*time.Second, 30*time.Second)
	svc.SetLocal(registry.Entry{Hostname: "dev-svc"}, time.Now())
	consumer.Reg.Apply(registry.Entry{Origin: "svc", Hostname: "dev-svc", Seq: 1}, time.Now())
	if entries, _ := RequestSnapshot(ifi, "224.0.0.251", port, 500*time.Millisecond); len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	svc.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(reg.List()) == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(reg.List()) != 0 {
		t.Fatalf("bye should remove svc entry, still have %+v", reg.List())
	}
}

func TestSnapshotClaimsMarkDisagreement(t *testing.T) {
	now := time.Now()
	claims := map[string]map[string]registry.Claim{}
	addClaims(claims, registry.Entry{Origin: "a", Hostname: "dev", Seq: 3}, now)
	if e := withClaims(registry.Entry{Origin: "a", Hostname: "dev"}, claims["dev"]); e.Conflict != nil {
		t.Fatalf("single responder view must not conflict: %+v", e.Conflict)
	}
	addClaims(claims, registry.Entry{Origin: "b", Hostname: "dev", Seq: 1}, now)
	e := withClaims(registry.Entry{Origin: "a", Hostname: "dev"}, claims["dev"])
	if e.Conflict == nil || e.Conflict.Reason != registry.ConflictDuplicate || len(e.Conflict.Claims) != 2 {
		t.Fatalf("expected duplicate conflict, got %+v", e.Conflict)
	}

	// A responder's own annotation carries claimants the client never heard.
	claims = map[string]map[string]registry.Claim{}
	addClaims(claims, registry.Entry{Origin: "a", Hostname: "dev", Conflict: &registry.Conflict{
		Reason: registry.ConflictDuplicate,
		Claims: []registry.Claim{{Origin: "a"}, {Origin: "c"}},
	}}, now)
	if e := withClaims(registry.Entry{Origin: "a", Hostname: "dev"}, claims["dev"]); e.Conflict == nil || len(e.Conflict.Claims) != 2 {
		t.Fatalf("annotated claims should be kept, got %+v", e.Conflict)
	}
}

func TestValidReplyAddr(t *testing.T) {
	src := net.ParseIP("192.0.2.10")
	if !validReplyAddr("192.0.2.10:40000", src) {
		t.Fatal("same host should be accepted")
	}
	for _, bad := range []string{"192.0.2.11:40000", "", "not-an-addr", "127.0.0.1:1"} {
		if validReplyAddr(bad, src) {
			t.Errorf("reply addr %q should be rejected", bad)
		}
	}
	if validReplyAddr("192.0.2.10:40000", nil) {
		t.Fatal("nil source should be rejected")
	}
}

func TestLocalEntrySurvivesTTLRefresh(t *testing.T) {
	ifi := testIface(t)
	const port = 15456
	reg := registry.New(300 * time.Millisecond)
	tr, err := NewTransport(ifi, "224.0.0.251", port)
	if err != nil {
		t.Fatal(err)
	}
	node := NewNode("origin-refresh", reg, tr, true, 100*time.Millisecond, 300*time.Millisecond)
	defer node.Close()
	node.SetLocal(registry.Entry{Hostname: "dev-refresh"}, time.Now())
	deadline := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if len(reg.List()) == 0 {
			t.Fatal("local entry expired despite periodic announce refresh")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
