package daemon

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/mdns"
	"github.com/wjzhangq/mdns/internal/registry"
)

func buildTXT(e registry.Entry) []string {
	kv := []string{"id=" + e.Origin, "os=" + e.OSHostname, "ver=" + strconv.FormatUint(e.Seq, 10)}
	if e.DisplayName != "" {
		kv = append(kv, "name="+e.DisplayName)
	}
	if e.Domain != "" {
		kv = append(kv, "domain="+e.Domain)
	}
	if len(e.Services) > 0 {
		kv = append(kv, mdns.SplitTXT("ports", portItems(e.Services))...)
		kv = append(kv, mdns.SplitTXT("svc", serviceItems(e.Services))...)
	}
	return mdns.TXTStrings(kv...)
}

// servicesFor attaches configured service types to probed port states.
func servicesFor(cfg config.Config, probed []registry.Service) []registry.Service {
	types := map[uint16][]string{}
	for _, spec := range cfg.Services {
		types[spec.Port] = spec.Types
	}
	out := make([]registry.Service, len(probed))
	for i, svc := range probed {
		svc.Types = append([]string(nil), types[svc.Port]...)
		out[i] = svc
	}
	return out
}

// withChangeTimes stamps ChangedAt on fresh probe results: a port keeps its
// previous ChangedAt while its state is unchanged, otherwise the probe time.
func withChangeTimes(prev, fresh []registry.Service) []registry.Service {
	old := map[uint16]registry.Service{}
	for _, s := range prev {
		old[s.Port] = s
	}
	out := make([]registry.Service, len(fresh))
	for i, s := range fresh {
		if p, ok := old[s.Port]; ok && p.State == s.State && !p.ChangedAt.IsZero() {
			s.ChangedAt = p.ChangedAt
		} else {
			s.ChangedAt = s.CheckedAt
		}
		out[i] = s
	}
	return out
}

func stateCode(s registry.Service) string {
	if s.State == "open" {
		return "o"
	}
	return "c"
}

// portItems encodes services for readers that do not know "svc", as
// "port:state".
func portItems(list []registry.Service) []string {
	out := make([]string, 0, len(list))
	for _, p := range list {
		out = append(out, fmt.Sprintf("%d:%s", p.Port, stateCode(p)))
	}
	return out
}

// maxItemTypes keeps one item with types of the longest allowed name inside a
// TXT string.
const maxItemTypes = 6

// serviceItems encodes services as "port:type+type:state"; untyped services
// keep an empty type field, e.g. "22::o". A port with many types is repeated.
func serviceItems(list []registry.Service) []string {
	out := make([]string, 0, len(list))
	for _, p := range list {
		types := p.Types
		for {
			n := min(len(types), maxItemTypes)
			out = append(out, fmt.Sprintf("%d:%s:%s", p.Port, strings.Join(types[:n], "+"), stateCode(p)))
			if types = types[n:]; len(types) == 0 {
				break
			}
		}
	}
	return out
}

func describeConflict(host string, c registry.Conflict, self string) string {
	parts := make([]string, 0, len(c.Claims))
	ownName := false
	for _, cl := range c.Claims {
		ips := make([]string, 0, len(cl.IPs))
		for _, ip := range cl.IPs {
			ips = append(ips, ip.String())
		}
		label := cl.Origin
		if cl.Origin == self {
			label += "(self)"
			ownName = true
		}
		parts = append(parts, fmt.Sprintf("%s seq=%d ips=[%s]", label, cl.Seq, strings.Join(ips, ",")))
	}
	msg := fmt.Sprintf("hostname conflict on %s.local (%s): %s", host, c.Reason, strings.Join(parts, "; "))
	if ownName {
		msg += " -- another node is announcing this host's name"
	}
	return msg
}

func osHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}
