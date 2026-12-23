package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/wjzhangq/mdns/internal/client"
	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/registry"
	"github.com/wjzhangq/mdns/internal/status"
)

type cliFlags struct {
	group      string
	mdnsPort   int
	syncPort   int
	iface      string
	timeout    time.Duration
	jsonOut    bool
	verify     bool
	systemOnly bool
	noRefresh  bool
	interval   time.Duration
	types      multiFlag
	open       bool
	domain     string
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	f := cliFlags{}
	fs.StringVar(&f.group, "group", config.DefaultGroup, "multicast group")
	fs.IntVar(&f.mdnsPort, "mdns-port", config.DefaultMdnsPort, "mDNS port")
	fs.IntVar(&f.syncPort, "sync-port", config.DefaultSyncPort, "sync channel port")
	fs.StringVar(&f.iface, "iface", "", "interface name (default: auto)")
	fs.DurationVar(&f.timeout, "timeout", 1500*time.Millisecond, "collection timeout")
	fs.BoolVar(&f.jsonOut, "json", false, "JSON output")
	fs.BoolVar(&f.verify, "verify-ports", false, "dial each advertised port from this client")
	fs.BoolVar(&f.systemOnly, "system", false, "resolve using the OS resolver")
	fs.BoolVar(&f.noRefresh, "no-refresh", false, "skip standard mDNS cache refresh before query output")
	fs.DurationVar(&f.interval, "interval", 30*time.Second, "monitor snapshot reconcile interval")
	fs.Var(&f.types, "type", "filter by service type (repeatable or comma separated)")
	fs.BoolVar(&f.open, "open", false, "only show open services")
	fs.StringVar(&f.domain, "domain", "", "filter by domain")
	_ = fs.Parse(reorderArgs(os.Args[2:]))

	opt, err := buildOptions(f)
	if err != nil {
		fail(err)
	}

	switch cmd {
	case "list":
		cmdList(opt, f)
	case "query":
		if fs.NArg() < 1 {
			fail(fmt.Errorf("usage: mdns-cli query <hostname|domain|name|os-hostname>"))
		}
		cmdQuery(opt, f, fs.Arg(0))
	case "monitor":
		cmdMonitor(opt, f)
	case "doctor":
		cmdDoctor(opt, f)
	default:
		usage()
		os.Exit(2)
	}
}

// reorderArgs moves positional arguments after flags so that flags may be
// given on either side of the query target.
func reorderArgs(args []string) []string {
	boolFlags := map[string]bool{"json": true, "verify-ports": true, "system": true, "open": true, "no-refresh": true}
	var flagsPart, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		if strings.Contains(name, "=") {
			flagsPart = append(flagsPart, a)
			continue
		}
		flagsPart = append(flagsPart, a)
		if !boolFlags[name] && i+1 < len(args) {
			i++
			flagsPart = append(flagsPart, args[i])
		}
	}
	return append(flagsPart, pos...)
}

func buildOptions(f cliFlags) (client.Options, error) {
	if gip := net.ParseIP(f.group); gip == nil || !gip.IsMulticast() {
		return client.Options{}, fmt.Errorf("invalid multicast group %q", f.group)
	}
	if f.mdnsPort <= 0 || f.mdnsPort > 65535 {
		return client.Options{}, fmt.Errorf("invalid mdns port %d", f.mdnsPort)
	}
	if f.syncPort <= 0 || f.syncPort > 65535 {
		return client.Options{}, fmt.Errorf("invalid sync port %d", f.syncPort)
	}
	var ifi *net.Interface
	if f.iface != "" {
		ni, err := net.InterfaceByName(f.iface)
		if err != nil {
			return client.Options{}, err
		}
		ifi = ni
	} else {
		ni, err := platform.FirstIface()
		if err != nil {
			return client.Options{}, err
		}
		ifi = ni
	}
	return client.Options{
		Iface:    ifi,
		Group:    f.group,
		MdnsPort: f.mdnsPort,
		SyncPort: f.syncPort,
		Timeout:  f.timeout,
	}, nil
}

