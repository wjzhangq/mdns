//go:build windows

package platform

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// HostsPath returns the Windows hosts file.
func HostsPath() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, "System32", "drivers", "etc", "hosts")
}

// CheckSystemMDNS inspects network profiles and the DNS Client EnableMulticast
// registry value.
func CheckSystemMDNS() SystemMDNSStatus {
	st := SystemMDNSStatus{}
	fix := []string{
		`PowerShell (admin): Set-NetConnectionProfile -InterfaceAlias "<iface>" -NetworkCategory Private`,
		`or allow mDNS on public networks: reg add "HKLM\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters" /v EnableMulticast /t REG_DWORD /d 1 /f`,
		`then restart the DNS Client: Restart-Service Dnscache (or reboot)`,
	}
	out, profErr := runCommand(4*time.Second, "powershell", "-NoProfile", "-Command",
		`Get-NetConnectionProfile | ForEach-Object { $_.InterfaceAlias + '|' + $_.NetworkCategory }`)
	profiles := ParseWindowsProfiles(out)
	regOut, regErr := runCommand(2*time.Second, "reg", "query",
		`HKLM\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters`, "/v", "EnableMulticast")
	mc, mcOK := ParseRegEnableMulticast(regOut)
	if mcOK {
		st.Evidence = append(st.Evidence, "EnableMulticast registry value is "+strconv.Itoa(mc))
	}
	var public []WindowsProfile
	for _, p := range profiles {
		st.Evidence = append(st.Evidence, "profile "+p.Alias+": "+p.Category)
		if strings.HasPrefix(strings.ToLower(p.Category), "public") {
			public = append(public, p)
		}
	}
	switch {
	case profErr == nil && len(profiles) > 0 && len(public) == 0:
		st.Enabled = boolPtr(true)
		st.Summary = "network profile is not Public; the DNS Client resolves .local"
		st.Fix = fix
		return st
	case len(public) > 0 && mcOK && mc != 0:
		st.Enabled = boolPtr(true)
		st.Summary = "Public network, but EnableMulticast=1 still allows mDNS"
		st.Fix = fix
		return st
	case len(public) > 0:
		st.Enabled = boolPtr(false)
		st.Summary = "Public network profile disables mDNS (" + public[0].Alias + ")"
		st.Evidence = append(st.Evidence, "EnableMulticast is not enabled")
		fix[0] = `PowerShell (admin): Set-NetConnectionProfile -InterfaceAlias "` + public[0].Alias + `" -NetworkCategory Private`
		st.Fix = fix
		return st
	case mcOK && mc != 0:
		st.Enabled = boolPtr(true)
		st.Summary = "EnableMulticast=1 in the DNS Client registry"
		st.Fix = fix
		return st
	case mcOK:
		st.Enabled = boolPtr(false)
		st.Summary = "EnableMulticast=0 disables mDNS in the DNS Client"
		st.Fix = fix
		return st
	}
	if profErr != nil {
		st.Evidence = append(st.Evidence, "cannot query network profiles: "+profErr.Error())
	}
	if regErr != nil {
		st.Evidence = append(st.Evidence, "cannot read EnableMulticast: "+regErr.Error())
	}
	st.Summary = "could not determine the Windows mDNS setting statically"
	st.Fix = fix
	return st
}
