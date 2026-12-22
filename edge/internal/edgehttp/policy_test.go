package edgehttp

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/admission"
	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type readinessFunc func(string) (string, string, bool)

func (f readinessFunc) PreviewState(host string) (string, string, bool) { return f(host) }
func (f readinessFunc) RouteState(host string) (string, string, string, bool) {
	state, reason, found := f(host)
	return "preview_public_https_wss", state, reason, found
}

type routeReadinessFunc func(string) (string, string, string, bool)

func (f routeReadinessFunc) RouteState(host string) (string, string, string, bool) { return f(host) }

type helperAccessFunc func(context.Context, string) (admission.Claims, error)

func (f helperAccessFunc) VerifyHelperAccess(ctx context.Context, token string) (admission.Claims, error) {
	return f(ctx, token)
}

type revocationFunc func(context.Context, admission.Claims) (bool, error)

func (f revocationFunc) Revoked(ctx context.Context, claims admission.Claims) (bool, error) {
	return f(ctx, claims)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func previewConfig() Config {
	return Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024}
}

func TestRouteKindMustMatchTypedDomain(t *testing.T) {
	for _, test := range []struct {
		host, kind string
	}{
		{host: "terminal.preview.example.test", kind: "runtime_https_wss"},
		{host: "web.runtime.example.test", kind: "preview_public_https_wss"},
	} {
		called := false
		config := previewConfig()
		config.Readiness = routeReadinessFunc(func(string) (string, string, string, bool) { return test.kind, "ready", "", true })
		policy, err := New(config, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodGet, "https://"+test.host+"/", nil)
		request.Host = test.host
		recorder := httptest.NewRecorder()
		policy.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound || called {
			t.Fatalf("host=%s kind=%s status=%d called=%v", test.host, test.kind, recorder.Code, called)
		}
	}
}

func TestPrivateDurableRouteRejectsPublicBrowserProof(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	rule := route.RouteRule{
		ID: "route_private_01", Revision: 1, Generation: 1,
		RouteID: "route_private_01", RouteGeneration: 1,
		AssignmentID: "operation_1", AssignmentGeneration: 5, ResourceKind: "preview", SessionGeneration: 4, AccountID: "account_1", HostID: "machine_1", TunnelID: "preview_1", ConnectorSessionID: "session_1", ConnectorProcessGeneration: 2, ConfigGeneration: 3, Node: "edge_1", EdgeProcessEpoch: "epoch_1",
		Kind: route.TunnelHTTPSWSS, Hostname: "tunnel.example.test", Target: "carrier://tunnel_01/route_private_01",
		Protocol: "http", AccessMode: "private", DesiredState: "active", ObservedState: "ready",
	}
	if err := routes.StageGeneration(1, []route.RouteRule{rule}); err != nil {
		t.Fatal(err)
	}
	if err := routes.MarkGenerationReady(1); err != nil {
		t.Fatal(err)
	}
	if err := routes.ActivateGeneration(context.Background(), 1, time.Second); err != nil {
		t.Fatal(err)
	}
	called := false
	policy, err := New(Config{
		PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: routes,
	}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "https://tunnel.example.test/", nil)
	request.Host = "tunnel.example.test"
	request.Header.Set("X-Paperboat-Access-Authorization", "Bearer proof")
	request.Header.Set("X-Paperboat-Access-Machine-ID", "machine_accessor_01")
	response := httptest.NewRecorder()
	policy.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
	}
	if called {
		t.Fatal("public browser proof reached the private route handler")
	}
}

func TestPrivateDurableRouteAcceptsOnlyInternalCarrierToken(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	rule := route.RouteRule{
		ID: "route_private_01", Revision: 1, RouteID: "route_private_01", RouteGeneration: 1, Generation: 1,
		AssignmentID: "operation_1", AssignmentGeneration: 5, ResourceKind: "preview", SessionGeneration: 4, AccountID: "account_1", HostID: "machine_1", TunnelID: "preview_1", ConnectorSessionID: "session_1", ConnectorProcessGeneration: 2, ConfigGeneration: 3, Node: "edge_1", EdgeProcessEpoch: "epoch_1",
		Kind: route.TunnelHTTPSWSS, Hostname: "tunnel.example.test", Target: "carrier://tunnel_01/route_private_01",
		Protocol: "http", AccessMode: "private", DesiredState: "active", ObservedState: "ready",
	}
	if err := routes.StageGeneration(1, []route.RouteRule{rule}); err != nil {
		t.Fatal(err)
	}
	if err := routes.MarkGenerationReady(1); err != nil {
		t.Fatal(err)
	}
	if err := routes.ActivateGeneration(context.Background(), 1, time.Second); err != nil {
		t.Fatal(err)
	}
	const token = "private-access-token-0123456789abcdef"
	connections := NewPrivateAccessConnectionRegistry()
	expires := time.Now().Add(time.Minute)
	accessRequest := connectorprotocol.PrivateAccessRequest{AccountID: "account_1", ResourceKind: "preview", ResourceID: "preview_1", RouteID: "route_private_01", Audience: "paperboat-preview-http", MachineID: "machine_1", SessionID: "installation_4", InstallationGeneration: 4, ExpiresAt: expires, Nonce: "nonce_1", OperationID: "operation_1", CarrierSessionID: "session_1", RouteGeneration: 1, ProcessGeneration: 2, ConfigGeneration: 3, SessionGeneration: 4, AssignmentGeneration: 5, EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_1", Protocol: "http", Method: http.MethodConnect, Host: "tunnel.example.test", Path: "/", IdempotencyKey: "access_1", RequestID: "request_1", CorrelationID: "correlation_1"}
	_, err := connections.Register("127.0.0.1:41001", accessRequest, expires)
	if err != nil {
		t.Fatal(err)
	}
	match, matchErr := routes.Match("tunnel.example.test", "/")
	if matchErr != nil {
		t.Fatal(matchErr)
	}
	if status, ok := connections.Authorize("127.0.0.1:41001", match); !ok {
		t.Fatalf("connection authorization status=%d match=%+v", status, match.Rule)
	}
	called := false
	policy, err := New(Config{
		PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: routes, PrivateAccessConnections: connections,
	}, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		called = true
		if request.Header.Get("X-Paperboat-Private-Carrier") != "" {
			t.Fatal("internal carrier token reached the route handler")
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "https://tunnel.example.test/", nil)
	request.Host = "tunnel.example.test"
	request.Header.Set("X-Paperboat-Private-Carrier", token)
	request.RemoteAddr = "127.0.0.1:41001"
	response := httptest.NewRecorder()
	policy.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !called {
		t.Fatalf("status=%d called=%v", response.Code, called)
	}
}

func TestHelperRequiresRegisteredConnectorReadiness(t *testing.T) {
	called := false
	config := previewConfig()
	config.Readiness = routeReadinessFunc(func(string) (string, string, string, bool) {
		return "runtime_https_wss", "offline", "connector_unavailable", true
	})
	policy, err := New(config, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Host = "terminal.runtime.example.test"
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "5" || called {
		t.Fatalf("status=%d retry=%q called=%v", recorder.Code, recorder.Header().Get("Retry-After"), called)
	}
}

func TestRetryableWebSocketUpgradesThenClosesWith1013(t *testing.T) {
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Readiness: readinessFunc(func(string) (string, string, bool) { return "offline", "", true })}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("offline preview reached proxy") }))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(policy)
	defer server.Close()
	connection, err := net.DialTimeout("tcp", strings.TrimPrefix(server.URL, "http://"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_, _ = io.WriteString(connection, "GET / HTTP/1.1\r\nHost: app.preview.example.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: MDEyMzQ1Njc4OWFiY2RlZg==\r\n\r\n")
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("X-Robots-Tag") != "noindex, nofollow, noarchive" {
		t.Fatalf("response = %d %v", response.StatusCode, response.Header)
	}
	frame := make([]byte, 2+2+len("Try Again Later"))
	if _, err := io.ReadFull(reader, frame); err != nil {
		t.Fatal(err)
	}
	if frame[0] != 0x88 || binary.BigEndian.Uint16(frame[2:4]) != 1013 {
		t.Fatalf("close frame = %x", frame)
	}
}

func TestUnknownPreviewDoesNotReachPrivateUpstream(t *testing.T) {
	nextCalled := false
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Readiness: readinessFunc(func(string) (string, string, bool) { return "", "", false })}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { nextCalled = true }))
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Host = "unknown.preview.example.test"
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound || nextCalled {
		t.Fatalf("status=%d next=%v", recorder.Code, nextCalled)
	}
}

