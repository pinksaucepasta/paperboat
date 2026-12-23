package leasedispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	wire "github.com/pinksaucepasta/paperboat/shared/leasedispatch"
)

type testRouteResolver struct {
	route MachineRoute
	err   error
	calls int
}

type dispatchRoundTripFunc func(*http.Request) (*http.Response, error)

func (f dispatchRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type failingDispatchBody struct{ err error }

func (r failingDispatchBody) Read([]byte) (int, error) { return 0, r.err }

type dispatchResponseBody struct {
	reader   io.Reader
	closeErr error
}

func (r dispatchResponseBody) Read(raw []byte) (int, error) { return r.reader.Read(raw) }
func (r dispatchResponseBody) Close() error                 { return r.closeErr }

func (r *testRouteResolver) ResolveLeaseDispatchRoute(context.Context, string, string) (MachineRoute, error) {
	r.calls++
	return r.route, r.err
}

func testDispatchRequest() tunnellease.DispatchRequest {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	request := tunnellease.DispatchRequest{Request: wire.Request{
		Schema: tunnellease.Schema, Kind: tunnellease.LeaseDispatchKind,
		TunnelID: "prv_1", OperationID: "operation_1", AccountID: "acct_1", ActorID: "user_1",
		OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground",
		Target: tunnellease.Target{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public",
		Endpoint: "https://abc.tunnel.example.test", LeaseDeadline: now.Add(time.Hour),
		LeaseETag: tunnelapi.ETag(tunnellease.Kind, "prv_1", 1), State: "allocating",
		AllocationState: "pending", EdgeState: "pending", OriginState: "unknown",
		CreatedAt: now, LastRenewedAt: now, ExpectedGeneration: 1,
		IdempotencyKey: "create_1", RequestID: "req_1", CorrelationID: "cor_1",
	}}
	hash, err := request.ComputeRequestHash()
	if err != nil {
		panic(err)
	}
	request.RequestHash = hash
	return request
}

func TestDecodeOutcomeRejectsOversizedWhitespace(t *testing.T) {
	request := testDispatchRequest()
	body, err := json.Marshal(tunnellease.DispatchOutcome{
		Schema: tunnellease.Schema, Kind: tunnellease.LeaseDispatchKind,
		TunnelID: request.TunnelID, OperationID: request.OperationID,
		State: "accepted", Generation: request.ExpectedGeneration,
	})
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, []byte(strings.Repeat(" ", maxResponse))...)
	_, err = decodeOutcome(strings.NewReader(string(body)), request, 200)
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Code != "remote_invalid_response" || !dispatchErr.Uncertain || !dispatchErr.Retryable {
		t.Fatalf("error = %v, want bounded invalid response", err)
	}
}

func TestDecodeOutcomeRejectsDuplicateOperationID(t *testing.T) {
	request := testDispatchRequest()
	body := `{"schema":"paperboat.tunnel/v1","kind":"tunnel_dispatch","tunnel_id":"prv_1","operation_id":"operation_1","operation_id":"operation_other","state":"accepted","generation":1}`
	_, err := decodeOutcome(strings.NewReader(body), request, 200)
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Code != "remote_invalid_response" || !dispatchErr.Uncertain || !dispatchErr.Retryable {
		t.Fatalf("error = %v, want duplicate-field rejection", err)
	}
}

func TestDispatchMintsExactSingleOperationCredentialAndPostsCanonicalRequest(t *testing.T) {
	for _, prefix := range []string{""} {
		t.Run(prefix, func(t *testing.T) {
			now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
			request := testDispatchRequest()
			provider, err := mint.NewEphemeral(time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			var gotBody []byte
			var gotToken string
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, incoming *http.Request) {
				if incoming.Method != http.MethodPost || incoming.URL.Path != prefix+"/v1/tunnel-launches" {
					t.Errorf("request = %s %s", incoming.Method, incoming.URL.Path)
				}
				gotToken = strings.TrimPrefix(incoming.Header.Get("Authorization"), "Bearer ")
				gotBody, _ = io.ReadAll(incoming.Body)
				writer.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(writer).Encode(tunnellease.DispatchOutcome{Schema: tunnellease.Schema, Kind: tunnellease.LeaseDispatchKind, TunnelID: request.TunnelID, OperationID: request.OperationID, State: "accepted", Generation: request.ExpectedGeneration})
			}))
			defer server.Close()
			resolver := &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: server.URL + prefix}}
			dispatcher, err := New(Config{Resolver: resolver, Signer: provider, Issuer: "issuer", Client: server.Client(), Timeout: time.Second, Now: func() time.Time { return now }, NewJTI: func() (string, error) { return "jti_tunnel_1", nil }})
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := dispatcher.Dispatch(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if outcome.State != "accepted" || resolver.calls != 1 || len(gotBody) == 0 || gotToken == "" {
				t.Fatalf("outcome=%#v resolver_calls=%d body=%d token=%t", outcome, resolver.calls, len(gotBody), gotToken != "")
			}
			var posted tunnellease.DispatchRequest
			if err := json.Unmarshal(gotBody, &posted); err != nil {
				t.Fatal(err)
			}
			if posted != request {
				t.Fatalf("posted request changed canonical projection: got=%#v want=%#v", posted, request)
			}
			claims, err := provider.VerifyCredential(gotToken, "issuer", "tunnel_launch", now)
			if err != nil {
				t.Fatal(err)
			}
			if claims.AccountID != request.AccountID || claims.ActorID != request.ActorID || claims.MachineID != request.OwnerMachineID || claims.TunnelID != request.TunnelID || claims.OperationID != request.OperationID || claims.OwnerSessionID != request.OwnerSessionID || claims.OwnerSessionKind != request.OwnerSessionKind || claims.ExpectedGeneration != request.ExpectedGeneration || claims.IdempotencyKey != request.IdempotencyKey || claims.RequestID != request.RequestID || claims.CorrelationID != request.CorrelationID || claims.RequestHash != request.RequestHash {
				t.Fatalf("credential claims do not bind request: %#v", claims)
			}
			if claims.Endpoint != request.Endpoint || claims.TargetAddress != request.Target.Address {
				t.Fatalf("credential did not carry the exact safe bindings: endpoint=%q target=%q", claims.Endpoint, claims.TargetAddress)
			}

		})
	}
}

