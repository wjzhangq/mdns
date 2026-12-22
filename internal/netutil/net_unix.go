//go:build darwin || linux

package netutil

import (
	"context"
	"net"
	"syscall"
)

// ListenReuseUDP binds 0.0.0.0:port with address reuse so multiple processes
// on the same host can share the mDNS port.
func ListenReuseUDP(port int) (*net.UDPConn, error) {
	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var cerr error
			if err := c.Control(func(fd uintptr) {
				if e := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); e != nil {
					cerr = e
					return
				}
				cerr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1)
			}); err != nil {
				return err
			}
			return cerr
		},
	}
	pc, err := lc.ListenPacket(context.Background(), "udp4", "0.0.0.0:"+itoa(port))
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}

// SetMulticastInterface selects the outgoing interface and enables loopback.
func SetMulticastInterface(conn *net.UDPConn, ip net.IP) error {
	v4 := ip.To4()
	if v4 == nil {
		return nil
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var addr [4]byte
	copy(addr[:], v4)
	var serr error
	if err := raw.Control(func(fd uintptr) {
		if e := syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, addr); e != nil {
			serr = e
			return
		}
		serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
	}); err != nil {
		return err
	}
	return serr
}
