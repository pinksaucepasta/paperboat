package tunnelcert

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	maxDNSResponse       = 1 << 20
	dnsRequestTimeout    = 30 * time.Second
	addressRequestWindow = 5 * time.Second
	dnsRequestTries      = 4
)

type dnsRequestFailure struct {
	classification error
	detail         string
	status         int
	causes         []error
}

func (e *dnsRequestFailure) Error() string {
	message := ErrDNSChallengeUnavailable.Error()
	if e.classification != nil {
		message = e.classification.Error()
	}
	if e.detail != "" {
		message += ": " + e.detail
	}
	return message
}

func (e *dnsRequestFailure) Unwrap() []error {
	causes := make([]error, 0, len(e.causes)+1)
	if e.classification != nil {
		causes = append(causes, e.classification)
	}
	for _, cause := range e.causes {
		if cause != nil {
			causes = append(causes, cause)
		}
	}
	return causes
}

func (e *dnsRequestFailure) DiagnosticStatus() int {
	if e.status >= 400 && e.status <= 599 {
		return e.status
	}
	return 0
}

func dnsFailure(classification error, detail string, status int, causes ...error) error {
	if len(causes) == 0 && status == 0 && detail == "" {
		return classification
	}
	return &dnsRequestFailure{classification: classification, detail: detail, status: status, causes: causes}
}

// callStatus is what one call's requests met. admission is set for address changes: each request takes one from the zone's
// budget and is sent once, because the outcome of a lost answer is unknown. Certificate requests are sent again instead.
type callStatus struct {
	admission AddressAdmission
	mu        sync.Mutex
	err       error
	again     bool
}

type callStatusKey struct{}

func withCallStatus(ctx context.Context, admission AddressAdmission) (context.Context, *callStatus) {
	s := &callStatus{admission: admission}
	return context.WithValue(ctx, callStatusKey{}, s), s
}

func (s *callStatus) met(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// sentAgain is true when a new record was sent a second time after a lost answer: a refusal of the second may mean that the first
// arrived.
func (s *callStatus) sentAgain() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.again
}

func (s *callStatus) cause() error {
	if s == nil {
		return nil // the lock was not taken, so nothing was sent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// limitedTransport carries the requests of a DNS module that takes a client: budget, back-off, time and size.
type limitedTransport struct{ next http.RoundTripper }

func limitedClient(client *http.Client) *http.Client {
	var next http.RoundTripper = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second}
	if client != nil && client.Transport != nil {
		next = client.Transport
	}
	return &http.Client{Transport: limitedTransport{next}, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("the DNS company answered with a redirect")
	}}
}

func (t limitedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	call, _ := request.Context().Value(callStatusKey{}).(*callStatus)
	if call == nil {
		call = &callStatus{}
	}
	if call.admission != nil {
		release, err := call.admission.Acquire(request.Context())
		if err != nil {
			call.met(err)
			return nil, err
		}
		defer release()
		response, err := t.once(request, addressRequestWindow)
		if err == nil && response.StatusCode == http.StatusTooManyRequests {
			call.met(call.admission.Block(request.Context(), response.Header.Get("Retry-After")))
			return response, nil
		}
		call.met(err)
		return response, err
	}
	for attempt := 1; ; attempt++ {
		response, err := t.once(request, dnsRequestTimeout)
		call.met(err)
		retryAfter := ""
		if err == nil {
			if response.StatusCode != http.StatusTooManyRequests && response.StatusCode < 500 {
				return response, nil
			}
			retryAfter = response.Header.Get("Retry-After")
		}
		if attempt == dnsRequestTries || errors.Is(err, errDNSResponse) || waitContext(request.Context(), dnsRetryDelay(attempt, retryAfter)) != nil {
			return response, err
		}
		if request.Method == http.MethodPost && (err != nil || response.StatusCode >= 500) {
			call.mu.Lock()
			call.again = true
			call.mu.Unlock()
		}
	}
}

// errDNSResponse is an answer that arrived and cannot be used; the request is not sent again.
var errDNSResponse = errors.New("the DNS company's answer could not be read")

// once sends the request and reads the whole answer, at most maxDNSResponse.
func (t limitedTransport) once(request *http.Request, limit time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(request.Context(), limit)
	defer cancel()
	attempt := request.Clone(ctx)
	if request.GetBody != nil {
		body, err := request.GetBody()
		if err != nil {
			return nil, err
		}
		attempt.Body = body
	}
	response, err := t.next.RoundTrip(attempt)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, maxDNSResponse+1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(errDNSResponse, readErr, closeErr)
	}
	if len(data) > maxDNSResponse {
		return nil, errDNSResponse
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	return response, nil
}

func dnsRetryDelay(attempt int, retryAfter string) time.Duration {
	if value := parseRetryAfter(retryAfter, time.Now().UTC()); value > 0 && value <= 30*time.Second {
		return value
	}
	delay := 250 * time.Millisecond
	for step := 1; step < attempt; step++ {
		delay *= 2
	}
	if delay > 5*time.Second {
		return 5 * time.Second
	}
	return delay
}

func waitContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
