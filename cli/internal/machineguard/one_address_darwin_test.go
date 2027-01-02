//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// otherUID is a user without a daemon; the guard's client in the tests below is root.
const otherUID = 64001

// realGuard is the guard on real PF and lo0 with its own anchor, one client connection and the policy watch, without the
// parts that change the computer's trust or proxy settings (Serve).
type realGuard struct {
	*guardServer
	client *Client
	cfg    Config
}

func newRealGuard(t *testing.T) *realGuard {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root for pfctl and ifconfig")
	}
	if addresses := lo0Addresses(t); !slices.Equal(addresses, []string{"127.0.0.1"}) {
		t.Skipf("lo0 already carries %q", addresses)
	}
	if darwinPrefix != "" {
		t.Fatalf("an earlier test left the blocked range at %q", darwinPrefix)
	}
	previousAnchor := darwinAnchor
	darwinAnchor = "com.apple/000.paperboat-one-address-test"
	state := testStateDir(t)
	// What a guard that crashed leaves, which the first apply takes away.
	if output, err := exec.Command("/sbin/ifconfig", "lo0", "alias", redirectListenIP, "netmask", "255.255.255.255").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if err := os.WriteFile(darwinAliasJournal(state), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	resetDarwinPlatform(t, state)
	cfg := Config{StateDir: state, LoopbackCIDR: machineloopback.DefaultCIDR}
	near, far := unixPair(t)
	server := &unixControlConn{far}
	g := &guardServer{cfg: cfg, reserved: reservations{Names: map[string]string{}, Claims: map[string]claim{}}, leases: map[string]*guardedLease{},
		names: map[controlConn]map[string]string{}, connections: map[controlConn]string{server: ""}, failures: make(chan error, 1)}
	g.claims = &claimBook{Claims: g.reserved.Claims, bound: func(string) bool { return false }}
	g.mu.Lock()
	err := g.applyRules(t.Context())
	g.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		retirePlatform(cfg)
		for _, anchor := range []string{darwinAnchor + darwinSSHAnchor, darwinAnchor} {
			_ = exec.Command("/sbin/pfctl", "-a", anchor, "-F", "all").Run()
		}
		darwinPlatform.Lock()
		darwinPlatform.applied, darwinPlatform.sshApplied = "", ""
		darwinPlatform.Unlock()
		darwinAnchor = previousAnchor
	})
	ctx, cancel := context.WithCancel(context.Background())
	watched := make(chan struct{})
	go func() { defer close(watched); g.watchPolicy(ctx) }()
	g.wg.Add(1)
	go g.serveConnection(ctx, server)
	client := &Client{conn: near}
	t.Cleanup(func() { _ = client.Close(); g.wg.Wait(); cancel(); <-watched })
	if _, err := client.Status(t.Context()); err != nil { // learns the guard's features
		t.Fatal(err)
	}
	return &realGuard{guardServer: g, client: client, cfg: cfg}
}

// lo0Addresses are lo0's addresses in 127/8, where the guard's are; another package's test, which runs at the same time, may
// add one outside it.
func lo0Addresses(t *testing.T) []string {
	t.Helper()
	output, err := exec.Command("/sbin/ifconfig", "lo0").Output()
	if err != nil {
		t.Fatal(err)
	}
	var addresses []string
	for line := range strings.Lines(string(output)) {
		if fields := strings.Fields(line); len(fields) > 1 && fields[0] == "inet" && strings.HasPrefix(fields[1], "127.") {
			addresses = append(addresses, fields[1])
		}
	}
	return addresses
}

// greet answers every connection with name and then collects what it sends.
func greet(listener net.Listener, name string) <-chan string {
	received := make(chan string, 64)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.WriteString(conn, name)
				buffer := make([]byte, 100)
				for {
					n, err := conn.Read(buffer)
					if err != nil {
						return
					}
					received <- string(buffer[:n])
				}
			}()
		}
	}()
	return received
}

