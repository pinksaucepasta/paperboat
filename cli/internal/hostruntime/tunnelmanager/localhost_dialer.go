package tunnelmanager

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"syscall"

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
}

// ErrOriginBlocked is a target no tunnel opens.
var ErrOriginBlocked = errors.New("tunnels never open this address (cloud metadata, link-local, multicast, reserved, or Paperboat's own port)")

func originBlocked(address netip.AddrPort, own string) error {
	if lanaddr.TunnelBlocked(address.Addr()) || netip.AddrPortFrom(address.Addr().Unmap(), address.Port()).String() == own {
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
		return originBlocked(target, d.Own)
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
