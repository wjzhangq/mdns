// Package doctor runs the diagnostic checks behind `mdns-cli doctor`.
package doctor

import (
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wjzhangq/mdns/internal/client"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/status"
)

// Status is the outcome of one check.
type Status string

const (
	Pass Status = "pass"
	Warn Status = "warn"
	Fail Status = "fail"
	Info Status = "info"
)

// Check is one diagnostic result.
type Check struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Status  Status   `json:"status"`
	Summary string   `json:"summary,omitempty"`
	Lines   []string `json:"lines,omitempty"`
	Fix     []string `json:"fix,omitempty"`
}

// Summary counts check outcomes.
type Summary struct {
	Pass int `json:"pass"`
	Warn int `json:"warn"`
	Fail int `json:"fail"`
	Info int `json:"info"`
}

// Report is the full doctor result.
type Report struct {
	Checks  []Check `json:"checks"`
	Summary Summary `json:"summary"`
}

// Failed reports whether any check failed.
func (r Report) Failed() bool { return r.Summary.Fail > 0 }

// ExitCode is 1 when any check failed, else 0.
func (r Report) ExitCode() int {
	if r.Failed() {
		return 1
	}
	return 0
}

// WriteText renders the report for humans.
func (r Report) WriteText(w io.Writer) {
	for _, c := range r.Checks {
		fmt.Fprintf(w, "[%s] %s: %s\n", statusLabel(c.Status), c.Title, c.Summary)
		for _, l := range c.Lines {
			fmt.Fprintf(w, "  %s\n", l)
		}
		if c.Status == Warn || c.Status == Fail {
			for _, f := range c.Fix {
				fmt.Fprintf(w, "  fix: %s\n", f)
			}
		}
	}
	fmt.Fprintf(w, "doctor: %d passed, %d warnings, %d failures", r.Summary.Pass, r.Summary.Warn, r.Summary.Fail)
	if r.Summary.Info > 0 {
		fmt.Fprintf(w, ", %d info", r.Summary.Info)
	}
	fmt.Fprintln(w)
}

func statusLabel(s Status) string {
	switch s {
	case Pass:
		return " OK "
	case Warn:
		return "WARN"
	case Fail:
		return "FAIL"
	default:
		return "INFO"
	}
}

// Config wires Run to the network, OS and status sources. Nil fields use the
// real implementations; tests replace them with fakes.
type Config struct {
	Opt  client.Options
	Only []string

	Select        func([]string) ([]platform.Iface, []platform.Report, error)
	SelfCheck     func(*net.Interface, string) error
	SystemMDNS    func() platform.SystemMDNSStatus
	SystemResolve func(string) ([]net.IP, error)
	ClientResolve func(client.Options, string) ([]net.IP, error)
	Fetch         func(client.Options) client.FetchResult
	StatusQuery   func(int, time.Duration) (status.Info, error)
	HostsPath     func() string
	ReadFile      func(string) ([]byte, error)
}

func (c *Config) defaults() {
	if c.Select == nil {
		c.Select = platform.Select
	}
	if c.SelfCheck == nil {
		c.SelfCheck = platform.MulticastSelfCheck
	}
	if c.SystemMDNS == nil {
		c.SystemMDNS = platform.CheckSystemMDNS
	}
	if c.SystemResolve == nil {
		c.SystemResolve = client.SystemResolve
	}
	if c.ClientResolve == nil {
		c.ClientResolve = client.ClientResolve
	}
	if c.Fetch == nil {
		c.Fetch = client.FetchReport
	}
	if c.StatusQuery == nil {
		c.StatusQuery = status.Query
	}
	if c.HostsPath == nil {
		c.HostsPath = platform.HostsPath
	}
	if c.ReadFile == nil {
		c.ReadFile = os.ReadFile
	}
}

func (r *Report) add(c Check) {
	r.Checks = append(r.Checks, c)
	switch c.Status {
	case Pass:
		r.Summary.Pass++
	case Warn:
		r.Summary.Warn++
	case Fail:
		r.Summary.Fail++
	default:
		r.Summary.Info++
	}
}