// answer is what a program of uid gets from address within a second: "" for nothing.
func answer(uid uint32, address string) string {
	host, port, _ := net.SplitHostPort(address)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/nc", "-d", "-w", "1", host, port)
	command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: 20}}
	output, _ := command.Output()
	return string(output)
}

func flushAnchor(t *testing.T) {
	t.Helper()
	if output, err := exec.Command("/sbin/pfctl", "-a", darwinAnchor, "-F", "all").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}

// On real PF and lo0: machines, services and the gateway share one address; each is reached at its own address by its own
// user only, and nothing on 127.100.x.y reaches another program that listens on every address: not while PF is flushed, not
// with the rules of a guard that crashed, not after a stop.
func TestRealGuardServesEveryMachineFromOneAddress(t *testing.T) {
	g := newRealGuard(t)
	if got := lo0Addresses(t); !slices.Equal(got, []string{"127.0.0.1"}) {
		t.Fatalf("lo0 after a start that follows a crash: %q", got)
	}
	ports := freeTCPPorts(t, 2)
	port, gatewayPort := ports[0], ports[1]
	for _, p := range ports {
		squatter, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", p))
		if err != nil {
			t.Fatal(err)
		}
		defer squatter.Close()
		greet(squatter, "SQUATTER")
	}
	if direct := answer(0, fmt.Sprintf("127.0.0.1:%d", port)); direct != "SQUATTER" {
		t.Fatalf("the other program answers %q at its own address", direct)
	}
	acquire := func(kind, id, host, ip string) (net.Listener, <-chan string) {
		t.Helper()
		listener, assigned, err := g.client.AcquireMachine(t.Context(), "account", id, host, netip.MustParseAddr(ip), port)
		if err != nil || assigned.String() != ip {
			t.Fatalf("%s: %v %v", kind, assigned, err)
		}
		t.Cleanup(func() { listener.Close() })
		return listener, greet(listener, kind)
	}
	first, firstGot := acquire("first", "m1", "one."+testBrowserDomain, "127.100.23.68")
	second, _ := acquire("second", "m2", "two."+testBrowserDomain, "127.100.23.69")
	acquire("service", ServiceClaimPrefix+"nas", "nas.one."+testBrowserDomain, "127.100.130.7")
	gateway, err := g.client.Acquire(t.Context(), splitdns.BrowserGatewayHostname, netip.MustParseAddr(splitdns.BrowserGatewayIP), gatewayPort)
	if err != nil {
		t.Fatal(err)
	}
	greet(gateway, "gateway")
	if err := g.client.ApplyPolicy(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := lo0Addresses(t); !slices.Equal(got, []string{"127.0.0.1", redirectListenIP}) {
		t.Fatalf("lo0 with two machines, a service and the gateway: %q", got)
	}
	at := func(ip string) string { return net.JoinHostPort(ip, strconv.Itoa(port)) }
	gatewayAt := net.JoinHostPort(splitdns.BrowserGatewayIP, strconv.Itoa(gatewayPort))
	want := map[string]string{at("127.100.23.68"): "first", at("127.100.23.69"): "second", at("127.100.130.7"): "service", gatewayAt: "gateway"}
	works := func(step string) {
		t.Helper()
		for address, name := range want {
			if got := answer(0, address); got != name {
				t.Errorf("%s: %s answers %q, want %q", step, address, got, name)
			}
		}
	}
	works("start")
	checkUDPLease(t, g.client, "udp."+testBrowserDomain, netip.MustParseAddr("127.100.23.71"), port, func(udp string) {
		host, udpPort, _ := net.SplitHostPort(udp)
		foreign := exec.Command("/usr/bin/nc", "-u", "-w", "1", host, udpPort)
		foreign.Stdin = strings.NewReader("foreign")
		foreign.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: otherUID, Gid: 20}}
		_ = foreign.Run() // refused; a packet that arrived fails the check
	})

	// The listen ports: straight connections, by the owner and by another user, get nothing.
	listenPorts := []net.Listener{first, second}
	noAnswer := func(step string, uid uint32, addresses ...string) {
		t.Helper()
		var asked sync.WaitGroup
		for _, address := range addresses {
			asked.Go(func() {
				if got := answer(uid, address); got != "" {
					t.Errorf("%s: uid %d got %q from %s", step, uid, got, address)
				}
			})
		}
		asked.Wait()
	}
	for _, uid := range []uint32{0, otherUID} {
		noAnswer("straight to a listen port", uid, listenPorts[0].Addr().String(), listenPorts[1].Addr().String(), at(redirectListenIP))
	}
	noAnswer("another user", otherUID, at("127.100.23.68"), at("127.100.23.69"), at("127.100.130.7"), gatewayAt)
	noAnswer("an address nobody has", 0, at("127.100.23.70"))

	// Another program flushes PF: only the guard's own listener may answer (after the restore), never the squatter.
	open, err := net.DialTimeout("tcp4", at("127.100.23.68"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	if _, err := io.ReadFull(open, make([]byte, len("first"))); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock() // the watch cannot restore meanwhile
	flushAnchor(t)
	for _, uid := range []uint32{0, otherUID} {
		noAnswer("PF flushed", uid, at("127.100.23.68"), at("127.100.23.69"), at("127.100.130.7"), at("127.100.23.70"), gatewayAt, at(splitdns.BrowserGatewayIP))
	}
	if _, err := io.WriteString(open, "flushed"); err != nil {
		t.Fatal(err)
	}
	if got := <-firstGot; got != "flushed" {
		t.Fatalf("an open connection while PF is flushed: %q", got)
	}
	g.mu.Unlock()
	awaitRestore(t, g.guardServer, nil)
	works("restored")

	// A withdrawn machine: nothing more arrives on its open connection, and the others stay.
	listenPort := first.Addr().(*net.TCPAddr).Port
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(open, "withdrawn")
	select {
	case got := <-firstGot:
		t.Fatalf("a withdrawn machine still received %q", got)
	case <-time.After(700 * time.Millisecond):
	}
	noAnswer("withdrawn", 0, at("127.100.23.68"))
	delete(want, at("127.100.23.68"))
	works("after a withdrawal")

	// A crash: the rules and the address stay, the sockets are gone, and another user's program got a listen port.
	rules, err := darwinRules(t.Context(), []*guardedLease{{ip: "127.100.23.68", port: port, uid: "0", listener: fixedPort(listenPort)}}, machineloopback.DefaultCIDR)
	if err != nil {
		t.Fatal(err)
	}
	thief := exec.Command("/usr/bin/nc", "-l", "0.0.0.0", strconv.Itoa(listenPort))
	thief.Stdin = strings.NewReader("THIEF")
	thief.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: otherUID, Gid: 20}}
	if err := thief.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = thief.Process.Kill(); _ = thief.Wait() }()
	time.Sleep(300 * time.Millisecond)
	g.mu.Lock()
	if _, err := darwinRun(t.Context(), rules, "/sbin/pfctl", "-a", darwinAnchor, "-f", "-"); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []uint32{0, otherUID} {
		noAnswer("after a crash", uid, at("127.100.23.68"), at("127.100.23.69"), gatewayAt, net.JoinHostPort(redirectListenIP, strconv.Itoa(listenPort)))
	}
	g.mu.Unlock()

	// A stop: no address is left, and still no answer, even with PF's rules gone.
	if err := g.client.Close(); err != nil {
		t.Fatal(err)
	}
	g.wg.Wait()
	g.mu.Lock()
	g.closing = true
	g.mu.Unlock()
	if got := lo0Addresses(t); !slices.Equal(got, []string{"127.0.0.1"}) {
		t.Fatalf("lo0 after a stop: %q", got)
	}
	noAnswer("stopped", 0, at("127.100.23.68"), at("127.100.23.69"), gatewayAt)
	flushAnchor(t)
	noAnswer("stopped and flushed", 0, at("127.100.23.68"), at("127.100.23.69"), gatewayAt)
}

