package ports

import (
	"net"
	"testing"
	"time"
)

func TestProbeStates(t *testing.T) {
	// External-facing listener (all interfaces): open.
	l, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	ips := []net.IP{net.ParseIP("127.0.0.2")} // placeholder; loopback is skipped
	if st := Probe(port, ips, 100*time.Millisecond); st.State != "closed" {
		t.Fatalf("loopback-only address must not count as open: %+v", st)
	}
	if st := Probe(port, []net.IP{net.ParseIP("127.0.0.1")}, 100*time.Millisecond); st.State != "closed" {
		t.Fatalf("127.0.0.1 must be ignored: %+v", st)
	}

	// Loopback-only listener: closed for external addresses.
	l2, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	p2 := uint16(l2.Addr().(*net.TCPAddr).Port)
	if st := Probe(p2, []net.IP{net.ParseIP("192.0.2.10")}, 50*time.Millisecond); st.State != "closed" {
		t.Fatalf("loopback-only listener must be closed: %+v", st)
	}
}

func TestProbeExternalOpen(t *testing.T) {
	ip := externalIP()
	if ip == nil {
		t.Skip("no external IPv4 address")
	}
	l, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := uint16(l.Addr().(*net.TCPAddr).Port)
	st := Probe(port, []net.IP{ip}, 500*time.Millisecond)
	if st.State != "open" {
		t.Fatalf("expected open on %v:%d, got %+v", ip, port, st)
	}
	if st.CheckedAt.IsZero() {
		t.Fatal("CheckedAt not set")
	}

	// Closed port: pick a listener, close it, then probe.
	l3, _ := net.Listen("tcp4", "0.0.0.0:0")
	p3 := uint16(l3.Addr().(*net.TCPAddr).Port)
	l3.Close()
	if st := Probe(p3, []net.IP{ip}, 200*time.Millisecond); st.State != "closed" {
		t.Fatalf("expected closed, got %+v", st)
	}
}

func externalIP() net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ni := range ifaces {
		if ni.Flags&net.FlagUp == 0 || ni.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ni.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			return ipn.IP.To4()
		}
	}
	return nil
}

func TestProbeAllPreservesOrder(t *testing.T) {
	ip := externalIP()
	if ip == nil {
		t.Skip("no external IPv4 address")
	}
	l, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	openPort := uint16(l.Addr().(*net.TCPAddr).Port)
	lc, _ := net.Listen("tcp4", "0.0.0.0:0")
	closedPort := uint16(lc.Addr().(*net.TCPAddr).Port)
	lc.Close()

	out := ProbeAll([]uint16{openPort, closedPort}, []net.IP{ip}, 300*time.Millisecond)
	if len(out) != 2 {
		t.Fatalf("got %d results", len(out))
	}
	if out[0].Port != openPort || out[0].State != "open" {
		t.Fatalf("first result = %+v", out[0])
	}
	if out[1].Port != closedPort || out[1].State != "closed" {
		t.Fatalf("second result = %+v", out[1])
	}
}
