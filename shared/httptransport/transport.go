// Package httptransport owns common HTTPS and WSS connection policy.
package httptransport

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/capver"
	"github.com/pinksaucepasta/paperboat/shared/dnscap"
	"golang.org/x/net/http/httpproxy"
)

type ProxyFailure uint8

const (
	ProxyInvalid ProxyFailure = iota + 1
	ProxyAuthenticationRequired
	// ProxyUnreachable is a configured proxy that refused or never answered the connection.
	ProxyUnreachable
)

type ProxyError struct {
	Failure ProxyFailure
	Cause   error
}

func (e *ProxyError) Error() string {
	if e == nil {
		return "HTTP proxy failure"
	}
	switch e.Failure {
	case ProxyInvalid:
		return "HTTP proxy configuration is invalid"
	case ProxyAuthenticationRequired:
		return "HTTP proxy authentication is required"
	case ProxyUnreachable:
		return "the configured HTTP proxy is unreachable"
	default:
		return "HTTP proxy failure"
	}
}
func (e *ProxyError) Unwrap() error { return e.Cause }

type ProxySnapshot struct {
	HTTPProxy          string
	HTTPSProxy         string
	NoProxy            string
	ExcludeSimpleHosts bool
	PACOnly            bool
	// PACURL is the proxy auto-config script the OS points at (not one served from this computer); AutoDetect asks
	// the OS to discover one (WPAD, Windows only). Either one makes requests resolve their proxy per host through
	// the OS PAC engine where pb has one (systemproxy_pac.go); elsewhere they go direct.
	PACURL     string
	AutoDetect bool
	Generation uint64
}

type ProxySource interface {
	Snapshot(context.Context) (ProxySnapshot, error)
}

type Config struct {
	TLSConfig   *tls.Config
	ProxySource ProxySource
	DialContext func(context.Context, string, string) (net.Conn, error)
	// Resolver looks up host names for the default dialer; nil is the system resolver.
	Resolver          *net.Resolver
	DialTLSContext    func(context.Context, string, string) (net.Conn, error)
	ForceAttemptHTTP2 bool
	// DialTimeout bounds the DNS lookup and the TCP connect together, as in Go's DefaultTransport (30 s): a
	// resolver retries a lost query after 5 s, so a shorter bound turns one dropped packet into a failure.
	// Each request's own deadline still bounds the command. TLSHandshakeTimeout is Go's default (10 s) for the
	// same reason: one lost handshake packet costs a retransmission of a second or more.
	DialTimeout            time.Duration
	KeepAlive              time.Duration
	TLSHandshakeTimeout    time.Duration
	ResponseHeaderTimeout  time.Duration
	ExpectContinueTimeout  time.Duration
	IdleConnTimeout        time.Duration
	MaxIdleConns           int
	MaxConnsPerHost        int
	MaxIdleConnsPerHost    int
	MaxResponseHeaderBytes int64
	// HealthCheckInterval is how long an HTTP/2 connection may stay silent before it is pinged, and
	// HealthCheckTimeout how long the ping may go unanswered before the connection is closed. A
	// connection that stalled during an outage is then replaced instead of carrying every request
	// until its TCP retransmission timer gives up minutes later.
	HealthCheckInterval time.Duration
	HealthCheckTimeout  time.Duration
	// CacheDNS keeps the verified address of each directly dialed https host (shared/dnscap): the control plane's clients.
	CacheDNS bool
	// UserAgent is sent on a request that has none, so the server's request log counts every machine process's
	// calls under the build's own agent instead of Go's default (PR-03: the worker's calls were unattributable).
	UserAgent string
}

func DevelopmentConfig() Config {
	return Config{ProxySource: DefaultProxySource(), ForceAttemptHTTP2: true, DialTimeout: 30 * time.Second, KeepAlive: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, ExpectContinueTimeout: time.Second, IdleConnTimeout: 90 * time.Second, MaxIdleConns: 32, MaxConnsPerHost: 16, MaxIdleConnsPerHost: 8, MaxResponseHeaderBytes: 32 << 10, HealthCheckInterval: 15 * time.Second, HealthCheckTimeout: 5 * time.Second}
}

