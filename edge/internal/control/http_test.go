package control

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/admission"
	"github.com/pinksaucepasta/paperboat/edge/internal/auth"
	"github.com/pinksaucepasta/paperboat/edge/internal/usage"
	"github.com/pinksaucepasta/paperboat/shared/edgelimits"
)

const testControlCredential = "edge-control-test-012345678901234567890123456789"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func controlClient(t *testing.T, roundTrip roundTripFunc) *HTTPClient {
	t.Helper()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: "https://control.test", Credential: testControlCredential, Timeout: time.Second, Client: &http.Client{Transport: roundTrip}})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func usageKey() usage.Key {
	return usage.Key{Node: "edge", Epoch: "epoch", Environment: "env", Route: "route", Revision: 1, Direction: "egress"}
}

func TestHTTPClientTypedOperationsAndAuthentication(t *testing.T) {
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+testControlCredential {
			t.Errorf("unsafe auth request: %s %v", r.URL.String(), r.Header)
			return response(http.StatusUnauthorized, ""), nil
		}
		switch r.URL.Path {
		case "/v1/edge/usage-reports":
			var wire map[string]any
			if err := json.NewDecoder(r.Body).Decode(&wire); err != nil || wire["edge_node_id"] != "edge" || wire["route_id"] != "route" || wire["counter_epoch"] != "epoch" {
				t.Errorf("usage wire = %#v", wire)
			}
			data, _ := json.Marshal(UsageResult{Disposition: "accounted", Delta: 10})
			return response(http.StatusOK, string(data)), nil
		case "/v1/nodes/register":
			var registration NodeRegistration
			if err := json.NewDecoder(r.Body).Decode(&registration); err != nil || registration.CarrierEndpoint.Host != "edge.example.test" || registration.CarrierEndpoint.TCPPort != 7272 || registration.CarrierEndpoint.QUICPort != 7273 || !ValidCarrierServerSPKISHA256(registration.CarrierServerSPKISHA256) || registration.CarrierServerCertificateChainPEM == "" {
				t.Errorf("registration wire = %+v, %v", registration, err)
			}
			return response(http.StatusNoContent, ""), nil
		case "/v1/nodes/heartbeat":
			return response(http.StatusNoContent, ""), nil
		case "/v1/edge/routes/desired-state":
			return response(http.StatusOK, `{"routes":[{"route_id":"route","route_revision":2,"environment_id":"env","connector_generation":3,"edge_node_id":"edge","kind":"runtime_https_wss","public_host":"app.example.test","target":{"host":"127.0.0.1","port":8080}}]}`), nil
		case "/v1/edge/routes/observations":
			return response(http.StatusNoContent, ""), nil
		case "/v1/trust/revocations":
			if r.Method != http.MethodGet {
				t.Errorf("revocation method = %s", r.Method)
			}
			return response(http.StatusOK, `{"jtis":["jti_revoked"],"environments":[],"helper_generations":[],"key_ids":[]}`), nil
		default:
			return response(http.StatusNotFound, ""), nil
		}
	})
	result, err := client.ReportUsage(context.Background(), UsageReport{OperationID: "op", Key: usageKey(), Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}})
	if err != nil || result.Delta != 10 {
		t.Fatalf("usage = %+v, %v", result, err)
	}
	trust, err := newTestProcessCarrierServerTrust("edge", "epoch", "edge.example.test", time.Now().UTC(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.RegisterNode(context.Background(), NodeRegistration{NodeID: "edge", ProcessEpoch: "epoch", CarrierEndpoint: ConnectorEndpoint{Host: "edge.example.test", TCPPort: 7272, QUICPort: 7273}, CarrierServerSPKISHA256: trust.SPKISHA256, CarrierServerCertificateChainPEM: trust.CertificateChainPEM}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err != nil {
		t.Fatal(err)
	}
	routes, err := client.DesiredRoutes(context.Background(), "edge")
	if err != nil || len(routes) != 1 || routes[0].Revision != 2 {
		t.Fatalf("routes = %+v, %v", routes, err)
	}
	revocations, err := client.Revocations(context.Background())
	if err != nil || !strings.Contains(string(revocations), "jti_revoked") {
		t.Fatalf("revocations = %s, %v", revocations, err)
	}
	if err := client.ObserveRoutes(context.Background(), "edge", []RouteObservation{{RouteID: "route", RouteRevision: 2, EdgeNodeID: "edge", ConnectorGeneration: 3}}); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPClientClassifiesStaleHeartbeat(t *testing.T) {
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/nodes/heartbeat" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		return response(http.StatusConflict, `{"code":"node_observation_stale"}`), nil
	})
	if _, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); !errors.Is(err, ErrNodeObservationStale) {
		t.Fatalf("heartbeat error = %v", err)
	}
}