// Run executes every diagnostic check and returns the report.
func Run(cfg Config) Report {
	cfg.defaults()
	var rep Report
	ifaces, reports, selErr := cfg.Select(cfg.Only)

	// 1. Interface selection.
	iChk := Check{ID: "interfaces", Title: "interfaces"}
	for _, r := range reports {
		iChk.Lines = append(iChk.Lines, fmt.Sprintf("%-16s %-8s %s", r.Name, r.State, r.Reason))
	}
	switch {
	case selErr != nil:
		iChk.Status = Fail
		iChk.Summary = "interface selection failed: " + selErr.Error()
		iChk.Fix = []string{"check --iface, or connect a routable IPv4 interface and retry"}
	case len(ifaces) == 0:
		iChk.Status = Fail
		iChk.Summary = "no usable interface selected"
		iChk.Fix = []string{"connect a routable IPv4 interface or pass --iface <name>"}
	default:
		iChk.Status = Pass
		iChk.Summary = fmt.Sprintf("%d interface(s) selected", len(ifaces))
	}
	rep.add(iChk)

	// 2. Multicast self-check.
	mChk := Check{ID: "multicast", Title: "multicast self-check"}
	selfOK := false
	if len(ifaces) == 0 {
		mChk.Status = Info
		mChk.Summary = "skipped: no usable interface"
	} else {
		for i := range ifaces {
			ifc := &ifaces[i]
			if err := cfg.SelfCheck(&ifc.Net, cfg.Opt.Group); err != nil {
				mChk.Lines = append(mChk.Lines, fmt.Sprintf("%-16s FAIL: %v", ifc.Net.Name, err))
			} else {
				selfOK = true
				mChk.Lines = append(mChk.Lines, fmt.Sprintf("%-16s ok", ifc.Net.Name))
			}
		}
		if selfOK {
			mChk.Status = Pass
			mChk.Summary = "multicast loopback works on at least one interface"
		} else {
			mChk.Status = Fail
			mChk.Summary = "multicast loopback failed on every selected interface"
			mChk.Fix = []string{
				"allow multicast between hosts (Wi-Fi client isolation, IGMP snooping) and check firewall rules",
				"on macOS allow Local Network access in System Settings > Privacy & Security > Local Network",
			}
		}
	}
	rep.add(mChk)

	// 3. Static OS mDNS configuration.
	sys := cfg.SystemMDNS()
	sChk := Check{ID: "system-mdns-config", Title: "system mDNS config", Lines: sys.Evidence, Fix: sys.Fix}
	switch {
	case sys.Enabled == nil:
		sChk.Status = Info
		sChk.Summary = sys.Summary
		if sChk.Summary == "" {
			sChk.Summary = "could not determine the OS mDNS setting"
		}
	case *sys.Enabled:
		sChk.Status = Pass
		sChk.Summary = sys.Summary
	default:
		sChk.Status = Warn
		sChk.Summary = sys.Summary
	}
	rep.add(sChk)

	// Discovery runs once and feeds the registry and resolution checks.
	opt := cfg.Opt
	if len(ifaces) > 0 {
		ni := ifaces[0].Net
		opt.Iface = &ni
	}
	var fr client.FetchResult
	haveFetch := len(ifaces) > 0 || len(opt.Peers) > 0
	if haveFetch {
		fr = cfg.Fetch(opt)
	}

	// 4. Discovery channels.
	rep.add(discoveryCheck(fr, opt, haveFetch, selfOK))

	// 5. Registry health.
	rep.add(registryCheck(fr.Entries))

	// 6. Host resolution comparison.
	rep.add(resolutionCheck(cfg, opt, fr.Entries, sys))

	// 7. Local daemon.
	rep.add(daemonCheck(cfg, opt.SyncPort, sys))

	// 8. Hosts file overrides.
	rep.add(hostsCheck(cfg))

	return rep
}

