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

func runServiceCmd(args []string) {
	if len(args) == 0 {
		fatal(fmt.Errorf("%s", serviceUsage))
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		fmt.Println(serviceUsage)
	case "install":
		exe, err := os.Executable()
		if err != nil {
			fatal(err)
		}
		rest := args[1:]
		if len(rest) > 0 && rest[0] == "--" {
			rest = rest[1:]
		}
		parseArgs(rest)
		path, err := service.Install(exe, rest)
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
		fs := flag.NewFlagSet("service status", flag.ExitOnError)
		syncPort := fs.Int("sync-port", config.DefaultSyncPort, "sync port the daemon was started with")
		_ = fs.Parse(args[1:])
		out, err := service.Status()
		if err != nil {
			fmt.Fprintf(os.Stderr, "service manager: %v\n", err)
		} else {
			fmt.Print(out)
			if !strings.HasSuffix(out, "\n") {
				fmt.Println()
			}
		}
		if info, qerr := status.Query(*syncPort, time.Second); qerr != nil {
			fmt.Println("Local daemon: not responding on 127.0.0.1:" + strconv.Itoa(*syncPort))
		} else {
			fmt.Println("Local daemon: " + describeStatus(info))
		}
	case "restart":
		if err := service.Restart(); err != nil {
			fatal(err)
		}
		logf("service restarted")
	case "logs":
		fs := flag.NewFlagSet("service logs", flag.ExitOnError)
		lines := fs.Int("n", 200, "number of lines to show")
		follow := fs.Bool("f", false, "follow the log")
		_ = fs.Parse(args[1:])
		stop := make(chan struct{})
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		go func() {
			<-sig
			close(stop)
		}()
		if err := service.Logs(os.Stdout, *lines, *follow, stop); err != nil {
			fatal(err)
		}
	default:
		fatal(fmt.Errorf("unknown service command %q\n%s", args[0], serviceUsage))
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
	if info.DockerDNS != nil {
		s += ", " + info.DockerDNS.String()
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
