package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func tunnelTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return New(server.URL, config.Credential{AccessToken: "client-token"}, server.Client())
}

func TestValidatePublicTCPRouteRequiresReservedEndpoint(t *testing.T) {
	route := TunnelRoute{Schema: TunnelV1Schema, Kind: "route", ID: "route_tcp_1", TunnelID: "tun_1", Name: "postgres", Protocol: "tcp", HostMatch: TunnelRouteHostMatch{Type: "managed_exact", Hostname: "123e4567-e89b-42d3-a456-426614174000.tunnels.example.test"}, Origin: TunnelRouteOrigin{Scheme: "tcp", Address: "127.0.0.1:5432"}, ConnectTimeoutMS: 10000, IdleTimeoutMS: 300000, MaxConcurrentStreams: 128, DesiredState: "active", Generation: 1, ETag: `"route:route_tcp_1:1"`, PublicTCPListenerID: "listener_1", PublicTCPPort: 24567}
	if err := validateRoute(route); err != nil {
		t.Fatalf("valid public TCP route rejected: %v", err)
	}
	route.PublicTCPListenerID = ""
	if err := validateRoute(route); !errors.Is(err, ErrUnsafeTunnelResponse) {
		t.Fatalf("missing listener error=%v", err)
	}
}

func TestValidatePublicUDPRoute(t *testing.T) {
	route := TunnelRoute{Schema: TunnelV1Schema, Kind: "route", ID: "route_udp_1", TunnelID: "tun_1", Name: "game", Protocol: "udp", HostMatch: TunnelRouteHostMatch{Type: "managed_exact", Hostname: "123e4567-e89b-42d3-a456-426614174000.tunnels.example.test"}, Origin: TunnelRouteOrigin{Scheme: "udp", Address: "127.0.0.1:19132"}, ConnectTimeoutMS: 10000, IdleTimeoutMS: 300000, MaxConcurrentStreams: 128, DesiredState: "active", Generation: 1, ETag: `"route:route_udp_1:1"`, PublicTCPListenerID: "listener_1", PublicUDPPort: 24567, ProxyProtocol: "every"}
	if err := validateRoute(route); err != nil {
		t.Fatalf("valid public UDP route rejected: %v", err)
	}
	for name, change := range map[string]func(*TunnelRoute){
		"no port":           func(r *TunnelRoute) { r.PublicUDPPort = 0 },
		"a TCP port":        func(r *TunnelRoute) { r.PublicTCPPort = 24567 },
		"a TCP origin":      func(r *TunnelRoute) { r.Origin.Scheme = "tcp" },
		"another protocol":  func(r *TunnelRoute) { r.Protocol = "tcp" },
		"an unknown header": func(r *TunnelRoute) { r.ProxyProtocol = "always" },
	} {
		bad := route
		change(&bad)
		if err := validateRoute(bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A TLS passthrough route is served by the edge's shared port 443 listener, as the server's resources schema says.
func TestValidateTLSPassthroughRouteUsesTheSharedListener(t *testing.T) {
	route := TunnelRoute{Schema: TunnelV1Schema, Kind: "route", ID: "route_tls_1", TunnelID: "tun_1", Name: "tls1", Protocol: "tls", HostMatch: TunnelRouteHostMatch{Type: "managed_exact", Hostname: "clever-peach-shore-1646.example.test"}, Origin: TunnelRouteOrigin{Scheme: "tcp", Address: "127.0.0.1:47812"}, ConnectTimeoutMS: 10000, IdleTimeoutMS: 300000, MaxConcurrentStreams: 128, DesiredState: "active", Generation: 1, ETag: `"route:route_tls_1:1"`, PublicTCPListenerID: "listener_tls_443", PublicTCPPort: 443}
	if err := validateRoute(route); err != nil {
		t.Fatalf("valid TLS passthrough route rejected: %v", err)
	}
	for name, change := range map[string]func(*TunnelRoute){
		"other listener": func(r *TunnelRoute) { r.PublicTCPListenerID = "listener_1" },
		"other port":     func(r *TunnelRoute) { r.PublicTCPPort = 24567 },
		"no listener":    func(r *TunnelRoute) { r.PublicTCPListenerID, r.PublicTCPPort = "", 0 },
	} {
		bad := route
		change(&bad)
		if err := validateRoute(bad); !errors.Is(err, ErrUnsafeTunnelResponse) {
			t.Errorf("%s: error=%v", name, err)
		}
	}
}

func validTunnelHealthTestValue() TunnelHealth {
	dimension := TunnelHealthDimension{Status: "healthy", Code: "ready"}
	return TunnelHealth{Schema: TunnelV1Schema, Kind: "health", ResourceKind: "tunnel", ResourceID: "tun_1", OverallCode: "ready", Summary: "Tunnel is ready.", Since: time.Unix(1, 0).UTC(), Dimensions: tunnelv1.HealthDimensions{Service: dimension, Edge: dimension, Config: dimension, Route: dimension, Origin: dimension, DNS: dimension, Certificate: dimension, Access: dimension, Update: dimension}}
}

func TestTunnelStatusV1StrictSchemaAndTypedAuthFailure(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) { writeTunnelTestData(t, w, validTunnelHealthTestValue()) })
		out, err := client.TunnelStatusV1(context.Background(), "tun_1")
		if err != nil || out.OverallCode != "ready" {
			t.Fatalf("out=%#v err=%v", out, err)
		}
	})
	t.Run("malformed", func(t *testing.T) {
		client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			value := validTunnelHealthTestValue()
			value.ResourceID = "tun_other"
			writeTunnelTestData(t, w, value)
		})
		if _, err := client.TunnelStatusV1(context.Background(), "tun_1"); !errors.Is(err, ErrUnsafeTunnelResponse) {
			t.Fatalf("error=%v", err)
		}
	})
	t.Run("auth", func(t *testing.T) {
		client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"Authentication is required."}}`))
		})
		_, err := client.TunnelStatusV1(context.Background(), "tun_1")
		if !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("error=%#v", err)
		}
	})
}

func TestTunnelLogsV1BoundsAndRedactsSecrets(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		entry := TunnelLogEntry{Schema: TunnelV1Schema, Kind: "log_entry", ID: "log_1", TunnelID: "tun_1", Level: "info", Component: "connector", Code: "connected", Message: "Bearer should-not-escape", Metadata: map[string]any{"credential_token": "top-secret", "nested": map[string]any{"authorization": "secret", "safe": "value"}}, OccurredAt: time.Unix(2, 0).UTC(), Cursor: "cursor_1"}
		writeTunnelTestData(t, w, TunnelLogPage{Items: []TunnelLogEntry{entry}})
	})
	out, err := client.ListTunnelLogsV1(context.Background(), "tun_1", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	entry := out.Items[0]
	if entry.Message != "[REDACTED]" || entry.Metadata["credential_token"] != "[REDACTED]" {
		t.Fatalf("entry=%#v", entry)
	}
	nested := entry.Metadata["nested"].(map[string]any)
	if nested["authorization"] != "[REDACTED]" || nested["safe"] != "value" {
		t.Fatalf("nested=%#v", nested)
	}
}

func TestTunnelLogsV1RejectsOversizedAndMalformedInput(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		entry := TunnelLogEntry{Schema: TunnelV1Schema, Kind: "wrong", ID: "log_1", TunnelID: "tun_1", Code: "x", Metadata: map[string]any{}, Cursor: "c"}
		writeTunnelTestData(t, w, TunnelLogPage{Items: []TunnelLogEntry{entry}})
	})
	if _, err := client.ListTunnelLogsV1(context.Background(), "tun_1", "", 10); !errors.Is(err, ErrUnsafeTunnelResponse) {
		t.Fatalf("error=%v", err)
	}
	if _, err := client.ListTunnelLogsV1(context.Background(), "tun_1", strings.Repeat("x", 4097), 10); err == nil {
		t.Fatal("expected cursor bound error")
	}
}

func writeTunnelTestData(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{"data": value}); err != nil {
		t.Fatal(err)
	}
}

func validTunnelTestValue() Tunnel {
	return Tunnel{Schema: TunnelV1Schema, Kind: "tunnel", ID: "tun_1", AccountID: "acc_1", Generation: 3, ETag: `"tunnel:tun_1:3"`, Name: "demo", AccessMode: "private", DesiredState: "active", StableEndpointID: "endpoint_123e4567-e89b-42d3-a456-426614174000", StableEndpoint: "https://123e4567-e89b-42d3-a456-426614174000.tunnels.example.test", CreatedByHostID: "host_1", CreatedByActorID: "user_1", SummaryCode: "ready", CreatedAt: time.Unix(1, 0).UTC(), UpdatedAt: time.Unix(2, 0).UTC()}
}

func TestTunnelV1RejectsUnsafeEndpointIdentityAndURL(t *testing.T) {
	for name, mutate := range map[string]func(*Tunnel){
		"name-derived ID":   func(value *Tunnel) { value.StableEndpointID = "demo" },
		"uppercase UUID":    func(value *Tunnel) { value.StableEndpointID = "endpoint_123E4567-E89B-42D3-A456-426614174000" },
		"invalid DNS label": func(value *Tunnel) { value.StableEndpoint = "https://unsafe_label.tunnels.example.test" },
		"wildcard URL":      func(value *Tunnel) { value.StableEndpoint = "https://*.tunnels.example.test" },
	} {
		t.Run(name, func(t *testing.T) {
			value := validTunnelTestValue()
			mutate(&value)
			if err := validateTunnel(value); !errors.Is(err, ErrUnsafeTunnelResponse) {
				t.Fatalf("validateTunnel() error = %v", err)
			}
		})
	}
}

// In a region of the workspace's own edges without a DNS record a TCP or UDP tunnel is at its server's IP address.
func TestTunnelV1AcceptsAnIPAddressForAPort(t *testing.T) {
	tunnel := validTunnelTestValue()
	for endpoint, ok := range map[string]bool{"192.0.2.10:24567": true, "[2001:db8::10]:24567": true, "[fe80::1%eth0]:24567": false, "192.0.2.10": false, "https://192.0.2.10": false} {
		tunnel.StableEndpoint = endpoint
		if err := validateTunnel(tunnel); (err == nil) != ok {
			t.Errorf("address %q: %v", endpoint, err)
		}
	}
	for host, ok := range map[string]bool{"192.0.2.10": true, "2001:db8::10": true, "fe80::1%eth0": false} {
		route := TunnelRouteInput{Name: "game", Protocol: "tcp", HostMatch: TunnelRouteHostMatch{Type: "managed_exact", Hostname: host}, Origin: TunnelRouteOrigin{Scheme: "tcp", Address: "127.0.0.1:25565"}}
		if err := validateTunnelRouteInput(route, false); (err == nil) != ok {
			t.Errorf("a TCP route at %q: %v", host, err)
		}
		route.Protocol, route.Origin.Scheme, route.Origin.Address = "http", "http", "127.0.0.1:8080"
		if err := validateTunnelRouteInput(route, false); err == nil {
			t.Errorf("an http route at %q is accepted", host)
		}
	}
}

func TestTunnelV1AllowsEmptyEndpointOnlyWithAStableIdentity(t *testing.T) {
	value := validTunnelTestValue()
	value.StableEndpoint = ""
	value.SummaryCode = "custom_domain_required"
	if err := validateTunnel(value); err != nil {
		t.Fatalf("pending self-hosted tunnel endpoint rejected: %v", err)
	}

	for name, mutate := range map[string]func(*Tunnel){
		"empty endpoint without stable identity": func(value *Tunnel) { value.StableEndpointID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := value
			mutate(&invalid)
			if err := validateTunnel(invalid); !errors.Is(err, ErrUnsafeTunnelResponse) {
				t.Fatalf("validateTunnel() error = %v, want ErrUnsafeTunnelResponse", err)
			}
		})
	}

	value.SummaryCode = "pending" // TCP-only tunnel on a self-hosted-only account
	if err := validateTunnel(value); err != nil {
		t.Fatalf("TCP-only self-hosted tunnel rejected: %v", err)
	}
	value.SummaryCode = "custom_domain_required"
	value.StableEndpoint = "https://app.example.test"
	if err := validateTunnel(value); !errors.Is(err, ErrUnsafeTunnelResponse) {
		t.Fatalf("custom_domain_required with a public URL error = %v, want ErrUnsafeTunnelResponse", err)
	}
	value.SummaryCode = "ready"
	if err := validateTunnel(value); err != nil {
		t.Fatalf("verified customer-domain endpoint rejected: %v", err)
	}
}

func validTunnelOperationTestValue(kind, id string) TunnelOperation {
	return TunnelOperation{Schema: TunnelV1Schema, Kind: "operation", ID: "operation_1", ResourceKind: kind, ResourceID: id, Phase: "connecting", State: "running", Progress: 1, CorrelationID: "correlation_1", CreatedAt: time.Unix(1, 0).UTC(), UpdatedAt: time.Unix(1, 0).UTC()}
}

func TestTunnelV1MutationBindsETagAndIdempotency(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/v1/tunnels/tun_1" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("If-Match"); got != `"tunnel:tun_1:3"` {
			t.Fatalf("If-Match = %q", got)
		}
		if got := r.Header.Get("Idempotency-Key"); got != "idem_1" {
			t.Fatalf("Idempotency-Key = %q", got)
		}
		writeTunnelTestData(t, w, TunnelMutation{Tunnel: validTunnelTestValue(), Operation: validTunnelOperationTestValue("tunnel", "tun_1")})
	})
	name := "renamed"
	out, err := client.PatchTunnelV1(context.Background(), "tun_1", `"tunnel:tun_1:3"`, "idem_1", TunnelPatchInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	if out.Tunnel.ID != "tun_1" {
		t.Fatalf("unexpected tunnel: %#v", out.Tunnel)
	}
}

func TestTunnelV1PatchSendsOnlyTheSubdomain(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPatch || string(body) != `{"subdomain":"helloworld"}` {
			t.Fatalf("request = %s %s %s", r.Method, r.URL.Path, body)
		}
		writeTunnelTestData(t, w, TunnelMutation{Tunnel: validTunnelTestValue(), Operation: validTunnelOperationTestValue("tunnel", "tun_1")})
	})
	subdomain := "helloworld"
	if _, err := client.PatchTunnelV1(context.Background(), "tun_1", `"tunnel:tun_1:3"`, "idem_1", TunnelPatchInput{Subdomain: &subdomain}); err != nil {
		t.Fatal(err)
	}
}

func TestCreateTunnelV1ResolvesOperationOnlyResponse(t *testing.T) {
	var requests []string
	tunnel := validTunnelTestValue()
	operation := validTunnelOperationTestValue("tunnel", tunnel.ID)
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels":
			if got := r.Header.Get("Idempotency-Key"); got != "create_1" {
				t.Fatalf("create idempotency key = %q", got)
			}
			w.WriteHeader(http.StatusAccepted)
			writeTunnelTestData(t, w, operation)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/tun_1":
			if got := r.Header.Get("Accept-Encoding"); got != "identity" {
				t.Fatalf("get Accept-Encoding = %q", got)
			}
			w.Header().Set("ETag", tunnel.ETag)
			writeTunnelTestData(t, w, tunnel)
		default:
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
	})
	out, err := client.CreateTunnelV1(context.Background(), TunnelCreateInput{
		Name: "demo", AccessMode: "private", Origin: TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:8080"},
	}, "create_1")
	if err != nil {
		t.Fatal(err)
	}
	if out.Tunnel.ID != tunnel.ID || out.Tunnel.Name != "demo" || out.Tunnel.AccountID != tunnel.AccountID || out.Operation.ID != operation.ID || out.Operation.ResourceID != tunnel.ID {
		t.Fatalf("mutation = %#v", out)
	}
	if got := strings.Join(requests, ","); got != "POST /v1/tunnels,GET /v1/tunnels/tun_1" {
		t.Fatalf("requests = %q", got)
	}
}

func TestCreateTunnelV1RejectsOperationResourceProjectionMismatch(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tunnels/tun_1" {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels" {
				writeTunnelTestData(t, w, validTunnelOperationTestValue("tunnel", "tun_1"))
				return
			}
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		mismatched := validTunnelTestValue()
		mismatched.ID = "tun_2"
		mismatched.ETag = `"tunnel:tun_2:3"`
		w.Header().Set("ETag", mismatched.ETag)
		writeTunnelTestData(t, w, mismatched)
	})
	_, err := client.CreateTunnelV1(context.Background(), TunnelCreateInput{
		Name: "demo", AccessMode: "private", Origin: TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:8080"},
	}, "create_1")
	if !errors.Is(err, ErrUnsafeTunnelResponse) {
		t.Fatalf("error = %v", err)
	}
}

func TestCreateTunnelV1RejectsFailedOperationResourceRead(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels":
			writeTunnelTestData(t, w, validTunnelOperationTestValue("tunnel", "tun_1"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/tun_1":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"temporarily_unavailable","message":"retry later"}}`)
		default:
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
	})
	_, err := client.CreateTunnelV1(context.Background(), TunnelCreateInput{
		Name: "demo", AccessMode: "private", Origin: TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:8080"},
	}, "create_1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "temporarily_unavailable" {
		t.Fatalf("error = %#v", err)
	}
}

