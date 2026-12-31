//go:build darwin

package platform

import "os"

// HostsPath returns the macOS hosts file.
func HostsPath() string { return "/etc/hosts" }

// CheckSystemMDNS reports the built-in Bonjour support and flags a per-domain
// resolver override that would replace it for .local.
func CheckSystemMDNS() SystemMDNSStatus {
	st := SystemMDNSStatus{
		Enabled:  boolPtr(true),
		Summary:  "Bonjour resolves .local by default on macOS",
		Evidence: []string{"mDNSResponder is built in; no enable step is needed"},
		Fix:      []string{"if direct multicast works but the OS resolver fails, allow Local Network access for this program in System Settings > Privacy & Security > Local Network"},
	}
	if _, err := os.Stat("/etc/resolver/local"); err == nil {
		st.Summary = "Bonjour is built in, but /etc/resolver/local overrides .local resolution"
		st.Evidence = append(st.Evidence, "/etc/resolver/local exists; remove it if .local should use Bonjour")
	}
	return st
}
