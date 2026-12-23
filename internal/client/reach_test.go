package client

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

func TestCheckReachabilityOrdersAndClassifies(t *testing.T) {
	_, lan, _ := net.ParseCIDR("192.168.1.0/24")
	dialed := map[string]bool{}
	opt := ReachOptions{
		LocalNets: []*net.IPNet{lan},
		Dial: func(_ context.Context, addr string) error {
			dialed[addr] = true
			if addr == "192.168.1.20:8080" {
				return nil
			}
			return errors.New("refused")
		},
		Workers: 1,
	}
	entries := []registry.Entry{
		{
			Hostname: "multi",
			IPs:      []net.IP{net.ParseIP("10.8.0.5"), net.ParseIP("192.168.1.20")},
			Services: []registry.Service{{Port: 22, State: "closed"}, {Port: 8080, State: "open"}},
		},
		{
			Hostname: "noports",
			IPs:      []net.IP{net.ParseIP("10.9.0.1"), net.ParseIP("192.168.1.30")},
			Services: []registry.Service{{Port: 22, State: "closed"}},
		},
	}
	got := CheckReachability(entries, opt)

	m := got[0]
	if !m.Reachable() || m.IPs[0].String() != "192.168.1.20" || m.Reachability[0].State != ReachOK || m.Reachability[1].State != ReachFailed {
		t.Fatalf("multi = %+v", m)
	}
	if dialed["10.8.0.5:22"] || dialed["192.168.1.20:22"] {
		t.Fatal("closed ports must not be dialed")
	}

	n := got[1]
	if n.Reachable() || n.IPs[0].String() != "192.168.1.30" || n.Reachability[0].State != ReachSameSubnet || n.Reachability[1].State != ReachNotVerified {
		t.Fatalf("noports = %+v", n)
	}
	if entries[0].IPs[0].String() != "10.8.0.5" {
		t.Fatal("input entries must not be reordered in place")
	}
}

func TestReachabilityBudgetExpiryIsNotFailure(t *testing.T) {
	opt := ReachOptions{
		LocalNets: []*net.IPNet{},
		Budget:    50 * time.Millisecond,
		Workers:   1,
		Dial: func(ctx context.Context, _ string) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}
	e := registry.Entry{
		Hostname: "slow",
		IPs:      []net.IP{net.ParseIP("10.8.0.5"), net.ParseIP("10.8.0.6")},
		Services: []registry.Service{{Port: 8080, State: "open"}},
	}
	got := CheckReachability([]registry.Entry{e}, opt)[0]
	if got.Unreachable() {
		t.Fatalf("budget expiry reported as unreachable: %+v", got.Reachability)
	}
	for _, r := range got.Reachability {
		if r.State != ReachNotVerified {
			t.Fatalf("expected unverified, got %+v", got.Reachability)
		}
	}
}