func TestTunnelV1GetRequiresMatchingResponseETag(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept-Encoding"); got != "identity" {
			t.Fatalf("Accept-Encoding = %q", got)
		}
		w.Header().Set("ETag", `"wrong"`)
		writeTunnelTestData(t, w, validTunnelTestValue())
	})
	_, err := client.GetTunnelV1(context.Background(), "tun_1")
	if !errors.Is(err, ErrUnsafeTunnelResponse) {
		t.Fatalf("error = %v", err)
	}
}

func TestTunnelV1RejectsUnsafeAndOversizedPages(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		items := make([]Tunnel, 3)
		for i := range items {
			items[i] = validTunnelTestValue()
		}
		writeTunnelTestData(t, w, TunnelPage{Items: items})
	})
	if _, err := client.ListTunnelsV1(context.Background(), "", 2); !errors.Is(err, ErrUnsafeTunnelResponse) {
		t.Fatalf("error = %v", err)
	}
	if _, err := client.ListTunnelsV1(context.Background(), "", 201); err == nil {
		t.Fatal("expected limit error")
	}
	if _, err := client.GetTunnelV1(context.Background(), "../secret"); err == nil {
		t.Fatal("expected identifier error")
	}
}

func TestTunnelV1PreservesTypedPreconditionError(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPreconditionFailed)
		_, _ = w.Write([]byte(`{"error":{"code":"etag_mismatch","message":"resource changed"}}`))
	})
	_, err := client.ChangeTunnelStateV1(context.Background(), "tun_1", "pause", `"tunnel:tun_1:2"`, "idem_1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusPreconditionFailed || apiErr.Code != "etag_mismatch" {
		t.Fatalf("error = %#v", err)
	}
}

