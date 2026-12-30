package registry

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestApplyDropsNonIPv4AndKeepsHost(t *testing.T) {
	r := New(time.Minute)
	now := time.Now()
	if !r.Apply(Entry{
		Origin:   "o1",
		Hostname: "dev-01",
		IPs:      []net.IP{net.ParseIP("fd20::1"), net.ParseIP("192.168.1.20")},
		Seq:      1,
	}, now) {
		t.Fatal("snapshot that mixes IPv4 and fd20 should be applied")
	}
	got := r.Find("dev-01")
	if len(got) != 1 || got[0].Hostname != "dev-01" {
		t.Fatalf("host entry = %+v", got)
	}
	if len(got[0].IPs) != 1 || got[0].IPs[0].String() != "192.168.1.20" || got[0].IPs[0].To4() == nil {
		t.Fatalf("ips = %v, want only 192.168.1.20", got[0].IPs)
	}
}

func TestApplySeqAndConflict(t *testing.T) {
	r := New(time.Minute)
	now := time.Now()
	a := Entry{Origin: "o1", Hostname: "dev-01", IPs: []net.IP{net.ParseIP("10.0.0.1")}, Seq: 2}
	if !r.Apply(a, now) {
		t.Fatal("first apply should win")
	}
	if r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 2}, now) {
		t.Fatal("same seq should be ignored")
	}
	if r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 1}, now) {
		t.Fatal("lower seq should be ignored")
	}
	b := Entry{Origin: "o2", Hostname: "dev-01", Seq: 3}
	if !r.Apply(b, now) {
		t.Fatal("different origin with higher seq should win")
	}
	got := r.Find("dev-01.local")
	if len(got) != 1 || got[0].Origin != "o2" {
		t.Fatalf("unexpected entry: %+v", got)
	}
}

func TestExpireAndRemoveOrigin(t *testing.T) {
	r := New(10 * time.Second)
	now := time.Now()
	r.Apply(Entry{Origin: "o1", Hostname: "a", Seq: 1}, now)
	r.Apply(Entry{Origin: "o2", Hostname: "b", Seq: 1}, now)
	r.RemoveOrigin("o1")
	if len(r.List()) != 1 || r.List()[0].Hostname != "b" {
		t.Fatalf("remove origin failed: %+v", r.List())
	}
	r.Expire(now.Add(11 * time.Second))
	if len(r.List()) != 0 {
		t.Fatalf("expire failed: %+v", r.List())
	}
}

func TestFind(t *testing.T) {
	r := New(time.Minute)
	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Domain: "dev-01.corp", DisplayName: "Build 01", OSHostname: "macbook", Seq: 1}, time.Now())
	for _, q := range []string{"dev-01", "dev-01.local", "DEV-01.CORP", "build 01", "macbook"} {
		if len(r.Find(q)) != 1 {
			t.Errorf("query %q should match", q)
		}
	}
	if len(r.Find("nope")) != 0 {
		t.Errorf("unexpected match")
	}
}

func TestRefreshExtendsTTL(t *testing.T) {
	r := New(10 * time.Second)
	now := time.Now()
	r.Apply(Entry{Origin: "o1", Hostname: "a", Seq: 1}, now)
	if !r.Refresh("o1", now.Add(6*time.Second)) {
		t.Fatal("refresh should report true")
	}
	if r.Refresh("missing", now) {
		t.Fatal("refresh for unknown origin should report false")
	}
	// Entry now expires at now+16s; expiring at now+12s must keep it.
	r.Expire(now.Add(12 * time.Second))
	if len(r.List()) != 1 {
		t.Fatalf("refreshed entry expired early: %+v", r.List())
	}
	r.Expire(now.Add(17 * time.Second))
	if len(r.List()) != 0 {
		t.Fatalf("entry should expire after refreshed TTL: %+v", r.List())
	}
}

func TestApplyRejectsOverflowingAge(t *testing.T) {
	r := New(time.Minute)
	if r.Apply(Entry{Origin: "o", Hostname: "dev", AgeMs: 1<<63 - 1}, time.Now()) {
		t.Fatal("overflowing age treated as fresh")
	}
}

