package systemdns

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
)

const (
	bridgeName = "docker0"
	sysNet     = "/sys/class/net"
)

// BridgeAddr returns the IPv4 address of docker0, which containers on every
// Docker bridge network can reach.
func BridgeAddr() (netip.Addr, error) {
	ifc, err := net.InterfaceByName(bridgeName)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("interface %s not found (is Docker running?)", bridgeName)
	}
	prefixes := ipv4Prefixes(ifc)
	if len(prefixes) == 0 {
		return netip.Addr{}, fmt.Errorf("interface %s has no IPv4 address", bridgeName)
	}
	return prefixes[0].Addr(), nil
}

// containerSubnets returns the subnets of bridges that only connect containers.
// Queries from anywhere else are ignored so the LAN cannot use this server.
func containerSubnets() []netip.Prefix {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for i := range ifaces {
		if isContainerBridge(sysNet, ifaces[i].Name) {
			out = append(out, ipv4Prefixes(&ifaces[i])...)
		}
	}
	return out
}

// isContainerBridge reports whether name is a bridge whose ports are all veth
// pairs. A bridge with any other port (NIC, bond, VLAN, VM tap) may extend to
// the LAN.
func isContainerBridge(root, name string) bool {
	if _, err := os.Stat(filepath.Join(root, name, "bridge")); err != nil {
		return false
	}
	ports, err := os.ReadDir(filepath.Join(root, name, "brif"))
	if err != nil {
		return false
	}
	for _, p := range ports {
		if !strings.HasPrefix(p.Name(), "veth") {
			return false
		}
	}
	return true
}

func ipv4Prefixes(ifc *net.Interface) []netip.Prefix {
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err == nil && p.Addr().Is4() {
			out = append(out, p)
		}
	}
	return out
}
