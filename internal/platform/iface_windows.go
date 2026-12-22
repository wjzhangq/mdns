//go:build windows

package platform

import (
	"os/exec"
	"strings"
)

var osExtraPatterns = []string{"hyper-v", "vethernet", "npcap", "bluetooth", "teredo", "isatap"}

// defaultRouteIface asks PowerShell for the interface holding 0.0.0.0/0.
func defaultRouteIface() string {
	out, err := exec.Command("powershell", "-NoProfile", "-Command",
		"(Get-NetRoute -DestinationPrefix '0.0.0.0/0' | Sort-Object RouteMetric | Select-Object -First 1).InterfaceAlias").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// SystemResolverHints returns Windows-specific advice for mDNS resolution.
func SystemResolverHints() []string {
	return []string{
		"Windows 10 1803+ resolves .local via the DNS Client, but only on Private network profiles",
		"if resolution fails on a Public network: set the network to Private, or set EnableMulticast=1 under",
		"HKLM\\SYSTEM\\CurrentControlSet\\Services\\Dnscache\\Parameters",
		"check: Resolve-DnsName <host>.local",
	}
}