func TestTunnelV1RejectsInvalidInputsBeforeRequest(t *testing.T) {
	requests := 0
	client := tunnelTestClient(t, func(http.ResponseWriter, *http.Request) { requests++ })
	badOrigin := TunnelCreateInput{Name: "demo", AccessMode: "public", Origin: TunnelOriginInput{Scheme: "http", Address: "user@origin.example:80"}}
	if _, err := client.CreateTunnelV1(context.Background(), badOrigin, "idem_1"); err == nil {
		t.Fatal("expected origin validation error")
	}
	badRoute := TunnelRouteInput{Name: "tcp", Protocol: "tcp_private", HostMatch: TunnelRouteHostMatch{Type: "exact", Hostname: "private.example.test"}, Origin: TunnelRouteOrigin{Scheme: "tcp", Address: "127.0.0.1:22"}}
	if _, err := client.CreateTunnelRouteV1(context.Background(), "tun_1", "idem_2", badRoute); err == nil {
		t.Fatal("expected private TCP match validation error")
	}
	if _, err := client.CreateTunnelDomainV1(context.Background(), "tun_1", "idem_3", TunnelDomainInput{Hostname: "bad host", RouteID: "route_1", Provider: "generic"}); err == nil {
		t.Fatal("expected domain validation error")
	}
	if requests != 0 {
		t.Fatalf("requests=%d", requests)
	}
}

