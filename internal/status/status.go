// Package status exposes a read-only, loopback-only status endpoint for a
// running mdnsd so mdns-cli doctor and mdnsd service status can tell whether a
// local daemon is active and in which mode.
package status

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"time"
)

// Info describes the local daemon.
type Info struct {
	Mode      string    `json:"mode"` // "serve" | "consume"
	Hostname  string    `json:"hostname,omitempty"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	Hosts     int       `json:"hosts"`
	Conflicts []string  `json:"conflicts,omitempty"`
	Peers     []string  `json:"peers,omitempty"`
	Proxied   []string  `json:"proxied,omitempty"`
	// DockerDNS is set when the daemon runs with --docker.
	DockerDNS *DockerDNS `json:"docker_dns,omitempty"`
}

// DockerDNS reports the DNS server for containers: the address it serves, or
// why it is not serving.
type DockerDNS struct {
	Listen string `json:"listen,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (d DockerDNS) String() string {
	if d.Listen != "" {
		return "docker dns on " + d.Listen
	}
	if d.Error != "" {
		return "docker dns unavailable: " + d.Error
	}
	return "docker dns starting"
}

// Server answers each TCP connection on 127.0.0.1 with one JSON line.
type Server struct {
	ln net.Listener
}

// Listen binds 127.0.0.1:port (TCP) and serves get() to every connection.
func Listen(port int, get func() Info) (*Server, error) {
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				b, err := json.Marshal(get())
				if err != nil {
					return
				}
				_, _ = c.Write(append(b, '\n'))
			}(c)
		}
	}()
	return s, nil
}

func (s *Server) Close() error { return s.ln.Close() }

// Query reads the local daemon status from 127.0.0.1:port.
func Query(port int, timeout time.Duration) (Info, error) {
	var info Info
	c, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), timeout)
	if err != nil {
		return info, fmt.Errorf("no local mdnsd: %w", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(line, &info); err != nil {
		return info, err
	}
	return info, nil
}