func TestGatewayForwardsReadyPreviewToPrivateUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "app.preview.example.test" || r.Header.Get("X-Forwarded-Proto") != "https" {
			t.Fatalf("forwarded request host=%q headers=%v", r.Host, r.Header)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Robots-Tag", "index")
		_, _ = io.WriteString(w, "data: ready\n\n")
	}))
	defer upstream.Close()
	gateway, err := NewGatewayWithTransports(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Readiness: readinessFunc(func(string) (string, string, bool) { return "ready", "", true })}, strings.TrimPrefix(upstream.URL, "http://"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/events", nil)
	request.Host = "app.preview.example.test"
	gateway.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "data: ready\n\n" || recorder.Header().Get("X-Robots-Tag") != "noindex, nofollow, noarchive" || len(recorder.Header().Values("X-Robots-Tag")) != 1 {
		t.Fatalf("response status=%d headers=%v body=%q", recorder.Code, recorder.Header(), recorder.Body.String())
	}
}

func TestPreviewTransportRetriesBodylessSafeRequestOnce(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		t.Run(method, func(t *testing.T) {
			calls := 0
			transport := retryPreviewTransport{next: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return nil, io.EOF
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok")), Request: request}, nil
			})}
			request := httptest.NewRequest(method, "http://app.preview.example.test/resource", nil)
			response, err := transport.RoundTrip(request)
			if err != nil || response.StatusCode != http.StatusOK || calls != 2 {
				t.Fatalf("response=%v err=%v calls=%d", response, err, calls)
			}
		})
	}
}

func TestPreviewTransportDoesNotReplayUnsafeOrUpgradedRequests(t *testing.T) {
	tests := []struct {
		name, method string
		body         io.Reader
		websocket    bool
	}{
		{name: "post", method: http.MethodPost},
		{name: "get body", method: http.MethodGet, body: strings.NewReader("payload")},
		{name: "websocket", method: http.MethodGet, websocket: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			transport := retryPreviewTransport{next: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, io.EOF
			})}
			request := httptest.NewRequest(test.method, "http://app.preview.example.test/resource", test.body)
			if test.websocket {
				request.Header.Set("Connection", "Upgrade")
				request.Header.Set("Upgrade", "websocket")
			}
			if _, err := transport.RoundTrip(request); !errors.Is(err, io.EOF) || calls != 1 {
				t.Fatalf("err=%v calls=%d", err, calls)
			}
		})
	}
}

// A slow app's first-byte timeout is a net.Error (Timeout() true) joined with the stream reset it caused: it must not be
// asked again, or the visitor waits two budgets (200 s) for the 504 (F7-08, found on a real preview).
func TestPreviewTransportDoesNotRetryASlowApp(t *testing.T) {
	calls := 0
	transport := retryPreviewTransport{next: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.Join(ErrDataCarrierPreviewTransport, io.EOF, &dataCarrierPreviewResponseHeaderTimeoutError{timeout: time.Second})
	})}
	request := httptest.NewRequest(http.MethodGet, "http://app.preview.example.test/resource", nil)
	if _, err := transport.RoundTrip(request); !errors.Is(err, ErrDataCarrierPreviewResponseHeaderTimeout) || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestPreviewTransportDoesNotRetryCallerCancellation(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		calls := 0
		transport := retryPreviewTransport{next: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, cause
		})}
		request := httptest.NewRequest(http.MethodGet, "http://app.preview.example.test/resource", nil)
		if _, err := transport.RoundTrip(request); !errors.Is(err, cause) || calls != 1 {
			t.Fatalf("cause=%v err=%v calls=%d", cause, err, calls)
		}
	}
}

func policyFor(t *testing.T, next http.Handler) *Policy {
	t.Helper()
	trusted, err := ParseTrustedProxies([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", TrustedProxies: trusted, MaxHeaderBytes: 4096, MaxBodyBytes: 1024, HelperAccess: helperAccessFunc(func(context.Context, string) (admission.Claims, error) {
		return admission.Claims{JTI: "jti_test", EnvironmentID: "env_test", CredentialClass: "terminal_operation", ExpiresAt: time.Now().Add(time.Minute)}, nil
	}), Revocations: revocationFunc(func(context.Context, admission.Claims) (bool, error) { return false, nil }), RevocationCheckInterval: time.Millisecond}, next)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func TestPreservesRequestAndSanitizesHeaders(t *testing.T) {
	var seen *http.Request
	var body string
	policy := policyFor(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(r.Context())
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.WriteHeader(http.StatusCreated)
	}))
	request := httptest.NewRequest(http.MethodPatch, "/a/b?q=one%20two", strings.NewReader("payload"))
	request.Host = "App.Preview.Example.Test."
	request.RemoteAddr = "10.0.0.2:1234"
	request.Header.Set("X-Forwarded-For", "198.51.100.4, 10.1.1.1")
	request.Header.Set("Forwarded", "for=secret")
	request.Header.Set("X-Paperboat-Environment", "other")
	request.Header.Set("Connection", "X-Remove")
	request.Header.Set("X-Remove", "value")
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d", recorder.Code)
	}
	if seen.Method != http.MethodPatch || seen.URL.EscapedPath() != "/a/b" || seen.URL.RawQuery != "q=one%20two" || body != "payload" {
		t.Fatalf("request changed: %+v, body=%q", seen, body)
	}
	if seen.Header.Get("X-Forwarded-For") != "198.51.100.4" || seen.Header.Get("X-Forwarded-Proto") != "https" || seen.Header.Get("X-Forwarded-Host") != "app.preview.example.test" || seen.Header.Get("Forwarded") != "for=198.51.100.4;proto=https;host=app.preview.example.test" || seen.Header.Get("X-Request-ID") == "" {
		t.Fatalf("forwarded headers = %v", seen.Header)
	}
	for _, name := range []string{"X-Paperboat-Environment", "X-Remove", "Connection"} {
		if seen.Header.Get(name) != "" {
			t.Fatalf("header %s retained", name)
		}
	}
	if recorder.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("safety headers missing")
	}
}

func TestRetiredUploadRouteIsRejectedBeforeUpstream(t *testing.T) {
	seen := false
	policy := policyFor(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = true
		w.WriteHeader(http.StatusCreated)
	}))
	request := httptest.NewRequest(http.MethodPost, "/v1/uploads", strings.NewReader("payload"))
	request.Host = "environment.runtime.example.test"
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNotFound || seen {
		t.Fatalf("status=%d upstream_seen=%t", recorder.Code, seen)
	}
}

