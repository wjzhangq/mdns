package client

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/sync"
)

// Options configures a client query.
type Options struct {
	Iface    *net.Interface
	Group    string
	MdnsPort int
	SyncPort int
	Timeout  time.Duration
	Peers    []string // extra sync nodes on other subnets ("host[:port]")
}

// FetchResult is the detailed outcome of one discovery attempt. Both
// channels are always reported, so diagnostics can tell a blocked sync port
// from a blocked mDNS port.
type FetchResult struct {
	Entries       []registry.Entry
	Err           error
	Source        string // "sync" | "mdns" | ""
	SyncEntries   []registry.Entry
	SyncErr       error
	SyncDiag      sync.SnapshotDiagnostics
	BrowseEntries []registry.Entry
	BrowseErr     error
}

// Fetch returns the aggregated registry, preferring the sync snapshot channel
// and falling back to mDNS DNS-SD browsing when no peer answers. The fallback
// browse runs alongside the sync request, so its answers are ready as soon as
// the sync request is known to be empty.
func Fetch(opt Options) ([]registry.Entry, error) {
	res := FetchReport(opt)
	return res.Entries, res.Err
}

// FetchReport is Fetch with per-channel diagnostics. It waits for both
// channels so the caller can compare them.
func FetchReport(opt Options) FetchResult {
	if opt.Timeout <= 0 {
		opt.Timeout = 1500 * time.Millisecond
	}
	type browseResult struct {
		entries []registry.Entry
		err     error
	}
	browsed := make(chan browseResult, 1)
	go func() {
		entries, err := BrowseEntries(opt)
		browsed <- browseResult{entries, err}
	}()
	syncEntries, diag, syncErr := sync.RequestSnapshotWithPeersReport(opt.Iface, opt.Group, opt.SyncPort, opt.Peers, opt.Timeout)
	res := FetchResult{SyncEntries: syncEntries, SyncErr: syncErr, SyncDiag: diag}
	br := <-browsed
	res.BrowseEntries, res.BrowseErr = br.entries, br.err
	if syncErr == nil && len(syncEntries) > 0 {
		res.Entries, res.Source = syncEntries, "sync"
		return res
	}
	if br.err != nil {
		if syncErr != nil {
			res.Err = fmt.Errorf("sync snapshot: %v; mdns browse: %v", syncErr, br.err)
		} else {
			res.Err = br.err
		}
		return res
	}
	if len(br.entries) > 0 {
		res.Entries, res.Source = br.entries, "mdns"
		return res
	}
	if syncErr != nil {
		res.Err = syncErr
		return res
	}
	res.Entries = syncEntries
	if len(syncEntries) > 0 {
		res.Source = "sync"
	}
	return res
}

// BrowseEntries builds registry entries purely from mDNS DNS-SD records.
func BrowseEntries(opt Options) ([]registry.Entry, error) {
	if opt.Timeout <= 0 {
		opt.Timeout = 1500 * time.Millisecond
	}
	recs, err := mdns.Browse(opt.Iface, opt.Group, opt.MdnsPort, opt.Timeout)
	if err != nil {
		return nil, err
	}
	type inst struct {
		entry registry.Entry
		host  string
	}
	byInst := map[string]*inst{}
	for _, r := range recs {
		if r.Type != mdns.TypeSRV {
			continue
		}
		port, target, ok := mdns.ParseSRV(r)
		if !ok {
			continue
		}
		_ = port
		i := byInst[r.Name]
		if i == nil {
			i = &inst{entry: registry.Entry{}}
			byInst[r.Name] = i
		}
		i.host = target
	}
	for _, r := range recs {
		if r.Type != mdns.TypeTXT {
			continue
		}
		i := byInst[r.Name]
		if i == nil {
			continue
		}
		txt := mdns.ParseTXT(r)
		i.entry.Services = parseServicesCompact(mdns.JoinTXT("svc", txt))
		if len(i.entry.Services) == 0 {
			i.entry.Services = parsePortsCompact(mdns.JoinTXT("ports", txt))
		}
		for _, kv := range txt {
			k, v, _ := strings.Cut(kv, "=")
			switch k {
			case "id":
				i.entry.Origin = v
			case "os":
				i.entry.OSHostname = v
			case "name":
				i.entry.DisplayName = v
			case "domain":
				i.entry.Domain = v
			case "ver":
				if n, err := strconv.ParseUint(v, 10, 64); err == nil {
					i.entry.Seq = n
				}
			}
		}
	}
	byHost := map[string]*inst{}
	for _, i := range byInst {
		h := strings.TrimSuffix(i.host, ".local")
		i.entry.Hostname = h
		if i.entry.Origin == "" {
			i.entry.Origin = "mdns:" + h
		}
		byHost[i.host] = i
	}
	for _, r := range recs {
		if r.Type != mdns.TypeA {
			continue
		}
		ip := mdns.ParseIP(r)
		if ip == nil {
			continue
		}
		if i := byHost[r.Name]; i != nil {
			i.entry.IPs = append(i.entry.IPs, ip)
		}
	}
	out := make([]registry.Entry, 0, len(byInst))
	for _, i := range byInst {
		out = append(out, i.entry)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Hostname < out[b].Hostname })
	return out, nil
}

func parsePortsCompact(s string) []registry.Service {
	var out []registry.Service
	for _, item := range strings.Split(s, ",") {
		parts := strings.Split(item, ":")
		if len(parts) != 2 {
			continue
		}
		n, err := strconv.Atoi(parts[0])
		if err != nil || n <= 0 || n > 65535 {
			continue
		}
		state := "closed"
		if parts[1] == "o" {
			state = "open"
		}
		out = append(out, registry.Service{Port: uint16(n), State: state})
	}
	return out
}

