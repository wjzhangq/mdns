// Package systemdns serves registry names and forwards ordinary DNS queries.
package systemdns

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"
)

const (
	dnsPort = 53
	// pollInterval bounds how long containers wait for DNS when Docker starts
	// after mdnsd or docker0 changes address.
	pollInterval = 2 * time.Second
	// subnetRescan limits rescans triggered by unknown sources, so a container
	// on a network created a moment ago is served at once while rejected
	// traffic cannot make every packet walk the interface list.
	subnetRescan   = 100 * time.Millisecond
	maxForwards    = 512
	maxTCPConns    = 128
	tcpIdleTimeout = 10 * time.Second
)

// Config wires a Server. Only Lookup is required.
type Config struct {
	// Lookup returns the addresses of a registered host given its label
	// (without .local), and whether the host is registered at all.
	Lookup func(host string) ([]net.IP, bool)
	Logf   func(format string, a ...any)

	// The remaining fields default to the real system and exist for tests.
	port         int
	upstreamPort int
	resolvConf   string
	role         string
	shared       *upstream
	bridgeAddr   func() (netip.Addr, error)
	subnets      func() []netip.Prefix
}

// Server owns the listeners and follows docker0 as it appears or changes.
type Server struct {
	cfg      Config
	upstream *upstream
	forwards chan struct{}
	tcpConns chan struct{}
	cancel   context.CancelFunc
	done     chan struct{}

	mu       sync.Mutex
	listen   string
	lastErr  string
	allowed  []netip.Prefix
	scanTime time.Time
}

