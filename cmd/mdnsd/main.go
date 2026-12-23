package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/ports"
	"github.com/wjzhangq/mdns/internal/refresh"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/service"
	"github.com/wjzhangq/mdns/internal/status"
	peersync "github.com/wjzhangq/mdns/internal/sync"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "service" {
		runServiceCmd(os.Args[2:])
		return
	}
	cfg, err := config.ParseArgs(os.Args[1:])
	if err != nil {
		fatal(err)
	}
	ifaces, reports, err := platform.SelectWithIPs(cfg.Ifaces, cfg.IPs)
	if err != nil {
		fatal(err)
	}
	ttl := 3 * cfg.SyncInterval
	if ttl < 6*time.Second {
		ttl = 6 * time.Second
	}
	reg := registry.New(ttl)
	origin := loadOrigin(cfg.StateDir)
	reg.SetOnConflict(func(host string, c registry.Conflict) {
		logf("warning: %s", describeConflict(host, c, origin))
	})

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	if cfg.Mode == config.ModeConsumer {
		runConsumer(cfg, ifaces, reg, origin, ttl, sig)
		return
	}
	runService(cfg, ifaces, reports, reg, origin, ttl, sig)
}

func runConsumer(cfg config.Config, ifaces []platform.Iface, reg *registry.Registry, origin string, ttl time.Duration, sig chan os.Signal) {
	started := time.Now()
	var nodes []*peersync.Node
	for _, ifc := range ifaces {
		tr, err := peersync.NewTransport(&ifc.Net, cfg.Group, cfg.SyncPort)
		if err != nil {
			fatal(err)
		}
		nodes = append(nodes, peersync.NewNode(origin, reg, tr, false, cfg.SyncInterval, ttl))
	}
	logf("consumer mode: listening on %d interface(s), not publishing", len(nodes))

	st := startStatus(cfg, func() status.Info {
		return status.Info{Mode: "consume", PID: os.Getpid(), StartedAt: started, Hosts: len(reg.List()), Conflicts: reg.Conflicts()}
	})

	stop := make(chan struct{})
	refresher := refresh.New(refresh.Config{
		Registry: reg,
		Send: func(fqdns []string) error {
			var firstErr error
			for _, ifc := range ifaces {
				if err := mdns.SendQuestions(&ifc.Net, cfg.Group, cfg.MdnsPort, fqdns); err != nil && firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", ifc.Net.Name, err)
				}
			}
			return firstErr
		},
		Logf: logf,
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		refresher.Run(stop)
	}()

	<-sig
	close(stop)
	<-done
	if st != nil {
		st.Close()
	}
	for _, n := range nodes {
		n.Close()
	}
}

// startStatus serves the loopback status endpoint on the sync port (TCP). A
// failure only disables local status reporting.
func startStatus(cfg config.Config, get func() status.Info) *status.Server {
	s, err := status.Listen(cfg.SyncPort, get)
	if err != nil {
		logf("warning: local status endpoint unavailable: %v", err)
		return nil
	}
	return s
}

func runService(cfg config.Config, ifaces []platform.Iface, reports []platform.Report, reg *registry.Registry, origin string, ttl time.Duration, sig chan os.Signal) {
	ips := collectIPs(cfg, ifaces)
	for _, r := range reports {
		logf("interface %s: %s (%s)", r.Name, r.State, r.Reason)
	}

	entry := registry.Entry{
		Origin:      origin,
		Hostname:    cfg.Hostname,
		OSHostname:  osHostname(),
		IPs:         ips,
		Domain:      cfg.Domain,
		DisplayName: cfg.Name,
		Services:    servicesFor(cfg, ports.ProbeAll(cfg.Ports(), ips, ports.DefaultTimeout)),
	}

	if err := platform.MulticastSelfCheck(&ifaces[0].Net, cfg.Group); err != nil {
		logf("warning: %v", err)
	}
	responders, actual, err := startResponders(cfg, ifaces, buildTXT(entry))
	if err != nil {
		fatal(err)
	}
	if actual != cfg.Hostname {
		logf("hostname %q in use, using %q instead", cfg.Hostname, actual)
	}
	entry.Hostname = actual

	tr, err := peersync.NewTransport(&ifaces[0].Net, cfg.Group, cfg.SyncPort)
	if err != nil {
		closeResponders(responders)
		fatal(err)
	}
	node := peersync.NewNode(origin, reg, tr, true, cfg.SyncInterval, ttl)
	entry = node.SetLocal(entry, time.Now())

	rt := &serviceRuntime{
		cfg:        cfg,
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
	started := time.Now()
	st := startStatus(cfg, func() status.Info {
		return status.Info{Mode: "serve", Hostname: rt.currentEntry().Hostname, PID: os.Getpid(), StartedAt: started, Hosts: len(reg.List()), Conflicts: reg.Conflicts()}
	})
	if st != nil {
		defer st.Close()
	}

	stop := make(chan struct{})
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

	<-sig
	close(stop)
	wg.Wait()
	node.Close()
	rt.close()
}

// serviceRuntime owns the mutable local entry and the responders, serializing
// updates from the port and address monitors.
type serviceRuntime struct {
	cfg        config.Config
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
				e.Services = fresh
				return true
			})
			if changed {
				logf("port state changed: %s", compactServices(updated.Services))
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
				logf("interface rescan failed: %v", err)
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
			logf("interface change: rebuild responders failed: %v", err)
			return
		}
		s.responders = responders
		for _, ifc := range ifaces {
			s.ifaceIPs[ifc.Net.Name] = ifcIPs(s.cfg, ifc)
		}
		if actual != s.entry.Hostname {
			logf("hostname changed on interface update: %q -> %q", s.entry.Hostname, actual)
			s.entry.Hostname = actual
		}
		s.entry.IPs = newIPs
		s.entry = s.node.SetLocal(s.entry, time.Now())
		txt := buildTXT(s.entry)
		for _, r := range s.responders {
			r.Update(txt)
		}
		logf("interface set changed: %s", ifaceNames(ifaces))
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
		logf("addresses changed: %v", s.entry.IPs)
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