// A 409 on register is the server holding the node out (retired, region disabled, endpoint changed): ErrNodeRefused,
// which the node worker backs off on, never the heartbeat's re-register directive.
func TestHTTPClientClassifiesRefusedRegistration(t *testing.T) {
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		return response(http.StatusConflict, `{"code":"node_observation_stale"}`), nil
	})
	trust, err := newTestProcessCarrierServerTrust("edge", "epoch", "edge.example.test", time.Now().UTC(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	err = client.RegisterNode(context.Background(), NodeRegistration{NodeID: "edge", ProcessEpoch: "epoch", CarrierEndpoint: ConnectorEndpoint{Host: "edge.example.test", TCPPort: 7272, QUICPort: 7273}, CarrierServerSPKISHA256: trust.SPKISHA256, CarrierServerCertificateChainPEM: trust.CertificateChainPEM})
	if !errors.Is(err, ErrNodeRefused) || errors.Is(err, ErrNodeObservationStale) {
		t.Fatalf("register error = %v", err)
	}
}

// While the server refuses the node's credential, only the heartbeat asks it; one accepted heartbeat, even one that is
// only told to register again, lets every request through. A 401 on another path (a process not ready yet) holds nothing.
func TestHTTPClientHoldsRequestsWhileItsCredentialIsRefused(t *testing.T) {
	var asked []string
	status := map[string]int{}
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.Path)
		return response(cmp.Or(status[r.URL.Path], http.StatusOK), `{}`), nil
	})
	ctx := context.Background()
	count := func(want int, when string) {
		t.Helper()
		if len(asked) != want {
			t.Fatalf("%s: requests %v, want %d", when, asked, want)
		}
		asked = nil
	}
	status["/v1/trust/jwks"] = http.StatusUnauthorized
	_, _ = client.JWKS(ctx)
	_, _ = client.Revocations(ctx)
	count(2, "a 401 for one path")

	status["/v1/nodes/heartbeat"] = http.StatusUnauthorized
	if _, err := client.Heartbeat(ctx, NodeObservation{}); !errors.Is(err, ErrCredentialRefused) || !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("refused heartbeat = %v", err)
	}
	count(1, "the refused heartbeat")
	if _, err := client.Revocations(ctx); !errors.Is(err, ErrCredentialRefused) || !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("held trust pull = %v", err)
	}
	if err := client.ObserveRoutes(ctx, "edge", nil); !errors.Is(err, ErrCredentialRefused) {
		t.Fatalf("held observation = %v", err)
	}
	count(0, "while refused")

	status["/v1/nodes/heartbeat"] = http.StatusConflict
	_, _ = client.Heartbeat(ctx, NodeObservation{})
	if _, err := client.Revocations(ctx); err != nil {
		t.Fatalf("after the credential is accepted: %v", err)
	}
	count(2, "accepted again")
}

func TestHTTPClientAcceptsCanonicalRoutePublicTCPFields(t *testing.T) {
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/edge/routes/desired-state" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		return response(http.StatusOK, `{"complete":true,"routes":[{"assignment_id":"assignment_1","route_id":"route_1","kind":"tunnel_http_wss","public_tcp_listener_id":null,"public_tcp_port":null},{"assignment_id":"assignment_2","route_id":"route_2","kind":"tunnel_tls","public_tcp_listener_id":"listener_tls_443","public_tcp_port":443}]}`), nil
	})
	snapshot, err := client.DesiredRouteSnapshot(context.Background(), "edge_1", "epoch_1")
	if err != nil || !snapshot.Canonical || !snapshot.Complete || len(snapshot.Routes) != 2 {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
	if snapshot.Routes[0].PublicTCPPort != 0 || snapshot.Routes[1].PublicTCPListenerID != "listener_tls_443" || snapshot.Routes[1].PublicTCPPort != 443 {
		t.Fatalf("public TCP projection = %+v", snapshot.Routes)
	}
}

