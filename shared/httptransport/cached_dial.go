package httptransport

import (
	"context"
	"crypto/tls"
	"net"
	"net/http/httptrace"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/dnscap"
)

// cachedDialTLS dials the address the host last verified at and looks its name up only when there is none or it fails.
func cachedDialTLS(dial func(context.Context, string, string) (net.Conn, error), config Config) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		wait := dnscap.KeptDialWait
		if deadline, ok := ctx.Deadline(); ok {
			wait = min(wait, time.Until(deadline)/2) // a short budget still reaches the lookup (as quicdial's race)
		}
		if kept := dnscap.Cached(host); kept.IsValid() && wait > 0 {
			conn, err := verifiedDial(ctx, dial, config, network, net.JoinHostPort(kept.String(), port), host, wait)
			if err == nil {
				dnscap.Refresh(host, func(ctx context.Context) {
					if conn, err := verifiedDial(ctx, dial, config, network, address, host, 0); err == nil {
						_ = conn.Close()
					}
				})
			}
			if err == nil || ctx.Err() != nil {
				return conn, err
			}
		}
		return verifiedDial(ctx, dial, config, network, address, host, 0)
	}
}

// CachedDialTLS is cachedDialTLS for a direct connection that does not go through Transport: the edge carrier's
// HTTP/2 leg, which must reach the edge while DNS is down as the HTTP/3 leg does (shared/quicdial).
func CachedDialTLS(dial func(context.Context, string, string) (net.Conn, error), tlsConfig *tls.Config) func(context.Context, string, string) (net.Conn, error) {
	return cachedDialTLS(dial, Config{TLSConfig: tlsConfig, TLSHandshakeTimeout: DevelopmentConfig().TLSHandshakeTimeout})
}

// verifiedDial dials address, limited to wait (0: none) each for TCP and TLS, and keeps where a looked-up name verified.
func verifiedDial(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), config Config, network, address, host string, wait time.Duration) (net.Conn, error) {
	dialCtx, handshakeWait := ctx, config.TLSHandshakeTimeout
	if wait > 0 {
		bounded, cancel := context.WithTimeout(ctx, wait)
		defer cancel()
		dialCtx, handshakeWait = bounded, min(handshakeWait, wait)
	}
	raw, err := dial(dialCtx, network, address)
	if err != nil {
		return nil, err
	}
	tlsConfig := config.TLSConfig.Clone()
	if tlsConfig.ServerName == "" {
		tlsConfig.ServerName = host
	}
	if config.ForceAttemptHTTP2 && len(tlsConfig.NextProtos) == 0 {
		tlsConfig.NextProtos = []string{"h2", "http/1.1"}
	}
	conn := tls.Client(raw, tlsConfig)
	handshakeCtx, cancelHandshake := context.WithTimeout(dialCtx, handshakeWait) // TCP and TLS together stay within wait
	defer cancelHandshake()
	if err := conn.HandshakeContext(handshakeCtx); err != nil {
		_ = raw.Close()
		if trace := httptrace.ContextClientTrace(ctx); wait == 0 && trace != nil && trace.TLSHandshakeDone != nil {
			trace.TLSHandshakeDone(tls.ConnectionState{}, err) // net/http calls it itself after a handshake that worked; a kept address that failed is not this request's failure
		}
		return nil, err
	}
	if wait == 0 && len(conn.ConnectionState().VerifiedChains) > 0 && tlsConfig.ServerName == host {
		dnscap.Verified(host, raw.RemoteAddr())
	}
	return conn, nil
}
