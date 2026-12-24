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
	ChangedAt time.Time `json:"changed_at"` // last open<->closed transition (or first probe)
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
	StartedAt   time.Time `json:"started_at"` // daemon start; changes only on restart
	UpdatedAt   time.Time `json:"updated_at"`
	ExpiresAt   time.Time `json:"expires_at,omitempty"`
	// AgeMs is how long ago the serving registry last heard the origin itself
	// announce this entry. Receivers expire relayed entries relative to it, so
	// peers pulling snapshots from each other cannot keep a dead host alive.
	AgeMs int64 `json:"age_ms,omitempty"`
	// TTLMs is how long the origin wants receivers to keep the entry without
	// hearing from it again (three of its own sync intervals). Entries from
	// older versions lack it and use the receiver's TTL.
	TTLMs int64 `json:"ttl_ms,omitempty"`
	// Conflict is computed by the registry that serves the entry; it is never
	// trusted from the wire by another registry.
	Conflict *Conflict `json:"conflict,omitempty"`

	heardAt time.Time
}

// Bounds for a TTL taken from the wire. MinTTL is also the smallest TTL a
// daemon uses for itself.
const (
	MinTTL = 6 * time.Second
	maxTTL = 24 * time.Hour
)

// TTL returns how long e stays valid without refresh, or def when the origin
// did not say.
func (e Entry) TTL(def time.Duration) time.Duration {
	if e.TTLMs <= 0 {
		return def
	}
	if e.TTLMs > maxTTL.Milliseconds() {
		return maxTTL
	}
	return max(MinTTL, time.Duration(e.TTLMs)*time.Millisecond)
}

// InheritTTL fills in a missing TTL from cur, an entry of the same origin: a
// relay running an older version drops the field.
func (e *Entry) InheritTTL(cur Entry) {
	if e.TTLMs == 0 {
		e.TTLMs = cur.TTLMs
	}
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
	c.Conflict = e.Conflict.Clone()
	return c
}

// Registry holds local and remote entries.
type Registry struct {
	mu         sync.Mutex
	ttl        time.Duration
	entries    map[string]Entry
	losers     map[string]Entry // hostname -> entry of another origin that lost the merge
	onLocal    func(Entry)
	claims     map[string]map[string]Claim // hostname -> origin -> latest claim
	seqJumps   map[string]time.Time        // hostname -> last suspicious seq jump
	flagged    map[string]bool             // hostnames already reported to onConflict
	onConflict func(hostname string, c Conflict)
}

func New(ttl time.Duration) *Registry {
	return &Registry{
		ttl:      ttl,
		entries:  map[string]Entry{},
		losers:   map[string]Entry{},
		claims:   map[string]map[string]Claim{},
		seqJumps: map[string]time.Time{},
		flagged:  map[string]bool{},
	}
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
	// Drop IPv6 after the empty-list inherit, so an update that carries only
	// IPv6 is stored with an empty IP list instead of looking like "no change".
	e.IPs = IPv4Only(e.IPs)
	e.UpdatedAt = now
	e.ExpiresAt = now.Add(e.TTL(r.ttl))
	e.heardAt = now
	r.entries[e.Hostname] = e.Clone()
	r.recordClaimLocked(e, now)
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
	e.IPs = IPv4Only(e.IPs)
	e.Conflict = nil
	r.mu.Lock()
	cur, ok := r.entries[e.Hostname]
	sameOrigin := ok && cur.Origin == e.Origin
	if sameOrigin {
		e.InheritTTL(cur)
	}
	heard, alive := r.heardAt(e, now)
	if !alive {
		r.mu.Unlock()
		return false
	}
	e.AgeMs = 0
	e.heardAt = heard
	e.ExpiresAt = heard.Add(e.TTL(r.ttl))
	r.recordClaimLocked(e, now)
	if sameOrigin && CompareRuns(e, cur) == 0 && e.Seq > cur.Seq+SeqJumpThreshold {
		r.seqJumps[e.Hostname] = now
	}
	accepted := true
	if sameOrigin {
		accepted = SameOriginNewer(e, cur)
	} else if ok {
		accepted = !(e.Seq < cur.Seq || (e.Seq == cur.Seq && e.Origin < cur.Origin))
	}
	if accepted {
		r.entries[e.Hostname] = e.Clone()
	}
	if ok && !sameOrigin {
		if accepted {
			r.losers[e.Hostname] = cur
		} else if e.heardAt.After(r.losers[e.Hostname].heardAt) {
			r.losers[e.Hostname] = e.Clone()
		}
	}
	newly := r.newConflictLocked(e.Hostname, now)
	cb := r.onConflict
	r.mu.Unlock()
	if newly != nil && cb != nil {
		cb(e.Hostname, *newly)
	}
	return accepted
}

// CompareRuns orders two entries of the same origin by daemon run: 1 when e
// is from a later run, -1 when from an earlier one, 0 when the same run or
// unknown. A new run restarts seq, so seq is only comparable within one run.
func CompareRuns(e, cur Entry) int {
	if e.StartedAt.IsZero() || cur.StartedAt.IsZero() || e.StartedAt.Equal(cur.StartedAt) {
		return 0
	}
	if e.StartedAt.After(cur.StartedAt) {
		return 1
	}
	return -1
}

