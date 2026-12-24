package daemon

import (
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/wjzhangq/mdns/internal/platform"
	peersync "github.com/wjzhangq/mdns/internal/sync"
)

const (
	defaultIfaceRetry  = 5 * time.Second
	defaultIfaceRescan = 30 * time.Second
)

// waitIfaces returns the interfaces to use, waiting until there are any: a
// service often starts before the network is up. ok is false once stop closed.
func (d *runner) waitIfaces(stop <-chan struct{}) (ifaces []platform.Iface, reports []platform.Report, ok bool) {
	reason := ""
	for {
		ifaces, reports, err := d.selectIfaces()
		if err == nil {
			return ifaces, reports, true
		}
		if err.Error() != reason {
			reason = err.Error()
			d.logf("waiting for a usable network interface: %v", err)
		}
		select {
		case <-stop:
			return nil, nil, false
		case <-time.After(d.ifaceRetry):
		}
	}
}

// watchIfaces rescans the interfaces until stop is closed and passes every
// result to apply. While a scan fails the current interfaces stay in use.
// reopen is set on the first success after a failure: an interface may have
// gone away and come back looking the same, with the old sockets dead.
func (d *runner) watchIfaces(stop <-chan struct{}, apply func(ifaces []platform.Iface, reopen bool)) {
	t := time.NewTicker(d.ifaceRescan)
	defer t.Stop()
	reason := ""
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		ifaces, _, err := d.selectIfaces()
		if err != nil {
			if err.Error() != reason {
				reason = err.Error()
				d.logf("interface rescan failed: %v", err)
			}
			continue
		}
		apply(ifaces, reason != "")
		reason = ""
	}
}

// openLinks opens the sync channel at startup. Interfaces that fail are left to
// the next scan as long as one works; warn is their error.
func openLinks(node *peersync.Node, ifaces []platform.Iface) (warn, err error) {
	err = node.SetInterfaces(netIfaces(ifaces))
	if node.Linked() {
		return err, nil
	}
	return nil, err
}

// logLinkError logs err unless it repeats prev, and returns its text.
func (d *runner) logLinkError(prev string, err error) string {
	if err == nil {
		return ""
	}
	if err.Error() != prev {
		d.logf("warning: %v; retrying on the next interface scan", err)
	}
	return err.Error()
}

// linksID changes whenever an interface is added, removed, re-plugged or given
// other addresses.
func linksID(ifaces []platform.Iface) string {
	var b strings.Builder
	for _, ifc := range ifaces {
		fmt.Fprintf(&b, "%s#%d%v ", ifc.Net.Name, ifc.Net.Index, ifc.IPs)
	}
	return b.String()
}

func netIfaces(ifaces []platform.Iface) []net.Interface {
	out := make([]net.Interface, len(ifaces))
	for i := range ifaces {
		out[i] = ifaces[i].Net
	}
	return out
}

func netIfacePtrs(ifaces []platform.Iface) []*net.Interface {
	out := make([]*net.Interface, len(ifaces))
	for i := range ifaces {
		ifc := ifaces[i].Net
		out[i] = &ifc
	}
	return out
}
