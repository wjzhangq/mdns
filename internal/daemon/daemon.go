package daemon

import (
	"net"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/status"
	peersync "github.com/wjzhangq/mdns/internal/sync"
	"github.com/wjzhangq/mdns/internal/systemdns"
)

// runner holds what both modes share.
type runner struct {
	cfg    config.Config
	reg    *registry.Registry
	origin string
	ttl    time.Duration
	logf   func(format string, a ...any)

	selectIfaces func() ([]platform.Iface, []platform.Report, error)
	ifaceRetry   time.Duration
	ifaceRescan  time.Duration
}

// Run serves or consumes according to cfg until stop is closed.
func Run(cfg config.Config, logf func(format string, a ...any), stop <-chan struct{}) error {
	return newRunner(cfg, logf).run(stop)
}

func newRunner(cfg config.Config, logf func(format string, a ...any)) *runner {
	ttl := max(3*cfg.SyncInterval, registry.MinTTL)
	return &runner{
		cfg: cfg, reg: registry.New(ttl), ttl: ttl, logf: logf,
		selectIfaces: func() ([]platform.Iface, []platform.Report, error) {
			return platform.SelectWithIPs(cfg.Ifaces, cfg.IPs)
		},
		ifaceRetry: defaultIfaceRetry, ifaceRescan: defaultIfaceRescan,
	}
}

func (d *runner) run(stop <-chan struct{}) error {
	var err error
	d.origin, err = LoadOrigin(d.cfg.StateDir)
	if err != nil {
		d.logf("warning: %v; this node gets a new identity on every start, set --state-dir to a writable directory", err)
	}
	d.reg.SetOnConflict(func(host string, c registry.Conflict) {
		d.logf("warning: %s", describeConflict(host, c, d.origin))
	})
	ifaces, reports, ok := d.waitIfaces(stop)
	if !ok {
		return nil
	}
	if d.cfg.Mode == config.ModeConsumer {
		return d.consume(ifaces, stop)
	}
	return d.serve(ifaces, reports, stop)
}

func (d *runner) newNode(respond bool) *peersync.Node {
	return peersync.NewNode(peersync.NodeConfig{
		Origin: d.origin, Registry: d.reg, Group: d.cfg.Group, Port: d.cfg.SyncPort,
		Respond: respond, Interval: d.cfg.SyncInterval, TTL: d.ttl,
	})
}

// startSystemDNS serves DNS locally when --system-dns is set, else returns nil.
func (d *runner) startSystemDNS() *systemdns.Pair {
	if !d.cfg.SystemDNS {
		return nil
	}
	return systemdns.StartPair(systemdns.Config{
		Lookup: func(host string) ([]net.IP, bool) { return d.reg.Lookup(host, time.Now()) },
		Logf:   d.logf,
	})
}

func systemDNSStatus(s *systemdns.Pair) *status.SystemDNS {
	if s == nil {
		return nil
	}
	listen, errMsg := s.Host.Status()
	bridge, bridgeErr := s.Bridge.Status()
	return &status.SystemDNS{Listen: listen, Error: errMsg, Bridge: bridge, BridgeError: bridgeErr}
}

// startStatus serves the loopback status endpoint on the sync port (TCP). A
// failure only disables local status reporting.
func (d *runner) startStatus(get func() status.Info) *status.Server {
	s, err := status.Listen(d.cfg.SyncPort, get)
	if err != nil {
		d.logf("warning: local status endpoint unavailable: %v", err)
		return nil
	}
	return s
}
