package carriertunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/dnscap"
)

// remoteAs reports a fixed public peer address, as a real edge's socket would.
type remoteAs struct {
	net.Conn
	remote net.Addr
}

func (c remoteAs) RemoteAddr() net.Addr { return c.remote }

// A direct tunnel dial reaches the tunnel host at the address it last verified at while DNS is down (the fallback for
// a network without UDP whose resolver broke too); through a proxy the proxy resolves the name and no address is kept.
func TestTunnelDialUsesKeptAddressWhileDNSIsDown(t *testing.T) {
	const edgeIP = "198.51.100.7"
	f := newFixture(t, HandlerConfig{Targets: map[Target]func(context.Context, net.Conn){TargetEdge: echo(nil)}})
	var dnsUp atomic.Bool
	var mu sync.Mutex
	var dialed []string
	previous := tunnelDial
	tunnelDial = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(address)
		mu.Lock()
		dialed = append(dialed, host)
		mu.Unlock()
		if host != edgeIP && !dnsUp.Load() {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsTemporary: true}
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, network, f.server.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		return remoteAs{Conn: conn, remote: &net.TCPAddr{IP: net.ParseIP(edgeIP), Port: 443}}, nil
	}
	t.Cleanup(func() {
		tunnelDial = previous
		dnscap.Verified(testHost, &net.TCPAddr{IP: net.ParseIP("10.0.0.1"), Port: 443})
	}) // a private answer drops the kept entry
	took := func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(dialed, " ")
		dialed = nil
		return out
	}
	u, _ := URL(testHost, TargetEdge)
	dial := func(proxy func(*http.Request) (*url.URL, error)) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c, err := Dial(ctx, DialConfig{URL: u, Proxy: proxy, TLS: &tls.Config{RootCAs: f.roots}})
		if err == nil {
			_ = c.Close()
		}
		return err
	}

	if err := dial(nil); err == nil || took() != testHost {
		t.Fatalf("DNS down and nothing kept must fail at the lookup: %v", err)
	}
	dnsUp.Store(true)
	if err := dial(nil); err != nil {
		t.Fatalf("dial with DNS: %v", err)
	}
	if kept := dnscap.Cached(testHost); kept.String() != edgeIP {
		t.Fatalf("a verified tunnel dial kept %s, want %s", kept, edgeIP)
	}
	took()
	dnsUp.Store(false)
	if err := dial(nil); err != nil {
		t.Fatalf("DNS down with a kept address: %v", err)
	}
	if got := took(); got != edgeIP {
		t.Fatalf("dialed %q, want only the kept address", got)
	}

	// Through a proxy the tunnel dialer is never used: the proxy resolves the name.
	proxyURL, _ := url.Parse(f.proxy.URL)
	if err := dial(http.ProxyURL(proxyURL)); err != nil {
		t.Fatalf("dial through the proxy: %v", err)
	}
	if got := took(); got != "" {
		t.Fatalf("a proxied tunnel dialed %q itself", got)
	}
	failing := func(*http.Request) (*url.URL, error) { return nil, errors.New("pac failed") }
	if err := dial(failing); err == nil || !strings.Contains(err.Error(), "pac failed") || took() != "" {
		t.Fatalf("a failed proxy choice must fail the dial, not go direct: %v", err)
	}
}
