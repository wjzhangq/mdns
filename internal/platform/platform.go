package platform

import (
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
)

// Iface is a selected network interface with its publishable addresses.
type Iface struct {
	Net net.Interface
	IPs []net.IP
}

// Report explains why an interface was selected or skipped.
type Report struct {
	Name   string
	State  string // "selected" | "skipped"
	Reason string
}

// commonVirtualPatterns are interface name prefixes used by container and VM
// software on every platform. OS-specific additions live in iface_<os>.go.
var commonVirtualPatterns = []string{
	"lo", "docker", "br-", "veth", "virbr", "vmnet", "vboxnet",
	"utun", "tun", "tap", "wg", "zt", "tailscale", "podman",
	"cni", "flannel", "cilium", "kube-", "bridge", "awdl", "llw",
}

var virtualPatterns = append(append([]string{}, commonVirtualPatterns...), osExtraPatterns...)

func nameIsVirtual(name string) (bool, string) {
	lower := strings.ToLower(name)
	for _, p := range virtualPatterns {
		if strings.HasPrefix(lower, p) {
			return true, "virtual interface pattern " + p
		}
	}
	return false, ""
}

// Select picks the interface(s) to use. When only is empty it filters out
// virtual interfaces and prefers the interface holding the default route.
func Select(only []string) ([]Iface, []Report, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, nil, err
	}
	var reports []Report
	var eligible []Iface
	byName := map[string]Iface{}
	for _, ni := range all {
		ips, reason := usableAddrs(&ni)
		entry := Iface{Net: ni, IPs: ips}
		byName[ni.Name] = entry
		if reason != "" {
			reports = append(reports, Report{Name: ni.Name, State: "skipped", Reason: reason})
			continue
		}
		eligible = append(eligible, entry)
	}

	if len(only) > 0 {
		var out []Iface
		for _, name := range only {
			e, ok := byName[name]
			if !ok {
				return nil, reports, fmt.Errorf("interface %q not found", name)
			}
			if e.Net.Flags&net.FlagUp == 0 {
				return nil, reports, fmt.Errorf("interface %q is down", name)
			}
			if len(e.IPs) == 0 {
				return nil, reports, fmt.Errorf("interface %q has no usable address", name)
			}
			out = append(out, e)
			reports = append(reports, Report{Name: name, State: "selected", Reason: "explicitly requested"})
		}
		return out, reports, nil
	}

	if len(eligible) == 0 {
		return nil, reports, fmt.Errorf("no usable multicast-capable interface found")
	}
	var chosen Iface
	def := defaultRouteIface()
	if def != "" {
		for _, e := range eligible {
			if e.Net.Name == def {
				chosen = e
				break
			}
		}
	}
	reason := "default route interface"
	if chosen.Net.Name == "" {
		chosen = eligible[0]
		reason = "first eligible interface"
	}
	for _, e := range eligible {
		if e.Net.Name == chosen.Net.Name {
			reports = append(reports, Report{Name: e.Net.Name, State: "selected", Reason: reason})
		} else {
			reports = append(reports, Report{Name: e.Net.Name, State: "skipped", Reason: "not the preferred interface"})
		}
	}
	return []Iface{chosen}, reports, nil
}

func usableAddrs(ni *net.Interface) ([]net.IP, string) {
	if ni.Flags&net.FlagUp == 0 {
		return nil, "interface is down"
	}
	if ni.Flags&net.FlagLoopback != 0 {
		return nil, "loopback interface"
	}
	if vio, why := nameIsVirtual(ni.Name); vio {
		return nil, why
	}
	if ni.Flags&net.FlagMulticast == 0 {
		return nil, "multicast not supported"
	}
	if ni.HardwareAddr == nil && ni.Flags&net.FlagPointToPoint != 0 {
		return nil, "tunnel interface"
	}
	addrs, err := ni.Addrs()
	if err != nil {
		return nil, "cannot read addresses"
	}
	var ips []net.IP
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipn.IP
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			continue
		}
		if ip.To4() == nil && ip.IsMulticast() {
			continue
		}
		ips = append(ips, ip)
	}
	if len(ips) == 0 {
		return nil, "no routable unicast address"
	}
	return ips, ""
}

// MulticastSelfCheck sends a packet to the given multicast group on iface and
// verifies it is received back on a joined multicast socket.
func MulticastSelfCheck(iface *net.Interface, group string) error {
	const port = 45353
	gip := net.ParseIP(group)
	if gip == nil || !gip.IsMulticast() {
		return fmt.Errorf("invalid multicast group %q", group)
	}
	gaddr := &net.UDPAddr{IP: gip, Port: port}
	conn, err := net.ListenMulticastUDP("udp4", iface, gaddr)
	if err != nil {
		return fmt.Errorf("join multicast group on %s: %w", iface.Name, err)
	}
	defer conn.Close()
	send, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return err
	}
	defer send.Close()
	if err := netutil.SetMulticastInterface(send, netutil.InterfaceIPv4(iface)); err != nil {
		return fmt.Errorf("select multicast interface %s: %w", iface.Name, err)
	}
	if _, err := send.WriteToUDP([]byte("mdns-selfcheck"), gaddr); err != nil {
		return fmt.Errorf("send multicast probe on %s: %w", iface.Name, err)
	}
	buf := make([]byte, 64)
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return fmt.Errorf("multicast loopback not received on %s: %w", iface.Name, err)
		}
		if string(buf[:n]) == "mdns-selfcheck" {
			return nil
		}
	}
}

// FirstIface returns the preferred interface for standalone clients.
func FirstIface() (*net.Interface, error) {
	ifaces, _, err := Select(nil)
	if err != nil {
		return nil, err
	}
	return &ifaces[0].Net, nil
}
