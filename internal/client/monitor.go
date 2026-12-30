package client

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/sync"
)

// Change kinds reported by the monitor.
const (
	ChangeAdded   = "added"
	ChangeUpdated = "updated"
	ChangeRemoved = "removed"
)

// MonitorEvent describes one content change observed by the monitor.
type MonitorEvent struct {
	At    time.Time
	Kind  string
	Entry registry.Entry
	Prev  *registry.Entry // state before an update; nil for added/removed
}

// MonitorUpdate is delivered for the initial snapshot, every successful
// periodic reconcile, and every event-driven change.
type MonitorUpdate struct {
	At       time.Time // time of the change or reconcile
	SyncedAt time.Time // last successful snapshot reconcile (zero if none)
	Events   []MonitorEvent
	Entries  []registry.Entry
}

// DefaultWatchInterval is the monitor's periodic snapshot reconcile interval.
const DefaultWatchInterval = 10 * time.Second

// WatchOptions configures the monitor loop.
type WatchOptions struct {
	Interval time.Duration // periodic snapshot reconcile; default 10s
	TTL      time.Duration // entry expiry without refresh; default 90s
}

// ContentEqual reports whether two entries describe the same visible state.
// Expiry timestamps and IP ordering are ignored.
func ContentEqual(a, b registry.Entry) bool {
	if a.Origin != b.Origin || a.Hostname != b.Hostname ||
		a.OSHostname != b.OSHostname || a.Domain != b.Domain ||
		a.DisplayName != b.DisplayName || a.Seq != b.Seq ||
		!a.UpdatedAt.Equal(b.UpdatedAt) || !a.StartedAt.Equal(b.StartedAt) {
		return false
	}
	if ConflictReason(a) != ConflictReason(b) {
		return false
	}
	if !sameStrings(ipStrings(a.IPs), ipStrings(b.IPs)) {
		return false
	}
	if len(a.Services) != len(b.Services) {
		return false
	}
	for i := range a.Services {
		sa, sb := a.Services[i], b.Services[i]
		if sa.Port != sb.Port || sa.State != sb.State || !sa.CheckedAt.Equal(sb.CheckedAt) {
			return false
		}
		if !sameStrings(sa.Types, sb.Types) {
			return false
		}
	}
	return true
}

// EntriesEqual reports whether two sorted entry lists describe the same hosts
// and visible state.
func EntriesEqual(a, b []registry.Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !ContentEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

// ConflictReason returns the entry's conflict reason, or "" when unflagged.
func ConflictReason(e registry.Entry) string {
	if e.Conflict == nil {
		return ""
	}
	return e.Conflict.Reason
}

func ipStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	aa := append([]string(nil), a...)
	bb := append([]string(nil), b...)
	sort.Strings(aa)
	sort.Strings(bb)
	for i := range aa {
		if aa[i] != bb[i] {
			return false
		}
	}
	return true
}

type trackedEntry struct {
	entry  registry.Entry
	seenAt time.Time
}

// monitorState is the monitor's in-memory registry. It is not safe for
// concurrent use; Watch drives it from a single goroutine.
type monitorState struct {
	entries map[string]*trackedEntry
	ttl     time.Duration
}

func newMonitorState(ttl time.Duration) *monitorState {
	if ttl <= 0 {
		ttl = 90 * time.Second
	}
	return &monitorState{entries: map[string]*trackedEntry{}, ttl: ttl}
}

