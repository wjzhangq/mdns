package ports

import (
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

const (
	DefaultTimeout = 200 * time.Millisecond
	probeWorkers   = 8
)

// Probe checks whether port is reachable on any of the given externally
// reachable addresses. Addresses are dialed concurrently and the first success
// wins. Loopback addresses are never added here by the daemon, so a service
// bound only to 127.0.0.1 reports "closed".
func Probe(port uint16, ips []net.IP, timeout time.Duration) registry.PortStatus {
	st := registry.PortStatus{Port: port, State: "closed", CheckedAt: time.Now()}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	var targets []net.IP
	for _, ip := range ips {
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		targets = append(targets, ip)
	}
	if len(targets) == 0 {
		return st
	}
	results := make(chan bool, len(targets))
	for _, ip := range targets {
		go func(ip net.IP) {
			addr := net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))
			conn, err := net.DialTimeout("tcp", addr, timeout)
			if err == nil {
				conn.Close()
			}
			results <- err == nil
		}(ip)
	}
	for range targets {
		if <-results {
			st.State = "open"
			st.CheckedAt = time.Now()
			return st
		}
	}
	return st
}

// ProbeAll probes every configured port against ips with bounded parallelism,
// preserving the configured port order.
func ProbeAll(list []uint16, ips []net.IP, timeout time.Duration) []registry.PortStatus {
	out := make([]registry.PortStatus, len(list))
	if len(list) == 0 {
		return out
	}
	sem := make(chan struct{}, probeWorkers)
	var wg sync.WaitGroup
	for i, p := range list {
		wg.Add(1)
		go func(i int, p uint16) {
			defer wg.Done()
			sem <- struct{}{}
			out[i] = Probe(p, ips, timeout)
			<-sem
		}(i, p)
	}
	wg.Wait()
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
