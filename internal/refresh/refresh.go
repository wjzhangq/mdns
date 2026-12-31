// Package refresh keeps this host's system mDNS cache warm for the hosts in
// the registry, so local programs can resolve <host>.local directly.
package refresh

import (
	"context"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

const (
	// DefaultRenew re-queries every known host at half the published record
	// TTL (120s), so system caches never lapse while the host is alive.
	DefaultRenew = 60 * time.Second
	// DefaultMaxPerTick bounds how many hosts are queried per tick to avoid
	// bursts on large registries; the remainder stays due for the next tick.
	DefaultMaxPerTick = 32
	defaultTick       = time.Second
	lookupTimeout     = 2 * time.Second
	// maxLookups bounds concurrent OS lookups across ticks. Lookups run in the
	// background so a slow resolver never delays the multicast refresh, which
	// is what keeps system caches warm; when the pool is full a lookup is
	// skipped for that round.
	maxLookups = 8
)

// Config wires a Refresher to the registry and the network.
type Config struct {
	Registry *registry.Registry
	// Send multicasts standard mDNS questions for the given FQDNs from the
	// mDNS port so responders answer via multicast.
	Send func(fqdns []string) error
	// Lookup asks the OS resolver for fqdn; nil uses net.DefaultResolver.
	Lookup func(ctx context.Context, fqdn string) ([]net.IP, error)
	// Probe asks mDNS directly for fqdn. It is called only when Lookup fails,
	// to tell a disabled OS mDNS responder apart from an unreachable host.
	Probe      func(fqdn string) ([]net.IP, error)
	Renew      time.Duration
	MaxPerTick int
	Logf       func(format string, a ...any)
}

type hostState struct {
	ips  string
	last time.Time
}

// Refresher tracks which hosts were refreshed and when.
type Refresher struct {
	cfg      Config
	mu       sync.Mutex
	known    map[string]hostState
	inflight map[string]bool
	pending  map[string]bool // hostname -> log the result (new/changed)
	lookups  chan struct{}
	wake     chan struct{}
	wg       sync.WaitGroup
	health   string // "" (unknown) | "ok" | "degraded"
}

func New(cfg Config) *Refresher {
	if cfg.Renew <= 0 {
		cfg.Renew = DefaultRenew
	}
	if cfg.MaxPerTick <= 0 {
		cfg.MaxPerTick = DefaultMaxPerTick
	}
	if cfg.Lookup == nil {
		cfg.Lookup = func(ctx context.Context, fqdn string) ([]net.IP, error) {
			// Ask only for A, then drop anything that is not IPv4, so the
			// "refresh: name -> [...]" log cannot print an AAAA address.
			addrs, err := net.DefaultResolver.LookupIP(ctx, "ip4", fqdn)
			ips := make([]net.IP, 0, len(addrs))
			for _, ip := range addrs {
				v4 := ip.To4()
				if v4 == nil {
					continue
				}
				ips = append(ips, append(net.IP(nil), v4...))
			}
			return ips, err
		}
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Refresher{cfg: cfg, known: map[string]hostState{}, inflight: map[string]bool{}, pending: map[string]bool{}, lookups: make(chan struct{}, maxLookups), wake: make(chan struct{}, 1)}
}

// SystemMDNS reports what the last OS resolver lookups showed: "ok", "degraded"
// (mDNS answers but the OS resolver does not) or "" when still unknown.
func (r *Refresher) SystemMDNS() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.health
}

// observeSystemResolve updates the system mDNS health from one lookup result.
func (r *Refresher) observeSystemResolve(fqdn string, ips []net.IP, err error) {
	if err == nil && len(ips) > 0 {
		r.setHealth("ok", fqdn)
		return
	}
	if r.cfg.Probe == nil {
		return
	}
	pips, perr := r.cfg.Probe(fqdn)
	if perr == nil && len(pips) > 0 {
		r.setHealth("degraded", fqdn)
	}
}

func (r *Refresher) setHealth(state, fqdn string) {
	r.mu.Lock()
	prev := r.health
	if prev != state {
		r.health = state
	}
	r.mu.Unlock()
	if state == "degraded" && prev != "degraded" {
		r.cfg.Logf("warning: system mDNS appears disabled: %s answers via mDNS but not via the OS resolver; run \"mdns-cli doctor\" for enable steps", fqdn)
	}
}

// Notify schedules an immediate refresh pass, so new or changed hosts do not
// wait for the next tick. It never blocks.
func (r *Refresher) Notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Due returns the hostnames that need a refresh at now: hosts never refreshed
// or whose addresses changed come first, followed by hosts due for renewal.
// Hosts no longer in entries are forgotten.
func (r *Refresher) Due(entries []registry.Entry, now time.Time) (changed, renew []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	present := map[string]bool{}
	for _, e := range entries {
		if e.Hostname == "" {
			continue
		}
		present[e.Hostname] = true
		st, ok := r.known[e.Hostname]
		switch {
		case !ok || st.ips != ipsKey(e.IPs):
			changed = append(changed, e.Hostname)
		case now.Sub(st.last) >= r.cfg.Renew:
			renew = append(renew, e.Hostname)
		}
	}
	for h := range r.known {
		if !present[h] {
			delete(r.known, h)
		}
	}
	sort.Strings(changed)
	sort.Strings(renew)
	return changed, renew
}

// RenewAll makes every known host due for renewal, for use after the network
// changed.
func (r *Refresher) RenewAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for h, st := range r.known {
		st.last = time.Time{}
		r.known[h] = st
	}
}

