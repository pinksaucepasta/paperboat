package api

import (
	"crypto/tls"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

const (
	defaultRequestTimeout      = 30 * time.Second
	defaultTLSHandshakeTimeout = 5 * time.Second
	tlsHandshakeAttempts       = 3
)

// API objects keep their own credentials and request deadlines, while the
// process owns one bounded connection pool across command steps.
var processHTTPTransport = newProcessHTTPTransport()

// SharedTransport is that pool, for the requests of a command that do not go through Client (sign-in, pairing): a
// command that uses it for all its requests dials once; a new connection costs two or three round trips.
func SharedTransport() http.RoundTripper { return processHTTPTransport }

func defaultHTTPClient() *http.Client { return HTTPClientOver(nil) }

// HTTPClientOver is New's own HTTP client with its connections wrapped by over (nil: as they are).
func HTTPClientOver(over func(http.RoundTripper) http.RoundTripper) *http.Client {
	transport := http.RoundTripper(processHTTPTransport)
	if over != nil {
		transport = over(transport)
	}
	return &http.Client{Timeout: defaultRequestTimeout, Transport: transport}
}

func newProcessHTTPTransport() http.RoundTripper {
	config := httptransport.DevelopmentConfig()
	config.UserAgent = "paperboat/" + buildinfo.Version
	config.CacheDNS = true
	config.TLSHandshakeTimeout = defaultTLSHandshakeTimeout
	transport, err := httptransport.New(config)
	if err != nil {
		panic(err)
	}
	return &tlsHandshakeRetryTransport{base: transport, attempts: tlsHandshakeAttempts}
}

// tlsHandshakeRetryTransport retries only failures that happen before an HTTP
// request is sent. Ambiguous transport failures are returned immediately so
// credential-rotating and other mutation requests are never replayed.
type tlsHandshakeRetryTransport struct {
	base     http.RoundTripper
	attempts int
}

func (t *tlsHandshakeRetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	attempts := t.attempts
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		request, err := requestForAttempt(req, attempt)
		if err != nil {
			return nil, err
		}
		var tlsFailed, wroteHeaders atomic.Bool
		trace := &httptrace.ClientTrace{
			TLSHandshakeDone: func(_ tls.ConnectionState, err error) { tlsFailed.Store(err != nil) },
			WroteHeaders:     func() { wroteHeaders.Store(true) },
		}
		request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
		resp, err := t.base.RoundTrip(request)
		if err == nil || !retryableTransportError(err, tlsFailed.Load(), wroteHeaders.Load()) || attempt == attempts-1 {
			return resp, err
		}
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(time.Duration(attempt+1) * 100 * time.Millisecond):
		}
	}
	panic("unreachable")
}

func requestForAttempt(req *http.Request, attempt int) (*http.Request, error) {
	if attempt == 0 || req.Body == nil {
		return req, nil
	}
	if req.GetBody == nil {
		return nil, errors.New("cannot retry TLS handshake: request body is not replayable")
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	clone := req.Clone(req.Context())
	clone.Body = body
	return clone, nil
}

func retryableTransportError(err error, tlsFailed, wroteHeaders bool) bool {
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		return false
	}
	// The standard transport's TLSHandshakeDone callback proves this timeout
	// preceded HTTP headers. Error text cannot establish mutation replay safety.
	if tlsFailed && !wroteHeaders {
		return true
	}
	// A timeout after the headers were sent is never retried here: the caller's one bound covers it, and
	// retrying would multiply the transport and read attempts against an unreachable server.
	return false
}
