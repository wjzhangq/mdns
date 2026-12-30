package mdns

import (
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/wjzhangq/mdns/internal/netutil"
)

// answerGrace is how long Query keeps listening after the first answer, for
// other responders that answer the same name.
const answerGrace = 100 * time.Millisecond

// browseGrace is how long Browse keeps listening after the first answer, for
// other responders and trailing additional records.
const browseGrace = 300 * time.Millisecond

// Query sends a single mDNS question on iface and returns the matching answers
// shortly after the first one, or nothing once timeout elapses.
func Query(iface *net.Interface, group string, port int, name string, qtype uint16, timeout time.Duration) ([]Record, error) {
	gaddr := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	conn, send, err := openSocket(iface, port, gaddr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer send.Close()
	msg := &Message{Questions: []Question{{Name: cleanName(name), Type: qtype, Class: ClassIN}}}
	pkt, err := msg.Marshal()
	if err != nil {
		return nil, err
	}
	if _, err := send.WriteToUDP(pkt, gaddr); err != nil {
		return nil, fmt.Errorf("send query: %w", err)
	}
	return collect(conn, timeout, answerGrace, func(r Record) bool {
		return r.Name == cleanName(name) && (qtype == TypeANY || r.Type == qtype)
	})
}

// QueryIPs performs a standard mDNS query for the A record of fqdn.
// The query socket is bound to the mDNS port, so responders answer multicast
// rather than unicast, making the answer visible to the system responder on
// the same link.
func QueryIPs(iface *net.Interface, group string, port int, fqdn string, timeout time.Duration) ([]net.IP, error) {
	recs, err := Query(iface, group, port, fqdn, TypeA, timeout)
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	seen := map[string]bool{}
	for _, r := range recs {
		if r.Type != TypeA {
			continue
		}
		ip := ParseIP(r)
		if ip == nil || seen[ip.String()] {
			continue
		}
		seen[ip.String()] = true
		ips = append(ips, ip)
	}
	return ips, nil
}

// maxQuestionBytes keeps a batched query well inside a single Ethernet frame.
const maxQuestionBytes = 1200

// SendQuestions multicasts A questions for names from the mDNS port
// without waiting for answers. Responders reply via multicast, so the system
// mDNS responder on this host observes and caches the records. Names are
// batched into as few packets as fit. Length is estimated as one question per name.
func SendQuestions(iface *net.Interface, group string, port int, names []string) error {
	if len(names) == 0 {
		return nil
	}
	gaddr := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	send, err := netutil.ListenReuseUDP(port)
	if err != nil {
		return fmt.Errorf("open send socket: %w", err)
	}
	defer send.Close()
	if err := netutil.SetMulticastInterface(send, iface); err != nil {
		return fmt.Errorf("select multicast interface: %w", err)
	}
	flush := func(qs []Question) error {
		if len(qs) == 0 {
			return nil
		}
		pkt, err := (&Message{Questions: qs}).Marshal()
		if err != nil {
			return err
		}
		_, err = send.WriteToUDP(pkt, gaddr)
		return err
	}
	var batch []Question
	size := 12
	for _, n := range names {
		name := cleanName(n)
		cost := len(name) + 2 + 4
		if len(batch) > 0 && size+cost > maxQuestionBytes {
			if err := flush(batch); err != nil {
				return err
			}
			batch, size = nil, 12
		}
		batch = append(batch, Question{Name: name, Type: TypeA, Class: ClassIN})
		size += cost
	}
	return flush(batch)
}

// Browse queries the registration service and returns all records gathered
// within timeout (PTR, SRV, TXT, A).
func Browse(iface *net.Interface, group string, port int, timeout time.Duration) ([]Record, error) {
	gaddr := &net.UDPAddr{IP: net.ParseIP(group), Port: port}
	conn, send, err := openSocket(iface, port, gaddr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer send.Close()
	msg := &Message{Questions: []Question{{Name: ServiceType, Type: TypePTR, Class: ClassIN}}}
	pkt, err := msg.Marshal()
	if err != nil {
		return nil, err
	}
	if _, err := send.WriteToUDP(pkt, gaddr); err != nil {
		return nil, fmt.Errorf("send browse: %w", err)
	}
	return collect(conn, timeout, browseGrace, func(Record) bool { return true })
}

func openSocket(iface *net.Interface, port int, gaddr *net.UDPAddr) (*net.UDPConn, *net.UDPConn, error) {
	recv, err := netutil.ListenGroup(iface, gaddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen multicast: %w", err)
	}
	send, err := netutil.ListenReuseUDP(port)
	if err != nil {
		recv.Close()
		return nil, nil, fmt.Errorf("open send socket: %w", err)
	}
	if err := netutil.SetMulticastInterface(send, iface); err != nil {
		send.Close()
		recv.Close()
		return nil, nil, fmt.Errorf("select multicast interface: %w", err)
	}
	return recv, send, nil
}

func collect(conn *net.UDPConn, timeout, grace time.Duration, match func(Record) bool) ([]Record, error) {
	limit := time.Now().Add(timeout)
	deadline := limit
	buf := make([]byte, 9000)
	var out []Record
	type answerKey struct {
		name       string
		typ, class uint16
		data       string
	}
	live := make(map[answerKey]int)
	for {
		conn.SetReadDeadline(deadline)
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				err = nil
			}
			// Compact withdrawn records once, preserving the order of live answers.
			return slices.DeleteFunc(out, func(r Record) bool { return r.TTL == 0 }), err
		}
		if !isResponse(buf[:n]) {
			continue
		}
		m, err := Unmarshal(buf[:n])
		if err != nil {
			continue
		}
		for _, r := range m.Answers {
			if !match(r) {
				continue
			}
			key := answerKey{r.Name, r.Type, r.Class, string(r.Data)}
			i, seen := live[key]
			switch {
			case r.TTL == 0 && seen:
				out[i] = Record{}
				delete(live, key)
				if len(live) == 0 {
					deadline = limit
				}
			case r.TTL != 0 && !seen:
				live[key] = len(out)
				out = append(out, r)
				if t := time.Now().Add(grace); len(live) == 1 && t.Before(deadline) {
					deadline = t
				}
			}
		}
	}
}

// ResolveA resolves <host>.local to IPs using a direct mDNS A query,
// independent of the OS resolver configuration.
func ResolveA(iface *net.Interface, group string, port int, host string, timeout time.Duration) ([]net.IP, error) {
	fqdn := host
	if !hasLocalSuffix(fqdn) {
		fqdn = host + ".local"
	}
	recs, err := Query(iface, group, port, fqdn, TypeA, timeout)
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	for _, r := range recs {
		if ip := ParseIP(r); ip != nil {
			ips = append(ips, ip)
		}
	}
	return ips, nil
}

func hasLocalSuffix(name string) bool {
	const s = ".local"
	return len(name) > len(s) && name[len(name)-len(s):] == s
}