// Start runs the server in the background. Failing to listen is not fatal: it
// is logged, reported by Status, and retried until Close.
func Start(cfg Config) *Server {
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.port == 0 {
		cfg.port = dnsPort
	}
	if cfg.upstreamPort == 0 {
		cfg.upstreamPort = dnsPort
	}
	if cfg.resolvConf == "" {
		cfg.resolvConf = "/etc/resolv.conf"
	}
	if cfg.bridgeAddr == nil {
		cfg.bridgeAddr = BridgeAddr
	}
	if cfg.subnets == nil {
		cfg.subnets = containerSubnets
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		cfg:      cfg,
		upstream: cfg.shared,
		forwards: make(chan struct{}, maxForwards),
		tcpConns: make(chan struct{}, maxTCPConns),
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	if s.upstream == nil {
		s.upstream = newUpstream(cfg)
	}
	go s.run(ctx)
	return s
}

// Close stops the listeners and waits for in-flight queries to be abandoned.
func (s *Server) Close() {
	s.cancel()
	<-s.done
}

// Status returns the address being served, or why nothing is being served.
func (s *Server) Status() (listen, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listen, s.lastErr
}

func (s *Server) run(ctx context.Context) {
	defer close(s.done)
	var cur *listener
	defer func() {
		if cur != nil {
			cur.close()
		}
	}()
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		addr, err := s.cfg.bridgeAddr()
		if cur != nil && (err != nil || addr != cur.addr) {
			cur.close()
			cur = nil
		}
		if cur == nil && err == nil {
			cur, err = s.bind(ctx, addr)
		}
		s.setState(cur, err)
		s.rescan()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// setState records the outcome of a poll and logs only when it changes.
func (s *Server) setState(l *listener, err error) {
	listen, msg := "", ""
	if l != nil {
		listen = netip.AddrPortFrom(l.addr, uint16(s.cfg.port)).String()
	} else if errors.Is(err, os.ErrPermission) {
		msg = permissionHint(s.cfg.port, executable())
	} else if err != nil {
		msg = err.Error()
	}
	s.mu.Lock()
	changed := listen != s.listen || msg != s.lastErr
	s.listen, s.lastErr = listen, msg
	s.mu.Unlock()
	switch {
	case !changed:
	case listen != "" && s.cfg.role == "bridge":
		s.cfg.Logf("system dns (%s): listening on %s; containers: docker run --dns %s", s.cfg.role, listen, l.addr)
	case listen != "":
		s.cfg.Logf("system dns (%s): listening on %s", s.cfg.role, listen)
	default:
		s.cfg.Logf("warning: system dns (%s): %s; retrying", s.cfg.role, msg)
	}
}

// permissionHint explains how to let a non-root process bind a port below 1024.
func permissionHint(port int, exe string) string {
	return fmt.Sprintf("permission denied binding port %d; grant once: sudo setcap cap_net_bind_service=+ep %s, or use 'mdnsd service install'", port, exe)
}

func executable() string {
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "$(command -v mdnsd)"
}

type listener struct {
	addr   netip.Addr
	cancel context.CancelFunc
	udp    *net.UDPConn
	tcp    net.Listener
	wg     sync.WaitGroup
}

func (l *listener) close() {
	l.cancel()
	l.udp.Close()
	l.tcp.Close()
	l.wg.Wait()
}

func (s *Server) bind(ctx context.Context, addr netip.Addr) (*listener, error) {
	ap := netip.AddrPortFrom(addr, uint16(s.cfg.port))
	udp, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(ap))
	if err != nil {
		return nil, err
	}
	tcp, err := net.ListenTCP("tcp4", net.TCPAddrFromAddrPort(ap))
	if err != nil {
		udp.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	l := &listener{addr: addr, cancel: cancel, udp: udp, tcp: tcp}
	l.wg.Add(2)
	go func() {
		defer l.wg.Done()
		s.serveUDP(ctx, l)
	}()
	go func() {
		defer l.wg.Done()
		s.serveTCP(ctx, l)
	}()
	return l, nil
}

func (s *Server) serveUDP(ctx context.Context, l *listener) {
	buf := make([]byte, 65535)
	for {
		n, src, err := l.udp.ReadFromUDPAddrPort(buf)
		if err != nil {
			if !pauseAfter(ctx, err) {
				return
			}
			continue
		}
		if !s.sourceAllowed(src.Addr()) {
			continue
		}
		reply, forward := s.answer(buf[:n], false)
		if !forward {
			if reply != nil {
				_, _ = l.udp.WriteToUDPAddrPort(reply, src)
			}
			continue
		}
		query := append([]byte(nil), buf[:n]...)
		select {
		case s.forwards <- struct{}{}:
		default:
			_, _ = l.udp.WriteToUDPAddrPort(errorReply(query, rcodeServFail), src)
			continue
		}
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			defer func() { <-s.forwards }()
			if resp := s.upstream.exchange(ctx, query, l.addr, false); resp != nil {
				_, _ = l.udp.WriteToUDPAddrPort(resp, src)
			}
		}()
	}
}

func (s *Server) serveTCP(ctx context.Context, l *listener) {
	for {
		c, err := l.tcp.Accept()
		if err != nil {
			if !pauseAfter(ctx, err) {
				return
			}
			continue
		}
		src, err := netip.ParseAddrPort(c.RemoteAddr().String())
		if err != nil || !s.sourceAllowed(src.Addr()) {
			c.Close()
			continue
		}
		select {
		case s.tcpConns <- struct{}{}:
		default:
			c.Close()
			continue
		}
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			defer func() { <-s.tcpConns }()
			s.serveConn(ctx, l, c)
		}()
	}
}

func (s *Server) serveConn(ctx context.Context, l *listener, c net.Conn) {
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	for {
		_ = c.SetDeadline(time.Now().Add(tcpIdleTimeout))
		query, err := readTCP(c)
		if err != nil {
			return
		}
		reply, forward := s.answer(query, true)
		if forward {
			reply = s.upstream.exchange(ctx, query, l.addr, true)
		}
		if reply == nil || writeTCP(c, reply) != nil {
			return
		}
	}
}

// pauseAfter reports whether a listener loop should continue after err, pausing
// briefly so a persistent error cannot spin.
func pauseAfter(ctx context.Context, err error) bool {
	if errors.Is(err, net.ErrClosed) {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(50 * time.Millisecond):
		return true
	}
}