func TestTouchRejectsPreviousRun(t *testing.T) {
	now := time.Now()
	r := New(10 * time.Second)
	e := Entry{Origin: "o", Hostname: "dev", Seq: 1, StartedAt: now}
	r.Apply(e, now)
	e.StartedAt = now.Add(-time.Hour)
	if r.Touch(e, now.Add(8*time.Second)) {
		t.Fatal("previous run refreshed the current run with a reused sequence")
	}
	r.Expire(now.Add(11 * time.Second))
	if len(r.List()) != 0 {
		t.Fatal("previous run extended expiry")
	}
}

func TestTouchRefreshesRepeatedEntry(t *testing.T) {
	r := New(10 * time.Second)
	now := time.Now()
	e := Entry{Origin: "o1", Hostname: "a", Seq: 3}
	r.Apply(e, now)
	if r.Touch(Entry{Origin: "o1", Hostname: "a", Seq: 2}, now.Add(8*time.Second)) {
		t.Fatal("older seq must not refresh")
	}
	if r.Touch(Entry{Origin: "o2", Hostname: "a", Seq: 3}, now.Add(8*time.Second)) {
		t.Fatal("other origin must not refresh")
	}
	if !r.Touch(e, now.Add(8*time.Second)) {
		t.Fatal("repeated entry should refresh")
	}
	r.Expire(now.Add(15 * time.Second))
	if len(r.List()) != 1 {
		t.Fatal("touched entry expired early")
	}
}

func TestDuplicateHostnameIsMarkedNotBlocked(t *testing.T) {
	r := New(time.Minute)
	now := time.Now()
	var reported []string
	r.SetOnConflict(func(host string, c Conflict) { reported = append(reported, host+":"+c.Reason) })

	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 5, IPs: []net.IP{net.ParseIP("10.0.0.1")}}, now)
	if r.List()[0].Conflict != nil {
		t.Fatal("single claim must not be a conflict")
	}
	// A lower-seq claimant loses the merge but is still recorded.
	if r.Apply(Entry{Origin: "o2", Hostname: "dev-01", Seq: 1, IPs: []net.IP{net.ParseIP("10.0.0.9")}}, now) {
		t.Fatal("merge rule must be unchanged")
	}
	got := r.List()[0]
	if got.Origin != "o1" || got.Conflict == nil || got.Conflict.Reason != ConflictDuplicate || len(got.Conflict.Claims) != 2 {
		t.Fatalf("expected duplicate conflict on o1 entry, got %+v", got)
	}
	r.Apply(Entry{Origin: "o2", Hostname: "dev-01", Seq: 1}, now.Add(time.Second))
	if len(reported) != 1 || reported[0] != "dev-01:"+ConflictDuplicate {
		t.Fatalf("callback should fire once, got %v", reported)
	}
	if hosts := r.Conflicts(); len(hosts) != 1 || hosts[0] != "dev-01" {
		t.Fatalf("Conflicts() = %v", hosts)
	}

	// Once the second claimant stops announcing, the conflict clears.
	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 6}, now.Add(2*time.Minute))
	r.Expire(now.Add(2 * time.Minute))
	if c := r.List()[0].Conflict; c != nil {
		t.Fatalf("stale claim should clear conflict, got %+v", c)
	}
}

func TestSeqJumpIsMarked(t *testing.T) {
	r := New(time.Minute)
	now := time.Now()
	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 3}, now)
	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 4}, now)
	if r.List()[0].Conflict != nil {
		t.Fatal("normal increment must not be flagged")
	}
	if !r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 4 + SeqJumpThreshold + 1}, now) {
		t.Fatal("seq jump must still be accepted")
	}
	if c := r.List()[0].Conflict; c == nil || c.Reason != ConflictSeqJump {
		t.Fatalf("expected seq-jump, got %+v", c)
	}
}