func TestFileTransferRoutesRequireAccessAndPreserveResumeHeaders(t *testing.T) {
	var seen *http.Request
	config := previewConfig()
	config.HelperAccess = helperAccessFunc(func(_ context.Context, token string) (admission.Claims, error) {
		if token != "signed-test-credential" {
			return admission.Claims{}, errors.New("invalid")
		}
		return admission.Claims{JTI: "jti_transfer", EnvironmentID: "env_1", CredentialClass: "file_transfer", ExpiresAt: time.Now().Add(time.Minute)}, nil
	})
	config.Revocations = revocationFunc(func(context.Context, admission.Claims) (bool, error) { return false, nil })
	config.RevocationCheckInterval = time.Second
	policy, err := New(config, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPatch, "/v1/file-transfers/ft_1/content", strings.NewReader("chunk"))
	request.Host = "environment.runtime.example.test"
	request.Header.Set("Authorization", "Bearer signed-test-credential")
	request.Header.Set("Content-Type", "application/offset+octet-stream")
	request.Header.Set("Upload-Offset", "17")
	request.Header.Set("If-Match", `"sha256:abc"`)
	request.Header.Set("Range", "bytes=17-")
	request.Header.Set("X-Paperboat-Request-ID", "req_transfer")
	request.Header.Set("X-Paperboat-Operation-ID", "op_transfer")
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || seen == nil {
		t.Fatalf("status=%d seen=%v", recorder.Code, seen)
	}
	for name, want := range map[string]string{"Content-Type": "application/offset+octet-stream", "Upload-Offset": "17", "If-Match": `"sha256:abc"`, "Range": "bytes=17-", "X-Paperboat-Request-ID": "req_transfer", "X-Paperboat-Operation-ID": "op_transfer"} {
		if got := seen.Header.Get(name); got != want {
			t.Fatalf("%s=%q want=%q", name, got, want)
		}
	}
	unauthorized := httptest.NewRequest(http.MethodGet, "/v1/file-transfers/pending", nil)
	unauthorized.Host = request.Host
	recorder = httptest.NewRecorder()
	policy.ServeHTTP(recorder, unauthorized)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status=%d", recorder.Code)
	}
}

func TestHTTP3AbsoluteHTTPSRequestTargetIsNormalized(t *testing.T) {
	config := previewConfig()
	config.HelperAccess = helperAccessFunc(func(context.Context, string) (admission.Claims, error) {
		return admission.Claims{JTI: "jti_transfer", CredentialClass: "file_transfer", ExpiresAt: time.Now().Add(time.Minute)}, nil
	})
	config.Revocations = revocationFunc(func(context.Context, admission.Claims) (bool, error) { return false, nil })
	config.RevocationCheckInterval = time.Second
	var seen *http.Request
	policy, err := New(config, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		seen = request.Clone(request.Context())
		writer.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "https://environment.runtime.example.test/v1/file-transfers", nil)
	request.Host = "environment.runtime.example.test:443"
	request.Header.Set("Authorization", "Bearer token")
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || seen == nil || seen.URL.IsAbs() || seen.URL.Path != "/v1/file-transfers" {
		t.Fatalf("status=%d request=%v", recorder.Code, seen)
	}
	for _, target := range []string{"http://environment.runtime.example.test/v1/file-transfers", "https://other.runtime.example.test/v1/file-transfers"} {
		request = httptest.NewRequest(http.MethodPost, target, nil)
		request.Host = "environment.runtime.example.test"
		recorder = httptest.NewRecorder()
		policy.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("target=%s status=%d", target, recorder.Code)
		}
	}
}

func TestHelperCredentialClassesCannotCrossCapabilityPaths(t *testing.T) {
	allowed := map[string]string{
		"file_transfer": "/v1/file-transfers", "preview_launch": "/v1/preview-launches",
		"terminal_operation": "/v1/runtime", "browser_terminal_operation": "/v1/browser-terminal",
	}
	paths := []string{"/v1/file-transfers", "/v1/preview-launches", "/v1/runtime", "/v1/browser-terminal", "/v1/unsupported-feature", "/v1/local-file-transfers", "/v1/local-file-transfers/transfer_1/content"}
	for class, ownPath := range allowed {
		for _, path := range paths {
			got := credentialAllowsHelperPath(class, http.MethodPost, path)
			if got != (path == ownPath) {
				t.Fatalf("class=%s path=%s allowed=%v", class, path, got)
			}
		}
	}
	for _, path := range paths[4:] {
		if helperAccessPath(path) {
			t.Fatalf("peer-only path became edge reachable: %s", path)
		}
	}
}

func TestInboxCredentialsAreBoundToTheirInboxPathAndMethod(t *testing.T) {
	for _, tc := range []struct {
		class, method, path string
		want                bool
	}{
		{"inbox_list", http.MethodGet, "/v1/inbox-files", true},
		{"inbox_list", http.MethodDelete, "/v1/inbox-files", false},
		{"inbox_list", http.MethodGet, "/v1/inbox-files/0123456789abcdef", false},
		{"inbox_read", http.MethodGet, "/v1/inbox-files/0123456789abcdef", true},
		{"inbox_read", http.MethodDelete, "/v1/inbox-files/0123456789abcdef", false},
		{"inbox_read", http.MethodGet, "/v1/inbox-files", false},
		{"inbox_delete", http.MethodDelete, "/v1/inbox-files/0123456789abcdef", true},
		{"inbox_delete", http.MethodGet, "/v1/inbox-files/0123456789abcdef", false},
		{"inbox_hold", http.MethodPost, "/v1/inbox-files/0123456789abcdef", true},
		{"inbox_hold", http.MethodGet, "/v1/inbox-files/0123456789abcdef", false},
		{"inbox_read", http.MethodPost, "/v1/inbox-files/0123456789abcdef", false},
		{"inbox_hold", http.MethodPost, "/v1/inbox-files", false},
		{"preview_launch", http.MethodGet, "/v1/inbox-files", false},
		{"tunnel_create", http.MethodPost, "/v1/tunnel-creates", true},
		{"tunnel_create", http.MethodGet, "/v1/tunnel-creates", false},
		{"tunnel_create", http.MethodPost, "/v1/preview-launches", false},
		{"preview_launch", http.MethodPost, "/v1/tunnel-creates", false},
		{"file_transfer", http.MethodGet, "/v1/inbox-files/0123456789abcdef", false},
		{"terminal_operation", http.MethodGet, "/v1/inbox-files", false},
		{"inbox_read", http.MethodGet, "/v1/preview-launches", false},
		{"inbox_list", http.MethodGet, "/v1/runtime", false},
	} {
		if got := credentialAllowsHelperPath(tc.class, tc.method, tc.path); got != tc.want {
			t.Errorf("%s %s %s: allowed=%v want %v", tc.class, tc.method, tc.path, got, tc.want)
		}
	}
	for _, path := range []string{"/v1/inbox-files", "/v1/inbox-files/0123456789abcdef"} {
		if !helperAccessPath(path) {
			t.Errorf("%s is not edge reachable", path)
		}
	}
	if helperAccessPath("/v1/inbox-filesx") || helperAccessPath("/v1/inbox") {
		t.Error("a lookalike path became edge reachable")
	}
}

