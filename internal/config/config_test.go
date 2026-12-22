package config

import (
	"testing"
	"time"
)

func TestParseService(t *testing.T) {
	cfg, err := ParseArgs([]string{"dev-01", "8080,3000", "--name", "Box 01", "--domain=dev-01.corp", "--sync-interval", "10s"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != ModeService || cfg.Hostname != "dev-01" {
		t.Fatalf("unexpected mode/hostname: %+v", cfg)
	}
	if len(cfg.Ports) != 2 || cfg.Ports[0] != 8080 || cfg.Ports[1] != 3000 {
		t.Fatalf("unexpected ports: %v", cfg.Ports)
	}
	if cfg.Name != "Box 01" || cfg.Domain != "dev-01.corp" || cfg.SyncInterval != 10*time.Second {
		t.Fatalf("unexpected flags: %+v", cfg)
	}
}

func TestParseConsumer(t *testing.T) {
	cfg, err := ParseArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != ModeConsumer {
		t.Fatalf("expected consumer mode, got %v", cfg.Mode)
	}
}

func TestParseErrors(t *testing.T) {
	cases := [][]string{
		{"bad_host"},
		{"dev-01", "70000"},
		{"dev-01", "8080", "8080"},
		{"--unknown", "x"},
		{"dev-01", "--name"},
		{"", "80"},
	}
	for _, c := range cases {
		if _, err := ParseArgs(c); err == nil {
			t.Errorf("expected error for %v", c)
		}
	}
	// consumer mode with service-only flags is rejected
	if _, err := ParseArgs([]string{"--name", "x"}); err == nil {
		t.Errorf("expected error for consumer mode with --name")
	}
	// invalid multicast group is rejected in consumer mode too
	if _, err := ParseArgs([]string{"--group", "192.0.2.1"}); err == nil {
		t.Errorf("expected error for non-multicast group in consumer mode")
	}
}
