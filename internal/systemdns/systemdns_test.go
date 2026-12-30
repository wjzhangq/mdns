package systemdns

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/mdns"
)

var loopback = netip.MustParseAddr("127.0.0.1")

func query(id uint16, name string, typ uint16) []byte {
	b := binary.BigEndian.AppendUint16(nil, id)
	b = append(b, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0)
	for _, l := range strings.Split(name, ".") {
		b = append(append(b, byte(len(l))), l...)
	}
	b = append(b, 0)
	b = binary.BigEndian.AppendUint16(b, typ)
	return binary.BigEndian.AppendUint16(b, mdns.ClassIN)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func writeResolv(t *testing.T, servers ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "resolv.conf")
	var b strings.Builder
	for _, s := range servers {
		b.WriteString("nameserver " + s + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func testConfig(t *testing.T) Config {
	return Config{
		Lookup: func(host string) ([]net.IP, bool) {
			switch host {
			case "dev-01":
				return []net.IP{net.IPv4(192, 168, 1, 20), net.IPv4(10, 0, 0, 2)}, true
			case "no-ip":
				return nil, true
			case "many":
				ips := make([]net.IP, 60)
				for i := range ips {
					ips[i] = net.IPv4(10, 1, 0, byte(i+1))
				}
				return ips, true
			}
			return nil, false
		},
		port:       freePort(t),
		resolvConf: writeResolv(t),
		bridgeAddr: func() (netip.Addr, error) { return loopback, nil },
		subnets:    func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")} },
	}
}

func startServer(t *testing.T, cfg Config) (*Server, string) {
	t.Helper()
	s := Start(cfg)
	t.Cleanup(s.Close)
	for i := 0; i < 100; i++ {
		if addr, _ := s.Status(); addr != "" {
			return s, addr
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, msg := s.Status()
	t.Fatalf("server did not start: %s", msg)
	return nil, ""
}

func ask(t *testing.T, network, addr string, q []byte, timeout time.Duration) ([]byte, error) {
	t.Helper()
	c, err := net.Dial(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	if network == "tcp" {
		if err := writeTCP(c, q); err != nil {
			return nil, err
		}
		return readTCP(c)
	}
	if _, err := c.Write(q); err != nil {
		return nil, err
	}
	buf := make([]byte, 65535)
	n, err := c.Read(buf)
	return buf[:n], err
}

func answers(t *testing.T, resp []byte) []string {
	t.Helper()
	m, err := mdns.Unmarshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range m.Answers {
		out = append(out, mdns.ParseIP(r).String())
	}
	return out
}

func TestLocalAnswers(t *testing.T) {
	_, addr := startServer(t, testConfig(t))
	cases := []struct {
		name  string
		typ   uint16
		rcode byte
		want  string
	}{
		{"dev-01.local", mdns.TypeA, rcodeSuccess, "192.168.1.20 10.0.0.2"},
		{"DEV-01.Local", mdns.TypeA, rcodeSuccess, "192.168.1.20 10.0.0.2"},
		{"dev-01.local", mdns.TypeAAAA, rcodeSuccess, ""},
		{"no-ip.local", mdns.TypeA, rcodeSuccess, ""},
		{"printer.local", mdns.TypeA, rcodeNXDomain, ""},
		{"local", 6, rcodeNXDomain, ""},
	}
	for _, network := range []string{"udp", "tcp"} {
		for _, c := range cases {
			q := query(7, c.name, c.typ)
			resp, err := ask(t, network, addr, q, time.Second)
			if err != nil {
				t.Errorf("%s %s/%d: %v", network, c.name, c.typ, err)
				continue
			}
			if got := strings.Join(answers(t, resp), " "); resp[3]&0x0f != c.rcode || got != c.want {
				t.Errorf("%s %s/%d: rcode=%d answers=%q", network, c.name, c.typ, resp[3]&0x0f, got)
			}
			if !bytes.Equal(resp[:2], q[:2]) || !bytes.Equal(resp[headerLen:len(q)], q[headerLen:]) {
				t.Errorf("%s %s: ID or question not echoed", network, c.name)
			}
		}
	}
}

func TestLargeAnswerTruncatesOnUDPOnly(t *testing.T) {
	_, addr := startServer(t, testConfig(t))
	udp, err := ask(t, "udp", addr, query(1, "many.local", mdns.TypeA), time.Second)
	if err != nil || len(udp) > maxUDP || udp[2]&0x02 == 0 {
		t.Fatalf("udp: err=%v len=%d", err, len(udp))
	}
	tcp, err := ask(t, "tcp", addr, query(1, "many.local", mdns.TypeA), time.Second)
	if err != nil || tcp[2]&0x02 != 0 || len(answers(t, tcp)) != 60 {
		t.Fatalf("tcp: err=%v len=%d", err, len(tcp))
	}
}

func TestMalformedQueries(t *testing.T) {
	s := &Server{cfg: testConfig(t)}
	valid := query(1, "dev-01.local", mdns.TypeA)
	response := append([]byte(nil), valid...)
	response[2] |= 0x80
	for name, in := range map[string][]byte{"empty": nil, "short": valid[:5], "response": response} {
		if reply, fwd := s.answer(in, false); reply != nil || fwd {
			t.Errorf("%s: should be dropped", name)
		}
	}
	for i := headerLen; i < len(valid); i++ {
		reply, fwd := s.answer(valid[:i], false)
		if fwd || len(reply) != headerLen || reply[3]&0x0f != rcodeFormErr {
			t.Errorf("truncated at %d: reply=%v forward=%v", i, reply, fwd)
		}
	}
	update := append([]byte(nil), valid...)
	update[2] |= 5 << 3
	if reply, _ := s.answer(update, false); reply[3]&0x0f != rcodeNotImp {
		t.Errorf("update opcode: rcode=%d", reply[3]&0x0f)
	}
}

func TestRejectsOtherSources(t *testing.T) {
	cfg := testConfig(t)
	cfg.subnets = func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("172.17.0.1/16")} }
	_, addr := startServer(t, cfg)
	for _, network := range []string{"udp", "tcp"} {
		if resp, err := ask(t, network, addr, query(1, "dev-01.local", mdns.TypeA), 200*time.Millisecond); err == nil {
			t.Errorf("%s: answered a source outside the container subnets: %v", network, resp)
		}
	}
}

func TestNewSubnetServedWithoutWaitingForPoll(t *testing.T) {
	cfg := testConfig(t)
	var added atomic.Bool
	cfg.subnets = func() []netip.Prefix {
		if added.Load() {
			return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
		}
		return nil
	}
	_, addr := startServer(t, cfg)
	time.Sleep(subnetRescan)
	added.Store(true)
	if _, err := ask(t, "udp", addr, query(1, "dev-01.local", mdns.TypeA), 500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
}

func TestFollowsBridge(t *testing.T) {
	cfg := testConfig(t)
	var up atomic.Bool
	cfg.bridgeAddr = func() (netip.Addr, error) {
		if up.Load() {
			return loopback, nil
		}
		return netip.Addr{}, errors.New("no docker0")
	}
	var mu sync.Mutex
	var logs []string
	cfg.Logf = func(f string, a ...any) {
		mu.Lock()
		logs = append(logs, f)
		mu.Unlock()
	}
	s := Start(cfg)
	defer s.Close()
	waitFor := func(want func(listen, msg string) bool) {
		t.Helper()
		for end := time.Now().Add(3 * pollInterval); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if want(s.Status()) {
				return
			}
		}
		listen, msg := s.Status()
		t.Fatalf("status = %q %q", listen, msg)
	}
	waitFor(func(l, m string) bool { return l == "" && m == "no docker0" })
	up.Store(true)
	waitFor(func(l, m string) bool { return l != "" && m == "" })
	up.Store(false)
	waitFor(func(l, m string) bool { return l == "" && m == "no docker0" })
	mu.Lock()
	defer mu.Unlock()
	if len(logs) != 3 {
		t.Fatalf("want one log line per change, got %q", logs)
	}
}

func TestPortInUseIsReported(t *testing.T) {
	cfg := testConfig(t)
	busy, err := net.ListenPacket("udp4", netip.AddrPortFrom(loopback, uint16(cfg.port)).String())
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	s := Start(cfg)
	defer s.Close()
	for i := 0; i < 100; i++ {
		if listen, msg := s.Status(); listen == "" && msg != "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("port conflict not reported")
}

func TestPermissionHint(t *testing.T) {
	want := "permission denied binding port 53; grant once: sudo setcap cap_net_bind_service=+ep /usr/local/bin/mdnsd, or use 'mdnsd service install'"
	if got := permissionHint(53, "/usr/local/bin/mdnsd"); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestPermissionDeniedIsReported(t *testing.T) {
	var logs []string
	cfg := testConfig(t)
	cfg.port, cfg.role = 53, "host"
	cfg.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	s := &Server{cfg: cfg}
	denied := &net.OpError{Op: "listen", Net: "udp4", Err: os.NewSyscallError("bind", syscall.EACCES)}
	s.setState(nil, denied)
	s.setState(nil, denied)
	_, msg := s.Status()
	if want := permissionHint(53, executable()); msg != want {
		t.Fatalf("status error = %q, want %q", msg, want)
	}
	if len(logs) != 1 || logs[0] != "warning: system dns (host): "+msg+"; retrying" {
		t.Fatalf("logs = %q", logs)
	}
}

func TestBridgeLogNamesDockerDNS(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	cfg := testConfig(t)
	cfg.role = "bridge"
	cfg.Logf = func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(f, a...))
	}
	_, addr := startServer(t, cfg)
	mu.Lock()
	defer mu.Unlock()
	want := fmt.Sprintf("system dns (bridge): listening on %s; containers: docker run --dns 127.0.0.1", addr)
	if len(logs) != 1 || logs[0] != want {
		t.Fatalf("logs = %q, want %q", logs, want)
	}
}

// fakeDNS answers every query on ip:port (UDP and TCP) with rcode and one A
// record; rcode 0xff stays silent.
func fakeDNS(t *testing.T, ip string, port int, rcode byte) *atomic.Int32 {
	t.Helper()
	hits := &atomic.Int32{}
	reply := func(q []byte) []byte {
		hits.Add(1)
		qu, err := parseQuestion(q)
		if err != nil || rcode == 0xff {
			return nil
		}
		if rcode != rcodeSuccess {
			return errorReply(q, rcode)
		}
		return buildReply(q, qu, rcode, []net.IP{net.ParseIP(ip)}, true)
	}
	addr := netip.AddrPortFrom(netip.MustParseAddr(ip), uint16(port)).String()
	pc, err := net.ListenPacket("udp4", addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
	}
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close(); ln.Close() })
	go func() {
		buf := make([]byte, 65535)
		for {
			n, src, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if r := reply(buf[:n]); r != nil {
				_, _ = pc.WriteTo(r, src)
			}
		}
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if q, err := readTCP(c); err == nil {
				if r := reply(q); r != nil {
					_ = writeTCP(c, r)
				}
			}
			c.Close()
		}
	}()
	return hits
}

func TestForwarding(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs 127.0.0.0/8 on loopback")
	}
	port := freePort(t)
	good := fakeDNS(t, "127.0.0.2", port, rcodeSuccess)
	fakeDNS(t, "127.0.0.3", port, rcodeServFail)
	fakeDNS(t, "127.0.0.4", port, 0xff)
	fakeDNS(t, "127.0.0.5", port, rcodeNXDomain)

	cases := []struct {
		name    string
		servers []string
		rcode   byte
		want    string
	}{
		{"direct", []string{"127.0.0.2"}, rcodeSuccess, "127.0.0.2"},
		{"servfail moves on", []string{"127.0.0.3", "127.0.0.2"}, rcodeSuccess, "127.0.0.2"},
		{"silence moves on", []string{"127.0.0.4", "127.0.0.2"}, rcodeSuccess, "127.0.0.2"},
		{"unreachable moves on", []string{"127.0.0.6", "127.0.0.2"}, rcodeSuccess, "127.0.0.2"},
		{"nxdomain is final", []string{"127.0.0.5", "127.0.0.2"}, rcodeNXDomain, ""},
		{"all fail", []string{"127.0.0.3"}, rcodeServFail, ""},
		{"never forwards to itself", []string{"127.0.0.1"}, rcodeServFail, ""},
		{"no servers", nil, rcodeServFail, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.upstreamPort = port
			cfg.resolvConf = writeResolv(t, c.servers...)
			_, addr := startServer(t, cfg)
			for _, network := range []string{"udp", "tcp"} {
				q := query(0x1234, "Example.com", mdns.TypeA)
				resp, err := ask(t, network, addr, q, 3*time.Second)
				if err != nil {
					t.Fatalf("%s: %v", network, err)
				}
				if got := strings.Join(answers(t, resp), " "); resp[3]&0x0f != c.rcode || got != c.want {
					t.Errorf("%s: rcode=%d answers=%q", network, resp[3]&0x0f, got)
				}
				if !bytes.Equal(resp[:2], q[:2]) {
					t.Errorf("%s: client ID not restored", network)
				}
			}
		})
	}

	before := good.Load()
	cfg := testConfig(t)
	cfg.upstreamPort = port
	cfg.resolvConf = writeResolv(t, "127.0.0.2")
	_, addr := startServer(t, cfg)
	for _, name := range []string{"printer.local", "a.b.local", "local", "dev-01.local"} {
		if _, err := ask(t, "udp", addr, query(1, name, mdns.TypeAAAA), time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if good.Load() != before {
		t.Error(".local queries leaked to upstream DNS")
	}
}

func TestSilentUpstreamYieldsServfailAndDoesNotBlockLocal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs 127.0.0.0/8 on loopback")
	}
	cfg := testConfig(t)
	cfg.upstreamPort = freePort(t)
	fakeDNS(t, "127.0.0.4", cfg.upstreamPort, 0xff)
	cfg.resolvConf = writeResolv(t, "127.0.0.4")
	_, addr := startServer(t, cfg)
	type result struct {
		resp []byte
		err  error
	}
	slow := make(chan result, 1)
	go func() {
		c, err := net.Dial("udp", addr)
		if err != nil {
			slow <- result{nil, err}
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(4 * time.Second))
		_, _ = c.Write(query(1, "example.com", mdns.TypeA))
		buf := make([]byte, 512)
		n, err := c.Read(buf)
		slow <- result{buf[:n], err}
	}()
	if _, err := ask(t, "udp", addr, query(1, "dev-01.local", mdns.TypeA), 300*time.Millisecond); err != nil {
		t.Fatalf("local answer blocked: %v", err)
	}
	r := <-slow
	if r.err != nil || r.resp[3]&0x0f != rcodeServFail {
		t.Fatalf("want SERVFAIL within Docker's 4s limit, got %v %v", r.resp, r.err)
	}
}

