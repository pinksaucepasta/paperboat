package preview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents/eventstest"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/privatepreviewproxy"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type privateAccessTestAuth struct{}

func (privateAccessTestAuth) Token(context.Context) (string, error) {
	return "machine-control-token", nil
}
func (privateAccessTestAuth) Proof(context.Context, string, string, string, []byte) ([]byte, error) {
	return []byte("machine-proof"), nil
}

type privateAccessRoundTripper func(*http.Request) (*http.Response, error)

func (f privateAccessRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestPrivateAccessSourceIssuesMachineProofAndOpensBoundCarrierStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Now().UTC().Truncate(time.Second)
	identity := testPreviewCarrierIdentity(1)
	pair := newPreviewCarrierPair(t, ctx, identity)
	defer pair.close()

	transport := privateAccessRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != privateAccessGrantPath || request.Header.Get("Authorization") != "Bearer machine-control-token" || request.Header.Get("X-Paperboat-Machine-Identity") != "machine-control-token" || request.Header.Get("X-Paperboat-Machine-Proof") != base64.RawURLEncoding.EncodeToString([]byte("machine-proof")) || request.Header.Get("Cookie") != "" {
			t.Fatalf("grant headers/path = %s %#v", request.URL.Path, request.Header)
		}
		var issue privateAccessGrantIssue
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&issue); err != nil {
			t.Fatal(err)
		}
		normalized := connectorprotocol.PrivateAccessRequest{
			AccountID: "account_01", ResourceKind: issue.ResourceKind, ResourceID: issue.ResourceID, RouteID: issue.RouteID,
			Audience: issue.Audience, MachineID: "host_01", SessionID: "installation_1", InstallationGeneration: 1,
			ExpiresAt: issue.ExpiresAt, Nonce: issue.Nonce, OperationID: issue.OperationID, CarrierSessionID: issue.CarrierSessionID,
			RouteGeneration: issue.RouteGeneration, ProcessGeneration: issue.ProcessGeneration, ConfigGeneration: issue.ConfigGeneration,
			SessionGeneration: issue.SessionGeneration, AssignmentGeneration: issue.AssignmentGeneration, EdgeNodeID: issue.EdgeNodeID,
			EdgeProcessEpoch: issue.EdgeProcessEpoch, Protocol: issue.Protocol, Method: issue.Method, Host: issue.Host, Path: issue.Path,
			IdempotencyKey: issue.IdempotencyKey, RequestID: issue.RequestID, CorrelationID: issue.CorrelationID,
		}
		if issue.ExpiresAt.Nanosecond() != 0 || issue.ExpiresAt.Location() != time.UTC {
			t.Fatal("grant expiry must be canonical UTC seconds")
		}
		if err := normalized.Validate(now); err != nil {
			t.Fatalf("grant request violates protocol contract: %v", err)
		}
		for noun, value := range map[string]string{"request": issue.RequestID, "correlation": issue.CorrelationID} {
			parsed, parseErr := uuid.Parse(strings.TrimPrefix(value, noun+"_"))
			if parseErr != nil || !strings.HasPrefix(value, noun+"_") || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 || value != noun+"_"+parsed.String() {
				t.Fatalf("invalid typed trace %s", noun)
			}
		}
		body, err := json.Marshal(privateAccessGrantResponse{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_authorization", Grant: "signed-grant", ExpiresAt: issue.ExpiresAt, RequestID: issue.RequestID, CorrelationID: issue.CorrelationID, Request: normalized})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})
	grants, err := newPrivateAccessGrantClient("https://api.example.test", privateAccessTestAuth{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	grants.now = func() time.Time { return now }
	source, err := newPrivateAccessSource(grants)
	if err != nil {
		t.Fatal(err)
	}
	source.now = func() time.Time { return now.Add(123 * time.Millisecond) }
	lease, admission := privateTestLeaseAdmission(t, now, identity)
	registerTestRoute(t, source, lease, admission, pair.active, identity)

	edgeResult := make(chan error, 1)
	go func() {
		stream, streamOpen, acceptErr := pair.edge.AcceptStream(ctx)
		if acceptErr != nil {
			edgeResult <- acceptErr
			return
		}
		defer stream.Close()
		streamOpen, openErr := connectorprotocol.ReadStreamOpen(stream)
		if openErr != nil {
			edgeResult <- openErr
			return
		}
		if streamOpen.RouteID != "route_private_01" || streamOpen.Kind != connectorprotocol.PrivateAccessHTTP {
			edgeResult <- errors.New("wrong stream binding")
			return
		}
		accessOpen, readErr := connectorprotocol.ReadPrivateAccessOpen(stream, now)
		if readErr != nil || accessOpen.Grant != "signed-grant" || accessOpen.Request.RouteID != streamOpen.RouteID || accessOpen.Request.SessionGeneration != 3 || accessOpen.Request.AssignmentGeneration != 3 {
			edgeResult <- errors.New("wrong access binding")
			return
		}
		if writeErr := connectorprotocol.WritePrivateAccessResult(stream, connectorprotocol.PrivateAccessResult{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Status: http.StatusOK, ExpiresAt: accessOpen.Request.ExpiresAt}); writeErr != nil {
			edgeResult <- writeErr
			return
		}
		payload := make([]byte, len("tls-canary"))
		if _, readErr = io.ReadFull(stream, payload); readErr != nil {
			edgeResult <- readErr
			return
		}
		_, writeErr := stream.Write(payload)
		edgeResult <- writeErr
	}()

	stream, err := source.Open(ctx, "preview.example.test")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err := stream.Write([]byte("tls-canary")); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, len("tls-canary"))
	if _, err := io.ReadFull(stream, payload); err != nil || string(payload) != "tls-canary" {
		t.Fatalf("payload=%q err=%v", payload, err)
	}
	if err := <-edgeResult; err != nil {
		t.Fatal(err)
	}
}

func TestPrivateAccessGrantClientMapsStatusWithoutBrowserCredentials(t *testing.T) {
	for status, want := range map[int]error{
		http.StatusUnauthorized:       privatepreviewproxy.ErrAccessAuthentication,
		http.StatusForbidden:          privatepreviewproxy.ErrAccessForbidden,
		http.StatusServiceUnavailable: privatepreviewproxy.ErrAccessTemporarilyUnavailable,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			client, err := newPrivateAccessGrantClient("https://api.example.test", privateAccessTestAuth{}, privateAccessRoundTripper(func(request *http.Request) (*http.Response, error) {
				if strings.Contains(strings.ToLower(request.Header.Get("Authorization")), "cookie") || request.Header.Get("Cookie") != "" {
					t.Fatal("browser credential was forwarded")
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"redacted"}`)), Request: request}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.issue(context.Background(), privateAccessGrantIssue{IdempotencyKey: "access_test"})
			if !errors.Is(err, want) {
				t.Fatalf("status %d error=%v, want %v", status, err, want)
			}
		})
	}
}

func TestPrivateAccessSnapshotNeverPublishesPrivateTCPToPACAndTakesARouteOnBothEdges(t *testing.T) {
	now := time.Now().UTC()
	transport := privateAccessRoundTripper(func(request *http.Request) (*http.Response, error) {
		httpAdmission := validAccessorAdmission(t, now, "http")
		httpAdmission.Hostname = "web.example.test"
		tcpAdmission := validAccessorAdmission(t, now, "private_tcp")
		tcpAdmission.Hostname = ""
		tcpAdmission.RouteID = "route_tcp_02"
		tcpAdmission.AssignmentID = "assignment_10"
		fallback := httpAdmission // the same route through the second edge of the account's pair
		fallback.EdgeNodeID = "edge_02"
		if err := validateAccessorAdmission(httpAdmission, now); err != nil {
			t.Fatalf("http admission fixture: %v", err)
		}
		if err := validateAccessorAdmission(tcpAdmission, now); err != nil {
			t.Fatalf("tcp admission fixture: %v", err)
		}
		body, err := json.Marshal(accessorSnapshot{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_carrier_snapshot", Complete: true, Admissions: []accessorAdmission{httpAdmission, fallback, tcpAdmission}})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{"Content-Type": []string{"application/json"}}, Request: request}, nil
	})
	discovery, err := newAccessorDiscoveryClient("https://api.example.test", privateAccessTestAuth{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	source, err := newPrivateAccessSource(&privateAccessGrantClient{})
	if err != nil {
		t.Fatal(err)
	}
	source.discovery = discovery
	source.now = func() time.Time { return now.Add(123 * time.Millisecond) }
	routes, err := source.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 1 || routes[0].Hostname != "web.example.test" {
		t.Fatalf("PAC routes=%+v, want only HTTP", routes)
	}
}

func TestPrivateAccessRouteListLargerThan64KiBIsAccepted(t *testing.T) {
	now := time.Now().UTC()
	base := validAccessorAdmission(t, now, "http")
	var admissions []accessorAdmission
	for i := range 400 {
		a := base
		a.Hostname = fmt.Sprintf("web%04d.example.test", i)
		a.RouteID = fmt.Sprintf("route_http_%04d", i)
		a.AssignmentID = fmt.Sprintf("assignment_%04d", i)
		fallback := a // the same route through the second edge of the account's pair
		fallback.EdgeNodeID = "edge_02"
		admissions = append(admissions, a, fallback)
	}
	body, err := json.Marshal(accessorSnapshot{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_carrier_snapshot", Complete: true, Admissions: admissions})
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= 64<<10 {
		t.Fatalf("route list is %d bytes, want more than the old 64 KiB bound", len(body))
	}
	transport := privateAccessRoundTripper(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{"Content-Type": []string{"application/json"}}, Request: request}, nil
	})
	discovery, err := newAccessorDiscoveryClient("https://api.example.test", privateAccessTestAuth{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	source, err := newPrivateAccessSource(&privateAccessGrantClient{})
	if err != nil {
		t.Fatal(err)
	}
	source.discovery = discovery
	source.now = func() time.Time { return now.Add(123 * time.Millisecond) }
	routes, err := source.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("route list over 64 KiB: %v", err)
	}
	if len(routes) != 400 {
		t.Fatalf("routes = %d, want 400", len(routes))
	}
}

// The server admits a private HTTP catch-all route under its stable endpoint hostname (private_access_routes.sql
// passes match_type through), so a machine must accept it, as the edge and server do.
func TestAccessorAdmissionAcceptsHTTPCatchAll(t *testing.T) {
	now := time.Now().UTC()
	a := validAccessorAdmission(t, now, "http")
	a.MatchType = "catch_all"
	if err := validateAccessorAdmission(a, now); err != nil {
		t.Fatalf("HTTP catch_all admission rejected: %v", err)
	}
}

func TestAccessorAdmissionRejectsMalformedWireFields(t *testing.T) {
	now := time.Now().UTC()
	for name, mutate := range map[string]func(*accessorAdmission){
		"uppercase hash": func(a *accessorAdmission) { a.ConfigContentHash = "sha256:" + strings.Repeat("A", 64) },
		"nonhex hash":    func(a *accessorAdmission) { a.ConfigContentHash = "sha256:" + strings.Repeat("z", 64) },
		"missing port":   func(a *accessorAdmission) { a.EdgeEndpoints[0] = "h2://edge.example.test" },
		"zero port":      func(a *accessorAdmission) { a.EdgeEndpoints[0] = "h2://edge.example.test:0" },
		"unknown match":  func(a *accessorAdmission) { a.MatchType = "recursive" },
		"missing tunnel name": func(a *accessorAdmission) {
			a.TunnelName = ""
		},
		"invalid route name": func(a *accessorAdmission) {
			a.RouteName = "route name"
		},
		"non canonical idna": func(a *accessorAdmission) {
			a.Hostname = "BÜCHER.example"
		},
		"recursive wildcard": func(a *accessorAdmission) {
			a.MatchType = "one_label_wildcard"
			a.Hostname = "**.example.test"
			a.WildcardSuffix = "example.test"
		},
		"invalid suffix": func(a *accessorAdmission) {
			a.MatchType = "one_label_wildcard"
			a.Hostname = "*.example.test"
			a.WildcardSuffix = "*.example.test"
		},
		"protocol resource mismatch": func(a *accessorAdmission) {
			a.ResourceKind = "preview"
			a.OperationID = "operation_01"
			a.ConnectorID = ""
			a.TunnelName = ""
			a.RouteName = ""
			a.Protocol = "private_tcp"
			a.Hostname = ""
			a.MatchType = "catch_all"
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := validAccessorAdmission(t, now, "http")
			mutate(&a)
			if validateAccessorAdmission(a, now) == nil {
				t.Fatal("malformed admission accepted")
			}
		})
	}
}

func TestPrivateAccessSourceMergesOwnerAndDiscoveredRoutesWithoutOverwrite(t *testing.T) {
	source, err := newPrivateAccessSource(&privateAccessGrantClient{})
	if err != nil {
		t.Fatal(err)
	}
	source.ownerRoutes["owner.example.test"] = privateAccessRoute{}
	source.discoveredRoutes["other.example.test"] = privateAccessRoute{matchType: privatepreviewproxy.AccessMatchManagedExact}
	source.mu.RLock()
	merged, err := source.mergedRoutesLocked()
	source.mu.RUnlock()
	if err != nil || len(merged) != 2 {
		t.Fatalf("merged=%+v error=%v", merged, err)
	}
	source.discoveredRoutes["owner.example.test"] = privateAccessRoute{}
	source.mu.RLock()
	_, err = source.mergedRoutesLocked()
	source.mu.RUnlock()
	if !errors.Is(err, privatepreviewproxy.ErrAccessTemporarilyUnavailable) {
		t.Fatalf("authority collision error=%v", err)
	}
}

func TestAccessorDiscoveryRejectsAmbiguousURLContentTypeAndDuplicates(t *testing.T) {
	for _, raw := range []string{"https://api.example.test?target=other", "https://api.example.test#other"} {
		if _, err := newAccessorDiscoveryClient(raw, privateAccessTestAuth{}, privateAccessRoundTripper(nil)); !errors.Is(err, ErrPrivateAccessInvalid) {
			t.Fatalf("URL %q error=%v", raw, err)
		}
	}
	now := time.Now().UTC()
	admission := validAccessorAdmission(t, now, "http")
	stale := admission
	stale.AssignmentID = "assignment_stale"
	stale.RouteID = "route_stale"
	stale.RouteName = admission.RouteName
	stale.ExpiresAt = now
	jsonResponse := func(snapshot accessorSnapshot) *http.Response {
		raw, _ := json.Marshal(snapshot)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw))}
	}
	for name, response := range map[string]*http.Response{
		"content type":         {StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"schema":"paperboat.preview-tunnel/v1","kind":"private_access_carrier_snapshot","complete":true,"admissions":[]}`))},
		"duplicate":            jsonResponse(accessorSnapshot{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_carrier_snapshot", Complete: true, Admissions: []accessorAdmission{admission, admission}}),
		"incomplete":           jsonResponse(accessorSnapshot{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_carrier_snapshot", Complete: false, Admissions: []accessorAdmission{admission}}),
		"stale duplicate name": jsonResponse(accessorSnapshot{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_carrier_snapshot", Complete: true, Admissions: []accessorAdmission{admission, stale}}),
	} {
		t.Run(name, func(t *testing.T) {
			client, err := newAccessorDiscoveryClient("https://api.example.test", privateAccessTestAuth{}, privateAccessRoundTripper(func(request *http.Request) (*http.Response, error) { response.Request = request; return response, nil }))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.snapshot(context.Background()); !errors.Is(err, privatepreviewproxy.ErrAccessTemporarilyUnavailable) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func validAccessorAdmission(t *testing.T, now time.Time, protocol string) accessorAdmission {
	t.Helper()
	a := accessorAdmission{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_carrier_admission", AccountID: "account_01", MachineID: "machine_02", InstallationGeneration: 7, AccessorPublicKey: "ugS1P3D8QWeKLIzyLOMZD8l_wp1lo6uY6NdicTbDz58", AccessorThumbprint: "ACVmA_IRxdrb0sXXfLqW6uB5U1oI6rRLPxHcQ0jimlg", ResourceKind: "tunnel", ResourceID: "tunnel_01", TunnelName: "payments", RouteName: "postgres", ConnectorID: "connector_01", CarrierSessionID: "session_01", RouteID: "route_tcp_01", RouteGeneration: 7, SessionGeneration: 4, ProcessGeneration: 2, ConfigGeneration: 3, AssignmentGeneration: 9, AssignmentID: "assignment_09", ConfigContentHash: "sha256:" + strings.Repeat("a", 64), EdgeNodeID: "edge_01", EdgeProcessEpoch: "epoch_001", Protocol: protocol, Hostname: "web.example.test", MatchType: "exact", EdgeEndpoints: []string{"h2://edge.example.test:25001", "h3://edge.example.test:25002"}, ExpiresAt: now.Add(time.Minute), TunnelID: "tunnel_01", CarrierConnectorID: "connector_01"}
	_, certificate := testEdgeServerCertificate(t, now, testPreviewCarrierIdentity(1), a.EdgeProcessEpoch)
	a.EdgeCarrierServerSPKISHA256, a.EdgeCarrierServerCertificateChainPEM = testEdgeServerTrust(t, certificate)
	if protocol == "private_tcp" {
		a.Hostname = ""
		a.MatchType = "catch_all"
	}
	return a
}

// Private TCP used the first edge of the pair only, so it failed for as long as that edge was down.
func TestPrivateTCPFailsOverToTheOtherEdgeAndRejectsStaleAndClosedSource(t *testing.T) {
	now := time.Now().UTC()
	valid := accessorAdmission{ResourceKind: "tunnel", Protocol: "private_tcp", RouteID: "route_tcp_01", EdgeNodeID: "node_primary", ExpiresAt: now.Add(time.Minute)}
	other := valid
	other.EdgeNodeID = "node_fallback"
	stale := valid
	stale.RouteID, stale.ExpiresAt = "route_tcp_02", now
	edges := privateTCPAdmissions([]accessorAdmission{valid, stale, other}, valid.RouteID, now)
	if len(edges) != 2 || edges[0].EdgeNodeID != "node_primary" || edges[1].EdgeNodeID != "node_fallback" {
		t.Fatalf("route on both edges=%+v", edges)
	}
	var tried []string
	open := func(a accessorAdmission) (io.ReadWriteCloser, error) {
		tried = append(tried, a.EdgeNodeID)
		if a.EdgeNodeID == "node_primary" {
			return nil, privatepreviewproxy.ErrAccessTemporarilyUnavailable // the first edge is down
		}
		client, server := net.Pipe()
		_ = server.Close()
		return client, nil
	}
	stream, err := eitherEdge(context.Background(), edges, open)
	if err != nil || len(tried) != 2 {
		t.Fatalf("first edge down: tried=%v err=%v", tried, err)
	}
	_ = stream.Close()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := eitherEdge(cancelled, edges, open); err == nil || len(tried) != 3 {
		t.Fatalf("cancelled caller tried another edge: tried=%v err=%v", tried, err)
	}
	if _, err := eitherEdge(context.Background(), privateTCPAdmissions([]accessorAdmission{stale}, stale.RouteID, now), open); !errors.Is(err, privatepreviewproxy.ErrAccessForbidden) {
		t.Fatalf("stale error=%v", err)
	}
	source, err := newPrivateAccessSource(&privateAccessGrantClient{})
	if err != nil {
		t.Fatal(err)
	}
	source.discovery = &accessorDiscoveryClient{}
	source.sessions = &MachineAttachmentSessionSource{}
	source.Close()
	if _, err := source.OpenPrivateTCP(context.Background(), valid.RouteID); !errors.Is(err, privatepreviewproxy.ErrAccessTemporarilyUnavailable) {
		t.Fatalf("closed source error=%v", err)
	}
}

func TestPrivateAccessorPreviewHTTPOutlivesGrantAndRevokes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Now().UTC().Truncate(time.Second)
	identity := testPreviewCarrierIdentity(1)
	pair := newPreviewCarrierPair(t, ctx, identity)
	defer pair.close()

	transport := privateAccessRoundTripper(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != privateAccessGrantPath || request.Header.Get("Authorization") != "Bearer machine-control-token" || request.Header.Get("X-Paperboat-Machine-Identity") != "machine-control-token" || request.Header.Get("X-Paperboat-Machine-Proof") != base64.RawURLEncoding.EncodeToString([]byte("machine-proof")) || request.Header.Get("Cookie") != "" {
			t.Fatalf("grant headers/path = %s %#v", request.URL.Path, request.Header)
		}
		var issue privateAccessGrantIssue
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&issue); err != nil {
			t.Fatal(err)
		}
		normalized := connectorprotocol.PrivateAccessRequest{
			AccountID: "account_01", ResourceKind: issue.ResourceKind, ResourceID: issue.ResourceID, RouteID: issue.RouteID,
			Audience: issue.Audience, MachineID: "host_01", SessionID: "installation_1", InstallationGeneration: 1,
			ExpiresAt: issue.ExpiresAt, Nonce: issue.Nonce, OperationID: issue.OperationID, CarrierSessionID: issue.CarrierSessionID,
			RouteGeneration: issue.RouteGeneration, ProcessGeneration: issue.ProcessGeneration, ConfigGeneration: issue.ConfigGeneration,
			SessionGeneration: issue.SessionGeneration, AssignmentGeneration: issue.AssignmentGeneration, EdgeNodeID: issue.EdgeNodeID,
			EdgeProcessEpoch: issue.EdgeProcessEpoch, Protocol: issue.Protocol, Method: issue.Method, Host: issue.Host, Path: issue.Path,
			IdempotencyKey: issue.IdempotencyKey, RequestID: issue.RequestID, CorrelationID: issue.CorrelationID,
		}
		if issue.ExpiresAt.Nanosecond() != 0 || issue.ExpiresAt.Location() != time.UTC {
			t.Fatal("grant expiry must be canonical UTC seconds")
		}
		if err := normalized.Validate(now); err != nil {
			t.Fatalf("grant request violates protocol contract: %v", err)
		}
		for noun, value := range map[string]string{"request": issue.RequestID, "correlation": issue.CorrelationID} {
			parsed, parseErr := uuid.Parse(strings.TrimPrefix(value, noun+"_"))
			if parseErr != nil || !strings.HasPrefix(value, noun+"_") || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 || value != noun+"_"+parsed.String() {
				t.Fatalf("invalid typed trace %s", noun)
			}
		}
		body, err := json.Marshal(privateAccessGrantResponse{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_authorization", Grant: "signed-grant", ExpiresAt: issue.ExpiresAt, RequestID: issue.RequestID, CorrelationID: issue.CorrelationID, Request: normalized})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})
	grants, err := newPrivateAccessGrantClient("https://api.example.test", privateAccessTestAuth{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	grants.now = func() time.Time { return now }
	source, err := newPrivateAccessSource(grants)
	if err != nil {
		t.Fatal(err)
	}
	source.now = func() time.Time { return now.Add(123 * time.Millisecond) }
	lease, admission := privateTestLeaseAdmission(t, now, identity)
	stateRoot, store := newMachineAttachmentIdentity(t)
	public := base64.RawURLEncoding.EncodeToString(store.Current().Public())
	thumb, err := connectorprotocol.IdentityThumbprint(store.Current().Public())
	if err != nil {
		t.Fatal(err)
	}
	accessor := accessorAdmission{AccountID: identity.AccountID, MachineID: identity.HostID, AccessorPublicKey: public, AccessorThumbprint: thumb, ResourceKind: "preview", ResourceID: lease.ID, OperationID: admission.Binding.OperationID, RouteID: admission.Binding.RouteID, CarrierSessionID: identity.SessionID, ProcessGeneration: identity.ProcessGeneration, ConfigGeneration: identity.Generation, RouteGeneration: admission.Binding.RouteGeneration, SessionGeneration: 3, AssignmentGeneration: 3, TunnelID: identity.TunnelID, CarrierConnectorID: identity.ConnectorID, EdgeNodeID: admission.Binding.EdgeNodeID, EdgeProcessEpoch: admission.Binding.EdgeProcessEpoch, EdgeEndpoints: admission.EdgeEndpoints, EdgeCarrierServerSPKISHA256: admission.Binding.EdgeCarrierServerSPKISHA256, EdgeCarrierServerCertificateChainPEM: admission.Binding.EdgeCarrierServerCertificateChainPEM, ExpiresAt: admission.ExpiresAt, Protocol: "http"}
	sessions, err := NewMachineAttachmentSessionSource(MachineAttachmentSessionSourceConfig{StateRoot: stateRoot, Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Close(context.Background())
	key, _, _, _, _, err := sessions.prepareCarrier(accessor.AccountID, accessor.MachineID, public, accessor.TunnelID, accessor.CarrierConnectorID, accessor.CarrierSessionID, accessor.ProcessGeneration, accessor.ConfigGeneration, accessor.EdgeNodeID, accessor.EdgeProcessEpoch, accessor.EdgeCarrierServerSPKISHA256, accessor.EdgeCarrierServerCertificateChainPEM, accessor.EdgeEndpoints, "", accessor.ExpiresAt, now)
	if err != nil {
		t.Fatal(err)
	}
	sessions.entries[key] = &machineAttachmentSessionEntry{active: pair.active, identity: identity, refs: 1}
	accessor.Hostname = "preview.example.test"
	source.sessions = sessions
	source.discoveredRoutes["preview.example.test"] = privateAccessRoute{accessor: &accessor, matchType: privatepreviewproxy.AccessMatchExact}

	edgeResult := make(chan error, 1)
	go func() {
		stream, streamOpen, acceptErr := pair.edge.AcceptStream(ctx)
		if acceptErr != nil {
			edgeResult <- acceptErr
			return
		}
		defer stream.Close()
		streamOpen, openErr := connectorprotocol.ReadStreamOpen(stream)
		if openErr != nil {
			edgeResult <- openErr
			return
		}
		if streamOpen.RouteID != "route_private_01" || streamOpen.Kind != connectorprotocol.PrivateAccessHTTP {
			edgeResult <- errors.New("wrong stream binding")
			return
		}
		accessOpen, readErr := connectorprotocol.ReadPrivateAccessOpen(stream, now)
		if readErr != nil || accessOpen.Grant != "signed-grant" || accessOpen.Request.RouteID != streamOpen.RouteID || accessOpen.Request.SessionGeneration != 3 || accessOpen.Request.AssignmentGeneration != 3 {
			edgeResult <- errors.New("wrong access binding")
			return
		}
		if writeErr := connectorprotocol.WritePrivateAccessResult(stream, connectorprotocol.PrivateAccessResult{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Status: http.StatusOK, ExpiresAt: accessOpen.Request.ExpiresAt}); writeErr != nil {
			edgeResult <- writeErr
			return
		}
		payload := make([]byte, len("tls-canary"))
		if _, readErr = io.ReadFull(stream, payload); readErr != nil {
			edgeResult <- readErr
			return
		}
		_, writeErr := stream.Write(payload)
		if writeErr != nil {
			edgeResult <- writeErr
			return
		}
		var extra [1]byte
		_, readErr = stream.Read(extra[:])
		if readErr == nil {
			edgeResult <- errors.New("revoked stream remained readable")
			return
		}
		edgeResult <- nil
	}()

	// Long enough for the grant and open under the race detector on a loaded host (40 ms returned 503).
	const openTimeout = time.Second
	proxy, err := privatepreviewproxy.StartAccessProxy(ctx, privatepreviewproxy.AccessProxyConfig{Source: source, OpenTimeout: openTimeout})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	stream, err := net.Dial("tcp", proxy.ProxyAddress)
	if err != nil {
		t.Fatal(err)
	}
	stream.SetDeadline(time.Now().Add(2 * time.Second))
	_, err = fmt.Fprint(stream, "CONNECT preview.example.test:443 HTTP/1.1\r\nHost: preview.example.test:443\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(stream), &http.Request{Method: http.MethodConnect})
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("CONNECT response=%v err=%v", response, err)
	}
	time.Sleep(openTimeout + 200*time.Millisecond) // The open timeout bounds setup only: the stream outlives it.
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err := stream.Write([]byte("tls-canary")); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, len("tls-canary"))
	if _, err := io.ReadFull(stream, payload); err != nil || string(payload) != "tls-canary" {
		t.Fatalf("payload=%q err=%v", payload, err)
	}
	source.Close()
	stream.SetReadDeadline(time.Now().Add(time.Second))
	var extra [1]byte
	if _, err := stream.Read(extra[:]); err == nil {
		t.Fatal("revoked accessor stayed open")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("revocation failed to interrupt accessor")
	}
	if err := <-edgeResult; err != nil {
		t.Fatal(err)
	}
	stream.Close()
	deadline := time.Now().Add(time.Second)
	for {
		sessions.mu.Lock()
		refs := sessions.entries[key].refs
		sessions.mu.Unlock()
		if refs == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("accessor reference not released after CONNECT close: %d", refs)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestPrivateAccessorRevocationReleasesCarrierOnce(t *testing.T) {
	client, peer := net.Pipe()
	defer peer.Close()
	var releases atomic.Int32
	revoked := make(chan struct{})
	stream, err := newPrivateAccessorStream(t.Context(), client, revoked, func(context.Context) error { releases.Add(1); return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	done := make(chan error, 1)
	go func() { var b [1]byte; _, err := peer.Read(b[:]); done <- err }()
	close(revoked)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("revoked grant retained readable carrier")
		}
	case <-time.After(time.Second):
		t.Fatal("revocation did not close stream")
	}
	deadline := time.Now().Add(time.Second)
	for releases.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("revocation did not release carrier")
		}
		time.Sleep(time.Millisecond)
	}
	stream.Close()
	if releases.Load() != 1 {
		t.Fatal("carrier released more than once")
	}
}

// P3: every active private TCP session checks its route every second, and each check fetched the whole
// routes snapshot, so N sessions on one machine asked the server N times a second. One snapshot answers
// every caller for a second, which is the sessions' own revocation cadence.
func TestRoutesSnapshotIsSharedByEverySessionForASecond(t *testing.T) {
	now := time.Now().UTC()
	admission := validAccessorAdmission(t, now, "private_tcp")
	admission.Hostname = ""
	var requests atomic.Int32
	transport := privateAccessRoundTripper(func(request *http.Request) (*http.Response, error) {
		requests.Add(1)
		body, _ := json.Marshal(accessorSnapshot{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_carrier_snapshot", Complete: true, Admissions: []accessorAdmission{admission}})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{"Content-Type": []string{"application/json"}}, Request: request}, nil
	})
	client, err := newAccessorDiscoveryClient("https://api.example.test", privateAccessTestAuth{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	clock := now
	client.now = func() time.Time { return clock }
	var sessions sync.WaitGroup
	for range 16 {
		sessions.Add(1)
		go func() {
			defer sessions.Done()
			if admissions, err := client.snapshot(t.Context()); err != nil || len(admissions) != 1 {
				t.Errorf("admissions %d err %v", len(admissions), err)
			}
		}()
	}
	sessions.Wait()
	if got := requests.Load(); got != 1 {
		t.Fatalf("16 sessions checking within a second made %d requests, want 1", got)
	}
	clock = clock.Add(accessorSnapshotReuse)
	if _, err := client.snapshot(t.Context()); err != nil || requests.Load() != 2 {
		t.Fatalf("a check a second later made %d requests in total (err %v), want a fresh snapshot", requests.Load(), err)
	}
}

// privateTestLeaseAdmission is a private preview lease at generation 3 and the carrier admission
// binding it to identity's carrier.
func privateTestLeaseAdmission(t *testing.T, now time.Time, identity connector.DataCarrierIdentity) (Lease, CarrierAdmission) {
	t.Helper()
	lease := Lease{
		Schema: PreviewTunnelSchemaV1, Kind: PreviewLeaseKind, ID: "preview_private", AccountID: identity.AccountID, ActorID: "actor_01",
		OwnerMachineID: identity.HostID, OwnerSessionID: "owner_session_01", OwnerSessionKind: "foreground", Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:3000"},
		AccessMode: "private", Endpoint: "https://preview.example.test", LeaseDeadline: now.Add(time.Hour),
		State: "connecting", AllocationState: "pending", EdgeState: "pending", OriginState: "unknown", CreatedAt: now.Add(-time.Minute), LastRenewedAt: now,
		CreateOperationID: "operation_private_01", Generation: 3, ETag: formatLeaseETag("preview_private", 3),
	}
	admission := CarrierAdmission{AccessMode: "private", EdgeEndpoints: []string{"h2://edge.example.test"}, ExpiresAt: now.Add(30 * time.Minute), Binding: Binding{
		AccountID: identity.AccountID, PreviewID: lease.ID, OperationID: lease.CreateOperationID, OwnerMachineID: identity.HostID, OwnerSessionID: lease.OwnerSessionID,
		HostID: identity.HostID, LeaseGeneration: 3, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: identity.SessionID,
		ProcessGeneration: identity.ProcessGeneration, ConfigGeneration: identity.Generation, RouteID: "route_private_01", RouteGeneration: 1,
		EdgeNodeID: "edge_node_01", EdgeProcessEpoch: "edge_epoch_01",
	}}
	_, edgeCertificate := testEdgeServerCertificate(t, now, identity, admission.Binding.EdgeProcessEpoch)
	admission.Binding.EdgeCarrierServerSPKISHA256, admission.Binding.EdgeCarrierServerCertificateChainPEM = testEdgeServerTrust(t, edgeCertificate)
	return lease, admission
}

// registerTestRoute publishes an owner route for lease on active, as an endpoint carrier does.
func registerTestRoute(t *testing.T, s *PrivateAccessSource, lease Lease, admission CarrierAdmission, active *connector.ActiveDataCarrier, identity connector.DataCarrierIdentity) {
	t.Helper()
	host, err := privateAccessEndpointHost(lease.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	s.ownerRoutes[host] = privateAccessRoute{currentLease: func() Lease { return lease }, admission: admission, active: active, identity: identity, token: s.next}
}

// Revocation is pushed (P1/P3): while the private_routes event stream is healthy an unchanged snapshot is
// not refetched every second, and a published route change refetches at once.
func TestRoutesSnapshotIsPushDrivenWhileEventsAreHealthy(t *testing.T) {
	now := time.Now().UTC()
	admission := validAccessorAdmission(t, now, "private_tcp")
	admission.Hostname = ""
	var requests atomic.Int32
	transport := privateAccessRoundTripper(func(request *http.Request) (*http.Response, error) {
		requests.Add(1)
		body, _ := json.Marshal(accessorSnapshot{Schema: connectorprotocol.PrivateAccessSchema, Kind: "private_access_carrier_snapshot", Complete: true, Admissions: []accessorAdmission{admission}})
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{"Content-Type": []string{"application/json"}}, Request: request}, nil
	})
	client, err := newAccessorDiscoveryClient("https://api.example.test", privateAccessTestAuth{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	hub, subscriptions, plane := eventstest.Start(t, time.Minute, machineevents.TopicPrivateRoutes)
	client.events = subscriptions[0]
	for deadline := time.Now().Add(5 * time.Second); !hub.Healthy(); {
		if time.Now().After(deadline) {
			t.Fatal("the event stream never became healthy")
		}
		time.Sleep(10 * time.Millisecond)
	}
	clock := now
	client.now = func() time.Time { return clock }
	// The subscription's first wake (the topic is new) refetches once; after that nothing is pushed.
	if _, err := client.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	if _, err := client.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	settled := requests.Load() // the first call and the new topic's first wake: at most 2
	if settled > 2 {
		t.Fatalf("two checks made %d requests", settled)
	}
	for range 298 {
		clock = clock.Add(time.Second)
		if _, err := client.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != settled {
		t.Fatalf("unchanged checks before five minutes made %d more requests", requests.Load()-settled)
	}
	clock = now.Add(5 * time.Minute)
	if _, err := client.snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != settled+1 {
		t.Fatal("snapshot did not refresh at five minutes")
	}
	settled = requests.Load()
	plane.Publish(machineevents.TopicPrivateRoutes)
	for deadline := time.Now().Add(5 * time.Second); requests.Load() == settled; {
		if time.Now().After(deadline) {
			t.Fatal("a published route change did not refetch the snapshot")
		}
		time.Sleep(20 * time.Millisecond)
		if _, err := client.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