func TestRestartedOriginReplacesStaleEntry(t *testing.T) {
	r := New(time.Minute)
	now := time.Now()
	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 40, StartedAt: now.Add(-time.Hour)}, now)
	if r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 1, StartedAt: now.Add(-time.Hour)}, now) {
		t.Fatal("same run with lower seq must be rejected")
	}
	if !r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 1, StartedAt: now}, now) {
		t.Fatal("a restarted daemon must replace its stale entry")
	}
	if r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 41, StartedAt: now.Add(-time.Hour)}, now) {
		t.Fatal("a delayed message from the earlier run must not win on seq")
	}
	if got := r.List()[0]; got.Seq != 1 || got.Conflict != nil {
		t.Fatalf("got %+v", got)
	}
	// A later jump within the new run is still flagged.
	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 2 + SeqJumpThreshold, StartedAt: now}, now)
	if c := r.List()[0].Conflict; c == nil || c.Reason != ConflictSeqJump {
		t.Fatalf("expected seq-jump, got %+v", c)
	}
}

func TestLocalClaimStaysLiveWhileRefreshed(t *testing.T) {
	r := New(time.Minute)
	now := time.Now().Add(-90 * time.Second) // Find judges claims against the real clock
	r.Apply(Entry{Origin: "self", Hostname: "dev", Seq: 1}, now)
	remote := Entry{Origin: "other", Hostname: "dev", Seq: 1}
	r.Apply(remote, now)
	for _, d := range []time.Duration{40 * time.Second, 80 * time.Second} {
		r.Refresh("self", now.Add(d))
		r.Apply(remote, now.Add(d))
	}
	if c := r.Find("dev")[0].Conflict; c == nil || c.Reason != ConflictDuplicate {
		t.Fatalf("duplicate claim lost while both claimants are live: %+v", c)
	}
}

func TestRelayedAgeBoundsLifetime(t *testing.T) {
	r := New(90 * time.Second)
	now := time.Now()
	if r.Apply(Entry{Origin: "o1", Hostname: "dead", Seq: 1, AgeMs: 90_000}, now) {
		t.Fatal("an entry not heard for a full TTL must be rejected")
	}
	r.Apply(Entry{Origin: "o1", Hostname: "dev", Seq: 1, AgeMs: 60_000}, now)
	// A relay that heard the origin even longer ago must not extend it.
	if r.Touch(Entry{Origin: "o1", Hostname: "dev", Seq: 1, AgeMs: 70_000}, now.Add(time.Second)) {
		t.Fatal("older relayed sighting must not refresh")
	}
	r.Expire(now.Add(31 * time.Second))
	if len(r.List()) != 0 {
		t.Fatalf("relayed entry should expire 90s after it was last heard: %+v", r.List())
	}

	r.Apply(Entry{Origin: "o2", Hostname: "live", Seq: 1}, now)
	if got := r.List()[0].AgeMs; got != 0 && got > 1000 {
		t.Fatalf("fresh entry age = %dms", got)
	}
}

func TestApplyIgnoresWireConflict(t *testing.T) {
	r := New(time.Minute)
	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 1, Conflict: &Conflict{Reason: ConflictDuplicate}}, time.Now())
	if c := r.List()[0].Conflict; c != nil {
		t.Fatalf("conflict from the wire must not be trusted, got %+v", c)
	}
}

func TestReturnedEntriesAreCopies(t *testing.T) {
	r := New(time.Minute)
	r.Apply(Entry{Origin: "o1", Hostname: "dev-01", Seq: 1, Services: []Service{{Port: 8080, Types: []string{"http"}, State: "open"}}}, time.Now())
	r.List()[0].Services[0].Types[0] = "mutated"
	if got := r.List()[0].Services[0].Types[0]; got != "http" {
		t.Fatalf("registry was changed through a returned entry: %q", got)
	}
}

func TestLookupMatchesOnlyLiveHostnames(t *testing.T) {
	now := time.Now()
	r := New(time.Minute)
	r.Apply(Entry{Origin: "a", Hostname: "Dev-01", Domain: "github.com", DisplayName: "nas", OSHostname: "box", Seq: 1, IPs: []net.IP{net.IPv4(10, 0, 0, 1)}}, now)
	if ips, ok := r.Lookup("dev-01", now); !ok || len(ips) != 1 || ips[0].String() != "10.0.0.1" {
		t.Fatalf("lookup = %v %v", ips, ok)
	}
	for _, name := range []string{"github.com", "nas", "box", "dev-01.local", ""} {
		if _, ok := r.Lookup(name, now); ok {
			t.Errorf("%q must not match", name)
		}
	}
	if _, ok := r.Lookup("dev-01", now.Add(2*time.Minute)); ok {
		t.Error("expired entry returned")
	}
}

