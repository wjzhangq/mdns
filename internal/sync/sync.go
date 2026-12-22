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
	_ = netutil.SetMulticastInterface(send, netutil.InterfaceIPv4(iface))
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
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ua, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return err
	}
	c, err := net.DialUDP("udp4", nil, ua)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write(b)
	return err
}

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
	tr, err := NewTransport(iface, group, port)
	if err != nil {
		return nil, err
	}
	defer tr.Close()

	replyConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, err
	}
	defer replyConn.Close()
	replyAddr := localReplyAddr(iface, replyConn.LocalAddr().(*net.UDPAddr).Port)
	req := Message{Type: TypeSnapshotRequest, ReplyAddr: replyAddr}
	if err := tr.SendMulticast(req); err != nil {
		return nil, fmt.Errorf("send snapshot request: %w", err)
	}

	merged := map[string]registry.Entry{}
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 9000)
	for {
		replyConn.SetReadDeadline(deadline)
		n, _, err := replyConn.ReadFromUDP(buf)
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
			cur, ok := merged[e.Hostname]
			if !ok || e.Seq > cur.Seq || (e.Seq == cur.Seq && e.Origin > cur.Origin) {
				e.ExpiresAt = now.Add(90 * time.Second)
				merged[e.Hostname] = e
			}
		}
	}
	out := make([]registry.Entry, 0, len(merged))
	for _, e := range merged {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out, nil
}

func localReplyAddr(iface *net.Interface, port int) string {
	addrs, err := iface.Addrs()
	if err == nil {
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLoopback() || ipn.IP.To4() == nil {
				continue
			}
			if ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			return net.JoinHostPort(ipn.IP.String(), fmt.Sprint(port))
		}
	}
	return net.JoinHostPort("127.0.0.1", fmt.Sprint(port))
}
