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
	"syscall"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/ports"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/service"
	"github.com/wjzhangq/mdns/internal/sync"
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
	ifaces, _, err := platform.Select(cfg.Ifaces)
	if err != nil {
		fatal(err)
	}
	ttl := 3 * cfg.SyncInterval
	if ttl < 6*time.Second {
		ttl = 6 * time.Second
	}
	reg := registry.New(ttl)
	origin := loadOrigin(cfg.StateDir)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	if cfg.Mode == config.ModeConsumer {
		runConsumer(cfg, ifaces, reg, origin, ttl, sig)
		return
	}
	runService(cfg, ifaces, reg, origin, ttl, sig)
}

func runConsumer(cfg config.Config, ifaces []platform.Iface, reg *registry.Registry, origin string, ttl time.Duration, sig chan os.Signal) {
	var nodes []*sync.Node
	for _, ifc := range ifaces {
		tr, err := sync.NewTransport(&ifc.Net, cfg.Group, cfg.SyncPort)
		if err != nil {
			fatal(err)
		}
		nodes = append(nodes, sync.NewNode(origin, reg, tr, false, cfg.SyncInterval, ttl))
	}
	logf("consumer mode: listening on %d interface(s), not publishing", len(nodes))
	<-sig
	for _, n := range nodes {
		n.Close()
	}
}

func runService(cfg config.Config, ifaces []platform.Iface, reg *registry.Registry, origin string, ttl time.Duration, sig chan os.Signal) {
	ips := collectIPs(cfg, ifaces)
	_, reports, _ := platform.Select(cfg.Ifaces)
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
		Ports:       ports.ProbeAll(cfg.Ports, ips, ports.DefaultTimeout),
	}

	var responders []*mdns.Responder
	for i, ifc := range ifaces {
		rc := mdns.ResponderConfig{
			Iface:    &ifc.Net,
			Group:    cfg.Group,
			Port:     cfg.MdnsPort,
			Hostname: cfg.Hostname,
			IPs:      ifcIPs(cfg, ifc),
			TXT:      buildTXT(entry),
			SyncPort: cfg.SyncPort,
		}
		if i == 0 {
			if err := platform.MulticastSelfCheck(&ifc.Net); err != nil {
				logf("warning: %v", err)
			}
		}
		// Start probes for a free hostname on the first interface.
		r := mdns.NewResponder(rc)
		if err := r.Start(); err != nil {
			fatal(err)
		}
		if i == 0 && r.Hostname() != cfg.Hostname {
			logf("hostname %q in use, using %q instead", cfg.Hostname, r.Hostname())
		}
		responders = append(responders, r)
	}
	// Unify the hostname across interfaces.
	actual := responders[0].Hostname()
	entry.Hostname = actual

	tr, err := sync.NewTransport(&ifaces[0].Net, cfg.Group, cfg.SyncPort)
	if err != nil {
		fatal(err)
	}
	node := sync.NewNode(origin, reg, tr, true, cfg.SyncInterval, ttl)
	entry = node.SetLocal(entry, time.Now())

	txt := buildTXT(entry)
	for _, r := range responders {
		r.Update(txt)
	}
	logf("service mode: %s.local (os=%s, ports=%d) on %d interface(s)", entry.Hostname, entry.OSHostname, len(entry.Ports), len(ifaces))

	stop := make(chan struct{})
	go portMonitor(cfg, node, responders, ips, entry, stop)
	go ipMonitor(cfg, ifaces, node, responders, entry, stop)

	<-sig
	close(stop)
	node.Close()
	for _, r := range responders {
		r.Close()
	}
}

func portMonitor(cfg config.Config, node *sync.Node, responders []*mdns.Responder, ips []net.IP, entry registry.Entry, stop chan struct{}) {
	if len(cfg.Ports) == 0 {
		return
	}
	t := time.NewTicker(cfg.PortCheck)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			fresh := ports.ProbeAll(cfg.Ports, ips, ports.DefaultTimeout)
			if !ports.Changed(entry.Ports, fresh) {
				continue
			}
			entry.Ports = fresh
			entry = node.SetLocal(entry, time.Now())
			txt := buildTXT(entry)
			for _, r := range responders {
				r.Update(txt)
			}
			logf("port state changed: %s", compactPorts(entry.Ports))
		}
	}
}

func ipMonitor(cfg config.Config, initial []platform.Iface, node *sync.Node, responders []*mdns.Responder, entry registry.Entry, stop chan struct{}) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	cur := map[string][]net.IP{}
	for _, ifc := range initial {
		cur[ifc.Net.Name] = ifcIPs(cfg, ifc)
	}
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			now, _, err := platform.Select(cfg.Ifaces)
			if err != nil {
				logf("interface rescan failed: %v", err)
				continue
			}
			changed := false
			for i, ifc := range now {
				ips := ifcIPs(cfg, ifc)
				if !sameIPs(cur[ifc.Net.Name], ips) {
					changed = true
					cur[ifc.Net.Name] = ips
					if i < len(responders) {
						responders[i].UpdateIPs(ips, buildTXT(entry))
					}
				}
			}
			if changed {
				entry.IPs = collectIPs(cfg, now)
				entry = node.SetLocal(entry, time.Now())
				txt := buildTXT(entry)
				for _, r := range responders {
					r.Update(txt)
				}
				logf("addresses changed: %v", entry.IPs)
			}
		}
	}
}

func collectIPs(cfg config.Config, ifaces []platform.Iface) []net.IP {
	if len(cfg.IPs) > 0 {
		return append([]net.IP(nil), cfg.IPs...)
	}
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
	if len(cfg.IPs) > 0 {
		return append([]net.IP(nil), cfg.IPs...)
	}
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
	if len(e.Ports) > 0 {
		kv = append(kv, "ports="+compactPorts(e.Ports))
	}
	return mdns.TXTStrings(kv...)
}

func compactPorts(list []registry.PortStatus) string {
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
		buf := make([]byte, 8)
		_, _ = rand.Read(buf)
		id := hex.EncodeToString(buf)
		if err := os.MkdirAll(stateDir, 0o700); err == nil {
			_ = os.WriteFile(path, []byte(id), 0o600)
		}
		return id
	}
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func runServiceCmd(args []string) {
	if len(args) == 0 {
		fatal(fmt.Errorf("usage: mdnsd service install|uninstall -- <mdnsd args...>"))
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
