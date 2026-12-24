// Package testnet gives tests an interface to use, or a private network.
package testnet

import (
	"net"
	"testing"
)

// Iface returns an interface that can multicast, or skips the test.
func Iface(t *testing.T) *net.Interface {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, ni := range ifaces {
		if ni.Flags&net.FlagUp == 0 || ni.Flags&net.FlagLoopback != 0 || ni.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, _ := ni.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() && !ipn.IP.IsLinkLocalUnicast() {
				return &ni
			}
		}
	}
	t.Skip("no multicast interface available")
	return nil
}
