package daemon

import (
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/proxy"
	"github.com/wjzhangq/mdns/internal/refresh"
	"github.com/wjzhangq/mdns/internal/status"
	peersync "github.com/wjzhangq/mdns/internal/sync"
)

func (d *runner) consume(ifaces []platform.Iface, stop <-chan struct{}) error {
	cfg, reg, logf := d.cfg, d.reg, d.logf
	started := time.Now()
	var nodes []*peersync.Node
	for _, ifc := range ifaces {
		tr, err := peersync.NewPassiveTransport(&ifc.Net, cfg.Group, cfg.SyncPort)
		if err != nil {
			return err
		}
		nodes = append(nodes, peersync.NewNode(d.origin, reg, tr, false, cfg.SyncInterval, d.ttl))
	}
	logf("consumer mode: listening on %d interface(s), not publishing", len(nodes))
	if err := nodes[0].StartPeers(cfg.Peers, cfg.SyncPort); err != nil {
		return err
	}
	if len(cfg.Peers) > 0 {
		logf("pulling registries from peers: %s", strings.Join(cfg.Peers, ","))
	}

	var proxyPub *proxy.Publisher
	proxyDone := make(chan struct{})
	if cfg.ProxyPublish {
		netIfaces := make([]*net.Interface, len(ifaces))
		for i := range ifaces {
			netIfaces[i] = &ifaces[i].Net
		}
		proxyPub = proxy.New(proxy.Config{
			Registry: reg, Ifaces: netIfaces, Group: cfg.Group,
			MdnsPort: cfg.MdnsPort, SyncPort: cfg.SyncPort, Origin: d.origin, Logf: logf,
		})
		go func() {
			defer close(proxyDone)
			proxyPub.Run(stop)
		}()
		logf("proxy-publish: hosts learned from peers on other subnets are published on this link")
	} else {
		close(proxyDone)
	}

	dns := d.startDockerDNS()
	st := d.startStatus(func() status.Info {
		info := status.Info{Mode: "consume", PID: os.Getpid(), StartedAt: started, Hosts: len(reg.List()), Conflicts: reg.Conflicts(), Peers: cfg.Peers, DockerDNS: dockerDNSStatus(dns)}
		if proxyPub != nil {
			info.Proxied = proxyPub.Hostnames()
		}
		return info
	})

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

	<-stop
	<-done
	<-proxyDone
	if st != nil {
		st.Close()
	}
	if dns != nil {
		dns.Close()
	}
	for _, n := range nodes {
		n.Close()
	}
	return nil
}