func TestHTTPClientPropagatesOnlySentryTraceAndReportsRecovery(t *testing.T) {
	var calls int
	var outcomes []string
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	client, err := NewHTTPClient(HTTPConfig{BaseURL: "https://control.test", Credential: testControlCredential, Timeout: time.Second, ControlTrace: func(_ context.Context, operation string) (string, string, func(string, string)) {
		if operation != "dependency_health" {
			t.Fatalf("operation=%s", operation)
		}
		return "0123456789abcdef0123456789abcdef-0123456789abcdef-1", reference, func(outcome, code string) { outcomes = append(outcomes, outcome+":"+code) }
	}, Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("sentry-trace") == "" || r.Header.Get("Support-Reference") != reference || r.Header.Get("baggage") != "" || r.Header.Get("traceparent") != "" {
			t.Fatalf("trace headers=%v", r.Header)
		}
		if calls == 1 {
			return response(http.StatusServiceUnavailable, ""), nil
		}
		return response(http.StatusNoContent, ""), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("failure=%v", err)
	}
	var failure *RequestFailure
	if !errors.As(err, &failure) || failure.SupportReference != reference || failure.Path != "/v1/nodes/heartbeat" || failure.Category != "http_status" {
		t.Fatalf("request failure lost safe correlation: %+v", failure)
	}
	if _, err = client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err != nil {
		t.Fatalf("recovery=%v", err)
	}
	if got := strings.Join(outcomes, ","); got != "failed:unavailable,success:ok" {
		t.Fatalf("outcomes=%s", got)
	}
}

func TestHTTPClientPropagatesCorrelationWithoutTrace(t *testing.T) {
	const reference = "support_fedcba98-7654-4a32-8fed-cba987654321"
	client, err := NewHTTPClient(HTTPConfig{BaseURL: "https://control.test", Credential: testControlCredential, Timeout: time.Second, ControlTrace: func(context.Context, string) (string, string, func(string, string)) {
		return "", reference, func(string, string) {}
	}, Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Support-Reference") != reference || r.Header.Get("sentry-trace") != "" {
			t.Fatalf("correlation headers=%v", r.Header)
		}
		return response(http.StatusNoContent, ""), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPClientNormalizesCanonicalManagedMatchType(t *testing.T) {
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/edge/routes/desired-state" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		return response(http.StatusOK, `{"complete":true,"routes":[{"route_id":"rte_1","route_revision":1,"assignment_id":"asn_1","config_content_hash":"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","kind":"tunnel_http_wss","match_type":"managed","access_mode":"team","viewer_policy_generation":9}]}`), nil
	})
	snapshot, err := client.DesiredRouteSnapshot(context.Background(), "edge", "process_epoch")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Routes) != 1 || snapshot.Routes[0].MatchType != "managed_exact" || snapshot.Routes[0].AccessMode != "team" || snapshot.Routes[0].ViewerPolicyGeneration != 9 {
		t.Fatalf("routes = %+v", snapshot.Routes)
	}
}

