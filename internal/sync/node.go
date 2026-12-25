package sync

import (
	"crypto/sha256"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
	"github.com/wjzhangq/mdns/internal/registry"
)

// NodeConfig wires a Node.
type NodeConfig struct {
	Origin   string
	Registry *registry.Registry
	Group    string
	Port     int
	Respond  bool // service mode answers snapshot requests; consumer mode never does
	Interval time.Duration
	TTL      time.Duration
}

// Node runs the peer sync state machine for one daemon instance, on any number
// of interfaces.
type Node struct {
	Origin   string
	Reg      *registry.Registry
	group    string
	port     int
	respond  bool
	interval time.Duration
	ttl      time.Duration

	mu     sync.Mutex
	links  map[linkKey]*Transport
	local  registry.Entry
	seq    uint64
	closed bool

	onLink   map[string]map[string]bool // origin -> subnets it announced from
	starting int                        // links whose hosts are still being fetched

	lastReq   Message // last answered snapshot request
	lastReqAt time.Time

	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
	senders sync.WaitGroup // announce goroutines; drained before bye
	readers sync.WaitGroup // goroutines receiving from any socket

	peerConn *net.UDPConn
	peers    []string
}

// linkKey identifies a link. A re-plugged adapter gets a new index and its old
// sockets are dead. A new address usually means another network, whose hosts
// have to be fetched again.
type linkKey struct {
	index int
	addrs string
}

func keyOf(iface net.Interface) linkKey {
	key := linkKey{index: iface.Index}
	addrs, _ := iface.Addrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
			key.addrs += ipn.String() + " "
		}
	}
	return key
}

// NewNode starts the sync loop. It hears and sends nothing until SetInterfaces
// or StartPeers is called.
func NewNode(cfg NodeConfig) *Node {
	n := &Node{
		Origin:   cfg.Origin,
		Reg:      cfg.Registry,
		group:    cfg.Group,
		port:     cfg.Port,
		respond:  cfg.Respond,
		interval: cfg.Interval,
		ttl:      cfg.TTL,
		links:    map[linkKey]*Transport{},
		onLink:   map[string]map[string]bool{},
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	go n.loop()
	if n.respond {
		n.senders.Add(1)
		go func() {
			defer n.senders.Done()
			n.announceLoop()
		}()
	}
	return n
}

// SetInterfaces makes the node sync on exactly these interfaces. Interfaces it
// already uses stay open, with their group membership renewed; each new one is asked for the hosts known there.
// When some cannot be opened the others are still used, and calling it again
// retries the failed ones.
func (n *Node) SetInterfaces(ifaces []net.Interface) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return nil
	}
	keep := map[linkKey]bool{}
	var errs []error
	for i := range ifaces {
		key := keyOf(ifaces[i])
		keep[key] = true
		if tr := n.links[key]; tr != nil {
			netutil.RejoinGroup(tr.conn, &ifaces[i], tr.group.IP)
			continue
		}
		open := NewPassiveTransport
		if n.respond {
			open = NewTransport
		}
		tr, err := open(&ifaces[i], n.group, n.port)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		n.links[key] = tr
		n.starting++
		n.readers.Add(2)
		go func() {
			defer n.readers.Done()
			n.readLoop(tr)
		}()
		go func() {
			defer n.readers.Done()
			n.bootstrap(tr)
			n.mu.Lock()
			n.starting--
			n.mu.Unlock()
		}()
	}
	for key, tr := range n.links {
		if !keep[key] {
			tr.Close()
			delete(n.links, key)
		}
	}
	return errors.Join(errs...)
}

// Linked reports whether any interface is in use.
func (n *Node) Linked() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.links) > 0
}

// SetLocal updates the node's own entry and announces it immediately.
func (n *Node) SetLocal(e registry.Entry, now time.Time) registry.Entry {
	n.mu.Lock()
	renamedFrom := ""
	if n.local.Hostname != e.Hostname {
		renamedFrom = n.local.Hostname
	}
	e.Origin = n.Origin
	if n.ttl >= registry.MinTTL {
		e.TTLMs = n.ttl.Milliseconds()
	}
	e.Seq = n.seq + 1
	n.seq = e.Seq
	e.UpdatedAt = now.UTC().Truncate(time.Second)
	// Announce the same addresses the registry stores. The caller's copy keeps
	// every interface address so the daemon can still tell a real change from
	// this strip.
	announced := e.Clone()
	announced.IPs = registry.IPv4Only(e.IPs)
	shortenTimes(&announced)
	n.local = announced
	burst := n.respond && !n.closed
	if burst {
		n.senders.Add(1)
	}
	// Registry updates stay under n.mu so that refreshAndAnnounce cannot put
	// the previous name back.
	if renamedFrom != "" {
		n.Reg.Remove(n.Origin, renamedFrom)
	}
	n.Reg.Apply(announced, now)
	n.mu.Unlock()
	if burst {
		go func() {
			defer n.senders.Done()
			n.announceBurst()
		}()
	}
	return e
}

