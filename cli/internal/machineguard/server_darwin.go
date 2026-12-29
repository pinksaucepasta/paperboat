//go:build darwin

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"golang.org/x/sys/unix"
)

const defaultSocket = "/Library/Application Support/Paperboat/machineguard-control/control.sock"
const DefaultStateDir = "/Library/Application Support/Paperboat/machineguard"

// portRedirects: every machine, service and gateway port listens on a free high port of redirectListenIP and the anchor's
// rdr rule sends ip:port there. macOS routes 127/8 to lo0 and PF translates before the kernel looks for the destination, so
// the addresses themselves are never on lo0: without PF's rules nothing reaches them. A free port, as XNU refuses a 0.0.0.0:P bind next to the broker's 127.100.x.y:P socket for any other uid, whatever the options.
const portRedirects = true

// guardSocketUID owns every protected socket: paperboatd (root) creates, binds and serves them in-process, and pf
// passes the projected traffic only to sockets of this uid (the separate broker account is gone, L9 P8).
const guardSocketUID = 0

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Xucred
	var optionErr error
	err = raw.Control(func(fd uintptr) {
		//paperboat:allow-source-policy raw-peercred owner=machineguard reason=peer-uid-binds-connection-owner
		cred, optionErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	})
	if err != nil || optionErr != nil || cred == nil {
		return 0, errors.Join(err, optionErr, errors.New("cannot authenticate local guard peer"))
	}
	return cred.Uid, nil
}

func listenProtected(ctx context.Context, address, loopbackCIDR string) (net.Listener, error) {
	return listenDarwin(ctx, unix.SOCK_STREAM, address, loopbackCIDR)
}

func listenProtectedUDP(ctx context.Context, address, loopbackCIDR string) (net.Listener, error) {
	return listenDarwin(ctx, unix.SOCK_DGRAM, address, loopbackCIDR)
}

func listenDarwin(ctx context.Context, kind int, address, loopbackCIDR string) (net.Listener, error) {
	if !validProtectedBindAddress(address, loopbackCIDR) {
		return nil, errors.New("invalid protected listener address")
	}
	if err := darwinEnsureAlias(ctx, redirectListenIP); err != nil {
		return nil, err
	}
	// Close-on-exec under ForkLock (macOS has no SOCK_CLOEXEC): a guard socket is never inherited by the host or
	// sessions child, whose login-user process would otherwise hold a uid-0 socket the pf rules pass (L9 D1).
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(unix.AF_INET, kind, 0)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, err
	}
	return bindDarwinSocket(ctx, fd, kind, net.JoinHostPort(redirectListenIP, "0"), loopbackCIDR)
}

// bindDarwinSocket binds an unbound IPv4 socket of kind, and listens on a TCP one, created by this root process; pf identifies the
// guard's sockets by their creator uid (guardSocketUID).
func bindDarwinSocket(ctx context.Context, fd, want int, address, loopbackCIDR string) (net.Listener, error) {
	file := os.NewFile(uintptr(fd), "protected-socket")
	if file == nil {
		return nil, errors.New("invalid protected socket")
	}
	defer file.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if address != net.JoinHostPort(redirectListenIP, "0") && !validProtectedBindAddress(address, loopbackCIDR) {
		return nil, errors.New("invalid protected listener address")
	}
	kind, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil || kind != want {
		return nil, errors.New("protected receiver returned a socket of another kind")
	}
	if _, err = unix.GetsockoptInt(fd, unix.IPPROTO_TCP, unix.TCP_NODELAY); err != nil && want == unix.SOCK_STREAM {
		return nil, errors.New("protected receiver returned a non-TCP socket")
	}
	bound, err := unix.Getsockname(fd)
	ipv4, ok := bound.(*unix.SockaddrInet4)
	if err != nil || !ok || ipv4.Port != 0 || ipv4.Addr != [4]byte{} {
		return nil, errors.New("protected receiver returned a bound or non-IPv4 socket")
	}
	// Darwin does not expose SO_ACCEPTCONN through getsockopt. A TCP
	// listener necessarily has a bound local port, already excluded above.
	host, portText, _ := net.SplitHostPort(address)
	port, portErr := strconv.Atoi(portText)
	if portErr != nil || port < 0 || port > 65535 { // 0: a free high port (portRedirects)
		return nil, errors.New("invalid protected port")
	}
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return nil, errors.New("invalid protected IPv4 address")
	}
	target := &unix.SockaddrInet4{Port: port}
	copy(target.Addr[:], ip)
	if want == unix.SOCK_STREAM { // on a UDP socket it would let another program bind the same address
		if err = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
			return nil, err
		}
	}
	if err = unix.Bind(fd, target); err != nil {
		return nil, darwinBindError(err, port)
	}
	if want == unix.SOCK_DGRAM {
		conn, err := net.FilePacketConn(file)
		if err != nil {
			return nil, err
		}
		return &udpSocket{UDPConn: conn.(*net.UDPConn)}, nil
	}
	if err = unix.Listen(fd, unix.SOMAXCONN); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return net.FileListener(file)
}

