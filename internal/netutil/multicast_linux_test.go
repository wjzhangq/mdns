package netutil

import (
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

const netnsEnv = "MDNS_TEST_IN_NETNS"

// TestMulticastSurvivesAddressChange replaces the address of an interface
// after the send socket was set up. It re-runs itself in a private network
// namespace, so it needs no root and never touches the host's addresses.
func TestMulticastSurvivesAddressChange(t *testing.T) {
	if os.Getenv(netnsEnv) == "" {
		runInNetns(t)
		return
	}
	ip := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			t.Fatalf("ip %v: %v: %s", args, err, out)
		}
	}
	ip("addr", "add", "192.0.2.1/24", "dev", "lo")
	ip("link", "set", "lo", "up")
	iface, err := net.InterfaceByName("lo")
	if err != nil {
		t.Fatal(err)
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 15470}
	recv, err := net.ListenMulticastUDP("udp4", iface, group)
	if err != nil {
		t.Fatal(err)
	}
	defer recv.Close()
	send, err := net.ListenUDP("udp4", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer send.Close()
	if err := SetMulticastInterface(send, iface); err != nil {
		t.Fatal(err)
	}

	expectSource := func(want string) {
		t.Helper()
		if _, err := send.WriteToUDP([]byte("x"), group); err != nil {
			t.Fatalf("send with address %s: %v", want, err)
		}
		_ = recv.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, src, err := recv.ReadFromUDP(make([]byte, 16))
		if err != nil {
			t.Fatalf("receive from %s: %v", want, err)
		}
		if src.IP.String() != want {
			t.Fatalf("source = %s, want %s", src.IP, want)
		}
	}
	expectSource("192.0.2.1")
	ip("addr", "del", "192.0.2.1/24", "dev", "lo")
	ip("addr", "add", "198.51.100.1/24", "dev", "lo")
	expectSource("198.51.100.1")
}

func runInNetns(t *testing.T) {
	t.Helper()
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
	cmd.Env = append(os.Environ(), netnsEnv+"=1")
	cmd.SysProcAttr = attr
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
