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

// TestGroupSocketHearsOnlyItsInterface checks that a socket joined on one
// interface does not also read group traffic arriving on another.
func TestGroupSocketHearsOnlyItsInterface(t *testing.T) {
	if !testnet.InNamespace(t) {
		return
	}
	testnet.IP(t, "link", "set", "lo", "up")
	a := testnet.AddLink(t, "ta", "192.0.2.1/24")
	b := testnet.AddLink(t, "tb", "198.51.100.1/24")
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 15472}
	for name, listen := range map[string]func(*net.Interface, *net.UDPAddr) (*net.UDPConn, error){
		"ListenGroup": ListenGroup, "ListenGroupOnly": ListenGroupOnly,
	} {
		t.Run(name, func(t *testing.T) {
			recv, err := listen(&a, group)
			if err != nil {
				t.Fatal(err)
			}
			defer recv.Close()
			// As in the daemon, another socket is a member on the other link.
			other, err := listen(&b, group)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			sendOn := func(iface *net.Interface, payload string) {
				t.Helper()
				send, err := net.ListenUDP("udp4", nil)
				if err != nil {
					t.Fatal(err)
				}
				defer send.Close()
				if err := SetMulticastInterface(send, iface); err != nil {
					t.Fatal(err)
				}
				if _, err := send.WriteToUDP([]byte(payload), group); err != nil {
					t.Fatal(err)
				}
			}
			sendOn(&b, "other")
			sendOn(&a, "own")
			buf := make([]byte, 16)
			for {
				_ = recv.SetReadDeadline(time.Now().Add(2 * time.Second))
				n, _, err := recv.ReadFromUDP(buf)
				if err != nil {
					t.Fatalf("own interface not heard: %v", err)
				}
				switch string(buf[:n]) {
				case "other":
					t.Fatal("heard a packet that arrived on another interface")
				case "own":
					return
				}
			}
		})
	}
}
