//go:build darwin

package netutil

import (
	"net"
	"syscall"
)

const soReusePort = 0x0200

func setMulticastIf(fd int, iface *net.Interface) error {
	v4 := InterfaceIPv4(iface)
	if v4 == nil {
		return nil
	}
	return syscall.SetsockoptInet4Addr(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, [4]byte(v4))
}

// setGroupReuse matches the options net.ListenMulticastUDP uses, which every
// other socket on the port must share.
func setGroupReuse(fd int) error {
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		return err
	}
	return syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, soReusePort, 1)
}

func onlyJoinedGroups(int) error { return nil }

func joinGroup(fd int, iface *net.Interface, group [4]byte) error {
	mreq := &syscall.IPMreq{Multiaddr: group}
	if v4 := InterfaceIPv4(iface); v4 != nil {
		mreq.Interface = [4]byte(v4)
	}
	return syscall.SetsockoptIPMreq(fd, syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, mreq)
}
