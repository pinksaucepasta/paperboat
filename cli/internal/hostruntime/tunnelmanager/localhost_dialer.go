package tunnelmanager

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/lanaddr"
)

// LocalhostDialer is the default origin dialer. It dials "localhost" as the two
// loopback addresses, 127.0.0.1 first and then ::1, instead of trusting the
// resolver: Windows resolves localhost to ::1 first and a dev server often
// listens on only one family, while some Linux hosts list only 127.0.0.1.
// Every other address is dialed unchanged, except those no tunnel opens: they are refused at the connect, after
// a name was resolved, so a name cannot lead to one later either (netbird proxy/internal/roundtrip/dialguard.go).
type LocalhostDialer struct {
	net.Dialer
	// Own is this machine's Paperboat runtime address ("127.0.0.1:port"), which no tunnel may publish: its
	// diagnostics answer every local caller.
	Own string
	// Device is set for a published service on another device: its name must not lead back to this machine's own services.
	Device bool
}

// originDialer dials route's target as a tunnel may.
func originDialer(route hoststate.TunnelConfigRoute, dialer net.Dialer, own string) *LocalhostDialer {
	return &LocalhostDialer{Dialer: dialer, Own: own, Device: deviceRoute(route)}
}

// deviceRoute reports a route whose target is a published service on another device.
func deviceRoute(route hoststate.TunnelConfigRoute) bool {
	return route.ServiceID != "" && !connectorprotocol.OriginHostIsLoopback(route.OriginAddress)
}

// ErrOriginBlocked is a target no tunnel opens.
var ErrOriginBlocked = errors.New("tunnels never open this address (cloud metadata, link-local, multicast, reserved, or Paperboat's own port, and for another device this machine itself)")

func originBlocked(address netip.AddrPort, own string, device bool) error {
	if device && address.Addr().Unmap().IsLoopback() || lanaddr.TunnelBlocked(address.Addr()) || netip.AddrPortFrom(address.Addr().Unmap(), address.Port()).String() == own {
		return ErrOriginBlocked
	}
	return nil
}

func (d *LocalhostDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := d.Dialer
	dialer.ControlContext = func(_ context.Context, network, address string, _ syscall.RawConn) error {
		if !strings.HasPrefix(network, "tcp") {
			return nil
		}
		target, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return originBlocked(target, d.Own, d.Device)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || !strings.EqualFold(host, "localhost") || !strings.HasPrefix(network, "tcp") {
		return dialer.DialContext(ctx, network, address)
	}
	var failures error
	for _, ip := range []string{"127.0.0.1", "::1"} {
		connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return connection, nil
		}
		failures = errors.Join(failures, err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, failures
}
