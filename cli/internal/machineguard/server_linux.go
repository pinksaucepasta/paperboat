//go:build linux

package machineguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineloopback"
	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"golang.org/x/sys/unix"
	"maps"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

const defaultSocket = "/run/paperboat-machineguard/control.sock"
const DefaultStateDir = "/var/lib/paperboat-machineguard"
const guardMark = 0x5042

// guardTable is the owned nft table and nftPrefixes the ranges it denies; a real-kernel test points them at a table and
// an address of its own, so it never touches the guard's rules (as darwinAnchor and darwinPrefix do on macOS).
var (
	guardTable  = "paperboat_machineguard"
	nftPrefixes = protectedLoopbackCIDRs
)

// portRedirects: every machine and gateway port listens on a free high port and the nat rule sends ip:port there, so
// a program can still bind that port on every address (Linux refuses 0.0.0.0:P next to a listening 127.100.x.y:P,
// whatever the options; Tailscale and NetBird hold no local ports for peers at all).
const portRedirects = true

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var e error
	//paperboat:allow-source-policy raw-peercred owner=machineguard reason=peer-uid-binds-connection-owner
	err = raw.Control(func(fd uintptr) { cred, e = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) })
	if err != nil || e != nil {
		return 0, errors.Join(err, e)
	}
	return cred.Uid, nil
}

// markedSocket gives the guard's sockets the mark its rules match.
var markedSocket = net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
	if directBind.Load() {
		return nil // SO_MARK needs CAP_NET_ADMIN, and no rule matches the mark without nft
	}
	var optionErr error
	err := raw.Control(func(fd uintptr) { optionErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, guardMark) })
	return errors.Join(err, optionErr)
}}

func listenProtected(ctx context.Context, address, _ string) (net.Listener, error) {
	listener, err := markedSocket.Listen(ctx, "tcp4", address)
	return listener, classifyProtectedBindError(err)
}

func listenProtectedUDP(ctx context.Context, address, _ string) (net.Listener, error) {
	conn, err := markedSocket.ListenPacket(ctx, "udp4", address)
	if err != nil {
		return nil, classifyProtectedBindError(err)
	}
	return &udpSocket{UDPConn: conn.(*net.UDPConn)}, nil
}

// NotifyReady sends READY=1 to systemd (Type=notify; nothing without NOTIFY_SOCKET): paperboatd once the guard's
// fail-closed rules are loaded, so units ordered after it (systemd-user-sessions.service) wait for them.
func NotifyReady() error {
	notify := os.Getenv("NOTIFY_SOCKET")
	if notify == "" {
		return nil
	}
	connection, err := net.Dial("unixgram", notify)
	if err != nil {
		return err
	}
	defer connection.Close()
	_, err = connection.Write([]byte("READY=1"))
	return err
}
func applyProtection(ctx context.Context, cfg Config, leases []*guardedLease) error {
	rules, err := protectionRules(leases)
	if err != nil {
		return err
	}
	var script strings.Builder
	// nft's batch transaction swaps the entire owned table atomically.
	if err := exec.CommandContext(ctx, "nft", "list", "table", "inet", guardTable).Run(); err == nil {
		fmt.Fprintf(&script, "delete table inet %s\n", guardTable)
	}
	script.WriteString(rules)
	nftApplied.Store(nil)
	nftVerified.Store(nil)
	command := exec.CommandContext(ctx, "nft", "-f", "-")
	command.Stdin = strings.NewReader(script.String())
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("install protected listener rules: %w: %s", err, strings.TrimSpace(string(output)))
	}
	// The rules are installed either way: a failed read-back only leaves nothing to compare, so the next check
	// reloads, and a container's first apply is not mistaken for missing nft (applyRules' rulesSkipped).
	if applied, err := exec.CommandContext(ctx, "nft", "list", "table", "inet", guardTable).Output(); err == nil {
		nftApplied.Store(&applied)
	}
	return nil
}

// nftApplied is the owned table as nft listed it after the last apply; nil when none succeeded. nftVerified is the kernel's
// change counter read before the comparison that last found the table intact; nil when none did since the apply.
var (
	nftApplied  atomic.Pointer[[]byte]
	nftVerified atomic.Pointer[uint32]
)

// protectionIntact reports whether the owned table is still the one the last apply installed: `nft flush ruleset`
// (the first line of Debian's /etc/nftables.conf, so `systemctl restart nftables`) deletes it, and any change to it
// lists differently. One read, no reload. While the kernel's change counter stands where the last comparison found the
// table intact, nothing can have changed it, so nft is not started: this runs every policyCheckInterval on an idle machine.
func protectionIntact(ctx context.Context, _ Config, _ []*guardedLease) (bool, error) {
	applied := nftApplied.Load()
	if applied == nil {
		return false, nil
	}
	// Read before the listing: a change made meanwhile has a later number and is compared at the next check.
	generation, generationErr := nftGeneration()
	if verified := nftVerified.Load(); generationErr == nil && verified != nil && *verified == generation {
		return true, nil
	}
	nftVerified.Store(nil)
	current, err := exec.CommandContext(ctx, "nft", "list", "table", "inet", guardTable).Output()
	if err != nil {
		return false, fmt.Errorf("read protected listener rules: %w", err)
	}
	intact := bytes.Equal(current, *applied)
	if intact && generationErr == nil {
		nftVerified.Store(&generation)
	}
	return intact, nil
}