// Default returns an independently owned transport with development policy.
func Default() *Transport {
	return &Transport{config: DevelopmentConfig()}
}

type Transport struct {
	config Config
	mu     sync.Mutex
	key    string
	base   *http.Transport
	// longPoll is base without the response-header timeout, for requests marked with LongPoll.
	longPoll *http.Transport
}

type longPollKey struct{}

// LongPoll marks a request the server deliberately holds open (the machine-events wait holds up
// to 30 s). It skips the response-header timeout, which is no longer than that hold and would end
// every wait just before its answer; the request's own deadline bounds it instead.
func LongPoll(ctx context.Context) context.Context {
	return context.WithValue(ctx, longPollKey{}, true)
}

func New(config Config) (*Transport, error) {
	if config.TLSConfig == nil {
		config.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if config.ProxySource == nil {
		config.ProxySource = EnvironmentProxySource{}
	}
	if config.DialTimeout <= 0 || config.KeepAlive <= 0 || config.TLSHandshakeTimeout <= 0 || config.ResponseHeaderTimeout <= 0 || config.ExpectContinueTimeout <= 0 || config.IdleConnTimeout <= 0 || config.MaxIdleConns < 1 || config.MaxConnsPerHost < 1 || config.MaxIdleConnsPerHost < 1 || config.MaxIdleConnsPerHost > config.MaxConnsPerHost || config.MaxIdleConnsPerHost > config.MaxIdleConns || config.MaxResponseHeaderBytes < 1024 || config.MaxResponseHeaderBytes > 1<<20 || config.HealthCheckInterval <= 0 || config.HealthCheckTimeout <= 0 {
		return nil, errors.New("invalid HTTP transport configuration")
	}
	return &Transport{config: config}, nil
}

func (t *Transport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || request == nil {
		return nil, errors.New("invalid HTTP transport request")
	}
	if t.config.UserAgent != "" && request.Header.Get("User-Agent") == "" || request.Header.Get(capver.Header) == "" {
		request = request.Clone(request.Context()) // a RoundTripper must not modify the caller's request
		if t.config.UserAgent != "" && request.Header.Get("User-Agent") == "" {
			request.Header.Set("User-Agent", t.config.UserAgent)
		}
		if request.Header.Get(capver.Header) == "" {
			request.Header.Set(capver.Header, strconv.Itoa(capver.Version))
		}
	}
	snapshot, err := t.config.ProxySource.Snapshot(request.Context())
	if err != nil {
		return nil, err
	}
	base, longPoll, err := t.transport(snapshot)
	if err != nil {
		return nil, err
	}
	if marked, _ := request.Context().Value(longPollKey{}).(bool); marked {
		if _, bounded := request.Context().Deadline(); !bounded {
			return nil, errors.New("a long-poll request needs a deadline")
		}
		base = longPoll
	}
	response, err := base.RoundTrip(request)
	if err != nil && connectionNotMade(err) && replayable(request) && request.Context().Err() == nil {
		// Nothing reached the server, so a replayable request is tried once more: a lost DNS answer or a
		// refused connect during a restart must not fail a command on a working network.
		retry := request.Clone(request.Context())
		if request.GetBody != nil {
			if retry.Body, err = request.GetBody(); err != nil {
				return nil, err
			}
		}
		response, err = base.RoundTrip(retry)
	}
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "proxyconnect" { // Go's name for a failed connection to the proxy itself
			return nil, &ProxyError{Failure: ProxyUnreachable, Cause: err}
		}
		return nil, err
	}
	if response.StatusCode == http.StatusProxyAuthRequired {
		_, drainErr := io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		closeErr := response.Body.Close()
		return nil, &ProxyError{Failure: ProxyAuthenticationRequired, Cause: errors.Join(drainErr, closeErr)}
	}
	return response, nil
}

