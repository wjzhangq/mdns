package mdns

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
)

// ResponderConfig describes the records one node publishes on one interface.
type ResponderConfig struct {
	Iface    *net.Interface
	Group    string
	Port     int
	Hostname string // desired label, without .local
	IPs      []net.IP
	TXT      []string
	SyncPort int
}

// Responder answers mDNS queries and announces its records.
type Responder struct {
	cfg      ResponderConfig
	conn     *net.UDPConn
	send     *net.UDPConn
	hostname string

	mu      sync.RWMutex
	records []Record
	closed  chan struct{}
	done    chan struct{}
}

// NewResponder creates a responder; call Start to begin serving.
func NewResponder(cfg ResponderConfig) *Responder {
	return &Responder{cfg: cfg}
}

// Start probes for a free hostname (appending -2, -3 ... on conflict),
// binds the multicast socket, and starts answering queries.
func (r *Responder) Start() error {
	gaddr := &net.UDPAddr{IP: net.ParseIP(r.cfg.Group), Port: r.cfg.Port}
	conn, err := net.ListenMulticastUDP("udp4", r.cfg.Iface, gaddr)
	if err != nil {
		return fmt.Errorf("listen multicast on %s: %w", r.cfg.Iface.Name, err)
	}
	send, err := netutil.ListenReuseUDP(r.cfg.Port)
	if err != nil {
		conn.Close()
		return fmt.Errorf("send socket on port %d: %w", r.cfg.Port, err)
	}
	if err := netutil.SetMulticastInterface(send, netutil.InterfaceIPv4(r.cfg.Iface)); err != nil {
		send.Close()
		conn.Close()
		return fmt.Errorf("select multicast interface %s: %w", r.cfg.Iface.Name, err)
	}
	r.conn = conn
	r.send = send
	r.hostname = r.probe(gaddr)
	r.mu.Lock()
	r.records = r.buildRecords(r.cfg.TXT)
	r.mu.Unlock()
	r.closed = make(chan struct{})
	r.done = make(chan struct{})
	go r.loop(gaddr)
	r.announce(true)
	return nil
}

// Hostname returns the actual hostname in use (may include a conflict suffix).
func (r *Responder) Hostname() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.hostname
}

// Update replaces the TXT records and re-announces.
func (r *Responder) Update(txt []string) {
	r.mu.Lock()
	r.records = r.buildRecords(txt)
	r.mu.Unlock()
	r.announce(false)
}

// UpdateIPs changes the published addresses and re-announces.
func (r *Responder) UpdateIPs(ips []net.IP, txt []string) {
	r.mu.Lock()
	r.cfg.IPs = append([]net.IP(nil), ips...)
	r.records = r.buildRecords(txt)
	r.mu.Unlock()
	r.announce(false)
}

// Close sends goodbye packets and stops the responder.
func (r *Responder) Close() {
	if r.conn == nil {
		return
	}
	select {
	case <-r.closed:
		return
	default:
	}
	close(r.closed)
	r.sendGoodbye()
	r.conn.Close()
	r.send.Close()
	<-r.done
}