// protectionRules is the owned nft table for the leases. A gateway port moved to a high port (a web server holds
// :80/:443 on all addresses) gets a nat output DNAT from the gateway address, so every URL stays unchanged; the
// filter chains see the packet after that rewrite and so name the high port.
func protectionRules(leases []*guardedLease) (string, error) {
	var script strings.Builder
	fmt.Fprintf(&script, "table inet %s {\n", guardTable)
	redirects := map[string]string{} // ListenerKey -> rule; gateway leases of several uids share one
	for _, l := range leases {
		if port := leaseListenPort(l); port != l.port {
			redirects[ListenerKey(l.ip, l.port, l.udp)] = fmt.Sprintf("ip daddr %s %s dport %d dnat ip to %s:%d\n", l.ip, l.protocol(), l.port, l.ip, port)
		}
	}
	if len(redirects) > 0 {
		script.WriteString("chain gateway_nat { type nat hook output priority -100; policy accept;\n")
		for _, key := range slices.Sorted(maps.Keys(redirects)) {
			script.WriteString(redirects[key])
		}
		script.WriteString("}\n")
	}
	script.WriteString("chain output { type filter hook output priority -10; policy accept;\n")
	for _, l := range leases {
		uid, err := strconv.ParseUint(l.uid, 10, 32)
		if err != nil {
			return "", errors.New("invalid Unix guard owner")
		}
		if l.ip == splitdns.BrowserGatewayIP {
			// Any uid may connect to the gateway; the guard attributes each connection and refuses the rest.
			fmt.Fprintf(&script, "ip daddr %s tcp dport %d accept\n", l.ip, leaseListenPort(l))
			continue
		}
		fmt.Fprintf(&script, "ip daddr %s %s dport %d meta skuid %d accept\n", l.ip, l.protocol(), leaseListenPort(l), uid)
	}
	// Replies can target the protected gateway address itself. Only a marked
	// broker socket in an already admitted connection may bypass the UID check.
	fmt.Fprintf(&script, "meta mark %d ct mark %d ct state established,related accept\n", guardMark, guardMark)
	for _, cidr := range nftPrefixes() {
		fmt.Fprintf(&script, "ip daddr %s reject\n", cidr)
	}
	script.WriteString("}\nchain input { type filter hook input priority -10; policy accept;\n")
	for _, cidr := range nftPrefixes() {
		fmt.Fprintf(&script, "iifname != \"lo\" ip daddr %s reject\n", cidr)
	}
	for _, l := range leases {
		port := leaseListenPort(l)
		if l.udp {
			// Every packet needs the guard's socket, also one of a flow under way: UDP has no handshake that would keep a
			// flow from reaching a socket bound in its place.
			fmt.Fprintf(&script, "ip daddr %s udp dport %d socket mark %d ct mark set %d accept\n", l.ip, port, guardMark, guardMark)
			fmt.Fprintf(&script, "ip daddr %s udp dport %d reject\n", l.ip, port)
			continue
		}
		fmt.Fprintf(&script, "ip daddr %s tcp dport %d tcp flags & (syn | ack) == syn socket mark %d ct mark set %d accept\n", l.ip, port, guardMark, guardMark)
		fmt.Fprintf(&script, "ip daddr %s tcp dport %d tcp flags & syn == 0 ct mark %d ct state established,related accept\n", l.ip, port, guardMark)
	}
	// Return traffic inherits the connection mark installed on an owned SYN.
	fmt.Fprintf(&script, "ct mark %d ct state established,related accept\n", guardMark)
	for _, cidr := range nftPrefixes() {
		fmt.Fprintf(&script, "ip daddr %s reject\n", cidr)
	}
	script.WriteString("}\n}\n")
	return script.String(), nil
}
func shutdownListener(listener net.Listener) error {
	if route, ok := listener.(*gatewayRoute); ok {
		return route.release()
	}
	socket, ok := listener.(syscall.Conn) // *net.TCPListener or *udpSocket
	if !ok {
		return errors.Join(errors.New("machine guard listener lost kernel ownership"), listener.Close())
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return errors.Join(err, listener.Close())
	}
	var optionErr, shutdownErr error
	err = raw.Control(func(fd uintptr) {
		if !directBind.Load() {
			optionErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_MARK, 0)
		}
		shutdownErr = unix.Shutdown(int(fd), unix.SHUT_RDWR)
	})
	if _, udp := listener.(*udpSocket); udp && errors.Is(shutdownErr, unix.ENOTCONN) {
		shutdownErr = nil // it has no peer; the shutdown is done all the same
	}
	return errors.Join(err, optionErr, shutdownErr, listener.Close())
}

func retirePlatform(cfg Config) {}

// closeAfterRules is false: nft matches the guard's sockets by SO_MARK, and a socket shut down first keeps every
// retained rule pointing at nothing.
var closeAfterRules = false

// FailClosed loads the deny-only table when the guard's table is not in the kernel: after a boot, where paperboatd
// runs it before any login, sshd or child (the old deny unit's RestoreDeny, Before=systemd-user-sessions.service). A
// table already there is the stopped guard's own, leases included, and stays: it outlives a stop by design (L9 D1).
func FailClosed(ctx context.Context) error {
	if exec.CommandContext(ctx, "nft", "list", "table", "inet", guardTable).Run() == nil {
		return nil
	}
	return applyProtection(ctx, Config{LoopbackCIDR: machineloopback.DefaultCIDR}, nil)
}