// SameOriginNewer reports whether e supersedes cur, both from one origin.
func SameOriginNewer(e, cur Entry) bool {
	if c := CompareRuns(e, cur); c != 0 {
		return c > 0
	}
	return e.Seq > cur.Seq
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
	e.InheritTTL(cur)
	heard, alive := r.heardAt(e, now)
	if !alive || !heard.After(cur.heardAt) {
		return false
	}
	cur.TTLMs = e.TTLMs
	cur.heardAt = heard
	cur.ExpiresAt = heard.Add(cur.TTL(r.ttl))
	r.entries[e.Hostname] = cur
	return true
}

// heardAt converts e's relayed age into the time its origin was last heard,
// reporting false when that is already a full TTL ago.
func (r *Registry) heardAt(e Entry, now time.Time) (time.Time, bool) {
	age := time.Duration(e.AgeMs) * time.Millisecond
	if age < 0 {
		age = 0
	}
	if age >= e.TTL(r.ttl) {
		return time.Time{}, false
	}
	return now.Add(-age), true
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
		e.ExpiresAt = now.Add(e.TTL(r.ttl))
		e.heardAt = now
		r.entries[k] = e
		r.recordClaimLocked(e, now)
		refreshed = true
	}
	return refreshed
}

// dropLocked deletes the entry for hostname. Another live origin that claims
// the name takes it over at once instead of at its next announce.
func (r *Registry) dropLocked(hostname string, now time.Time) {
	delete(r.entries, hostname)
	if next, ok := r.losers[hostname]; ok {
		delete(r.losers, hostname)
		if now.Before(next.ExpiresAt) {
			r.entries[hostname] = next
		}
	}
}

// Remove deletes origin's entry for hostname, leaving entries and claims of
// other origins alone.
func (r *Registry) Remove(origin, hostname string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.losers[hostname].Origin == origin {
		delete(r.losers, hostname)
	}
	if r.entries[hostname].Origin == origin {
		r.dropLocked(hostname, time.Now())
	}
	delete(r.claims[hostname], origin)
	if len(r.claims[hostname]) == 0 {
		delete(r.claims, hostname)
	}
}

// RemoveOrigin deletes all entries owned by origin.
func (r *Registry) RemoveOrigin(origin string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.losers {
		if e.Origin == origin {
			delete(r.losers, k)
		}
	}
	for k, e := range r.entries {
		if e.Origin == origin {
			r.dropLocked(k, time.Now())
		}
	}
	for host, byOrigin := range r.claims {
		delete(byOrigin, origin)
		if len(byOrigin) == 0 {
			delete(r.claims, host)
		}
	}
}

// Expire removes entries past their TTL.
func (r *Registry) Expire(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.losers {
		if now.After(e.ExpiresAt) {
			delete(r.losers, k)
		}
	}
	for k, e := range r.entries {
		if !e.ExpiresAt.IsZero() && now.After(e.ExpiresAt) {
			r.dropLocked(k, now)
		}
	}
	r.pruneConflictsLocked(now)
}

// List returns a sorted snapshot of all entries, annotated with conflicts.
func (r *Registry) List() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	out := make([]Entry, 0, len(r.entries))
	for _, e := range r.entries {
		c := e.Clone()
		c.Conflict = r.conflictLocked(e.Hostname, now)
		if !e.heardAt.IsZero() && now.After(e.heardAt) {
			c.AgeMs = now.Sub(e.heardAt).Milliseconds()
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out
}

// Lookup returns the addresses of the live entry whose hostname is host,
// ignoring case. Unlike Find it never matches domains, display names or OS
// hostnames, which any node may set to an arbitrary name.
func (r *Registry) Lookup(host string, now time.Time) ([]net.IP, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var match *Entry
	for _, e := range r.entries {
		if !strings.EqualFold(e.Hostname, host) || (!e.ExpiresAt.IsZero() && now.After(e.ExpiresAt)) {
			continue
		}
		if match == nil || e.Hostname < match.Hostname {
			match = &e
		}
	}
	if match == nil {
		return nil, false
	}
	return append([]net.IP(nil), match.IPs...), true
}

// Find matches an entry by hostname, FQDN, alias, display name or OS hostname.
func (r *Registry) Find(q string) []Entry {
	q = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(q), "."))
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	var out []Entry
	for _, e := range r.entries {
		if entryMatches(e, q) {
			c := e.Clone()
			c.Conflict = r.conflictLocked(e.Hostname, now)
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out
}

// IPv4Only keeps IPv4 addresses, in 4-byte form, and drops everything else.
// A host that arrived with only IPv6 is kept by the caller with an empty list.
func IPv4Only(ips []net.IP) []net.IP {
	if len(ips) == 0 {
		return ips
	}
	out := make([]net.IP, 0, len(ips))
	for _, ip := range ips {
		v4 := ip.To4()
		if v4 == nil {
			continue
		}
		out = append(out, append(net.IP(nil), v4...))
	}
	return out
}

func entryMatches(e Entry, q string) bool {
	h := strings.ToLower(e.Hostname)
	if q == h || q == h+".local" {
		return true
	}
	return q == strings.ToLower(e.Domain) || q == strings.ToLower(e.DisplayName) || q == strings.ToLower(e.OSHostname)
}