func discoveryCheck(fr client.FetchResult, opt client.Options, haveFetch, selfOK bool) Check {
	c := Check{ID: "discovery", Title: "discovery"}
	if !haveFetch {
		c.Status = Info
		c.Summary = "skipped: no usable interface or peer"
		return c
	}
	if fr.SyncErr != nil {
		c.Lines = append(c.Lines, fmt.Sprintf("sync (udp %d): FAIL: %v", opt.SyncPort, fr.SyncErr))
	} else {
		c.Lines = append(c.Lines, fmt.Sprintf("sync (udp %d): ok, %d host(s)", opt.SyncPort, len(fr.SyncEntries)))
	}
	if fr.SyncDiag.LinkErr != nil {
		c.Lines = append(c.Lines, fmt.Sprintf("link request: FAIL: %v", fr.SyncDiag.LinkErr))
	}
	for _, p := range fr.SyncDiag.Peers {
		switch {
		case p.Err != "":
			c.Lines = append(c.Lines, fmt.Sprintf("peer %s: error: %s", p.Peer, p.Err))
		case p.Answered:
			c.Lines = append(c.Lines, fmt.Sprintf("peer %s: answered", p.Peer))
		default:
			c.Lines = append(c.Lines, fmt.Sprintf("peer %s: no answer", p.Peer))
		}
	}
	if fr.BrowseErr != nil {
		c.Lines = append(c.Lines, fmt.Sprintf("mdns browse (udp %d): FAIL: %v", opt.MdnsPort, fr.BrowseErr))
	} else {
		c.Lines = append(c.Lines, fmt.Sprintf("mdns browse (udp %d): ok, %d host(s)", opt.MdnsPort, len(fr.BrowseEntries)))
	}
	unansweredPeer := false
	for _, p := range fr.SyncDiag.Peers {
		if !p.Answered {
			unansweredPeer = true
		}
	}
	switch {
	case fr.Err != nil:
		c.Status = Fail
		c.Summary = "discovery failed: " + fr.Err.Error()
		c.Fix = []string{
			fmt.Sprintf("check that UDP %d (sync) and UDP %d (mDNS) reach the other hosts through firewalls", opt.SyncPort, opt.MdnsPort),
			"check multicast forwarding (Wi-Fi isolation, IGMP snooping) or use --peer for other subnets",
		}
	case fr.SyncErr != nil && len(fr.BrowseEntries) > 0:
		c.Status = Warn
		c.Summary = fmt.Sprintf("sync channel (udp %d) failed; mDNS browse still works", opt.SyncPort)
		c.Fix = []string{fmt.Sprintf("sync port %d may be blocked or occupied; check --sync-port and firewall rules", opt.SyncPort)}
	case fr.BrowseErr != nil && len(fr.SyncEntries) > 0:
		c.Status = Warn
		c.Summary = fmt.Sprintf("mDNS browse (udp %d) failed; sync channel still works", opt.MdnsPort)
		c.Fix = []string{fmt.Sprintf("mDNS port %d may be blocked; other tools using mDNS may also fail", opt.MdnsPort)}
	case len(fr.Entries) == 0:
		c.Status = Warn
		c.Summary = "no nodes answered"
		if selfOK {
			if len(opt.Peers) > 0 {
				c.Lines = append(c.Lines, "multicast works locally, but neither the link nor --peer nodes answered")
				c.Fix = []string{"check that each peer runs `mdnsd serve`, is reachable over UDP, and no NAT sits in between"}
			} else {
				c.Lines = append(c.Lines,
					"multicast works locally, but no node answered; common causes:",
					"  - Wi-Fi AP/client isolation (guest networks) blocks client-to-client traffic",
					"  - IGMP snooping without a querier drops multicast",
					"  - nodes are on another subnet/VLAN/VPN; use --peer <host>[:port]",
				)
			}
		}
	default:
		src := fr.Source
		if src == "" {
			src = "none"
		}
		c.Status = Pass
		c.Summary = fmt.Sprintf("%d host(s) via %s", len(fr.Entries), src)
	}
	if fr.Err == nil && unansweredPeer && c.Status == Pass {
		c.Status = Warn
		c.Summary += "; some --peer nodes did not answer"
		c.Fix = append(c.Fix, "check that each peer runs `mdnsd serve` and UDP is reachable (no NAT)")
	}
	return c
}

func registryCheck(entries []registry.Entry) Check {
	c := Check{ID: "registry", Title: "registry health"}
	if len(entries) == 0 {
		c.Status = Info
		c.Summary = "no registry entries to check"
		return c
	}
	var conflicts []string
	for _, e := range entries {
		if e.Conflict != nil {
			conflicts = append(conflicts, fmt.Sprintf("%s.local (%s, %d claimant(s))", e.Hostname, e.Conflict.Reason, len(e.Conflict.Claims)))
		}
	}
	if len(conflicts) == 0 {
		c.Status = Pass
		c.Summary = fmt.Sprintf("no conflicts across %d host(s)", len(entries))
		return c
	}
	c.Status = Warn
	c.Summary = fmt.Sprintf("%d hostname conflict(s)", len(conflicts))
	c.Lines = conflicts
	c.Fix = []string{"rename one claimant or inspect with `mdns-cli query <host>` (conflicts are marked, not enforced)"}
	return c
}

