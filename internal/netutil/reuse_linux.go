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

// setGroupReuse matches the options net.ListenMulticastUDP uses, which every
// other socket on the port must share.
func setGroupReuse(fd int) error {
	return syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
}

func joinGroup(fd int, iface *net.Interface, group [4]byte) error {
	return syscall.SetsockoptIPMreqn(fd, syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, &syscall.IPMreqn{Multiaddr: group, Ifindex: int32(iface.Index)})
}
