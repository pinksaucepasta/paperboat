package localapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/reattach"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// The daemon keeps a connection to Paperboat open. A pb command that asks the server itself pays for a new one first
// (name lookup, TCP, TLS: two round trips before the request, ~0.35 s at 0.18 s away), so its requests go over the
// daemon's, as every tailscale command goes through tailscaled's LocalAPI. The daemon adds nothing to a request and
// decides nothing: the command's own credential is in it, and the server checks it as before.
const (
	serverRelayPath = "/v1/server"
	// relayServerHeader names the server the command means; a daemon signed in to another one refuses.
	relayServerHeader = "X-Paperboat-Relay-Server"
	// relayedHeader is on every answer the daemon gives: relayAnswered (the server's own answer), relayUnsent (the
	// server got nothing) or relayLost (it may have got the request, no answer came back).
	relayedHeader = "X-Paperboat-Relayed"
	relayAnswered = "answered"
	relayUnsent   = "unsent"
	relayLost     = "lost"

	// relayAfterHeader asks the daemon to take the request and answer at once: it sends it on its own.
	relayAfterHeader = "X-Paperboat-Relay-After"

	relayDialTimeout    = 300 * time.Millisecond
	relayAfterTimeout   = 30 * time.Second
	relayAfterAttempts  = 3
	maxRelayAfterActive = 32
)

type afterCommandKey struct{}

// AfterCommand marks requests whose answer changes nothing for the person waiting: releases, receipts, the last
// progress report. The daemon takes them and sends them itself, again if the server did not answer, so they never hold
// the prompt; without a daemon the command sends them as any other request. Only for requests that may be repeated.
func AfterCommand(ctx context.Context) context.Context {
	return context.WithValue(ctx, afterCommandKey{}, true)
}

// NewServerRelay serves ServerConfig.ServerRelay: it sends requests to server, and only there, over transport.
func NewServerRelay(server string, transport http.RoundTripper) (http.Handler, error) {
	target, err := url.Parse(server)
	if err != nil || target.Host == "" || transport == nil {
		return nil, ErrInvalidConfig
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = target.Scheme, target.Host, ""
			r.Out.Header.Del(relayServerHeader)
		},
		ModifyResponse: func(response *http.Response) error {
			response.Header.Set(relayedHeader, relayAnswered)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, _ error) {
			w.Header().Set(relayedHeader, relayUnsent)
			if sent, ok := r.Context().Value(relaySentKey{}).(*atomic.Bool); !ok || sent.Load() {
				w.Header().Set(relayedHeader, relayLost)
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	origin := relayOrigin(target)
	after := make(chan struct{}, maxRelayAfterActive)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(relayServerHeader) != origin {
			w.Header().Set(relayedHeader, relayUnsent)
			w.WriteHeader(http.StatusMisdirectedRequest)
			return
		}
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{}) // the server's time to answer is the command's to bound
		if r.Header.Get(relayAfterHeader) != "" {
			r.Header.Del(relayAfterHeader)
			relayAfter(w, r, target, transport, after)
			return
		}
		sent := new(atomic.Bool)
		ctx := httptrace.WithClientTrace(context.WithValue(r.Context(), relaySentKey{}, sent), &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
		http.StripPrefix(serverRelayPath, proxy).ServeHTTP(w, r.WithContext(ctx))
	}), nil
}

// relayAfter takes one AfterCommand request, answers, and sends it. With too many already waiting it takes none: the
// command then sends its own.
func relayAfter(w http.ResponseWriter, r *http.Request, target *url.URL, transport http.RoundTripper, active chan struct{}) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBytes+1))
	out := r.Clone(context.WithoutCancel(r.Context()))
	out.RequestURI, out.Host = "", ""
	out.URL.Scheme, out.URL.Host = target.Scheme, target.Host
	out.URL.Path, out.URL.RawPath = strings.TrimPrefix(r.URL.Path, serverRelayPath), strings.TrimPrefix(r.URL.RawPath, serverRelayPath)
	out.Header.Del(relayServerHeader)
	out.Header.Del("Connection")
	free := err == nil && len(body) <= maxJSONBytes
	if free {
		select {
		case active <- struct{}{}:
		default:
			free = false
		}
	}
	if !free {
		w.Header().Set(relayedHeader, relayUnsent)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	go func() {
		defer safego.Report()
		defer func() { <-active }()
		ctx, cancel := context.WithTimeout(out.Context(), relayAfterTimeout)
		defer cancel()
		for attempt := 1; ; attempt++ {
			request := out.Clone(ctx)
			request.Body, request.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
			response, err := transport.RoundTrip(request)
			status := 0
			if err == nil {
				status = response.StatusCode
				_ = response.Body.Close()
				if status < 500 {
					if status >= 400 {
						diagnosticlog.TryWarn("request after a command refused", "status", status)
					}
					return
				}
			}
			if attempt == relayAfterAttempts || reattach.Wait(ctx, time.Duration(attempt)*time.Second) != nil {
				diagnosticlog.TryWarn("request after a command not answered", "status", status, "attempts", attempt)
				return
			}
		}
	}()
	w.Header().Set(relayedHeader, relayAnswered)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = io.WriteString(w, `{"data":{}}`)
}