func TestHelperAccessRequiresCredentialAndCancelsWhenRevoked(t *testing.T) {
	var revoked atomic.Bool
	config := previewConfig()
	config.HelperAccess = helperAccessFunc(func(_ context.Context, token string) (admission.Claims, error) {
		if token != "signed-test-credential" {
			return admission.Claims{}, errors.New("invalid")
		}
		return admission.Claims{JTI: "jti_stream", EnvironmentID: "env_stream", CredentialClass: "terminal_operation", ExpiresAt: time.Now().Add(time.Minute)}, nil
	})
	config.Revocations = revocationFunc(func(context.Context, admission.Claims) (bool, error) { return revoked.Load(), nil })
	config.RevocationCheckInterval = time.Millisecond
	cancelled := make(chan struct{})
	policy, err := New(config, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		close(cancelled)
	}))
	if err != nil {
		t.Fatal(err)
	}
	missing := httptest.NewRequest(http.MethodGet, "/v1/runtime", nil)
	missing.Host = "environment.runtime.example.test"
	missingRecorder := httptest.NewRecorder()
	policy.ServeHTTP(missingRecorder, missing)
	if missingRecorder.Code != http.StatusUnauthorized {
		t.Fatalf("missing credential status=%d", missingRecorder.Code)
	}
	request := httptest.NewRequest(http.MethodGet, "/v1/runtime", nil)
	request.Host = "environment.runtime.example.test"
	request.Header.Set("Authorization", "Bearer signed-test-credential")
	done := make(chan struct{})
	go func() {
		policy.ServeHTTP(httptest.NewRecorder(), request)
		close(done)
	}()
	revoked.Store(true)
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("revoked helper stream was not cancelled")
	}
	<-done
}

func policyRouteRule(id, host, matchType, pathPrefix string, priority int) route.RouteRule {
	rule := route.RouteRule{ID: id, Kind: route.PreviewHTTPSWSS, MatchType: matchType, Hostname: host, PathPrefix: pathPrefix, Priority: priority, Target: "127.0.0.1:8080", OriginScheme: "http", ObservedState: "ready"}
	if matchType == route.MatchOneLabelWildcard {
		rule.Hostname = ""
		rule.WildcardSuffix = host
	}
	return rule
}

func TestPolicyUsesGenerationMatcherAndReplacesUntrustedForwarding(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	rules := []route.RouteRule{
		policyRouteRule("wild", "example.test", route.MatchOneLabelWildcard, "/", 100),
		policyRouteRule("exact", "app.example.test", route.MatchExact, "/", 100),
		policyRouteRule("api", "app.example.test", route.MatchExact, "/api", 100),
	}
	if err := routes.ApplyGeneration(context.Background(), 1, rules, func(_ context.Context, got []route.RouteRule) error {
		if len(got) != len(rules) || got[0].ID != "api" || got[0].PathPrefix != "/api" {
			return errors.New("candidate was not normalized")
		}
		return nil
	}, time.Second); err != nil {
		t.Fatal(err)
	}
	var seen *http.Request
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: routes, RequestID: func() string { return "request_fixed" }}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "https://APP.EXAMPLE.TEST/api/v1", nil)
	request.Host = "APP.EXAMPLE.TEST"
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("Forwarded", "for=attacker")
	request.Header.Set("X-Forwarded-For", "198.51.100.9")
	request.Header.Set("X-Request-ID", "attacker-request")
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || seen == nil {
		t.Fatalf("status=%d seen=%v", recorder.Code, seen)
	}
	match, ok := RouteMatchFromContext(seen.Context())
	if !ok || match.Rule.ID != "api" || match.Generation != 1 || match.Host != "app.example.test" {
		t.Fatalf("route match = %+v, present=%v", match, ok)
	}
	if seen.Host != "APP.EXAMPLE.TEST" {
		t.Fatalf("public Host was rewritten: %q", seen.Host)
	}
	if seen.Header.Get("Forwarded") != "for=192.0.2.1;proto=https;host=app.example.test" || seen.Header.Get("X-Forwarded-For") != "192.0.2.1" || seen.Header.Get("X-Forwarded-Host") != "app.example.test" || seen.Header.Get("X-Request-ID") != "request_fixed" {
		t.Fatalf("trusted forwarding = %v", seen.Header)
	}

	called := false
	policy, err = New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: routes}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	if err != nil {
		t.Fatal(err)
	}
	unknown := httptest.NewRequest(http.MethodGet, "https://unknown.preview.example.test/", nil)
	unknown.Host = "unknown.preview.example.test"
	recorder = httptest.NewRecorder()
	policy.ServeHTTP(recorder, unknown)
	if recorder.Code != http.StatusNotFound || called {
		t.Fatalf("unowned route status=%d called=%t", recorder.Code, called)
	}
}

func TestPolicyAppliesExplicitHostOverrideOnly(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	rule := policyRouteRule("override", "public.example.test", route.MatchExact, "/", 1)
	rule.HostOverride = "origin.internal:8443"
	activate := func() {
		if err := routes.ApplyGeneration(context.Background(), 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	activate()
	var seen *http.Request
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: routes}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Clone(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "https://public.example.test/", nil)
	request.Host = "public.example.test"
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	match, ok := RouteMatchFromContext(seen.Context())
	if recorder.Code != http.StatusNoContent || seen == nil || !ok || match.Host != "public.example.test" || seen.Host != "origin.internal:8443" {
		t.Fatalf("status=%d seen=%v match=%+v present=%v", recorder.Code, seen, match, ok)
	}
}

func TestPolicyGenerationHandoffDrainsActiveRequest(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	oldRule := policyRouteRule("old", "app.example.test", route.MatchExact, "/", 1)
	if err := routes.ApplyGeneration(context.Background(), 1, []route.RouteRule{oldRule}, func(context.Context, []route.RouteRule) error { return nil }, time.Second); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	oldFinished := make(chan struct{})
	var calls atomic.Int32
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: routes}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		match, _ := RouteMatchFromContext(r.Context())
		if match.Rule.ID == "old" {
			close(entered)
			<-r.Context().Done()
			close(oldFinished)
			return
		}
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	oldContext, cancelOld := context.WithCancel(context.Background())
	defer cancelOld()
	oldRequest := httptest.NewRequest(http.MethodGet, "https://app.example.test/", nil).WithContext(oldContext)
	oldRequest.Host = "app.example.test"
	go policy.ServeHTTP(httptest.NewRecorder(), oldRequest)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("old request did not enter handler")
	}
	newRule := policyRouteRule("new", "app.example.test", route.MatchExact, "/", 1)
	activation := make(chan error, 1)
	go func() {
		activation <- routes.ApplyGeneration(context.Background(), 2, []route.RouteRule{newRule}, func(context.Context, []route.RouteRule) error { return nil }, time.Second)
	}()
	deadline := time.Now().Add(time.Second)
	for routes.Generation() != 2 {
		if time.Now().After(deadline) {
			t.Fatal("new generation was not promoted")
		}
		time.Sleep(time.Millisecond)
	}
	newRequest := httptest.NewRequest(http.MethodGet, "https://app.example.test/", nil)
	newRequest.Host = "app.example.test"
	newRecorder := httptest.NewRecorder()
	policy.ServeHTTP(newRecorder, newRequest)
	if newRecorder.Code != http.StatusNoContent || calls.Load() != 1 {
		t.Fatalf("new request status=%d calls=%d", newRecorder.Code, calls.Load())
	}
	select {
	case err := <-activation:
		t.Fatalf("handoff completed before old cancellation: %v", err)
	default:
	}
	cancelOld()
	select {
	case <-oldFinished:
	case <-time.After(time.Second):
		t.Fatal("old request did not stop")
	}
	select {
	case err := <-activation:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("handoff did not finish after old request stopped")
	}
}

