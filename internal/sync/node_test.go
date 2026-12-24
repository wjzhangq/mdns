package sync

import (
	"net"
	"runtime"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/testnet"
)

const testGroup = "224.0.0.251"

func startNode(t *testing.T, origin string, port int, respond bool, interval time.Duration) *Node {
	t.Helper()
	n := NewNode(NodeConfig{Origin: origin, Registry: registry.New(3 * interval), Group: testGroup, Port: port, Respond: respond, Interval: interval, TTL: 3 * interval})
	if err := n.SetInterfaces([]net.Interface{*testnet.Iface(t)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Close)
	return n
}

// The announce burst is long over when the late nodes start and the next
// periodic announce is minutes away.
func TestLateNodeLearnsExistingHostsAtOnce(t *testing.T) {
	const port = 15471
	first := startNode(t, "origin-first", port, true, 10*time.Minute)
	first.SetLocal(registry.Entry{Hostname: "dev-first"}, time.Now())
	time.Sleep(900 * time.Millisecond)
	for _, respond := range []bool{false, true} {
		late := startNode(t, "origin-late", port, respond, 10*time.Minute)
		waitFor(t, "late node did not learn the existing host", func() bool { return len(late.Reg.Find("dev-first")) == 1 })
		late.Close()
	}
}

func TestPassiveListenerLeavesUnicastToService(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot bind to a group address")
	}
	const port = 15472
	svc := startNode(t, "origin-svc", port, true, 10*time.Second)
	svc.SetLocal(registry.Entry{Hostname: "dev-svc"}, time.Now())
	passive := startNode(t, "origin-passive", port, false, 10*time.Second)

	entries, err := RequestSnapshotWithPeers(nil, testGroup, port, []string{"127.0.0.1"}, time.Second)
	if err != nil || len(entries) != 1 {
		t.Fatalf("unicast request not answered next to a passive listener: %v %v", entries, err)
	}
	svc.SetLocal(registry.Entry{Hostname: "dev-svc", Domain: "x"}, time.Now())
	waitFor(t, "passive listener missed a multicast announce", func() bool { return len(passive.Reg.Find("x")) == 1 })
}

func TestRenameDropsOldLocalEntry(t *testing.T) {
	n := startNode(t, "origin-rename", 15473, true, 10*time.Second)
	n.SetLocal(registry.Entry{Hostname: "dev", IPs: []net.IP{net.IPv4(192, 0, 2, 1)}}, time.Now())
	n.SetLocal(registry.Entry{Hostname: "dev-2", IPs: []net.IP{net.IPv4(192, 0, 2, 1)}}, time.Now())
	time.Sleep(900 * time.Millisecond) // let the first burst finish too
	if got := n.Reg.List(); len(got) != 1 || got[0].Hostname != "dev-2" {
		t.Fatalf("registry after rename: %+v", got)
	}
}

func TestAnnounceCarriesPublisherTTL(t *testing.T) {
	const port = 15474
	n := startNode(t, "origin-slow", port, true, 3*time.Minute)
	n.SetLocal(registry.Entry{Hostname: "dev-slow"}, time.Now())
	recv := startNode(t, "origin-recv", port, false, 30*time.Second)
	waitFor(t, "entry not received", func() bool { return len(recv.Reg.List()) == 1 })
	if left := time.Until(recv.Reg.List()[0].ExpiresAt); left < 8*time.Minute {
		t.Fatalf("entry expires in %v, want about 9m", left)
	}
}
