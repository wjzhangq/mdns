package daemon

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/registry"
	peersync "github.com/wjzhangq/mdns/internal/sync"
	"github.com/wjzhangq/mdns/internal/testnet"
)

const testGroup = "224.0.0.251"

// fakeNet stands in for the interface scan.
type fakeNet struct {
	mu     sync.Mutex
	ifaces []platform.Iface
	logs   []string
}

func (f *fakeNet) set(ifaces ...platform.Iface) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ifaces = ifaces
}

func (f *fakeNet) scan() ([]platform.Iface, []platform.Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.ifaces) == 0 {
		return nil, nil, errors.New("no network")
	}
	return f.ifaces, nil, nil
}

func (f *fakeNet) logf(format string, a ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, fmt.Sprintf(format, a...))
}

func (f *fakeNet) count(text string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Count(strings.Join(f.logs, "\n"), text)
}

func startRunner(t *testing.T, f *fakeNet, mode config.Mode, mdnsPort, syncPort int) *runner {
	t.Helper()
	d := newRunner(config.Config{
		Mode: mode, Hostname: "dev-test", Group: testGroup, MdnsPort: mdnsPort, SyncPort: syncPort,
		SyncInterval: 200 * time.Millisecond, PortCheck: time.Minute, StateDir: t.TempDir(),
	}, f.logf)
	d.selectIfaces = f.scan
	d.ifaceRetry, d.ifaceRescan = 20*time.Millisecond, 50*time.Millisecond
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- d.run(stop) }()
	t.Cleanup(func() {
		close(stop)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("run did not stop")
		}
	})
	return d
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

func testLinks(t *testing.T) (a, b platform.Iface) {
	testnet.IP(t, "link", "set", "lo", "up")
	return platform.Iface{Net: testnet.AddLink(t, "ta", "192.0.2.1/24"), IPs: []net.IP{net.IPv4(192, 0, 2, 1).To4()}},
		platform.Iface{Net: testnet.AddLink(t, "tb", "198.51.100.1/24"), IPs: []net.IP{net.IPv4(198, 51, 100, 1).To4()}}
}

func TestServeWaitsForNetworkAndFollowsIt(t *testing.T) {
	if !testnet.InNamespace(t) {
		return
	}
	a, b := testLinks(t)
	f := &fakeNet{}
	const mdnsPort, syncPort = 15473, 15474
	startRunner(t, f, config.ModeService, mdnsPort, syncPort)
	time.Sleep(200 * time.Millisecond)
	if n := f.count("waiting for a usable network interface"); n != 1 {
		t.Fatalf("the wait was logged %d times, want 1", n)
	}

	addrs := func(ifc platform.Iface) string {
		es, _ := peersync.RequestSnapshot(&ifc.Net, testGroup, syncPort, 200*time.Millisecond)
		ips, _ := mdns.QueryIPs(&ifc.Net, testGroup, mdnsPort, "dev-test.local", 200*time.Millisecond)
		if len(es) != 1 {
			return ""
		}
		return fmt.Sprint(es[0].IPs, ips)
	}
	f.set(a)
	eventually(t, "served on the first interface", func() bool { return addrs(a) == "[192.0.2.1] [192.0.2.1]" })
	f.set()
	eventually(t, "scan failure logged", func() bool { return f.count("interface rescan failed") == 1 })
	f.set(b)
	eventually(t, "served on the second interface", func() bool { return addrs(b) == "[198.51.100.1] [198.51.100.1]" })
}

// TestServeRunsWhileOneInterfaceFails starts with an interface that cannot be
// opened yet. It must neither stop the other one nor be forgotten.
func TestServeRunsWhileOneInterfaceFails(t *testing.T) {
	if !testnet.InNamespace(t) {
		return
	}
	a, _ := testLinks(t)
	late := platform.Iface{Net: net.Interface{Index: 99, Name: "late"}, IPs: []net.IP{net.IPv4(203, 0, 113, 1).To4()}}
	f := &fakeNet{}
	f.set(late, a)
	const mdnsPort, syncPort = 15477, 15478
	startRunner(t, f, config.ModeService, mdnsPort, syncPort)
	served := func(ifc platform.Iface) func() bool {
		return func() bool {
			es, _ := peersync.RequestSnapshot(&ifc.Net, testGroup, syncPort, 200*time.Millisecond)
			ips, _ := mdns.QueryIPs(&ifc.Net, testGroup, mdnsPort, "dev-test.local", 200*time.Millisecond)
			// Linux hands the query to the responders of both interfaces.
			return len(es) == 1 && slices.ContainsFunc(ips, ifc.IPs[0].Equal)
		}
	}
	eventually(t, "served on the working interface", served(a))
	time.Sleep(200 * time.Millisecond)
	if n := f.count("retrying on the next interface scan"); n != 1 {
		t.Fatalf("the failure was logged %d times, want 1", n)
	}
	if n := f.count("interface set changed"); n != 0 {
		t.Fatalf("records were withdrawn and published again %d times", n)
	}

	testnet.IP(t, "link", "add", "late", "index", "99", "type", "veth", "peer", "name", "latep")
	testnet.IP(t, "addr", "add", "203.0.113.1/24", "dev", "late")
	testnet.IP(t, "link", "set", "latep", "up")
	testnet.IP(t, "link", "set", "late", "up")
	eventually(t, "served on the late interface", served(late))
	eventually(t, "still served on the first one", served(a))
}

func TestConsumeWaitsForNetworkAndFollowsIt(t *testing.T) {
	if !testnet.InNamespace(t) {
		return
	}
	a, b := testLinks(t)
	f := &fakeNet{}
	const mdnsPort, syncPort = 15475, 15476
	remote := peersync.NewNode(peersync.NodeConfig{
		Origin: "remote", Registry: registry.New(time.Minute), Group: testGroup, Port: syncPort,
		Respond: true, Interval: 100 * time.Millisecond, TTL: time.Minute,
	})
	defer remote.Close()
	remote.SetLocal(registry.Entry{Hostname: "remote", IPs: []net.IP{net.IPv4(192, 0, 2, 9).To4()}}, time.Now())
	if err := remote.SetInterfaces([]net.Interface{a.Net, b.Net}); err != nil {
		t.Fatal(err)
	}

	lo, _ := net.InterfaceByName("lo")
	conn, err := net.ListenMulticastUDP("udp4", lo, &net.UDPAddr{IP: net.ParseIP(testGroup), Port: mdnsPort})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The loopback socket only hears groups joined on the link a packet uses.
	for _, ifc := range []platform.Iface{a, b} {
		c, err := net.ListenMulticastUDP("udp4", &ifc.Net, &net.UDPAddr{IP: net.ParseIP(testGroup), Port: mdnsPort})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	queriedFrom := func(want string) func() bool {
		return func() bool {
			_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			_, src, err := conn.ReadFromUDP(make([]byte, 9000))
			return err == nil && src.IP.String() == want
		}
	}

	d := startRunner(t, f, config.ModeConsumer, mdnsPort, syncPort)
	time.Sleep(100 * time.Millisecond)
	f.set(a)
	eventually(t, "remote host learned", func() bool { return len(d.reg.Find("remote")) == 1 })
	eventually(t, "refreshed on the first interface", queriedFrom("192.0.2.1"))
	f.set(b)
	eventually(t, "refreshed on the second interface", queriedFrom("198.51.100.1"))
}