func TestPolicyFenceClosesOnlyAffectedHTTPStreams(t *testing.T) {
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	affected := policyRouteRule("affected", "affected.example.test", route.MatchExact, "/", 1)
	affected.RouteID, affected.AccountID, affected.TunnelID = "route_affected", "account_1", "tunnel_1"
	unaffected := policyRouteRule("unaffected", "unaffected.example.test", route.MatchExact, "/", 1)
	unaffected.RouteID, unaffected.AccountID, unaffected.TunnelID = "route_unaffected", "account_1", "tunnel_1"
	if err := routes.ApplyGeneration(context.Background(), 1, []route.RouteRule{affected, unaffected}, func(context.Context, []route.RouteRule) error { return nil }, time.Second); err != nil {
		t.Fatal(err)
	}
	affectedStarted, unaffectedStarted := make(chan struct{}), make(chan struct{})
	affectedDone, unaffectedDone := make(chan struct{}), make(chan struct{})
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: routes}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		match, ok := RouteMatchFromContext(r.Context())
		if !ok {
			t.Error("request lost route match")
			return
		}
		if r.URL.Path == "/stream" {
			switch match.Rule.RouteID {
			case affected.RouteID:
				close(affectedStarted)
				<-r.Context().Done()
				close(affectedDone)
			case unaffected.RouteID:
				close(unaffectedStarted)
				<-r.Context().Done()
				close(unaffectedDone)
			}
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	serve := func(host string, requestContext context.Context) {
		request := httptest.NewRequest(http.MethodGet, "https://"+host+"/stream", nil).WithContext(requestContext)
		request.Host = host
		policy.ServeHTTP(httptest.NewRecorder(), request)
	}
	otherContext, cancelOther := context.WithCancel(context.Background())
	defer cancelOther()
	go serve(affected.Hostname, context.Background())
	go serve(unaffected.Hostname, otherContext)
	for _, started := range []<-chan struct{}{affectedStarted, unaffectedStarted} {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("existing HTTP stream did not start")
		}
	}
	if err := routes.StageGeneration(2, []route.RouteRule{unaffected}); err != nil {
		t.Fatal(err)
	}
	if err := routes.MarkGenerationReady(2); err != nil {
		t.Fatal(err)
	}
	if err := routes.ActivateGenerationFencedRoutes(context.Background(), 2, []route.RouteIdentity{{AccountID: "account_1", TunnelID: "tunnel_1", RouteID: affected.RouteID}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-affectedDone:
	case <-time.After(time.Second):
		t.Fatal("affected HTTP handler did not stop after policy fence")
	}
	select {
	case <-unaffectedDone:
		t.Fatal("unaffected HTTP handler was stopped by policy fence")
	default:
	}
	newRequest := httptest.NewRequest(http.MethodGet, "https://"+unaffected.Hostname+"/new", nil)
	newRequest.Host = unaffected.Hostname
	newRecorder := httptest.NewRecorder()
	policy.ServeHTTP(newRecorder, newRequest)
	if newRecorder.Code != http.StatusNoContent {
		t.Fatalf("unaffected route status after fence = %d", newRecorder.Code)
	}
	cancelOther()
	select {
	case <-unaffectedDone:
	case <-time.After(time.Second):
		t.Fatal("unaffected HTTP handler did not stop after its own client disconnected")
	}
}

func TestEstablishedHelperAccessSurvivesCredentialExpiry(t *testing.T) {
	var revoked atomic.Bool
	config := previewConfig()
	config.HelperAccess = helperAccessFunc(func(context.Context, string) (admission.Claims, error) {
		return admission.Claims{JTI: "jti_expiring_stream", EnvironmentID: "env_stream", CredentialClass: "terminal_operation", ExpiresAt: time.Now().Add(5 * time.Millisecond)}, nil
	})
	config.Revocations = revocationFunc(func(context.Context, admission.Claims) (bool, error) { return revoked.Load(), nil })
	config.RevocationCheckInterval = time.Millisecond
	cancelled := make(chan struct{})
	policy, err := New(config, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		close(cancelled)
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/v1/runtime", nil)
	request.Host = "environment.runtime.example.test"
	request.Header.Set("Authorization", "Bearer signed-test-credential")
	done := make(chan struct{})
	go func() {
		policy.ServeHTTP(httptest.NewRecorder(), request)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	select {
	case <-cancelled:
		t.Fatal("established helper stream was cancelled at credential expiry")
	default:
	}
	revoked.Store(true)
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("established helper stream was not cancelled after revocation")
	}
	<-done
}

func TestGatewayClosesUpgradedHelperConnectionWhenRevoked(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer connection.Close()
		_, _ = buffer.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		if err := buffer.Flush(); err != nil {
			t.Error(err)
			return
		}
		_, _ = io.Copy(io.Discard, connection)
	}))
	defer upstream.Close()

	var revoked atomic.Bool
	config := previewConfig()
	config.Readiness = routeReadinessFunc(func(string) (string, string, string, bool) {
		return "runtime_https_wss", "ready", "", true
	})
	config.HelperAccess = helperAccessFunc(func(_ context.Context, token string) (admission.Claims, error) {
		if token != "signed-test-credential" {
			return admission.Claims{}, errors.New("invalid")
		}
		return admission.Claims{JTI: "jti_stream", EnvironmentID: "env_stream", CredentialClass: "terminal_operation", ExpiresAt: time.Now().Add(time.Minute)}, nil
	})
	config.Revocations = revocationFunc(func(context.Context, admission.Claims) (bool, error) {
		return revoked.Load(), nil
	})
	config.RevocationCheckInterval = time.Millisecond
	gateway, err := NewGatewayWithTransports(config, strings.TrimPrefix(upstream.URL, "http://"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(gateway)
	defer server.Close()

	connection, err := net.DialTimeout("tcp", strings.TrimPrefix(server.URL, "http://"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_, _ = io.WriteString(connection, "GET /v1/runtime HTTP/1.1\r\nHost: environment.runtime.example.test\r\nAuthorization: Bearer signed-test-credential\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", response.StatusCode)
	}
	revoked.Store(true)
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("revoked upgraded helper connection remained open")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("revoked upgraded helper connection did not close before deadline")
	}
}

func TestPreviewRouteStripsHelperOperationHeaders(t *testing.T) {
	var seen http.Header
	policy := policyFor(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Host = "app.preview.example.test"
	request.Header.Set("X-Paperboat-Request-ID", "req_1")
	request.Header.Set("X-Paperboat-Operation-ID", "upload_1")
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if seen.Get("X-Paperboat-Request-ID") != "" || seen.Get("X-Paperboat-Operation-ID") != "" {
		t.Fatalf("helper operation headers reached preview target: %v", seen)
	}
}

func TestRejectsHostConfusionAbsoluteFormAndLimits(t *testing.T) {
	called := false
	policy := policyFor(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	tests := []struct {
		host, target string
		header       bool
		body         int
		want         int
	}{
		{"preview.example.test", "/", false, 0, http.StatusNotFound},
		{"a.b.preview.example.test", "/", false, 0, http.StatusNotFound},
		{"evilpreview.example.test", "/", false, 0, http.StatusNotFound},
		{"app.preview.example.test", "http://other.test/", false, 0, http.StatusNotFound},
		{"app.preview.example.test", "/", true, 0, http.StatusRequestHeaderFieldsTooLarge},
		{"app.preview.example.test", "/", false, 2048, http.StatusRequestEntityTooLarge},
	}
	for _, test := range tests {
		request := httptest.NewRequest(http.MethodPost, test.target, strings.NewReader(strings.Repeat("x", test.body)))
		request.Host = test.host
		if test.header {
			request.Header.Set("X-Large", strings.Repeat("x", 5000))
		}
		recorder := httptest.NewRecorder()
		policy.ServeHTTP(recorder, request)
		if recorder.Code != test.want {
			t.Fatalf("%s status = %d, want %d", test.host, recorder.Code, test.want)
		}
	}
	if called {
		t.Fatal("rejected request reached target")
	}
}

func TestCancellationAndStreamingInterfacesPassThrough(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	policy := policyFor(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !errors.Is(r.Context().Err(), context.Canceled) {
			t.Fatalf("context = %v", r.Context().Err())
		}
		if _, ok := w.(http.Flusher); !ok {
			t.Fatal("flusher unavailable")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: ready\n\n"))
		w.(http.Flusher).Flush()
	}))
	request := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	request.Host = "app.preview.example.test"
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Body.String() != "data: ready\n\n" || !recorder.Flushed {
		t.Fatalf("stream = %q flushed=%v", recorder.Body.String(), recorder.Flushed)
	}
}

func TestWebSocketUpgradeIsPreserved(t *testing.T) {
	policy := policyFor(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Connection") != "Upgrade" || r.Header.Get("Upgrade") != "websocket" {
			t.Fatalf("upgrade headers = %v", r.Header)
		}
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	request := httptest.NewRequest(http.MethodGet, "/socket", nil)
	request.Host = "app.preview.example.test"
	request.Header.Set("Connection", "keep-alive, Upgrade")
	request.Header.Set("Upgrade", "websocket")
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestPreviewReadinessResponses(t *testing.T) {
	for _, tc := range []struct {
		state, reason string
		status        int
		retry         bool
	}{
		{"registering", "", http.StatusServiceUnavailable, true},
		{"degraded", "target_unhealthy", http.StatusBadGateway, false},
		{"offline", "", http.StatusServiceUnavailable, true},
		{"expired", "", http.StatusGone, false},
		{"removed", "", http.StatusNotFound, false},
	} {
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Fatal("readiness failure reached proxy") })
		policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Readiness: readinessFunc(func(string) (string, string, bool) { return tc.state, tc.reason, true })}, next)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "app.preview.example.test"
		policy.ServeHTTP(rec, req)
		if rec.Code != tc.status || rec.Header().Get("X-Robots-Tag") != "noindex, nofollow, noarchive" {
			t.Fatalf("%s/%s status=%d headers=%v", tc.state, tc.reason, rec.Code, rec.Header())
		}
		if tc.retry != (rec.Header().Get("Retry-After") != "") {
			t.Fatalf("%s retry header=%q", tc.state, rec.Header().Get("Retry-After"))
		}
	}
}

