package edgehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/proxyprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// LocalHTTPS is the one rule of an edge that shares port 443 with a server on the same machine: connections for these
// exact names go, still encrypted, to that server's HTTPS proxy. The names come from pbh, not from the server, so they
// are served while the server restarts. The proxy learns the visitor's address from a PROXY protocol header.
type LocalHTTPS struct {
	address string
	names   map[string]bool

	mu      sync.Mutex
	open    map[net.Conn]struct{}
	stopped bool
}

const localHTTPSDialTimeout = 3 * time.Second

// ParseLocalHTTPS reads "ADDRESS NAME...", the proxy's loopback address and the names; "" is no rule.
func ParseLocalHTTPS(value string) (*LocalHTTPS, error) {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return nil, nil
	}
	address, err := netip.ParseAddrPort(fields[0])
	if err != nil || !address.Addr().IsLoopback() || address.Port() == 0 {
		return nil, fmt.Errorf("local HTTPS: %q is not a loopback address with a port", fields[0])
	}
	if len(fields) == 1 {
		return nil, errors.New("local HTTPS: no names")
	}
	l := &LocalHTTPS{address: address.String(), names: map[string]bool{}, open: map[net.Conn]struct{}{}}
	for _, name := range fields[1:] {
		if !validSNIHostname(name) {
			return nil, fmt.Errorf("local HTTPS: %q is not a lowercase host name", name)
		}
		l.names[name] = true
	}
	return l, nil
}

func (l *LocalHTTPS) serves(host string) bool { return l != nil && l.names[host] }

// Dial is how this edge reaches its control plane: a name of this rule is dialed at the proxy itself, not through port 443,
// which this edge opens only after it asked the control plane. Any other address is dialed as it is.
func (l *LocalHTTPS) Dial(ctx context.Context, network, address string) (net.Conn, error) {
	if host, _, err := net.SplitHostPort(address); err == nil && l.serves(host) {
		return (&net.Dialer{Timeout: localHTTPSDialTimeout}).DialContext(ctx, "tcp", l.address)
	}
	return httptransport.DialIPv4First(ctx, network, address)
}

// pass carries visitor, whose ClientHello it replays, until either side ends. It owns visitor, which track counted.
func (l *LocalHTTPS) pass(ctx context.Context, visitor net.Conn) error {
	defer l.untrack(visitor)
	defer visitor.Close()
	client, clientErr := netip.ParseAddrPort(visitor.RemoteAddr().String())
	target, targetErr := netip.ParseAddrPort(visitor.LocalAddr().String())
	if err := errors.Join(clientErr, targetErr); err != nil {
		return fmt.Errorf("local HTTPS: the visitor’s address: %w", err)
	}
	client = netip.AddrPortFrom(client.Addr().Unmap().WithZone(""), client.Port())
	target = netip.AddrPortFrom(target.Addr().Unmap().WithZone(""), target.Port())
	dialer := net.Dialer{Timeout: localHTTPSDialTimeout}
	connection, err := dialer.DialContext(ctx, "tcp", l.address)
	if err != nil {
		return fmt.Errorf("local HTTPS: %w", err)
	}
	proxy := connection.(*net.TCPConn)
	defer proxy.Close()
	if _, err := proxy.Write(proxyprotocol.V2(proxyprotocol.Stream, client, target)); err != nil {
		return fmt.Errorf("local HTTPS: %w", err)
	}
	keepPublicTCPAlive(visitor)
	done := make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(done)
		if _, err := io.Copy(proxy, visitor); err != nil {
			_ = proxy.Close() // the visitor is gone: the other direction ends too
			return
		}
		_ = proxy.CloseWrite()
	}()
	if _, err := io.Copy(visitor, proxy); err == nil {
		_ = visitor.(interface{ CloseWrite() error }).CloseWrite() // inspectClientHello took only such connections
	} else {
		_ = visitor.Close()
	}
	<-done
	return nil
}

// track counts an open connection; false once the edge stopped.
func (l *LocalHTTPS) track(conn net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return false
	}
	l.open[conn] = struct{}{}
	return true
}

func (l *LocalHTTPS) untrack(conn net.Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.open, conn)
}

// drain waits until the listener takes no more connections and the open ones ended, then or at ctx's end cuts what is left.
func (l *LocalHTTPS) drain(ctx context.Context, listenerDone <-chan struct{}) {
	if l == nil {
		return
	}
	defer l.stop()
	select {
	case <-listenerDone:
	case <-ctx.Done():
		return
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		l.mu.Lock()
		open := len(l.open)
		l.mu.Unlock()
		if open == 0 {
			return
		}
		select {
		case <-ctx.Done():
			slog.Warn("local https: connections still open at the end of the restart wait were cut", "reason", "drain_deadline", "open_connections", open)
			return
		case <-ticker.C:
		}
	}
}

// stop closes every open connection and refuses new ones.
func (l *LocalHTTPS) stop() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
	for conn := range l.open {
		_ = conn.Close()
	}
}