func buildTXT(e registry.Entry) []string {
	kv := []string{"id=" + e.Origin, "os=" + e.OSHostname, "ver=" + strconv.FormatUint(e.Seq, 10)}
	if e.DisplayName != "" {
		kv = append(kv, "name="+e.DisplayName)
	}
	if e.Domain != "" {
		kv = append(kv, "domain="+e.Domain)
	}
	if len(e.Services) > 0 {
		kv = append(kv, "ports="+compactPorts(e.Services))
		kv = append(kv, "svc="+compactServices(e.Services))
	}
	return mdns.TXTStrings(kv...)
}

// servicesFor attaches configured service types to probed port states.
func servicesFor(cfg config.Config, probed []registry.Service) []registry.Service {
	types := map[uint16][]string{}
	for _, spec := range cfg.Services {
		types[spec.Port] = spec.Types
	}
	out := make([]registry.Service, len(probed))
	for i, svc := range probed {
		svc.Types = append([]string(nil), types[svc.Port]...)
		out[i] = svc
	}
	return out
}

func compactPorts(list []registry.Service) string {
	parts := make([]string, 0, len(list))
	for _, p := range list {
		state := "c"
		if p.State == "open" {
			state = "o"
		}
		parts = append(parts, fmt.Sprintf("%d:%s", p.Port, state))
	}
	return strings.Join(parts, ",")
}

// compactServices encodes "port:type+type:state" entries; untyped services
// keep an empty type field, e.g. "22::o".
func compactServices(list []registry.Service) string {
	parts := make([]string, 0, len(list))
	for _, p := range list {
		state := "c"
		if p.State == "open" {
			state = "o"
		}
		parts = append(parts, fmt.Sprintf("%d:%s:%s", p.Port, strings.Join(p.Types, "+"), state))
	}
	return strings.Join(parts, ",")
}

func describeConflict(host string, c registry.Conflict, self string) string {
	parts := make([]string, 0, len(c.Claims))
	ownName := false
	for _, cl := range c.Claims {
		ips := make([]string, 0, len(cl.IPs))
		for _, ip := range cl.IPs {
			ips = append(ips, ip.String())
		}
		label := cl.Origin
		if cl.Origin == self {
			label += "(self)"
			ownName = true
		}
		parts = append(parts, fmt.Sprintf("%s seq=%d ips=[%s]", label, cl.Seq, strings.Join(ips, ",")))
	}
	msg := fmt.Sprintf("hostname conflict on %s.local (%s): %s", host, c.Reason, strings.Join(parts, "; "))
	if ownName {
		msg += " -- another node is announcing this host's name"
	}
	return msg
}

func osHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

func loadOrigin(stateDir string) string {
	if stateDir == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			stateDir = filepath.Join(dir, "mdnsd")
		}
	}
	if stateDir != "" {
		path := filepath.Join(stateDir, "origin")
		if b, err := os.ReadFile(path); err == nil {
			if s := strings.TrimSpace(string(b)); len(s) >= 8 {
				return s
			}
		}
		id := newOrigin()
		if err := os.MkdirAll(stateDir, 0o700); err == nil {
			_ = os.WriteFile(path, []byte(id), 0o600)
		}
		return id
	}
	return newOrigin()
}

func newOrigin() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}

func runServiceCmd(args []string) {
	if len(args) == 0 {
		fatal(fmt.Errorf("usage: mdnsd service install -- <serve args...> | mdnsd service uninstall"))
	}
	exe, err := os.Executable()
	if err != nil {
		fatal(err)
	}
	switch args[0] {
	case "install":
		rest := args[1:]
		if len(rest) > 0 && rest[0] == "--" {
			rest = rest[1:]
		}
		cfg, err := config.ParseArgs(rest)
		if err != nil {
			fatal(err)
		}
		if cfg.Mode != config.ModeService {
			fatal(fmt.Errorf("service install requires serve arguments"))
		}
		path, err := service.Install(exe, rest)
		if err != nil {
			fatal(err)
		}
		logf("installed service: %s", path)
	case "uninstall":
		if err := service.Uninstall(); err != nil {
			fatal(err)
		}
		logf("uninstalled service")
	default:
		fatal(fmt.Errorf("unknown service command %q", args[0]))
	}
}

func logf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "mdnsd: "+format+"\n", a...)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "mdnsd: error: %v\n", err)
	os.Exit(1)
}
