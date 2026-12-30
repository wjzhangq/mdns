//go:build darwin || linux

package netutil

import (
	"fmt"
	"net"
	"os"
	"syscall"
)

// ListenGroup joins the multicast group addr on iface. The socket also receives
// unicast sent to the port.
func ListenGroup(iface *net.Interface, addr *net.UDPAddr) (*net.UDPConn, error) {
	conn, err := net.ListenMulticastUDP("udp4", iface, addr)
	if err != nil {
		return nil, err
	}
	raw, err := conn.SyscallConn()
	if err == nil {
		var serr error
		err = raw.Control(func(fd uintptr) { serr = onlyJoinedGroups(int(fd)) })
		if err == nil {
			err = serr
		}
	}
	if err != nil {
		conn.Close()
		return nil, os.NewSyscallError("setsockopt", err)
	}
	return conn, nil
}

// RejoinGroup restores the membership of a socket from ListenGroup or
// ListenGroupOnly if iface lost it, for example by going away and coming back.
// A socket that is still a member is left alone.
func RejoinGroup(conn *net.UDPConn, iface *net.Interface, group net.IP) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return
	}
	// The usual result is an error saying that the socket is already a member.
	_ = raw.Control(func(fd uintptr) { _ = joinGroup(int(fd), iface, [4]byte(group.To4())) })
}

// ListenGroupOnly joins the multicast group addr on iface and receives only
// packets sent to that group. net.ListenMulticastUDP binds the wildcard address
// instead, so a second process using it on the same host takes over the unicast
// packets meant for the first one.
func ListenGroupOnly(iface *net.Interface, addr *net.UDPAddr) (*net.UDPConn, error) {
	group := addr.IP.To4()
	if group == nil {
		return nil, fmt.Errorf("group %s is not IPv4", addr.IP)
	}
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, syscall.IPPROTO_UDP)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	// FilePacketConn duplicates the descriptor, so f is always closed here.
	f := os.NewFile(uintptr(fd), "multicast")
	defer f.Close()
	if err := setGroupReuse(fd); err != nil {
		return nil, os.NewSyscallError("setsockopt", err)
	}
	if err := onlyJoinedGroups(fd); err != nil {
		return nil, os.NewSyscallError("setsockopt", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Port: addr.Port, Addr: [4]byte(group)}); err != nil {
		return nil, os.NewSyscallError("bind", err)
	}
	if err := joinGroup(fd, iface, [4]byte(group)); err != nil {
		return nil, os.NewSyscallError("join multicast group", err)
	}
	pc, err := net.FilePacketConn(f)
	if err != nil {
		return nil, err
	}
	return pc.(*net.UDPConn), nil
}