func TestDispatchClassifiesOfflineAndTimeoutAsTypedOutcomes(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	request := testDispatchRequest()
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	offlineResolver := &testRouteResolver{err: fmt.Errorf("route state: %w", ErrMachineOffline)}
	dispatcher, err := New(Config{Resolver: offlineResolver, Signer: provider, Issuer: "issuer", Timeout: time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = dispatcher.Dispatch(context.Background(), request)
	var offline *DispatchError
	if !errors.As(err, &offline) || offline.Code != "machine_unavailable" || offline.Uncertain {
		t.Fatalf("offline error = %#v", err)
	}
	secret := "private-route-detail"
	operationalResolver := &testRouteResolver{err: errors.Join(ErrMachineOffline, fmt.Errorf("query %s: %w", secret, syscall.ECONNREFUSED))}
	operationalDispatcher, err := New(Config{Resolver: operationalResolver, Signer: provider, Issuer: "issuer", Timeout: time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = operationalDispatcher.Dispatch(context.Background(), request)
	var operational *DispatchError
	if !errors.As(err, &operational) || operational.Code != "route_resolution_failed" || !operational.Uncertain || !errors.Is(err, syscall.ECONNREFUSED) || !errors.Is(err, tunnellease.ErrDispatchUncertain) {
		t.Fatalf("mixed offline and operational route error = %#v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("safe dispatch error exposed route detail: %v", err)
	}
	pureCancel := classifyTransportError(context.Background(), fmt.Errorf("request stopped: %w", context.Canceled))
	var pureCancelDispatch *DispatchError
	if !errors.As(pureCancel, &pureCancelDispatch) || pureCancelDispatch.Code != "canceled" {
		t.Fatalf("pure cancellation = %#v", pureCancel)
	}
	mixedCancel := classifyTransportError(context.Background(), errors.Join(context.Canceled, syscall.ECONNREFUSED))
	var mixedCancelDispatch *DispatchError
	if !errors.As(mixedCancel, &mixedCancelDispatch) || mixedCancelDispatch.Code != "transport_failed" || !errors.Is(mixedCancel, syscall.ECONNREFUSED) {
		t.Fatalf("mixed cancellation masked transport cause: %#v", mixedCancel)
	}
	deadlineCancel := classifyTransportError(context.Background(), errors.Join(context.Canceled, context.DeadlineExceeded))
	var deadlineDispatch *DispatchError
	if !errors.As(deadlineCancel, &deadlineDispatch) || deadlineDispatch.Code != "timeout" {
		t.Fatalf("deadline did not outrank cancellation: %#v", deadlineCancel)
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		startOnce.Do(func() { close(started) })
		<-release
	}))
	defer server.Close()
	timeoutDispatcher, err := New(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: server.URL}}, Signer: provider, Issuer: "issuer", Client: server.Client(), Timeout: 20 * time.Millisecond, Now: func() time.Time { return now }, NewJTI: func() (string, error) { return "jti_timeout", nil }})
	if err != nil {
		t.Fatal(err)
	}
	dispatchDone := make(chan error, 1)
	go func() {
		_, dispatchErr := timeoutDispatcher.Dispatch(context.Background(), request)
		dispatchDone <- dispatchErr
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timeout request did not reach the test server")
	}
	err = <-dispatchDone
	close(release)
	var timeoutErr *DispatchError
	if !errors.As(err, &timeoutErr) || timeoutErr.Code != "timeout" || !timeoutErr.Uncertain || !errors.Is(err, tunnellease.ErrDispatchUncertain) {
		t.Fatalf("timeout error = %#v", err)
	}
	if strings.Contains(err.Error(), "jti_timeout") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("timeout error leaked sensitive transport material: %v", err)
	}
}

