package config

import (
	"errors"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseServe(t *testing.T) {
	cfg, err := ParseArgs([]string{
		"serve", "--host", "dev-01", "--name", "Box 01", "--domain=dev-01.corp",
		"--sync-interval", "10s", "--iface", "en0,eth0", "--ip", "192.168.1.20",
		"--service", "8080:openai-compatible,http", "--service", "5173:video",
		"--service", "22",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != ModeService || cfg.Hostname != "dev-01" {
		t.Fatalf("unexpected mode/hostname: %+v", cfg)
	}
	if got := cfg.Ports(); len(got) != 3 || got[0] != 8080 || got[1] != 5173 || got[2] != 22 {
		t.Fatalf("unexpected ports: %v", got)
	}
	if len(cfg.Services[0].Types) != 2 || cfg.Services[0].Types[0] != "openai-compatible" || cfg.Services[0].Types[1] != "http" {
		t.Fatalf("unexpected service types: %+v", cfg.Services[0])
	}
	if len(cfg.Services[2].Types) != 0 {
		t.Fatalf("expected untyped service: %+v", cfg.Services[2])
	}
	if cfg.Name != "Box 01" || cfg.Domain != "dev-01.corp" || cfg.SyncInterval != 10*time.Second {
		t.Fatalf("unexpected flags: %+v", cfg)
	}
	if len(cfg.Ifaces) != 2 || cfg.Ifaces[0] != "en0" || cfg.Ifaces[1] != "eth0" {
		t.Fatalf("unexpected ifaces: %v", cfg.Ifaces)
	}
	if len(cfg.IPs) != 1 || cfg.IPs[0].String() != "192.168.1.20" {
		t.Fatalf("unexpected ips: %v", cfg.IPs)
	}
}

func TestParseDefaultHostname(t *testing.T) {
	want, err := DefaultHostname()
	if err != nil {
		t.Skipf("no usable OS hostname: %v", err)
	}
	cfg, err := ParseArgs([]string{"serve"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hostname != want {
		t.Fatalf("hostname = %q, want %q", cfg.Hostname, want)
	}
}

func TestSanitizeHostname(t *testing.T) {
	cases := map[string]string{
		"Dev_Box 01":                    "dev-box-01",
		"  MAC--Book.local  ":           "mac-book-local",
		"___":                           "",
		strings.Repeat("a", 70):         strings.Repeat("a", 60),
		strings.Repeat("a", 59) + "b-c": strings.Repeat("a", 59) + "b",
		strings.Repeat("a", 59) + "-c":  strings.Repeat("a", 59),
	}
	for in, want := range cases {
		if got := SanitizeHostname(in); got != want {
			t.Errorf("SanitizeHostname(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseServiceMergesDuplicatePorts(t *testing.T) {
	cfg, err := ParseArgs([]string{"serve", "--host", "h", "--service", "8080", "--service", "8080:Video,http", "--service", "8080:video"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Services) != 1 || cfg.Services[0].Port != 8080 {
		t.Fatalf("unexpected services: %+v", cfg.Services)
	}
	if got := strings.Join(cfg.Services[0].Types, ","); got != "video,http" {
		t.Fatalf("types = %q", got)
	}
}

func TestParseConsumer(t *testing.T) {
	cfg, err := ParseArgs([]string{"consume", "--iface", "en0"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != ModeConsumer || len(cfg.Ifaces) != 1 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestParsePeers(t *testing.T) {
	cfg, err := ParseArgs([]string{"consume", "--peer", "10.0.0.1,gw.corp:6000", "--peer=10.0.1.1", "--proxy-publish"})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ProxyPublish || strings.Join(cfg.Peers, " ") != "10.0.0.1 gw.corp:6000 10.0.1.1" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	cfg, err = ParseArgs([]string{"serve", "--host", "h", "--peer", "10.0.0.1"})
	if err != nil || len(cfg.Peers) != 1 {
		t.Fatalf("serve peers: %+v %v", cfg, err)
	}
}

func TestParseSystemDNS(t *testing.T) {
	for _, args := range [][]string{{"serve", "--host", "h", "--system-dns", "--service", "22"}, {"consume", "--system-dns"}} {
		cfg, err := ParseArgs(args)
		if runtime.GOOS != "linux" {
			if err == nil {
				t.Errorf("%v: expected an error outside Linux", args)
			}
			continue
		}
		if err != nil || !cfg.SystemDNS {
			t.Errorf("%v: docker=%v err=%v", args, cfg.SystemDNS, err)
		}
	}
	if cfg, err := ParseArgs([]string{"consume"}); err != nil || cfg.SystemDNS {
		t.Errorf("system DNS mode must be off by default: %v %v", cfg.SystemDNS, err)
	}
}

func TestParseIPRejectsIPv6(t *testing.T) {
	_, err := ParseArgs([]string{"serve", "--host", "dev-01", "--ip", "fd20::1"})
	if err == nil {
		t.Fatal("expected --ip to reject an IPv6 address")
	}
	if !strings.Contains(err.Error(), "only IPv4 is supported") {
		t.Fatalf("error = %q, want only IPv4 is supported", err.Error())
	}
}

func TestParseErrors(t *testing.T) {
	cases := [][]string{
		nil,
		{"bogus"},
		{"serve", "--host", "bad_host"},
		{"serve", "--host", "h", "--service", "70000"},
		{"serve", "--host", "h", "--service", "8080:"},
		{"serve", "--host", "h", "--service", "8080:Bad Type"},
		{"serve", "--host", "h", "--unknown", "x"},
		{"serve", "--host", "h", "--name"},
		{"serve", "--host", "h", "extra"},
		{"consume", "--host", "h"},
		{"consume", "--service", "8080:http"},
		{"consume", "--name", "x"},
		{"serve", "--host", "h", "--group", "192.0.2.1"},
		{"consume", "--group", "192.0.2.1"},
		{"consume", "--proxy-publish"},
		{"serve", "--host", "h", "--proxy-publish", "--peer", "10.0.0.1"},
		{"serve", "--host", "h", "--peer", "10.0.0.1:99999"},
		{"consume", "--peer", ":5354"},
	}
	for _, c := range cases {
		if _, err := ParseArgs(c); err == nil {
			t.Errorf("expected error for %v", c)
		}
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"serve", "--help"}, {"consume", "--iface", "eth0", "-h"}} {
		if _, err := ParseArgs(args); !errors.Is(err, ErrHelp) {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestHostnameReservesConflictSuffix(t *testing.T) {
	host := strings.Repeat("a", 60)
	if cfg, err := ParseArgs([]string{"serve", "--host", host}); err != nil || cfg.Hostname != host {
		t.Fatalf("60-byte hostname: %q, %v", cfg.Hostname, err)
	}
	if _, err := ParseArgs([]string{"serve", "--host", host + "b"}); err == nil || !strings.Contains(err.Error(), "60") {
		t.Errorf("61-byte hostname: %v", err)
	}
	if !strings.Contains(Usage, "60") || !strings.Contains(Usage, "255") {
		t.Error("help must explain the hostname and TXT limits")
	}
}

func TestValidateTXTMetadataBytes(t *testing.T) {
	cfg := Config{Group: DefaultGroup, Mode: ModeService, Hostname: "host",
		Name: strings.Repeat("é", 125), Domain: strings.Repeat("é", 124)}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("255-byte TXT strings: %v", err)
	}
	for _, key := range []string{"name", "domain"} {
		bad := cfg
		if key == "name" {
			bad.Name += "a"
		} else {
			bad.Domain += "a"
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "255") {
			t.Errorf("256-byte %s TXT: %v", key, err)
		}
	}
}

func TestValidateMergedServiceTXT(t *testing.T) {
	args := []string{"serve", "--host", "h"}
	// Seven types produce two items for the same port, separated by a comma.
	// With the last port, len("svc=8080:...:o,8080:...:o,22:x:o") is 255.
	for _, ch := range "abcdefga" {
		args = append(args, "--service", "8080:"+strings.Repeat(string(ch), 32))
	}
	args = append(args, "--service", "22:x")
	if _, err := ParseArgs(args); err != nil {
		t.Fatalf("merged 255-byte svc TXT: %v", err)
	}
	args[len(args)-1] = "22:xy"
	if _, err := ParseArgs(args); err == nil || !strings.Contains(err.Error(), "svc") || !strings.Contains(err.Error(), "255") {
		t.Errorf("merged 256-byte svc TXT: %v", err)
	}
}

func TestValidateAllServicePorts(t *testing.T) {
	cfg := Config{Group: DefaultGroup, Mode: ModeService, Hostname: "h"}
	for port := 1; port <= 43; port++ {
		cfg.Services = append(cfg.Services, ServiceSpec{Port: uint16(port)})
	}
	// Untyped items still need both colons, e.g. "22::c".
	cfg.Services[0].Types = []string{"abc"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("255-byte svc TXT: %v", err)
	}
	cfg.Services[0].Types = []string{"abcd"}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "svc") {
		t.Errorf("256-byte svc TXT: %v", err)
	}
	// The compact legacy list is independently too large at port 52.
	for port := 44; port <= 52; port++ {
		cfg.Services = append(cfg.Services, ServiceSpec{Port: uint16(port)})
	}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "ports") {
		t.Errorf("256-byte ports TXT: %v", err)
	}
}

func TestValidateSingleSyncEntry(t *testing.T) {
	cfg := Config{Group: DefaultGroup, Mode: ModeService, Hostname: "h"}
	for i := 0; i < 390; i++ {
		cfg.IPs = append(cfg.IPs, net.IPv4(192, 168, byte(i/250), byte(i%250+1)))
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid single sync entry: %v", err)
	}
	// JSON escaping expands both values even though each TXT string fits.
	cfg.Name = strings.Repeat("<", 250)
	cfg.Domain = strings.Repeat("&", 248)
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "9000") {
		t.Errorf("oversized sync entry: %v", err)
	}
}

func TestParseFlagValueDoesNotSwallowOptions(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "-help"} {
		if _, err := ParseArgs([]string{"serve", "--name", arg}); !errors.Is(err, ErrHelp) {
			t.Errorf("--name %s: %v", arg, err)
		}
	}
	if _, err := ParseArgs([]string{"serve", "--host", "h", "--name", "--typo"}); err == nil {
		t.Error("accepted an unknown flag as a display name")
	}
	if cfg, err := ParseArgs([]string{"serve", "--host", "h", "--name=--help"}); err != nil || cfg.Name != "--help" {
		t.Errorf("explicit literal flag value: %q, %v", cfg.Name, err)
	}
}

func TestRemovedDocker(t *testing.T) {
	if _, err := ParseArgs([]string{"consume", "--docker"}); err == nil || !strings.Contains(err.Error(), "--system-dns") {
		t.Fatal(err)
	}
}
