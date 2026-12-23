package sync

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
	"github.com/wjzhangq/mdns/internal/registry"
)

const (
	TypeAnnounce        = "announce"
	TypeSnapshotRequest = "snapshot_request"
	TypeSnapshot        = "snapshot"
	TypeBye             = "bye"
)

const maxPacket = 1200

type chunkProgress struct {
	chunks int
	got    map[int]bool
}

// Message is the wire format of the peer sync channel.
type Message struct {
	Type      string           `json:"type"`
	Origin    string           `json:"origin,omitempty"`
	Seq       uint64           `json:"seq,omitempty"`
	Entries   []registry.Entry `json:"entries,omitempty"`
	Removed   []string         `json:"removed,omitempty"` // origins to remove
	ReplyAddr string           `json:"reply_addr,omitempty"`
	Chunk     int              `json:"chunk,omitempty"`
	Chunks    int              `json:"chunks,omitempty"`
}

// Transport is a multicast socket dedicated to the sync channel.
type Transport struct {
	conn  *net.UDPConn
	send  *net.UDPConn
	group *net.UDPAddr
}

func NewTransport(iface *net.Interface, group string, port int) (*Transport, error) {
	gaddr := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	conn, err := net.ListenMulticastUDP("udp4", iface, gaddr)
	if err != nil {
		return nil, fmt.Errorf("sync listen on %s: %w", iface.Name, err)
	}
	send, err := net.ListenUDP("udp4", nil)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("sync send socket: %w", err)
	}
	if err := netutil.SetMulticastInterface(send, netutil.InterfaceIPv4(iface)); err != nil {
		send.Close()
		conn.Close()
		return nil, fmt.Errorf("select multicast interface %s: %w", iface.Name, err)
	}
	return &Transport{conn: conn, send: send, group: gaddr}, nil
}

func (t *Transport) SendMulticast(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = t.send.WriteToUDP(b, t.group)
	return err
}

func (t *Transport) Group() *net.UDPAddr { return t.group }

func (t *Transport) Conn() *net.UDPConn { return t.conn }

func (t *Transport) Close() {
	t.conn.Close()
	t.send.Close()
}

// SendUnicast sends one message to addr using a temporary socket.
func SendUnicast(addr string, m Message) error {
	return sendUnicastBatch(addr, []Message{m})
}

// sendUnicastBatch sends all messages to addr over a single socket.
func sendUnicastBatch(addr string, msgs []Message) error {
	ua, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return err
	}
	c, err := net.DialUDP("udp4", nil, ua)
	if err != nil {
		return err
	}
	defer c.Close()
	for _, m := range msgs {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := c.Write(b); err != nil {
			return err
		}
	}
	return nil
}

// validReplyAddr ensures snapshot replies only go back to the host that sent
// the request, preventing an arbitrary ReplyAddr from being used for UDP
// reflection/amplification on the LAN.
func validReplyAddr(replyAddr string, srcIP net.IP) bool {
	if replyAddr == "" || srcIP == nil {
		return false
	}
	host, _, err := net.SplitHostPort(replyAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		if s4 := srcIP.To4(); s4 != nil {
			return v4.Equal(s4)
		}
	}
	return ip.Equal(srcIP)
}

// Decode parses a sync channel message from wire bytes.
func Decode(data []byte) (Message, error) { return decode(data) }

func decode(data []byte) (Message, error) {
	var m Message
	if err := json.Unmarshal(data, &m); err != nil {
		return m, err
	}
	if m.Type == "" {
		return m, errors.New("missing type")
	}
	return m, nil
}