// darwinBindError names a full port range: every lease of the computer takes one of macOS's free ports (16,384 per
// protocol), and the kernel answers EADDRNOTAVAIL when none is left.
func darwinBindError(err error, port int) error {
	if port == 0 && errors.Is(err, unix.EADDRNOTAVAIL) {
		return listenerRefusal{reason: "could not open a listen port for this address: every free local port of this Mac is in use; close programs with many connections or remove machines and services you do not need"}
	}
	return classifyProtectedBindError(err)
}

func shutdownListener(listener net.Listener) error {
	if route, ok := listener.(*gatewayRoute); ok { // the last route also closes the shared gateway socket, as on Linux
		return route.release()
	}
	socket, ok := listener.(syscall.Conn) // *net.TCPListener or *udpSocket
	if !ok {
		return listener.Close()
	}
	raw, err := socket.SyscallConn()
	var shutdownErr error
	if err == nil {
		err = raw.Control(func(fd uintptr) { shutdownErr = unix.Shutdown(int(fd), unix.SHUT_RDWR) })
	}
	if errors.Is(shutdownErr, unix.ENOTCONN) {
		shutdownErr = nil
	}
	return errors.Join(err, shutdownErr, listener.Close())
}

func NotifyReady() error { return nil }

var darwinAnchor = "com.apple/000.paperboat-machineguard"
var darwinPrefix = ""

