//go:build linux || darwin || windows

package privatetunnelproxy

import (
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/browsertest"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

type noTunnels struct{}

func (noTunnels) Snapshot(context.Context) ([]AccessRoute, error) { return nil, nil }

func (noTunnels) Open(context.Context, string) (io.ReadWriteCloser, error) {
	return nil, ErrAccessForbidden
}

// keptConnection is another program's connection to the same address as the browser's: this test process, which reads no PAC.
type keptConnection struct{ near, far net.Conn }

func keepOpen(t *testing.T, address string) keptConnection {
	t.Helper()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	near, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	far, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { near.Close(); far.Close() })
	return keptConnection{near, far}
}

func (k keptConnection) stillOpen() error {
	if _, err := k.near.Write([]byte{1}); err != nil {
		return err
	}
	_ = k.far.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := io.ReadFull(k.far, make([]byte, 1))
	return err
}

// An open Chrome through pb exit use and pb exit off, with the real selection, rule, proxy and system setting: no page load
// fails at any moment, and what was open on the former way ends and starts again on the new one.
func TestOpenBrowserThroughExitUseAndOff(t *testing.T) {
	const ip = "203.0.113.8" // for documentation (RFC 5737): no rule and no browser takes it for a local address
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("sets the system proxy: CI machines only")
	}
	add, remove := []string{"/sbin/ifconfig", "lo0", "alias", ip, "netmask", "255.255.255.255"}, []string{"/sbin/ifconfig", "lo0", "-alias", ip}
	if runtime.GOOS == "windows" {
		add = []string{"netsh", "interface", "ipv4", "add", "address", "Loopback Pseudo-Interface 1", ip, "255.255.255.255"}
		remove = []string{"netsh", "interface", "ipv4", "delete", "address", "Loopback Pseudo-Interface 1", ip}
	} else if runtime.GOOS == "linux" {
		add, remove = []string{"ip", "address", "add", ip + "/32", "dev", "lo"}, []string{"ip", "address", "del", ip + "/32", "dev", "lo"}
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		t.Skip("setting the proxy needs root")
	}
	if out, err := exec.Command(add[0], add[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(remove[0], remove[1:]...).Run() })
	if runtime.GOOS == "windows" {
		time.Sleep(4 * time.Second) // the new address is checked for duplicates before it can be used
	}
	site := browsertest.NewSite(t, ip)
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// Windows, Linux: the browser runs as this user, whom the proxy serves. macOS: as the one who called sudo.
	gate, uid := newPeerGate(), owner.Uid
	if runtime.GOOS == "darwin" {
		gate, uid = &peerGate{}, os.Getenv("SUDO_UID")
	}

	state := t.TempDir()
	selection := exitnode.Path(state)
	ways := map[string]string{"mch_exit": browsertest.Exit, "mch_other": browsertest.OtherExit}
	router := lanroute.NewRouter(func(_ context.Context, target lanroute.Target) (net.Conn, error) {
		return site.DialExit(ways[target.MachineID])
	})
	rule := exitnode.NewRule(selection, func() ([]netip.Prefix, bool) { return nil, true }, nil)
	rule.Observe([]api.UserMachine{{ID: "mch_exit", Online: true}, {ID: "mch_other", Online: true}},
		[]api.MachineServicesMachine{{MachineID: "mch_exit", ExitNode: true, ExitWorkspaces: []string{"personal"}}, {MachineID: "mch_other", ExitNode: true, ExitWorkspaces: []string{"personal"}}}, "example.test")
	router.SetExit(rule)
	if err := os.MkdirAll(state+"/private-access", 0o700); err != nil {
		t.Fatal(err)
	}
	// macOS: the setting itself, without the guard that owns it (machineguard's own test has that).
	manager, err := privateproxyconfig.New(privateproxyconfig.JournalPath(state), privateproxyconfig.NewMacOSAdapter(privateproxyconfig.ExecRunner{}))
	if runtime.GOOS != "darwin" {
		manager, err = privateproxyconfig.NewPlatformManager(state)
	}
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewAccessService(AccessServiceConfig{Proxy: AccessProxyConfig{Source: noTunnels{}, LAN: router, gate: gate,
		Switch: func(_ context.Context, client, server netip.AddrPort, _ []string) error { // as the guard does it, for the user this runs as
			return machineguard.EndDirect(uid, client, server, nil)
		}}, Configurator: manager})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	site.OpenChrome(t)
	if _, err := site.WaitNext(browsertest.Tick, browsertest.Direct, 3, time.Minute); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Second) // past Chromium's first look at a PAC it knows (8 s); the next is 32 s later

	other := keepOpen(t, net.JoinHostPort(ip, "0"))

	use := func(machine string) func() error {
		return func() error {
			return exitnode.Save(selection, exitnode.Selection{MachineID: machine, Alias: machine, Workspace: "personal", SelectedAt: time.Now()})
		}
	}
	off := func() error { _, err := exitnode.Clear(selection); return err }
	from := browsertest.Direct
	for _, step := range []struct {
		name string
		do   func() error
		way  string
	}{
		{"exit use", use("mch_exit"), browsertest.Exit},
		{"exit off", off, browsertest.Direct},
		{"exit use again", use("mch_exit"), browsertest.Exit},
		{"exit use another", use("mch_other"), browsertest.OtherExit},
		{"exit off again", off, browsertest.Direct},
	} {
		failed := site.Failed()
		ticks, downloads, sockets := site.Started(browsertest.Tick, step.way), site.Started(browsertest.Download, step.way), site.Started(browsertest.Socket, step.way)
		if err := step.do(); err != nil {
			t.Fatal(err)
		}
		took, err := site.WaitNext(browsertest.Tick, step.way, ticks, 15*time.Second)
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		t.Logf("%s: the open page loads the new way after %s", step.name, took.Round(10*time.Millisecond))
		for what, before := range map[string]int{browsertest.Download: downloads, browsertest.Socket: sockets} {
			took, err := site.WaitNext(what, step.way, before, 15*time.Second)
			if err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			// The page starts the next one only once the former has ended. macOS: the site hears of that when it next sends, and
			// it sends nothing on the socket.
			if open := site.Open(what, from); open != 0 && (what != browsertest.Socket || runtime.GOOS != "darwin") {
				t.Fatalf("%s: a %s still runs over the %s way", step.name, what, from)
			}
			t.Logf("%s: the open %s goes the new way after %s more", step.name, what, took.Round(10*time.Millisecond))
		}
		if err := other.stillOpen(); err != nil {
			t.Fatalf("%s: a program that does not follow the exit node lost its connection: %v", step.name, err)
		}
		time.Sleep(5 * time.Second)
		if late := site.Failed() - failed; late != 0 {
			t.Fatalf("%s: %d page loads failed", step.name, late)
		}
		// Without an exit node the setting from before is back, and its journal gone.
		if _, err := os.Stat(privateproxyconfig.JournalPath(state)); os.IsNotExist(err) != (step.way == browsertest.Direct) {
			t.Fatalf("%s: the system proxy setting: %v", step.name, err)
		}
		from = step.way
	}
}
