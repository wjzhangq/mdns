package daemon

import (
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/proxy"
	"github.com/wjzhangq/mdns/internal/refresh"
	"github.com/wjzhangq/mdns/internal/status"
)

func (d *runner) consume(ifaces []platform.Iface, stop <-chan struct{}) error {
	cfg, reg, logf := d.cfg, d.reg, d.logf
	started := time.Now()
	node := d.newNode(false)
	defer node.Close()
	warn, err := openLinks(node, ifaces)
	if err != nil {
		return err
	}
	linkErr := d.logLinkError("", warn)
	logf("consumer mode: listening on %s, not publishing", ifaceNames(ifaces))
	if err := node.StartPeers(cfg.Peers); err != nil {
		return err
	}
	if len(cfg.Peers) > 0 {
		logf("pulling registries from peers: %s", strings.Join(cfg.Peers, ","))
	}

	var proxyPub *proxy.Publisher
	proxyDone := make(chan struct{})
	if cfg.ProxyPublish {
		proxyPub = proxy.New(proxy.Config{
			Registry: reg, Ifaces: netIfacePtrs(ifaces), Group: cfg.Group,
			MdnsPort: cfg.MdnsPort, SyncPort: cfg.SyncPort, Origin: d.origin, Logf: logf,
		})
	}

	var current atomic.Pointer[[]platform.Iface]
	current.Store(&ifaces)
	refresher := refresh.New(refresh.Config{
		Registry: reg,
		Send: func(fqdns []string) error {
			var firstErr error
			for _, ifc := range *current.Load() {
				if err := mdns.SendQuestions(&ifc.Net, cfg.Group, cfg.MdnsPort, fqdns); err != nil && firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", ifc.Net.Name, err)
				}
			}
			return firstErr
		},
		Probe: func(fqdn string) ([]net.IP, error) {
			var firstErr error
			for _, ifc := range *current.Load() {
				ips, err := mdns.QueryIPs(&ifc.Net, cfg.Group, cfg.MdnsPort, fqdn, 800*time.Millisecond)
				if err == nil && len(ips) > 0 {
					return ips, nil
				}
				if err != nil && firstErr == nil {
					firstErr = err
				}
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("no mDNS answer for %s", fqdn)
			}
			return nil, firstErr
		},
		Logf: logf,
	})

	dns := d.startSystemDNS()
	st := d.startStatus(func() status.Info {
		info := status.Info{Mode: "consume", PID: os.Getpid(), StartedAt: started, Hosts: reg.Len(), Conflicts: reg.Conflicts(), Peers: cfg.Peers, SystemDNS: systemDNSStatus(dns), SystemMDNS: refresher.SystemMDNS()}
		if proxyPub != nil {
			info.Proxied = proxyPub.Hostnames()
		}
		return info
	})
	reg.OnChange(func() {
		refresher.Notify()
		if proxyPub != nil {
			proxyPub.Notify()
		}
	})
	if proxyPub != nil {
		go func() {
			defer close(proxyDone)
			proxyPub.Run(stop)
		}()
		logf("proxy-publish: hosts learned from peers on other subnets are published on this link")
	} else {
		close(proxyDone)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		refresher.Run(stop)
	}()

	d.watchIfaces(stop, func(now []platform.Iface, reopen bool) {
		if reopen {
			_ = node.SetInterfaces(nil)
		}
		linkErr = d.logLinkError(linkErr, node.SetInterfaces(netIfaces(now)))
		if !reopen && linksID(now) == linksID(*current.Load()) {
			if proxyPub != nil {
				proxyPub.Rejoin()
			}
			return
		}
		current.Store(&now)
		if proxyPub != nil {
			proxyPub.SetIfaces(netIfacePtrs(now))
		}
		refresher.RenewAll()
		logf("interfaces changed: listening on %s", ifaceNames(now))
	})
	<-done
	<-proxyDone
	if st != nil {
		st.Close()
	}
	if dns != nil {
		dns.Close()
	}
	return nil
}
