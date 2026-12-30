//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// sshSource is one managed SSH connection's end on 127.0.0.1. The guard holds the socket as long as PF's nat rule names its
// port, so no other program can get the port and with it the account's address.
type sshSource struct {
	owner   controlConn
	uid     string
	address string // wire.LoopbackSource of the account
	sshPort int
	socket  net.Listener // only its File is used: the bridge connects it
	// released: its rule is no longer wanted. The socket stays held until PF really has no rule for its port.
	released bool
}

// sshSourceAddress reports one of the managed SSH source addresses (wire.LoopbackSources).
func sshSourceAddress(address string) bool {
	parsed, err := netip.ParseAddr(address)
	return err == nil && slices.Contains(wire.LoopbackSources(), parsed)
}

// openSSHSource gives conn a socket whose connection to 127.0.0.1:sshPort arrives from address. Registry lock held.
func (g *guardServer) openSSHSource(ctx context.Context, conn controlConn, uid, address string, sshPort int) (net.Listener, error) {
	if !sshSourceAddress(address) || sshPort < 1 || sshPort > 65535 {
		return nil, errors.New("invalid managed SSH source")
	}
	if g.closing {
		return nil, errors.New("the machine guard is stopping")
	}
	held := 0
	for _, source := range g.sshSources {
		if source.uid == uid {
			held++
		}
	}
	if held >= maxUserSSHSources {
		return nil, listenerRefusal{reason: fmt.Sprintf("could not open a managed SSH connection: this OS user already has %d; close some", held)}
	}
	if len(g.sshSources) >= maxHostSSHSources {
		return nil, listenerRefusal{reason: fmt.Sprintf("could not open a managed SSH connection: this computer already has %d; close some", len(g.sshSources))}
	}
	socket, port, err := bindSSHSource() // first: where the guard gives no sources, nothing else is done
	if err != nil {
		return nil, fmt.Errorf("open a managed SSH source port: %w", err)
	}
	// Another program can have flushed PF since the last check: the rule below needs the guard's own anchor.
	if err := errors.Join(g.persist(), g.ensurePolicy(ctx)); err != nil {
		return nil, errors.Join(err, socket.Close())
	}
	if g.sshSources == nil {
		g.sshSources = map[int]*sshSource{}
	}
	g.sshSources[port] = &sshSource{owner: conn, uid: uid, address: address, sshPort: sshPort, socket: socket}
	if err := applySSHSources(ctx, g.sshRules()); err != nil {
		// PF may have the rule all the same (only reading it back failed): it is taken back like any other.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = g.releaseSSHSources(cleanupCtx, func(other int, _ *sshSource) bool { return other == port })
		return nil, fmt.Errorf("add the managed SSH PF rule: %w", err)
	}
	g.closeReleasedSSHSources()
	return socket, nil
}

// releaseSSHSources ends the sources that match: first their rules, then the guard's hold on their ports. When the rules
// cannot be removed the ports stay held, and the next policy check (watchPolicy) tries again. Registry lock held.
func (g *guardServer) releaseSSHSources(ctx context.Context, match func(port int, source *sshSource) bool) error {
	found := false
	for port, source := range g.sshSources {
		if !source.released && match(port, source) {
			source.released, source.owner, found = true, nil, true
		}
	}
	if !found {
		return nil
	}
	if err := applySSHSources(ctx, g.sshRules()); err != nil {
		g.policyPending = true
		slog.Warn("the machine guard could not remove a managed SSH rule; it keeps the port and tries again", "error", err)
		return fmt.Errorf("remove a managed SSH PF rule: %w", err)
	}
	g.closeReleasedSSHSources()
	return nil
}

// closeReleasedSSHSources lets the released ports go. Only after PF took g.sshRules. Registry lock held.
func (g *guardServer) closeReleasedSSHSources() {
	for port, source := range g.sshSources {
		if source.released {
			delete(g.sshSources, port)
			_ = source.socket.Close()
		}
	}
}

// sshRules are the nat rules of every source in use: exactly the held port, to exactly the asked sshd port.
func (g *guardServer) sshRules() string {
	var rules strings.Builder
	for _, port := range slices.Sorted(maps.Keys(g.sshSources)) {
		source := g.sshSources[port]
		if source.released {
			continue
		}
		fmt.Fprintf(&rules, "nat on lo0 inet proto tcp from 127.0.0.1 port %d to 127.0.0.1 port %d -> %s\n", port, source.sshPort, source.address)
	}
	return rules.String()
}
