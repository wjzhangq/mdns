package daemon

import (
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/ports"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/status"
	peersync "github.com/wjzhangq/mdns/internal/sync"
)

func (d *runner) serve(ifaces []platform.Iface, reports []platform.Report, stop <-chan struct{}) error {
	cfg, reg, logf := d.cfg, d.reg, d.logf
	ips := collectIPs(cfg, ifaces)
	for _, r := range reports {
		logf("interface %s: %s (%s)", r.Name, r.State, r.Reason)
	}

	entry := registry.Entry{
		Origin:      d.origin,
		Hostname:    cfg.Hostname,
		OSHostname:  osHostname(),
		IPs:         ips,
		Domain:      cfg.Domain,
		DisplayName: cfg.Name,
		Services:    withChangeTimes(nil, servicesFor(cfg, ports.ProbeAll(cfg.Ports(), ips, ports.DefaultTimeout))),
		StartedAt:   time.Now(),
	}

	if err := platform.MulticastSelfCheck(&ifaces[0].Net, cfg.Group); err != nil {
		logf("warning: %v", err)
	}
	responders, actual, err := startResponders(cfg, ifaces, buildTXT(entry))
	if err != nil {
		return err
	}
	if actual != cfg.Hostname {
		logf("hostname %q in use, using %q instead", cfg.Hostname, actual)
	}
	entry.Hostname = actual

	tr, err := peersync.NewTransport(&ifaces[0].Net, cfg.Group, cfg.SyncPort)
	if err != nil {
		closeResponders(responders)
		return err
	}
	node := peersync.NewNode(d.origin, reg, tr, true, cfg.SyncInterval, d.ttl)
	if err := node.StartPeers(cfg.Peers, cfg.SyncPort); err != nil {
		closeResponders(responders)
		return err
	}
	if len(cfg.Peers) > 0 {
		logf("exchanging registries with peers: %s", strings.Join(cfg.Peers, ","))
	}
	entry = node.SetLocal(entry, time.Now())

	rt := &serviceRuntime{
		cfg:        cfg,
		logf:       logf,
		node:       node,
		entry:      entry,
		responders: responders,
		ifaceIPs:   map[string][]net.IP{},
	}
	for _, ifc := range ifaces {
		rt.ifaceIPs[ifc.Net.Name] = ifcIPs(cfg, ifc)
	}
	txt := buildTXT(entry)
	for _, r := range responders {
		r.Update(txt)
	}
	logf("service mode: %s.local (os=%s, services=%d) on %d interface(s)", entry.Hostname, entry.OSHostname, len(entry.Services), len(ifaces))
	started := entry.StartedAt
	dns := d.startDockerDNS()
	if dns != nil {
		defer dns.Close()
	}
	st := d.startStatus(func() status.Info {
		return status.Info{Mode: "serve", Hostname: rt.currentEntry().Hostname, PID: os.Getpid(), StartedAt: started, Hosts: len(reg.List()), Conflicts: reg.Conflicts(), Peers: cfg.Peers, DockerDNS: dockerDNSStatus(dns)}
	})
	if st != nil {
		defer st.Close()
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		rt.portMonitor(stop)
	}()
	go func() {
		defer wg.Done()
		rt.ipMonitor(stop)
	}()

	<-stop
	wg.Wait()
	node.Close()
	rt.close()
	return nil
}

// serviceRuntime owns the mutable local entry and the responders, serializing
// updates from the port and address monitors.
type serviceRuntime struct {
	cfg        config.Config
	logf       func(format string, a ...any)
	node       *peersync.Node
	mu         sync.Mutex
	entry      registry.Entry
	responders map[string]*mdns.Responder
	ifaceIPs   map[string][]net.IP
}

func (s *serviceRuntime) currentEntry() registry.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entry.Clone()
}

// updateEntry applies fn to the latest local entry under the lock and, when it
// reports a change, bumps the sequence and refreshes every responder.
func (s *serviceRuntime) updateEntry(fn func(*registry.Entry) bool) (registry.Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !fn(&s.entry) {
		return s.entry.Clone(), false
	}
	s.entry = s.node.SetLocal(s.entry, time.Now())
	txt := buildTXT(s.entry)
	for _, r := range s.responders {
		r.Update(txt)
	}
	return s.entry.Clone(), true
}

func (s *serviceRuntime) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.responders {
		r.Close()
	}
	s.responders = map[string]*mdns.Responder{}
}

func (s *serviceRuntime) portMonitor(stop <-chan struct{}) {
	portList := s.cfg.Ports()
	if len(portList) == 0 {
		return
	}
	t := time.NewTicker(s.cfg.PortCheck)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			cur := s.currentEntry()
			fresh := servicesFor(s.cfg, ports.ProbeAll(portList, cur.IPs, ports.DefaultTimeout))
			updated, changed := s.updateEntry(func(e *registry.Entry) bool {
				if !ports.Changed(e.Services, fresh) {
					return false
				}
				e.Services = withChangeTimes(e.Services, fresh)
				return true
			})
			if changed {
				s.logf("port state changed: %s", compactServices(updated.Services))
			}
		}
	}
}

