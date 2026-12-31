package doctor

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/client"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/status"
	"github.com/wjzhangq/mdns/internal/sync"
)

var testIP = net.ParseIP("192.168.1.10")

func mdnsStatus(enabled *bool, summary string, fix ...string) platform.SystemMDNSStatus {
	return platform.SystemMDNSStatus{Enabled: enabled, Summary: summary, Fix: fix}
}

func healthyConfig() Config {
	entry := registry.Entry{Origin: "o", Hostname: "dev-01", Seq: 1, IPs: []net.IP{testIP}}
	return Config{
		Select: func([]string) ([]platform.Iface, []platform.Report, error) {
			return []platform.Iface{{Net: net.Interface{Name: "en0", Index: 1}, IPs: []net.IP{testIP}}},
				[]platform.Report{{Name: "en0", State: "selected", Reason: "default route"}}, nil
		},
		SelfCheck: func(*net.Interface, string) error { return nil },
		SystemMDNS: func() platform.SystemMDNSStatus {
			yes := true
			return mdnsStatus(&yes, "enabled")
		},
		SystemResolve: func(string) ([]net.IP, error) { return []net.IP{testIP}, nil },
		ClientResolve: func(client.Options, string) ([]net.IP, error) { return []net.IP{testIP}, nil },
		Fetch: func(client.Options) client.FetchResult {
			return client.FetchResult{
				Entries: []registry.Entry{entry}, SyncEntries: []registry.Entry{entry}, Source: "sync",
			}
		},
		StatusQuery: func(int, time.Duration) (status.Info, error) {
			return status.Info{Mode: "consume", PID: 1, Hosts: 1, SystemMDNS: "ok"}, nil
		},
		HostsPath: func() string { return "/etc/hosts" },
		ReadFile:  func(string) ([]byte, error) { return []byte("127.0.0.1 localhost\n"), nil },
	}
}

func checkByID(t *testing.T, rep Report, id string) Check {
	t.Helper()
	for _, c := range rep.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("check %q missing from %+v", id, rep.Checks)
	return Check{}
}

func hasFix(c Check, sub string) bool {
	for _, f := range c.Fix {
		if strings.Contains(f, sub) {
			return true
		}
	}
	return false
}

func TestHealthyReport(t *testing.T) {
	rep := Run(healthyConfig())
	if rep.Failed() || rep.Summary.Warn != 0 || rep.ExitCode() != 0 {
		t.Fatalf("healthy report: %+v", rep.Summary)
	}
	if got := checkByID(t, rep, "resolution"); got.Status != Pass {
		t.Fatalf("resolution = %+v", got)
	}
	var buf bytes.Buffer
	rep.WriteText(&buf)
	if !strings.Contains(buf.String(), "[ OK ]") || !strings.Contains(buf.String(), "doctor:") {
		t.Fatalf("text output = %s", buf.String())
	}
	b, err := json.Marshal(rep)
	if err != nil || !strings.Contains(string(b), `"summary"`) {
		t.Fatalf("json = %s, %v", b, err)
	}
}

func TestNoInterfaces(t *testing.T) {
	cfg := healthyConfig()
	cfg.Select = func([]string) ([]platform.Iface, []platform.Report, error) {
		return nil, []platform.Report{{Name: "lo0", State: "skipped", Reason: "virtual"}}, nil
	}
	rep := Run(cfg)
	if checkByID(t, rep, "interfaces").Status != Fail {
		t.Fatal("interfaces should fail")
	}
	if checkByID(t, rep, "multicast").Status != Info {
		t.Fatal("multicast should be skipped")
	}
	if checkByID(t, rep, "discovery").Status != Info {
		t.Fatal("discovery should be skipped")
	}
	if rep.ExitCode() != 1 {
		t.Fatal("exit code should be 1")
	}
}

func TestSystemMDNSDisabled(t *testing.T) {
	cfg := healthyConfig()
	no := false
	cfg.SystemMDNS = func() platform.SystemMDNSStatus {
		return mdnsStatus(&no, "native mDNS is off", "enable-multicast-cmd")
	}
	cfg.SystemResolve = func(string) ([]net.IP, error) { return nil, errors.New("no such host") }
	rep := Run(cfg)
	if checkByID(t, rep, "system-mdns-config").Status != Warn {
		t.Fatal("static config should warn")
	}
	res := checkByID(t, rep, "resolution")
	if res.Status != Fail {
		t.Fatalf("resolution = %+v", res)
	}
	if !hasFix(res, "enable-multicast-cmd") || !hasFix(res, "fallback: mdns-cli") {
		t.Fatalf("missing fixes: %v", res.Fix)
	}
	if rep.ExitCode() != 1 {
		t.Fatal("exit code should be 1")
	}
}