type hostResult struct {
	entry    registry.Entry
	sysIPs   []net.IP
	sysErr   error
	cliIPs   []net.IP
	cliErr   error
	sysOK    bool
	cliOK    bool
	mismatch bool
}

func resolutionCheck(cfg Config, opt client.Options, entries []registry.Entry, sys platform.SystemMDNSStatus) Check {
	c := Check{ID: "resolution", Title: "host resolution"}
	if len(entries) == 0 {
		c.Status = Info
		c.Summary = "skipped: no registered hosts to test"
		if sys.Summary != "" {
			c.Lines = append(c.Lines, "static system mDNS config: "+sys.Summary)
		}
		return c
	}
	results := make([]hostResult, len(entries))
	slots := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Add(1)
		slots <- struct{}{}
		go func(i int, e registry.Entry) {
			defer wg.Done()
			defer func() { <-slots }()
			fqdn := e.Hostname + ".local"
			r := hostResult{entry: e}
			var sysWG sync.WaitGroup
			sysWG.Add(2)
			go func() { defer sysWG.Done(); r.sysIPs, r.sysErr = cfg.SystemResolve(fqdn) }()
			go func() { defer sysWG.Done(); r.cliIPs, r.cliErr = cfg.ClientResolve(opt, fqdn) }()
			sysWG.Wait()
			r.sysOK = r.sysErr == nil && len(r.sysIPs) > 0
			r.cliOK = r.cliErr == nil && len(r.cliIPs) > 0
			r.mismatch = r.sysOK && r.cliOK && !sameIPSet(r.sysIPs, e.IPs)
			results[i] = r
		}(i, e)
	}
	wg.Wait()

	okCount, sysDisabled, bothFail, cachedOnly, mismatches := 0, 0, 0, 0, 0
	for _, r := range results {
		fqdn := r.entry.Hostname + ".local"
		c.Lines = append(c.Lines, fmt.Sprintf("%-24s system=%-28s client=%s",
			fqdn, ipResult(r.sysIPs, r.sysErr), ipResult(r.cliIPs, r.cliErr)))
		switch {
		case r.cliOK && !r.sysOK:
			sysDisabled++
		case !r.cliOK && r.sysOK:
			cachedOnly++
		case !r.cliOK && !r.sysOK:
			bothFail++
		case r.mismatch:
			mismatches++
		default:
			okCount++
		}
	}
	var parts []string
	if okCount > 0 {
		parts = append(parts, fmt.Sprintf("%d ok", okCount))
	}
	if sysDisabled > 0 {
		parts = append(parts, fmt.Sprintf("%d system mDNS unavailable", sysDisabled))
	}
	if bothFail > 0 {
		parts = append(parts, fmt.Sprintf("%d unreachable", bothFail))
	}
	if cachedOnly > 0 {
		parts = append(parts, fmt.Sprintf("%d system-cache-only", cachedOnly))
	}
	if mismatches > 0 {
		parts = append(parts, fmt.Sprintf("%d IP mismatch", mismatches))
	}
	switch {
	case sysDisabled > 0 || bothFail > 0:
		c.Status = Fail
	case cachedOnly > 0 || mismatches > 0:
		c.Status = Warn
	default:
		c.Status = Pass
	}
	if c.Status == Pass {
		c.Summary = fmt.Sprintf("all %d host(s) resolve via mDNS and the OS resolver", len(results))
	} else {
		c.Summary = strings.Join(parts, ", ")
	}
	if sysDisabled > 0 {
		c.Fix = append(c.Fix, sys.Fix...)
		c.Fix = append(c.Fix,
			"fallback: mdns-cli list/query/monitor resolve hosts directly over mDNS without the OS resolver",
			"mdnsd consume keeps the registry working, but cannot warm the OS cache while system mDNS is off",
			"Linux only: --system-dns answers .local for clients explicitly pointed at it; hosts files are never modified",
		)
	}
	if bothFail > 0 {
		c.Fix = append(c.Fix, "unreachable hosts: check the node is online, the entry is fresh, and multicast is not isolated")
	}
	if cachedOnly > 0 {
		c.Fix = append(c.Fix, "system cache only: direct mDNS got no answer; verify the cached address is still current")
	}
	if mismatches > 0 {
		c.Fix = append(c.Fix, "system resolver returned addresses that differ from the registry: stale cache or conflicting responder")
	}
	return c
}

