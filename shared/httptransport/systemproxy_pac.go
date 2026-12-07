package httptransport

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
)

// PAC resolution follows Tailscale's net/tshttpproxy (BSD-3-Clause, ref/tailscale/net/tshttpproxy/tshttpproxy.go and
// tshttpproxy_windows.go): the OS evaluates the script, a slow answer is bounded, a failure goes direct for a while
// instead of failing the request, and the last good answer is reused when the OS does not answer in time.
// pacTimeout bounds one OS PAC evaluation (a variable for tests).
var pacTimeout = 5 * time.Second

// pacColdTimeout bounds the first evaluation of a setting in this process. A cold WinHTTP WPAD discovery (DHCP,
// then DNS) took over 5 s in a fresh Windows Sandbox, and a short-lived pb command has no earlier answer to fall
// back on: going direct there fails the command on a network that blocks direct traffic. Once the OS has answered
// (its auto-proxy service caches discovery machine-wide), later evaluations are fast and keep the 5 s bound. It
// stays under the sign-in client's 15 s timeout (the API client allows 30 s).
var pacColdTimeout = 10 * time.Second

// pacRetryInterval spaces the retries of a cold WPAD discovery that failed (a variable for tests).
var pacRetryInterval = time.Second

const (
	pacCacheTTL       = 30 * time.Second // like the scutil cache: a PAC change reaches new requests within 30 s
	pacFailureBackoff = 30 * time.Second // a PAC URL that failed is asked again at most twice a minute
	// WPAD is on by default on Windows, so most networks have none: a failed discovery waits 5 minutes before the
	// next one instead of stalling a request every 30 s (Tailscale waits 10 s).
	wpadFailureBackoff = 5 * time.Minute
	pacCacheEntries    = 256
	pacScriptMaxBytes  = 1 << 20
)

// pacEvaluate returns the PAC-style answer ("PROXY host:port; DIRECT") for target, or nil where the OS has no PAC
// engine pb uses (Linux keeps environment variables only, as Tailscale does).
var pacEvaluate func(ctx context.Context, snapshot ProxySnapshot, target *url.URL) (string, error)

type pacEntry struct {
	at    time.Time
	proxy *url.URL
}

var pacState struct {
	sync.Mutex
	generation  uint64
	entries     map[string]pacEntry
	inflight    map[string]chan struct{} // one OS evaluation per host at a time
	failedUntil time.Time
	answered    bool // an evaluation of this generation has finished (answer or error)
}

func pacProxyFunc(snapshot ProxySnapshot) func(*http.Request) (*url.URL, error) {
	return func(request *http.Request) (*url.URL, error) {
		if pacEvaluate == nil || request.URL == nil || request.URL.Hostname() == "" {
			return nil, nil
		}
		host := request.URL.Hostname()
		if loopbackHost(host) { // this computer is never reached through a proxy (pb's local services)
			return nil, nil
		}
		if snapshot.ExcludeSimpleHosts && !strings.Contains(host, ".") && net.ParseIP(host) == nil || bypassed(snapshot.NoProxy, request.URL) {
			return nil, nil
		}
		return resolvePAC(request.Context(), snapshot, request.URL), nil
	}
}

func loopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") || ip != nil && ip.IsLoopback()
}

func bypassed(noProxy string, target *url.URL) bool {
	if noProxy == "" {
		return false
	}
	// A dummy proxy: httpproxy answers nil exactly when NO_PROXY covers the target.
	const dummy = "http://pac.invalid:1"
	value, _ := (&httpproxy.Config{HTTPProxy: dummy, HTTPSProxy: dummy, NoProxy: noProxy}).ProxyFunc()(target)
	return value == nil
}

func resolvePAC(ctx context.Context, snapshot ProxySnapshot, target *url.URL) *url.URL {
	// The script sees only scheme://host[:port]/, as browsers do for https: a WPAD-discovered script must not learn
	// request paths (it can leak them through dnsResolve).
	probe := &url.URL{Scheme: target.Scheme, Host: target.Host, Path: "/"}
	key := probe.Scheme + "://" + probe.Host
	pacState.Lock()
	if pacState.generation != snapshot.Generation || pacState.entries == nil {
		pacState.generation, pacState.entries, pacState.inflight, pacState.failedUntil = snapshot.Generation, map[string]pacEntry{}, map[string]chan struct{}{}, time.Time{}
		pacState.answered = false
	}
	cached, found := pacState.entries[key]
	if found && time.Since(cached.at) < pacCacheTTL || time.Now().Before(pacState.failedUntil) {
		pacState.Unlock()
		return cached.proxy // fresh; or, while backing off, the last good answer for this host, else direct
	}
	done, running := pacState.inflight[key]
	if !running {
		done = make(chan struct{})
		pacState.inflight[key] = done
		// WinHTTP cannot be cancelled: the evaluation runs on its own and a late answer still fills the cache.
		// A cold WPAD discovery may fail fast (ERROR_WINHTTP_AUTODETECTION_FAILED) while DHCP/DNS are still settling:
		// the first evaluation retries within the cold window instead of sending the first command direct.
		retryUntil := time.Time{}
		if !pacState.answered && snapshot.PACURL == "" {
			retryUntil = time.Now().Add(pacColdTimeout - pacTimeout) // the last attempt still fits in the cold wait
		}
		go evaluatePAC(pacEvaluate, 4*pacColdTimeout, retryUntil, pacRetryInterval, wpadResolvable, snapshot, probe, key, done)
	}
	wait := pacTimeout
	if !pacState.answered {
		wait = pacColdTimeout
	}
	pacState.Unlock()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		// A slow OS (WPAD behind filtered DNS) is treated as a failure, so later requests do not each wait again.
		// The slot is released: after the backoff a stuck call does not keep this host from being asked again.
		pacState.Lock()
		if pacState.generation == snapshot.Generation {
			pacState.failedUntil = time.Now().Add(pacBackoff(snapshot))
			if pacState.inflight[key] == done {
				delete(pacState.inflight, key)
			}
		}
		pacState.Unlock()
	case <-ctx.Done(): // the request is gone; the transport reports its own cancellation
	}
	pacState.Lock()
	defer pacState.Unlock()
	if pacState.generation == snapshot.Generation {
		if entry, ok := pacState.entries[key]; ok && time.Since(entry.at) < pacCacheTTL {
			return entry.proxy
		}
	}
	return cached.proxy
}

