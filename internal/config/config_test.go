package config

import (
	"errors"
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
		strings.Repeat("a", 70):         strings.Repeat("a", 63),
		strings.Repeat("a", 62) + "b-c": strings.Repeat("a", 62) + "b",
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

func TestParseDocker(t *testing.T) {
	for _, args := range [][]string{{"serve", "--host", "h", "--docker", "--service", "22"}, {"consume", "--docker"}} {
		cfg, err := ParseArgs(args)
		if runtime.GOOS != "linux" {
			if err == nil {
				t.Errorf("%v: expected an error outside Linux", args)
			}
			continue
		}
		if err != nil || !cfg.Docker {
			t.Errorf("%v: docker=%v err=%v", args, cfg.Docker, err)
		}
	}
	if cfg, err := ParseArgs([]string{"consume"}); err != nil || cfg.Docker {
		t.Errorf("docker mode must be off by default: %v %v", cfg.Docker, err)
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
