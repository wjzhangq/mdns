package platform

import (
	"errors"
	"fmt"
	"net"
	"runtime"
	"strings"
	"syscall"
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
	return SelectWithIPs(only, nil)
}

// SelectWithIPs selects interfaces like Select and then narrows the published
// addresses to ips when it is non-empty. With only empty, interfaces owning
// the requested addresses are chosen instead of the default-route interface.
func SelectWithIPs(only []string, ips []net.IP) ([]Iface, []Report, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, nil, err
	}
	var reports []Report
	if len(only) > 0 {
		byName := map[string]*net.Interface{}
		for i := range all {
			byName[all[i].Name] = &all[i]
		}
		var out []Iface
		for _, name := range only {
			ni, ok := byName[name]
			if !ok {
				return nil, reports, fmt.Errorf("interface %q not found", name)
			}
			if ni.Flags&net.FlagUp == 0 {
				return nil, reports, fmt.Errorf("interface %q is down", name)
			}
			addrs, reason := usableAddrs(ni, false)
			if len(addrs) == 0 {
				return nil, reports, fmt.Errorf("interface %q has no usable address (%s)", name, reason)
			}
			out = append(out, Iface{Net: *ni, IPs: addrs})
			reports = append(reports, Report{Name: name, State: "selected", Reason: "explicitly requested"})
		}
		out, err := narrowIPs(out, ips)
		if err != nil {
			return nil, reports, err
		}
		return out, reports, nil
	}

	// Address-only narrowing: pick the interfaces that own the requested IPs.
	if len(ips) > 0 {
		var out []Iface
		for i := range all {
			ni := &all[i]
			if ni.Flags&net.FlagUp == 0 || ni.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, _ := usableAddrs(ni, false)
			var keep []net.IP
			for _, ip := range addrs {
				for _, want := range ips {
					if ip.Equal(want) {
						keep = append(keep, ip)
						break
					}
				}
			}
			if len(keep) > 0 {
				out = append(out, Iface{Net: *ni, IPs: keep})
				reports = append(reports, Report{Name: ni.Name, State: "selected", Reason: "owns requested address"})
			}
		}
		if len(out) == 0 {
			return nil, reports, fmt.Errorf("no interface owns the requested address(es)")
		}
		out, err := narrowIPs(out, ips)
		if err != nil {
			return nil, reports, err
		}
		return out, reports, nil
	}

	var eligible []Iface
	for i := range all {
		ni := &all[i]
		addrs, reason := usableAddrs(ni, true)
		if reason != "" {
			reports = append(reports, Report{Name: ni.Name, State: "skipped", Reason: reason})
			continue
		}
		eligible = append(eligible, Iface{Net: *ni, IPs: addrs})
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

// narrowIPs keeps only requested addresses on each interface and fails when a
// requested address is missing from the given set.
func narrowIPs(ifaces []Iface, want []net.IP) ([]Iface, error) {
	if len(want) == 0 {
		return ifaces, nil
	}
	used := make([]bool, len(want))
	var out []Iface
	for _, ifc := range ifaces {
		var keep []net.IP
		for _, ip := range ifc.IPs {
			for i, w := range want {
				if ip.Equal(w) {
					keep = append(keep, ip)
					used[i] = true
					break
				}
			}
		}
		if len(keep) > 0 {
			c := ifc
			c.IPs = keep
			out = append(out, c)
		}
	}
	var missing []string
	for i, ok := range used {
		if !ok {
			missing = append(missing, want[i].String())
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("ip %s not available on the selected interface(s)", strings.Join(missing, ","))
	}
	return out, nil
}

// usableAddrs returns the routable IPv4 unicast addresses of ni, in 4-byte
// form. skipVirtual applies the interface-name blacklist used for automatic
// selection. An interface with no IPv4 yields "no routable unicast address".
func usableAddrs(ni *net.Interface, skipVirtual bool) ([]net.IP, string) {
	if ni.Flags&net.FlagUp == 0 {
		return nil, "interface is down"
	}
	if ni.Flags&net.FlagLoopback != 0 {
		return nil, "loopback interface"
	}
	if skipVirtual {
		if vio, why := nameIsVirtual(ni.Name); vio {
			return nil, why
		}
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
		ip4 := ipn.IP.To4()
		if ip4 == nil {
			continue
		}
		ip := append(net.IP(nil), ip4...)
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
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
	conn, err := netutil.ListenGroup(iface, gaddr)
	if err != nil {
		return fmt.Errorf("join multicast group on %s: %w", iface.Name, err)
	}
	defer conn.Close()
	send, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return err
	}
	defer send.Close()
	if err := netutil.SetMulticastInterface(send, iface); err != nil {
		return fmt.Errorf("select multicast interface %s: %w", iface.Name, err)
	}
	if _, err := send.WriteToUDP([]byte("mdns-selfcheck"), gaddr); err != nil {
		return fmt.Errorf("send multicast probe on %s: %w%s", iface.Name, err, sendErrorHint(runtime.GOOS, err))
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

// sendErrorHint explains the error macOS 15 and later return to programs that
// may not use the local network.
func sendErrorHint(goos string, err error) string {
	if goos != "darwin" || !errors.Is(err, syscall.EHOSTUNREACH) {
		return ""
	}
	return " (macOS may be blocking local network access: check System Settings > Privacy & Security > Local Network, or run as root)"
}

// FirstIface returns the preferred interface for standalone clients.
func FirstIface() (*net.Interface, error) {
	ifaces, _, err := Select(nil)
	if err != nil {
		return nil, err
	}
	return &ifaces[0].Net, nil
}