func TestChunkedBodyLimitAndUntrustedForwarding(t *testing.T) {
	policy := policyFor(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Forwarded-For") != "191.0.2.1" {
			t.Fatalf("spoofed client IP trusted: %s", r.Header.Get("X-Forwarded-For"))
		}
		_, err := io.ReadAll(r.Body)
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) {
			t.Fatalf("body error = %v", err)
		}
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	}))
	request := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(strings.Repeat("x", 2048)))
	request.Host = "app.preview.example.test"
	request.ContentLength = -1
	request.RemoteAddr = "191.0.2.1:1234"
	request.Header.Set("X-Forwarded-For", "203.0.113.9")
	recorder := httptest.NewRecorder()
	policy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestConfiguredBodyLimitIsEnforcedByGateway(t *testing.T) {
	config := previewConfig()
	config.MaxBodyBytes = 8
	config.Readiness = readinessFunc(func(string) (string, string, bool) { return "ready", "", true })
	gateway, err := New(config, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, readErr := io.ReadAll(r.Body)
		var tooLarge *http.MaxBytesError
		if !errors.As(readErr, &tooLarge) {
			t.Fatalf("body error = %v", readErr)
		}
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "https://app.preview.example.test/upload", strings.NewReader("123456789"))
	request.ContentLength = -1
	recorder := httptest.NewRecorder()
	gateway.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestFormatForwardedUsesSafeAddressForms(t *testing.T) {
	tests := []struct {
		clientIP, host, want string
	}{
		{"198.51.100.1", "app.example.test", "for=198.51.100.1;proto=https;host=app.example.test"},
		{"2001:db8::1", "app.example.test", "for=\"[2001:db8::1]\";proto=https;host=app.example.test"},
		{"attacker;proto=http", "app.example.test", "for=_;proto=https;host=app.example.test"},
		{"198.51.100.1", "bad;host", "for=198.51.100.1;proto=https;host=_"},
	}
	for _, test := range tests {
		if got := formatForwarded(test.clientIP, test.host); got != test.want {
			t.Fatalf("formatForwarded(%q,%q) = %q, want %q", test.clientIP, test.host, got, test.want)
		}
	}
}

// (PLAN 3b, first-preview miss): a request to a preview the server admitted on this edge
// waits for its carrier route instead of getting a 404; one that does not attach in time gets a
// 503 the caller can retry, and an unknown preview still gets an immediate 404.
func TestAdmittedPreviewWaitsForItsRouteInsteadOfNotFound(t *testing.T) {
	var ready atomic.Bool
	var reached atomic.Int32
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024,
		Readiness: readinessFunc(func(host string) (string, string, bool) {
			if host == "fresh.preview.example.test" && ready.Load() {
				return "ready", "", true
			}
			return "", "", false
		}),
		PreviewPending: func(host string) bool { return host != "unknown.preview.example.test" },
	}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Add(1); w.WriteHeader(http.StatusNoContent) }))
	if err != nil {
		t.Fatal(err)
	}
	serve := func(host string) (*httptest.ResponseRecorder, time.Duration) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Host = host
		started := time.Now()
		policy.ServeHTTP(recorder, request)
		return recorder, time.Since(started)
	}
	time.AfterFunc(200*time.Millisecond, func() { ready.Store(true) })
	if got, took := serve("fresh.preview.example.test"); got.Code != http.StatusNoContent || reached.Load() != 1 || took < 150*time.Millisecond {
		t.Fatalf("admitted preview: status %d after %s, reached %d", got.Code, took, reached.Load())
	}
	if got, took := serve("unknown.preview.example.test"); got.Code != http.StatusNotFound || took > 100*time.Millisecond {
		t.Fatalf("unknown preview: status %d after %s", got.Code, took)
	}
	got, took := serve("stuck.preview.example.test")
	if got.Code != http.StatusServiceUnavailable || got.Header().Get("X-Paperboat-Error") != "preview_starting" || got.Header().Get("Retry-After") != "1" || took < previewStartingWait || reached.Load() != 1 {
		t.Fatalf("preview that never attaches: status %d %q after %s", got.Code, got.Header().Get("X-Paperboat-Error"), took)
	}
}

