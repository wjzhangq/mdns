package refresh

import (
	"context"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

type recorder struct {
	mu      sync.Mutex
	sent    [][]string
	lookups []string
}

func (r *recorder) send(fqdns []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, append([]string(nil), fqdns...))
	return nil
}

func (r *recorder) lookup(_ context.Context, fqdn string) ([]net.IP, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lookups = append(r.lookups, fqdn)
	return nil, nil
}

func TestTickRefreshesNewChangedAndRenewedHosts(t *testing.T) {
	reg := registry.New(time.Hour)
	now := time.Now()
	reg.Apply(registry.Entry{Origin: "a", Hostname: "dev-a", Seq: 1, IPs: []net.IP{net.ParseIP("10.0.0.1")}}, now)
	reg.Apply(registry.Entry{Origin: "b", Hostname: "dev-b", Seq: 1, IPs: []net.IP{net.ParseIP("10.0.0.2")}}, now)
	rec := &recorder{}
	r := New(Config{Registry: reg, Send: rec.send, Lookup: rec.lookup, Renew: time.Minute})

	if got := r.Tick(now); !reflect.DeepEqual(got, []string{"dev-a", "dev-b"}) {
		t.Fatalf("first tick = %v", got)
	}
	if !reflect.DeepEqual(rec.sent[0], []string{"dev-a.local", "dev-b.local"}) {
		t.Fatalf("sent = %v", rec.sent)
	}
	r.Wait()
	if len(rec.lookups) != 2 {
		t.Fatalf("lookups = %v", rec.lookups)
	}
	if got := r.Tick(now.Add(time.Second)); got != nil {
		t.Fatalf("nothing should be due, got %v", got)
	}

	reg.Apply(registry.Entry{Origin: "b", Hostname: "dev-b", Seq: 2, IPs: []net.IP{net.ParseIP("10.0.0.3")}}, now)
	if got := r.Tick(now.Add(2 * time.Second)); !reflect.DeepEqual(got, []string{"dev-b"}) {
		t.Fatalf("ip change tick = %v", got)
	}
	if got := r.Tick(now.Add(61 * time.Second)); !reflect.DeepEqual(got, []string{"dev-a"}) {
		t.Fatalf("renew tick = %v", got)
	}
}

func TestSlowLookupsDoNotDelayTicks(t *testing.T) {
	reg := registry.New(time.Hour)
	now := time.Now()
	reg.Apply(registry.Entry{Origin: "a", Hostname: "slow", Seq: 1}, now)
	release := make(chan struct{})
	var calls int
	var mu sync.Mutex
	rec := &recorder{}
	r := New(Config{Registry: reg, Send: rec.send, Renew: time.Second, Lookup: func(ctx context.Context, _ string) ([]net.IP, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	}})
	start := time.Now()
	r.Tick(now)
	r.Tick(now.Add(2 * time.Second)) // renewal while the first lookup hangs
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("ticks blocked on lookups for %v", d)
	}
	if len(rec.sent) != 2 {
		t.Fatalf("multicast refresh skipped: %v", rec.sent)
	}
	close(release)
	r.Wait()
	if calls != 1 {
		t.Fatalf("duplicate lookup for an in-flight host: %d calls", calls)
	}
}

func TestLookupsSkippedByFullPoolRetryNextTick(t *testing.T) {
	reg := registry.New(time.Hour)
	now := time.Now()
	for i := 0; i < maxLookups+2; i++ {
		h := string(rune('a' + i))
		reg.Apply(registry.Entry{Origin: h, Hostname: h, Seq: 1}, now)
	}
	release := make(chan struct{})
	rec := &recorder{}
	r := New(Config{Registry: reg, Send: rec.send, Lookup: func(ctx context.Context, fqdn string) ([]net.IP, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return rec.lookup(ctx, fqdn)
	}})
	r.Tick(now)
	if got := r.Tick(now.Add(time.Second)); got != nil {
		t.Fatalf("multicast must not be re-sent for hosts waiting on a lookup, got %v", got)
	}
	close(release)
	r.Wait()
	r.Tick(now.Add(2 * time.Second))
	r.Wait()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.sent) != 1 || len(rec.lookups) != maxLookups+2 {
		t.Fatalf("sent=%d lookups=%d, want 1 and %d", len(rec.sent), len(rec.lookups), maxLookups+2)
	}
}

func TestNotifyRefreshesBeforeNextTick(t *testing.T) {
	reg := registry.New(time.Hour)
	rec := &recorder{}
	r := New(Config{Registry: reg, Send: rec.send, Lookup: rec.lookup, Renew: time.Minute})
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(stop)
	}()
	time.Sleep(50 * time.Millisecond) // let the initial tick finish
	reg.Apply(registry.Entry{Origin: "a", Hostname: "dev-a", Seq: 1}, time.Now())
	r.Notify()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		rec.mu.Lock()
		sent := len(rec.sent)
		rec.mu.Unlock()
		if sent > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stop)
	<-done
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.sent) != 1 || !reflect.DeepEqual(rec.sent[0], []string{"dev-a.local"}) {
		t.Fatalf("wake did not refresh in time: %v", rec.sent)
	}
}

func TestTickLimitsBatchAndForgetsRemovedHosts(t *testing.T) {
	reg := registry.New(time.Hour)
	now := time.Now()
	for _, h := range []string{"a", "b", "c"} {
		reg.Apply(registry.Entry{Origin: h, Hostname: h, Seq: 1}, now)
	}
	rec := &recorder{}
	r := New(Config{Registry: reg, Send: rec.send, Lookup: rec.lookup, MaxPerTick: 2})
	if got := r.Tick(now); len(got) != 2 {
		t.Fatalf("first tick = %v", got)
	}
	if got := r.Tick(now); !reflect.DeepEqual(got, []string{"c"}) {
		t.Fatalf("remainder tick = %v", got)
	}
	reg.RemoveOrigin("a")
	r.Due(reg.List(), now)
	if _, ok := r.known["a"]; ok {
		t.Fatal("removed host should be forgotten")
	}
}
