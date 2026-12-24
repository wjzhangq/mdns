//go:build linux

package netutil

import (
	"net"
	"syscall"
)

const soReusePort = 0x0F

// setMulticastIf selects iface by index. Selecting by address would also pin
// that address as the source of every later packet, so sends would fail once
// the interface gets a new address.
func setMulticastIf(fd int, iface *net.Interface) error {
	return syscall.SetsockoptIPMreqn(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, &syscall.IPMreqn{Ifindex: int32(iface.Index)})
}
