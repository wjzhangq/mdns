package platform

import (
	"reflect"
	"testing"
)

func TestNSSwitchHasMDNS(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"hosts: files mdns4_minimal [NOTFOUND=return] dns\n", true},
		{"hosts: files mdns_minimal [NOTFOUND=return] resolve [!UNAVAIL=return] dns\n", true},
		{"hosts: files dns resolve\n", false},
		{"# hosts: files mdns4_minimal\nhosts: files dns\n", false},
		{"passwd: files\n", false},
	}
	for _, c := range cases {
		if got := NSSwitchHasMDNS(c.text); got != c.want {
			t.Errorf("NSSwitchHasMDNS(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

func TestResolvedMulticastSetting(t *testing.T) {
	files := []ConfFile{
		{Name: "main", Body: "[Resolve]\nMulticastDNS=no\n"},
		{Name: "drop-in", Body: "[Resolve]\nMulticastDNS=yes\nLLMNR=no\n"},
	}
	v, src, ok := ResolvedMulticastSetting(files)
	if !ok || v != "yes" || src != "drop-in" {
		t.Fatalf("setting = %q %q %v", v, src, ok)
	}
	if enabled, ok := ResolvedMulticastEnabledValue(v); !ok || !enabled {
		t.Fatal("yes should be enabled")
	}
	if enabled, ok := ResolvedMulticastEnabledValue("resolve"); !ok || !enabled {
		t.Fatal("resolve should be enabled")
	}
	if enabled, ok := ResolvedMulticastEnabledValue("off"); !ok || enabled {
		t.Fatal("off should be disabled")
	}
	if _, ok := ResolvedMulticastEnabledValue("maybe"); ok {
		t.Fatal("maybe should be unknown")
	}
	if _, ok := ResolvedMulticastDNS("[Resolve]\nLLMNR=no\n"); ok {
		t.Fatal("unexpected setting")
	}
}

func TestParseResolvectlStatus(t *testing.T) {
	out := "Global\nLink 2 (eth0)\n    MulticastDNS: no\nLink 3 (wlan0)\n    MulticastDNS: yes\n"
	yes, no, lines := ParseResolvectlStatus(out)
	if !yes || !no || len(lines) != 2 {
		t.Fatalf("yes=%v no=%v lines=%v", yes, no, lines)
	}
}

func TestParseWindowsSettings(t *testing.T) {
	profiles := ParseWindowsProfiles("Wi-Fi|Public\r\nEthernet|Private\r\n")
	want := []WindowsProfile{{Alias: "Wi-Fi", Category: "Public"}, {Alias: "Ethernet", Category: "Private"}}
	if !reflect.DeepEqual(profiles, want) {
		t.Fatalf("profiles = %+v", profiles)
	}
	reg := "\r\nHKEY_LOCAL_MACHINE\\SYSTEM\\CurrentControlSet\\Services\\Dnscache\\Parameters\r\n    EnableMulticast    REG_DWORD    0x1\r\n"
	if v, ok := ParseRegEnableMulticast(reg); !ok || v != 1 {
		t.Fatalf("EnableMulticast = %d %v", v, ok)
	}
}

func TestParseLocalHosts(t *testing.T) {
	text := "# comment\n127.0.0.1 localhost\n192.168.1.5 dev-01.local alias # note\n10.0.0.2 other.example\n"
	got := ParseLocalHosts(text)
	want := []string{"192.168.1.5 dev-01.local alias"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseLocalHosts = %v", got)
	}
}
