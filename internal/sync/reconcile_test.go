package sync

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/testnet"
)

func TestSnapshotDivergentRegistries(t *testing.T) {
	const port = 15531
	nodes := startCrowd(t, 5, port)
	// Every node learned one private peer entry after startup. No three
	// complete responders can cover the union.
	time.Sleep(1100 * time.Millisecond)
	for i, n := range nodes {
		name := fmt.Sprintf("far-%d", i)
		n.Reg.Apply(registry.Entry{Origin: name, Hostname: name, Seq: 1}, time.Now())
	}
	entries, err := RequestSnapshot(testnet.Iface(t), testGroup, port, time.Second)
	if err != nil || len(entries) != 10 {
		t.Errorf("CLI: got %d entries, want 10: %v", len(entries), err)
	}
	late := startNode(t, "late", port, false, time.Minute)
	waitFor(t, "bootstrap missed divergent registries", func() bool { return len(late.Reg.List()) == 10 })
}

func TestBootstrapRequiresThreeOrigins(t *testing.T) {
	const port = 15532
	fakeResponses(t, port, 0, 0)
	n := startNode(t, "late", port, false, time.Minute)
	waitFor(t, "missing unrestricted retry", func() bool { return len(n.Reg.Find("other")) == 1 })
}

func TestReserveRetryBudgetAndHonorAge(t *testing.T) {
	const port = 15533
	fakeResponses(t, port, 140*time.Millisecond, 110*time.Millisecond)
	entries, err := RequestSnapshot(testnet.Iface(t), testGroup, port, 400*time.Millisecond)
	if err != nil || len(entries) != 2 || entries[0].Hostname != "fresh" || entries[1].Hostname != "other" {
		t.Fatalf("expected fresh and other only: %v %v", entries, err)
	}
	if left := time.Until(entries[0].ExpiresAt); left > 2*time.Second || left <= 0 {
		t.Fatalf("fresh expires in %v", left)
	}
}

func fakeResponses(t *testing.T, port int, first, second time.Duration) {
	t.Helper()
	conn, err := netutil.ListenGroup(testnet.Iface(t), &net.UDPAddr{IP: net.ParseIP(testGroup), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		buf := make([]byte, 9000)
		for {
			nr, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			m, err := decode(buf[:nr])
			if err != nil || m.Type != TypeSnapshotRequest {
				continue
			}
			name := "fresh"
			if m.MaxReplies == 0 {
				name = "other"
				time.Sleep(second)
			} else {
				time.Sleep(first)
			}
			e := registry.Entry{Hostname: name, Origin: name, Seq: 1, AgeMs: 88000}
			expired := registry.Entry{Hostname: "expired", Origin: "gone", Seq: 1, AgeMs: 90000}
			answer := Message{Type: TypeSnapshot, Origin: name, Chunks: 1, Entries: []registry.Entry{e, expired}}
			_ = sendUnicastBatch(m.ReplyAddr, []Message{answer, answer, answer})
		}
	}()
}

func TestDigestIncludesVersionsNotAge(t *testing.T) {
	e := registry.Entry{Hostname: "host", Origin: "a", Seq: 1, StartedAt: time.Now()}
	digest := func() string { return registryDigest([]registry.Entry{e}) }
	first := digest()
	e.AgeMs = 123
	e.ExpiresAt = time.Now()
	if digest() != first {
		t.Fatal("receiver clock changed digest")
	}
	e.Seq++
	if digest() == first {
		t.Fatal("missed seq change")
	}
	e.Seq--
	e.StartedAt = e.StartedAt.Add(time.Second)
	if digest() == first {
		t.Fatal("missed restart")
	}
}

func TestOnlyUnrepresentedDigestNeedsFollowup(t *testing.T) {
	round := newSnapshotRound()
	for _, o := range []string{"a", "b", "c"} {
		round.observe(Message{Type: TypeSnapshot, Origin: o, Chunks: 1, Digest: "same"})
	}
	round.observe(Message{Type: TypeSummary, Origin: "d", Digest: "same"})
	if retry, _ := round.retry(); retry {
		t.Fatal("identical registries requested again")
	}
	round.observe(Message{Type: TypeSummary, Origin: "e", Digest: "different"})
	if retry, skip := round.retry(); !retry || skip != "same" {
		t.Fatalf("retry=%v skip=%q", retry, skip)
	}
	round.observe(Message{Type: TypeSnapshot, Origin: "e", Digest: "different", Chunks: 2})
	if retry, _ := round.retry(); !retry {
		t.Fatal("partial response counted")
	}
	round.observe(Message{Type: TypeSnapshot, Origin: "e", Digest: "different", Chunks: 2, Chunk: 1})
	if retry, _ := round.retry(); retry {
		t.Fatal("all versions represented")
	}
}

func TestRetryExcludesAllDeliveredVersions(t *testing.T) {
	r := newSnapshotRound()
	for _, d := range []string{"a", "b", "c"} {
		r.observe(Message{Type: TypeSnapshot, Origin: d, Digest: d, Chunks: 1})
	}
	r.observe(Message{Type: TypeSummary, Origin: "d", Digest: "d"})
	if retry, skip := r.retry(); !retry || skip != "a,b,c" {
		t.Fatalf("retry=%v skip=%q", retry, skip)
	}
}

func TestDigestSnapshotPacketBudget(t *testing.T) {
	e := registry.Entry{Hostname: "a", Origin: "b", Seq: 1}
	b, _ := json.Marshal(e)
	e.Hostname = strings.Repeat("a", (maxPacket-130)/2-len(b)+1)
	for _, entries := range splitEntries([]registry.Entry{e, e}) {
		b, _ := json.Marshal(Message{Type: TypeSnapshot, Origin: strings.Repeat("a", 16), Entries: entries, Digest: registryDigest(entries), Chunk: 10000, Chunks: 10001})
		if len(b) > maxPacket {
			t.Fatalf("digest made packet too large: %d", len(b))
		}
	}
}