func TestParseResolvConf(t *testing.T) {
	got := parseResolvConf("# comment\nsearch corp\nnameserver 127.0.0.53\nnameserver\tfe80::1%eth0\nnameserver bogus\n#nameserver 9.9.9.9\nnameserver 1.1.1.1 # x\n")
	want := []string{"127.0.0.53", "fe80::1%eth0", "1.1.1.1"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("server %d = %s, want %s", i, got[i], want[i])
		}
	}
}

func TestIsContainerBridge(t *testing.T) {
	root := t.TempDir()
	mk := func(name string, bridge bool, ports ...string) {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if bridge {
			_ = os.MkdirAll(filepath.Join(dir, "bridge"), 0o755)
			_ = os.MkdirAll(filepath.Join(dir, "brif"), 0o755)
		}
		for _, p := range ports {
			_ = os.MkdirAll(filepath.Join(dir, "brif", p), 0o755)
		}
	}
	mk("eth0", false)
	mk("docker0", true)
	mk("br-app", true, "veth12", "veth34")
	mk("br0", true, "veth12", "eth0")
	mk("br1", true, "bond0")
	for name, want := range map[string]bool{"eth0": false, "docker0": true, "br-app": true, "br0": false, "br1": false, "missing": false} {
		if got := isContainerBridge(root, name); got != want {
			t.Errorf("isContainerBridge(%s) = %v", name, got)
		}
	}
}

func TestPinnedUpstream(t *testing.T) {
	path := writeResolv(t, "192.0.2.1")
	cfg := testConfig(t)
	cfg.resolvConf = path
	u := newUpstream(cfg)
	if err := os.WriteFile(path, []byte("nameserver 127.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := u.nameservers(loopback); len(got) != 1 || got[0].String() != "192.0.2.1" {
		t.Fatal(got)
	}
}
func TestHostListener(t *testing.T) {
	s, addr := startServer(t, hostConfig(testConfig(t)))
	if s.sourceAllowed(netip.MustParseAddr("192.0.2.1")) {
		t.Fatal("LAN allowed")
	}
	for _, network := range []string{"tcp", "udp"} {
		r, err := ask(t, network, addr, query(1, "dev-01.local", mdns.TypeA), time.Second)
		if err != nil || len(answers(t, r)) != 2 {
			t.Fatal(err)
		}
	}
}
