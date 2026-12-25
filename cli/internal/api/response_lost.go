package api

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

// ResponseLostError is a mutation whose request reached the network but whose response did not
// arrive. The server may have applied it, so the caller must check the state before retrying.
type ResponseLostError struct {
	Method, Path string
	Err          error
}

func (e *ResponseLostError) Error() string {
	return "call " + e.Method + " " + e.Path + ": request sent, response lost: " + e.Err.Error()
}
func (e *ResponseLostError) Unwrap() error { return e.Err }

// readRetryAttempts bounds how often an idempotent read is sent after a transport failure.
const readRetryAttempts = 3

const readRetryBase = 250 * time.Millisecond

// send performs one request. A read (GET, HEAD) whose response was lost after it was written is sent
// again up to readRetryAttempts times with jittered backoff inside ctx; a mutation is sent once, and a transport
// failure after its request was written is a ResponseLostError.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		// Failures before the request is written (dial, TLS) are retried once by the transport
		// (tlsHandshakeRetryTransport); this layer retries only a read whose response was lost, so the two
		// never multiply against an unreachable server (audit A3).
		var resp *http.Response
		var err error
		for attempt := 0; attempt < readRetryAttempts; attempt++ {
			if attempt > 0 && !sleepContext(req.Context(), readRetryDelay(attempt)) {
				return nil, errors.Join(err, req.Context().Err())
			}
			var written atomic.Bool
			trace := &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { written.Store(true) }}
			resp, err = c.sendReconnectRequest(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
			if err == nil || err == ErrRedirected || req.Context().Err() != nil || !written.Load() || isTimeout(err) {
				return resp, err
			}
		}
		return nil, err
	}
	var written atomic.Bool
	trace := &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { written.Store(true) }}
	resp, err := c.sendReconnectRequest(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err != nil && err != ErrRedirected && written.Load() && req.Context().Err() == nil {
		return nil, &ResponseLostError{Method: req.Method, Path: req.URL.Path, Err: err}
	}
	return resp, err
}

// isTimeout: a server that accepts and never answers is given up on after one http.Client.Timeout.
func isTimeout(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

func readRetryDelay(attempt int) time.Duration {
	base := readRetryBase << (attempt - 1)
	return base + rand.N(base/2)
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *Client) sendReconnectRequest(req *http.Request) (*http.Response, error) {
	end := diagnostics.ReconnectStep(req.Context(), "server_request."+req.Method)
	// The credentials of this request are for this server: a redirect is refused, never followed with them.
	client := *c.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return ErrRedirected }
	response, err := client.Do(req)
	if errors.Is(err, ErrRedirected) {
		err = ErrRedirected
	}
	diagnosticErr := err
	if diagnosticErr == nil && response != nil && response.StatusCode >= 400 {
		diagnosticErr = errorreport.HTTPStatusFailure(response)
	}
	end(diagnosticErr)
	return response, err
}