func TestDispatchResponseReadFailureRetainsCauseAndRetriesSameOperation(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	request := testDispatchRequest()
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	attempts := 0
	operations := make([]string, 0, 3)
	secret := "private-response-detail"
	closeSecret := "private-response-close-detail"
	client := &http.Client{Transport: dispatchRoundTripFunc(func(incoming *http.Request) (*http.Response, error) {
		attempts++
		body, readErr := io.ReadAll(incoming.Body)
		if readErr != nil {
			return nil, readErr
		}
		var posted tunnellease.DispatchRequest
		if err := json.Unmarshal(body, &posted); err != nil {
			return nil, err
		}
		operations = append(operations, posted.OperationID)
		response := &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Request: incoming}
		if attempts == 1 {
			readFailure := fmt.Errorf("response detail %s: %w", secret, syscall.ECONNRESET)
			response.Body = io.NopCloser(io.MultiReader(strings.NewReader("{"), failingDispatchBody{err: readFailure}))
			return response, nil
		}
		payload, err := json.Marshal(tunnellease.DispatchOutcome{Schema: tunnellease.Schema, Kind: tunnellease.LeaseDispatchKind, TunnelID: request.TunnelID, OperationID: request.OperationID, State: "accepted", Generation: request.ExpectedGeneration})
		if err != nil {
			return nil, err
		}
		if attempts == 2 {
			response.Body = dispatchResponseBody{reader: strings.NewReader(string(payload)), closeErr: fmt.Errorf("response close detail %s: %w", closeSecret, syscall.EIO)}
		} else if attempts == 3 {
			response.Body = io.NopCloser(strings.NewReader(`{"schema":"` + tunnellease.Schema + `","detail":"` + secret + `","state":]`))
		} else {
			response.Body = io.NopCloser(strings.NewReader(string(payload)))
		}
		return response, nil
	})}
	dispatcher, err := New(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: "https://machine.example.test"}}, Signer: provider, Issuer: "issuer", Client: client, Timeout: time.Second, Now: func() time.Time { return now }, NewJTI: func() (string, error) { return "jti_response_retry", nil }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = dispatcher.Dispatch(context.Background(), request)
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Code != "remote_response_read_failed" || !dispatchErr.Uncertain || !dispatchErr.Retryable || !errors.Is(err, syscall.ECONNRESET) || !errors.Is(err, tunnellease.ErrDispatchUncertain) {
		t.Fatalf("response read failure lost its cause or uncertainty: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("safe dispatch error exposed private response detail: %v", err)
	}
	_, err = dispatcher.Dispatch(context.Background(), request)
	if !errors.As(err, &dispatchErr) || dispatchErr.Code != "remote_response_close_failed" || !dispatchErr.Uncertain || !dispatchErr.Retryable || !errors.Is(err, syscall.EIO) || !errors.Is(err, tunnellease.ErrDispatchUncertain) {
		t.Fatalf("response close failure lost its cause or uncertainty: %v", err)
	}
	if strings.Contains(err.Error(), closeSecret) {
		t.Fatalf("safe dispatch error exposed private close detail: %v", err)
	}
	_, err = dispatcher.Dispatch(context.Background(), request)
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &dispatchErr) || dispatchErr.Code != "remote_invalid_response" || !dispatchErr.Uncertain || !dispatchErr.Retryable || !errors.As(err, &syntaxErr) || !errors.Is(err, tunnellease.ErrDispatchUncertain) {
		t.Fatalf("invalid response lost its decoder cause or uncertainty: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("safe dispatch error exposed private response detail: %v", err)
	}
	outcome, err := dispatcher.Dispatch(context.Background(), request)
	if err != nil || outcome.State != "accepted" {
		t.Fatalf("same-operation retry outcome=%+v err=%v", outcome, err)
	}
	if attempts != 4 || len(operations) != 4 || operations[0] != request.OperationID || operations[1] != request.OperationID || operations[2] != request.OperationID || operations[3] != request.OperationID {
		t.Fatalf("retry changed operation identity: attempts=%d operations=%v", attempts, operations)
	}
}