// A public tunnel keeps the app's own framing and referrer choices and is indexable; a preview is never
// indexed; a gated route always gets the strict set; the origin's Alt-Svc never reaches the browser.
func TestAppResponseHeadersRespectPublicApps(t *testing.T) {
	app := func() http.Header {
		return http.Header{"X-Frame-Options": {"SAMEORIGIN"}, "Referrer-Policy": {"strict-origin"}, "Alt-Svc": {`h3=":443"`}, "X-Robots-Tag": {"index"}}
	}
	public := app()
	appResponseHeaders(public, false, false)
	if public.Get("X-Frame-Options") != "SAMEORIGIN" || public.Get("Referrer-Policy") != "strict-origin" || public.Get("X-Robots-Tag") != "index" || public.Get("Alt-Svc") != "" {
		t.Fatalf("public tunnel headers = %v", public)
	}
	preview := app()
	appResponseHeaders(preview, false, true)
	if preview.Get("X-Robots-Tag") != "noindex, nofollow, noarchive" || preview.Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("public preview headers = %v", preview)
	}
	gated := app()
	appResponseHeaders(gated, true, false)
	if gated.Get("X-Frame-Options") != "DENY" || gated.Get("Referrer-Policy") != "no-referrer" || len(gated.Values("X-Frame-Options")) != 1 {
		t.Fatalf("gated headers = %v", gated)
	}
	bare := http.Header{}
	appResponseHeaders(bare, false, false)
	if bare.Get("X-Frame-Options") != "DENY" || bare.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("defaults for an app that sets none = %v", bare)
	}
	embeddable := http.Header{"Content-Security-Policy": {"frame-ancestors https://grafana.example.test"}}
	appResponseHeaders(embeddable, false, false)
	if embeddable.Get("X-Frame-Options") != "" {
		t.Fatalf("X-Frame-Options overrode the app's frame-ancestors: %v", embeddable)
	}
}

// The agent names why the origin failed; the visitor sees that failure, not one generic 502.
func TestOriginFailureFromTheAgentNamesTheCause(t *testing.T) {
	for code, want := range map[string]int{"refused": http.StatusBadGateway, "timeout": http.StatusGatewayTimeout, "tls": http.StatusBadGateway, "certificate_changed": http.StatusBadGateway} {
		proxy := &httputil.ReverseProxy{Rewrite: rewriteToCarrier, Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			return nil, originFailure(code)
		})}
		configureProxyDiagnostics(proxy, nil)
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://app.example.test/", nil))
		if recorder.Code != want || recorder.Header().Get("X-Paperboat-Error") != "origin_"+code {
			t.Errorf("%s: status=%d error=%q", code, recorder.Code, recorder.Header().Get("X-Paperboat-Error"))
		}
	}
}

// Edge abuse plan 3.5: an address the owner's IP lists refuse gets 403 ip_restricted before anything
// reaches the origin; other addresses pass.
func TestOwnerIPRulesRefuseBeforeTheOrigin(t *testing.T) {
	reached := 0
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024,
		Readiness: readinessFunc(func(string) (string, string, bool) { return "ready", "", true }),
		AddressAllowed: func(host, address string) bool {
			return host == "app.preview.example.test" && address == "198.51.100.7"
		},
	}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
	if err != nil {
		t.Fatal(err)
	}
	serve := func(address string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Host, request.RemoteAddr = "app.preview.example.test", address+":5555"
		policy.ServeHTTP(recorder, request)
		return recorder
	}
	if refused := serve("203.0.113.9"); refused.Code != http.StatusForbidden || refused.Header().Get("X-Paperboat-Error") != "ip_restricted" || reached != 0 {
		t.Fatalf("refused address: %d %q reached=%d", refused.Code, refused.Header().Get("X-Paperboat-Error"), reached)
	}
	if allowed := serve("198.51.100.7"); allowed.Code == http.StatusForbidden || reached != 1 {
		t.Fatalf("allowed address: %d reached=%d", allowed.Code, reached)
	}
}

// Every code a host can send in X-Paperboat-Origin-Failure has its own page, not the generic one.
func TestOriginFailurePageForEveryHostCode(t *testing.T) {
	_, generic := originFailure("not_a_code").page()
	for _, code := range []string{connectorprotocol.OriginRefused, connectorprotocol.OriginTimeout, connectorprotocol.OriginTLS, connectorprotocol.OriginCertificateChanged, connectorprotocol.OriginUnreachable} {
		status, page := originFailure(code).page()
		if status < 500 || page == "" {
			t.Errorf("code %q: status=%d page=%q", code, status, page)
		}
		if page == generic && code != connectorprotocol.OriginUnreachable {
			t.Errorf("code %q falls through to the generic page", code)
		}
	}
}

// A preview whose live carrier dropped (its host restarted, its network blinked) while the held ingress snapshot still
// admits the name is an app that is reconnecting: the request waits, then gets a retryable 503 (never a 404), and is
// served again once the carrier is back. A name the snapshot never admitted is still an immediate 404.
func TestAdmittedPreviewWithoutItsCarrierIsReconnectingNotNotFound(t *testing.T) {
	var attached atomic.Bool
	var reached atomic.Int32
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024,
		Readiness: readinessFunc(func(host string) (string, string, bool) {
			if host == "app.preview.example.test" && attached.Load() {
				return "ready", "", true
			}
			return "", "", false
		}),
		PreviewAdmitted: func(host string) bool { return host == "app.preview.example.test" },
	}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Add(1); w.WriteHeader(http.StatusNoContent) }))
	if err != nil {
		t.Fatal(err)
	}
	serve := func(host string) (*httptest.ResponseRecorder, time.Duration) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Host = host
		started := time.Now()
		policy.ServeHTTP(recorder, request)
		return recorder, time.Since(started)
	}
	got, took := serve("app.preview.example.test")
	if got.Code != http.StatusServiceUnavailable || got.Header().Get("X-Paperboat-Error") != "preview_reconnecting" || got.Header().Get("Retry-After") != "2" || took < previewStartingWait || reached.Load() != 0 {
		t.Fatalf("admitted preview without a carrier: status %d %q Retry-After %q after %s", got.Code, got.Header().Get("X-Paperboat-Error"), got.Header().Get("Retry-After"), took)
	}
	if !strings.Contains(got.Body.String(), "reconnecting") {
		t.Fatalf("the page does not say the app is reconnecting: %s", got.Body.String())
	}
	if unknown, took := serve("gone.preview.example.test"); unknown.Code != http.StatusNotFound || took > 100*time.Millisecond {
		t.Fatalf("a name the snapshot does not admit: status %d after %s", unknown.Code, took)
	}
	time.AfterFunc(200*time.Millisecond, func() { attached.Store(true) })
	if back, _ := serve("app.preview.example.test"); back.Code != http.StatusNoContent || reached.Load() != 1 {
		t.Fatalf("after the carrier is back: status %d, reached %d", back.Code, reached.Load())
	}
}