type relaySentKey struct{}

func relayOrigin(u *url.URL) string { return strings.ToLower(u.Scheme + "://" + u.Host) }

// ServerRelayTransport sends a command's server requests through the daemon at socketPath, and through direct whenever
// the daemon is not there, serves another server or could not send it. A request the server may have received is
// repeated only when it changes nothing (GET, HEAD), so no request is ever made twice. The sign-in it carries goes to no
// listener of another account.
func ServerRelayTransport(socketPath string, direct http.RoundTripper) http.RoundTripper {
	return newServerRelay(direct, func(ctx context.Context) (net.Conn, error) { return dialTrusted(ctx, socketPath, relayDialTimeout) })
}

func newServerRelay(direct http.RoundTripper, dial func(context.Context) (net.Conn, error)) *serverRelay {
	return &serverRelay{direct: direct, local: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			connection, err := dial(ctx)
			if err != nil {
				return nil, relayDialError{err}
			}
			return connection, nil
		},
		DisableCompression: true, MaxIdleConnsPerHost: 8, IdleConnTimeout: 2 * time.Second,
	}}
}

type serverRelay struct {
	direct http.RoundTripper
	local  *http.Transport
	absent atomic.Bool // the daemon did not take a request: this command asks it no more
}

type relayDialError struct{ error }

// relayContext is a context without its values.
type relayContext struct{ context.Context }

func (relayContext) Value(any) any { return nil }

var errRelayLost = errors.New("the connection to Paperboat ended before it answered")

func (t *serverRelay) RoundTrip(request *http.Request) (*http.Response, error) {
	hasBody := request.Body != nil && request.Body != http.NoBody
	// A proxy set in this shell is the caller's choice of route; the daemon does not see it.
	proxy, _ := http.ProxyFromEnvironment(request)
	if proxy != nil || t.absent.Load() || request.ContentLength < 0 || request.ContentLength > maxJSONBytes || hasBody && request.GetBody == nil {
		return t.direct.RoundTrip(request)
	}
	// The caller's connection trace is about the server: a write to the daemon is not one to the server.
	local := request.Clone(relayContext{request.Context()})
	local.URL.Scheme, local.URL.Host, local.Host = "http", "paperboat.local", ""
	local.URL.Path = serverRelayPath + request.URL.Path
	if request.URL.RawPath != "" {
		local.URL.RawPath = serverRelayPath + request.URL.RawPath
	}
	local.Header.Set(relayServerHeader, relayOrigin(request.URL))
	if local.Header.Get("User-Agent") == "" {
		local.Header["User-Agent"] = []string{""} // not Go's default: the daemon's transport names this build
	}
	if request.Context().Value(afterCommandKey{}) != nil {
		local.Header.Set(relayAfterHeader, "1")
	}
	if hasBody {
		body, err := request.GetBody()
		if err != nil {
			return nil, err
		}
		local.Body = body
	}
	response, err := t.local.RoundTrip(local)
	outcome := relayLost // a daemon that ended mid-request may have sent it
	if err == nil {
		outcome = response.Header.Get(relayedHeader)
	} else if errors.As(err, new(relayDialError)) {
		outcome = relayUnsent
	}
	if outcome == relayAnswered {
		response.Header.Del(relayedHeader)
		response.Request = request
		return response, nil
	}
	if response != nil {
		_, _ = io.CopyN(io.Discard, response.Body, 4<<10)
		_ = response.Body.Close()
	}
	if ctxErr := request.Context().Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if outcome == relayLost && request.Method != http.MethodGet && request.Method != http.MethodHead {
		if trace := httptrace.ContextClientTrace(request.Context()); trace != nil && trace.WroteRequest != nil {
			trace.WroteRequest(httptrace.WroteRequestInfo{}) // so the caller calls it lost, not unreachable
		}
		return nil, errRelayLost
	}
	t.absent.Store(true)
	return t.direct.RoundTrip(request)
}
