package sync

import (
	"errors"
	"net"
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

	lastReq   string // reply address of the last answered snapshot request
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
		n.readers.Add(2)
		go func() {
			defer n.readers.Done()
			n.readLoop(tr)
		}()
		go func() {
			defer n.readers.Done()
			n.bootstrap(tr)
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
	e.UpdatedAt = now
	// Announce the same addresses the registry stores. The caller's copy keeps
	// every interface address so the daemon can still tell a real change from
	// this strip.
	announced := e
	announced.IPs = registry.IPv4Only(e.IPs)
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
	buf := make([]byte, 9000)
	for _, wait := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
		_ = tr.requestSnapshot(n.Origin, conn)
		_ = conn.SetReadDeadline(time.Now().Add(wait))
		progress := map[string]*chunkProgress{}
		complete := false
		for {
			nr, src, err := conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			m, err := decode(buf[:nr])
			if err != nil || m.Type != TypeSnapshot || m.Origin == n.Origin {
				continue
			}
			n.handle(m, src.IP)
			complete = trackChunk(progress, m) || complete
		}
		select {
		case <-n.stop:
			return
		case <-tr.closed:
			return
		default:
		}
		if complete {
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
		if !n.respond || m.Origin == n.Origin || !validReplyAddr(m.ReplyAddr, srcIP) || n.repeatedRequest(m.ReplyAddr, now) {
			return
		}
		entries := n.Reg.List()
		chunks := splitEntries(entries)
		msgs := make([]Message, 0, len(chunks))
		for i, c := range chunks {
			msgs = append(msgs, Message{
				Type:    TypeSnapshot,
				Origin:  n.Origin,
				Entries: c,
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
func (n *Node) repeatedRequest(replyAddr string, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if replyAddr == n.lastReq && now.Sub(n.lastReqAt) < 100*time.Millisecond {
		return true
	}
	n.lastReq, n.lastReqAt = replyAddr, now
	return false
}