// Close sends goodbye and stops the node.
func (n *Node) Close() {
	n.once.Do(func() {
		n.mu.Lock()
		n.closed = true
		n.mu.Unlock()
		close(n.stop)
		// A late announce after bye would re-add the entry on receivers.
		n.senders.Wait()
		if n.respond {
			n.mu.Lock()
			e := n.local
			n.mu.Unlock()
			if e.Hostname != "" {
				n.send(Message{Type: TypeBye, Origin: n.Origin})
			}
		}
		n.mu.Lock()
		if n.peerConn != nil {
			n.peerConn.Close()
		}
		for _, tr := range n.links {
			tr.Close()
		}
		n.mu.Unlock()
		n.readers.Wait()
		<-n.done
	})
}

// send multicasts m on every link and pushes it to configured peers.
func (n *Node) send(m Message) {
	n.mu.Lock()
	links := make([]*Transport, 0, len(n.links))
	for _, tr := range n.links {
		links = append(links, tr)
	}
	n.mu.Unlock()
	for _, tr := range links {
		_ = tr.SendMulticast(m)
	}
	n.sendPeers(m)
}

func (n *Node) announceLoop() {
	t := time.NewTicker(n.interval)
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-t.C:
			n.refreshAndAnnounce()
		}
	}
}

func (n *Node) refreshAndAnnounce() {
	n.mu.Lock()
	e := n.local
	if e.Hostname == "" {
		n.mu.Unlock()
		return
	}
	now := time.Now()
	if !n.Reg.Refresh(n.Origin, now) {
		n.Reg.Apply(e, now)
	}
	n.mu.Unlock()
	n.send(Message{Type: TypeAnnounce, Origin: n.Origin, Seq: e.Seq, Entries: []registry.Entry{e}})
}

func (n *Node) announceBurst() {
	for _, d := range []time.Duration{0, 200 * time.Millisecond, 500 * time.Millisecond} {
		select {
		case <-n.stop:
			return
		case <-time.After(d):
		}
		select {
		case <-n.stop:
			return
		default:
		}
		// Read the entry each time: it may have been renamed during the burst.
		n.mu.Lock()
		e := n.local
		n.mu.Unlock()
		if e.Hostname == "" {
			return
		}
		n.send(Message{Type: TypeAnnounce, Origin: n.Origin, Seq: e.Seq, Entries: []registry.Entry{e}})
	}
}

// bootstrap fetches the registry other nodes on the link already hold, so a
// node that just started does not have to wait for their next periodic
// announce. It gives up when nobody answers: there is nothing to learn then.
func (n *Node) bootstrap(tr *Transport) {
	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return
	}
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-n.stop:
		case <-tr.closed:
		case <-finished:
		}
		conn.Close()
	}()
	skip := ""
	buf := make([]byte, 9000)
	for i, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
		maxReplies := 0
		if i == 0 {
			maxReplies = fewReplies
		}
		_ = tr.askRegistry(n.Origin, conn, maxReplies, skip)
		skip = ""
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		round := newSnapshotRound()
		for {
			nr, src, err := conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			m, err := decode(buf[:nr])
			if err != nil || (m.Type != TypeSnapshot && m.Type != TypeSummary) || m.Origin == n.Origin {
				continue
			}
			n.handle(m, src.IP)
			round.observe(m)
		}
		select {
		case <-n.stop:
			return
		case <-tr.closed:
			return
		default:
		}
		if i == 0 {
			retry, exclude := round.retry()
			if !retry {
				return
			}
			skip = exclude
		} else if len(round.complete) > 0 {
			return
		}
	}
}

func (n *Node) loop() {
	defer close(n.done)
	// Entries carry their own TTL, which may be shorter than this node's.
	expire := time.NewTicker(min(n.ttl/3, 5*time.Second))
	defer expire.Stop()
	for {
		select {
		case <-n.stop:
			return
		case <-expire.C:
			n.Reg.Expire(time.Now())
			n.forgetOffline()
		}
	}
}

