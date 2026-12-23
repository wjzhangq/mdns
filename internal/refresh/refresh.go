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
	Lookup     func(ctx context.Context, fqdn string) ([]net.IP, error)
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
	lookups  chan struct{}
	wg       sync.WaitGroup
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
			addrs, err := net.DefaultResolver.LookupIPAddr(ctx, fqdn)
			ips := make([]net.IP, 0, len(addrs))
			for _, a := range addrs {
				ips = append(ips, a.IP)
			}
			return ips, err
		}
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Refresher{cfg: cfg, known: map[string]hostState{}, inflight: map[string]bool{}, lookups: make(chan struct{}, maxLookups)}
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

// Tick refreshes due hosts once and returns the hostnames it refreshed.
func (r *Refresher) Tick(now time.Time) []string {
	entries := r.cfg.Registry.List()
	changed, renew := r.Due(entries, now)
	hosts := append(changed, renew...)
	if len(hosts) > r.cfg.MaxPerTick {
		hosts = hosts[:r.cfg.MaxPerTick]
	}
	if len(hosts) == 0 {
		return nil
	}
	fqdns := make([]string, len(hosts))
	for i, h := range hosts {
		fqdns[i] = h + ".local"
	}
	if err := r.cfg.Send(fqdns); err != nil {
		r.cfg.Logf("refresh: mDNS query failed: %v", err)
		return nil
	}
	skipped := r.lookupAll(fqdns, changedSet(changed))

	byHost := map[string]registry.Entry{}
	for _, e := range entries {
		byHost[e.Hostname] = e
	}
	r.mu.Lock()
	for _, h := range hosts {
		// Hosts whose lookup found the pool full stay due and retry next tick.
		if !skipped[h+".local"] {
			r.known[h] = hostState{ips: ipsKey(byHost[h].IPs), last: now}
		}
	}
	r.mu.Unlock()
	return hosts
}

// lookupAll starts background OS resolver lookups so resolvers that only
// cache what they asked for themselves (e.g. systemd-resolved) also hold the
// records. It never blocks; it returns the names skipped because the pool was
// full. A name whose lookup is still running counts as looked up. Results for
// new or changed hosts are logged.
func (r *Refresher) lookupAll(fqdns []string, logged map[string]bool) map[string]bool {
	skipped := map[string]bool{}
	for _, fqdn := range fqdns {
		r.mu.Lock()
		busy := r.inflight[fqdn]
		r.mu.Unlock()
		if busy {
			continue
		}
		select {
		case r.lookups <- struct{}{}:
		default:
			skipped[fqdn] = true
			continue
		}
		r.mu.Lock()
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
			if !log {
				return
			}
			if err != nil {
				r.cfg.Logf("refresh: %s queried; system resolve failed: %v", fqdn, err)
				return
			}
			r.cfg.Logf("refresh: %s -> %v", fqdn, ips)
		}(fqdn, logged[strings.TrimSuffix(fqdn, ".local")])
	}
	return skipped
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