// The production wiring has a route matcher: a preview whose carrier is gone fails the route lookup itself, so the
// admitted answer has to come from there too, not only from the readiness check after a successful lookup.
func TestAdmittedPreviewWithNoRouteMatchIsReconnectingNotNotFound(t *testing.T) {
	registry, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: NewPreviewCarrierRouteMatcher(registry),
		PreviewAdmitted: func(host string) bool { return host == "app.preview.example.test" },
	}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	serve := func(host string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Host = host
		policy.ServeHTTP(recorder, request)
		return recorder
	}
	got := serve("app.preview.example.test")
	if got.Code != http.StatusServiceUnavailable || got.Header().Get("X-Paperboat-Error") != "preview_reconnecting" || got.Header().Get("Retry-After") != "2" {
		t.Fatalf("admitted preview with no carrier: status %d %q Retry-After %q", got.Code, got.Header().Get("X-Paperboat-Error"), got.Header().Get("Retry-After"))
	}
	if unknown := serve("gone.preview.example.test"); unknown.Code != http.StatusNotFound {
		t.Fatalf("a name the snapshot does not admit: status %d", unknown.Code)
	}
}

// A preview whose owner machine sleeps keeps its lease: with no carrier its URL answers the branded "machine offline"
// page (503), not a 404 or a 502, and a name that is not listed stays a 404.
func TestOwnerOfflinePreviewWithNoCarrierAnswersTheOfflinePage(t *testing.T) {
	registry, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: NewPreviewCarrierRouteMatcher(registry),
		PreviewOwnerOffline: func(host string) bool { return host == "app.preview.example.test" },
		BrowserAccess:       &BrowserAccess{Authority: refusingBrowserAuthority{t}},
	}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	serve := func(host string, navigate bool) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Host = host
		if navigate { // a browser navigation without a session
			request.Header.Set("Sec-Fetch-Mode", "navigate")
			request.Header.Set("Sec-Fetch-Dest", "document")
		}
		policy.ServeHTTP(recorder, request)
		return recorder
	}
	// The offline page, not a sign-in redirect, for a browser visitor too.
	got := serve("app.preview.example.test", true)
	if got.Code != http.StatusServiceUnavailable || got.Header().Get("X-Paperboat-Error") != "preview_owner_offline" || !strings.Contains(got.Body.String(), "offline or asleep") || !strings.Contains(got.Body.String(), "same URL") {
		t.Fatalf("owner-offline preview: status %d %q body %q", got.Code, got.Header().Get("X-Paperboat-Error"), got.Body.String())
	}
	if unknown := serve("gone.preview.example.test", false); unknown.Code != http.StatusNotFound {
		t.Fatalf("a name that is not listed: status %d", unknown.Code)
	}
}

// refusingBrowserAuthority fails the test if a request starts browser sign-in.
type refusingBrowserAuthority struct{ t *testing.T }

func (a refusingBrowserAuthority) Lookup(context.Context, string, string, string) error {
	a.t.Error("control was asked about an owner-offline preview")
	return control.ErrBrowserDenied
}
func (a refusingBrowserAuthority) Begin(context.Context, string, string) (control.BrowserBegin, error) {
	a.t.Error("browser sign-in started for an owner-offline preview")
	return control.BrowserBegin{}, control.ErrBrowserDenied
}

func (a refusingBrowserAuthority) Redeem(context.Context, string, string, string, string, string) (control.BrowserSession, error) {
	return control.BrowserSession{}, control.ErrBrowserDenied
}

func (a refusingBrowserAuthority) Authorize(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
	return connectorprotocol.IngressDecision{}, control.ErrBrowserDenied
}

// Waiting for an admitted preview's route is bounded per name and overall: past the bound a request is answered with
// its 503 at once instead of holding a connection for previewStartingWait.
func TestAdmittedPreviewWaitsAreBounded(t *testing.T) {
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024,
		Readiness:       readinessFunc(func(string) (string, string, bool) { return "", "", false }),
		PreviewAdmitted: func(host string) bool { return strings.HasSuffix(host, ".preview.example.test") },
	}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	serve := func(host string) (int, time.Duration) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Host = host
		started := time.Now()
		policy.ServeHTTP(recorder, request)
		return recorder.Code, time.Since(started)
	}
	var releases []func()
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	for i := 0; i < previewWaitPerName; i++ {
		release, ok := policy.previewWaits.acquire("busy.preview.example.test", true)
		if !ok {
			t.Fatalf("waiter %d refused below the per-name bound", i)
		}
		releases = append(releases, release)
	}
	if code, took := serve("busy.preview.example.test"); code != http.StatusServiceUnavailable || took > time.Second {
		t.Fatalf("per-name bound reached: status %d after %s, want an immediate 503", code, took)
	}
	for i := 0; policy.previewWaits.total < previewWaitMax; i++ {
		release, ok := policy.previewWaits.acquire(fmt.Sprintf("n%d.preview.example.test", i), true)
		if !ok {
			t.Fatalf("name %d refused below the overall bound", i)
		}
		releases = append(releases, release)
	}
	if code, took := serve("fresh.preview.example.test"); code != http.StatusServiceUnavailable || took > time.Second {
		t.Fatalf("overall bound reached: status %d after %s, want an immediate 503", code, took)
	}
}

// A name the server withheld for its own failure answers 503 control_unavailable, before the offline page and
// sign-in, never the 404 of a name that does not exist; an unlisted name still gets its 404.
func TestServerWithheldNameAnswersUnavailableNotNotFound(t *testing.T) {
	registry, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: NewPreviewCarrierRouteMatcher(registry),
		ServerWithheld:      func(host string) bool { return host == "app.preview.example.test" },
		PreviewOwnerOffline: func(host string) bool { return host == "app.preview.example.test" },
		BrowserAccess:       &BrowserAccess{Authority: refusingBrowserAuthority{t}},
	}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"app.preview.example.test", "gone.preview.example.test"} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Host = host
		if host == "app.preview.example.test" { // a browser navigation: the 503 comes before sign-in
			request.Header.Set("Sec-Fetch-Mode", "navigate")
			request.Header.Set("Sec-Fetch-Dest", "document")
		}
		policy.ServeHTTP(recorder, request)
		if host == "gone.preview.example.test" {
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("unlisted name: status %d", recorder.Code)
			}
			continue
		}
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("X-Paperboat-Error") != "control_unavailable" {
			t.Fatalf("server-withheld name: status %d %q body %q", recorder.Code, recorder.Header().Get("X-Paperboat-Error"), recorder.Body.String())
		}
	}
}

// conflictingRoutes answers every name with an ambiguous match: the edge's own route state is broken.
type conflictingRoutes struct{}

func (conflictingRoutes) Match(string, string) (route.RouteMatch, error) {
	return route.RouteMatch{}, route.ErrMatchConflict
}

func (conflictingRoutes) Acquire(context.Context, string, string) (*route.StreamLease, route.RouteMatch, error) {
	return nil, route.RouteMatch{}, route.ErrMatchConflict
}

// A name the edge's own route state cannot resolve (two routes claim it) was answered 404 like a name that does not
// exist. It is a 503 with a reference, and the failure goes to the reporter as the edge's own (stage route_match).
func TestRouteConflictIsAnInternalFailureNotNotFound(t *testing.T) {
	var reported []error
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test",
		MaxHeaderBytes: 4096, MaxBodyBytes: 1024, Routes: conflictingRoutes{},
		OnFailure: func(_ context.Context, err error) { reported = append(reported, err) },
	}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Host = "app.preview.example.test"
	policy.ServeHTTP(recorder, request)
	var internal reporting.InternalFailure
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("X-Paperboat-Reference") == "" {
		t.Fatalf("route conflict: status %d headers %v", recorder.Code, recorder.Header())
	}
	if len(reported) != 1 || !errors.As(reported[0], &internal) || internal.Stage != "route_match" || !errors.Is(reported[0], route.ErrMatchConflict) {
		t.Fatalf("reported = %v", reported)
	}
}
