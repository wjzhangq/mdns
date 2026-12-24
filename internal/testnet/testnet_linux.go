// Package testnet lets tests use interfaces and addresses of their own.
package testnet

import (
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

const nsEnv = "MDNS_TEST_IN_NETNS"

// InNamespace reports whether the test runs in a private network namespace. If
// not, it re-runs the test in one and reports that result, so the caller must
// return. It needs no root; the test is skipped where namespaces are disabled.
func InNamespace(t *testing.T) bool {
	t.Helper()
	if os.Getenv(nsEnv) != "" {
		return true
	}
	if _, err := exec.LookPath("ip"); err != nil {
		t.Skip("ip command not available")
	}
	attr := &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	probe := exec.Command("ip", "link", "set", "lo", "up")
	probe.SysProcAttr = attr
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("network namespaces not available: %v: %s", err, out)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), nsEnv+"=1")
	cmd.SysProcAttr = attr
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return false
}

// IP runs the ip command.
func IP(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
		t.Fatalf("ip %v: %v: %s", args, err, out)
	}
}

// AddLink creates an interface with the given address, in CIDR form.
func AddLink(t *testing.T, name, cidr string) net.Interface {
	t.Helper()
	IP(t, "link", "add", name, "type", "veth", "peer", "name", name+"p")
	IP(t, "addr", "add", cidr, "dev", name)
	IP(t, "link", "set", name+"p", "up")
	IP(t, "link", "set", name, "up")
	iface, err := net.InterfaceByName(name)
	if err != nil {
		t.Fatal(err)
	}
	return *iface
}
