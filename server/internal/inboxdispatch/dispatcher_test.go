package inboxdispatch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

const testIssuer = "https://api.example.test"

type fakeMachine struct {
	t       *testing.T
	signer  *mint.Provider
	handler func(http.ResponseWriter, *http.Request, mint.CredentialClaims)
	mu      sync.Mutex // the dispatcher may issue concurrent requests; these two fields are shared
	claims  mint.CredentialClaims
	seen    int
}

func (m *fakeMachine) lastClaims() mint.CredentialClaims {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.claims
}

func (m *fakeMachine) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seen
}

func (m *fakeMachine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.seen++
	m.mu.Unlock()
	class := map[string]string{http.MethodHead: "inbox_size", http.MethodPost: "inbox_hold"}[r.Method]
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	claims, err := m.signer.VerifyCredential(token, testIssuer, class, time.Now().UTC())
	if err != nil {
		m.t.Errorf("credential rejected: %v", err)
		w.WriteHeader(http.StatusForbidden)
		return
	}
	m.mu.Lock()
	m.claims = claims
	m.mu.Unlock()
	m.handler(w, r, claims)
}

func dispatcherFor(t *testing.T, machine *fakeMachine) (*Dispatcher, *httptest.Server) {
	t.Helper()
	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	machine.t, machine.signer = t, signer
	server := httptest.NewServer(machine)
	t.Cleanup(server.Close)
	dispatcher := &Dispatcher{signer: signer, issuer: testIssuer, client: server.Client(), headerTimeout: 10 * time.Second, now: func() time.Time { return time.Now().UTC() },
		newJTI: func() (string, error) { return "jti_" + time.Now().Format("150405.000000000"), nil }}
	dispatcher.client.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("redirect rejected") }
	dispatcher.resolve = func(context.Context, Request) (route, error) {
		return route{EnvironmentID: "env_1", OwnerID: "owner_1", BaseURL: server.URL}, nil
	}
	return dispatcher, server
}

func request() Request {
	return Request{ActorID: "actor_1", MachineID: "machine_1", FileID: "0123456789abcdef", OperationID: "operation_inbox_1", RequestID: "request_1", CorrelationID: "correlation_1", IdempotencyKey: "delete_key_1"}
}

// Before a file is shared as a link the machine tells its size, with a credential that opens nothing else; the answer's
// name and body, if a machine sent any, are never read.
func TestSizeLearnsOnlyTheSize(t *testing.T) {
	answer := http.StatusOK
	machine := &fakeMachine{handler: func(w http.ResponseWriter, r *http.Request, claims mint.CredentialClaims) {
		if r.Method != http.MethodHead || r.URL.Path != "/v1/inbox-files/0123456789abcdef" || r.Header.Get("X-Paperboat-Operation-Id") != "operation_inbox_1" || claims.ResourceID != "0123456789abcdef" {
			t.Errorf("%s path=%s claims=%+v", r.Method, r.URL.Path, claims)
		}
		w.Header().Set("Content-Length", "11")
		w.WriteHeader(answer)
	}}
	dispatcher, _ := dispatcherFor(t, machine)
	if size, err := dispatcher.Size(t.Context(), request()); err != nil || size != 11 {
		t.Fatalf("size=%d err=%v", size, err)
	}
	claims := machine.lastClaims()
	if claims.MachineID != "machine_1" || claims.UserID != "actor_1" || claims.OperationID != "operation_inbox_1" || claims.AccountID != "owner_1" || claims.EnvironmentID != "env_1" || claims.IdempotencyKey != "" {
		t.Fatalf("claims = %+v", claims)
	}
	for status, want := range map[int]error{http.StatusNotFound: ErrFileNotFound, http.StatusConflict: ErrCapabilityDisabled, http.StatusForbidden: ErrMachineUnreachable} {
		answer = status
		if _, err := dispatcher.Size(t.Context(), request()); !errors.Is(err, want) {
			t.Errorf("%d: err=%v want %v", status, err, want)
		}
	}
}

type countingTransport struct {
	next  http.RoundTripper
	calls atomic.Int32
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return c.next.RoundTrip(r)
}

