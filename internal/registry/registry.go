package registry

import (
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// Service is one configured TCP service port with optional service types and
// its probed state.
type Service struct {
	Port      uint16    `json:"port"`
	Types     []string  `json:"types,omitempty"`
	State     string    `json:"state"` // "open" | "closed"
	CheckedAt time.Time `json:"checked_at"`
}

// Entry is one published host in the registry.
type Entry struct {
	Origin      string    `json:"origin"`
	Hostname    string    `json:"hostname"`
	OSHostname  string    `json:"os_hostname"`
	IPs         []net.IP  `json:"ips"`
	Domain      string    `json:"domain,omitempty"`
	DisplayName string    `json:"display_name,omitempty"`
	Services    []Service `json:"services,omitempty"`
	Seq         uint64    `json:"seq"`
	UpdatedAt   time.Time `json:"updated_at"`
	ExpiresAt   time.Time `json:"expires_at,omitempty"`
}

// Clone returns a deep copy safe for concurrent use.
func (e Entry) Clone() Entry {
	c := e
	c.IPs = append([]net.IP(nil), e.IPs...)
	c.Services = make([]Service, len(e.Services))
	for i, svc := range e.Services {
		svc.Types = append([]string(nil), svc.Types...)
		c.Services[i] = svc
	}
	return c
}

// Registry holds local and remote entries.
type Registry struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[string]Entry
	onLocal func(Entry)
}

func New(ttl time.Duration) *Registry {
	return &Registry{ttl: ttl, entries: map[string]Entry{}}
}

// SetOnLocalChange registers a callback used to notify the sync layer.
func (r *Registry) SetOnLocalChange(fn func(Entry)) {
	r.mu.Lock()
	r.onLocal = fn
	r.mu.Unlock()
}

// SetLocal stores or replaces the local entry, bumping Seq and UpdatedAt.
func (r *Registry) SetLocal(e Entry, now time.Time) Entry {
	r.mu.Lock()
	prev, ok := r.entries[e.Hostname]
	if ok && prev.Origin == e.Origin {
		e.Seq = prev.Seq + 1
		if e.Domain == "" {
			e.Domain = prev.Domain
		}
		if e.DisplayName == "" {
			e.DisplayName = prev.DisplayName
		}
		if e.OSHostname == "" {
			e.OSHostname = prev.OSHostname
		}
		if len(e.IPs) == 0 {
			e.IPs = prev.IPs
		}
		if len(e.Services) == 0 {
			e.Services = prev.Services
		}
	} else if e.Seq == 0 {
		e.Seq = 1
	}
	if prev.Seq > e.Seq {
		e.Seq = prev.Seq + 1
	}
	e.UpdatedAt = now
	e.ExpiresAt = now.Add(r.ttl)
	r.entries[e.Hostname] = e.Clone()
	cb := r.onLocal
	r.mu.Unlock()
	if cb != nil {
		cb(e.Clone())
	}
	return e.Clone()
}

// Apply merges a remote entry. Later Seq wins; ties broken by Origin.
func (r *Registry) Apply(e Entry, now time.Time) bool {
	if e.Hostname == "" || e.Origin == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.entries[e.Hostname]
	if ok && cur.Origin == e.Origin {
		if e.Seq <= cur.Seq {
			return false
		}
	} else if ok {
		if e.Seq < cur.Seq || (e.Seq == cur.Seq && e.Origin < cur.Origin) {
			return false
		}
	}
	e.ExpiresAt = now.Add(r.ttl)
	r.entries[e.Hostname] = e.Clone()
	return true
}

// Touch extends the TTL of the stored entry when e repeats it (same origin and
// seq), so periodic re-announcements keep remote entries alive. It reports
// whether an entry was refreshed.
func (r *Registry) Touch(e Entry, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.entries[e.Hostname]
	if !ok || cur.Origin != e.Origin || cur.Seq != e.Seq {
		return false
	}
	cur.ExpiresAt = now.Add(r.ttl)
	r.entries[e.Hostname] = cur
	return true
}

// Refresh extends the TTL of all entries owned by origin without changing
// their contents. It reports whether any entry was refreshed.
func (r *Registry) Refresh(origin string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	refreshed := false
	for k, e := range r.entries {
		if e.Origin != origin {
			continue
		}
		e.ExpiresAt = now.Add(r.ttl)
		r.entries[k] = e
		refreshed = true
	}
	return refreshed
}

// RemoveOrigin deletes all entries owned by origin.
func (r *Registry) RemoveOrigin(origin string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.entries {
		if e.Origin == origin {
			delete(r.entries, k)
		}
	}
}

// Expire removes entries past their TTL.
func (r *Registry) Expire(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.entries {
		if !e.ExpiresAt.IsZero() && now.After(e.ExpiresAt) {
			delete(r.entries, k)
		}
	}
}

// List returns a sorted snapshot of all entries.
func (r *Registry) List() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Entry, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, e.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out
}

// Find matches an entry by hostname, FQDN, alias, display name or OS hostname.
func (r *Registry) Find(q string) []Entry {
	q = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(q), "."))
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Entry
	for _, e := range r.entries {
		if entryMatches(e, q) {
			out = append(out, e.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out
}

func entryMatches(e Entry, q string) bool {
	h := strings.ToLower(e.Hostname)
	if q == h || q == h+".local" {
		return true
	}
	return q == strings.ToLower(e.Domain) || q == strings.ToLower(e.DisplayName) || q == strings.ToLower(e.OSHostname)
}