// connectionNotMade is a failure before any byte of the request was sent: the name lookup or the TCP connect.
func connectionNotMade(err error) bool {
	var dns *net.DNSError
	var op *net.OpError
	return errors.As(err, &dns) || errors.As(err, &op) && op.Op == "dial"
}

// replayable follows net/http: an idempotent method or an Idempotency-Key, and a body that can be read again.
func replayable(request *http.Request) bool {
	switch request.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
	default:
		if request.Header.Get("Idempotency-Key") == "" && request.Header.Get("X-Idempotency-Key") == "" {
			return false
		}
	}
	return request.Body == nil || request.Body == http.NoBody || request.GetBody != nil
}

func (t *Transport) transport(snapshot ProxySnapshot) (*http.Transport, *http.Transport, error) {
	proxy, key, err := proxyFunction(snapshot)
	if err != nil {
		return nil, nil, err
	}
	t.mu.Lock()
	if t.base != nil && t.key == key {
		base, longPoll := t.base, t.longPoll
		t.mu.Unlock()
		return base, longPoll, nil
	}
	dialContext := t.config.DialContext
	if dialContext == nil {
		timeout, keepAlive, template := t.config.DialTimeout, t.config.KeepAlive, t.config.Resolver
		dialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			// A resolver of its own per dial: Go's resolver joins a lookup of the same name already in flight, so after
			// an outage every new request waited for a query sent while the network was down (its 5 s timeout) instead
			// of asking again. Tailscale's control client does not go through that path either (net/dnscache).
			resolver := dnscap.New()
			if template != nil {
				resolver = &net.Resolver{PreferGo: template.PreferGo, StrictErrors: template.StrictErrors, Dial: template.Dial}
			}
			return (&net.Dialer{Timeout: timeout, KeepAlive: keepAlive, Resolver: resolver}).DialContext(ctx, network, address)
		}
	}
	dialTLS := t.config.DialTLSContext
	// Only with no https proxy: net/http dials an https proxy itself through DialTLSContext. WPAD auto-detect (on by
	// default on Windows) keeps the cache: a PAC answer is only ever an http proxy (parsePACAnswer), dialed through
	// DialContext.
	if t.config.CacheDNS && dialTLS == nil && t.config.TLSConfig != nil && t.config.Resolver == nil && snapshot.HTTPProxy == "" && snapshot.HTTPSProxy == "" && !snapshot.PACOnly {
		dialTLS = cachedDialTLS(dialContext, t.config)
	}
	base := &http.Transport{Proxy: proxy, DialContext: dialContext, DialTLSContext: dialTLS, ForceAttemptHTTP2: t.config.ForceAttemptHTTP2, TLSClientConfig: t.config.TLSConfig.Clone(), TLSHandshakeTimeout: t.config.TLSHandshakeTimeout, ResponseHeaderTimeout: t.config.ResponseHeaderTimeout, ExpectContinueTimeout: t.config.ExpectContinueTimeout, IdleConnTimeout: t.config.IdleConnTimeout, MaxIdleConns: t.config.MaxIdleConns, MaxConnsPerHost: t.config.MaxConnsPerHost, MaxIdleConnsPerHost: t.config.MaxIdleConnsPerHost, MaxResponseHeaderBytes: t.config.MaxResponseHeaderBytes,
		HTTP2: &http.HTTP2Config{SendPingTimeout: t.config.HealthCheckInterval, PingTimeout: t.config.HealthCheckTimeout},
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
			if response.StatusCode == http.StatusProxyAuthRequired {
				return &ProxyError{Failure: ProxyAuthenticationRequired}
			}
			return nil
		},
	}
	longPoll := base.Clone()
	longPoll.ResponseHeaderTimeout = 0
	previous, previousLongPoll := t.base, t.longPoll
	t.base, t.longPoll, t.key = base, longPoll, key
	t.mu.Unlock()
	if previous != nil {
		previous.CloseIdleConnections()
		previousLongPoll.CloseIdleConnections()
	}
	return base, longPoll, nil
}