func cmdList(opt client.Options, f cliFlags) {
	entries, err := client.Fetch(opt)
	if err != nil {
		fail(err)
	}
	filtered := len(f.types) > 0 || f.open || f.domain != ""
	entries = client.FilterEntries(entries, client.FilterOptions{
		Types:    f.types,
		OnlyOpen: f.open,
		Domain:   f.domain,
	})
	if f.jsonOut {
		printJSON(entries)
		return
	}
	if len(entries) == 0 {
		if filtered {
			fmt.Println("no matching services found")
		} else {
			fmt.Println("no registered hosts found")
		}
		return
	}
	printTable(os.Stdout, entries, false)
}

// printTable renders the shared list/monitor table. Monitor adds an UPDATED
// column with the entry's own update timestamp.
func printTable(w io.Writer, entries []registry.Entry, withUpdated bool) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if withUpdated {
		fmt.Fprintln(tw, "HOSTNAME(.local)\tDOMAIN\tPORT\tSERVICE\tSTATE\tIP\tUPDATED")
	} else {
		fmt.Fprintln(tw, "HOSTNAME(.local)\tDOMAIN\tPORT\tSERVICE\tSTATE\tIP")
	}
	for _, e := range entries {
		if len(e.Services) == 0 {
			if withUpdated {
				fmt.Fprintf(tw, "%s.local\t%s\t-\t-\t%s\t%s\t%s\n",
					e.Hostname, dash(e.Domain), stateLabel(e, ""), joinIPs(e.IPs), formatTime(e.UpdatedAt))
			} else {
				fmt.Fprintf(tw, "%s.local\t%s\t-\t-\t%s\t%s\n",
					e.Hostname, dash(e.Domain), stateLabel(e, ""), joinIPs(e.IPs))
			}
			continue
		}
		for _, svc := range e.Services {
			types := svc.Types
			if len(types) == 0 {
				types = []string{""}
			}
			for _, t := range types {
				if withUpdated {
					fmt.Fprintf(tw, "%s.local\t%s\t%d\t%s\t%s\t%s\t%s\n",
						e.Hostname, dash(e.Domain), svc.Port, dash(t), stateLabel(e, svc.State), joinIPs(e.IPs), formatTime(e.UpdatedAt))
				} else {
					fmt.Fprintf(tw, "%s.local\t%s\t%d\t%s\t%s\t%s\n",
						e.Hostname, dash(e.Domain), svc.Port, dash(t), stateLabel(e, svc.State), joinIPs(e.IPs))
				}
			}
		}
	}
	tw.Flush()
}

// stateLabel appends a CONFLICT marker to a port state (or "-") when the
// hostname is contested.
func stateLabel(e registry.Entry, state string) string {
	state = dash(state)
	if e.Conflict == nil {
		return state
	}
	if state == "-" {
		return "CONFLICT"
	}
	return state + " CONFLICT"
}