func daemonCheck(cfg Config, syncPort int, sys platform.SystemMDNSStatus) Check {
	c := Check{ID: "daemon", Title: "local daemon"}
	info, err := cfg.StatusQuery(syncPort, 500*time.Millisecond)
	if err != nil {
		c.Status = Warn
		c.Summary = "no local daemon on 127.0.0.1:" + fmt.Sprint(syncPort)
		c.Fix = []string{"run `mdnsd consume` (or install it as a service) so this host's system resolver cache stays fresh"}
		return c
	}
	desc := info.Mode
	if info.Hostname != "" {
		desc += " " + info.Hostname + ".local"
	}
	desc = fmt.Sprintf("%s (pid %d, %d host(s) cached)", desc, info.PID, info.Hosts)
	if len(info.Peers) > 0 {
		desc += ", peers " + strings.Join(info.Peers, ",")
	}
	if len(info.Proxied) > 0 {
		desc += fmt.Sprintf(", proxying %d host(s)", len(info.Proxied))
	}
	c.Status = Pass
	c.Summary = desc
	if info.SystemMDNS != "" {
		c.Lines = append(c.Lines, "system mDNS: "+info.SystemMDNS)
	}
	if info.SystemMDNS == "degraded" {
		c.Status = Fail
		c.Lines = append(c.Lines, "daemon reports: mDNS answers but the OS resolver does not")
		c.Fix = append(c.Fix, sys.Fix...)
	}
	if info.SystemDNS != nil {
		c.Lines = append(c.Lines, "system dns: "+info.SystemDNS.String())
		if info.SystemDNS.Error != "" {
			c.Status = worse(c.Status, Fail)
			c.Fix = append(c.Fix,
				"grant port 53 permission: sudo setcap cap_net_bind_service=+ep <mdnsd path>",
				"or install the service, which grants only CAP_NET_BIND_SERVICE when --system-dns is set: mdnsd service install -- <serve|consume> --system-dns ...",
			)
		} else if info.SystemDNS.BridgeError != "" {
			c.Status = worse(c.Status, Warn)
			c.Fix = append(c.Fix, "docker0 is unavailable; containers get no DNS path until Docker creates a bridge")
		}
	}
	return c
}

func hostsCheck(cfg Config) Check {
	c := Check{ID: "hosts", Title: "hosts file overrides"}
	path := cfg.HostsPath()
	data, err := cfg.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			c.Status = Pass
			c.Summary = "no hosts file at " + path
			return c
		}
		c.Status = Info
		c.Summary = "cannot read " + path + ": " + err.Error()
		return c
	}
	entries := platform.ParseLocalHosts(string(data))
	if len(entries) == 0 {
		c.Status = Pass
		c.Summary = "no .local overrides in " + path
		return c
	}
	c.Status = Warn
	c.Summary = fmt.Sprintf("%d .local override(s) in %s", len(entries), path)
	c.Lines = entries
	c.Fix = []string{"remove these lines from " + path + " if unintended; they take precedence over mDNS"}
	return c
}

func sameIPSet(a, b []net.IP) bool {
	sa, sb := ipSet(a), ipSet(b)
	if len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return len(sa) > 0
}

func ipSet(ips []net.IP) []string {
	seen := map[string]bool{}
	var out []string
	for _, ip := range ips {
		if ip == nil {
			continue
		}
		s := ip.String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func ipResult(ips []net.IP, err error) string {
	if err != nil {
		return "FAIL (" + err.Error() + ")"
	}
	if len(ips) == 0 {
		return "ok (no records)"
	}
	s := ipSet(ips)
	return "ok " + strings.Join(s, ",")
}

func worse(a, b Status) Status {
	rank := func(s Status) int {
		switch s {
		case Fail:
			return 3
		case Warn:
			return 2
		case Pass:
			return 1
		default:
			return 0
		}
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}
