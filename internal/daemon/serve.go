package daemon

import (
	"errors"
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
	ips := collectIPs(ifaces)
	for _, r := range reports {
		logf("interface %s: %s (%s)", r.Name, r.State, r.Reason)
	}
	started := time.Now()

	// Probe ports, bind/probe mDNS responders and start sync bootstrap
	// concurrently so the first announcements are not delayed by their sum.
	services := make(chan []registry.Service, 1)
	go func() {
		services <- withChangeTimes(nil, servicesFor(cfg, ports.ProbeAll(cfg.Ports(), ips, ports.DefaultTimeout)))
	}()
	node := d.newNode(true)
	type linkStart struct{ warn, err error }
	links := make(chan linkStart, 1)
	go func() {
		warn, err := openLinks(node, ifaces)
		if err == nil {
			err = node.StartPeers(cfg.Peers)
		}
		links <- linkStart{warn, err}
	}()

	if err := platform.MulticastSelfCheck(&ifaces[0].Net, cfg.Group); err != nil {
		logf("warning: %v", err)
	}
	responders, actual, respWarn := prepareResponders(cfg, ifaces)
	if len(responders) == 0 {
		node.Close()
		<-links
		return respWarn
	}
	if actual != cfg.Hostname {
		logf("hostname %q in use, using %q instead", cfg.Hostname, actual)
	}
	link := <-links
	if link.err != nil {
		node.Close()
		closeResponders(responders)
		return link.err
	}
	if len(cfg.Peers) > 0 {
		logf("exchanging registries with peers: %s", strings.Join(cfg.Peers, ","))
	}

	entry := registry.Entry{
		Origin:      d.origin,
		Hostname:    actual,
		OSHostname:  osHostname(),
		IPs:         ips,
		Domain:      cfg.Domain,
		DisplayName: cfg.Name,
		Services:    <-services,
		StartedAt:   started,
	}
	entry = node.SetLocal(entry, time.Now())
	txt := buildTXT(entry)
	for _, r := range responders {
		r.Publish(txt)
	}

	rt := &serviceRuntime{
		runner:     d,
		node:       node,
		entry:      entry,
		responders: responders,
		ifaceIPs:   ipsByLink(ifaces),
		linkErr:    d.logLinkError("", errors.Join(link.warn, respWarn)),
	}
	logf("service mode: %s.local (os=%s, services=%d) on %s", entry.Hostname, entry.OSHostname, len(entry.Services), ifaceNames(ifaces))
	dns := d.startSystemDNS()
	if dns != nil {
		defer dns.Close()
	}
	st := d.startStatus(func() status.Info {
		return status.Info{Mode: "serve", Hostname: rt.currentEntry().Hostname, PID: os.Getpid(), StartedAt: started, Hosts: len(reg.List()), Conflicts: reg.Conflicts(), Peers: cfg.Peers, SystemDNS: systemDNSStatus(dns)}
	})
	if st != nil {
		defer st.Close()
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rt.portMonitor(stop)
	}()
	d.watchIfaces(stop, rt.reconcile)
	wg.Wait()
	node.Close()
	rt.close()
	return nil
}

// serviceRuntime owns the mutable local entry and the responders, serializing
// updates from the port and address monitors.
type serviceRuntime struct {
	*runner
	node       *peersync.Node
	mu         sync.Mutex
	entry      registry.Entry
	responders map[linkID]*mdns.Responder
	ifaceIPs   map[linkID][]net.IP // the interfaces in use, also those without a responder
	linkErr    string
}

// linkID identifies an adapter. The index tells a re-plugged one apart from
// the one the responder's sockets belong to.
type linkID struct {
	name  string
	index int
}

func idOf(ifc platform.Iface) linkID { return linkID{ifc.Net.Name, ifc.Net.Index} }

func ipsByLink(ifaces []platform.Iface) map[linkID][]net.IP {
	out := map[linkID][]net.IP{}
	for _, ifc := range ifaces {
		out[idOf(ifc)] = ifc.IPs
	}
	return out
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
	s.responders = map[linkID]*mdns.Responder{}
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
				s.logf("port state changed: %s", strings.Join(serviceItems(updated.Services), ","))
			}
		}
	}
}

