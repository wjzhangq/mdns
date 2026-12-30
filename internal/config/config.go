package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/wjzhangq/mdns/internal/registry"
)

const (
	DefaultGroup     = "224.0.0.251"
	DefaultMdnsPort  = 5353
	DefaultSyncPort  = 5354
	DefaultInterval  = 30 * time.Second
	DefaultPortCheck = 15 * time.Second

	// Leave room for the responder's conflict suffix (up to "-63").
	maxHostnameLen = 60
	maxTXTBytes    = 255
)

type Mode int

const (
	ModeConsumer Mode = iota
	ModeService
)

var (
	hostnameRe    = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?$`)
	serviceTypeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
)

// ServiceSpec describes one configured TCP port and its optional service types.
type ServiceSpec struct {
	Port  uint16
	Types []string
}

// Config is the full runtime configuration, parsed from command line arguments.
// No configuration file is supported by design.
type Config struct {
	Mode         Mode
	Hostname     string
	Services     []ServiceSpec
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
	LogFile      string
	// Peers are sync nodes on other subnets ("host" or "host:port").
	Peers []string
	// ProxyPublish (consume only) publishes peer-learned hosts that are off
	// every local subnet as mDNS records on this link.
	ProxyPublish bool
	// SystemDNS serves host and container DNS on loopback/docker bridge (Linux only).
	SystemDNS bool
}

// Ports returns the configured ports in declaration order.
func (c Config) Ports() []uint16 {
	out := make([]uint16, 0, len(c.Services))
	for _, s := range c.Services {
		out = append(out, s.Port)
	}
	return out
}

// ErrHelp is returned when the arguments ask for help.
var ErrHelp = errors.New("help requested")

// Usage describes every argument ParseArgs accepts.
const Usage = `usage:
  mdnsd serve [flags]      publish this host and take part in the registry
  mdnsd consume [flags]    only listen, and keep the system mDNS cache warm
  mdnsd service <install|uninstall|status|restart|logs>
  mdnsd --version

serve only:
  --host NAME              hostname, 1-60 characters (default: machine name truncated to 60)
  --service PORT[:TYPE,..] TCP service to publish, repeatable
  --name TEXT              display name (up to 250 bytes)
  --domain NAME            domain label shown by mdns-cli (up to 248 bytes)
  --port-check DURATION    how often service ports are probed (default 15s)

  Each TXT string (name=, domain=, ports=, svc=) must fit in 255 bytes,
  including the key and all merged services for each service list.

consume only:
  --proxy-publish          publish hosts learned from --peer on this link

both:
  --iface NAME             interface, repeatable or comma separated (default: auto)
  --ip ADDR                publish only this address, repeatable
  --peer HOST[:PORT]       exchange registries with a serve node on another subnet, repeatable
  --system-dns             serve DNS on 127.0.0.1:53 and docker0:53 (Linux, no resolver changes);
                           needs CAP_NET_BIND_SERVICE, not root: use 'service install' or
                           setcap; containers use docker run --dns <docker0 IPv4, logged>
  --sync-interval DURATION announce interval (default 30s)
  --state-dir DIR          where the node ID is stored
  --log-file FILE          also write the log to this file
  --group ADDR             multicast group (default 224.0.0.251)
  --mdns-port PORT         mDNS port (default 5353)
  --sync-port PORT         sync port (default 5354)
`

// ParseArgs parses `mdnsd <serve|consume> [flags]`.
func ParseArgs(args []string) (Config, error) {
	cfg := Config{
		SyncInterval: DefaultInterval,
		PortCheck:    DefaultPortCheck,
		Group:        DefaultGroup,
		MdnsPort:     DefaultMdnsPort,
		SyncPort:     DefaultSyncPort,
	}
	if len(args) == 0 {
		return cfg, fmt.Errorf("missing command (expected serve or consume; see mdnsd --help)")
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		return cfg, ErrHelp
	case "serve":
		cfg.Mode = ModeService
	case "consume":
		cfg.Mode = ModeConsumer
	default:
		return cfg, fmt.Errorf("unknown command %q (expected serve or consume; see mdnsd --help)", args[0])
	}
	rest := args[1:]

	var ipStrs, serviceSpecs []string
	var hostSet bool

	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			return cfg, fmt.Errorf("unexpected argument %q", a)
		}
		key := strings.TrimLeft(a, "-")
		if key == "help" || key == "h" {
			return cfg, ErrHelp
		}
		if key == "proxy-publish" {
			if cfg.Mode != ModeConsumer {
				return cfg, fmt.Errorf("--proxy-publish is only valid for consume")
			}
			cfg.ProxyPublish = true
			continue
		}
		if key == "docker" {
			return cfg, errors.New("--docker removed; use --system-dns for the shared DNS listener")
		}
		if key == "system-dns" {
			cfg.SystemDNS = true
			continue
		}
		val := ""
		if j := strings.IndexByte(key, '='); j >= 0 {
			val = key[j+1:]
			key = key[:j]
		} else {
			if i+1 >= len(rest) {
				return cfg, fmt.Errorf("flag --%s requires a value", key)
			}
			i++
			val = rest[i]
			if val == "-h" || val == "-help" || val == "--help" {
				return cfg, ErrHelp
			}
			if strings.HasPrefix(val, "-") && val != "-" {
				return cfg, fmt.Errorf("flag --%s requires a value before %q (use --%s=VALUE for a literal)", key, val, key)
			}
		}
		switch key {
		case "host":
			if cfg.Mode == ModeConsumer {
				return cfg, fmt.Errorf("consume does not accept --host")
			}
			cfg.Hostname = val
			hostSet = true
		case "service":
			if cfg.Mode == ModeConsumer {
				return cfg, fmt.Errorf("consume does not accept --service")
			}
			serviceSpecs = append(serviceSpecs, val)
		case "name":
			if cfg.Mode == ModeConsumer {
				return cfg, fmt.Errorf("consume does not accept --name")
			}
			cfg.Name = val
		case "domain":
			if cfg.Mode == ModeConsumer {
				return cfg, fmt.Errorf("consume does not accept --domain")
			}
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
		case "log-file":
			cfg.LogFile = val
		case "peer":
			cfg.Peers = append(cfg.Peers, splitList(val)...)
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
	for _, s := range ipStrs {
		ip := net.ParseIP(s)
		if ip == nil {
			return cfg, fmt.Errorf("invalid ip %q", s)
		}
		ip4 := ip.To4()
		if ip4 == nil {
			return cfg, fmt.Errorf("invalid ip %q: only IPv4 is supported", s)
		}
		cfg.IPs = append(cfg.IPs, append(net.IP(nil), ip4...))
	}
	if cfg.Mode == ModeService {
		if !hostSet {
			h, err := DefaultHostname()
			if err != nil {
				return cfg, err
			}
			cfg.Hostname = h
		}
		services, err := parseServices(serviceSpecs)
		if err != nil {
			return cfg, err
		}
		cfg.Services = services
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// DefaultHostname returns the sanitized local OS hostname as a DNS label.
func DefaultHostname() (string, error) {
	h, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("cannot read OS hostname (%v); pass --host", err)
	}
	label := SanitizeHostname(h)
	if label == "" {
		return "", fmt.Errorf("OS hostname %q has no usable label; pass --host", h)
	}
	return label, nil
}

// SanitizeHostname converts an arbitrary host name into a valid DNS label:
// lowercase, invalid characters replaced by "-", leading/trailing "-" trimmed,
// and the result truncated to 60 characters.
func SanitizeHostname(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b []byte
	lastDash := false
	for _, r := range s {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum {
			b = append(b, byte(r))
			lastDash = false
		} else {
			if len(b) == 0 || lastDash {
				continue
			}
			b = append(b, '-')
			lastDash = true
		}
		if len(b) >= maxHostnameLen {
			break
		}
	}
	return strings.Trim(string(b), "-")
}

func parseServices(raws []string) ([]ServiceSpec, error) {
	var out []ServiceSpec
	index := map[uint16]int{}
	for _, raw := range raws {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil, fmt.Errorf("invalid --service %q: empty specification", raw)
		}
		portPart, typesPart, hasTypes := strings.Cut(raw, ":")
		n, err := strconv.Atoi(strings.TrimSpace(portPart))
		if err != nil || n <= 0 || n > 65535 {
			return nil, fmt.Errorf("invalid service port in %q", raw)
		}
		port := uint16(n)
		var types []string
		if hasTypes {
			for _, t := range strings.Split(typesPart, ",") {
				t = strings.ToLower(strings.TrimSpace(t))
				if t == "" {
					return nil, fmt.Errorf("invalid service type in %q", raw)
				}
				if !serviceTypeRe.MatchString(t) {
					return nil, fmt.Errorf("invalid service type %q in %q", t, raw)
				}
				types = appendUnique(types, t)
			}
			if len(types) == 0 {
				return nil, fmt.Errorf("invalid --service %q: missing service type", raw)
			}
		}
		if i, ok := index[port]; ok {
			out[i].Types = appendUnique(out[i].Types, types...)
			continue
		}
		index[port] = len(out)
		out = append(out, ServiceSpec{Port: port, Types: types})
	}
	return out, nil
}

func appendUnique(list []string, items ...string) []string {
	for _, it := range items {
		found := false
		for _, existing := range list {
			if existing == it {
				found = true
				break
			}
		}
		if !found {
			list = append(list, it)
		}
	}
	return list
}

func (c *Config) Validate() error {
	if gip := net.ParseIP(c.Group); gip == nil || !gip.IsMulticast() {
		return fmt.Errorf("invalid multicast group %q", c.Group)
	}
	for _, p := range c.Peers {
		if err := validPeer(p); err != nil {
			return err
		}
	}
	if c.SystemDNS && runtime.GOOS != "linux" {
		return fmt.Errorf("--system-dns is only supported on Linux")
	}
	if c.Mode == ModeConsumer {
		if c.Hostname != "" || c.Name != "" || c.Domain != "" || len(c.Services) > 0 {
			return fmt.Errorf("consume mode accepts no host/name/domain/service")
		}
		if c.ProxyPublish && len(c.Peers) == 0 {
			return fmt.Errorf("--proxy-publish needs at least one --peer (hosts on other subnets are only learned from peers)")
		}
		return nil
	}
	if len(c.Hostname) > maxHostnameLen || !hostnameRe.MatchString(c.Hostname) {
		return fmt.Errorf("invalid hostname %q (expected a DNS label of 1-%d characters)", c.Hostname, maxHostnameLen)
	}
	osHost, _ := os.Hostname()
	if err := c.validateTXT(osHost); err != nil {
		return err
	}
	return c.validateSyncSize(osHost)
}

// Count the full lists before SplitTXT adds continuation keys. Match the
// port:state and port:type+type:state items in daemon/entry.go, including
// repeated ports for groups of more than six types and empty type fields.
func (c *Config) validateTXT(osHost string) error {
	const maxItemTypes = 6
	ports, svc := len("ports="), len("svc=")
	for i, spec := range c.Services {
		if i != 0 {
			ports++ // comma
			svc++
		}
		digits := len(strconv.Itoa(int(spec.Port)))
		ports += digits + len(":o")
		for types := spec.Types; ; {
			n := min(len(types), maxItemTypes)
			svc += digits + len("::o") + len(strings.Join(types[:n], "+"))
			types = types[n:]
			if len(types) == 0 {
				break
			}
			svc++ // comma before the next item for the same port
		}
	}
	for _, field := range []struct {
		key  string
		size int
	}{
		{"name", len("name=") + len(c.Name)},
		{"domain", len("domain=") + len(c.Domain)},
		{"os", len("os=") + len(osHost)},
		{"ports", ports},
		{"svc", svc},
	} {
		if field.size > maxTXTBytes {
			return fmt.Errorf("TXT %s= is %d bytes; maximum is %d bytes including the key", field.key, field.size, maxTXTBytes)
		}
	}
	return nil
}

// Sync can split a snapshot between hosts, but never within one host. Size
// the configured fields with the wire encoder so JSON escaping counts. Leave
// room for the envelope, IDs, sequence, times, TTL and conflict suffix. Only
// explicitly selected addresses are known before interface discovery.
func (c *Config) validateSyncSize(osHost string) error {
	const receiveBytes, runtimeBytes = 9000, 512
	e := registry.Entry{Hostname: c.Hostname, OSHostname: osHost, DisplayName: c.Name, Domain: c.Domain}
	seen := make(map[string]bool)
	for _, ip := range c.IPs {
		if v4 := ip.To4(); v4 != nil && !seen[v4.String()] {
			seen[v4.String()] = true
			e.IPs = append(e.IPs, v4)
		}
	}
	for _, spec := range c.Services {
		// Zero times have the same wire length as whole-second UTC probes.
		e.Services = append(e.Services, registry.Service{Port: spec.Port, Types: spec.Types, State: "closed"})
	}
	b, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode sync entry: %w", err)
	}
	if len(b)+runtimeBytes > receiveBytes {
		return fmt.Errorf("sync entry too large for the %d-byte receive buffer (reserving %d bytes for runtime fields)", receiveBytes, runtimeBytes)
	}
	return nil
}

// validPeer accepts "host" or "host:port" with a non-empty host.
func validPeer(p string) error {
	host, port, err := net.SplitHostPort(p)
	if err != nil {
		host, port = p, ""
	}
	if host == "" || strings.ContainsAny(host, " /") {
		return fmt.Errorf("invalid --peer %q", p)
	}
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
			return fmt.Errorf("invalid --peer %q: bad port", p)
		}
	}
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