// splitEntries divides entries so each chunk's JSON stays under maxPacket.
func splitEntries(entries []registry.Entry) [][]registry.Entry {
	var chunks [][]registry.Entry
	var cur []registry.Entry
	size := 128
	for _, e := range entries {
		b, _ := json.Marshal(e)
		if len(cur) > 0 && size+len(b)+1 > maxPacket {
			chunks = append(chunks, cur)
			cur = nil
			size = 128
		}
		cur = append(cur, e)
		size += len(b) + 1
	}
	if len(cur) > 0 || len(chunks) == 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

// RequestSnapshot asks all peers on the link for their aggregated registry and
// merges the replies. It does not require a local daemon.
func RequestSnapshot(iface *net.Interface, group string, port int, timeout time.Duration) ([]registry.Entry, error) {
	return RequestSnapshotWithPeers(iface, group, port, nil, timeout)
}

// RequestSnapshotWithPeers is RequestSnapshot plus a unicast request to each
// peer ("host" or "host:port", default port = port), for nodes on other
// subnets. With a nil iface only the peers are asked.
func RequestSnapshotWithPeers(iface *net.Interface, group string, port int, peers []string, timeout time.Duration) ([]registry.Entry, error) {
	replyConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, err
	}
	defer replyConn.Close()

	var linkErr error
	if iface != nil {
		linkErr = sendLinkRequest(iface, group, port, replyConn)
		if linkErr != nil && len(peers) == 0 {
			return nil, linkErr
		}
	}
	pending := map[string]bool{}
	var peerErrs []string
	for _, p := range peers {
		addr, err := PeerAddr(p, port)
		if err != nil {
			peerErrs = append(peerErrs, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		pkt, err := snapshotRequestTo(replyConn, addr)
		if err == nil {
			_, err = replyConn.WriteToUDP(pkt, addr)
		}
		if err != nil {
			peerErrs = append(peerErrs, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		pending[addr.IP.String()] = true
	}
	if len(pending) == 0 && (iface == nil || linkErr != nil) {
		return nil, fmt.Errorf("snapshot request failed: link: %v; peers: %v", linkErr, peerErrs)
	}

	merged := map[string]registry.Entry{}
	claims := map[string]map[string]registry.Claim{}
	progress := map[string]*chunkProgress{}
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 9000)
	for {
		replyConn.SetReadDeadline(deadline)
		n, src, err := replyConn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				break
			}
			return nil, err
		}
		m, err := decode(buf[:n])
		if err != nil || m.Type != TypeSnapshot {
			continue
		}
		now := time.Now()
		for _, e := range m.Entries {
			addClaims(claims, e, now)
			cur, ok := merged[e.Hostname]
			var newer bool
			switch {
			case !ok:
				newer = true
			case cur.Origin == e.Origin:
				newer = registry.SameOriginNewer(e, cur)
			default:
				newer = e.Seq > cur.Seq || (e.Seq == cur.Seq && e.Origin > cur.Origin)
			}
			if newer {
				e.ExpiresAt = now.Add(90 * time.Second)
				merged[e.Hostname] = e
			}
		}
		// Any responder holds the aggregated registry, so once one has
		// delivered all of its chunks (and every asked peer has answered)
		// only wait a short grace window for other responders instead of
		// blocking for the full timeout.
		if pr := progress[m.Origin]; m.Chunks > 0 {
			if pr == nil || pr.chunks != m.Chunks {
				pr = &chunkProgress{chunks: m.Chunks, got: map[int]bool{}}
				progress[m.Origin] = pr
			}
			pr.got[m.Chunk] = true
			if len(pr.got) >= pr.chunks {
				delete(pending, src.IP.String())
				if len(pending) == 0 {
					if t := now.Add(200 * time.Millisecond); t.Before(deadline) {
						deadline = t
					}
				}
			}
		}
	}
	out := make([]registry.Entry, 0, len(merged))
	for _, e := range merged {
		out = append(out, withClaims(e, claims[e.Hostname]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out, nil
}

// addClaims records the origins that claim e's hostname, including the claims
// a responder already reported in its own conflict annotation.
func addClaims(claims map[string]map[string]registry.Claim, e registry.Entry, now time.Time) {
	byOrigin := claims[e.Hostname]
	if byOrigin == nil {
		byOrigin = map[string]registry.Claim{}
		claims[e.Hostname] = byOrigin
	}
	if _, ok := byOrigin[e.Origin]; !ok {
		byOrigin[e.Origin] = registry.Claim{Origin: e.Origin, IPs: e.IPs, Seq: e.Seq, SeenAt: now}
	}
	if e.Conflict != nil {
		for _, cl := range e.Conflict.Claims {
			if _, ok := byOrigin[cl.Origin]; !ok {
				byOrigin[cl.Origin] = cl
			}
		}
	}
}

// withClaims marks e as a duplicate when responders disagree on its owner.
func withClaims(e registry.Entry, byOrigin map[string]registry.Claim) registry.Entry {
	if len(byOrigin) < 2 {
		return e
	}
	c := &registry.Conflict{Reason: registry.ConflictDuplicate}
	for _, cl := range byOrigin {
		c.Claims = append(c.Claims, cl)
	}
	sort.Slice(c.Claims, func(i, j int) bool { return c.Claims[i].Origin < c.Claims[j].Origin })
	e.Conflict = c
	return e
}

func sendLinkRequest(iface *net.Interface, group string, port int, replyConn *net.UDPConn) error {
	tr, err := NewTransport(iface, group, port)
	if err != nil {
		return err
	}
	defer tr.Close()
	replyAddr := localReplyAddr(iface, replyConn.LocalAddr().(*net.UDPAddr).Port)
	if err := tr.SendMulticast(Message{Type: TypeSnapshotRequest, ReplyAddr: replyAddr}); err != nil {
		return fmt.Errorf("send snapshot request: %w", err)
	}
	return nil
}

func localReplyAddr(iface *net.Interface, port int) string {
	// Use the same IPv4 the multicast send socket binds to, so receivers can
	// verify that reply_addr belongs to the request source address.
	if ip := netutil.InterfaceIPv4(iface); ip != nil {
		return net.JoinHostPort(ip.String(), fmt.Sprint(port))
	}
	return ""
}