func TestResolutionMismatchAndCacheOnly(t *testing.T) {
	cfg := healthyConfig()
	entryA := registry.Entry{Hostname: "a", Seq: 1, IPs: []net.IP{net.ParseIP("10.0.0.1")}}
	entryB := registry.Entry{Hostname: "b", Seq: 1, IPs: []net.IP{net.ParseIP("10.0.0.2")}}
	cfg.Fetch = func(client.Options) client.FetchResult {
		return client.FetchResult{Entries: []registry.Entry{entryA, entryB}, SyncEntries: []registry.Entry{entryA, entryB}, Source: "sync"}
	}
	cfg.SystemResolve = func(fqdn string) ([]net.IP, error) {
		if strings.HasPrefix(fqdn, "a.") {
			return []net.IP{net.ParseIP("10.0.0.99")}, nil
		}
		return []net.IP{net.ParseIP("10.0.0.2")}, nil
	}
	cfg.ClientResolve = func(_ client.Options, fqdn string) ([]net.IP, error) {
		if strings.HasPrefix(fqdn, "b.") {
			return nil, errors.New("no answer")
		}
		return []net.IP{net.ParseIP("10.0.0.1")}, nil
	}
	rep := Run(cfg)
	res := checkByID(t, rep, "resolution")
	if res.Status != Warn {
		t.Fatalf("resolution = %+v", res)
	}
	if !strings.Contains(res.Summary, "IP mismatch") || !strings.Contains(res.Summary, "system-cache-only") {
		t.Fatalf("summary = %q", res.Summary)
	}
	if rep.ExitCode() != 0 {
		t.Fatal("warnings should not fail the exit code")
	}
}

func TestResolutionBothFail(t *testing.T) {
	cfg := healthyConfig()
	cfg.SystemResolve = func(string) ([]net.IP, error) { return nil, errors.New("no such host") }
	cfg.ClientResolve = func(client.Options, string) ([]net.IP, error) { return nil, errors.New("timeout") }
	rep := Run(cfg)
	res := checkByID(t, rep, "resolution")
	if res.Status != Fail || !hasFix(res, "unreachable hosts") {
		t.Fatalf("resolution = %+v", res)
	}
}

func TestDiscoverySyncFailedBrowseWorks(t *testing.T) {
	cfg := healthyConfig()
	entry := registry.Entry{Hostname: "dev-01", Seq: 1, IPs: []net.IP{testIP}}
	cfg.Fetch = func(client.Options) client.FetchResult {
		return client.FetchResult{
			Entries: []registry.Entry{entry}, Source: "mdns",
			SyncErr: errors.New("no reply"), BrowseEntries: []registry.Entry{entry},
		}
	}
	rep := Run(cfg)
	d := checkByID(t, rep, "discovery")
	if d.Status != Warn || !strings.Contains(d.Summary, "sync channel") {
		t.Fatalf("discovery = %+v", d)
	}
}

func TestEmptyRegistryAndConflicts(t *testing.T) {
	cfg := healthyConfig()
	cfg.Fetch = func(client.Options) client.FetchResult { return client.FetchResult{} }
	rep := Run(cfg)
	if checkByID(t, rep, "discovery").Status != Warn {
		t.Fatal("empty discovery should warn")
	}
	if checkByID(t, rep, "resolution").Status != Info {
		t.Fatal("resolution should be info without hosts")
	}

	cfg2 := healthyConfig()
	entry := registry.Entry{Hostname: "dup", Seq: 1, IPs: []net.IP{testIP}, Conflict: &registry.Conflict{Reason: registry.ConflictDuplicate}}
	cfg2.Fetch = func(client.Options) client.FetchResult {
		return client.FetchResult{Entries: []registry.Entry{entry}, SyncEntries: []registry.Entry{entry}, Source: "sync"}
	}
	cfg2.SystemResolve = func(string) ([]net.IP, error) { return []net.IP{testIP}, nil }
	cfg2.ClientResolve = func(client.Options, string) ([]net.IP, error) { return []net.IP{testIP}, nil }
	rep2 := Run(cfg2)
	if c := checkByID(t, rep2, "registry"); c.Status != Warn || len(c.Lines) != 1 {
		t.Fatalf("registry = %+v", c)
	}
}