// Lookup serves every DNS query, so its cost must not grow with the registry.
func TestLookupAllocatesOnlyTheResult(t *testing.T) {
	now := time.Now()
	r := New(time.Minute)
	for i := range 50 {
		r.Apply(Entry{Origin: fmt.Sprint("o", i), Hostname: fmt.Sprint("h", i), Seq: 1, IPs: []net.IP{net.IPv4(10, 0, 0, byte(i))}}, now)
	}
	if n := testing.AllocsPerRun(10, func() { r.Lookup("h7", now) }); n > 1 {
		t.Fatalf("Lookup made %v allocations", n)
	}
}

func TestLenAndOrigins(t *testing.T) {
	now := time.Now()
	r := New(time.Minute)
	r.Apply(Entry{Origin: "a", Hostname: "one", Seq: 1}, now)
	r.Apply(Entry{Origin: "a", Hostname: "two", Seq: 1}, now)
	r.Apply(Entry{Origin: "b", Hostname: "three", Seq: 1}, now)
	if got := r.Origins(); r.Len() != 3 || len(got) != 2 || !got["a"] || !got["b"] {
		t.Fatalf("len = %d, origins = %v", r.Len(), got)
	}
}

func TestEntryTTLOverridesReceiver(t *testing.T) {
	now := time.Now()
	r := New(90 * time.Second)
	slow := Entry{Origin: "slow", Hostname: "slow", Seq: 1, TTLMs: (9 * time.Minute).Milliseconds()}
	quick := Entry{Origin: "quick", Hostname: "quick", Seq: 1, TTLMs: (15 * time.Second).Milliseconds()}
	legacy := Entry{Origin: "legacy", Hostname: "legacy", Seq: 1}
	for _, e := range []Entry{slow, quick, legacy} {
		r.Apply(e, now)
	}
	names := func(at time.Duration) string {
		r.Expire(now.Add(at))
		var out []string
		for _, e := range r.List() {
			out = append(out, e.Hostname)
		}
		return strings.Join(out, ",")
	}
	if got := names(20 * time.Second); got != "legacy,slow" {
		t.Errorf("after 20s: %s", got)
	}
	// A relay running an older version drops ttl_ms; the known value stays.
	stripped := slow
	stripped.TTLMs = 0
	if !r.Touch(stripped, now.Add(60*time.Second)) {
		t.Error("repeated entry not refreshed")
	}
	if got := names(8 * time.Minute); got != "slow" {
		t.Errorf("after 8m: %s", got)
	}
	if got := names(11 * time.Minute); got != "" {
		t.Errorf("after 11m: %s", got)
	}
}

func TestEntryTTLIsBounded(t *testing.T) {
	for ms, want := range map[int64]time.Duration{0: time.Minute, -5: time.Minute, 1: MinTTL, 1 << 62: maxTTL, 60_000: time.Minute} {
		if got := (Entry{TTLMs: ms}).TTL(time.Minute); got != want {
			t.Errorf("ttl_ms %d = %v, want %v", ms, got, want)
		}
	}
}

func TestSlowClaimantsStayConflicted(t *testing.T) {
	now := time.Now().Add(-4 * time.Minute)
	r := New(90 * time.Second)
	ttl := (9 * time.Minute).Milliseconds()
	r.Apply(Entry{Origin: "a", Hostname: "dev", Seq: 1, TTLMs: ttl}, now)
	r.Apply(Entry{Origin: "b", Hostname: "dev", Seq: 1, TTLMs: ttl}, now)
	r.Expire(time.Now())
	if got := r.Conflicts(); len(got) != 1 {
		t.Fatalf("conflict between slow publishers forgotten: %v", got)
	}
}

func TestRemoveKeepsOtherOrigins(t *testing.T) {
	now := time.Now()
	r := New(time.Minute)
	r.Apply(Entry{Origin: "a", Hostname: "dev", Seq: 1}, now)
	r.Remove("b", "dev")
	if len(r.List()) != 1 {
		t.Fatal("removed another origin's entry")
	}
	r.Remove("a", "dev")
	r.Remove("a", "missing")
	if len(r.List()) != 0 {
		t.Fatal("entry not removed")
	}
}