// fixedPort is a listener that only names its port.
type fixedPort int

func (fixedPort) Accept() (net.Conn, error) { return nil, errors.ErrUnsupported }
func (fixedPort) Close() error              { return nil }
func (p fixedPort) Addr() net.Addr          { return &net.TCPAddr{Port: int(p)} }

// On real PF: a managed SSH connection arrives from its account's address while lo0 carries none, any other connection to
// the same port from 127.0.0.1, also one from a port the bridge held before; a held port is nobody else's.
func TestRealGuardGivesManagedSSHItsSource(t *testing.T) {
	g := newRealGuard(t)
	sshd, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sshd.Close()
	from := make(chan netip.Addr, 16)
	ended := make(chan error, 16)
	go func() {
		for {
			conn, err := sshd.Accept()
			if err != nil {
				return
			}
			from <- conn.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
			go func() {
				_, err := io.Copy(conn, conn)
				ended <- err
				conn.Close()
			}()
		}
	}()
	port := uint16(sshd.Addr().(*net.TCPAddr).Port)
	dial := func(source string) net.Conn {
		t.Helper()
		started := time.Now()
		connect, err := g.client.sshSource(t.Context(), netip.MustParseAddr(source), port)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := connect(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("connected from %s in %v", source, time.Since(started))
		if got := <-from; got.String() != source {
			t.Fatalf("sshd saw %s, want %s", got, source)
		}
		message := []byte("SSH-2.0-test\r\n")
		if _, err := conn.Write(message); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(conn, message); err != nil || string(message) != "SSH-2.0-test\r\n" {
			t.Fatalf("echo %q: %v", message, err)
		}
		return conn
	}
	plain := func(localPort int) (netip.Addr, error) {
		dialer := net.Dialer{Timeout: time.Second, LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: localPort},
			Control: func(_, _ string, raw syscall.RawConn) error {
				return raw.Control(func(fd uintptr) { _ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1) })
			}}
		conn, err := dialer.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			return netip.Addr{}, err
		}
		got := <-from
		_ = conn.Close()
		<-ended
		return got, nil
	}
	sshRules := func() string {
		t.Helper()
		rules, err := exec.Command("/sbin/pfctl", "-a", darwinAnchor+darwinSSHAnchor, "-s", "nat").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(rules)
	}
	// The guard ends a closed connection's rule on its own; pfctl prints nothing when it reads rules that are being replaced.
	awaitOneSource := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			g.mu.Lock()
			left := len(g.sshSources)
			g.mu.Unlock()
			if left == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d sources held after a close, want 1", left)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	first, second := dial("127.0.3.200"), dial("127.0.9.200")
	if got := lo0Addresses(t); !slices.Equal(got, []string{"127.0.0.1"}) {
		t.Fatalf("lo0 during managed SSH: %q", got)
	}
	if got, err := plain(0); err != nil || got.String() != "127.0.0.1" {
		t.Fatalf("another program arrived from %s: %v", got, err)
	}
	held := first.LocalAddr().(*net.TCPAddr).Port
	if got, err := plain(held); err == nil {
		t.Fatalf("another program connected from the held port %d as %s", held, got)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Fatal("closing the bridge's connection did not end sshd's")
	}
	awaitOneSource()
	if got, err := plain(held); err == nil && got.String() != "127.0.0.1" {
		t.Fatalf("a program on a former source port arrived from %s", got)
	}

	// Another program flushed PF: open sessions go on, and the next one still gets its address.
	flushAnchor(t)
	if _, err := second.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(second, make([]byte, 1)); err != nil {
		t.Fatalf("open session while PF is flushed: %v", err)
	}
	third := dial("127.0.3.200")
	_ = third.Close()
	awaitOneSource()

	// Only the managed SSH rules flushed: the policy watch sees it and puts them back.
	if rules := sshRules(); !strings.Contains(rules, "-> 127.0.9.200") {
		t.Fatalf("rules with an open session: %q", rules)
	}
	if output, err := exec.Command("/sbin/pfctl", "-a", darwinAnchor+darwinSSHAnchor, "-F", "all").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	awaitRestore(t, g.guardServer, func() bool { return strings.Contains(sshRules(), "-> 127.0.9.200") })

	// sshd down: the kernel's own answer, at once, and the port is given back.
	_ = sshd.Close()
	connect, err := g.client.sshSource(t.Context(), netip.MustParseAddr("127.0.3.200"), port)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connect(t.Context()); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("without sshd: %v", err)
	}
	_ = second.Close()
	// The bridge's process gone: the guard ends its rules.
	if err := g.client.Close(); err != nil {
		t.Fatal(err)
	}
	g.wg.Wait()
	if left := sshRules(); left != "" {
		t.Fatalf("rules left after the bridge: %q", left)
	}
}

