package netutil

import (
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/testnet"
)

// TestMulticastSurvivesAddressChange replaces the address of an interface
// after the send socket was set up. It re-runs itself in a private network
// namespace, so it needs no root and never touches the host's addresses.
func TestMulticastSurvivesAddressChange(t *testing.T) {
	if !testnet.InNamespace(t) {
		return
	}
	ip := func(args ...string) { testnet.IP(t, args...) }
	ip("addr", "add", "192.0.2.1/24", "dev", "lo")
	ip("link", "set", "lo", "up")
	iface, err := net.InterfaceByName("lo")
	if err != nil {
		t.Fatal(err)
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 15470}
	recv, err := net.ListenMulticastUDP("udp4", iface, group)
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	send, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer send.Close()
	if err := SetMulticastInterface(send, iface); err != nil {
		t.Fatal(err)
	}

	expectSource := func(want string) {
		t.Helper()
		if _, err := send.WriteToUDP([]byte("x"), group); err != nil {
			t.Fatalf("send with address %s: %v", want, err)
		}
		_ = recv.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, src, err := recv.ReadFromUDP(make([]byte, 16))
		if err != nil {
			t.Fatalf("receive from %s: %v", want, err)
		}
		if src.IP.String() != want {
			t.Fatalf("source = %s, want %s", src.IP, want)
		}
	}
	expectSource("192.0.2.1")
	ip("addr", "del", "192.0.2.1/24", "dev", "lo")
	ip("addr", "add", "198.51.100.1/24", "dev", "lo")
	expectSource("198.51.100.1")
}
