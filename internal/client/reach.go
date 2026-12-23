package client

import (
	"context"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

// Reachability states of one published IP, as seen from this host.
const (
	ReachOK          = "reachable"   // a TCP dial to an open service port succeeded
	ReachFailed      = "unreachable" // every dial failed
	ReachSameSubnet  = "same-subnet" // not dialed (no open port); on a local subnet
	ReachNotVerified = "unverified"  // not dialed (no open port); off-subnet
)

// maxDialPorts bounds the open ports tried per IP.
const maxDialPorts = 2

// IPReach is the reachability of one published IP.
type IPReach struct {
	IP    net.IP `json:"ip"`
	State string `json:"state"`
}

// ListEntry is an entry plus this host's view of its addresses.
type ListEntry struct {
	registry.Entry
	ReachableIPs []net.IP  `json:"reachable_ips,omitempty"`
	Reachability []IPReach `json:"reachability,omitempty"`
}

// Reachable reports whether at least one IP was dialed successfully.
func (l ListEntry) Reachable() bool { return len(l.ReachableIPs) > 0 }

// Unreachable reports whether every IP was dialed and every dial failed.
func (l ListEntry) Unreachable() bool {
	if len(l.Reachability) == 0 {
		return false
	}
	for _, r := range l.Reachability {
		if r.State != ReachFailed {
			return false
		}
	}
	return true
}

// ReachOptions bounds the reachability check.
type ReachOptions struct {
	DialTimeout time.Duration // per dial; default 300ms
	Budget      time.Duration // whole check; default 2s
	Workers     int           // concurrent dials; default 32
	LocalNets   []*net.IPNet  // default: this host's interface networks
	Dial        func(ctx context.Context, addr string) error
}

// Wrap converts entries to ListEntry without checking reachability.
func Wrap(entries []registry.Entry) []ListEntry {
	out := make([]ListEntry, len(entries))
	for i, e := range entries {
		out[i] = ListEntry{Entry: e}
	}
	return out
}

// CheckReachability dials every published IP of every entry on up to two of
// its open service ports and orders each entry's IPs reachable-first. IPs of
// hosts without open ports are classified by subnet only.
func CheckReachability(entries []registry.Entry, opt ReachOptions) []ListEntry {
	if opt.DialTimeout <= 0 {
		opt.DialTimeout = 300 * time.Millisecond
	}
	if opt.Budget <= 0 {
		opt.Budget = 2 * time.Second
	}
	if opt.Workers <= 0 {
		opt.Workers = 32
	}
	if opt.LocalNets == nil {
		opt.LocalNets = localNets()
	}
	if opt.Dial == nil {
		d := net.Dialer{Timeout: opt.DialTimeout}
		opt.Dial = func(ctx context.Context, addr string) error {
			c, err := d.DialContext(ctx, "tcp", addr)
			if err == nil {
				c.Close()
			}
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), opt.Budget)
	defer cancel()

	out := make([]ListEntry, len(entries))
	sem := make(chan struct{}, opt.Workers)
	var wg sync.WaitGroup
	for i, e := range entries {
		out[i] = ListEntry{Entry: e, Reachability: make([]IPReach, len(e.IPs))}
		ports := openPorts(e, maxDialPorts)
		for j, ip := range e.IPs {
			undialed := ReachNotVerified
			if inNets(ip, opt.LocalNets) {
				undialed = ReachSameSubnet
			}
			out[i].Reachability[j] = IPReach{IP: ip, State: undialed}
			if len(ports) == 0 {
				continue
			}
			wg.Add(1)
			go func(r *IPReach, ip net.IP) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					return
				}
				defer func() { <-sem }()
				for _, p := range ports {
					if opt.Dial(ctx, net.JoinHostPort(ip.String(), strconv.Itoa(int(p)))) == nil {
						r.State = ReachOK
						return
					}
				}
				// A dial cut short by the shared budget proves nothing.
				if ctx.Err() == nil {
					r.State = ReachFailed
				}
			}(&out[i].Reachability[j], ip)
		}
	}
	wg.Wait()
	for i := range out {
		sort.SliceStable(out[i].Reachability, func(a, b int) bool {
			return reachRank(out[i].Reachability[a].State) < reachRank(out[i].Reachability[b].State)
		})
		ips := make([]net.IP, len(out[i].Reachability))
		for j, r := range out[i].Reachability {
			ips[j] = r.IP
			if r.State == ReachOK {
				out[i].ReachableIPs = append(out[i].ReachableIPs, r.IP)
			}
		}
		out[i].IPs = ips
	}
	return out
}

func reachRank(state string) int {
	switch state {
	case ReachOK:
		return 0
	case ReachSameSubnet:
		return 1
	case ReachNotVerified:
		return 2
	default:
		return 3
	}
}

func openPorts(e registry.Entry, limit int) []uint16 {
	var out []uint16
	for _, s := range e.Services {
		if s.State == "open" {
			out = append(out, s.Port)
			if len(out) == limit {
				break
			}
		}
	}
	return out
}

func inNets(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func localNets() []*net.IPNet {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return []*net.IPNet{}
	}
	out := []*net.IPNet{}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() {
			out = append(out, n)
		}
	}
	return out
}
