package client

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/sync"
	"github.com/wjzhangq/mdns/internal/testnet"
)

func TestContentEqualIgnoresExpiryAndIPOrder(t *testing.T) {
	now := time.Now()
	a := registry.Entry{
		Origin: "o", Hostname: "dev", Seq: 1, UpdatedAt: now,
		IPs:       []net.IP{net.ParseIP("192.0.2.1"), net.ParseIP("192.0.2.2")},
		ExpiresAt: now.Add(time.Minute),
	}
	b := a.Clone()
	b.ExpiresAt = now.Add(time.Hour)
	b.IPs = []net.IP{net.ParseIP("192.0.2.2"), net.ParseIP("192.0.2.1")}
	if !ContentEqual(a, b) {
		t.Fatal("expiry and IP ordering should not count as changes")
	}
	b.Services = []registry.Service{{Port: 8080, State: "open"}}
	if ContentEqual(a, b) {
		t.Fatal("service changes should count")
	}
}

func TestMonitorStateLifecycle(t *testing.T) {
	now := time.Now()
	st := newMonitorState(90 * time.Second)
	e := registry.Entry{
		Origin: "o1", Hostname: "dev-01", Seq: 1, UpdatedAt: now,
		IPs: []net.IP{net.ParseIP("192.0.2.1")},
	}
	if ev := st.apply(e, now); ev == nil || ev.Kind != ChangeAdded {
		t.Fatalf("expected added event, got %+v", ev)
	}

	// Same sequence is a periodic announce/refresh: TTL extends, no event.
	if ev := st.apply(e, now.Add(30*time.Second)); ev != nil {
		t.Fatalf("refresh should not emit an event, got %+v", ev)
	}
	if got := len(st.expire(now.Add(100 * time.Second))); got != 0 {
		t.Fatalf("refresh should have extended TTL, expired %d", got)
	}

	// Higher sequence with a new IP is an update.
	upd := e
	upd.Seq = 2
	upd.UpdatedAt = now.Add(40 * time.Second)
	upd.IPs = []net.IP{net.ParseIP("192.0.2.9")}
	if ev := st.apply(upd, now.Add(40*time.Second)); ev == nil || ev.Kind != ChangeUpdated {
		t.Fatalf("expected updated event, got %+v", ev)
	}
	// Stale lower sequence is ignored.
	stale := e
	stale.Seq = 1
	if ev := st.apply(stale, now.Add(45*time.Second)); ev != nil {
		t.Fatalf("stale entry should be ignored, got %+v", ev)
	}
	if list := st.list(); len(list) != 1 || list[0].IPs[0].String() != "192.0.2.9" {
		t.Fatalf("unexpected state: %+v", list)
	}

	// Bye removes by origin.
	events := st.removeOrigin("o1", now.Add(50*time.Second))
	if len(events) != 1 || events[0].Kind != ChangeRemoved {
		t.Fatalf("expected removed event, got %+v", events)
	}
	if len(st.list()) != 0 {
		t.Fatalf("state should be empty: %+v", st.list())
	}
}

func TestMonitorRestartAndChangeDescription(t *testing.T) {
	now := time.Now()
	st := newMonitorState(90 * time.Second)
	e := registry.Entry{
		Origin: "o1", Hostname: "dev", Seq: 9, StartedAt: now.Add(-time.Hour), UpdatedAt: now,
		IPs:      []net.IP{net.ParseIP("192.0.2.1")},
		Services: []registry.Service{{Port: 8080, State: "closed"}, {Port: 22, State: "open"}},
	}
	st.apply(e, now)
	restarted := e.Clone()
	restarted.Seq = 1
	restarted.StartedAt = now
	restarted.IPs = []net.IP{net.ParseIP("192.0.2.2")}
	restarted.Services = []registry.Service{{Port: 8080, State: "open"}}
	ev := st.apply(restarted, now)
	if ev == nil || ev.Kind != ChangeUpdated || ev.Prev == nil {
		t.Fatalf("restart with lower seq should update, got %+v", ev)
	}
	got := DescribeChange(*ev.Prev, ev.Entry)
	want := []string{"restarted", "ips 192.0.2.1->192.0.2.2", "8080 closed->open", "22 removed"}
	if len(got) != len(want) {
		t.Fatalf("DescribeChange = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("DescribeChange = %v, want %v", got, want)
		}
	}
}

func TestApplyAnnounceKeepsSnapshotConflict(t *testing.T) {
	now := time.Now()
	st := newMonitorState(90 * time.Second)
	e := registry.Entry{Origin: "o1", Hostname: "dev", Seq: 1, UpdatedAt: now,
		Conflict: &registry.Conflict{Reason: registry.ConflictDuplicate}}
	st.apply(e, now)
	plain := e.Clone()
	plain.Conflict = nil
	if ev := st.applyAnnounce(plain, now); ev != nil {
		t.Fatalf("announce without annotation must not clear conflict, got %+v", ev)
	}
	if st.list()[0].Conflict == nil {
		t.Fatal("conflict lost")
	}
}