func (n *Node) readLoop(tr *Transport) {
	buf := make([]byte, 9000)
	for {
		nr, src, err := tr.Conn().ReadFromUDP(buf)
		if err != nil {
			select {
			case <-tr.closed:
				return
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		m, err := decode(buf[:nr])
		if err != nil {
			continue
		}
		n.handle(m, src.IP)
	}
}

func (n *Node) applyRemote(e registry.Entry, now time.Time) {
	if !n.Reg.Apply(e, now) {
		n.Reg.Touch(e, now)
	}
}

func (n *Node) handle(m Message, srcIP net.IP) {
	now := time.Now()
	switch m.Type {
	case TypeAnnounce:
		if m.Origin == n.Origin {
			return
		}
		n.noteOnLink(m.Origin, srcIP)
		for _, e := range m.Entries {
			if e.Origin != m.Origin || e.Origin == n.Origin {
				continue
			}
			n.applyRemote(e, now)
		}
	case TypeSnapshot:
		if m.Origin == n.Origin {
			return
		}
		for _, e := range m.Entries {
			if e.Origin == n.Origin {
				continue
			}
			n.applyRemote(e, now)
		}
	case TypeBye:
		if m.Origin != n.Origin {
			n.Reg.RemoveOrigin(m.Origin)
		}
	case TypeSnapshotRequest:
		if !n.respond || m.Origin == n.Origin || !validReplyAddr(m.ReplyAddr, srcIP) || n.repeatedRequest(m, now) {
			return
		}
		entries := n.Reg.List()
		digest := ""
		if m.Summaries || m.SkipDigest != "" {
			digest = registryDigest(entries)
			if slices.Contains(strings.Split(m.SkipDigest, ","), digest) {
				return
			}
		}
		if !n.chosen(m, srcIP, entries) {
			if m.Summaries {
				_ = sendUnicastBatch(m.ReplyAddr, []Message{{Type: TypeSummary, Origin: n.Origin, Digest: digest}})
			}
			return
		}
		chunks := splitEntries(entries)
		msgs := make([]Message, 0, len(chunks))
		for i, c := range chunks {
			msgs = append(msgs, Message{
				Type:    TypeSnapshot,
				Origin:  n.Origin,
				Entries: c,
				Digest:  digest,
				Chunk:   i,
				Chunks:  len(chunks),
			})
		}
		_ = sendUnicastBatch(m.ReplyAddr, msgs)
	}
}

// repeatedRequest reports whether a request was just answered. Linux delivers
// a multicast packet to every socket on the port whatever interface the socket
// joined on, so a node with several links sees each request several times.
func (n *Node) repeatedRequest(m Message, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if m.ReplyAddr == n.lastReq.ReplyAddr && m.MaxReplies == n.lastReq.MaxReplies &&
		m.SkipDigest == n.lastReq.SkipDigest && m.Summaries == n.lastReq.Summaries &&
		now.Sub(n.lastReqAt) < 100*time.Millisecond {
		return true
	}
	n.lastReq, n.lastReqAt = m, now
	return false
}

// subnetLocked returns the subnet of the link ip is on, or "" when it is on
// none.
func (n *Node) subnetLocked(ip net.IP) string {
	for _, tr := range n.links {
		for _, ipn := range tr.nets {
			if ipn.Contains(ip) {
				return ipn.IP.Mask(ipn.Mask).String()
			}
		}
	}
	return ""
}

// noteOnLink remembers where origin announces itself. Peers on other subnets
// announce too, but cannot hear requests multicast on the link.
func (n *Node) noteOnLink(origin string, srcIP net.IP) {
	n.mu.Lock()
	defer n.mu.Unlock()
	subnet := n.subnetLocked(srcIP)
	if subnet == "" {
		return
	}
	if n.onLink[origin] == nil {
		n.onLink[origin] = map[string]bool{}
	}
	n.onLink[origin][subnet] = true
}

func (n *Node) forgetOffline() {
	alive := map[string]bool{}
	for _, e := range n.Reg.List() {
		alive[e.Origin] = true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for origin := range n.onLink {
		if !alive[origin] {
			delete(n.onLink, origin)
		}
	}
}

// chosen reports whether this node is among the m.MaxReplies nodes that answer
// m. Nodes decide alone by ranking the origins they know on the requester's
// link. One that knows too few answers needlessly; when the chosen ones are
// gone, the requester asks everyone.
func (n *Node) chosen(m Message, srcIP net.IP, entries []registry.Entry) bool {
	if m.MaxReplies <= 0 {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.starting > 0 {
		// The requester would take a partial registry for a full one. Without
		// enough replies it asks everyone.
		return false
	}
	subnet := n.subnetLocked(srcIP)
	if subnet == "" {
		return true
	}
	own := replyRank(m.ReplyAddr, n.Origin)
	before := map[string]bool{}
	for _, e := range entries {
		if e.Origin != n.Origin && e.Origin != m.Origin && n.onLink[e.Origin][subnet] && replyRank(m.ReplyAddr, e.Origin) < own {
			before[e.Origin] = true
		}
	}
	return len(before) < m.MaxReplies
}

// replyRank orders origins differently for every request, to spread the load.
func replyRank(replyAddr, origin string) string {
	sum := sha256.Sum256([]byte(replyAddr + "|" + origin))
	return string(sum[:])
}

// shortenTimes drops precision nobody needs from e; nanoseconds make up a good
// part of a packet. The start time stays finer because it tells two quick
// restarts apart.
func shortenTimes(e *registry.Entry) {
	e.StartedAt = e.StartedAt.UTC().Truncate(time.Millisecond)
	for i := range e.Services {
		svc := &e.Services[i]
		svc.CheckedAt = svc.CheckedAt.UTC().Truncate(time.Second)
		svc.ChangedAt = svc.ChangedAt.UTC().Truncate(time.Second)
	}
}