func TestTunnelV1AcceptsCanonicalServerResourceShapesAndRedactsFailure(t *testing.T) {
	domain := TunnelDomain{Schema: TunnelV1Schema, Kind: "domain_binding", ID: "domain_1", AccountID: "account_1", TunnelID: "tunnel_1", RouteID: "route_1", Hostname: "app.example.test", MatchType: "exact", State: "tls_error", DNS: tunnelv1.DomainDNS{Target: "edge.example.test", ObservedRecords: []string{"edge.example.test"}}, Certificate: tunnelv1.DomainCertificate{State: "failed", Failure: map[string]any{"authorization_token": "never-return", "code": "caa_denied"}}, Generation: 2, ETag: `"domain:domain_1:2"`}
	client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", domain.ETag)
		writeTunnelTestData(t, w, domain)
	})
	out, err := client.GetTunnelDomainV1(context.Background(), "tunnel_1", "domain_1")
	if err != nil {
		t.Fatal(err)
	}
	if out.Certificate.Failure["authorization_token"] != "[REDACTED]" || out.Certificate.Failure["code"] != "caa_denied" {
		t.Fatalf("failure=%v", out.Certificate.Failure)
	}
}

func TestTunnelV1RejectsTrailingResponseJSON(t *testing.T) {
	for _, body := range []string{
		`{"data":{"schema":"paperboat.preview-tunnel/v1","kind":"tunnel","id":"tun_1"} {}}`,
	} {
		t.Run(body[:20], func(t *testing.T) {
			client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			})
			if _, err := client.ListTunnelsV1(context.Background(), "", 10); err == nil {
				t.Fatal("expected strict decode error")
			}
		})
	}
}