func (s *monitorState) apply(e registry.Entry, now time.Time) *MonitorEvent {
	if e.Hostname == "" || e.Origin == "" {
		return nil
	}
	cur, ok := s.entries[e.Hostname]
	if ok && cur.entry.Origin == e.Origin {
		e.InheritTTL(cur.entry)
	}
	heard, alive := e.HeardAt(now, s.ttl)
	if !alive {
		return nil
	}
	if !ok {
		e = e.Clone()
		s.entries[e.Hostname] = &trackedEntry{entry: e, seenAt: heard}
		return &MonitorEvent{At: now, Kind: ChangeAdded, Entry: e.Clone()}
	}
	// A repeat still renews the entry and may carry another conflict marker.
	repeat := cur.entry.Origin == e.Origin && registry.CompareRuns(e, cur.entry) == 0 && e.Seq == cur.entry.Seq
	if !repeat && !registry.Supersedes(e, cur.entry) {
		return nil
	}
	if repeat && heard.Before(cur.seenAt) {
		// The relay's conflict observation is independent of the origin's age.
		conflict := e.Conflict
		e, heard = cur.entry, cur.seenAt
		e.Conflict = conflict
	}
	old := cur.entry
	cur.entry = e.Clone()
	cur.seenAt = heard
	if ContentEqual(old, e) {
		return nil
	}
	prev := old.Clone()
	return &MonitorEvent{At: now, Kind: ChangeUpdated, Entry: e.Clone(), Prev: &prev}
}

// DescribeChange summarizes what differs between prev and cur, e.g.
// "8080 closed->open", "ips 10.0.0.1->10.0.0.2", "restarted".
func DescribeChange(prev, cur registry.Entry) []string {
	var out []string
	if prev.Origin != cur.Origin {
		out = append(out, "origin "+prev.Origin+"->"+cur.Origin)
	} else if !prev.StartedAt.IsZero() && cur.StartedAt.After(prev.StartedAt) {
		out = append(out, "restarted")
	}
	if a, b := ipStrings(prev.IPs), ipStrings(cur.IPs); !sameStrings(a, b) {
		out = append(out, "ips "+joinOrDash(a)+"->"+joinOrDash(b))
	}
	before := map[uint16]string{}
	for _, s := range prev.Services {
		before[s.Port] = s.State
	}
	after := map[uint16]bool{}
	for _, s := range cur.Services {
		after[s.Port] = true
		was, ok := before[s.Port]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%d added (%s)", s.Port, s.State))
		case was != s.State:
			out = append(out, fmt.Sprintf("%d %s->%s", s.Port, was, s.State))
		}
	}
	for _, s := range prev.Services {
		if !after[s.Port] {
			out = append(out, fmt.Sprintf("%d removed", s.Port))
		}
	}
	if a, b := ConflictReason(prev), ConflictReason(cur); a != b {
		switch {
		case b == "":
			out = append(out, "conflict cleared")
		default:
			out = append(out, "conflict "+b)
		}
	}
	if prev.Domain != cur.Domain {
		out = append(out, "domain "+joinOrDash([]string{prev.Domain})+"->"+joinOrDash([]string{cur.Domain}))
	}
	return out
}

func joinOrDash(s []string) string {
	j := strings.Join(s, ",")
	if j == "" {
		return "-"
	}
	return j
}

// applyAnnounce applies an entry announced by its own origin. Origins never
// annotate themselves, so a conflict learned from the last snapshot is kept
// until the next snapshot says otherwise.
func (s *monitorState) applyAnnounce(e registry.Entry, now time.Time) *MonitorEvent {
	if cur, ok := s.entries[e.Hostname]; ok && cur.entry.Origin == e.Origin {
		e.Conflict = cur.entry.Conflict.Clone()
	}
	return s.apply(e, now)
}

func (s *monitorState) applySnapshot(entries []registry.Entry, now time.Time) []MonitorEvent {
	var events []MonitorEvent
	for _, e := range entries {
		if ev := s.apply(e, now); ev != nil {
			events = append(events, *ev)
		}
	}
	sortEvents(events)
	return events
}

func (s *monitorState) removeOrigin(origin string, now time.Time) []MonitorEvent {
	var events []MonitorEvent
	for host, te := range s.entries {
		if te.entry.Origin != origin {
			continue
		}
		events = append(events, MonitorEvent{At: now, Kind: ChangeRemoved, Entry: te.entry.Clone()})
		delete(s.entries, host)
	}
	sortEvents(events)
	return events
}

