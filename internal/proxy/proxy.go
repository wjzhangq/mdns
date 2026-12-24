// Package proxy republishes hosts learned from peers on other subnets as mDNS
// records on the local link, so this link's system resolvers can resolve
// <host>.local for them (provided the remote IPs are routable).
//
// Only entries learned through the sync channel are proxied, never records
// seen over mDNS, so two proxies facing each other cannot loop. Each proxied
// record carries "via=<proxy origin>" in TXT.
package proxy

import (
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/registry"
)

// DefaultMax bounds the number of proxied hosts; each costs two sockets per
// interface.
const DefaultMax = 64

// Config wires a Publisher.
type Config struct {
	Registry *registry.Registry
	Ifaces   []*net.Interface
	Group    string
	MdnsPort int
	SyncPort int
	Origin   string // this proxy's origin, published as via=
	Max      int
	// LocalNets are subnets considered local; entries with any address in
	// them are never proxied. Default: every non-loopback interface network,
	// looked up again on each sync.
	LocalNets []*net.IPNet
	Logf      func(format string, a ...any)
}

type proxied struct {
	ips        string
	txt        string
	responders []*mdns.Responder
}

// Publisher keeps one set of responders per proxied hostname.
type Publisher struct {
	cfg    Config
	mu     sync.Mutex
	active map[string]*proxied
}

func New(cfg Config) *Publisher {
	if cfg.Max <= 0 {
		cfg.Max = DefaultMax
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Publisher{cfg: cfg, active: map[string]*proxied{}}
}

// Candidates returns the entries to proxy: hosts whose addresses are all off
// the local subnets and that no on-link node also claims, capped at max.
func Candidates(entries []registry.Entry, localNets []*net.IPNet, max int) []registry.Entry {
	var out []registry.Entry
	for _, e := range entries {
		if len(e.IPs) == 0 || anyLocal(e.IPs, localNets) {
			continue
		}
		if e.Conflict != nil && claimedLocally(e.Conflict, localNets) {
			continue
		}
		out = append(out, e)
		if len(out) == max {
			break
		}
	}
	return out
}

// SetIfaces moves publishing to ifaces. Active records are withdrawn and
// published again by the next Sync.
func (p *Publisher) SetIfaces(ifaces []*net.Interface) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cfg.Ifaces = ifaces
	p.withdrawAll()
}

// Rejoin restores the multicast membership of interfaces that lost it.
func (p *Publisher) Rejoin() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, cur := range p.active {
		for _, r := range cur.responders {
			r.Rejoin()
		}
	}
}

// Sync reconciles the published set with the registry.
func (p *Publisher) Sync() {
	nets := p.cfg.LocalNets
	if nets == nil {
		nets = interfaceNets()
	}
	want := Candidates(p.cfg.Registry.List(), nets, p.cfg.Max)
	p.mu.Lock()
	defer p.mu.Unlock()
	keep := map[string]bool{}
	for _, e := range want {
		keep[e.Hostname] = true
		txt := p.txt(e)
		ips, txtKey := ipsKey(e.IPs), strings.Join(txt, "\x00")
		cur, ok := p.active[e.Hostname]
		switch {
		case !ok:
			if rs := p.start(e, txt); len(rs) > 0 {
				p.active[e.Hostname] = &proxied{ips: ips, txt: txtKey, responders: rs}
				p.cfg.Logf("proxy: publishing %s.local -> %s", e.Hostname, ips)
			}
		case cur.ips != ips || cur.txt != txtKey:
			for _, r := range cur.responders {
				r.UpdateIPs(e.IPs, txt)
			}
			if cur.ips != ips {
				p.cfg.Logf("proxy: %s.local now -> %s", e.Hostname, ips)
			}
			cur.ips, cur.txt = ips, txtKey
		}
	}
	for host, cur := range p.active {
		if keep[host] {
			continue
		}
		for _, r := range cur.responders {
			r.Close()
		}
		delete(p.active, host)
		p.cfg.Logf("proxy: withdrew %s.local", host)
	}
}

func (p *Publisher) start(e registry.Entry, txt []string) []*mdns.Responder {
	var out []*mdns.Responder
	for _, ifc := range p.cfg.Ifaces {
		r := mdns.NewResponder(mdns.ResponderConfig{
			Iface:    ifc,
			Group:    p.cfg.Group,
			Port:     p.cfg.MdnsPort,
			Hostname: e.Hostname,
			IPs:      e.IPs,
			TXT:      txt,
			SyncPort: p.cfg.SyncPort,
		})
		if err := r.StartAs(e.Hostname); err != nil {
			p.cfg.Logf("proxy: %s.local on %s: %v", e.Hostname, ifc.Name, err)
			continue
		}
		out = append(out, r)
	}
	return out
}

func (p *Publisher) txt(e registry.Entry) []string {
	return mdns.TXTStrings("id="+e.Origin, "os="+e.OSHostname, "via="+p.cfg.Origin, "ver="+strconv.FormatUint(e.Seq, 10))
}

// Hostnames returns the currently proxied hostnames, sorted.
func (p *Publisher) Hostnames() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.active))
	for h := range p.active {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// Run reconciles every 2 seconds until stop is closed, then withdraws all
// proxied records.
func (p *Publisher) Run(stop <-chan struct{}) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		p.Sync()
		select {
		case <-stop:
			p.closeAll()
			return
		case <-t.C:
		}
	}
}

func (p *Publisher) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withdrawAll()
}

func (p *Publisher) withdrawAll() {
	for host, cur := range p.active {
		for _, r := range cur.responders {
			r.Close()
		}
		delete(p.active, host)
	}
}

func anyLocal(ips []net.IP, nets []*net.IPNet) bool {
	for _, ip := range ips {
		for _, n := range nets {
			if n.Contains(ip) {
				return true
			}
		}
	}
	return false
}

func claimedLocally(c *registry.Conflict, nets []*net.IPNet) bool {
	for _, cl := range c.Claims {
		if anyLocal(cl.IPs, nets) {
			return true
		}
	}
	return false
}

func interfaceNets() []*net.IPNet {
	out := []*net.IPNet{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() {
			out = append(out, n)
		}
	}
	return out
}

func ipsKey(ips []net.IP) string {
	s := make([]string, 0, len(ips))
	for _, ip := range ips {
		s = append(s, ip.String())
	}
	sort.Strings(s)
	return strings.Join(s, ",")
}
