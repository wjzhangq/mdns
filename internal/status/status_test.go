package status

import (
	"testing"
	"time"
)

func TestListenAndQuery(t *testing.T) {
	const port = 15460
	started := time.Now().Truncate(time.Second)
	s, err := Listen(port, func() Info {
		return Info{Mode: "consume", PID: 42, StartedAt: started, Hosts: 3, SystemMDNS: "degraded"}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	info, err := Query(port, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode != "consume" || info.PID != 42 || info.Hosts != 3 || info.SystemMDNS != "degraded" || !info.StartedAt.Equal(started) {
		t.Fatalf("info = %+v", info)
	}
	s.Close()
	if _, err := Query(port, 200*time.Millisecond); err == nil {
		t.Fatal("query after close should fail")
	}
}