func (t *Transport) CloseIdleConnections() {
	if t == nil {
		return
	}
	t.mu.Lock()
	base, longPoll := t.base, t.longPoll
	t.mu.Unlock()
	if base != nil {
		base.CloseIdleConnections()
		longPoll.CloseIdleConnections()
	}
}

func proxyFunction(snapshot ProxySnapshot) (func(*http.Request) (*url.URL, error), string, error) {
	if (snapshot.PACOnly || snapshot.AutoDetect) && snapshot.HTTPProxy == "" && snapshot.HTTPSProxy == "" {
		// The OS runs the PAC script (WinHTTP on Windows, CFNetwork on macOS), as Tailscale's tshttpproxy does on
		// Windows. Without a PAC engine, or when it fails, the request goes direct, as Tailscale does.
		return pacProxyFunc(snapshot), fmt.Sprintf("%d\x00pac\x00%s\x00%t", snapshot.Generation, snapshot.NoProxy, snapshot.ExcludeSimpleHosts), nil
	}
	for _, raw := range []string{snapshot.HTTPProxy, snapshot.HTTPSProxy} {
		if raw == "" {
			continue
		}
		parsed, err := url.Parse(raw)
		if err != nil {
			return nil, "", &ProxyError{Failure: ProxyInvalid, Cause: err}
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, "", &ProxyError{Failure: ProxyInvalid}
		}
	}
	config := &httpproxy.Config{HTTPProxy: snapshot.HTTPProxy, HTTPSProxy: snapshot.HTTPSProxy, NoProxy: snapshot.NoProxy}
	selectProxy := config.ProxyFunc()
	proxy := func(request *http.Request) (*url.URL, error) {
		if snapshot.ExcludeSimpleHosts {
			host := request.URL.Hostname()
			if host != "" && !strings.Contains(host, ".") && net.ParseIP(host) == nil {
				return nil, nil
			}
		}
		value, err := selectProxy(request.URL)
		if err != nil {
			return nil, &ProxyError{Failure: ProxyInvalid, Cause: err}
		}
		return value, nil
	}
	key := fmt.Sprintf("%d\x00%s\x00%s\x00%s\x00%t", snapshot.Generation, snapshot.HTTPProxy, snapshot.HTTPSProxy, snapshot.NoProxy, snapshot.ExcludeSimpleHosts)
	return proxy, key, nil
}

func ResolveProxy(ctx context.Context, source ProxySource, target *url.URL) (ProxySnapshot, *url.URL, error) {
	if source == nil || target == nil || target.Hostname() == "" {
		return ProxySnapshot{}, nil, errors.New("invalid HTTP proxy resolution")
	}
	snapshot, err := source.Snapshot(ctx)
	if err != nil {
		return ProxySnapshot{}, nil, err
	}
	proxy, _, err := proxyFunction(snapshot)
	if err != nil {
		return ProxySnapshot{}, nil, err
	}
	request := &http.Request{URL: target}
	value, err := proxy(request)
	return snapshot, value, err
}

// ProxyFunc is source's proxy choice as an http.Transport Proxy function, for a connection that cannot go through
// Transport (the relay's WebSocket fallback, crash reports): the same administrator > environment > OS order and PAC.
func ProxyFunc(source ProxySource) func(*http.Request) (*url.URL, error) {
	return func(request *http.Request) (*url.URL, error) {
		if request.URL != nil && loopbackHost(request.URL.Hostname()) {
			return nil, nil // local services: never a proxy, and never an error from a malformed proxy setting
		}
		snapshot, err := source.Snapshot(request.Context())
		if err != nil {
			return nil, err
		}
		proxy, _, err := proxyFunction(snapshot)
		if err != nil {
			return nil, err
		}
		return proxy(request)
	}
}

