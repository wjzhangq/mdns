package dockerdns

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// forwardTimeout stays below the 4s after which Docker's embedded DNS
	// gives up, so containers get SERVFAIL instead of a timeout.
	forwardTimeout = 3500 * time.Millisecond
	// nextServerDelay is how long a silent nameserver delays trying the next.
	nextServerDelay = time.Second
	maxServers      = 3 // as in glibc
	resolvReload    = 2 * time.Second
)

// upstream forwards queries to the nameservers of the host's resolv.conf.
type upstream struct {
	path string
	port int

	mu      sync.Mutex
	servers []netip.Addr
	loaded  time.Time
}

// nameservers returns the configured servers except self, which would make the
// server forward to itself.
func (u *upstream) nameservers(self netip.Addr) []netip.Addr {
	u.mu.Lock()
	defer u.mu.Unlock()
	if time.Since(u.loaded) >= resolvReload {
		// Keep the previous list if the file is briefly missing while a
		// network manager replaces it.
		if b, err := os.ReadFile(u.path); err == nil {
			u.servers = parseResolvConf(string(b))
		}
		u.loaded = time.Now()
	}
	var out []netip.Addr
	for _, a := range u.servers {
		if a != self && len(out) < maxServers {
			out = append(out, a)
		}
	}
	return out
}

func parseResolvConf(text string) []netip.Addr {
	var out []netip.Addr
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		if a, err := netip.ParseAddr(f[1]); err == nil {
			out = append(out, a.Unmap())
		}
	}
	return out
}

// exchange forwards query and returns the first usable response. A server that
// fails is skipped at once; a silent one is raced against the next after
// nextServerDelay. It returns SERVFAIL when no server answers, or nil when ctx
// is cancelled.
func (u *upstream) exchange(ctx context.Context, query []byte, self netip.Addr, tcp bool) []byte {
	servers := u.nameservers(self)
	qctx, cancel := context.WithTimeout(ctx, forwardTimeout)
	defer cancel()

	results := make(chan []byte, len(servers))
	delay := time.NewTimer(0)
	defer delay.Stop()
	failure := errorReply(query, rcodeServFail)
	next, pending := 0, 0
	for next < len(servers) || pending > 0 {
		select {
		case <-delay.C:
			if next == len(servers) {
				continue
			}
			addr := net.JoinHostPort(servers[next].String(), strconv.Itoa(u.port))
			next++
			pending++
			go func() { results <- attempt(qctx, addr, query, tcp) }()
			delay.Reset(nextServerDelay)
		case resp := <-results:
			pending--
			if resp != nil {
				if rc := resp[3] & 0x0f; rc != rcodeServFail && rc != rcodeRefused {
					return resp
				}
				failure = resp
			}
			delay.Reset(0)
		case <-qctx.Done():
			if ctx.Err() != nil {
				return nil
			}
			return failure
		}
	}
	return failure
}

// attempt sends query to one server and returns its response with the client's
// ID restored, or nil on any failure.
func attempt(ctx context.Context, addr string, query []byte, tcp bool) []byte {
	network := "udp"
	if tcp {
		network = "tcp"
	}
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()

	// Some container resolvers use predictable IDs; pick our own.
	out := append([]byte(nil), query...)
	if _, err := rand.Read(out[:2]); err != nil {
		return nil
	}
	if tcp {
		if writeTCP(c, out) != nil {
			return nil
		}
		resp, err := readTCP(c)
		if err != nil || matchReply(out, resp) != nil {
			return nil
		}
		copy(resp, query[:2])
		return resp
	}
	if _, err := c.Write(out); err != nil {
		return nil
	}
	buf := make([]byte, 65535)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil
		}
		if matchReply(out, buf[:n]) != nil {
			continue
		}
		resp := append([]byte(nil), buf[:n]...)
		copy(resp, query[:2])
		return resp
	}
}

// matchReply checks that resp answers query. Servers may omit the question from
// an error reply.
func matchReply(query, resp []byte) error {
	if len(resp) < headerLen || resp[2]&0x80 == 0 || !bytes.Equal(resp[:2], query[:2]) {
		return errors.New("not a reply to this query")
	}
	if resp[4] == 0 && resp[5] == 0 && resp[3]&0x0f != rcodeSuccess {
		return nil
	}
	want, err := parseQuestion(query)
	if err != nil {
		return err
	}
	got, err := parseQuestion(resp)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("question mismatch")
	}
	return nil
}
