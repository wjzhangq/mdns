package registry

import (
	"net"
	"sort"
	"time"
)

// Conflict reasons.
const (
	// ConflictDuplicate: more than one origin currently claims the hostname.
	ConflictDuplicate = "duplicate-hostname"
	// ConflictSeqJump: one origin's sequence number jumped implausibly far,
	// e.g. a forged announce reusing a known origin ID.
	ConflictSeqJump = "seq-jump"
)

// SeqJumpThreshold is the largest sequence increase between two observed
// announcements of one origin that is still considered normal. Seq only grows
// on port or address changes, so a legitimate node never gets close.
const SeqJumpThreshold = 1000

// Claim is one origin's most recent announcement of a hostname.
type Claim struct {
	Origin string    `json:"origin"`
	IPs    []net.IP  `json:"ips,omitempty"`
	Seq    uint64    `json:"seq"`
	SeenAt time.Time `json:"seen_at"`

	ttl time.Duration // how long the claim stays live after SeenAt
}

// Conflict marks a hostname whose ownership looks contested. Conflicts are
// informational only: merge rules are unchanged.
type Conflict struct {
	Reason string  `json:"reason"`
	Claims []Claim `json:"claims,omitempty"`
}

// Clone returns a deep copy, or nil for a nil conflict.
func (c *Conflict) Clone() *Conflict {
	if c == nil {
		return nil
	}
	out := &Conflict{Reason: c.Reason, Claims: make([]Claim, len(c.Claims))}
	for i, cl := range c.Claims {
		cl.IPs = append([]net.IP(nil), cl.IPs...)
		out.Claims[i] = cl
	}
	return out
}

// SetOnConflict registers a callback invoked once when a hostname becomes
// conflicted. It is called again only after the conflict clears and recurs.
func (r *Registry) SetOnConflict(fn func(hostname string, c Conflict)) {
	r.mu.Lock()
	r.onConflict = fn
	r.mu.Unlock()
}

// Conflicts returns the currently conflicted hostnames, sorted.
func (r *Registry) Conflicts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	var out []string
	for host := range r.entries {
		if r.conflictLocked(host, now) != nil {
			out = append(out, host)
		}
	}
	sort.Strings(out)
	return out
}

func (r *Registry) recordClaimLocked(e Entry, now time.Time) {
	byOrigin := r.claims[e.Hostname]
	if byOrigin == nil {
		byOrigin = map[string]Claim{}
		r.claims[e.Hostname] = byOrigin
	}
	byOrigin[e.Origin] = Claim{Origin: e.Origin, IPs: append([]net.IP(nil), e.IPs...), Seq: e.Seq, SeenAt: now, ttl: e.TTL(r.ttl)}
}

// conflictLocked computes the conflict for hostname from claims still
// within their TTL. Duplicate claims take precedence over a sequence jump.
func (r *Registry) conflictLocked(hostname string, now time.Time) *Conflict {
	var claims []Claim
	for _, cl := range r.claims[hostname] {
		if now.Sub(cl.SeenAt) <= cl.ttl {
			cl.IPs = append([]net.IP(nil), cl.IPs...)
			claims = append(claims, cl)
		}
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].Origin < claims[j].Origin })
	if len(claims) > 1 {
		return &Conflict{Reason: ConflictDuplicate, Claims: claims}
	}
	if at, ok := r.seqJumps[hostname]; ok && now.Sub(at) <= r.ttl {
		return &Conflict{Reason: ConflictSeqJump, Claims: claims}
	}
	return nil
}

// newConflictLocked reports the conflict for hostname only when it was not
// already flagged, and clears the flag once the conflict is gone.
func (r *Registry) newConflictLocked(hostname string, now time.Time) *Conflict {
	c := r.conflictLocked(hostname, now)
	if c == nil {
		delete(r.flagged, hostname)
		return nil
	}
	if r.flagged[hostname] {
		return nil
	}
	r.flagged[hostname] = true
	return c
}

func (r *Registry) pruneConflictsLocked(now time.Time) bool {
	changed := false
	for host, byOrigin := range r.claims {
		for origin, cl := range byOrigin {
			if now.Sub(cl.SeenAt) > cl.ttl {
				delete(byOrigin, origin)
				changed = true
			}
		}
		if len(byOrigin) == 0 {
			delete(r.claims, host)
		}
	}
	for host, at := range r.seqJumps {
		if now.Sub(at) > r.ttl {
			delete(r.seqJumps, host)
			changed = true
		}
	}
	for host := range r.flagged {
		if r.conflictLocked(host, now) == nil {
			delete(r.flagged, host)
		}
	}
	return changed
}