func TestDaemonChecks(t *testing.T) {
	cfg := healthyConfig()
	cfg.StatusQuery = func(int, time.Duration) (status.Info, error) { return status.Info{}, errors.New("refused") }
	rep := Run(cfg)
	if c := checkByID(t, rep, "daemon"); c.Status != Warn {
		t.Fatalf("daemon absent = %+v", c)
	}

	cfg = healthyConfig()
	cfg.StatusQuery = func(int, time.Duration) (status.Info, error) {
		return status.Info{Mode: "consume", PID: 1, SystemDNS: &status.SystemDNS{Listen: "127.0.0.1:53", Error: "permission denied"}}, nil
	}
	rep = Run(cfg)
	d := checkByID(t, rep, "daemon")
	if d.Status != Fail || !hasFix(d, "setcap") {
		t.Fatalf("system dns error = %+v", d)
	}

	cfg = healthyConfig()
	cfg.StatusQuery = func(int, time.Duration) (status.Info, error) {
		return status.Info{Mode: "consume", PID: 1, SystemMDNS: "degraded"}, nil
	}
	rep = Run(cfg)
	if checkByID(t, rep, "daemon").Status != Fail {
		t.Fatal("daemon degraded should fail")
	}
}

func TestHostsOverridesAndPeers(t *testing.T) {
	cfg := healthyConfig()
	cfg.ReadFile = func(string) ([]byte, error) { return []byte("192.168.1.5 dev-01.local\n"), nil }
	rep := Run(cfg)
	h := checkByID(t, rep, "hosts")
	if h.Status != Warn || len(h.Lines) != 1 {
		t.Fatalf("hosts = %+v", h)
	}

	cfg = healthyConfig()
	entry := registry.Entry{Hostname: "dev-01", Seq: 1, IPs: []net.IP{testIP}}
	cfg.Fetch = func(client.Options) client.FetchResult {
		return client.FetchResult{
			Entries: []registry.Entry{entry}, SyncEntries: []registry.Entry{entry}, Source: "sync",
			SyncDiag: syncDiagForTest(),
		}
	}
	rep = Run(cfg)
	d := checkByID(t, rep, "discovery")
	if d.Status != Warn || !strings.Contains(d.Summary, "peer") {
		t.Fatalf("discovery = %+v", d)
	}
}

func syncDiagForTest() sync.SnapshotDiagnostics {
	return sync.SnapshotDiagnostics{Peers: []sync.PeerStatus{
		{Peer: "10.0.0.9", Answered: true},
		{Peer: "10.0.0.10", Answered: false},
	}}
}

func TestResolutionRunsInParallelAndKeepsOrder(t *testing.T) {
	cfg := healthyConfig()
	entries := make([]registry.Entry, 10)
	for i := range entries {
		entries[i] = registry.Entry{Hostname: string(rune('a' + i)), Seq: 1, IPs: []net.IP{testIP}}
	}
	cfg.Fetch = func(client.Options) client.FetchResult {
		return client.FetchResult{Entries: entries, SyncEntries: entries, Source: "sync"}
	}
	cfg.SystemResolve = func(string) ([]net.IP, error) {
		time.Sleep(100 * time.Millisecond)
		return []net.IP{testIP}, nil
	}
	cfg.ClientResolve = func(client.Options, string) ([]net.IP, error) {
		time.Sleep(100 * time.Millisecond)
		return []net.IP{testIP}, nil
	}
	start := time.Now()
	rep := Run(cfg)
	if d := time.Since(start); d > 800*time.Millisecond {
		t.Fatalf("resolution check took %v", d)
	}
	res := checkByID(t, rep, "resolution")
	if res.Status != Pass || len(res.Lines) != 10 {
		t.Fatalf("resolution = %+v", res)
	}
	for i, l := range res.Lines {
		want := string(rune('a'+i)) + ".local"
		if !strings.HasPrefix(l, want+" ") {
			t.Fatalf("line %d = %q, want prefix %q", i, l, want)
		}
	}
}
