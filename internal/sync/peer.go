package sync

import (
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"time"
)

// PeerAddr resolves "host" or "host:port" to a UDP address, defaulting to
// defPort. Names are resolved on every call so DNS changes are picked up.
func PeerAddr(s string, defPort int) (*net.UDPAddr, error) {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		host, port = s, strconv.Itoa(defPort)
	}
	return net.ResolveUDPAddr("udp4", net.JoinHostPort(host, port))
}

// localIPFor returns the source IP the OS routes from to reach addr, which is
// what the peer will see and validate reply_addr against.
func localIPFor(addr *net.UDPAddr) (net.IP, error) {
	c, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP, nil
}

// snapshotRequestTo builds a request whose replies come back to conn.
func snapshotRequestTo(conn *net.UDPConn, peer *net.UDPAddr) ([]byte, error) {
	ip, err := localIPFor(peer)
	if err != nil {
		return nil, err
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	return json.Marshal(Message{Type: TypeSnapshotRequest, ReplyAddr: net.JoinHostPort(ip.String(), strconv.Itoa(port))})
}

// StartPeers makes the node exchange registries with peers on other subnets:
// every interval it pulls each peer's aggregated snapshot, and a service node
// also pushes its announcements and bye to them. Pulls go out of a dedicated
// socket so replies are not lost to other processes sharing the sync port.
func (n *Node) StartPeers(peers []string) error {
	if len(peers) == 0 {
		return nil
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero})
	if err != nil {
		return fmt.Errorf("peer socket: %w", err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		conn.Close()
		return nil
	}
	n.peerConn = conn
	n.peers = append([]string(nil), peers...)
	n.readers.Add(2)
	go func() {
		defer n.readers.Done()
		n.peerReadLoop(conn)
	}()
	go func() {
		defer n.readers.Done()
		n.peerPullLoop(conn)
	}()
	return nil
}

func (n *Node) peerReadLoop(conn *net.UDPConn) {
	buf := make([]byte, 9000)
	for {
		nr, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-n.stop:
				return
			default:
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		m, err := decode(buf[:nr])
		if err != nil || m.Type != TypeSnapshot {
			continue
		}
		n.handle(m, src.IP)
	}
}

func (n *Node) peerPullLoop(conn *net.UDPConn) {
	t := time.NewTicker(n.interval)
	defer t.Stop()
	for {
		for _, addr := range n.resolvePeers() {
			pkt, err := snapshotRequestTo(conn, addr)
			if err != nil {
				continue
			}
			_, _ = conn.WriteToUDP(pkt, addr)
		}
		select {
		case <-n.stop:
			return
		case <-t.C:
		}
	}
}

func (n *Node) resolvePeers() []*net.UDPAddr {
	n.mu.Lock()
	peers := n.peers
	n.mu.Unlock()
	out := make([]*net.UDPAddr, 0, len(peers))
	for _, p := range peers {
		if addr, err := PeerAddr(p, n.port); err == nil {
			out = append(out, addr)
		}
	}
	return out
}

// sendPeers pushes m to every peer (best effort).
func (n *Node) sendPeers(m Message) {
	n.mu.Lock()
	conn := n.peerConn
	n.mu.Unlock()
	if conn == nil {
		return
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	for _, addr := range n.resolvePeers() {
		_, _ = conn.WriteToUDP(b, addr)
	}
}
