package sync

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
	"github.com/wjzhangq/mdns/internal/registry"
)

const (
	TypeAnnounce        = "announce"
	TypeSnapshotRequest = "snapshot_request"
	TypeSnapshot        = "snapshot"
	TypeSummary         = "snapshot_summary"
	TypeBye             = "bye"
)

// maxPacket fits the 1280-byte MTU of Tailscale and similar tunnels.
const maxPacket = 1232

type chunkProgress struct {
	chunks int
	digest string
	got    map[int]bool
}

// trackChunk records one snapshot packet and reports whether its responder has
// now delivered every chunk.
func trackChunk(progress map[string]*chunkProgress, m Message) bool {
	if m.Origin == "" || m.Chunks <= 0 || m.Chunk < 0 || m.Chunk >= m.Chunks {
		return false
	}
	pr := progress[m.Origin]
	if pr == nil || pr.chunks != m.Chunks || pr.digest != m.Digest {
		pr = &chunkProgress{chunks: m.Chunks, digest: m.Digest, got: map[int]bool{}}
		progress[m.Origin] = pr
	}
	pr.got[m.Chunk] = true
	return len(pr.got) >= pr.chunks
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
	// MaxReplies asks only this many nodes on the link to answer a snapshot
	// request. Without it, and in older versions, every node answers.
	MaxReplies int    `json:"max_replies,omitempty"`
	Summaries  bool   `json:"summaries,omitempty"`
	Digest     string `json:"digest,omitempty"`
	SkipDigest string `json:"skip_digest,omitempty"`
}

// Transport is a multicast socket dedicated to the sync channel on one
// interface.
type Transport struct {
	iface *net.Interface
	conn  *net.UDPConn
	send  *net.UDPConn
	group *net.UDPAddr
	nets  []*net.IPNet // subnets of iface when it was opened

	closed    chan struct{}
	closeOnce sync.Once
}

// NewTransport opens the transport of a service node, which also receives
// unicast snapshot requests and announces on the sync port.
func NewTransport(iface *net.Interface, group string, port int) (*Transport, error) {
	gaddr := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	conn, err := netutil.ListenGroup(iface, gaddr)
	return newTransport(iface, gaddr, conn, err)
}

// NewPassiveTransport opens a transport that only hears multicast. Processes
// that never answer requests must use it, so they do not take unicast requests
// away from a service node on the same host.
func NewPassiveTransport(iface *net.Interface, group string, port int) (*Transport, error) {
	gaddr := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	conn, err := netutil.ListenGroupOnly(iface, gaddr)
	return newTransport(iface, gaddr, conn, err)
}

func newTransport(iface *net.Interface, gaddr *net.UDPAddr, conn *net.UDPConn, err error) (*Transport, error) {
	if err != nil {
		return nil, fmt.Errorf("sync listen on %s: %w", iface.Name, err)
	}
	send, err := newSender(iface)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &Transport{iface: iface, conn: conn, send: send, group: gaddr, nets: subnets(iface), closed: make(chan struct{})}, nil
}

func subnets(iface *net.Interface) []*net.IPNet {
	var out []*net.IPNet
	addrs, _ := iface.Addrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
			out = append(out, n)
		}
	}
	return out
}

// newSender opens a socket whose multicasts leave through iface.
func newSender(iface *net.Interface) (*net.UDPConn, error) {
	send, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, fmt.Errorf("sync send socket: %w", err)
	}
	if err := netutil.SetMulticastInterface(send, iface); err != nil {
		send.Close()
		return nil, fmt.Errorf("select multicast interface %s: %w", iface.Name, err)
	}
	return send, nil
}

// marshal encodes m as JSON and gzips it when that saves enough bytes to pay
// for the CPU. Small messages stay plain so decoders without gzip support and
// packet captures remain readable.
func marshal(m Message) ([]byte, error) {
	plain, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(plain) < gzipMinSize {
		return plain, nil
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return plain, nil
	}
	if _, err := zw.Write(plain); err != nil {
		zw.Close()
		return plain, nil
	}
	if err := zw.Close(); err != nil {
		return plain, nil
	}
	packed := buf.Bytes()
	if len(packed) >= len(plain) {
		return plain, nil
	}
	return packed, nil
}

// gzipMinSize is the smallest JSON payload worth compressing. Below this the
// gzip header and deflate overhead usually cost more than they save.
const gzipMinSize = 256

func isGzip(b []byte) bool {
	return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b
}

func (t *Transport) SendMulticast(m Message) error {
	b, err := marshal(m)
	if err != nil {
		return err
	}
	return t.sendRaw(b)
}

func (t *Transport) sendRaw(b []byte) error {
	_, err := t.send.WriteToUDP(b, t.group)
	return err
}

