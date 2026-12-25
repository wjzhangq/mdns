package sync

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

// List returns hostname order. A run and sequence identify the published
// content; ages, expiration and observation timestamps vary at every relay.
func registryDigest(entries []registry.Entry) string {
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%q %q %d %d\n", e.Hostname, e.Origin, e.StartedAt.UnixMilli(), e.Seq)
		if e.Conflict != nil {
			fmt.Fprintf(h, "%q\n", e.Conflict.Reason)
			for _, cl := range e.Conflict.Claims {
				fmt.Fprintf(h, "%q %d\n", cl.Origin, cl.Seq)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// A complete set of chunks proves delivery, not that all responders have
// the same view. Keep coverage of registry versions separate from quorum.
type snapshotRound struct {
	progress map[string]*chunkProgress
	complete map[string]bool
	seen     map[string]bool
	covered  map[string]bool
}

func newSnapshotRound() *snapshotRound {
	return &snapshotRound{progress: map[string]*chunkProgress{}, complete: map[string]bool{}, seen: map[string]bool{}, covered: map[string]bool{}}
}

func (r *snapshotRound) observe(m Message) bool {
	if m.Digest != "" {
		r.seen[m.Digest] = true
	}
	if m.Type != TypeSnapshot || !trackChunk(r.progress, m) {
		return false
	}
	r.complete[m.Origin] = true
	if m.Digest != "" {
		r.covered[m.Digest] = true
	}
	return true
}

// Never suppress replies on a quorum failure. On divergence skip the
// delivered versions, bounding request size even if too many nodes answered.
func (r *snapshotRound) retry() (bool, string) {
	if len(r.complete) < fewReplies {
		return true, ""
	}
	for digest := range r.seen {
		if !r.covered[digest] {
			skip := make([]string, 0, fewReplies)
			for version := range r.covered {
				if len(skip) == fewReplies {
					break
				}
				skip = append(skip, version)
			}
			sort.Strings(skip)
			return true, strings.Join(skip, ",")
		}
	}
	return false, ""
}

const clientTTL = 90 * time.Second

func mergeSnapshot(merged map[string]registry.Entry, claims map[string]map[string]registry.Claim, entries []registry.Entry, now time.Time) {
	for _, e := range entries {
		cur, ok := merged[e.Hostname]
		if ok && cur.Origin == e.Origin {
			e.InheritTTL(cur)
		}
		heard, alive := e.HeardAt(now, clientTTL)
		if !alive {
			continue
		}
		addClaims(claims, e, now)
		e.ExpiresAt = heard.Add(e.TTL(clientTTL))
		repeat := ok && cur.Origin == e.Origin && cur.Seq == e.Seq && registry.CompareRuns(e, cur) == 0
		if !ok || registry.Supersedes(e, cur) || (repeat && heard.After(cur.ExpiresAt.Add(-cur.TTL(clientTTL)))) {
			merged[e.Hostname] = e
		}
	}
}
