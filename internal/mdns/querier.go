package mdns

import (
	"fmt"
	"net"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
)

// Query sends a single mDNS question on iface and collects matching answers
// until timeout elapses.
func Query(iface *net.Interface, group string, port int, name string, qtype uint16, timeout time.Duration) ([]Record, error) {
	gaddr := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	conn, send, err := openSocket(iface, port, gaddr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer send.Close()
	msg := &Message{Questions: []Question{{Name: cleanName(name), Type: qtype, Class: ClassIN}}}
	pkt, err := msg.Marshal()
	if err != nil {
		return nil, err
	}
	if _, err := send.WriteToUDP(pkt, gaddr); err != nil {
		return nil, fmt.Errorf("send query: %w", err)
	}
	return collect(conn, timeout, func(r Record) bool {
		return r.Name == cleanName(name) && (qtype == TypeANY || r.Type == qtype)
	})
}

// Browse queries the registration service and returns all records gathered
// within timeout (PTR, SRV, TXT, A, AAAA).
func Browse(iface *net.Interface, group string, port int, timeout time.Duration) ([]Record, error) {
	gaddr := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	conn, send, err := openSocket(iface, port, gaddr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer send.Close()
	msg := &Message{Questions: []Question{{Name: ServiceType, Type: TypePTR, Class: ClassIN}}}
	pkt, err := msg.Marshal()
	if err != nil {
		return nil, err
	}
	if _, err := send.WriteToUDP(pkt, gaddr); err != nil {
		return nil, fmt.Errorf("send browse: %w", err)
	}
	return collect(conn, timeout, func(Record) bool { return true })
}

func openSocket(iface *net.Interface, port int, gaddr *net.UDPAddr) (*net.UDPConn, *net.UDPConn, error) {
	recv, err := net.ListenMulticastUDP("udp4", iface, gaddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen multicast: %w", err)
	}
	send, err := netutil.ListenReuseUDP(port)
	if err != nil {
		recv.Close()
		return nil, nil, fmt.Errorf("open send socket: %w", err)
	}
	if err := netutil.SetMulticastInterface(send, netutil.InterfaceIPv4(iface)); err != nil {
		send.Close()
		recv.Close()
		return nil, nil, fmt.Errorf("select multicast interface: %w", err)
	}
	return recv, send, nil
}

func collect(conn *net.UDPConn, timeout time.Duration, match func(Record) bool) ([]Record, error) {
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 9000)
	var out []Record
	seen := map[string]bool{}
	for {
		conn.SetReadDeadline(deadline)
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return out, nil
			}
			return out, err
		}
		m, err := Unmarshal(buf[:n])
		if err != nil || m.Flags&flagResponse == 0 {
			continue
		}
		for _, r := range m.Answers {
			if !match(r) {
				continue
			}
			key := fmt.Sprintf("%s|%d|%x", r.Name, r.Type, r.Data)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, r)
		}
	}
}

// ResolveA resolves <host>.local to IPs using a direct mDNS A query,
// independent of the OS resolver configuration.
func ResolveA(iface *net.Interface, group string, port int, host string, timeout time.Duration) ([]net.IP, error) {
	fqdn := host
	if !hasLocalSuffix(fqdn) {
		fqdn = host + ".local"
	}
	recs, err := Query(iface, group, port, fqdn, TypeA, timeout)
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	for _, r := range recs {
		if ip := ParseIP(r); ip != nil {
			ips = append(ips, ip)
		}
	}
	return ips, nil
}

func hasLocalSuffix(name string) bool {
	const s = ".local"
	return len(name) > len(s) && name[len(name)-len(s):] == s
}