func (t *Transport) Conn() *net.UDPConn { return t.conn }

// Close may be called more than once.
func (t *Transport) Close() {
	t.closeOnce.Do(func() {
		close(t.closed)
		t.conn.Close()
		t.send.Close()
	})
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
		b, err := marshal(m)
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

// Decode parses a sync channel message from wire bytes, transparently
// decompressing gzip payloads.
func Decode(data []byte) (Message, error) { return decode(data) }

func decode(data []byte) (Message, error) {
	var m Message
	raw := data
	if isGzip(data) {
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return m, fmt.Errorf("gzip reader: %w", err)
		}
		raw, err = io.ReadAll(io.LimitReader(zr, 1<<20))
		zr.Close()
		if err != nil {
			return m, fmt.Errorf("gzip decode: %w", err)
		}
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	if m.Type == "" {
		return m, errors.New("missing type")
	}
	return m, nil
}

// splitEntries targets maxPacket of uncompressed JSON. gzip may shrink the
// wire payload further, so this bound stays conservative and every chunk fits
// even when compression is unavailable.
func splitEntries(entries []registry.Entry) [][]registry.Entry {
	var chunks [][]registry.Entry
	var cur []registry.Entry
	const envelope = 160
	size := envelope
	for _, e := range entries {
		e.ExpiresAt = time.Time{} // receivers compute their own
		b, _ := json.Marshal(e)
		if len(cur) > 0 && size+len(b)+1 > maxPacket {
			chunks = append(chunks, cur)
			cur = nil
			size = envelope
		}
		cur = append(cur, e)
		size += len(b) + 1
	}
	if len(cur) > 0 || len(chunks) == 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

// Limit full replies on a converged link and reconcile divergent registries.
const (
	fewReplies    = 3
	repliesWithin = 300 * time.Millisecond // wait for the first complete reply
	replyGrace    = 200 * time.Millisecond // wait for the others after it
)

// RequestSnapshot returns the merged registry of the nodes on the link of
// iface. It does not require a local daemon.
func RequestSnapshot(iface *net.Interface, group string, port int, timeout time.Duration) ([]registry.Entry, error) {
	return RequestSnapshotWithPeers(iface, group, port, nil, timeout)
}

// PeerStatus reports whether one --peer answered a snapshot request.
type PeerStatus struct {
	Peer     string
	Answered bool
	Err      string
}

// SnapshotDiagnostics explains how a snapshot request was served.
type SnapshotDiagnostics struct {
	LinkErr error
	Peers   []PeerStatus
}

// RequestSnapshotWithPeers is RequestSnapshot plus a unicast request to each
// peer ("host" or "host:port", default port = port), for nodes on other
// subnets. With a nil iface only the peers are asked.
func RequestSnapshotWithPeers(iface *net.Interface, group string, port int, peers []string, timeout time.Duration) ([]registry.Entry, error) {
	entries, _, err := RequestSnapshotWithPeersReport(iface, group, port, peers, timeout)
	return entries, err
}

// RequestSnapshotWithPeersReport is RequestSnapshotWithPeers with per-peer
// diagnostics for the doctor command.
func RequestSnapshotWithPeersReport(iface *net.Interface, group string, port int, peers []string, timeout time.Duration) ([]registry.Entry, SnapshotDiagnostics, error) {
	var diag SnapshotDiagnostics
	replyConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, diag, err
	}
	defer replyConn.Close()

	var link *Transport
	var linkErr error
	if iface != nil {
		link, linkErr = newLinkRequester(iface, group, port)
		if linkErr == nil {
			defer link.send.Close()
			linkErr = link.askRegistry("", replyConn, fewReplies, "")
		}
		if linkErr != nil {
			if len(peers) == 0 {
				diag.LinkErr = linkErr
				return nil, diag, linkErr
			}
			link = nil
		}
	}
	diag.LinkErr = linkErr
	pending := map[string]bool{}
	peerIPs := map[string]bool{}
	peerByIP := map[string][]int{}
	var peerErrs []string
	for _, p := range peers {
		idx := len(diag.Peers)
		diag.Peers = append(diag.Peers, PeerStatus{Peer: p})
		addr, err := PeerAddr(p, port)
		if err != nil {
			diag.Peers[idx].Err = err.Error()
			peerErrs = append(peerErrs, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		pkt, err := snapshotRequestTo(replyConn, addr)
		if err == nil {
			_, err = replyConn.WriteToUDP(pkt, addr)
		}
		if err != nil {
			diag.Peers[idx].Err = err.Error()
			peerErrs = append(peerErrs, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		ip := addr.IP.String()
		pending[ip] = true
		peerIPs[ip] = true
		peerByIP[ip] = append(peerByIP[ip], idx)
	}
	if len(pending) == 0 && link == nil {
		return nil, diag, fmt.Errorf("snapshot request failed: link: %v; peers: %v", linkErr, peerErrs)
	}

	merged := map[string]registry.Entry{}
	claims := map[string]map[string]registry.Claim{}
	round := newSnapshotRound()
	peerProgress := map[string]*chunkProgress{}
	linkSettled := link == nil

	// Leave time to ask everyone when the timeout is short.
	within, grace := min(repliesWithin, timeout/2), min(replyGrace, timeout/2)
	end := time.Now().Add(timeout)
	deadline := end
	linkDeadline := time.Now().Add(within) // for the limited request
	var notBefore time.Time                // time the second request needs
	buf := make([]byte, 9000)
	for {
		wait := deadline
		if !linkSettled {
			wait = earlier(wait, linkDeadline)
		}
		replyConn.SetReadDeadline(wait)
		n, src, err := replyConn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
				return nil, diag, err
			}
			// Reserve a second round for insufficient replies or missing versions.
			now := time.Now()
			if !linkSettled && now.Before(end) {
				linkSettled = true
				retry, skip := round.retry()
				if !retry {
					if now.Before(deadline) {
						continue
					}
					break
				}
				_ = link.askRegistry("", replyConn, 0, skip)
				notBefore = earlier(end, now.Add(within))
				if deadline = end; len(round.complete) > 0 && len(pending) == 0 {
					deadline = notBefore
				}
				continue
			}
			if now.Before(deadline) {
				continue
			}
			break
		}
		m, err := decode(buf[:n])
		if err != nil || (m.Type != TypeSnapshot && m.Type != TypeSummary) {
			continue
		}
		now := time.Now()
		// Direct peer requests do not ask for digests. A peer can also be on-link.
		fromPeer := peerIPs[src.IP.String()] && m.Digest == ""
		if m.Type == TypeSnapshot {
			mergeSnapshot(merged, claims, m.Entries, now)
		}
		complete := false
		if fromPeer {
			complete = trackChunk(peerProgress, m)
		} else {
			first := len(round.complete) == 0
			complete = round.observe(m)
			if first && complete {
				linkDeadline = earlier(linkDeadline, now.Add(grace))
			}
		}
		if complete {
			if fromPeer {
				ip := src.IP.String()
				delete(pending, ip)
				for _, i := range peerByIP[ip] {
					diag.Peers[i].Answered = true
				}
			}
			if len(pending) == 0 {
				t := now.Add(grace)
				if t.Before(notBefore) {
					t = notBefore
				}
				deadline = earlier(deadline, t)
			}
		}
	}
	out := make([]registry.Entry, 0, len(merged))
	now := time.Now()
	for _, e := range merged {
		if !e.ExpiresAt.After(now) {
			continue
		}
		e.AgeMs = max(0, (e.TTL(clientTTL) - e.ExpiresAt.Sub(now)).Milliseconds())
		out = append(out, withClaims(e, claims[e.Hostname]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out, diag, nil
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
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

// newLinkRequester returns a transport that can only send.
func newLinkRequester(iface *net.Interface, group string, port int) (*Transport, error) {
	send, err := newSender(iface)
	if err != nil {
		return nil, err
	}
	return &Transport{iface: iface, send: send, group: &net.UDPAddr{IP: net.ParseIP(group), Port: port}}, nil
}

// requestSnapshot asks maxReplies nodes on the link, or every node when it is
// 0, to reply to replyConn. A node passes its own origin so that it does not
// answer itself.
func (t *Transport) requestSnapshot(origin string, replyConn *net.UDPConn, maxReplies int) error {
	replyAddr := localReplyAddr(t.iface, replyConn.LocalAddr().(*net.UDPAddr).Port)
	return t.SendMulticast(Message{Type: TypeSnapshotRequest, Origin: origin, ReplyAddr: replyAddr, MaxReplies: maxReplies})
}

func (t *Transport) askRegistry(origin string, replyConn *net.UDPConn, limit int, skip string) error {
	replyAddr := localReplyAddr(t.iface, replyConn.LocalAddr().(*net.UDPAddr).Port)
	return t.SendMulticast(Message{Type: TypeSnapshotRequest, Origin: origin, ReplyAddr: replyAddr, MaxReplies: limit, Summaries: limit > 0, SkipDigest: skip})
}

func localReplyAddr(iface *net.Interface, port int) string {
	// Use the source IPv4 of packets multicast on iface, so receivers can
	// verify that reply_addr belongs to the request source address.
	if ip := netutil.InterfaceIPv4(iface); ip != nil {
		return net.JoinHostPort(ip.String(), fmt.Sprint(port))
	}
	return ""
}
