package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wjzhangq/mdns/internal/config"
	"github.com/wjzhangq/mdns/internal/daemon"
	"github.com/wjzhangq/mdns/internal/service"
	"github.com/wjzhangq/mdns/internal/status"
	"github.com/wjzhangq/mdns/internal/version"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "service":
			runServiceCmd(os.Args[2:])
			return
		case "version", "-version", "--version":
			fmt.Println("mdnsd", version.String())
			return
		}
	}
	cfg := parseArgs(os.Args[1:])
	if err := openLog(cfg.LogFile); err != nil {
		fatal(fmt.Errorf("open log file: %w", err))
	}
	stop := make(chan struct{})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		close(stop)
	}()
	logf("version %s", version.String())
	if err := daemon.Run(cfg, logf, stop); err != nil {
		fatal(err)
	}
}

// parseArgs parses daemon arguments, exiting on errors and requests for help.
func parseArgs(args []string) config.Config {
	cfg, err := config.ParseArgs(args)
	if errors.Is(err, config.ErrHelp) {
		fmt.Print(config.Usage)
		os.Exit(0)
	}
	if err != nil {
		fatal(err)
	}
	return cfg
}

const serviceUsage = `usage:
  mdnsd service install -- <serve|consume> [flags...]
  mdnsd service uninstall
  mdnsd service status [--sync-port N]
  mdnsd service restart
  mdnsd service logs [-n LINES] [-f]`

type serviceCmd struct {
	action     string
	daemonArgs []string
	syncPort   int
	lines      int
	follow     bool
}

func serviceHelp(arg string) bool {
	switch arg {
	case "help", "-h", "-help", "--help":
		return true
	}
	return false
}

// Validate the complete command before selecting any service manager action.
func parseServiceCmd(args []string) (serviceCmd, error) {
	if len(args) == 0 {
		return serviceCmd{}, errors.New(serviceUsage)
	}
	action, rest := args[0], args[1:]
	if serviceHelp(action) || (len(rest) == 1 && serviceHelp(rest[0])) {
		return serviceCmd{}, flag.ErrHelp
	}
	cmd := serviceCmd{action: action}
	switch action {
	case "install":
		if len(rest) > 0 && rest[0] == "--" {
			rest = rest[1:]
		}
		if _, err := config.ParseArgs(rest); err != nil {
			return serviceCmd{}, err
		}
		cmd.daemonArgs = rest
	case "uninstall", "restart":
		if len(rest) != 0 {
			return serviceCmd{}, fmt.Errorf("service %s: unexpected argument %q", action, rest[0])
		}
	case "status", "logs":
		fs := flag.NewFlagSet("service "+action, flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		if action == "status" {
			fs.IntVar(&cmd.syncPort, "sync-port", config.DefaultSyncPort, "sync port the daemon was started with")
		} else {
			fs.IntVar(&cmd.lines, "n", 200, "number of lines to show")
			fs.BoolVar(&cmd.follow, "f", false, "follow the log")
		}
		if err := fs.Parse(rest); err != nil {
			return serviceCmd{}, err
		}
		if fs.NArg() != 0 {
			return serviceCmd{}, fmt.Errorf("service %s: unexpected argument %q", action, fs.Arg(0))
		}
		if action == "status" && (cmd.syncPort < 1 || cmd.syncPort > 65535) {
			return serviceCmd{}, fmt.Errorf("invalid --sync-port %d", cmd.syncPort)
		}
	default:
		return serviceCmd{}, fmt.Errorf("unknown service command %q\n%s", action, serviceUsage)
	}
	return cmd, nil
}

func runServiceCmd(args []string) {
	cmd, err := parseServiceCmd(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Println(serviceUsage)
		return
	case errors.Is(err, config.ErrHelp):
		fmt.Print(config.Usage)
		return
	case err != nil:
		fatal(err)
	}
	switch cmd.action {
	case "install":
		exe, err := os.Executable()
		if err != nil {
			fatal(err)
		}
		path, err := service.Install(exe, cmd.daemonArgs)
		if err != nil {
			fatal(err)
		}
		logf("installed service: %s", path)
	case "uninstall":
		if err := service.Uninstall(); err != nil {
			fatal(err)
		}
		logf("uninstalled service")
	case "status":
		showServiceStatus(cmd.syncPort)
	case "restart":
		if err := service.Restart(); err != nil {
			fatal(err)
		}
		logf("service restarted")
	case "logs":
		stop := make(chan struct{})
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		go func() {
			<-sig
			close(stop)
		}()
		if err := service.Logs(os.Stdout, cmd.lines, cmd.follow, stop); err != nil {
			fatal(err)
		}
	}
}

func showServiceStatus(syncPort int) {
	out, err := service.Status()
	if err != nil {
		fmt.Fprintf(os.Stderr, "service manager: %v\n", err)
	} else {
		fmt.Print(out)
		if !strings.HasSuffix(out, "\n") {
			fmt.Println()
		}
	}
	if info, qerr := status.Query(syncPort, time.Second); qerr != nil {
		fmt.Println("Local daemon: not responding on 127.0.0.1:" + strconv.Itoa(syncPort))
	} else {
		fmt.Println("Local daemon: " + describeStatus(info))
	}
}

func describeStatus(info status.Info) string {
	name := info.Mode
	if info.Hostname != "" {
		name += " " + info.Hostname + ".local"
	}
	s := fmt.Sprintf("%s (pid %d, since %s, %d host(s) known", name, info.PID, info.StartedAt.Local().Format("2006-01-02 15:04:05"), info.Hosts)
	if len(info.Conflicts) > 0 {
		s += ", conflicts: " + strings.Join(info.Conflicts, ",")
	}
	if len(info.Peers) > 0 {
		s += ", peers: " + strings.Join(info.Peers, ",")
	}
	if len(info.Proxied) > 0 {
		s += fmt.Sprintf(", proxying %d host(s)", len(info.Proxied))
	}
	if info.SystemDNS != nil {
		s += ", " + info.SystemDNS.String()
	}
	if info.SystemMDNS != "" {
		s += ", system mDNS " + info.SystemMDNS
	}
	return s + ")"
}

// maxLogSize triggers a single-step rotation (<file>.1), so an unattended
// service cannot fill the disk.
const maxLogSize = 10 << 20

var logOut io.Writer = os.Stderr

// openLog mirrors log output to path in addition to stderr.
func openLog(path string) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := openRotating(path, maxLogSize)
	if err != nil {
		return err
	}
	logOut = io.MultiWriter(os.Stderr, f)
	return nil
}

func logf(format string, a ...any) {
	fmt.Fprintf(logOut, "%s mdnsd: "+format+"\n", append([]any{time.Now().Format("2006-01-02 15:04:05")}, a...)...)
}

func fatal(err error) {
	logf("error: %v", err)
	os.Exit(1)
}