// answer handles a query locally, or reports that it must be forwarded. A nil
// reply without forward means the packet is dropped.
func (s *Server) answer(query []byte, tcp bool) (reply []byte, forward bool) {
	if len(query) < headerLen || query[2]&0x80 != 0 {
		return nil, false
	}
	if query[2]&0x78 != 0 {
		return errorReply(query, rcodeNotImp), false
	}
	q, err := parseQuestion(query)
	if err != nil {
		return errorReply(query, rcodeFormErr), false
	}
	host, ok := localHost(q.name)
	if !ok {
		return nil, true
	}
	ips, found := s.cfg.Lookup(host)
	if !found {
		return buildReply(query, q, rcodeNXDomain, nil, tcp), false
	}
	// A registered host without an address of the queried type is an empty
	// success. musl fails the whole lookup on NXDOMAIN or silence for AAAA.
	return buildReply(query, q, rcodeSuccess, ips, tcp), false
}

func (s *Server) sourceAllowed(a netip.Addr) bool {
	a = a.Unmap()
	s.mu.Lock()
	ok := contains(s.allowed, a)
	stale := time.Since(s.scanTime) >= subnetRescan
	s.mu.Unlock()
	if ok || !stale {
		return ok
	}
	return contains(s.rescan(), a)
}

func (s *Server) rescan() []netip.Prefix {
	nets := s.cfg.subnets()
	s.mu.Lock()
	s.allowed, s.scanTime = nets, time.Now()
	s.mu.Unlock()
	return nets
}

func contains(nets []netip.Prefix, a netip.Addr) bool {
	for _, n := range nets {
		if n.Contains(a) {
			return true
		}
	}
	return false
}

func readTCP(r io.Reader) ([]byte, error) {
	var size [2]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	msg := make([]byte, binary.BigEndian.Uint16(size[:]))
	_, err := io.ReadFull(r, msg)
	return msg, err
}

func writeTCP(w io.Writer, msg []byte) error {
	if len(msg) > 65535 {
		return fmt.Errorf("message too long: %d bytes", len(msg))
	}
	_, err := w.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(msg))), msg...))
	return err
}

type Pair struct{ Host, Bridge *Server }

func hostConfig(cfg Config) Config {
	cfg.role = "host"
	cfg.bridgeAddr = func() (netip.Addr, error) { return netip.MustParseAddr("127.0.0.1"), nil }
	cfg.subnets = func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")} }
	return cfg
}
func newUpstream(cfg Config) *upstream {
	path := cfg.resolvConf
	if path == "" {
		path = "/etc/resolv.conf"
	}
	port := cfg.upstreamPort
	if port == 0 {
		port = dnsPort
	}
	b, err := os.ReadFile(path)
	servers := parseResolvConf(string(b))
	if cfg.Logf != nil && err != nil {
		cfg.Logf("system dns: no upstream servers in %s: %v", path, err)
	}
	return &upstream{servers: servers, port: port}
}
func StartPair(cfg Config) *Pair {
	cfg.role = "bridge"
	cfg.shared = newUpstream(cfg)
	cfg.shared.excluded = func(a netip.Addr) bool { return a == netip.MustParseAddr("127.0.0.1") }
	bridgeServer := Start(cfg)
	host := hostConfig(cfg)
	host.shared = &upstream{port: cfg.shared.port, servers: cfg.shared.servers, excluded: func(a netip.Addr) bool {
		if a == netip.MustParseAddr("127.0.0.1") {
			return true
		}
		if !a.Is4() || a.IsLoopback() {
			return false
		}
		listen, _ := bridgeServer.Status()
		bridge, _ := netip.ParseAddrPort(listen)
		return a == bridge.Addr()
	}}
	return &Pair{Host: Start(host), Bridge: bridgeServer}
}
func (p *Pair) Close() { p.Host.Close(); p.Bridge.Close() }
