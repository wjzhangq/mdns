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
