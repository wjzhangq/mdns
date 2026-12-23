package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/wjzhangq/mdns/internal/client"
	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/platform"
	"github.com/wjzhangq/mdns/internal/registry"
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
	boolFlags := map[string]bool{"json": true, "verify-ports": true, "system": true, "open": true}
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
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "HOSTNAME(.local)\tDOMAIN\tPORT\tSERVICE\tSTATE\tIP")
	for _, e := range entries {
		if len(e.Services) == 0 {
			fmt.Fprintf(tw, "%s.local\t%s\t-\t-\t-\t%s\n",
				e.Hostname, dash(e.Domain), joinIPs(e.IPs))
			continue
		}
		for _, svc := range e.Services {
			types := svc.Types
			if len(types) == 0 {
				types = []string{""}
			}
			for _, t := range types {
				fmt.Fprintf(tw, "%s.local\t%s\t%d\t%s\t%s\t%s\n",
					e.Hostname, dash(e.Domain), svc.Port, dash(t), svc.State, joinIPs(e.IPs))
			}
		}
	}
	tw.Flush()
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
	for _, e := range matches {
		if f.jsonOut {
			printJSON(e)
			continue
		}
		printEntry(opt, e, f)
	}
}

func printEntry(opt client.Options, e registry.Entry, f cliFlags) {
	fqdn := e.Hostname + ".local"
	fmt.Printf("Hostname:        %s\n", fqdn)
	fmt.Printf("OS hostname:     %s\n", dash(e.OSHostname))
	fmt.Printf("Display name:    %s\n", dash(e.DisplayName))
	fmt.Printf("Domain:          %s\n", dash(e.Domain))
	fmt.Printf("IPs:             %s\n", joinIPs(e.IPs))
	fmt.Printf("Origin:          %s\n", e.Origin)
	fmt.Printf("Updated:         %s\n", formatTime(e.UpdatedAt))

	if f.systemOnly {
		ips, err := client.SystemResolve(fqdn)
		fmt.Printf("System resolve:  %s\n", ipResult(ips, err))
		return
	}
	sysIPs, sysErr := client.SystemResolve(fqdn)
	fmt.Printf("System resolve:  %s\n", ipResult(sysIPs, sysErr))
	cliIPs, cliErr := client.ClientResolve(opt, fqdn)
	fmt.Printf("Client resolve:  %s\n", ipResult(cliIPs, cliErr))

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

	entries, err := client.Fetch(opt)
	if err != nil {
		fmt.Printf("Registry snapshot: error: %v\n", err)
		return
	}
	fmt.Printf("Registry snapshot: %d node(s)\n", len(entries))
	for _, e := range entries {
		fqdn := e.Hostname + ".local"
		sysIPs, sysErr := client.SystemResolve(fqdn)
		cliIPs, cliErr := client.ClientResolve(opt, fqdn)
		fmt.Printf("  %-24s system=%-28s client=%s\n", fqdn, ipResult(sysIPs, sysErr), ipResult(cliIPs, cliErr))
	}
}

func ipResult(ips []net.IP, err error) string {
	if err != nil {
		return "FAIL (" + err.Error() + ")"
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
	fmt.Fprintln(os.Stderr, "usage: mdns-cli <list|query|doctor> [flags] [target]")
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "mdns-cli: error: %v\n", err)
	os.Exit(1)
}