// The server's client wraps its transport, which dials the edge that serves the machine: every request goes through it.
func TestRequestsUseTheClientsOwnTransport(t *testing.T) {
	dispatcher, _ := dispatcherFor(t, &fakeMachine{handler: func(w http.ResponseWriter, _ *http.Request, _ mint.CredentialClaims) {
		w.Header().Set("Content-Length", "11")
	}})
	transport := &countingTransport{next: dispatcher.client.Transport}
	dispatcher.client.Transport = transport
	if _, err := dispatcher.Size(t.Context(), request()); err != nil || transport.calls.Load() != 1 {
		t.Fatalf("err=%v, requests through the client's transport = %d, want 1", err, transport.calls.Load())
	}
}

func TestHoldNamesTheAppAndDeliveryAndMapsAnswers(t *testing.T) {
	answer, body := http.StatusOK, `{"size":11}`
	machine := &fakeMachine{handler: func(w http.ResponseWriter, r *http.Request, claims mint.CredentialClaims) {
		if r.URL.Path != "/v1/inbox-files/0123456789abcdef" || claims.DeliveryClientID != "app_1" || claims.SessionID != "delivery_1" || claims.MaxBytes != 2000 || claims.ResourceID != "0123456789abcdef" {
			t.Errorf("path=%s claims=%+v", r.URL.Path, claims)
		}
		w.WriteHeader(answer)
		_, _ = w.Write([]byte(body))
	}}
	dispatcher, _ := dispatcherFor(t, machine)
	hold := request()
	hold.AppID, hold.DeliveryID, hold.MaxBytes = "app_1", "delivery_1", 2000
	if size, err := dispatcher.Hold(t.Context(), hold); err != nil || size != 11 {
		t.Fatalf("size=%d err=%v", size, err)
	}
	for status, want := range map[int]error{
		http.StatusAccepted:              ErrCopying,
		http.StatusNotFound:              ErrFileNotFound,
		http.StatusConflict:              ErrCapabilityDisabled,
		http.StatusRequestEntityTooLarge: ErrFileTooLarge,
		http.StatusInsufficientStorage:   ErrNoRoom,
		http.StatusForbidden:             ErrMachineUnreachable,
	} {
		answer = status
		if _, err := dispatcher.Hold(t.Context(), hold); !errors.Is(err, want) {
			t.Errorf("%d: err=%v want %v", status, err, want)
		}
	}
	answer, body = http.StatusOK, `{}`
	if _, err := dispatcher.Hold(t.Context(), hold); !errors.Is(err, ErrMachineUnreachable) {
		t.Errorf("an answer without a size: err=%v", err)
	}
}

func TestMachineThatAnswersTooSlowlyIsUnreachableAndRedirectsAreNotFollowed(t *testing.T) {
	slow := &fakeMachine{handler: func(w http.ResponseWriter, r *http.Request, _ mint.CredentialClaims) {
		<-r.Context().Done() // never answers: the dispatcher's header timeout ends the request, then the client's close ends this
		w.Header().Set("Content-Length", "0")
	}}
	dispatcher, _ := dispatcherFor(t, slow)
	dispatcher.headerTimeout = 300 * time.Millisecond // the machine never answers
	if _, err := dispatcher.Size(t.Context(), request()); !errors.Is(err, ErrMachineUnreachable) {
		t.Fatalf("slow machine: %v", err)
	}
	redirecting := &fakeMachine{handler: func(w http.ResponseWriter, r *http.Request, _ mint.CredentialClaims) {
		http.Redirect(w, r, "https://elsewhere.example.test/steal", http.StatusFound)
	}}
	dispatcher, _ = dispatcherFor(t, redirecting)
	if _, err := dispatcher.Size(t.Context(), request()); !errors.Is(err, ErrMachineUnreachable) {
		t.Fatalf("redirect: %v", err)
	}
}