func TestTunnelOperationV1IsBoundAndRedactsFailureText(t *testing.T) {
	operation := validTunnelOperationTestValue("tunnel", "tun_1")
	operation.Phase = "failed"
	operation.State = "failed"
	operation.Error = &PreviewTunnelAPIError{Schema: TunnelV1Schema, Kind: "error", Code: "origin_failed", Component: "origin", Message: "PRIVATE_PAYLOAD", Outcome: "failed", RepairAction: "PRIVATE_ACTION", RequestID: "request_1", CorrelationID: "correlation_1"}
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/operations/operation_1" {
			t.Fatalf("request=%s %s", r.Method, r.URL.Path)
		}
		writeTunnelTestData(t, w, operation)
	})
	out, err := client.GetTunnelOperationV1(context.Background(), operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Error == nil || out.Error.Message != "The operation did not complete." || out.Error.RepairAction != "" || out.Error.Code != "origin_failed" {
		t.Fatalf("operation=%#v", out)
	}
}

func TestTunnelOperationV1RejectsOtherResourceFamilies(t *testing.T) {
	operation := validTunnelOperationTestValue("preview_lease", "preview_1")
	client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) { writeTunnelTestData(t, w, operation) })
	if _, err := client.GetTunnelOperationV1(context.Background(), operation.ID); !errors.Is(err, ErrUnsafeTunnelResponse) {
		t.Fatalf("error=%v", err)
	}
}

