package main

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	sharedmetrics "github.com/pinksaucepasta/paperboat/shared/metrics"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
)

// The HTTPS carrier tunnel (shared/carriertunnel) is how a machine behind a TLS-inspecting proxy reaches this node's
// carriers: an outer WebSocket on public 443 carries the unchanged pinned mTLS of the edge carrier or the co-located
// relay. The outer leg grants nothing; every byte past it meets the same checks as a direct connection.

// relayTunnelDial bounds the loopback dial and preamble write to the co-located relay.
const relayTunnelDial = 5 * time.Second

// relayTunnelAddress is where the co-located relay takes tunnelled connections; fixed, never from the request.
var relayTunnelAddress = net.JoinHostPort("127.0.0.1", strconv.Itoa(edgeports.RelayTunnel))

type carrierTunnelSpec struct {
	host    string                   // this node's tunnel name (carrierTunnelHost)
	carrier *datacarrier.HTTPService // nil: no to=edge
	relay   string                   // the co-located relay's tunnel listener; relayTunnelAddress outside tests
	metrics *sharedmetrics.Metrics   // may be nil in tests
}

// carrierTunnelHost is this node's tunnel name, the one name the handler answers for.
func carrierTunnelHost(nodeName, runtimeBaseDomain string) (string, error) {
	if net.ParseIP(nodeName) != nil {
		return "", carriertunnel.ErrHost
	}
	label, _, _ := strings.Cut(nodeName, ".")
	return carriertunnel.Host(label, runtimeBaseDomain)
}

// withCarrierTunnel puts the tunnel handler ahead of every route lookup: a request for the tunnel name never reaches
// next, so no tunnel or preview can claim it; any other request goes to next unchanged.
func withCarrierTunnel(spec carrierTunnelSpec, next http.Handler) (http.Handler, error) {
	host := spec.host
	note := func(target, outcome string) {
		if spec.metrics != nil {
			_ = spec.metrics.IncCounter(edgetelemetry.MetricCarrierTunnel, sharedmetrics.Labels{"target": target, "outcome": outcome})
		}
	}
	targets := map[carriertunnel.Target]func(context.Context, net.Conn){}
	if spec.carrier != nil {
		targets[carriertunnel.TargetEdge] = func(ctx context.Context, conn net.Conn) { serveEdgeTunnel(ctx, conn, spec.carrier, note) }
	}
	// Only a relay that shares this node listens on its loopback tunnel port (pbh role "both", edgeports.NodeComponents),
	// and the server advertises a relay tunnel only for such a relay: elsewhere the dial is refused at once.
	relay := spec.relay
	if relay == "" {
		relay = relayTunnelAddress
	}
	targets[carriertunnel.TargetRelay] = func(ctx context.Context, conn net.Conn) { serveRelayTunnel(ctx, conn, relay, note) }
	// The default caps (carriertunnel.DefaultMaxPerAddress, DefaultMaxTotal): generous per address for company NATs.
	tunnel, err := carriertunnel.NewHandler(carriertunnel.HandlerConfig{Host: host, Targets: targets, Refused: func(reason string) { note("none", reason) }})
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !tunnel.Match(r) {
			if strings.EqualFold(strings.TrimSuffix(remoteHost(r.Host), "."), host) {
				http.NotFound(w, r) // the tunnel name serves nothing else
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		// Tunnel bytes never pass the visitor handlers, so no route's usage meter sees them.
		tunnel.ServeHTTP(w, r)
	}), nil
}

// carrierTunnelTLS serves the tunnel name with the platform wildcard alone: it is never a route, so it must not ask
// for an on-demand certificate or take a route's certificate.
func carrierTunnelTLS(host string, wildcard, base *tls.Config) *tls.Config {
	result := base.Clone()
	fallback := result.GetCertificate
	result.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if strings.EqualFold(hello.ServerName, host) {
			return wildcard.GetCertificate(hello)
		}
		return fallback(hello)
	}
	return result
}

