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
}

// Fetch returns the aggregated registry, preferring the sync snapshot channel
// and falling back to mDNS DNS-SD browsing when no peer answers.
func Fetch(opt Options) ([]registry.Entry, error) {
	if opt.Timeout <= 0 {
		opt.Timeout = 1500 * time.Millisecond
	}
	entries, err := sync.RequestSnapshot(opt.Iface, opt.Group, opt.SyncPort, opt.Timeout)
	if err == nil && len(entries) > 0 {
		return entries, nil
	}
	fallback, ferr := BrowseEntries(opt)
	if ferr != nil {
		if err != nil {
			return nil, fmt.Errorf("sync snapshot: %v; mdns browse: %v", err, ferr)
		}
		return nil, ferr
	}
	if len(fallback) > 0 {
		return fallback, nil
	}
	if err != nil {
		return nil, err
	}
	return entries, nil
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
		for _, kv := range mdns.ParseTXT(r) {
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
			case "ports":
				i.entry.Ports = parsePortsCompact(v)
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
		if r.Type != mdns.TypeA && r.Type != mdns.TypeAAAA {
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

func parsePortsCompact(s string) []registry.PortStatus {
	var out []registry.PortStatus
	for _, item := range strings.Split(s, ",") {
		parts := strings.Split(item, ":")
		if len(parts) != 2 {
			continue
		}
		n, err := strconv.Atoi(parts[0])
		if err != nil {
			continue
		}
		state := "closed"
		if parts[1] == "o" {
			state = "open"
		}
		out = append(out, registry.PortStatus{Port: uint16(n), State: state})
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
