package main

import (
	"errors"
	"flag"
	"reflect"
	"strings"
	"testing"

	"github.com/wjzhangq/mdns/internal/config"
)

func TestServiceHelpDoesNotSelectAction(t *testing.T) {
	for _, action := range []string{"", "install", "uninstall", "restart", "status", "logs"} {
		for _, help := range []string{"help", "-h", "-help", "--help"} {
			args := []string{help}
			if action != "" {
				args = []string{action, help}
			}
			cmd, err := parseServiceCmd(args)
			if !errors.Is(err, flag.ErrHelp) || cmd.action != "" {
				t.Errorf("%v: action=%q err=%v", args, cmd.action, err)
			}
		}
	}
	for _, input := range []string{"install -- serve --help", "install consume -h", "install -- serve --name --help"} {
		cmd, err := parseServiceCmd(strings.Fields(input))
		if !errors.Is(err, config.ErrHelp) || cmd.action != "" {
			t.Errorf("%q: action=%q err=%v", input, cmd.action, err)
		}
	}
}

func TestServiceBadArgsDoNotSelectAction(t *testing.T) {
	for _, input := range []string{
		"", "bogus", "uninstall --typo", "uninstall extra", "uninstall --", "restart --unknown", "restart extra",
		"restart -- extra", "status extra", "status --bogus", "status --sync-port 1 extra", "status --sync-port 65536",
		"logs --foo", "logs -f extra", "logs -- extra", "logs -n invalid", "install", "install --", "install --bogus",
		"install -- serve --bogus x", "install -- serve --name --typo", "install -- serve --host " + strings.Repeat("x", 61),
	} {
		cmd, err := parseServiceCmd(strings.Fields(input))
		if err == nil || errors.Is(err, flag.ErrHelp) || errors.Is(err, config.ErrHelp) || cmd.action != "" {
			t.Errorf("%q: action=%q err=%v", input, cmd.action, err)
		}
	}
}

func TestServiceValidArgs(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  serviceCmd
	}{
		{"restart", serviceCmd{action: "restart"}},
		{"uninstall", serviceCmd{action: "uninstall"}},
		{"install -- serve --host dev", serviceCmd{action: "install", daemonArgs: []string{"serve", "--host", "dev"}}},
		{"install consume", serviceCmd{action: "install", daemonArgs: []string{"consume"}}},
		{"logs", serviceCmd{action: "logs", lines: 200}},
		{"logs -n 42 -f", serviceCmd{action: "logs", lines: 42, follow: true}},
		{"status", serviceCmd{action: "status", syncPort: config.DefaultSyncPort}},
		{"status --sync-port 9001", serviceCmd{action: "status", syncPort: 9001}},
	} {
		cmd, err := parseServiceCmd(strings.Fields(tc.input))
		if err != nil || !reflect.DeepEqual(cmd, tc.want) {
			t.Errorf("%q: got %+v, %v; want %+v", tc.input, cmd, err, tc.want)
		}
	}
}
