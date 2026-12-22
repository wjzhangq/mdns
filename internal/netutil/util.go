package netutil

import (
	"net"
	"strconv"
)

func itoa(i int) string { return strconv.Itoa(i) }

// InterfaceIPv4 returns the first IPv4 address of iface, or nil.
func InterfaceIPv4(iface *net.Interface) net.IP {
	if iface == nil {
		return nil
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if v4 := ipn.IP.To4(); v4 != nil && !v4.IsLoopback() {
				return v4
			}
		}
	}
	return nil
}