func (s *serviceRuntime) reconcile(ifaces []platform.Iface, reopen bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Move the sync channel first, so a changed entry is announced on the new
	// links.
	if reopen {
		_ = s.node.SetInterfaces(nil)
	}
	linkErr := s.node.SetInterfaces(netIfaces(ifaces))
	defer func() { s.linkErr = s.logLinkError(s.linkErr, linkErr) }()

	sameSet := !reopen && len(ifaces) == len(s.ifaceIPs)
	if sameSet {
		for _, ifc := range ifaces {
			if _, ok := s.ifaceIPs[idOf(ifc)]; !ok {
				sameSet = false
				break
			}
		}
	}
	newIPs := collectIPs(ifaces)

	if !sameSet {
		for _, r := range s.responders {
			r.Close()
		}
		s.responders = map[linkID]*mdns.Responder{}
		responders, actual, err := startResponders(s.cfg, ifaces, buildTXT(s.entry))
		linkErr = errors.Join(linkErr, err)
		if len(responders) == 0 {
			s.ifaceIPs = nil
			// Sync may still be announcing our entry while mDNS retries.
			s.updateLocalIPs(newIPs)
			return
		}
		s.responders = responders
		s.ifaceIPs = ipsByLink(ifaces)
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

	entryIPsChanged := s.updateLocalIPs(newIPs)
	txt := buildTXT(s.entry)
	for _, ifc := range ifaces {
		id := idOf(ifc)
		r := s.responders[id]
		if r == nil {
			r = newResponder(s.cfg, ifc, s.entry.Hostname, txt)
			if err := r.StartAs(s.entry.Hostname); err != nil {
				linkErr = errors.Join(linkErr, err)
				continue
			}
			s.responders[id] = r
			s.ifaceIPs[id] = ifc.IPs
			continue
		}
		r.Rejoin()
		if !sameIPs(s.ifaceIPs[id], ifc.IPs) {
			s.ifaceIPs[id] = ifc.IPs
			r.UpdateIPs(ifc.IPs, txt)
		} else if entryIPsChanged {
			r.Update(txt)
		}
	}
	if entryIPsChanged {
		s.logf("addresses changed: %v", s.entry.IPs)
	}
}

// updateLocalIPs runs under s.mu with the addresses from the interface scan.
func (s *serviceRuntime) updateLocalIPs(ips []net.IP) bool {
	if len(ips) == 0 || sameIPs(s.entry.IPs, ips) {
		return false
	}
	s.entry.IPs = ips
	s.entry = s.node.SetLocal(s.entry, time.Now())
	return true
}

// prepareResponders binds and probes every interface it can without
// publishing yet. The first one that works decides the hostname. err covers
// the interfaces that failed.
func prepareResponders(cfg config.Config, ifaces []platform.Iface) (out map[linkID]*mdns.Responder, hostname string, err error) {
	if len(ifaces) == 0 {
		return nil, "", fmt.Errorf("no interfaces selected")
	}
	out = map[linkID]*mdns.Responder{}
	var errs []error
	for _, ifc := range ifaces {
		if len(out) == 0 {
			r := newResponder(cfg, ifc, cfg.Hostname, nil)
			if err := r.Prepare(); err != nil {
				errs = append(errs, err)
				continue
			}
			hostname = r.Hostname()
			out[idOf(ifc)] = r
			continue
		}
		r := newResponder(cfg, ifc, hostname, nil)
		if err := r.PrepareAs(hostname); err != nil {
			errs = append(errs, err)
			continue
		}
		out[idOf(ifc)] = r
	}
	return out, hostname, errors.Join(errs...)
}

// startResponders publishes on every interface it can. The first one that works
// decides the hostname. err covers the interfaces that failed.
func startResponders(cfg config.Config, ifaces []platform.Iface, txt []string) (out map[linkID]*mdns.Responder, hostname string, err error) {
	if len(ifaces) == 0 {
		return nil, "", fmt.Errorf("no interfaces selected")
	}
	out = map[linkID]*mdns.Responder{}
	var errs []error
	for _, ifc := range ifaces {
		var r *mdns.Responder
		var err error
		if len(out) == 0 {
			r = newResponder(cfg, ifc, cfg.Hostname, txt)
			err = r.Start()
		} else {
			r = newResponder(cfg, ifc, hostname, txt)
			err = r.StartAs(hostname)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		hostname = r.Hostname()
		out[idOf(ifc)] = r
	}
	return out, hostname, errors.Join(errs...)
}

func newResponder(cfg config.Config, ifc platform.Iface, hostname string, txt []string) *mdns.Responder {
	return mdns.NewResponder(mdns.ResponderConfig{
		Iface:    &ifc.Net,
		Group:    cfg.Group,
		Port:     cfg.MdnsPort,
		Hostname: hostname,
		IPs:      ifc.IPs,
		TXT:      txt,
		SyncPort: cfg.SyncPort,
	})
}

func closeResponders(responders map[linkID]*mdns.Responder) {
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

func collectIPs(ifaces []platform.Iface) []net.IP {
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