func darwinRules(ctx context.Context, leases []*guardedLease, loopbackCIDR ...string) (string, error) {
	broker := guardSocketUID
	var b strings.Builder
	// pf needs translation before filter rules; the filter sees redirectListenIP and the high port after
	// the rewrite on lo0 input, so a program that connects straight there matches no pass rule on its way out.
	fmt.Fprintf(&b, "nat-anchor %q on lo0 inet proto tcp from 127.0.0.1 to 127.0.0.1\n", strings.TrimPrefix(darwinSSHAnchor, "/"))
	redirected := map[string]bool{} // gateway leases of several uids share one port
	for _, lease := range leases {
		rule := fmt.Sprintf("rdr on lo0 inet proto %s from any to %s port %d -> %s port %d\n", lease.protocol(), lease.ip, lease.port, redirectListenIP, leaseListenPort(lease))
		if !redirected[rule] {
			redirected[rule] = true
			b.WriteString(rule)
		}
	}
	// No remote interface may enter a loopback projection.
	prefixes := loopbackCIDR
	if darwinPrefix != "" {
		prefixes = []string{darwinPrefix}
	}
	if len(prefixes) == 0 {
		prefixes = []string{machineloopback.DefaultCIDR}
	}
	for _, prefix := range prefixes {
		fmt.Fprintf(&b, "block drop quick on ! lo0 inet from any to %s\n", prefix)
	}
	for _, lease := range leases {
		uid, err := strconv.ParseUint(lease.uid, 10, 32)
		if err != nil {
			return "", errors.New("invalid caller UID")
		}
		// Any uid may connect to the routed gateway, as on Linux: the guard attributes each connection and refuses
		// users without a daemon with the refusal page (F23-02).
		client := fmt.Sprintf(" user %d", uid)
		if gatewayRouting && lease.ip == splitdns.BrowserGatewayIP {
			client = ""
		}
		fmt.Fprintf(&b, "pass out quick on lo0 inet proto %s from any to %s port %d%s no state\n", lease.protocol(), lease.ip, lease.port, client)
		listen := leaseListenPort(lease)
		state := "flags S/SA keep state"
		if lease.udp {
			// PF ends a UDP state after 60 s of silence; an answer may come as late as our flows last (udpflow Idle).
			state = "keep state (udp.multiple 300)"
		}
		fmt.Fprintf(&b, "pass out quick on lo0 inet proto %s from %s port %d to any user %d no state\n", lease.protocol(), redirectListenIP, listen, broker)
		fmt.Fprintf(&b, "pass in quick on lo0 inet proto %s from any to %s port %d user %d %s\n", lease.protocol(), redirectListenIP, listen, broker, state)
		fmt.Fprintf(&b, "pass in quick on lo0 inet proto %s from %s port %d to any%s no state\n", lease.protocol(), lease.ip, lease.port, client)
	}
	for _, prefix := range prefixes {
		fmt.Fprintf(&b, "block drop out quick inet from any to %s\nblock drop out quick inet from %s to any\nblock drop in quick inet from any to %s\nblock drop in quick inet from %s to any\n", prefix, prefix, prefix, prefix)
	}
	return b.String(), nil
}

// pfNoise is pfctl's ALTQ banner, printed on every call and never the cause.
var pfNoise = lazyre.New(`(?m)^(No ALTQ support in kernel|ALTQ related functions disabled)\n?`)

// darwinRun runs pfctl and ifconfig; tests replace it (both need root).
var darwinRun = darwinExec

func darwinExec(ctx context.Context, input string, program string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, program, args...)
	if input != "" {
		command.Stdin = strings.NewReader(input)
	}
	output, err := command.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("machine guard %s failed: %w: %s", filepath.Base(program), err, pfNoise.ReplaceAllString(strings.TrimSpace(string(output)), ""))
	}
	return output, nil
}

func darwinWrite(path string, data []byte, mode os.FileMode) error {
	return atomicfile.Write(path, data, atomicfile.CurrentOwnerOptions(mode))
}

// closeAfterRules: pf passes guard traffic to sockets of uid 0, so a lease's rules are withdrawn before its socket
// closes (L9 D1): no rule ever names a port whose guard socket is gone.
var closeAfterRules = true

// FailClosed loads the anchor with only the block lines for the loopback prefixes (no rdr, no pass) and retires the
// aliases left with their PF states (darwinRetireLocked). RunInProcess calls it (as failClosed) before any
// guard socket is bound and after every stop, and paperboatd right before it execs itself in place for an update or
// rollback (L9 D1). An ordinary stop has already retired every alias and its states by then (closeOwned keeps no
// lease on macOS). The anchor is never left empty: while a guard
// that crashed has left redirectListenIP on lo0, an empty anchor would let it reach any user's wildcard listener.
//
// It makes the state directory first, as Serve does: at paperboatd's first start Serve has not run yet, and enabling
// PF records its token (pf-enable-token) and the alias journal there.
func FailClosed(ctx context.Context) error {
	if err := makeStateDir(DefaultStateDir, 0700); err != nil {
		return darwinStep("create the machine guard state directory", err)
	}
	return applyPolicy(ctx, Config{StateDir: DefaultStateDir, LoopbackCIDR: machineloopback.DefaultCIDR}, nil)
}

// makeStateDir is protectedDirectory; tests replace it (creating DefaultStateDir needs root).
var makeStateDir = protectedDirectory