func TestDispatchMalformedRouteRetainsParseCauseWithoutLeakingRoute(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	request := testDispatchRequest()
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	secret := "private-route-secret"
	dispatcher, err := New(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: "https://user:" + secret + "@machine.example.test/%zz"}}, Signer: provider, Issuer: "issuer", Timeout: time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = dispatcher.Dispatch(context.Background(), request)
	var dispatchErr *DispatchError
	var parseErr *url.Error
	if !errors.As(err, &dispatchErr) || dispatchErr.Code != "route_unavailable" || !errors.Is(err, ErrRouteUnavailable) || !errors.As(err, &parseErr) {
		t.Fatalf("malformed route lost its typed parse cause: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("safe dispatch error exposed route credentials: %v", err)
	}
}

func TestDispatchRejectsRedirectWithoutForwardingBearer(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	request := testDispatchRequest()
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	forwarded := make(chan string, 1)
	target := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, incoming *http.Request) {
		forwarded <- incoming.Header.Get("Authorization")
		writer.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, incoming *http.Request) {
		http.Redirect(writer, incoming, target.URL+"/v1/tunnel-launches", http.StatusFound)
	}))
	defer redirect.Close()
	dispatcher, err := New(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: redirect.URL}}, Signer: provider, Issuer: "issuer", Client: redirect.Client(), Timeout: time.Second, Now: func() time.Time { return now }, NewJTI: func() (string, error) { return "jti_redirect", nil }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = dispatcher.Dispatch(context.Background(), request)
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || !dispatchErr.Uncertain {
		t.Fatalf("redirect error = %#v", err)
	}
	select {
	case bearer := <-forwarded:
		t.Fatalf("redirect forwarded bearer %q", bearer)
	default:
	}
}

// L41: a TLS handshake failure (edge has no certificate for the runtime name)
// happens before any request byte is sent, so the outcome is certain: the
// temporary tunnel must be failed, not left allocating as "uncertain".
func TestDispatchTLSHandshakeFailureIsCertainNotUncertain(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var reached atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	defer server.Close()
	// Default client does not trust the test certificate: handshake fails.
	dispatcher, err := New(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: server.URL}}, Signer: provider, Issuer: "issuer", Client: &http.Client{}, Timeout: time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = dispatcher.Dispatch(context.Background(), testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Uncertain || errors.Is(err, tunnellease.ErrDispatchUncertain) || dispatchErr.Code != "machine_unreachable" {
		t.Fatalf("handshake failure = %#v", err)
	}
	if reached.Load() {
		t.Fatal("request reached the server")
	}
}

func l41Dispatcher(t *testing.T, client *http.Client, baseURL string) *Dispatcher {
	t.Helper()
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	dispatcher, err := New(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: baseURL}}, Signer: provider, Issuer: "issuer", Client: client, Timeout: time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return dispatcher
}