// UseForDefaultTransport makes net/http's DefaultTransport, used by every client without a transport of its own
// (sign-in, update checks, bucket downloads), choose its proxy like Transport: administrator, environment, then the
// OS proxy including PAC. Loopback targets stay direct. Call it once at process start, before any request.
func UseForDefaultTransport() {
	//paperboat:allow-source-policy default-http owner=httptransport reason=sets-the-standard-transport-proxy-once-at-start
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		transport.Proxy = ProxyFunc(DefaultProxySource())
	}
}

type EnvironmentProxySource struct{ LookupEnv func(string) (string, bool) }

type AdministratorProxySource struct{ LookupEnv func(string) (string, bool) }

type PriorityProxySource struct {
	Administrator ProxySource
	Environment   ProxySource
	System        ProxySource
}

func DefaultProxySource() ProxySource {
	return PriorityProxySource{Administrator: AdministratorProxySource{}, Environment: EnvironmentProxySource{}, System: NativeSystemProxySource{}}
}

func (s PriorityProxySource) Snapshot(ctx context.Context) (ProxySnapshot, error) {
	administrator := ProxySnapshot{}
	var err error
	if s.Administrator != nil {
		administrator, err = s.Administrator.Snapshot(ctx)
		if err != nil {
			return ProxySnapshot{}, err
		}
		if administrator.HTTPProxy != "" || administrator.HTTPSProxy != "" || administrator.PACOnly {
			return administrator, nil
		}
	}
	environment := ProxySnapshot{}
	if s.Environment != nil {
		environment, err = s.Environment.Snapshot(ctx)
		if err != nil {
			return ProxySnapshot{}, err
		}
		if proxyConfigured(environment) {
			return environment, nil
		}
	}
	if s.System == nil {
		return environment, nil
	}
	system, err := s.System.Snapshot(ctx)
	if err != nil {
		return ProxySnapshot{}, err
	}
	if environment.NoProxy != "" {
		system.NoProxy = appendNoProxy(system.NoProxy, environment.NoProxy)
	}
	if administrator.NoProxy != "" {
		system.NoProxy = appendNoProxy(system.NoProxy, administrator.NoProxy)
	}
	return system, nil
}

func proxyConfigured(snapshot ProxySnapshot) bool {
	return snapshot.HTTPProxy != "" || snapshot.HTTPSProxy != "" || snapshot.PACOnly
}

func appendNoProxy(current, added string) string {
	if current == "" {
		return added
	}
	if added == "" {
		return current
	}
	return current + "," + added
}

func (s EnvironmentProxySource) Snapshot(context.Context) (ProxySnapshot, error) {
	lookup := s.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	first := func(names ...string) string {
		for _, name := range names {
			if value, ok := lookup(name); ok && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
		return ""
	}
	return ProxySnapshot{HTTPProxy: first("HTTP_PROXY", "http_proxy"), HTTPSProxy: first("HTTPS_PROXY", "https_proxy"), NoProxy: first("NO_PROXY", "no_proxy")}, nil
}

func (s AdministratorProxySource) Snapshot(context.Context) (ProxySnapshot, error) {
	lookup := s.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	value := func(name string) string {
		result, _ := lookup(name)
		return strings.TrimSpace(result)
	}
	return ProxySnapshot{
		HTTPProxy:  value("PAPERBOAT_HTTP_PROXY"),
		HTTPSProxy: value("PAPERBOAT_HTTPS_PROXY"),
		NoProxy:    value("PAPERBOAT_NO_PROXY"),
	}, nil
}

type StaticProxySource struct{ Value ProxySnapshot }

func (s StaticProxySource) Snapshot(context.Context) (ProxySnapshot, error) { return s.Value, nil }

// ValidateProxySnapshot rejects proxy policy that cannot be used safely before
// a service begins accepting work.
func ValidateProxySnapshot(snapshot ProxySnapshot) error {
	_, _, err := proxyFunction(snapshot)
	return err
}

var _ http.RoundTripper = (*Transport)(nil)