func TestHTTPClientObservesViewerPolicyFieldsForReadyAndDetached(t *testing.T) {
	testCases := []struct {
		state string
	}{{state: "prepared"}, {state: "ready"}, {state: "detached"}}
	for _, testCase := range testCases {
		t.Run(testCase.state, func(t *testing.T) {
			client := controlClient(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/v1/edge/routes/observations" {
					t.Fatalf("path = %s", r.URL.Path)
				}
				var payload struct {
					Routes []RouteObservation `json:"routes"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if len(payload.Routes) != 1 || payload.Routes[0].ObservedState != testCase.state || payload.Routes[0].AccessMode != "private" || payload.Routes[0].ViewerPolicyGeneration != 12 {
					t.Fatalf("payload = %+v", payload)
				}
				return response(http.StatusNoContent, ""), nil
			})
			if err := client.ObserveRoutes(context.Background(), "edge_1", []RouteObservation{{RouteID: "route_1", RouteRevision: 3, AssignmentID: "assignment_1", AssignmentGeneration: 8, EdgeNodeID: "edge_1", EdgeProcessEpoch: "edge_epoch_1", ConnectorID: "connector_1", HostID: "host_1", ConnectorGeneration: 4, ConnectorSessionID: "session_1", ConnectorProcessGeneration: 4, ConfigGeneration: 5, ConfigContentHash: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", AccessMode: "private", ViewerPolicyGeneration: 12, State: testCase.state, ObservedState: testCase.state}}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHTTPClientRejectsPlaintextRedirectMalformedAndOversized(t *testing.T) {
	if _, err := NewHTTPClient(HTTPConfig{BaseURL: "http://control.test", Credential: testControlCredential, Timeout: time.Second}); !errors.Is(err, ErrControlInvalid) {
		t.Fatalf("plaintext = %v", err)
	}
	client := controlClient(t, func(*http.Request) (*http.Response, error) {
		result := response(http.StatusTemporaryRedirect, "")
		result.Header.Set("Location", "https://other.test/")
		return result, nil
	})
	if _, err := client.ReportUsage(context.Background(), UsageReport{OperationID: "op", Key: usageKey(), Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}}); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("redirect = %v", err)
	}
	malformed := controlClient(t, func(*http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"connector_generation":3,"unknown":true}`), nil
	})
	if _, err := malformed.ReportUsage(context.Background(), UsageReport{OperationID: "op", Key: usageKey(), Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}}); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("malformed = %v", err)
	}
	duplicate := controlClient(t, func(*http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"disposition":"accounted","disposition":"expired_not_billed","delta":1}`), nil
	})
	if _, err := duplicate.ReportUsage(context.Background(), UsageReport{OperationID: "op", Key: usageKey(), Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}}); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("duplicate = %v", err)
	}
	oversized := controlClient(t, func(*http.Request) (*http.Response, error) {
		return response(http.StatusOK, strings.Repeat("x", maxControlDocument+1)), nil
	})
	if _, err := oversized.ReportUsage(context.Background(), UsageReport{OperationID: "op", Key: usageKey(), Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}}); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("oversized = %v", err)
	}
	if _, err := oversized.JWKS(context.Background()); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("oversized JWKS = %v", err)
	}
}

func TestHTTPClientPrivateAccessAdmissionsBindsProcessEpochHeader(t *testing.T) {
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != PrivateAccessCarrierAdmissionsPath || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+testControlCredential || r.Header.Get("X-Paperboat-Edge-Node-ID") != "edge_1" || r.Header.Get("X-Paperboat-Edge-Process-Epoch") != "edge_epoch_1" {
			t.Fatalf("private admission headers = %s auth=%q node=%q epoch=%q", r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Paperboat-Edge-Node-ID"), r.Header.Get("X-Paperboat-Edge-Process-Epoch"))
		}
		return response(http.StatusUnauthorized, `{"code":"edge_identity_invalid"}`), nil
	})
	if _, err := client.PrivateAccessCarrierAdmissions(context.Background(), "edge_1", "edge_epoch_1"); !errors.Is(err, ErrControlUnavailable) {
		t.Fatalf("private admissions error = %v", err)
	}
}

func TestExpiredUsageAcknowledgementDrainsQueueAndResumes(t *testing.T) {
	_, private, _ := ed25519.GenerateKey(nil)
	now := time.Now().UTC()
	q, _ := usage.NewQueue(1, 1<<20)
	old := now.Add(-usage.DeliveryWindow - time.Hour)
	report, err := usage.NewSignedReport("key", private, usage.SignedDocument{OperationID: "expired_op", Key: usage.Key{Authority: "grant:a", Node: "edge", Epoch: "old", Environment: "env", Route: "route", Revision: 1, Direction: "ingress"}, Bytes: 100, Start: old, End: old})
	if err != nil {
		t.Fatal(err)
	}
	if err = q.Enqueue(report); err != nil {
		t.Fatal(err)
	}
	disposition := "expired_not_billed"
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		return response(http.StatusOK, `{"delta":100,"disposition":"`+disposition+`"}`), nil
	})
	result, delivered, err := DeliverNext(context.Background(), q, client)
	if err != nil || !delivered || result.Disposition != disposition || q.Len() != 0 {
		t.Fatalf("expiry acknowledgement: %+v %v", result, err)
	}
	m := &usage.Meter{Node: "edge", Epoch: "new", Counters: usage.NewCounters(), Queue: q, KeyID: "key", PrivateKey: private, Now: func() time.Time { return now }}
	if err = m.Record("env", "route", 1, 1, 0, "grant:b"); err != nil {
		t.Fatal(err)
	}
	if err = m.Flush(); err != nil {
		t.Fatal(err)
	}
	disposition = "unknown"
	if _, _, err = DeliverNext(context.Background(), q, client); err == nil || q.Len() != 1 {
		t.Fatal("unknown receipt discarded pending usage")
	}
	disposition = "accounted"
	result, delivered, err = DeliverNext(context.Background(), q, client)
	if err != nil || !delivered || result.Disposition != "accounted" || q.Len() != 0 {
		t.Fatalf("fresh delivery: %+v %v", result, err)
	}
}

func TestControlAttemptPreservesTypedCauseStatusAndRecovery(t *testing.T) {
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	var calls int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Support-Reference") != reference {
			t.Error("request reference missing")
		}
		calls++
		switch calls {
		case 1:
			w.WriteHeader(503)
			io.WriteString(w, "PRIVATE_RESPONSE_BODY")
		case 2:
			w.WriteHeader(409)
			io.WriteString(w, "PRIVATE_RESPONSE_BODY")
		default:
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	var failures []error
	var outcomes []string
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Credential: testControlCredential, Timeout: time.Minute, Client: server.Client(), ControlTrace: func(context.Context, string) (string, string, func(string, string)) {
		return "", reference, func(outcome, code string) { outcomes = append(outcomes, outcome+":"+code) }
	}, ControlFailure: func(_ context.Context, _, ref string, err error) {
		if ref != reference {
			t.Error("attempt reference mismatch")
		}
		failures = append(failures, err)
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{503, 409} {
		_, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"})
		var failure *RequestFailure
		if !errors.As(err, &failure) || failure.DiagnosticStatus() != status || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatalf("unsafe or missing status: %v", err)
		}
		if status == 409 && !errors.Is(err, ErrNodeObservationStale) {
			t.Fatal("stale fencing was lost")
		}
	}
	if _, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err != nil {
		t.Fatal("control did not recover", err)
	}
	if len(failures) != 1 || strings.Join(outcomes, ",") != "failed:control_request_failed,rejected:invalid,success:ok" {
		t.Fatalf("attempt ownership: %v %d", outcomes, len(failures))
	}
	original := &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
	offline := controlClient(t, func(*http.Request) (*http.Response, error) { return nil, original })
	for _, revocations := range []bool{false, true} {
		var err error
		if revocations {
			_, err = offline.Revocations(context.Background())
		} else {
			_, err = offline.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"})
		}
		var cause *net.OpError
		if !errors.Is(err, ErrControlUnavailable) || !errors.Is(err, syscall.ECONNREFUSED) || !errors.As(err, &cause) || cause != original {
			t.Fatal("transport cause lost")
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Heartbeat(canceled, NodeObservation{NodeID: "edge"}); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrControlUnavailable) {
		t.Fatal("cancellation cause lost")
	}
}

// Audit T11: the heartbeat answer carries the server's edge ingress limits; a server without
// them (204) leaves the answer empty, and an invalid set is refused, never applied.
func TestHeartbeatAnswerCarriesIngressLimits(t *testing.T) {
	answer := ""
	client := controlClient(t, func(*http.Request) (*http.Response, error) {
		if answer == "" {
			return response(http.StatusNoContent, ""), nil
		}
		return response(http.StatusOK, answer), nil
	})
	if got, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err != nil || got.IngressLimits != nil {
		t.Fatalf("204 heartbeat = %+v, %v", got, err)
	}
	set := edgelimits.Default()
	set.Account.BytesPerSecond = 500 << 20
	raw, err := json.Marshal(map[string]any{"ingress_limits": set})
	if err != nil {
		t.Fatal(err)
	}
	answer = string(raw)
	if got, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err != nil || got.IngressLimits == nil || *got.IngressLimits != set {
		t.Fatalf("heartbeat answer = %+v, %v", got, err)
	}
	set.Account.BytesPerSecond = 0
	raw, _ = json.Marshal(map[string]any{"ingress_limits": set})
	answer = string(raw)
	if got, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); !errors.Is(err, ErrControlUnavailable) || got.IngressLimits != nil {
		t.Fatalf("invalid limits = %+v, %v", got, err)
	}
}

// The answer's drain_deadline is Unix seconds and positive; anything else is a refused answer, never applied.
func TestNodeAnswerDrainDeadlineIsValidated(t *testing.T) {
	answer := ""
	client := controlClient(t, func(*http.Request) (*http.Response, error) { return response(http.StatusOK, answer), nil })
	answer = `{"drain_deadline":1800000000}`
	if got, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err != nil || got.DrainDeadline == nil || *got.DrainDeadline != 1800000000 {
		t.Fatalf("heartbeat answer = %+v, %v", got, err)
	}
	answer = `{"ingress_limits":null}`
	if got, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err != nil || got.DrainDeadline != nil {
		t.Fatalf("answer without a deadline = %+v, %v", got, err)
	}
	for _, bad := range []string{`{"drain_deadline":0}`, `{"drain_deadline":-5}`, `{"drain_deadline":"soon"}`} {
		answer = bad
		if got, err := client.Heartbeat(context.Background(), NodeObservation{NodeID: "edge"}); err == nil || got.DrainDeadline != nil {
			t.Fatalf("%s accepted: %+v, %v", bad, got, err)
		}
	}
}

// F21-38: the client sends the version of the route answer it holds and keeps it when the
// server answers "unchanged", so an idle edge does not re-receive its whole route set.
func TestHTTPClientRouteSnapshotAsksForAVersion(t *testing.T) {
	var sent []string
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		var in struct {
			Version string `json:"version"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		sent = append(sent, in.Version)
		if in.Version == "v1" {
			return response(http.StatusOK, `{"complete":true,"unchanged":true,"version":"v1"}`), nil
		}
		return response(http.StatusOK, `{"complete":true,"version":"v1","routes":[{"assignment_id":"assignment_1","route_id":"route_1","kind":"tunnel_http_wss"}]}`), nil
	})
	client.routesGap = time.Hour
	for i := 0; i < 3; i++ {
		snapshot, err := client.DesiredRouteSnapshot(context.Background(), "edge_1", "epoch_1")
		if err != nil || !snapshot.Canonical || len(snapshot.Routes) != 1 || snapshot.Routes[0].RouteID != "route_1" {
			t.Fatalf("pull %d: %+v, %v", i, snapshot, err)
		}
		if i == 1 { // the quiet gap passes: the next pull asks the server again
			client.routesGap = time.Nanosecond
		}
	}
	// pull 0 full; pull 1 asks and is unchanged; pull 2 asks again after the gap. Within the gap
	// (pulls inside it) no request is made: a minute of 5 s pulls is 6 requests, not 12.
	if strings.Join(sent, ",") != ",v1,v1" {
		t.Fatalf("versions sent = %q", sent)
	}
	client.routesGap = time.Hour
	client.routesQuiet = time.Now()
	before := len(sent)
	for i := 0; i < 12; i++ {
		if _, err := client.DesiredRouteSnapshot(context.Background(), "edge_1", "epoch_1"); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != before {
		t.Fatalf("%d route requests inside the quiet gap, want none", len(sent)-before)
	}
	// A tunnel assignment change ends the gap: the wake's pull asks the server, once.
	client.RoutesChanged()
	for i := 0; i < 2; i++ {
		if _, err := client.DesiredRouteSnapshot(context.Background(), "edge_1", "epoch_1"); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != before+1 {
		t.Fatalf("%d route requests after a tunnel change, want 1", len(sent)-before)
	}
}

// A process that released to its replacement (or has not taken over yet) is silent: a control request failing
// then is not reported as a control failure; on the reporting process it is.
func TestControlFailureIsReportedOnlyByTheReportingProcess(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "control down", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	var reported atomic.Int32
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Client: server.Client(), Credential: strings.Repeat("x", 32), Timeout: time.Minute, ControlFailure: func(context.Context, string, string, error) { reported.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, _ = client.IngressDecisions(ctx, "edge_01", "epoch_0001", "")
	if reported.Load() != 1 {
		t.Fatalf("a failure on the reporting process was reported %d times, want 1", reported.Load())
	}
	client.SetSilent(true)
	_, _ = client.IngressDecisions(ctx, "edge_01", "epoch_0001", "")
	if reported.Load() != 1 || !client.Silent() {
		t.Fatalf("a failure on a silent process was reported (%d reports)", reported.Load())
	}
}

// F21-168: an edge's route snapshot is every route of that node across all accounts, so it arrives in pages of the
// server's size. One answer of 1,000 tunnels was 1.1 MB, over the 1 MiB of a control document, and the edge dropped it whole.
func TestHTTPClientReadsARouteSnapshotPageByPage(t *testing.T) {
	const routes, pageSize = 1000, 256
	route := func(i int) string {
		return `{"assignment_id":"assignment_` + strconv.Itoa(i) + `","route_id":"route_` + strconv.Itoa(i) + `","kind":"tunnel_http_wss","padding":"` + strings.Repeat("p", 1500) + `"}`
	}
	var cursors []string
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		var input struct {
			Version string `json:"version"`
			Cursor  string `json:"cursor"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Fatal(err)
		}
		cursors = append(cursors, input.Cursor)
		start := 0
		if input.Cursor != "" {
			start, _ = strconv.Atoi(input.Cursor)
		} else if input.Version != "" {
			t.Fatalf("a first page asked with held version %q", input.Version)
		}
		end := min(start+pageSize, routes)
		var body strings.Builder
		for i := start; i < end; i++ {
			if i > start {
				body.WriteString(",")
			}
			body.WriteString(route(i))
		}
		next := ""
		if end < routes {
			next = `,"next_cursor":"` + strconv.Itoa(end) + `"`
		}
		answer := `{"complete":` + strconv.FormatBool(end == routes) + `,"version":"v1"` + next + `,"routes":[` + body.String() + `]}`
		if len(answer) > maxControlDocument {
			t.Fatalf("a page is %d bytes, over the control document limit", len(answer))
		}
		return response(http.StatusOK, answer), nil
	})
	snapshot, err := client.DesiredRouteSnapshot(context.Background(), "edge_1", "epoch_1")
	if err != nil || !snapshot.Complete || len(snapshot.Routes) != routes {
		t.Fatalf("snapshot of %d routes in pages: %d routes, complete %v, %v", routes, len(snapshot.Routes), snapshot.Complete, err)
	}
	seen := map[string]bool{}
	for _, r := range snapshot.Routes {
		seen[r.RouteID] = true
	}
	if len(seen) != routes || !seen["route_0"] || !seen["route_999"] || len(cursors) != 4 {
		t.Fatalf("%d distinct routes, cursors %v", len(seen), cursors)
	}
}

func TestHTTPClientRefusesARouteSnapshotThatChangedBetweenPages(t *testing.T) {
	calls := 0
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return response(http.StatusOK, `{"complete":false,"version":"v1","next_cursor":"1","routes":[{"assignment_id":"a1","route_id":"r1","kind":"tunnel_http_wss"}]}`), nil
		}
		return response(http.StatusOK, `{"complete":true,"version":"v2","routes":[{"assignment_id":"a2","route_id":"r2","kind":"tunnel_http_wss"}]}`), nil
	})
	if snapshot, err := client.DesiredRouteSnapshot(context.Background(), "edge_1", "epoch_1"); !errors.Is(err, ErrControlUnavailable) || !errors.Is(err, ErrRouteSnapshotMoved) || len(snapshot.Routes) != 0 {
		t.Fatalf("pages of two versions were joined: %d routes, %v", len(snapshot.Routes), err)
	}
}

// F21-168: a node reports every route it serves. One request of 1,000 took longer than the edge's control timeout, was
// cancelled and rolled back each time, and no route was ever reported ready; reports go in batches that commit on their own.
func TestHTTPClientReportsRouteObservationsInBatches(t *testing.T) {
	var sizes []int
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		var input struct {
			Routes []RouteObservation `json:"routes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(input.Routes))
		return response(http.StatusNoContent, ""), nil
	})
	// More routes than the old 4,096 limit: reported in batches, none refused.
	observations := make([]RouteObservation, 5050)
	for i := range observations {
		observations[i] = RouteObservation{RouteID: "route_" + strconv.Itoa(i), RouteRevision: 1, EdgeNodeID: "edge", ConnectorGeneration: 1}
	}
	if err := client.ObserveRoutes(context.Background(), "edge", observations); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 51 || sizes[0] != routeObservationBatch || sizes[50] != 50 {
		t.Fatalf("%d batches, first %d, last %d; want 50 of %d and one of 50", len(sizes), sizes[0], sizes[len(sizes)-1], routeObservationBatch)
	}
}

// A refused control request names who answered and what it said: the prod edge logged usage 400s the server's log
// never showed, and the failure carried only the status (FIX-EDGE-USAGE).
func TestRefusedControlRequestKeepsResponderAndBodyExcerpt(t *testing.T) {
	answer := func(header, value, body string) *HTTPClient {
		return controlClient(t, func(*http.Request) (*http.Response, error) {
			r := response(http.StatusBadRequest, body)
			r.Header.Set(header, value)
			return r, nil
		})
	}
	report := UsageReport{OperationID: "op", Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}}
	for _, tc := range []struct {
		client          *HTTPClient
		responder, body string
	}{
		{answer("Request-Id", "request_0f8fad5b-d9cb-469f-a165-70867728950e", `{"code":"invalid_request"}`+"\n\x1b[31m"+strings.Repeat("y", 400)),
			"server request request_0f8fad5b-d9cb-469f-a165-70867728950e", `{code: invalid_request}`},
		{answer("Via", "1.1 proxy", "bad request"), "via <id> proxy", "bad request"},
	} {
		_, err := tc.client.ReportUsage(context.Background(), report)
		var failure *RequestFailure
		if !errors.As(err, &failure) || failure.Status != http.StatusBadRequest {
			t.Fatalf("err = %v", err)
		}
		responder, body := failure.DiagnosticResponse()
		if responder != tc.responder || !strings.HasPrefix(body, tc.body) || len(body) > responseExcerptBytes || strings.ContainsAny(body, "\n\x1b") {
			t.Fatalf("responder %q body %q", responder, body)
		}
	}
}