// A failure after the request headers were written may have reached the machine.
func TestDispatchFailureAfterHeadersStaysUncertain(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer server.Close()
	_, err := l41Dispatcher(t, server.Client(), server.URL).Dispatch(context.Background(), testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || !dispatchErr.Uncertain || dispatchErr.Code == "machine_unreachable" {
		t.Fatalf("post-write failure = %#v", err)
	}
}

func TestDispatchRouteMovingKeepsItsCode(t *testing.T) {
	client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: runtimeattachment.ErrRouteMoving}
	}}}
	_, err := l41Dispatcher(t, client, "https://machine.rt.example.test").Dispatch(context.Background(), testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Code != "machine_route_moving" {
		t.Fatalf("route moving = %#v", err)
	}
}

func TestDispatchCallerCancelBeforeDialIsNotUnreachable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	client := &http.Client{Transport: &http.Transport{DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
		cancel()
		<-dialCtx.Done()
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: dialCtx.Err()}
	}}}
	_, err := l41Dispatcher(t, client, "https://machine.rt.example.test").Dispatch(ctx, testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Code == "machine_unreachable" || !dispatchErr.Uncertain {
		t.Fatalf("caller cancel = %#v", err)
	}
}

// A local failure in the dialer (route lookup in PostgreSQL) is not a network miss.
func TestDispatchLocalDialerFailureIsNotUnreachable(t *testing.T) {
	client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &pgconn.PgError{Code: "57P01"}
	}}}
	_, err := l41Dispatcher(t, client, "https://machine.rt.example.test").Dispatch(context.Background(), testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Code == "machine_unreachable" {
		t.Fatalf("local dialer failure = %#v", err)
	}
}

// A dial that times out on its own (net.Dialer.Timeout) while the request is
// still alive wrote nothing: certain, even joined with another edge's refusal.
func TestDispatchDialTimeoutIsCertainUnreachable(t *testing.T) {
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		// What net.Dialer returns when its own Timeout fires (Go >= 1.23 wraps
		// context.DeadlineExceeded); the request ctx is still alive.
		timeoutErr := &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}
		refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		return nil, errors.Join(timeoutErr, refused)
	}}}
	_, err := l41Dispatcher(t, client, "https://machine.rt.example.test").Dispatch(context.Background(), testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Uncertain || dispatchErr.Code != "machine_unreachable" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dial timeout = %#v (%v)", err, err)
	}
}

// The dispatch's own deadline expiring during the dial keeps the old timeout class.
func TestDispatchRequestDeadlineDuringDialStaysUncertain(t *testing.T) {
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: ctx.Err()}
	}}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := l41Dispatcher(t, client, "https://machine.rt.example.test").Dispatch(ctx, testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || !dispatchErr.Uncertain || dispatchErr.Code != "timeout" {
		t.Fatalf("request deadline = %#v", err)
	}
}

// A TLS handshake that stalls past the dispatch deadline may race the
// deadline; it must stay an uncertain timeout, never machine_unreachable.
func TestDispatchStalledHandshakePastDeadlineStaysUncertain(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer conn.Close() // accept, never answer the ClientHello
		}
	}()
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	dispatcher, err := New(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: "https://" + listener.Addr().String()}}, Signer: provider, Issuer: "issuer", Client: &http.Client{}, Timeout: 50 * time.Millisecond, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	_, err = dispatcher.Dispatch(context.Background(), testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || !dispatchErr.Uncertain || dispatchErr.Code != "timeout" {
		t.Fatalf("stalled handshake = %#v (%v)", err, err)
	}
	if dispatcher.client.Timeout != 0 {
		t.Fatalf("client timeout duplicates the dispatch deadline: %v", dispatcher.client.Timeout)
	}
}

func TestDispatchUnreachableCarriesTargetHost(t *testing.T) {
	client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}}}
	_, err := l41Dispatcher(t, client, "https://machine.rt.example.test").Dispatch(context.Background(), testDispatchRequest())
	var dispatchErr *DispatchError
	if !errors.As(err, &dispatchErr) || dispatchErr.Code != "machine_unreachable" || dispatchErr.TargetHost != "machine.rt.example.test" {
		t.Fatalf("unreachable = %#v", err)
	}
}