// serveEdgeTunnel hands conn to the TCP carrier's own TLS gate and holds the outer request until the carrier closes it.
func serveEdgeTunnel(ctx context.Context, conn net.Conn, carrier *datacarrier.HTTPService, note func(target, outcome string)) {
	watched := &closeWatchConn{Conn: conn, closed: make(chan struct{})}
	if err := carrier.ServeTunnel(watched); err != nil {
		note("edge", "refused")
		edgetelemetry.Log(ctx, sharedtelemetry.SeverityInfo, "carrier_tunnel_refused", sharedtelemetry.OutcomeRejected, "target", "edge", "remote_ip", remoteHost(conn.RemoteAddr().String()))
		return
	}
	note("edge", "opened")
	select {
	case <-watched.closed:
	case <-ctx.Done():
		_ = watched.Close()
	}
}

// serveRelayTunnel splices conn to the co-located relay's loopback tunnel listener, after the preamble that tells the
// relay the outer client's address (its per-address limits and logs then see the real client).
func serveRelayTunnel(ctx context.Context, conn net.Conn, address string, note func(target, outcome string)) {
	refuse := func(step string) {
		note("relay", "unavailable")
		edgetelemetry.Log(ctx, sharedtelemetry.SeverityWarn, "carrier_tunnel_refused", sharedtelemetry.OutcomeFailed, "target", "relay", "step", step, "remote_ip", remoteHost(conn.RemoteAddr().String()))
	}
	client, err := netip.ParseAddrPort(conn.RemoteAddr().String())
	if err != nil {
		refuse("client_address")
		return
	}
	client = netip.AddrPortFrom(client.Addr().Unmap(), client.Port())
	dialCtx, cancel := context.WithTimeout(ctx, relayTunnelDial)
	defer cancel()
	relay, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", address)
	if err != nil {
		refuse("dial")
		return
	}
	defer relay.Close()
	_ = relay.SetWriteDeadline(time.Now().Add(relayTunnelDial))
	if err := carriertunnel.WritePreamble(relay, client); err != nil {
		refuse("preamble")
		return
	}
	_ = relay.SetWriteDeadline(time.Time{})
	note("relay", "opened")
	splice(ctx, conn, relay)
}

// ownRelay carries a machine that asks public 443 for this node's relay (nodemesh.RelayWSSALPN) to it: how a workspace's own
// server, which has no tunnel name, is reached where only 443 gets out. nil on Paperboat's nodes, which have the tunnel.
func ownRelay(selfHosted bool, metrics *sharedmetrics.Metrics) func(context.Context, net.Conn) {
	if !selfHosted {
		return nil
	}
	note := func(target, outcome string) {
		_ = metrics.IncCounter(edgetelemetry.MetricCarrierTunnel, sharedmetrics.Labels{"target": target, "outcome": outcome})
	}
	// Bounded like the carrier tunnel.
	addresses, open := addrlimit.NewInFlight(carriertunnel.DefaultMaxPerAddress), make(chan struct{}, carriertunnel.DefaultMaxTotal)
	return func(ctx context.Context, conn net.Conn) {
		release, ok := addresses.Admit(remoteHost(conn.RemoteAddr().String()), false)
		if !ok {
			note("none", "address_limit")
			return
		}
		defer release()
		select {
		case open <- struct{}{}:
			defer func() { <-open }()
		default:
			note("none", "limit")
			return
		}
		serveRelayTunnel(ctx, conn, relayTunnelAddress, note)
	}
}

// splice copies both ways until both directions end; one side's EOF half-closes the other's write side, so the inner
// TLS close_notify and the reply after it still pass. The context ending closes both.
func splice(ctx context.Context, outer, inner net.Conn) {
	stop := context.AfterFunc(ctx, func() { _ = outer.Close(); _ = inner.Close() })
	defer stop()
	var wg sync.WaitGroup
	copyHalf := func(dst, src net.Conn) {
		defer wg.Done()
		_, err := io.Copy(dst, src)
		if err != nil || closeWrite(dst) != nil {
			// A failed copy or a conn without half-close ends the whole tunnel.
			_ = outer.Close()
			_ = inner.Close()
		}
	}
	wg.Add(2)
	go copyHalf(inner, outer)
	go copyHalf(outer, inner)
	wg.Wait()
}

func closeWrite(c net.Conn) error {
	if half, ok := c.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return errors.ErrUnsupported
}

// closeWatchConn reports when the carrier closes the tunnelled conn, so the outer request ends with it.
type closeWatchConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *closeWatchConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.closed) })
	return err
}

func remoteHost(address string) string {
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return address
}