func TestTunnelRoutePatchEncodesExplicitPathClearWithOCC(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Match") != `"route:route_1:1"` || r.Header.Get("Idempotency-Key") != "idem_1" {
			t.Fatalf("headers=%v", r.Header)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if value, present := body["path_prefix"]; !present || value != nil {
			t.Fatalf("body=%#v", body)
		}
		route := TunnelRoute{Schema: TunnelV1Schema, Kind: "route", ID: "route_1", TunnelID: "tun_1", Name: "api", Protocol: "http", HostMatch: TunnelRouteHostMatch{Type: "catch_all"}, Origin: TunnelRouteOrigin{Scheme: "http", Address: "127.0.0.1:8080", PreserveHost: true}, Priority: 0, ConnectTimeoutMS: 10000, IdleTimeoutMS: 300000, MaxConcurrentStreams: 128, DesiredState: "active", Generation: 2, ETag: `"route:route_1:2"`}
		writeTunnelTestData(t, w, TunnelRouteMutation{Route: route, Operation: validTunnelOperationTestValue("route", route.ID), Changed: true})
	})
	out, err := client.PatchTunnelRouteV1(context.Background(), "tun_1", "route_1", `"route:route_1:1"`, "idem_1", TunnelRoutePatch{PathPrefixSet: true})
	if err != nil || out.Route.PathPrefix != nil {
		t.Fatalf("out=%#v error=%v", out, err)
	}
}

func TestTunnelStatusV1RedactsUnsafeHumanText(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		health := validTunnelHealthTestValue()
		health.Summary = "Bearer must-not-escape"
		health.RepairAction = "rotate token secret"
		writeTunnelTestData(t, w, health)
	})
	out, err := client.TunnelStatusV1(context.Background(), "tun_1")
	if err != nil {
		t.Fatal(err)
	}
	if out.Summary != "[REDACTED]" || out.RepairAction != "[REDACTED]" {
		t.Fatalf("health=%#v", out)
	}
}

func TestTunnelEventsV1WireContractAndRedaction(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/tunnels/tun_1/events" || r.URL.Query().Get("cursor") != "cursor_1" || r.URL.Query().Get("limit") != "10" {
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		event := TunnelEvent{Schema: TunnelV1Schema, Kind: "event", ID: "event_1", Cursor: "cursor_2", EventType: "connector.ready", ResourceKind: "tunnel", ResourceID: "tun_1", OccurredAt: time.Unix(3, 0).UTC(), Actor: tunnelv1.EventActor{Type: "system", ID: "system_1"}, CorrelationID: "correlation_1", SafeMetadata: map[string]any{"token": "must-not-escape", "safe": "value"}}
		writeTunnelTestData(t, w, TunnelEventPage{Items: []TunnelEvent{event}, NextCursor: "cursor_3"})
	})
	out, err := client.ListTunnelEventsV1(context.Background(), "tun_1", "cursor_1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.NextCursor != "cursor_3" || out.Items[0].SafeMetadata["token"] != "[REDACTED]" || out.Items[0].SafeMetadata["safe"] != "value" {
		t.Fatalf("events = %#v", out)
	}
}

func TestTunnelV1RefusesRedirects(t *testing.T) {
	redirected := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected++ }))
	t.Cleanup(target.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/v1/tunnels/tun_1")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(server.Close)
	client := New(server.URL, config.Credential{AccessToken: "client-token"}, server.Client())
	if _, err := client.GetTunnelV1(context.Background(), "tun_1"); !errors.Is(err, ErrTunnelRedirect) {
		t.Fatalf("redirect error = %v", err)
	}
	if redirected != 0 {
		t.Fatalf("redirect target received %d requests", redirected)
	}
}

