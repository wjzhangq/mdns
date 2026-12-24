package sync

import (
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/testnet"
)

// announceSources collects the source addresses of announces seen in d. Linux
// hands a wildcard socket the traffic of every link, so one socket is enough.
func announceSources(t *testing.T, port int, d time.Duration) map[string]bool {
	t.Helper()
	lo, err := net.InterfaceByName("lo")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenMulticastUDP("udp4", lo, &net.UDPAddr{IP: net.ParseIP(testGroup), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(d))
	out := map[string]bool{}
	buf := make([]byte, 9000)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			return out
		}
		if m, err := decode(buf[:n]); err == nil && m.Type == TypeAnnounce {
			out[src.IP.String()] = true
		}
	}
}

func TestNodeSyncsOnEveryInterface(t *testing.T) {
	if !testnet.InNamespace(t) {
		return
	}
	testnet.IP(t, "link", "set", "lo", "up")
	a := testnet.AddLink(t, "ta", "192.0.2.1/24")
	b := testnet.AddLink(t, "tb", "198.51.100.1/24")
	const port = 15471
	n := NewNode(NodeConfig{Origin: "multi", Registry: registry.New(time.Minute), Group: testGroup, Port: port, Respond: true, Interval: 50 * time.Millisecond, TTL: time.Minute})
	defer n.Close()
	n.SetLocal(registry.Entry{Hostname: "multi"}, time.Now())

	if err := n.SetInterfaces([]net.Interface{a, b}); err != nil {
		t.Fatal(err)
	}
	if got := announceSources(t, port, 400*time.Millisecond); !got["192.0.2.1"] || !got["198.51.100.1"] {
		t.Fatalf("announced from %v, want both interfaces", got)
	}
	kept := n.links[keyOf(b)]
	if err := n.SetInterfaces([]net.Interface{b}); err != nil {
		t.Fatal(err)
	}
	if n.links[keyOf(b)] != kept {
		t.Fatal("an unchanged interface was reopened")
	}
	if got := announceSources(t, port, 400*time.Millisecond); got["192.0.2.1"] || !got["198.51.100.1"] {
		t.Fatalf("announced from %v, want only 198.51.100.1", got)
	}

	// One interface that cannot be used must not take down the other.
	gone := a
	testnet.IP(t, "link", "del", "ta")
	if err := n.SetInterfaces([]net.Interface{gone, b}); err == nil {
		t.Fatal("want an error for the missing interface")
	}
	if got := announceSources(t, port, 400*time.Millisecond); !got["198.51.100.1"] {
		t.Fatalf("announced from %v, want 198.51.100.1", got)
	}
}

func TestRequestAnsweredOncePerNode(t *testing.T) {
	if !testnet.InNamespace(t) {
		return
	}
	testnet.IP(t, "link", "set", "lo", "up")
	a := testnet.AddLink(t, "ta", "192.0.2.1/24")
	b := testnet.AddLink(t, "tb", "198.51.100.1/24")
	const port = 15472
	n := NewNode(NodeConfig{Origin: "multi", Registry: registry.New(time.Minute), Group: testGroup, Port: port, Respond: true, Interval: time.Minute, TTL: time.Minute})
	defer n.Close()
	n.SetLocal(registry.Entry{Hostname: "multi"}, time.Now())
	if err := n.SetInterfaces([]net.Interface{a, b}); err != nil {
		t.Fatal(err)
	}
	tr, err := NewPassiveTransport(&a, testGroup, port)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := tr.requestSnapshot("", conn); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	replies := 0
	buf := make([]byte, 9000)
	for {
		if _, _, err := conn.ReadFromUDP(buf); err != nil {
			break
		}
		replies++
	}
	if replies != 1 {
		t.Fatalf("got %d replies, want 1", replies)
	}
}
