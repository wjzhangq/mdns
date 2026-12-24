package sync

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/testnet"
)

// skipStart makes n answer limited requests although it has just started.
func skipStart(n *Node) {
	n.mu.Lock()
	n.starting = 0
	n.mu.Unlock()
}

// startCrowd runs count nodes that all know each other.
func startCrowd(t *testing.T, count, port int) []*Node {
	t.Helper()
	nodes := make([]*Node, count)
	for i := range nodes {
		nodes[i] = startNode(t, fmt.Sprintf("origin-%02d", i), port, true, 10*time.Second)
	}
	for i, n := range nodes {
		n.SetLocal(registry.Entry{Hostname: fmt.Sprintf("dev-%02d", i), OSHostname: "box", IPs: []net.IP{net.IPv4(192, 0, 2, byte(i+1))}}, time.Now())
	}
	waitFor(t, "nodes did not learn each other", func() bool {
		for _, n := range nodes {
			n.mu.Lock()
			known := len(n.onLink)
			n.mu.Unlock()
			if len(n.Reg.List()) != count || known < count-1 {
				return false
			}
		}
		return true
	})
	for _, n := range nodes {
		skipStart(n)
	}
	return nodes
}

// repliers sends one request and returns the origins that answered.
func repliers(t *testing.T, port, maxReplies int) map[string]bool {
	t.Helper()
	tr, err := newLinkRequester(testnet.Iface(t), testGroup, port)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.send.Close()
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := tr.requestSnapshot("", conn, maxReplies); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	out := map[string]bool{}
	buf := make([]byte, 9000)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return out
		}
		if m, err := decode(buf[:n]); err == nil {
			out[m.Origin] = true
		}
	}
}

func TestOnlyAskedNumberOfNodesAnswer(t *testing.T) {
	const port, count = 15481, 12
	startCrowd(t, count, port)
	seen := map[string]bool{}
	for i := 0; i < 6; i++ {
		got := repliers(t, port, fewReplies)
		if len(got) != fewReplies {
			t.Fatalf("%d nodes answered, want %d: %v", len(got), fewReplies, got)
		}
		for o := range got {
			seen[o] = true
		}
	}
	if len(seen) <= fewReplies {
		t.Fatalf("the same nodes always answer: %v", seen)
	}
	// Requests from older versions carry no limit.
	if got := repliers(t, port, 0); len(got) != count {
		t.Fatalf("%d nodes answered an unlimited request, want %d", len(got), count)
	}
}

func TestSnapshotAsksEveryoneWhenChosenNodesAreGone(t *testing.T) {
	const port, count = 15482, 3
	nodes := startCrowd(t, count, port)
	// Nodes that vanished without a bye still rank until they expire.
	subnet := ""
	nodes[0].mu.Lock()
	for s := range nodes[0].onLink["origin-01"] {
		subnet = s
	}
	nodes[0].mu.Unlock()
	for _, n := range nodes {
		n.mu.Lock()
		for i := 0; i < 200; i++ {
			ghost := fmt.Sprintf("ghost-%d", i)
			n.Reg.Apply(registry.Entry{Origin: ghost, Hostname: ghost, Seq: 1}, time.Now())
			n.onLink[ghost] = map[string]bool{subnet: true}
		}
		n.mu.Unlock()
	}
	start := time.Now()
	entries, err := RequestSnapshot(testnet.Iface(t), testGroup, port, 1500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != count+200 {
		t.Fatalf("got %d entries, want %d", len(entries), count+200)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v", d)
	}
}

// TestSnapshotAsksEveryoneAfterTooFewReplies has one node that knows only
// itself answer the limited request, while a second node was not chosen.
func TestSnapshotAsksEveryoneAfterTooFewReplies(t *testing.T) {
	const port = 15484
	iface := testnet.Iface(t)
	conn, err := netutil.ListenGroup(iface, &net.UDPAddr{IP: net.ParseIP(testGroup), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var delay atomic.Int64 // before "other" answers
	go func() {
		buf := make([]byte, 9000)
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			m, err := decode(buf[:n])
			if err != nil || m.Type != TypeSnapshotRequest {
				continue
			}
			answer := func(origin string) Message {
				e := registry.Entry{Origin: origin, Hostname: origin, Seq: 1}
				return Message{Type: TypeSnapshot, Origin: origin, Entries: []registry.Entry{e}, Chunks: 1}
			}
			_ = sendUnicastBatch(m.ReplyAddr, []Message{answer("fresh")})
			if m.MaxReplies == 0 {
				time.Sleep(time.Duration(delay.Load()))
				_ = sendUnicastBatch(m.ReplyAddr, []Message{answer("other")})
			}
		}
	}()
	silent, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	for _, tc := range []struct {
		name           string
		peers          []string
		delay, timeout time.Duration
	}{
		{name: "link only", timeout: 900 * time.Millisecond},
		{name: "silent peer", peers: []string{silent.LocalAddr().String()}, timeout: 900 * time.Millisecond},
		{name: "slow reply", delay: 220 * time.Millisecond, timeout: 900 * time.Millisecond},
		{name: "short timeout", timeout: 200 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delay.Store(int64(tc.delay))
			entries, err := RequestSnapshotWithPeers(iface, testGroup, port, tc.peers, tc.timeout)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 2 {
				t.Fatalf("got %+v, want both hosts", entries)
			}
		})
	}
}

func TestOffLinkOriginsAreNeverChosen(t *testing.T) {
	const port = 15483
	n := startNode(t, "here", port, true, 10*time.Second)
	n.SetLocal(registry.Entry{Hostname: "here"}, time.Now())
	if got := repliers(t, port, fewReplies); len(got) != 0 {
		t.Fatal("answered a limited request before it had fetched the registry")
	}
	if got := repliers(t, port, 0); !got["here"] {
		t.Fatal("a starting node did not answer an unlimited request")
	}
	skipStart(n)
	for i := 0; i < 50; i++ {
		e := registry.Entry{Origin: fmt.Sprintf("far-%d", i), Hostname: fmt.Sprintf("far-%d", i), Seq: 1}
		n.handle(Message{Type: TypeAnnounce, Origin: e.Origin, Entries: []registry.Entry{e}}, net.IPv4(203, 0, 113, 9))
	}
	if got := repliers(t, port, fewReplies); !got["here"] {
		t.Fatal("the only node on the link did not answer")
	}
}

func TestSnapshotLeavesOutReceiverSideFields(t *testing.T) {
	now := time.Now()
	r := registry.New(time.Minute)
	e := registry.Entry{Origin: "o", Hostname: "dev", Seq: 1, StartedAt: now, UpdatedAt: now, Services: []registry.Service{{Port: 80, State: "open", CheckedAt: now, ChangedAt: now}}}
	shortenTimes(&e)
	r.Apply(e, now)
	b, err := json.Marshal(splitEntries(r.List())[0])
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, "expires_at") || strings.Contains(s, "0001-01-01") {
		t.Fatalf("snapshot = %s", s)
	}
}