func (s *monitorState) expire(now time.Time) []MonitorEvent {
	var events []MonitorEvent
	for host, te := range s.entries {
		if now.Sub(te.seenAt) >= te.entry.TTL(s.ttl) {
			events = append(events, MonitorEvent{At: now, Kind: ChangeRemoved, Entry: te.entry.Clone()})
			delete(s.entries, host)
		}
	}
	sortEvents(events)
	return events
}

func (s *monitorState) list() []registry.Entry {
	out := make([]registry.Entry, 0, len(s.entries))
	for _, te := range s.entries {
		out = append(out, te.entry.Clone())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out
}

func sortEvents(events []MonitorEvent) {
	sort.Slice(events, func(i, j int) bool {
		if events[i].Entry.Hostname != events[j].Entry.Hostname {
			return events[i].Entry.Hostname < events[j].Entry.Hostname
		}
		return events[i].Kind < events[j].Kind
	})
}

// Watch monitors the registry without publishing or answering requests. It
// listens for sync announcements/bye messages, starts with a snapshot, and
// reconciles with a periodic snapshot to recover from lost announcements.
func Watch(ctx context.Context, opt Options, wopt WatchOptions, onChange func(MonitorUpdate)) error {
	if wopt.Interval <= 0 {
		wopt.Interval = DefaultWatchInterval
	}
	if wopt.TTL <= 0 {
		wopt.TTL = 90 * time.Second
	}
	tr, err := sync.NewPassiveTransport(opt.Iface, opt.Group, opt.SyncPort)
	if err != nil {
		return err
	}
	msgs := make(chan sync.Message, 64)
	done := make(chan struct{})
	go readSyncMessages(ctx, tr, msgs, done)
	defer func() {
		tr.Close()
		<-done
	}()

	st := newMonitorState(wopt.TTL)
	var lastSync time.Time
	entries, fetchErr := Fetch(opt)
	now := time.Now()
	if fetchErr == nil {
		st.applySnapshot(entries, now)
		lastSync = now
	}
	onChange(MonitorUpdate{At: now, SyncedAt: lastSync, Entries: st.list()})

	syncTick := time.NewTicker(wopt.Interval)
	defer syncTick.Stop()
	expireTick := time.NewTicker(5 * time.Second)
	defer expireTick.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case m := <-msgs:
			now := time.Now()
			var events []MonitorEvent
			switch m.Type {
			case sync.TypeAnnounce:
				for _, e := range m.Entries {
					if e.Origin != m.Origin {
						continue
					}
					if ev := st.applyAnnounce(e, now); ev != nil {
						events = append(events, *ev)
					}
				}
			case sync.TypeSnapshot:
				events = append(events, st.applySnapshot(m.Entries, now)...)
			case sync.TypeBye:
				events = append(events, st.removeOrigin(m.Origin, now)...)
			}
			sortEvents(events)
			if len(events) > 0 {
				onChange(MonitorUpdate{At: now, SyncedAt: lastSync, Events: events, Entries: st.list()})
			}
		case <-syncTick.C:
			entries, err := Fetch(opt)
			if err != nil {
				continue
			}
			now := time.Now()
			events := st.applySnapshot(entries, now)
			lastSync = now
			onChange(MonitorUpdate{At: now, SyncedAt: lastSync, Events: events, Entries: st.list()})
		case <-expireTick.C:
			now := time.Now()
			events := st.expire(now)
			if len(events) > 0 {
				onChange(MonitorUpdate{At: now, SyncedAt: lastSync, Events: events, Entries: st.list()})
			}
		}
	}
}

func readSyncMessages(ctx context.Context, tr *sync.Transport, out chan<- sync.Message, done chan<- struct{}) {
	defer close(done)
	buf := make([]byte, 9000)
	for {
		n, _, err := tr.Conn().ReadFromUDP(buf)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			default:
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		m, err := sync.Decode(buf[:n])
		if err != nil {
			continue
		}
		switch m.Type {
		case sync.TypeAnnounce, sync.TypeSnapshot, sync.TypeBye:
		default:
			continue
		}
		select {
		case out <- m:
		case <-ctx.Done():
			return
		}
	}
}