// On real PF: a root ruleset without Apple's translation anchors, whose own rules would match loopback traffic first (a
// custom pf.conf, a VPN), does not keep machines or managed SSH from their addresses.
func TestRealGuardWorksBesideForeignTranslationRules(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root for pfctl and ifconfig")
	}
	load := func(rules string) {
		t.Helper()
		if _, err := darwinRun(context.Background(), rules, "/sbin/pfctl", "-N", "-f", "-"); err != nil {
			t.Fatal(err)
		}
	}
	before, err := exec.Command("/sbin/pfctl", "-s", "nat").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { load(string(before)) })
	load("no nat on lo0 all\nno rdr on lo0 all\n")
	g := newRealGuard(t)
	port := freeTCPPorts(t, 1)[0]
	listener, address, err := g.client.AcquireMachine(t.Context(), "account", "m1", "one."+testBrowserDomain, netip.MustParseAddr("127.100.23.68"), port)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	greet(listener, "machine")
	if err := g.client.ApplyPolicy(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := answer(0, net.JoinHostPort(address.String(), strconv.Itoa(port))); got != "machine" {
		t.Errorf("the machine answers %q", got)
	}
	sshd, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sshd.Close()
	connect, err := g.client.sshSource(t.Context(), netip.MustParseAddr("127.0.3.200"), uint16(sshd.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	accepted, err := sshd.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	if got := accepted.RemoteAddr().(*net.TCPAddr).IP.String(); got != "127.0.3.200" {
		t.Errorf("sshd saw %s", got)
	}
}

// The guard's own refusal is reported at once; a connection that ended is replaced.
func TestSSHSourcesAsksOnceForARefusal(t *testing.T) {
	previousBind, asked := bindSSHSource, 0
	t.Cleanup(func() { bindSSHSource = previousBind })
	bindSSHSource = func() (net.Listener, int, error) { asked++; return nil, 0, errors.New("no port") }
	near, far := unixPair(t)
	server := &unixControlConn{far}
	g := &guardServer{names: map[controlConn]map[string]string{}, connections: map[controlConn]string{server: ""}}
	g.wg.Add(1)
	go g.serveConnection(t.Context(), server)
	client := &Client{conn: near}
	sources := &SSHSources{client: client}
	if _, err := sources.Socket(t.Context(), netip.MustParseAddr("127.0.3.200"), 22); err == nil || !strings.Contains(err.Error(), "no port") || asked != 1 {
		t.Fatalf("got %v after %d requests, want the refusal after one", err, asked)
	}
	if sources.client != client {
		t.Fatal("a refusal dropped the connection, and with it every other session's source")
	}
	if err := errors.Join(sources.Close(), sources.Close()); err != nil || !client.ended() {
		t.Fatalf("close: %v", err)
	}
	g.wg.Wait()
}

// Every lease takes one free port; when none is left the refusal says so, and the machine is skipped like any refused one.
func TestDarwinNoFreeListenPortIsNamed(t *testing.T) {
	err := darwinBindError(unix.EADDRNOTAVAIL, 0)
	if !errors.Is(err, ErrListenerRefused) || !strings.Contains(err.Error(), "could not open a listen port") {
		t.Fatalf("no free port: %v", err)
	}
	if err := darwinBindError(unix.EADDRINUSE, 443); !errors.Is(err, ErrPortInUse) {
		t.Fatalf("port in use: %v", err)
	}
}
