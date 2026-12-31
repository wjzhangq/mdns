package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
)

func TestBuildBaseOptionsDoesNotRequireInterface(t *testing.T) {
	f := cliFlags{
		group:    config.DefaultGroup,
		mdnsPort: config.DefaultMdnsPort,
		syncPort: config.DefaultSyncPort,
		timeout:  1500 * time.Millisecond,
		peers:    multiFlag{"10.0.0.2", "10.0.0.3:6000"},
	}
	opt, err := buildBaseOptions(f)
	if err != nil {
		t.Fatal(err)
	}
	if opt.Iface != nil {
		t.Fatalf("interface selected before doctor checks: %v", opt.Iface)
	}
	if want := []string{"10.0.0.2", "10.0.0.3:6000"}; !reflect.DeepEqual(opt.Peers, want) {
		t.Fatalf("peers = %v", opt.Peers)
	}
	f.group = "not-multicast"
	if _, err := buildBaseOptions(f); err == nil {
		t.Fatal("invalid group should fail")
	}
}
