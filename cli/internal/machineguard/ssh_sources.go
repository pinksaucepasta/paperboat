//go:build linux || darwin || windows

package machineguard

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"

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
	held := 0
	for _, source := range g.sshSources {
		if source.uid == uid {
			held++
		}
	}
	if held >= maxUserSSHSources {
		return nil, listenerRefusal{reason: fmt.Sprintf("could not open a managed SSH connection: this OS user already has %d; close some", held)}
	}
	// Another program can have flushed PF since the last check: the rule below needs the guard's own anchor.
	if err := errors.Join(g.persist(), g.ensurePolicy(ctx)); err != nil {
		return nil, err
	}
	socket, port, err := bindSSHSource()
	if err != nil {
		return nil, fmt.Errorf("open a managed SSH source port: %w", err)
	}
	if g.sshSources == nil {
		g.sshSources = map[int]*sshSource{}
	}
	g.sshSources[port] = &sshSource{owner: conn, uid: uid, address: address, sshPort: sshPort, socket: socket}
	if err := applySSHSources(ctx, g.sshRules()); err != nil {
		delete(g.sshSources, port)
		return nil, errors.Join(fmt.Errorf("add the managed SSH PF rule: %w", err), socket.Close())
	}
	return socket, nil
}

// releaseSSHSources ends the sources that match: first their rules, then the guard's hold on their ports. Registry lock held.
func (g *guardServer) releaseSSHSources(ctx context.Context, match func(port int, source *sshSource) bool) error {
	var sockets []net.Listener
	for port, source := range g.sshSources {
		if match(port, source) {
			delete(g.sshSources, port)
			sockets = append(sockets, source.socket)
		}
	}
	if len(sockets) == 0 {
		return nil
	}
	err := applySSHSources(ctx, g.sshRules())
	if err != nil {
		g.fail(fmt.Errorf("remove a managed SSH PF rule: %w", err)) // the next guard starts with none
	}
	for _, socket := range sockets {
		err = errors.Join(err, socket.Close())
	}
	return err
}

// sshRules are the nat rules of every source: exactly the held port, to exactly the asked sshd port.
func (g *guardServer) sshRules() string {
	var rules strings.Builder
	for _, port := range slices.Sorted(maps.Keys(g.sshSources)) {
		source := g.sshSources[port]
		fmt.Fprintf(&rules, "nat on lo0 inet proto tcp from 127.0.0.1 port %d to 127.0.0.1 port %d -> %s\n", port, source.sshPort, source.address)
	}
	return rules.String()
}