func TestTunnelV1RejectsDuplicateAndTrailingJSON(t *testing.T) {
	for _, body := range []string{
		`{"data":{"items":[],"items":[]}}`,
		`{"data":{"items":[]}} {}`,
	} {
		client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
		if _, err := client.ListTunnelsV1(context.Background(), "", 10); err == nil {
			t.Fatalf("body %q was accepted", body)
		}
	}
}

func TestTunnelDomainCertificateStrategyV1(t *testing.T) {
	domain := TunnelDomain{Schema: TunnelV1Schema, Kind: "domain_binding", ID: "domain_1", AccountID: "account_1", TunnelID: "tunnel_1", RouteID: "route_1", Hostname: "app.example.test", MatchType: "exact", CertificateStrategy: "managed", State: "ready", DNS: tunnelv1.DomainDNS{Target: "edge.example.test"}, Certificate: tunnelv1.DomainCertificate{State: "ready"}, Generation: 2, ETag: `"domain:domain_1:2"`}
	client := tunnelTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", domain.ETag)
		writeTunnelTestData(t, w, domain)
	})
	out, err := client.GetTunnelDomainV1(context.Background(), "tunnel_1", "domain_1")
	if err != nil {
		t.Fatal(err)
	}
	if out.CertificateStrategy != "managed" {
		t.Fatalf("certificate strategy = %q", out.CertificateStrategy)
	}
}

func TestTunnelV1StateMutationReadsCanonicalResourceAfterOperation(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			writeTunnelTestData(t, w, validTunnelOperationTestValue("tunnel", "tun_1"))
		case http.MethodGet:
			tunnel := validTunnelTestValue()
			tunnel.DesiredState = "paused"
			w.Header().Set("ETag", tunnel.ETag)
			writeTunnelTestData(t, w, tunnel)
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	})
	out, err := client.ChangeTunnelStateV1(context.Background(), "tun_1", "pause", `"tunnel:tun_1:3"`, "idem_1")
	if err != nil || out.Tunnel.Schema != TunnelV1Schema || out.Tunnel.DesiredState != "paused" {
		t.Fatalf("mutation = %#v, error %v", out, err)
	}
}

// pb tunnel delete --wait printed "could not finish the command" after a successful delete: the 202 answered with the
// operation alone, the client read the tunnel back, and a deleted tunnel is 404 for the deleter.
func TestTunnelV1DeleteOperationDoesNotReadTheDeletedTunnelBack(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"tunnel_not_found","message":"Tunnel not found"}}`)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		writeTunnelTestData(t, w, validTunnelOperationTestValue("tunnel", "tun_1"))
	})
	out, err := client.ChangeTunnelStateV1(context.Background(), "tun_1", "delete", `"tunnel:tun_1:3"`, "idem_1")
	if err != nil || out.Tunnel.ID != "tun_1" || out.Operation.Schema == "" {
		t.Fatalf("mutation = %#v, error %v", out, err)
	}
}

func TestTunnelEndpointIdentityIsIndependentOfHostname(t *testing.T) {
	value := validTunnelTestValue()
	value.StableEndpoint = "https://brave-blue-beacon-0421.tunnels.example.test"
	if err := validateTunnel(value); err != nil {
		t.Fatal(err)
	}
}

func TestTunnelDomainMutationReadsCanonicalResourceAfterOperation(t *testing.T) {
	for _, action := range []string{"create"} {
		t.Run(action, func(t *testing.T) {
			domain := TunnelDomain{Schema: TunnelV1Schema, Kind: "domain_binding", ID: "domain_1", AccountID: "account_1", TunnelID: "tun_1", RouteID: "route_1", Hostname: "app.example.test", MatchType: "exact", CertificateStrategy: "managed", State: "waiting_dns", DNS: tunnelv1.DomainDNS{Target: "edge.example.test"}, Certificate: tunnelv1.DomainCertificate{State: "not_requested"}, Generation: 2, ETag: `"domain:domain_1:2"`}
			gets := 0
			client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer client-token" || r.Header.Get("X-Paperboat-Machine-Identity") != "" || r.Header.Get("X-Paperboat-Machine-Proof") != "" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"error":{"code":"permission_denied","message":"Client-session authentication required"}}`)
					return
				}
				switch r.Method {
				case http.MethodPost:
					writeTunnelTestData(t, w, validTunnelOperationTestValue("domain_binding", "domain_1"))
				case http.MethodGet:
					if r.URL.Path != "/v1/tunnels/tun_1/domains/domain_1" {
						t.Fatalf("path=%s", r.URL.Path)
					}
					gets++
					if r.Header.Get("Accept-Encoding") != "identity" {
						t.Fatal("canonical domain read must preserve its strong ETag")
					}
					w.Header().Set("ETag", domain.ETag)
					writeTunnelTestData(t, w, domain)
				default:
					t.Fatalf("method=%s", r.Method)
				}
			})
			client.SetMachineAuth(machineAuthTestSource{})
			var out TunnelDomainMutation
			var err error
			out, err = client.CreateTunnelDomainV1(context.Background(), "tun_1", "idem_1", TunnelDomainInput{Hostname: domain.Hostname, RouteID: domain.RouteID})
			if err != nil || gets != 1 || out.Domain.Hostname != domain.Hostname || out.Domain.State != domain.State || out.Operation.ResourceID != domain.ID {
				t.Fatalf("result=%#v gets=%d error=%v", out, gets, err)
			}
		})
	}
}

