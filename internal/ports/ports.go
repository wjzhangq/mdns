package ports

import (
	"net"
	"strconv"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

const DefaultTimeout = 200 * time.Millisecond

// Probe checks whether port is reachable on any of the given externally
// reachable addresses. Loopback addresses are never added here by the daemon,
// so a service bound only to 127.0.0.1 reports "closed".
func Probe(port uint16, ips []net.IP, timeout time.Duration) registry.PortStatus {
	st := registry.PortStatus{Port: port, State: "closed", CheckedAt: time.Now()}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	for _, ip := range ips {
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		addr := net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))
		conn, err := net.DialTimeout("tcp", addr, timeout)
		if err == nil {
			conn.Close()
			st.State = "open"
			st.CheckedAt = time.Now()
			return st
		}
	}
	return st
}

// ProbeAll probes every configured port against ips.
func ProbeAll(list []uint16, ips []net.IP, timeout time.Duration) []registry.PortStatus {
	out := make([]registry.PortStatus, 0, len(list))
	for _, p := range list {
		out = append(out, Probe(p, ips, timeout))
	}
	return out
}

// Changed reports whether any port state differs between old and new.
func Changed(old, new []registry.PortStatus) bool {
	if len(old) != len(new) {
		return true
	}
	for i := range old {
		if old[i].Port != new[i].Port || old[i].State != new[i].State {
			return true
		}
	}
	return false
}
