package platform

import (
	"net"
	"os"
	"syscall"
	"testing"
)

func TestNameIsVirtual(t *testing.T) {
	for _, n := range []string{"docker0", "br-1234", "vethabc", "lo0", "utun3", "tailscale0"} {
		if ok, _ := nameIsVirtual(n); !ok {
			t.Errorf("%s should be virtual", n)
		}
	}
	for _, n := range []string{"en0", "eth0", "wlan0", "Ethernet", "Wi-Fi"} {
		if ok, why := nameIsVirtual(n); ok {
			t.Errorf("%s should not be virtual (%s)", n, why)
		}
	}
}

func TestNarrowIPs(t *testing.T) {
	ifaces := []Iface{
		{Net: net.Interface{Name: "en0"}, IPs: []net.IP{net.ParseIP("192.168.1.10"), net.ParseIP("192.168.1.11")}},
		{Net: net.Interface{Name: "en1"}, IPs: []net.IP{net.ParseIP("10.0.0.5")}},
	}
	got, err := narrowIPs(ifaces, []net.IP{net.ParseIP("192.168.1.11")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Net.Name != "en0" || len(got[0].IPs) != 1 || !got[0].IPs[0].Equal(net.ParseIP("192.168.1.11")) {
		t.Fatalf("narrowed = %+v", got)
	}
	if _, err := narrowIPs(ifaces, []net.IP{net.ParseIP("192.0.2.1")}); err == nil {
		t.Fatal("expected error for missing address")
	}
}

func TestSendErrorHint(t *testing.T) {
	blocked := &net.OpError{Op: "write", Err: os.NewSyscallError("sendto", syscall.EHOSTUNREACH)}
	if sendErrorHint("darwin", blocked) == "" {
		t.Error("no hint for a blocked send on macOS")
	}
	if h := sendErrorHint("linux", blocked); h != "" {
		t.Errorf("hint on Linux: %q", h)
	}
	if h := sendErrorHint("darwin", syscall.ENETDOWN); h != "" {
		t.Errorf("hint for another error: %q", h)
	}
}
