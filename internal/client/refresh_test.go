package client

import (
	"net"
	"testing"
	"time"

	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/testnet"
)

func TestQueryDirectIPsStandardPort(t *testing.T) {
	ifi := testnet.Iface(t)
	const port = 15459
	r := mdns.NewResponder(mdns.ResponderConfig{
		Iface:    ifi,
		Group:    "224.0.0.251",
		Port:     port,
		Hostname: "refresh-unit-test",
		IPs:      []net.IP{net.ParseIP("192.0.2.56")},
		TXT:      []string{"id=refresh"},
		SyncPort: 5354,
	})
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	opt := Options{
		Iface: ifi, Group: "224.0.0.251", MdnsPort: port, SyncPort: 5354,
		Timeout: 800 * time.Millisecond,
	}
	ips, err := queryDirectIPs(opt, r.Hostname()+".local", 800*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) == 0 || ips[0].String() != "192.0.2.56" {
		t.Fatalf("ips = %v", ips)
	}
}