func (r *Responder) probe(gaddr *net.UDPAddr) string {
	base := r.cfg.Hostname
	candidate := base
	for n := 2; n < 64; n++ {
		if !r.hasConflict(gaddr, candidate) {
			return candidate
		}
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
	return candidate
}

func (r *Responder) hasConflict(gaddr *net.UDPAddr, candidate string) bool {
	fqdn := cleanName(candidate) + ".local"
	msg := &Message{Questions: []Question{{Name: fqdn, Type: TypeANY, Class: ClassIN}}}
	pkt, _ := msg.Marshal()
	own := map[string]bool{}
	for _, ip := range r.cfg.IPs {
		own[ip.String()] = true
	}
	buf := make([]byte, 9000)
	for i := 0; i < 3; i++ {
		if _, err := r.send.WriteToUDP(pkt, gaddr); err != nil {
			return false
		}
		deadline := time.Now().Add(120 * time.Millisecond)
		for {
			r.conn.SetReadDeadline(deadline)
			n, _, err := r.conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			m, err := Unmarshal(buf[:n])
			if err != nil || m.Flags&flagResponse == 0 {
				continue
			}
			for _, rec := range m.Answers {
				if rec.Name != fqdn {
					continue
				}
				if ip := ParseIP(rec); ip != nil && !own[ip.String()] {
					return true
				}
			}
		}
	}
	return false
}

func (r *Responder) fqdn() string { return cleanName(r.hostname) + ".local" }

func (r *Responder) instance() string {
	return cleanName(r.hostname) + "." + ServiceType
}

func (r *Responder) buildRecords(txt []string) []Record {
	const ttl = 120
	fqdn := r.fqdn()
	var recs []Record
	for _, ip := range r.cfg.IPs {
		if d := aData(ip); d != nil {
			recs = append(recs, Record{Name: fqdn, Type: TypeA, Class: ClassIN | classFlush, TTL: ttl, Data: d})
		}
		if d := aaaaData(ip); d != nil {
			recs = append(recs, Record{Name: fqdn, Type: TypeAAAA, Class: ClassIN | classFlush, TTL: ttl, Data: d})
		}
	}
	recs = append(recs,
		Record{Name: ServiceType, Type: TypePTR, Class: ClassIN, TTL: ttl, Data: ptrData(r.instance())},
		Record{Name: r.instance(), Type: TypeSRV, Class: ClassIN | classFlush, TTL: ttl, Data: srvData(uint16(r.cfg.SyncPort), fqdn)},
		Record{Name: r.instance(), Type: TypeTXT, Class: ClassIN | classFlush, TTL: ttl, Data: txtData(txt)},
	)
	return recs
}

func (r *Responder) loop(gaddr *net.UDPAddr) {
	defer close(r.done)
	buf := make([]byte, 9000)
	for {
		select {
		case <-r.closed:
			return
		default:
		}
		r.conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, src, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		m, err := Unmarshal(buf[:n])
		if err != nil || m.Flags&flagResponse != 0 || len(m.Questions) == 0 {
			continue
		}
		r.mu.RLock()
		answers := r.match(m.Questions)
		r.mu.RUnlock()
		if len(answers) == 0 {
			continue
		}
		resp := &Message{Flags: flagResponse | flagAA, Answers: answers}
		pkt, err := resp.Marshal()
		if err != nil {
			continue
		}
		if src.Port != r.cfg.Port {
			_, _ = r.send.WriteToUDP(pkt, src)
		} else {
			_, _ = r.send.WriteToUDP(pkt, gaddr)
		}
	}
}

func (r *Responder) match(qs []Question) []Record {
	var out []Record
	seen := map[string]bool{}
	for _, rq := range qs {
		name := cleanName(rq.Name)
		typ := rq.Type
		for _, rec := range r.records {
			if rec.Name != name {
				continue
			}
			if typ != TypeANY && rec.Type != typ {
				continue
			}
			key := fmt.Sprintf("%s|%d", rec.Name, rec.Type)
			if !seen[key] {
				seen[key] = true
				out = append(out, rec)
			}
		}
	}
	if len(out) > 0 {
		// Attach SRV/TXT/A as additional records so a single PTR browse is enough.
		for _, rec := range r.records {
			if rec.Type == TypeSRV || rec.Type == TypeTXT || rec.Type == TypeA || rec.Type == TypeAAAA {
				key := fmt.Sprintf("%s|%d", rec.Name, rec.Type)
				if !seen[key] {
					seen[key] = true
					out = append(out, rec)
				}
			}
		}
	}
	return out
}

func (r *Responder) announce(initial bool) {
	r.mu.RLock()
	recs := append([]Record(nil), r.records...)
	r.mu.RUnlock()
	pkt, err := (&Message{Flags: flagResponse | flagAA, Answers: recs}).Marshal()
	if err != nil {
		return
	}
	gaddr := &net.UDPAddr{IP: net.ParseIP(r.cfg.Group), Port: r.cfg.Port}
	n := 1
	if initial {
		n = 2
	}
	for i := 0; i < n; i++ {
		_, _ = r.send.WriteToUDP(pkt, gaddr)
		if initial && i == 0 {
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func (r *Responder) sendGoodbye() {
	r.mu.RLock()
	recs := make([]Record, 0, len(r.records))
	for _, rec := range r.records {
		rec.TTL = 0
		recs = append(recs, rec)
	}
	r.mu.RUnlock()
	pkt, err := (&Message{Flags: flagResponse | flagAA, Answers: recs}).Marshal()
	if err != nil {
		return
	}
	gaddr := &net.UDPAddr{IP: net.ParseIP(r.cfg.Group), Port: r.cfg.Port}
	_, _ = r.send.WriteToUDP(pkt, gaddr)
}

// TXTStrings builds a TXT payload from key/value pairs.
func TXTStrings(kv ...string) []string {
	out := make([]string, 0, len(kv))
	for _, s := range kv {
		if s != "" && !strings.Contains(s, "\x00") {
			out = append(out, s)
		}
	}
	return out
}
