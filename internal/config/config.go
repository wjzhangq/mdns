package config

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultGroup     = "224.0.0.251"
	DefaultMdnsPort  = 5353
	DefaultSyncPort  = 5354
	DefaultInterval  = 30 * time.Second
	DefaultPortCheck = 15 * time.Second
)

type Mode int

const (
	ModeConsumer Mode = iota
	ModeService
)

var hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// Config is the full runtime configuration, parsed from command line arguments.
// No configuration file is supported by design.
type Config struct {
	Mode         Mode
	Hostname     string
	Ports        []uint16
	Name         string
	Domain       string
	IPs          []net.IP
	Ifaces       []string
	SyncInterval time.Duration
	PortCheck    time.Duration
	Group        string
	MdnsPort     int
	SyncPort     int
	StateDir     string
}

// ParseArgs parses `mdnsd <hostname> [port1,port2,...] [flags]`.
// With no hostname the daemon runs in consumer mode.
func ParseArgs(args []string) (Config, error) {
	cfg := Config{
		SyncInterval: DefaultInterval,
		PortCheck:    DefaultPortCheck,
		Group:        DefaultGroup,
		MdnsPort:     DefaultMdnsPort,
		SyncPort:     DefaultSyncPort,
	}
	var positional []string
	var ipStrs []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
			continue
		}
		key := strings.TrimLeft(a, "-")
		val := ""
		if j := strings.IndexByte(key, '='); j >= 0 {
			val = key[j+1:]
			key = key[:j]
		} else {
			if i+1 >= len(args) {
				return cfg, fmt.Errorf("flag --%s requires a value", key)
			}
			i++
			val = args[i]
		}
		switch key {
		case "name":
			cfg.Name = val
		case "domain":
			cfg.Domain = val
		case "ip":
			ipStrs = append(ipStrs, splitList(val)...)
		case "iface":
			cfg.Ifaces = append(cfg.Ifaces, splitList(val)...)
		case "sync-interval":
			d, err := time.ParseDuration(val)
			if err != nil || d <= 0 {
				return cfg, fmt.Errorf("invalid --sync-interval %q", val)
			}
			cfg.SyncInterval = d
		case "port-check":
			d, err := time.ParseDuration(val)
			if err != nil || d <= 0 {
				return cfg, fmt.Errorf("invalid --port-check %q", val)
			}
			cfg.PortCheck = d
		case "group":
			cfg.Group = val
		case "state-dir":
			cfg.StateDir = val
		case "mdns-port":
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 || n > 65535 {
				return cfg, fmt.Errorf("invalid --mdns-port %q", val)
			}
			cfg.MdnsPort = n
		case "sync-port":
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 || n > 65535 {
				return cfg, fmt.Errorf("invalid --sync-port %q", val)
			}
			cfg.SyncPort = n
		default:
			return cfg, fmt.Errorf("unknown flag --%s", key)
		}
	}

	if len(positional) > 0 {
		cfg.Hostname = positional[0]
		for _, p := range positional[1:] {
			for _, s := range splitList(p) {
				n, err := strconv.Atoi(s)
				if err != nil || n <= 0 || n > 65535 {
					return cfg, fmt.Errorf("invalid tcp port %q", s)
				}
				cfg.Ports = append(cfg.Ports, uint16(n))
			}
		}
	}
	for _, s := range ipStrs {
		ip := net.ParseIP(s)
		if ip == nil {
			return cfg, fmt.Errorf("invalid ip %q", s)
		}
		cfg.IPs = append(cfg.IPs, ip)
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	if c.Hostname == "" {
		if c.Name != "" || c.Domain != "" || len(c.Ports) > 0 {
			return fmt.Errorf("consumer mode (no hostname) accepts no name/domain/ports")
		}
		c.Mode = ModeConsumer
		return nil
	}
	if len(c.Hostname) > 63 || !hostnameRe.MatchString(c.Hostname) {
		return fmt.Errorf("invalid hostname %q", c.Hostname)
	}
	if net.ParseIP(c.Group) == nil || !net.ParseIP(c.Group).IsMulticast() {
		return fmt.Errorf("invalid multicast group %q", c.Group)
	}
	seen := map[uint16]bool{}
	for _, p := range c.Ports {
		if seen[p] {
			return fmt.Errorf("duplicate port %d", p)
		}
		seen[p] = true
	}
	c.Mode = ModeService
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