// Tick refreshes due hosts once and returns the hostnames it refreshed.
func (r *Refresher) Tick(now time.Time) []string {
	entries := r.cfg.Registry.List()
	changed, renew := r.Due(entries, now)
	hosts := append(changed, renew...)
	if len(hosts) > r.cfg.MaxPerTick {
		hosts = hosts[:r.cfg.MaxPerTick]
	}
	byHost := map[string]registry.Entry{}
	for _, e := range entries {
		byHost[e.Hostname] = e
	}
	if len(hosts) > 0 {
		fqdns := make([]string, len(hosts))
		for i, h := range hosts {
			fqdns[i] = h + ".local"
		}
		if err := r.cfg.Send(fqdns); err != nil {
			r.cfg.Logf("refresh: mDNS query failed: %v", err)
			hosts = nil
		}
	}
	isChanged := changedSet(changed)
	r.mu.Lock()
	for _, h := range hosts {
		r.known[h] = hostState{ips: ipsKey(byHost[h].IPs), last: now}
		r.pending[h] = r.pending[h] || isChanged[h]
	}
	for h := range r.pending {
		if _, ok := byHost[h]; !ok {
			delete(r.pending, h)
		}
	}
	r.mu.Unlock()
	r.startLookups()
	if len(hosts) == 0 {
		return nil
	}
	return hosts
}

// startLookups starts background OS resolver lookups for pending hosts, so
// resolvers that only cache what they asked for themselves (e.g.
// systemd-resolved) also hold the records. It never blocks: hosts that find
// the pool full stay pending for a later tick without re-sending their
// multicast query. New or changed hosts go first and their results are logged.
func (r *Refresher) startLookups() {
	r.mu.Lock()
	queue := make([]string, 0, len(r.pending))
	for h := range r.pending {
		queue = append(queue, h)
	}
	sort.Slice(queue, func(a, b int) bool {
		if r.pending[queue[a]] != r.pending[queue[b]] {
			return r.pending[queue[a]]
		}
		return queue[a] < queue[b]
	})
	r.mu.Unlock()
	for _, h := range queue {
		fqdn := h + ".local"
		r.mu.Lock()
		if r.inflight[fqdn] {
			delete(r.pending, h)
			r.mu.Unlock()
			continue
		}
		select {
		case r.lookups <- struct{}{}:
		default:
			r.mu.Unlock()
			return
		}
		log := r.pending[h]
		delete(r.pending, h)
		r.inflight[fqdn] = true
		r.mu.Unlock()
		r.wg.Add(1)
		go func(fqdn string, log bool) {
			defer r.wg.Done()
			defer func() {
				r.mu.Lock()
				delete(r.inflight, fqdn)
				r.mu.Unlock()
				<-r.lookups
			}()
			ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
			defer cancel()
			ips, err := r.cfg.Lookup(ctx, fqdn)
			r.observeSystemResolve(fqdn, ips, err)
			if !log {
				return
			}
			if err != nil {
				r.cfg.Logf("refresh: %s queried; system resolve failed: %v", fqdn, err)
				return
			}
			r.cfg.Logf("refresh: %s -> %v", fqdn, ips)
		}(fqdn, log)
	}
}

// Wait blocks until background lookups have finished.
func (r *Refresher) Wait() { r.wg.Wait() }

// Run calls Tick every second until stop is closed.
func (r *Refresher) Run(stop <-chan struct{}) {
	t := time.NewTicker(defaultTick)
	defer t.Stop()
	r.Tick(time.Now())
	for {
		select {
		case <-stop:
			r.Wait()
			return
		case now := <-t.C:
			r.Tick(now)
		case <-r.wake:
			r.Tick(time.Now())
		}
	}
}

func changedSet(hosts []string) map[string]bool {
	out := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		out[h] = true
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
