//go:build linux

package platform

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// HostsPath returns the system hosts file on Linux.
func HostsPath() string { return "/etc/hosts" }

// CheckSystemMDNS inspects nsswitch.conf, systemd-resolved config and the
// runtime state reported by resolvectl.
func CheckSystemMDNS() SystemMDNSStatus {
	st := SystemMDNSStatus{Fix: []string{
		"temporary: sudo resolvectl multicastdns <iface> yes",
		"persistent: printf '[Resolve]\\nMulticastDNS=yes\\n' | sudo tee /etc/systemd/resolved.conf.d/mdns.conf && sudo systemctl restart systemd-resolved",
		"or install nss-mdns and add mdns4_minimal to the hosts: line in /etc/nsswitch.conf",
	}}
	runtimeNo := false
	if out, err := runCommand(3*time.Second, "resolvectl", "--no-pager", "status"); err == nil {
		yes, no, lines := ParseResolvectlStatus(out)
		st.Evidence = append(st.Evidence, lines...)
		if yes {
			st.Enabled = boolPtr(true)
			st.Summary = "systemd-resolved reports MulticastDNS enabled"
			return st
		}
		runtimeNo = no
		if no {
			st.Evidence = append(st.Evidence, "resolvectl reports MulticastDNS: no on every link")
		}
	}
	if data, err := os.ReadFile("/etc/nsswitch.conf"); err == nil {
		if NSSwitchHasMDNS(string(data)) {
			st.Enabled = boolPtr(true)
			st.Summary = "nss-mdns handles .local via /etc/nsswitch.conf"
			st.Evidence = append(st.Evidence, "nsswitch.conf hosts: line includes an mdns module")
			return st
		}
		st.Evidence = append(st.Evidence, "nsswitch.conf hosts: line has no mdns module")
	} else {
		st.Evidence = append(st.Evidence, "cannot read /etc/nsswitch.conf: "+err.Error())
	}
	files := readResolvedConfs()
	if v, src, ok := ResolvedMulticastSetting(files); ok {
		if enabled, valid := ResolvedMulticastEnabledValue(v); valid {
			st.Evidence = append(st.Evidence, src+": MulticastDNS="+v)
			if enabled && !runtimeNo {
				st.Enabled = boolPtr(true)
				st.Summary = "systemd-resolved config enables MulticastDNS (" + src + ")"
				return st
			}
			if runtimeNo {
				st.Evidence = append(st.Evidence, "the config enables it but the running resolver reports MulticastDNS: no")
			}
		}
	} else {
		st.Evidence = append(st.Evidence, "no MulticastDNS setting in /etc/systemd/resolved.conf or resolved.conf.d")
	}
	st.Enabled = boolPtr(false)
	if runtimeNo {
		st.Summary = "systemd-resolved reports MulticastDNS disabled on every link"
	} else {
		st.Summary = "native mDNS is off (no nss-mdns; systemd-resolved MulticastDNS not enabled)"
	}
	return st
}

func readResolvedConfs() []ConfFile {
	var files []ConfFile
	if b, err := os.ReadFile("/etc/systemd/resolved.conf"); err == nil {
		files = append(files, ConfFile{Name: "/etc/systemd/resolved.conf", Body: string(b)})
	}
	entries, err := os.ReadDir("/etc/systemd/resolved.conf.d")
	if err != nil {
		return files
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		path := filepath.Join("/etc/systemd/resolved.conf.d", e.Name())
		if b, err := os.ReadFile(path); err == nil {
			files = append(files, ConfFile{Name: path, Body: string(b)})
		}
	}
	return files
}