func cmdMonitor(opt client.Options, f cliFlags) {
	if f.jsonOut {
		fail(fmt.Errorf("monitor does not support --json"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	filter := client.FilterOptions{Types: f.types, OnlyOpen: f.open, Domain: f.domain}
	filteredView := len(f.types) > 0 || f.open || f.domain != ""
	tty := stdoutIsTTY()
	first := true
	var prev []registry.Entry
	var lastSync time.Time

	err := client.Watch(ctx, opt, client.WatchOptions{Interval: f.interval}, func(u client.MonitorUpdate) {
		lastSync = u.SyncedAt
		current := client.FilterEntries(u.Entries, filter)
		if !first && client.EntriesEqual(prev, current) {
			prev = current
			return
		}
		if first {
			if tty {
				fmt.Print("\x1b[2J\x1b[H")
			}
			fmt.Printf("Monitoring mDNS registry (interval %s, synced %s, hosts %d)\n",
				f.interval, formatTime(lastSync), len(current))
			printMonitorTable(current, filteredView)
			first = false
			prev = current
			return
		}
		visible := map[string]bool{}
		for _, e := range prev {
			visible[e.Hostname] = true
		}
		for _, e := range current {
			visible[e.Hostname] = true
		}
		var changes []string
		for _, ev := range u.Events {
			if visible[ev.Entry.Hostname] {
				changes = append(changes, ev.Kind+" "+ev.Entry.Hostname)
			}
		}
		if len(changes) == 0 {
			changes = append(changes, "registry changed")
		}
		if tty {
			fmt.Print("\x1b[2J\x1b[H")
		} else {
			fmt.Println()
		}
		fmt.Printf("[%s] %s (synced %s)\n", formatTime(u.At), strings.Join(changes, "; "), formatTime(lastSync))
		printMonitorTable(current, filteredView)
		prev = current
	})
	if err != nil && ctx.Err() == nil {
		fail(err)
	}
}

func printMonitorTable(entries []registry.Entry, filtered bool) {
	if len(entries) == 0 {
		if filtered {
			fmt.Println("no matching services found")
		} else {
			fmt.Println("no registered hosts found")
		}
		return
	}
	printTable(os.Stdout, entries, true)
}

func stdoutIsTTY() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func cmdQuery(opt client.Options, f cliFlags, target string) {
	entries, err := client.Fetch(opt)
	if err != nil {
		fail(err)
	}
	matches := client.Match(entries, target)
	if len(matches) == 0 {
		fmt.Fprintf(os.Stderr, "no entry matches %q\n", target)
		os.Exit(1)
	}
	results := make([]*client.RefreshResult, len(matches))
	if !f.noRefresh {
		refreshMatches(opt, matches, results)
	}
	for i, e := range matches {
		if f.jsonOut {
			printJSON(e)
			continue
		}
		printEntry(opt, e, f, results[i])
	}
}

// refreshMatches queries each matched hostname through the standard mDNS
// channel so the system resolver cache observes fresh records.
func refreshMatches(opt client.Options, matches []registry.Entry, out []*client.RefreshResult) {
	var wg sync.WaitGroup
	for i, e := range matches {
		wg.Add(1)
		go func(i int, fqdn string) {
			defer wg.Done()
			r := client.RefreshSystemResolve(opt, fqdn)
			out[i] = &r
		}(i, e.Hostname+".local")
	}
	wg.Wait()
}

func printEntry(opt client.Options, e registry.Entry, f cliFlags, refresh *client.RefreshResult) {
	fqdn := e.Hostname + ".local"
	fmt.Printf("Hostname:        %s\n", fqdn)
	fmt.Printf("OS hostname:     %s\n", dash(e.OSHostname))
	fmt.Printf("Display name:    %s\n", dash(e.DisplayName))
	fmt.Printf("Domain:          %s\n", dash(e.Domain))
	fmt.Printf("IPs:             %s\n", joinIPs(e.IPs))
	fmt.Printf("Origin:          %s\n", e.Origin)
	fmt.Printf("Updated:         %s\n", formatTime(e.UpdatedAt))
	if e.Conflict != nil {
		fmt.Printf("Conflict:        %s (marked only; the entry above is the current merge winner)\n", e.Conflict.Reason)
		for _, cl := range e.Conflict.Claims {
			fmt.Printf("  - origin %-18s seq %-6d ips %-30s seen %s\n", cl.Origin, cl.Seq, joinIPs(cl.IPs), formatTime(cl.SeenAt))
		}
	}

	if refresh != nil {
		fmt.Printf("DNS refresh:     %s\n", refreshStatus(opt, refresh))
		fmt.Printf("System resolve:  %s\n", ipResult(refresh.SystemIPs, refresh.SystemErr))
		if f.systemOnly {
			return
		}
		fmt.Printf("Client resolve:  %s\n", directResult(refresh))
	} else {
		sysIPs, sysErr := client.SystemResolve(fqdn)
		fmt.Printf("System resolve:  %s\n", ipResult(sysIPs, sysErr))
		if f.systemOnly {
			return
		}
		cliIPs, cliErr := client.ClientResolve(opt, fqdn)
		fmt.Printf("Client resolve:  %s\n", ipResult(cliIPs, cliErr))
	}

	if len(e.Services) == 0 {
		fmt.Println("Services:        none configured")
		return
	}
	fmt.Println("Services:")
	for _, svc := range e.Services {
		state := svc.State
		if f.verify {
			verified := client.VerifyPort(e.IPs, svc.Port, 500*time.Millisecond)
			state = fmt.Sprintf("%s (verified: %v)", state, verified)
		}
		fmt.Printf("  - tcp/%-5d %-28s %-6s checked %s\n",
			svc.Port, dash(strings.Join(svc.Types, ", ")), state, formatTime(svc.CheckedAt))
	}
}

func refreshStatus(opt client.Options, r *client.RefreshResult) string {
	switch {
	case r.DirectErr != nil:
		return "FAIL (" + r.DirectErr.Error() + ")"
	case len(r.DirectIPs) == 0:
		return "no mDNS answer"
	default:
		return fmt.Sprintf("ok (standard mDNS port %d)", opt.MdnsPort)
	}
}

func directResult(r *client.RefreshResult) string {
	if r.DirectErr != nil || len(r.DirectIPs) == 0 {
		return ipResult(r.DirectIPs, r.DirectErr)
	}
	return ipResult(r.DirectIPs, nil)
}

func cmdDoctor(opt client.Options, f cliFlags) {
	fmt.Println("Interfaces:")
	ifaces, reports, err := platform.Select(nil)
	if err != nil {
		fmt.Printf("  error: %v\n", err)
	}
	for _, r := range reports {
		fmt.Printf("  %-16s %-8s %s\n", r.Name, r.State, r.Reason)
	}

	fmt.Println("Multicast self-check:")
	for _, ifc := range ifaces {
		if err := platform.MulticastSelfCheck(&ifc.Net, opt.Group); err != nil {
			fmt.Printf("  %-16s FAIL: %v\n", ifc.Net.Name, err)
		} else {
			fmt.Printf("  %-16s ok\n", ifc.Net.Name)
		}
	}

	fmt.Println("OS resolver hints:")
	for _, h := range platform.SystemResolverHints() {
		fmt.Printf("  %s\n", h)
	}

	fmt.Print("Local daemon:    ")
	if info, err := status.Query(opt.SyncPort, 500*time.Millisecond); err != nil {
		fmt.Println("none (run `mdnsd consume` so this host's system resolver keeps <host>.local cached)")
	} else {
		fmt.Println(describeDaemon(info))
	}

	entries, err := client.Fetch(opt)
	if err != nil {
		fmt.Printf("Registry snapshot: error: %v\n", err)
		return
	}
	fmt.Printf("Registry snapshot: %d node(s)\n", len(entries))
	var conflicted []string
	for _, e := range entries {
		fqdn := e.Hostname + ".local"
		sysIPs, sysErr := client.SystemResolve(fqdn)
		cliIPs, cliErr := client.ClientResolve(opt, fqdn)
		fmt.Printf("  %-24s system=%-28s client=%s\n", fqdn, ipResult(sysIPs, sysErr), ipResult(cliIPs, cliErr))
		if e.Conflict != nil {
			conflicted = append(conflicted, fmt.Sprintf("%s (%s, %d claimant(s))", fqdn, e.Conflict.Reason, len(e.Conflict.Claims)))
		}
	}
	if len(conflicted) > 0 {
		fmt.Println("Hostname conflicts (marked only; check with mdns-cli query <host>):")
		for _, c := range conflicted {
			fmt.Printf("  %s\n", c)
		}
	}
}

func describeDaemon(info status.Info) string {
	s := info.Mode
	if info.Hostname != "" {
		s += " " + info.Hostname + ".local"
	}
	return fmt.Sprintf("%s (pid %d, up %s, %d host(s) cached)", s, info.PID, formatUptime(info.StartedAt, time.Now()), info.Hosts)
}

func formatUptime(started, now time.Time) string {
	if started.IsZero() {
		return "-"
	}
	d := now.Sub(started)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}

func ipResult(ips []net.IP, err error) string {
	if err != nil {
		return "FAIL (" + err.Error() + ")"
	}
	if len(ips) == 0 {
		return "ok (no records)"
	}
	var s []string
	for _, ip := range ips {
		s = append(s, ip.String())
	}
	return "ok " + strings.Join(s, ",")
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func joinIPs(ips []net.IP) string {
	if len(ips) == 0 {
		return "-"
	}
	var s []string
	for _, ip := range ips {
		s = append(s, ip.String())
	}
	return strings.Join(s, ",")
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: mdns-cli <list|query|monitor|doctor> [flags] [target]")
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "mdns-cli: error: %v\n", err)
	os.Exit(1)
}