// parseServicesCompact parses TXT form "8080:openai-compatible+http:o,5173:video:c".
// A port with many types appears more than once.
func parseServicesCompact(s string) []registry.Service {
	var out []registry.Service
	for _, item := range strings.Split(s, ",") {
		parts := strings.Split(item, ":")
		if len(parts) != 3 {
			continue
		}
		n, err := strconv.Atoi(parts[0])
		if err != nil || n <= 0 || n > 65535 {
			continue
		}
		state := "closed"
		if parts[2] == "o" {
			state = "open"
		}
		var types []string
		for _, t := range strings.Split(parts[1], "+") {
			if t != "" {
				types = append(types, t)
			}
		}
		if last := len(out) - 1; last >= 0 && out[last].Port == uint16(n) {
			out[last].Types = append(out[last].Types, types...)
			continue
		}
		out = append(out, registry.Service{Port: uint16(n), Types: types, State: state})
	}
	return out
}

// FilterOptions narrows a registry listing for service discovery.
type FilterOptions struct {
	Types    []string // match services carrying any of these types
	OnlyOpen bool     // keep only open ports
	Domain   string   // exact, case-insensitive domain match
}

// FilterEntries applies service-discovery filters. When Types or OnlyOpen is
// set, services that do not match are removed and hosts without matching
// services are dropped; with Types set, each kept service's Types are narrowed
// to the matched ones.
func FilterEntries(entries []registry.Entry, f FilterOptions) []registry.Entry {
	want := map[string]bool{}
	for _, t := range f.Types {
		for _, part := range strings.Split(t, ",") {
			if p := strings.ToLower(strings.TrimSpace(part)); p != "" {
				want[p] = true
			}
		}
	}
	domain := strings.ToLower(strings.TrimSpace(f.Domain))
	narrow := len(want) > 0 || f.OnlyOpen
	var out []registry.Entry
	for _, e := range entries {
		if domain != "" && strings.ToLower(e.Domain) != domain {
			continue
		}
		if !narrow {
			out = append(out, e.Clone())
			continue
		}
		kept := e.Clone()
		kept.Services = nil
		for _, svc := range e.Services {
			if f.OnlyOpen && svc.State != "open" {
				continue
			}
			c := svc
			if len(want) > 0 {
				c.Types = nil
				for _, t := range svc.Types {
					if want[strings.ToLower(t)] {
						c.Types = append(c.Types, t)
					}
				}
				if len(c.Types) == 0 {
					continue
				}
			}
			kept.Services = append(kept.Services, c)
		}
		if len(kept.Services) == 0 {
			continue
		}
		out = append(out, kept)
	}
	return out
}

// Match filters entries by hostname, alias, display name or OS hostname.
func Match(entries []registry.Entry, q string) []registry.Entry {
	q = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(q), "."))
	var out []registry.Entry
	for _, e := range entries {
		h := strings.ToLower(e.Hostname)
		if q == h || q == h+".local" ||
			q == strings.ToLower(e.Domain) ||
			q == strings.ToLower(e.DisplayName) ||
			q == strings.ToLower(e.OSHostname) {
			out = append(out, e)
		}
	}
	return out
}

// SystemResolve resolves fqdn through the OS resolver (native mDNS on .local).
func SystemResolve(fqdn string) ([]net.IP, error) {
	return net.LookupIP(fqdn)
}

// ClientResolve resolves <host>.local with a direct mDNS query.
func ClientResolve(opt Options, host string) ([]net.IP, error) {
	if opt.Timeout <= 0 {
		opt.Timeout = 1500 * time.Millisecond
	}
	return mdns.ResolveA(opt.Iface, opt.Group, opt.MdnsPort, host, opt.Timeout)
}

// VerifyPort dials each IP:port and reports reachability.
func VerifyPort(ips []net.IP, port uint16, timeout time.Duration) bool {
	for _, ip := range ips {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), strconv.Itoa(int(port))), timeout)
		if err == nil {
			c.Close()
			return true
		}
	}
	return false
}

// RefreshResult reports the outcome of refreshing a hostname through the
// standard mDNS channel and then asking the OS resolver for it.
type RefreshResult struct {
	DirectIPs []net.IP
	DirectErr error
	SystemIPs []net.IP
	SystemErr error
}

// RefreshSystemResolve sends a standard mDNS query for fqdn so responders
// multicast their current A records (with cache-flush), allowing the
// system mDNS responder to observe and update its cache. It then triggers a
// system lookup so the OS resolver has a chance to populate its cache too.
// It never flushes global caches or publishes records on behalf of a host.
func RefreshSystemResolve(opt Options, fqdn string) RefreshResult {
	var res RefreshResult
	if opt.Timeout <= 0 {
		opt.Timeout = 1500 * time.Millisecond
	}
	qTimeout := opt.Timeout
	if qTimeout > 800*time.Millisecond {
		qTimeout = 800 * time.Millisecond
	}
	res.DirectIPs, res.DirectErr = queryDirectIPs(opt, fqdn, qTimeout)
	res.SystemIPs, res.SystemErr = SystemResolve(fqdn)
	return res
}

func queryDirectIPs(opt Options, fqdn string, timeout time.Duration) ([]net.IP, error) {
	return mdns.QueryIPs(opt.Iface, opt.Group, opt.MdnsPort, fqdn, timeout)
}
