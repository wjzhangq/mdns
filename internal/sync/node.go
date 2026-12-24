package sync

import (
	"net"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

// Node runs the peer sync state machine for one daemon instance.
type Node struct {
	Origin   string
	Reg      *registry.Registry
	tr       *Transport
	respond  bool // service mode responds to snapshot requests; consumer mode never does
	interval time.Duration
	ttl      time.Duration

	mu     sync.Mutex
	local  registry.Entry
	seq    uint64
	closed bool

	announceCh chan struct{}
	stop       chan struct{}
	done       chan struct{}
	once       sync.Once
	senders    sync.WaitGroup // announce goroutines; drained before bye

	peerConn *net.UDPConn
	peers    []string
	peerPort int
	peerWG   sync.WaitGroup
}

// NewNode starts the sync loop. If respond is false the node is a consumer:
// it listens and maintains its cache but never answers queries.
func NewNode(origin string, reg *registry.Registry, tr *Transport, respond bool, interval, ttl time.Duration) *Node {
	n := &Node{
		Origin:     origin,
		Reg:        reg,
		tr:         tr,
		respond:    respond,
		interval:   interval,
		ttl:        ttl,
		announceCh: make(chan struct{}, 1),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
	}
	go n.loop()
	n.peerWG.Add(1)
	go func() {
		defer n.peerWG.Done()
		n.bootstrap(tr)
	}()
	if respond {
		n.senders.Add(1)
		go func() {
			defer n.senders.Done()
			n.announceLoop()
		}()
	}
	return n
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

// AnnounceNow triggers an immediate burst announcement of the local entry.
func (n *Node) AnnounceNow() {
	if !n.respond {
		return
	}
	select {
	case n.announceCh <- struct{}{}:
	default:
	}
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
		pc := n.peerConn
		n.mu.Unlock()
		if pc != nil {
			pc.Close()
		}
		n.peerWG.Wait()
		n.tr.Close()
		<-n.done
	})
}

// send multicasts m on the link and pushes it to configured peers.
func (n *Node) send(m Message) {
	_ = n.tr.SendMulticast(m)
	n.sendPeers(m)
}

// Peers returns the configured peers.
func (n *Node) Peers() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.peers...)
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
		case <-n.announceCh:
			n.announceBurst()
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
	go n.readLoop()
	for {
		select {
		case <-n.stop:
			return
		case <-expire.C:
			n.Reg.Expire(time.Now())
		}
	}
}

func (n *Node) readLoop() {
	buf := make([]byte, 9000)
	for {
		nr, src, err := n.tr.Conn().ReadFromUDP(buf)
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
		if err != nil {
			continue
		}
		var srcIP net.IP
		if src != nil {
			srcIP = src.IP
		}
		n.handle(m, srcIP)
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
		if !n.respond || m.Origin == n.Origin || !validReplyAddr(m.ReplyAddr, srcIP) {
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