// A recipe machine deletes the tunnel it created with its machine proof (it has no account session for it);
// without the mark the account session is used, so a tunnel of another machine stays the account's to manage.
func TestTunnelDeleteCarriesTheMachineProofOnlyForThisMachinesTunnel(t *testing.T) {
	var auths []string
	tunnel := validTunnelTestValue()
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			auths = append(auths, r.Header.Get("Authorization"))
		}
		writeTunnelTestData(t, w, TunnelMutation{Tunnel: tunnel})
	})
	client.SetMachineAuth(machineAuthTestSource{})
	if _, err := client.ChangeTunnelStateV1(context.Background(), "tun_1", "delete", tunnel.ETag, "idem_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ChangeTunnelStateV1(WithHostProof(context.Background()), "tun_1", "delete", tunnel.ETag, "idem_2"); err != nil {
		t.Fatal(err)
	}
	if len(auths) != 2 || auths[0] != "Bearer client-token" || auths[1] == "Bearer client-token" || auths[1] == "" {
		t.Fatalf("authorization = %q", auths)
	}
}

// A pause answered with only an operation reads the tunnel back in the host-proof context; that read must not
// demand the mutation's Idempotency-Key (pb tunnel pause/resume of this machine's tunnel exited 1 after the change).
func TestTunnelPauseWithHostProofReadsTheTunnelBackWithoutAProof(t *testing.T) {
	tunnel := validTunnelTestValue()
	var getAuth string
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			getAuth = r.Header.Get("Authorization")
			w.Header().Set("ETag", tunnel.ETag)
			writeTunnelTestData(t, w, tunnel)
			return
		}
		writeTunnelTestData(t, w, TunnelMutation{Operation: validTunnelOperationTestValue("tunnel", "tun_1")})
	})
	client.SetMachineAuth(machineAuthTestSource{})
	out, err := client.ChangeTunnelStateV1(WithHostProof(context.Background()), "tun_1", "pause", tunnel.ETag, "idem_1")
	if err != nil {
		t.Fatal(err)
	}
	if out.Tunnel.ID != tunnel.ID || getAuth != "Bearer client-token" {
		t.Fatalf("tunnel = %q, read authorization = %q", out.Tunnel.ID, getAuth)
	}
}

// Right after a server restart a create answers 503 unavailable_retryable; it is repeated with the same key.
func TestCreateTunnelV1RetriesUnavailableWithSameKey(t *testing.T) {
	tunnel := validTunnelTestValue()
	operation := validTunnelOperationTestValue("tunnel", tunnel.ID)
	posts := 0
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/tunnels":
			posts++
			if got := r.Header.Get("Idempotency-Key"); got != "create_1" {
				t.Fatalf("create idempotency key = %q", got)
			}
			if posts == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"code":"unavailable_retryable","message":"retry"}}`))
				return
			}
			w.WriteHeader(http.StatusAccepted)
			writeTunnelTestData(t, w, operation)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/tun_1":
			w.Header().Set("ETag", tunnel.ETag)
			writeTunnelTestData(t, w, tunnel)
		default:
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
	})
	out, err := client.CreateTunnelV1(context.Background(), TunnelCreateInput{
		Name: "demo", AccessMode: "private", Origin: TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:8080"},
	}, "create_1")
	if err != nil || posts != 2 || out.Tunnel.ID != tunnel.ID {
		t.Fatalf("posts=%d out=%#v err=%v", posts, out, err)
	}
}

// The app lists one machine's tunnels as the console's machine page does (machine_id filter).
func TestTunnelV1ListPassesTheMachineFilter(t *testing.T) {
	client := tunnelTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("machine_id"); got != "mch_1" {
			t.Errorf("machine_id = %q", got)
		}
		writeTunnelTestData(t, w, TunnelPage{})
	})
	if _, err := client.ListTunnelsV1Filtered(context.Background(), "", 10, url.Values{"machine_id": {"mch_1"}}); err != nil {
		t.Fatal(err)
	}
}
