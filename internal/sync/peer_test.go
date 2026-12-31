package sync

import (
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

func TestPeerAddr(t *testing.T) {
	a, err := PeerAddr("127.0.0.1", 5354)
	if err != nil || a.Port != 5354 || !a.IP.Equal(net.ParseIP("127.0.0.1")) {
		t.Fatalf("default port: %v %v", a, err)
	}
	a, err = PeerAddr("127.0.0.1:6000", 5354)
	if err != nil || a.Port != 6000 {
		t.Fatalf("explicit port: %v %v", a, err)
	}
	if _, err := PeerAddr("127.0.0.1:notaport", 5354); err == nil {
		t.Fatal("bad port accepted")
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal(what)
}

// Two nodes on different sync ports never hear each other's multicast, which
// stands in for two subnets; --peer must still connect them.
func TestPeersBridgeSeparateLinks(t *testing.T) {
	const portA, portB = 15463, 15464
	nodeA := startNode(t, "origin-a", portA, true, time.Second)
	nodeB := startNode(t, "origin-b", portB, true, time.Second)
	regA, regB := nodeA.Reg, nodeB.Reg

	now := time.Now()
	nodeB.SetLocal(registry.Entry{Hostname: "far-b", IPs: []net.IP{net.ParseIP("192.0.2.2")}}, now)
	if err := nodeA.StartPeers([]string{"127.0.0.1:15464"}); err != nil {
		t.Fatal(err)
	}
	nodeA.SetLocal(registry.Entry{Hostname: "near-a", IPs: []net.IP{net.ParseIP("192.0.2.1")}}, now)

	waitFor(t, "A did not pull B's registry", func() bool { return len(regA.Find("far-b")) == 1 })
	waitFor(t, "B did not receive A's pushed announce", func() bool { return len(regB.Find("near-a")) == 1 })

	entries, err := RequestSnapshotWithPeers(nil, "224.0.0.251", portA, []string{"127.0.0.1:15464"}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("peer-only snapshot = %+v", entries)
	}

	nodeA.Close()
	waitFor(t, "bye was not pushed to the peer", func() bool { return len(regB.Find("near-a")) == 0 })
}

func TestSnapshotReportNamesAnsweredPeers(t *testing.T) {
	const port = 15465
	node := startNode(t, "origin-report", port, true, time.Second)
	node.SetLocal(registry.Entry{Hostname: "near", IPs: []net.IP{net.ParseIP("192.0.2.1")}}, time.Now())
	silent, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	peer := "127.0.0.1:15465"
	entries, diag, err := RequestSnapshotWithPeersReport(nil, "224.0.0.251", port, []string{peer}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	if len(diag.Peers) != 1 || diag.Peers[0].Peer != peer || !diag.Peers[0].Answered {
		t.Fatalf("answered peer = %+v", diag.Peers)
	}
	silentPeer := silent.LocalAddr().String()
	_, diag, err = RequestSnapshotWithPeersReport(nil, "224.0.0.251", port, []string{silentPeer}, 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(diag.Peers) != 1 || diag.Peers[0].Peer != silentPeer || diag.Peers[0].Answered || diag.Peers[0].Err != "" {
		t.Fatalf("silent peer = %+v", diag.Peers)
	}
}