// The excerpt goes to the journal and to error reports, so no value in an answer may be in it.
func TestRefusedControlRequestExcerptCarriesNoValues(t *testing.T) {
	client := controlClient(t, func(*http.Request) (*http.Response, error) {
		r := response(http.StatusBadRequest, `{"code":"invalid_request","message":"marta@example.com used pbt_9f8e7d6c on files.acme-payroll.dev from 203.0.113.7: open /home/marta/key"}`)
		r.Header.Set("Server", "gateway.acme-payroll.dev")
		return r, nil
	})
	_, err := client.ReportUsage(context.Background(), UsageReport{OperationID: "op", Interval: [2]time.Time{time.Unix(1, 0), time.Unix(2, 0)}})
	var failure *RequestFailure
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v", err)
	}
	responder, body := failure.DiagnosticResponse()
	for _, leaked := range []string{"marta", "acme-payroll", "pbt_9f8e7d6c"} {
		if strings.Contains(responder+body, leaked) {
			t.Errorf("%q came out: responder %q body %q", leaked, responder, body)
		}
	}
	if !strings.Contains(body, "invalid_request") || !strings.Contains(body, "203.0.113.7") || responder != "server header <host>" {
		t.Errorf("the refusal is not named: responder %q body %q", responder, body)
	}
}

func TestHTTPClientInstallsLargeRevocationSnapshot(t *testing.T) {
	const total = 10001
	ids := make([]string, total)
	for i := range ids {
		ids[i] = strings.Repeat("j", 128) + strconv.Itoa(i)
	}
	raw, err := json.Marshal(auth.RevocationDocument{JTIs: ids})
	if err != nil || len(raw) <= maxControlDocument {
		t.Fatalf("fixture length = %d, encoding error = %v", len(raw), err)
	}
	client := controlClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/trust/revocations" {
			return response(http.StatusNotFound, ""), nil
		}
		return response(http.StatusOK, string(raw)), nil
	})
	snapshot := auth.NewSnapshot()
	data, err := client.Revocations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.ReplaceRevocations(data); err != nil {
		t.Fatal(err)
	}
	revoked, err := snapshot.Revoked(t.Context(), admission.Claims{JTI: ids[total-1]})
	if err != nil || !revoked {
		t.Fatalf("last credential revoked = %v, error = %v", revoked, err)
	}
}