func TestOfflineMachineAndMalformedRequestsDoNotReachTheNetwork(t *testing.T) {
	machine := &fakeMachine{handler: func(w http.ResponseWriter, _ *http.Request, _ mint.CredentialClaims) {
		w.WriteHeader(http.StatusNoContent)
	}}
	dispatcher, _ := dispatcherFor(t, machine)
	dispatcher.resolve = func(context.Context, Request) (route, error) { return route{}, ErrMachineOffline }
	if _, err := dispatcher.Size(t.Context(), request()); !errors.Is(err, ErrMachineOffline) {
		t.Fatalf("offline: %v", err)
	}
	empty := request()
	empty.FileID = ""
	if _, err := dispatcher.Size(t.Context(), empty); !errors.Is(err, ErrInvalidConfiguration) {
		t.Fatalf("empty file id: %v", err)
	}
	if machine.calls() != 0 {
		t.Fatalf("machine was called %d times", machine.calls())
	}
	for _, base := range []string{"ftp://x", "https://user:pw@host", "https://host?x=1", "https://host/v1/runtime/a/b", "https://host/other", "https://edge.example.test/v1/runtime/host-1"} {
		if _, err := inboxEndpoint(base, "0123456789abcdef"); err == nil {
			t.Errorf("base %q accepted", base)
		}
	}
	if got, err := inboxEndpoint("https://host.example.test", "0123456789abcdef"); err != nil || got != "https://host.example.test/v1/inbox-files/0123456789abcdef" {
		t.Fatalf("endpoint = %q %v", got, err)
	}
	if _, err := inboxEndpoint("https://host", "../x"); err == nil {
		t.Fatal("file id with a path accepted")
	}
}

// The app carries the edge route's own credentials to the machine itself (direct or relayed): no edge route is looked
// up, each file gets its own operation, and a machine the actor may not use gets none.
func TestCredentialsSignTheEdgeRoutesCredentialsWithoutARoute(t *testing.T) {
	dispatcher, _ := dispatcherFor(t, &fakeMachine{})
	dispatcher.resolve = func(context.Context, Request) (route, error) {
		t.Fatal("an edge route was looked up")
		return route{}, nil
	}
	dispatcher.eligible = func(context.Context, Request) (route, error) {
		return route{EnvironmentID: "env_1", OwnerID: "owner_1"}, nil
	}
	ids := []string{"0123456789abcdef", "fedcba9876543210"}
	deletes, err := dispatcher.Credentials(context.Background(), "delete", request(), ids)
	if err != nil || len(deletes) != 2 || deletes[0].OperationID == deletes[1].OperationID {
		t.Fatalf("credentials=%+v err=%v", deletes, err)
	}
	for i, credential := range deletes {
		claims, err := dispatcher.signer.VerifyCredential(credential.Token, testIssuer, "inbox_delete", time.Now().UTC())
		if err != nil || credential.FileID != ids[i] || claims.ResourceID != ids[i] || claims.OperationID != credential.OperationID || claims.IdempotencyKey != credential.OperationID ||
			claims.MachineID != "machine_1" || claims.AccountID != "owner_1" || claims.ActorID != "actor_1" || !credential.ExpiresAt.After(time.Now()) {
			t.Fatalf("credential %d: claims=%+v err=%v", i, claims, err)
		}
	}
	listing, err := dispatcher.Credentials(context.Background(), "list", request(), nil)
	if err != nil || len(listing) != 1 {
		t.Fatalf("list credentials=%+v err=%v", listing, err)
	}
	if claims, err := dispatcher.signer.VerifyCredential(listing[0].Token, testIssuer, "inbox_list", time.Now().UTC()); err != nil || claims.ResourceKind != mint.InboxListResourceKind || claims.ResourceID != "machine_1" {
		t.Fatalf("list claims=%+v err=%v", claims, err)
	}
	for name, ids := range map[string][]string{"no file": nil, "bad id": {"../etc/passwd0000"}, "too many": make([]string, MaxCredentials+1)} {
		if _, err := dispatcher.Credentials(context.Background(), "read", request(), ids); !errors.Is(err, ErrInvalidConfiguration) {
			t.Fatalf("%s: err=%v", name, err)
		}
	}
	if _, err := dispatcher.Credentials(context.Background(), "share", request(), ids); !errors.Is(err, ErrInvalidConfiguration) {
		t.Fatalf("unknown operation: err=%v", err)
	}
	dispatcher.eligible = func(context.Context, Request) (route, error) { return route{}, ErrMachineOffline }
	if _, err := dispatcher.Credentials(context.Background(), "read", request(), ids[:1]); !errors.Is(err, ErrMachineOffline) {
		t.Fatalf("ineligible machine: err=%v", err)
	}
}
