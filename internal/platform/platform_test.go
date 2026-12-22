package platform

import "testing"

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
