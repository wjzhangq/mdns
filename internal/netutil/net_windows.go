//go:build windows

package netutil

import (
	"context"
	"net"
	"syscall"
)

// ListenReuseUDP binds 0.0.0.0:port with SO_REUSEADDR so multiple processes
// on the same host can share the mDNS port.
func ListenReuseUDP(port int) (*net.UDPConn, error) {
	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var cerr error
			if err := c.Control(func(fd uintptr) {
				cerr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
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

// SetMulticastInterface selects the outgoing interface.
func SetMulticastInterface(conn *net.UDPConn, iface *net.Interface) error {
	if iface == nil {
		return nil
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	if err := raw.Control(func(fd uintptr) {
		// 0.x.x.x means interface index x. Unlike an address, the index stays
		// valid when DHCP hands out a new address.
		i := iface.Index
		addr := [4]byte{0, byte(i >> 16), byte(i >> 8), byte(i)}
		serr = syscall.Setsockopt(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, &addr[0], 4)
	}); err != nil {
		return err
	}
	return serr
}

// ListenGroup joins the multicast group addr on iface. The socket also receives
// unicast sent to the port.
func ListenGroup(iface *net.Interface, addr *net.UDPAddr) (*net.UDPConn, error) {
	conn, err := net.ListenMulticastUDP("udp4", iface, addr)
	if err != nil {
		return nil, err
	}
	// ListenMulticastUDP turns IP_MULTICAST_LOOP off. Winsock applies that to
	// receiving, so without this no process hears others on the same host.
	raw, err := conn.SyscallConn()
	if err == nil {
		var serr error
		err = raw.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
		})
		if err == nil {
			err = serr
		}
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// ListenGroupOnly is ListenGroup: Windows cannot bind a socket to a group
// address, so unlike on Unix it also receives unicast.
func ListenGroupOnly(iface *net.Interface, addr *net.UDPAddr) (*net.UDPConn, error) {
	return ListenGroup(iface, addr)
}

// RejoinGroup restores the membership of a socket from ListenGroup if iface
// lost it, for example by going away and coming back. A socket that is still a
// member is left alone.
func RejoinGroup(conn *net.UDPConn, iface *net.Interface, group net.IP) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return
	}
	mreq := &syscall.IPMreq{Multiaddr: [4]byte(group.To4())}
	if v4 := InterfaceIPv4(iface); v4 != nil {
		mreq.Interface = [4]byte(v4)
	}
	// The usual result is an error saying that the socket is already a member.
	_ = raw.Control(func(fd uintptr) {
		_ = syscall.SetsockoptIPMreq(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, mreq)
	})
}