func (s *serviceRuntime) ipMonitor(stop <-chan struct{}) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			now, _, err := platform.SelectWithIPs(s.cfg.Ifaces, s.cfg.IPs)
			if err != nil {
				s.logf("interface rescan failed: %v", err)
				continue
			}
			s.reconcile(now)
		}
	}
}

func (s *serviceRuntime) reconcile(ifaces []platform.Iface) {
	if len(ifaces) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	sameSet := len(ifaces) == len(s.responders)
	if sameSet {
		for _, ifc := range ifaces {
			if _, ok := s.responders[ifc.Net.Name]; !ok {
				sameSet = false
				break
			}
		}
	}
	newIPs := collectIPs(s.cfg, ifaces)

	if !sameSet {
		for _, r := range s.responders {
			r.Close()
		}
		s.responders = map[string]*mdns.Responder{}
		s.ifaceIPs = map[string][]net.IP{}
		responders, actual, err := startResponders(s.cfg, ifaces, buildTXT(s.entry))
		if err != nil {
			s.logf("interface change: rebuild responders failed: %v", err)
			return
		}
		s.responders = responders
		for _, ifc := range ifaces {
			s.ifaceIPs[ifc.Net.Name] = ifcIPs(s.cfg, ifc)
		}
		if actual != s.entry.Hostname {
			s.logf("hostname changed on interface update: %q -> %q", s.entry.Hostname, actual)
			s.entry.Hostname = actual
		}
		s.entry.IPs = newIPs
		s.entry = s.node.SetLocal(s.entry, time.Now())
		txt := buildTXT(s.entry)
		for _, r := range s.responders {
			r.Update(txt)
		}
		s.logf("interface set changed: %s", ifaceNames(ifaces))
		return
	}

	entryIPsChanged := !sameIPs(s.entry.IPs, newIPs)
	if entryIPsChanged {
		s.entry.IPs = newIPs
		s.entry = s.node.SetLocal(s.entry, time.Now())
	}
	txt := buildTXT(s.entry)
	for _, ifc := range ifaces {
		name := ifc.Net.Name
		ips := ifcIPs(s.cfg, ifc)
		r := s.responders[name]
		if !sameIPs(s.ifaceIPs[name], ips) {
			s.ifaceIPs[name] = ips
			r.UpdateIPs(ips, txt)
		} else if entryIPsChanged {
			r.Update(txt)
		}
	}
	if entryIPsChanged {
		s.logf("addresses changed: %v", s.entry.IPs)
	}
}

func startResponders(cfg config.Config, ifaces []platform.Iface, txt []string) (map[string]*mdns.Responder, string, error) {
	if len(ifaces) == 0 {
		return nil, "", fmt.Errorf("no interfaces selected")
	}
	out := map[string]*mdns.Responder{}
	first := newResponder(cfg, ifaces[0], cfg.Hostname, txt)
	if err := first.Start(); err != nil {
		return nil, "", err
	}
	actual := first.Hostname()
	out[ifaces[0].Net.Name] = first
	for _, ifc := range ifaces[1:] {
		r := newResponder(cfg, ifc, actual, txt)
		if err := r.StartAs(actual); err != nil {
			closeResponders(out)
			return nil, "", err
		}
		out[ifc.Net.Name] = r
	}
	return out, actual, nil
}

func newResponder(cfg config.Config, ifc platform.Iface, hostname string, txt []string) *mdns.Responder {
	return mdns.NewResponder(mdns.ResponderConfig{
		Iface:    &ifc.Net,
		Group:    cfg.Group,
		Port:     cfg.MdnsPort,
		Hostname: hostname,
		IPs:      ifcIPs(cfg, ifc),
		TXT:      txt,
		SyncPort: cfg.SyncPort,
	})
}

func closeResponders(responders map[string]*mdns.Responder) {
	for _, r := range responders {
		r.Close()
	}
}

func ifaceNames(ifaces []platform.Iface) string {
	names := make([]string, 0, len(ifaces))
	for _, ifc := range ifaces {
		names = append(names, ifc.Net.Name)
	}
	return strings.Join(names, ",")
}

func collectIPs(cfg config.Config, ifaces []platform.Iface) []net.IP {
	var out []net.IP
	seen := map[string]bool{}
	for _, ifc := range ifaces {
		for _, ip := range ifc.IPs {
			if !seen[ip.String()] {
				seen[ip.String()] = true
				out = append(out, ip)
			}
		}
	}
	return out
}

func ifcIPs(cfg config.Config, ifc platform.Iface) []net.IP {
	return ifc.IPs
}

func sameIPs(a, b []net.IP) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}