func TestRelayedAgeIsJudgedByKnownTTL(t *testing.T) {
	r := New(10 * time.Second)
	now := time.Now()
	e := Entry{Origin: "slow", Hostname: "slow", Seq: 1, TTLMs: time.Minute.Milliseconds()}
	r.Apply(e, now)
	relayed := e
	relayed.TTLMs, relayed.AgeMs = 0, (20 * time.Second).Milliseconds()
	if !r.Touch(relayed, now.Add(30*time.Second)) {
		t.Fatal("a repeat relayed without ttl_ms was treated as expired")
	}
	relayed.Seq = 2
	if !r.Apply(relayed, now.Add(35*time.Second)) {
		t.Fatal("an update relayed without ttl_ms was treated as expired")
	}
}

func TestOnChangeFiresForVisibleChangesOnly(t *testing.T) {
	r := New(10 * time.Second)
	now := time.Now()
	var calls int
	r.OnChange(func() { calls++ })

	e := Entry{Origin: "o", Hostname: "dev", Seq: 1}
	r.Apply(e, now)
	if calls != 1 {
		t.Fatalf("apply new entry calls = %d, want 1", calls)
	}
	if r.Apply(e, now) {
		t.Fatal("equal seq should be ignored")
	}
	if calls != 1 {
		t.Fatalf("rejected apply calls = %d, want 1", calls)
	}
	// TTL-only refreshes must not wake subscribers.
	r.Touch(e, now.Add(time.Second))
	r.Refresh("o", now.Add(time.Second))
	if calls != 1 {
		t.Fatalf("ttl refresh calls = %d, want 1", calls)
	}
	e.Seq = 2
	r.Apply(e, now)
	if calls != 2 {
		t.Fatalf("apply update calls = %d, want 2", calls)
	}
	r.RemoveOrigin("o")
	if calls != 3 {
		t.Fatalf("remove origin calls = %d, want 3", calls)
	}
	r.RemoveOrigin("o")
	if calls != 3 {
		t.Fatalf("empty remove calls = %d, want 3", calls)
	}
	r.Apply(e, now)
	r.Expire(now.Add(11 * time.Second))
	if calls != 5 {
		t.Fatalf("apply+expire calls = %d, want 5", calls)
	}
	r.Expire(now.Add(12 * time.Second))
	if calls != 5 {
		t.Fatalf("no-op expire calls = %d, want 5", calls)
	}
}

func TestOnChangeFiresForNewConflict(t *testing.T) {
	r := New(time.Minute)
	now := time.Now()
	var calls int
	r.OnChange(func() { calls++ })
	r.Apply(Entry{Origin: "a", Hostname: "dev", Seq: 1}, now)
	r.Apply(Entry{Origin: "b", Hostname: "dev", Seq: 2}, now)
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}

func TestOtherClaimantTakesOverHostname(t *testing.T) {
	for name, drop := range map[string]func(*Registry){
		"rename": func(r *Registry) { r.Remove("a", "dev") },
		"bye":    func(r *Registry) { r.RemoveOrigin("a") },
	} {
		for _, first := range []string{"a", "b"} {
			r := New(time.Minute)
			now := time.Now()
			seq := map[string]uint64{"a": 5, "b": 2}
			second := map[string]string{"a": "b", "b": "a"}[first]
			r.Apply(Entry{Origin: first, Hostname: "dev", Seq: seq[first]}, now)
			r.Apply(Entry{Origin: second, Hostname: "dev", Seq: seq[second]}, now)
			if got := r.List(); len(got) != 1 || got[0].Origin != "a" {
				t.Fatalf("%s: before = %+v", name, got)
			}
			drop(r)
			if got := r.List(); len(got) != 1 || got[0].Origin != "b" || got[0].Conflict != nil {
				t.Fatalf("%s, %s first: after = %+v", name, first, got)
			}
			r.RemoveOrigin("b")
			if got := r.List(); len(got) != 0 {
				t.Fatalf("%s: left over %+v", name, got)
			}
		}
	}
}