func TestMonitorStateExpiresAndOriginTie(t *testing.T) {
	now := time.Now()
	st := newMonitorState(10 * time.Second)
	e := registry.Entry{Origin: "b", Hostname: "dev", Seq: 3, UpdatedAt: now}
	if ev := st.apply(e, now); ev == nil || ev.Kind != ChangeAdded {
		t.Fatalf("expected added, got %+v", ev)
	}
	// Same seq: higher origin wins.
	worse := registry.Entry{Origin: "a", Hostname: "dev", Seq: 3, UpdatedAt: now}
	if ev := st.apply(worse, now); ev != nil {
		t.Fatalf("lower origin tie should be ignored, got %+v", ev)
	}
	better := registry.Entry{Origin: "c", Hostname: "dev", Seq: 3, UpdatedAt: now}
	if ev := st.apply(better, now); ev == nil || ev.Kind != ChangeUpdated {
		t.Fatalf("higher origin tie should update, got %+v", ev)
	}
	events := st.expire(now.Add(11 * time.Second))
	if len(events) != 1 || events[0].Kind != ChangeRemoved {
		t.Fatalf("expected expiry removal, got %+v", events)
	}
}

func TestWatchReportsEvents(t *testing.T) {
	ifi := testnet.Iface(t)
	const port = 15458
	group := "224.0.0.251"

	node := sync.NewNode(sync.NodeConfig{
		Origin: "watch-origin", Registry: registry.New(30 * time.Second), Group: group, Port: port,
		Respond: true, Interval: time.Second, TTL: 30 * time.Second,
	})
	if err := node.SetInterfaces([]net.Interface{*ifi}); err != nil {
		t.Fatal(err)
	}
	defer node.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updates := make(chan MonitorUpdate, 32)
	go func() {
		_ = Watch(ctx, Options{
			Iface: ifi, Group: group, SyncPort: port, Timeout: 300 * time.Millisecond,
		}, WatchOptions{Interval: 300 * time.Millisecond, TTL: 5 * time.Second}, func(u MonitorUpdate) {
			select {
			case updates <- u:
			default:
			}
		})
	}()

	waitEvent := func(kind, host string) {
		t.Helper()
		deadline := time.After(4 * time.Second)
		for {
			select {
			case u := <-updates:
				for _, ev := range u.Events {
					if ev.Kind == kind && ev.Entry.Hostname == host {
						return
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s %s", kind, host)
			}
		}
	}

	// Wait for the initial snapshot so later events are not swallowed by it.
	select {
	case <-updates:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for monitor initial snapshot")
	}

	now := time.Now()
	node.SetLocal(registry.Entry{
		Hostname: "dev-watch", Seq: 0, UpdatedAt: now,
		IPs: []net.IP{net.ParseIP("192.0.2.10")},
	}, now)
	waitEvent(ChangeAdded, "dev-watch")

	node.SetLocal(registry.Entry{
		Hostname: "dev-watch",
		IPs:      []net.IP{net.ParseIP("192.0.2.11")},
	}, now.Add(time.Second))
	waitEvent(ChangeUpdated, "dev-watch")

	node.Close()
	waitEvent(ChangeRemoved, "dev-watch")
}

func TestMonitorSnapshotRemainingTTL(t *testing.T) {
	now := time.Now()
	st := newMonitorState(10 * time.Second)
	e := registry.Entry{Origin: "o", Hostname: "dev", Seq: 1, TTLMs: 20_000, AgeMs: 18_000}
	if events := st.applySnapshot([]registry.Entry{e}, now); len(events) != 1 || !events[0].At.Equal(now) {
		t.Fatalf("expected addition at receipt: %+v", events)
	}
	e.AgeMs, e.TTLMs = 19_000, 0
	st.applySnapshot([]registry.Entry{e}, now.Add(time.Second))
	if gone := st.expire(now.Add(2 * time.Second)); len(gone) != 1 {
		t.Fatal("repeated snapshot extended the publisher's remaining TTL")
	}
}

func TestMonitorDropsExpiredSnapshot(t *testing.T) {
	now := time.Now()
	st := newMonitorState(10 * time.Second)
	e := registry.Entry{Origin: "o", Hostname: "dev", Seq: 1, AgeMs: 10_000}
	if events := st.applySnapshot([]registry.Entry{e}, now); len(events) != 0 || len(st.list()) != 0 {
		t.Fatal("added an expired snapshot")
	}
}

func TestMonitorStaleRepeatAfterFreshAnnouncement(t *testing.T) {
	now := time.Now()
	st := newMonitorState(10 * time.Second)
	e := registry.Entry{Origin: "o", Hostname: "dev", Seq: 1, AgeMs: 9_000}
	st.apply(e, now)
	e.AgeMs = 0
	st.applyAnnounce(e, now.Add(time.Second))
	e.AgeMs = 8_000
	st.applySnapshot([]registry.Entry{e}, now.Add(2*time.Second))
	if len(st.expire(now.Add(10*time.Second))) != 0 || len(st.expire(now.Add(11*time.Second))) != 1 {
		t.Fatal("stale repeat changed the fresh announcement's expiry")
	}
}

func TestMonitorKeepsPublisherTTL(t *testing.T) {
	st := newMonitorState(90 * time.Second)
	now := time.Now()
	e := registry.Entry{Origin: "o", Hostname: "slow", Seq: 1}
	st.apply(e, now) // relayed by an older version
	e.TTLMs = (10 * time.Minute).Milliseconds()
	st.apply(e, now)
	e.TTLMs, e.Seq = 0, 2
	st.apply(e, now)
	if gone := st.expire(now.Add(5 * time.Minute)); len(gone) != 0 {
		t.Fatalf("expired before the publisher's TTL: %+v", gone)
	}
}