// wpadResolvable reports whether the WPAD host name resolves on this network (DNS discovery's first step; a
// variable for tests).
var wpadResolvable = func(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupHost(ctx, "wpad")
	return err == nil && len(addresses) > 0
}

func pacBackoff(snapshot ProxySnapshot) time.Duration {
	if snapshot.PACURL == "" {
		return wpadFailureBackoff
	}
	return pacFailureBackoff
}

func evaluatePAC(evaluate func(context.Context, ProxySnapshot, *url.URL) (string, error), limit time.Duration, retryUntil time.Time, interval time.Duration, resolvable func(context.Context) bool, snapshot ProxySnapshot, probe *url.URL, key string, done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	value, err := evaluate(ctx, snapshot, probe)
	// Retry only where a WPAD host answers: a home network without WPAD fails fast once and goes direct at once,
	// instead of every short-lived pb command waiting out the window.
	if err != nil && !retryUntil.IsZero() && resolvable(ctx) {
		for err != nil && ctx.Err() == nil && time.Now().Add(interval).Before(retryUntil) {
			select {
			case <-time.After(interval):
				value, err = evaluate(ctx, snapshot, probe)
			case <-ctx.Done(): // the loop ends; the error is recorded below like any failure
			}
		}
	}
	pacState.Lock()
	defer pacState.Unlock()
	defer close(done)
	if pacState.generation != snapshot.Generation { // the setting changed meanwhile: this answer is for the old one
		return
	}
	if pacState.inflight[key] == done {
		delete(pacState.inflight, key)
	}
	pacState.answered = true
	if err != nil {
		pacState.failedUntil = time.Now().Add(pacBackoff(snapshot))
		return
	}
	if len(pacState.entries) >= pacCacheEntries {
		pacState.entries = map[string]pacEntry{}
	}
	pacState.entries[key] = pacEntry{at: time.Now(), proxy: parsePACAnswer(value)}
	pacState.failedUntil = time.Time{} // the OS answers again: a late success ends the backoff for every host
}

// parsePACAnswer takes the first entry pb can use from a FindProxyForURL answer: DIRECT, or PROXY/HTTP host:port as
// an http proxy. HTTPS and SOCKS entries are skipped (pb dials only http proxies, and its cached TLS dialer assumes
// no TLS to the proxy); an answer with nothing usable goes direct.
func parsePACAnswer(answer string) *url.URL {
	for _, entry := range strings.Split(answer, ";") {
		fields := strings.Fields(entry)
		if len(fields) == 0 {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "DIRECT":
			return nil
		case "PROXY", "HTTP":
			if len(fields) != 2 {
				continue
			}
			host, port, err := net.SplitHostPort(fields[1])
			if err != nil || host == "" || strings.ContainsAny(host, "/@?#") {
				continue
			}
			if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
				continue
			}
			return &url.URL{Scheme: "http", Host: net.JoinHostPort(host, port)}
		}
	}
	return nil
}

// winHTTPAnswer turns WinHTTP's proxy list ("host:port", "http=host:port;https=host:port", separated by ';' or
// whitespace) into a PAC-style answer for target's scheme.
func winHTTPAnswer(list string, scheme string) string {
	entries := []string{}
	for _, item := range strings.FieldsFunc(list, func(r rune) bool { return r == ';' || r == ' ' || r == '\t' }) {
		if prefix, value, ok := strings.Cut(item, "="); ok {
			if !strings.EqualFold(prefix, scheme) {
				continue
			}
			item = value
		}
		if strings.HasPrefix(strings.ToLower(item), "https://") {
			entries = append(entries, "HTTPS "+item[len("https://"):]) // a TLS proxy: skipped by parsePACAnswer
			continue
		}
		entries = append(entries, "PROXY "+strings.TrimPrefix(item, "http://"))
	}
	if len(entries) == 0 {
		return "DIRECT"
	}
	return strings.Join(entries, "; ")
}
