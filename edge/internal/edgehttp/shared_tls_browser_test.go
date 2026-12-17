package edgehttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

// exchangeBudget bounds a dial or an HTTP exchange that returns the moment it completes or the edge refuses it. It
// elapses only when the exchange hangs; a loaded host (TLS handshakes taking seconds) never makes it fire.
const exchangeBudget = 60 * time.Second

func dialTLS(address string, config *tls.Config) (*tls.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), exchangeBudget)
	defer cancel()
	conn, err := (&tls.Dialer{Config: config}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	return conn.(*tls.Conn), nil
}

func TestSharedTLSBrowserAuthorization(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(map[bool]string{false: "authorized", true: "revoked"}[denied], func(t *testing.T) {
			match, decision := browserTestMatch()
			decision.ExpiresAt = time.Now().Add(8 * time.Second)
			authority := &browserAuthorityTest{decision: decision}
			if denied {
				authority.failure = control.ErrBrowserDenied
			}
			browser := &BrowserAccess{Authority: authority}
			clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
			clientTLS.ServerName = match.Host
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer registry.Close()
			ingress := &tlsAuthorityFixture{}
			ingress.set(decision)
			// The logical route matcher does not know this customer alias.
			shared := newTestSharedTLSListener(t, raw, ingress, registry, func(string) bool { return false }, "")
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, finish, ok := browser.authorize(w, r, match)
				defer finish()
				if ok {
					_, _ = io.WriteString(w, "authorized application")
				}
			})}
			defer server.Close()
			go server.ServeTLS(shared, "", "")
			transport := &http.Transport{TLSClientConfig: clientTLS, ForceAttemptHTTP2: true, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, raw.Addr().String())
			}}
			defer transport.CloseIdleConnections()
			request, _ := http.NewRequest("GET", "https://"+match.Host+"/", nil)
			request.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "token"})
			request.Header.Set("Sec-Fetch-Site", "same-origin")
			response, err := (&http.Client{Transport: transport, Timeout: exchangeBudget}).Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.ProtoMajor != 2 {
				t.Fatal("browser HTTP2 not preserved")
			}
			if denied {
				if response.StatusCode != 403 { // a live route never answers a refused visitor "not found"
					t.Fatalf("revoked browser status=%d", response.StatusCode)
				}
			} else if response.StatusCode != 200 || string(body) != "authorized application" {
				t.Fatalf("authorized browser status=%d", response.StatusCode)
			}
			expired := decision
			expired.ExpiresAt = time.Now().Add(-time.Second)
			ingress.set(expired)
			expiredConnection, expiredErr := dialTLS(raw.Addr().String(), clientTLS)
			if expiredErr == nil {
				expiredConnection.Close()
				t.Fatal("expired customer alias authority accepted TLS")
			}
			ingress.set()
			connection, err := dialTLS(raw.Addr().String(), clientTLS)
			if err == nil {
				connection.Close()
				t.Fatal("withdrawn customer alias accepted TLS")
			}
			unknownTLS := clientTLS.Clone()
			unknownTLS.ServerName = "logical-managed.preview.example.test"
			// Isolate ingress classification from certificate hostname validation.
			unknownTLS.InsecureSkipVerify = true
			connection, err = dialTLS(raw.Addr().String(), unknownTLS)
			if err == nil {
				connection.Close()
				t.Fatal("unadvertised managed hostname accepted TLS")
			}

		})
	}
}

type sharedTLSOutageAuthority struct {
	tlsAuthorityFixture
	unavailable atomic.Bool
}

func (a *sharedTLSOutageAuthority) SnapshotForHost(ctx context.Context, hostname string) ([]connectorprotocol.IngressDecision, error) {
	return testSnapshotForHost(ctx, a, hostname)
}

func (a *sharedTLSOutageAuthority) Snapshot(ctx context.Context) ([]connectorprotocol.IngressDecision, error) {
	if a.unavailable.Load() {
		return nil, errors.New("control unavailable")
	}
	return a.tlsAuthorityFixture.Snapshot(ctx)
}
func TestSharedTLSAuthorityOutageAndRecovery(t *testing.T) {
	for _, host := range []string{"infrastructure.test", "application.test"} {
		t.Run(host, func(t *testing.T) {
			clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
			clientTLS.ServerName = host
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer registry.Close()
			authority := &sharedTLSOutageAuthority{}
			_, httpDecision := browserTestMatch()
			httpDecision.Binding.Hostname = host
			httpDecision.ExpiresAt = time.Now().Add(8 * time.Second)
			decisions := make([]connectorprotocol.IngressDecision, 4097)
			for i := range decisions {
				decisions[i] = httpDecision
				decisions[i].Binding.Hostname = fmt.Sprintf("unrelated-%d.example.test", i)
			}
			if host == "application.test" {
				decisions = append(decisions, httpDecision)
			}
			authority.set(decisions...)
			authority.unavailable.Store(true)
			manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", InfrastructureHostname: "infrastructure.test", Authority: authority, Routes: registry, PreviewHTTPSAuthority: func(context.Context, string) error { return control.ErrBrowserDenied }})
			if err != nil {
				raw.Close()
				t.Fatal(err)
			}
			shared, err := manager.WrapTLSListener(raw, func(name string) bool { return name == host }, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer shared.Close()
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ready") })}
			defer server.Close()
			go server.ServeTLS(shared, "", "")
			transport := &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, raw.Addr().String())
			}}
			defer transport.CloseIdleConnections()
			dial := func() error {
				response, err := (&http.Client{Transport: transport, Timeout: exchangeBudget}).Get("https://" + host + "/.well-known/paperboat-installation")
				if err != nil {
					return err
				}
				defer response.Body.Close()
				body, err := io.ReadAll(response.Body)
				if err != nil {
					return err
				}
				if response.StatusCode != 200 || string(body) != "ready" {
					return errors.New("infrastructure HTTPS handler not reached")
				}
				return nil
			}
			err = dial()
			if host == "infrastructure.test" && err != nil {
				t.Fatal("reserved infrastructure unavailable during control outage", err)
			}
			if host == "application.test" && err == nil {
				t.Fatal("dynamic hostname accepted without authority")
			}
			authority.unavailable.Store(false)
			if err = dial(); err != nil {
				t.Fatal("large refreshed authority did not restore HTTPS", err)
			}
		})
	}
}

func TestSharedTLSReservedIPNoSNIRequiresHTTPSBinding(t *testing.T) {
	for _, bound := range []bool{true, false} {
		t.Run(map[bool]string{true: "bound", false: "unbound"}[bound], func(t *testing.T) {
			clientTLS, serverTLS, _, _, _ := task24Certificates(t)
			// An IP ServerName emits no SNI. Keep exact certificate authentication.
			clientTLS.ServerName = "127.0.0.1"
			clientTLS.InsecureSkipVerify = true
			expected := serverTLS.Certificates[0].Certificate[0]
			clientTLS.VerifyConnection = func(state tls.ConnectionState) error {
				if len(state.PeerCertificates) == 0 || !bytes.Equal(state.PeerCertificates[0].Raw, expected) {
					return errors.New("wrong fixture certificate")
				}
				return nil
			}
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer registry.Close()
			manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", InfrastructureHostname: "93.184.216.35", Authority: &tlsAuthorityFixture{}, Routes: registry})
			if err != nil {
				raw.Close()
				t.Fatal(err)
			}
			shared, err := manager.WrapTLSListener(raw, func(host string) bool { return bound && host == "93.184.216.35" }, nil)
			if err != nil {
				raw.Close()
				t.Fatal(err)
			}
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })}
			defer server.Close()
			go server.ServeTLS(shared, "", "")
			transport := &http.Transport{TLSClientConfig: clientTLS}
			defer transport.CloseIdleConnections()
			response, err := (&http.Client{Transport: transport, Timeout: exchangeBudget}).Get("https://" + raw.Addr().String() + "/")
			if !bound {
				if err == nil {
					response.Body.Close()
					t.Fatal("no-SNI accepted without reserved HTTPS binding")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 200 {
				t.Fatal("reserved infrastructure HTTPS not forwarded")
			}
		})
	}
}

func TestSharedTLSRuntimeCarrierAuthority(t *testing.T) {
	testSharedTLSAdmittedCarrierAuthority(t, "runtime")
}

func TestSharedTLSRestrictedPreviewCarrierAuthority(t *testing.T) {
	for _, mode := range []string{"private", "team", "public", "unadmitted"} {
		t.Run(mode, func(t *testing.T) { testSharedTLSAdmittedCarrierAuthority(t, mode) })
	}
}

func testSharedTLSAdmittedCarrierAuthority(t *testing.T, mode string) {
	t.Helper()

	const host = "machine.runtime.example.test"
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
	clientTLS.ServerName = host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	identity := testEdgePreviewIdentity(1, 1)
	carrier, _ := testEdgePreviewCarrierPair(t, identity)
	value := DataCarrierPreviewRoute{RouteID: "runtime_route", Hostname: host, Kind: runtimewire.RouteKind, EdgeProcessEpoch: "edge_epoch_1", Revision: 1, AttachmentGeneration: 1, Identity: identity, Server: carrier, ExpiresAt: time.Now().Add(150 * time.Millisecond)}
	if mode == "runtime" || mode == "unadmitted" {
		if mode == "unadmitted" {
			value.Kind = dataCarrierPreviewPrivateRouteKind
			value.AccessMode = "private"
			value.AttachmentGeneration = 0
		}
		if err = registry.Attach(value); err != nil {
			t.Fatal(err)
		}
	} else {
		d := publicTCPDecision(time.Now().UTC(), 443)
		d.Binding.AccountID, d.Binding.HostID, d.Binding.TunnelID = identity.AccountID, identity.HostID, identity.TunnelID
		d.ConnectorID, d.SessionID = identity.ConnectorID, identity.SessionID
		d.ProcessGeneration, d.ConfigGeneration = identity.ProcessGeneration, identity.Generation
		d.EdgeProcessEpoch, d.Binding.Hostname = value.EdgeProcessEpoch, host
		d.Binding.RouteID, d.Binding.RouteGeneration, d.Binding.PublicationID = value.RouteID, value.Revision, "preview_tls"
		d.ExpiresAt = value.ExpiresAt
		admission := testPreviewCarrierAdmission(d, mode)
		if err = registry.AttachAdmission(admission, carrier); err != nil {
			t.Fatal(err)
		}
	}
	durable, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer durable.Close()
	authority := &sharedTLSOutageAuthority{}
	matcher := NewPreviewCarrierRouteMatcher(registry)
	shared := newSharedTLSListener(raw, authority, durable, matcher.HasHTTPSHostname, "infrastructure.test", matcher.HasAdmittedHTTPSHostname, nil, nil)
	assertSharedTLSCarrierAuthority(t, raw, shared, authority, clientTLS, serverTLS, value.ExpiresAt,
		mode != "unadmitted" && mode != "public", func() error {
			return registry.Detach(value.RouteID, identity, value.Revision)
		})
}

func assertSharedTLSCarrierAuthority(t *testing.T, raw net.Listener, shared net.Listener,
	authority *sharedTLSOutageAuthority, clientTLS, serverTLS *tls.Config,
	expiresAt time.Time, allowed bool, revoke func() error) {
	t.Helper()
	var err error
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	dial := func() error {
		conn, err := dialTLS(raw.Addr().String(), clientTLS)
		if err == nil {
			conn.Close()
		}
		return err
	}
	if !allowed {
		if err = dial(); err == nil {
			t.Fatal("resource without current TLS ownership accepted TLS")
		}
		return
	}
	if err = dial(); err != nil {
		t.Fatal("current admitted carrier rejected before HTTP", err)
	}
	if !expiresAt.IsZero() {
		time.Sleep(time.Until(expiresAt) + 10*time.Millisecond)
		if err = dial(); err != nil {
			t.Fatal("admitted carrier lost TLS ownership at credential expiry", err)
		}
	}
	authority.unavailable.Store(true)
	if err = dial(); err == nil {
		t.Fatal("admitted resource accepted without current ingress authority")
	}
	authority.unavailable.Store(false)
	if err = dial(); err != nil {
		t.Fatal("admitted resource did not recover", err)
	}
	if err = revoke(); err != nil {
		t.Fatal(err)
	}
	if err = dial(); err == nil {
		t.Fatal("withdrawn resource accepted TLS")
	}
}

func TestSharedTLSColdPreviewRefreshesExactAuthority(t *testing.T) {
	// "replaced once": the host attaches the route again while its first authorization runs (F7-08: a preview's first
	// visit then got 404); the current entry is authorized and served. "replaced admission" keeps replacing it: refused.
	// "outage page": the same outage on an edge that serves pages for names it does not serve: a 503, never the 404.
	for _, mode := range []string{"ready", "withdrawn", "outage", "outage page", "opaque conflict", "replaced admission", "replaced once", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			var replaced atomic.Bool
			const host = "cold.preview.example.test"
			identity := testEdgePreviewIdentity(1, 1)
			carrier, peer := testEdgePreviewCarrierPair(t, identity)
			defer carrier.Close()
			defer peer.Close()
			previews, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "preview.example.test", ProcessEpoch: "epoch_0001"})
			if err != nil {
				t.Fatal(err)
			}
			defer previews.Close()
			value := DataCarrierPreviewRoute{RouteID: "route_cold", Hostname: host, Kind: dataCarrierPreviewRouteKind, EdgeProcessEpoch: "epoch_0001", Revision: 1, Server: carrier, PreviewID: "preview_cold", ExpiresAt: time.Now().Add(time.Minute)}
			if mode != "unknown" {
				if err := previews.Attach(value); err != nil {
					t.Fatal(err)
				}
			}
			matcher := NewPreviewCarrierRouteMatcher(previews)
			d := publicTCPDecision(time.Now().UTC(), 443)
			d.Binding.Protocol = "http"
			d.Binding.OriginScheme = "http"
			d.Binding.PathPrefix = "/"
			d.Binding.ListenerID = ""
			d.Binding.PublicPort = 0
			d.Binding.Lifecycle = connectorprotocol.TunnelEphemeral
			d.Binding.Hostname = host
			d.Binding.PublicationID = value.PreviewID
			d.Binding.RouteID = value.RouteID
			d.Binding.AccountID = identity.AccountID
			d.Binding.TunnelID = identity.TunnelID
			d.Binding.HostID = identity.HostID
			d.ConnectorID = identity.ConnectorID
			d.SessionID = identity.SessionID
			d.ProcessGeneration = identity.ProcessGeneration
			d.ConfigGeneration = identity.Generation
			var calls atomic.Int32
			controlServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				decisions := []connectorprotocol.IngressDecision{}
				if n > 1 {
					if strings.HasPrefix(mode, "outage") {
						w.WriteHeader(503)
						return
					}
					if mode == "ready" || mode == "opaque conflict" || mode == "replaced admission" || mode == "replaced once" {
						decisions = append(decisions, d)
					}
					if mode == "opaque conflict" {
						conflict := d
						conflict.Binding.Lifecycle = connectorprotocol.TunnelDurable
						conflict.Binding.Protocol = "tls"
						conflict.Binding.OriginScheme = "tcp"
						conflict.Binding.PathPrefix = ""
						conflict.Binding.ListenerID = "listener_tls_443"
						conflict.Binding.PublicPort = 443
						decisions = append(decisions, conflict)
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": decisions})
			}))
			defer controlServer.Close()
			controlClient, err := control.NewHTTPClient(control.HTTPConfig{BaseURL: controlServer.URL, Client: controlServer.Client(), Credential: strings.Repeat("x", 32), Timeout: exchangeBudget})
			if err != nil {
				t.Fatal(err)
			}
			authority := &control.IngressAuthority{Client: controlClient, NodeID: d.EdgeNodeID, ProcessEpoch: d.EdgeProcessEpoch}
			if _, err = authority.Snapshot(t.Context()); err != nil {
				t.Fatal(err)
			}
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			routes, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer routes.Close()
			previewHTTPSAuthority := func(ctx context.Context, hostname string) error {
				return matcher.AuthorizePublicHTTPS(ctx, hostname, func(ctx context.Context, admission DataCarrierPreviewRoute) (connectorprotocol.IngressDecision, error) {
					decision, err := authority.ResolvePreview(ctx, admission.PreviewID, admission.Hostname, admission.Revision, connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: admission.Identity.AccountID, TunnelID: admission.Identity.TunnelID, ConnectorID: admission.Identity.ConnectorID, SessionID: admission.Identity.SessionID, ProcessGeneration: admission.Identity.ProcessGeneration, Generation: admission.Identity.Generation, RouteID: admission.RouteID, RequestID: "preview-authority", Kind: "http"})
					// The server dropped the publication: its carrier is withdrawn here too, which ends the wait for a decision.
					if mode == "withdrawn" && err != nil {
						if err := previews.Detach(admission.RouteID, admission.Identity, admission.Revision); err != nil {
							t.Fatal(err)
						}
					}
					if (mode == "replaced admission" || mode == "replaced once" && !replaced.Swap(true)) && err == nil {
						if err := previews.Detach(admission.RouteID, admission.Identity, admission.Revision); err != nil {
							t.Fatal(err)
						}
						if err := previews.Attach(admission); err != nil {
							t.Fatal(err)
						}
					}
					return decision, err
				})
			}
			shared := newSharedTLSListener(raw, authority, routes, matcher.HasHTTPSHostname, "", nil, previewHTTPSAuthority, nil)
			clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
			clientTLS.ServerName = host
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}
			defer server.Close()
			if mode == "outage page" {
				shared.ServeUnknownNamesWithPage(serverTLS)
				go server.ServeTLS(shared, "", "")
				client := &http.Client{Timeout: exchangeBudget, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
				}}}
				response, err := client.Get("https://" + host + "/")
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("X-Paperboat-Error") != "control_unavailable" || response.Header.Get(referenceHeader) == "" {
					t.Fatalf("lookup failure answered %d %q, want 503 control_unavailable with a reference", response.StatusCode, response.Header.Get("X-Paperboat-Error"))
				}
				return
			}
			go server.ServeTLS(shared, "", "")
			conn, err := dialTLS(raw.Addr().String(), clientTLS)
			if err == nil {
				conn.Close()
			}
			if (mode == "ready" || mode == "replaced once") && err != nil {
				t.Fatalf("first ready preview TLS handshake failed: %v", err)
			}
			if mode != "ready" && mode != "replaced once" && err == nil {
				t.Fatal("denied preview or opaque protocol conflict accepted HTTPS")
			}
			wantCalls := int32(2)
			if mode == "unknown" {
				wantCalls = 1
			}
			// The second request is made after the handshake returns to the client; wait for it, then
			// require that no more arrive.
			for deadline := time.Now().Add(exchangeBudget); calls.Load() < wantCalls && time.Now().Before(deadline); {
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
			if calls.Load() != wantCalls {
				t.Fatalf("authority requests=%d want%d", calls.Load(), wantCalls)
			}
		})
	}
}

func TestSharedTLSRestrictedDurableCarrierAuthority(t *testing.T) {
	for _, mode := range []string{"private", "team", "public", "unadmitted", "foreign_config", "withdrawn", "unbound"} {
		t.Run(mode, func(t *testing.T) {
			const host = "service.customer.test"
			clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
			clientTLS.ServerName = host
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { raw.Close() })
			rules := route.NewRegistry("preview.example.test", "runtime.example.test")
			defer rules.Close()
			rule := replicaRule()
			rule.Hostname, rule.PathPrefix, rule.MatchType = host, "/application", route.MatchExact
			rule.Target, rule.OriginScheme, rule.AccessMode = rule.RouteID, "http", mode
			if mode == "unadmitted" || mode == "foreign_config" || mode == "withdrawn" || mode == "unbound" {
				rule.AccessMode = "private"
			}
			if mode == "withdrawn" {
				rule.DesiredState = "disabled"
			}
			rule.Revision = rule.RouteGeneration
			if err = rules.ApplyGeneration(t.Context(), 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, 0); err != nil {
				t.Fatal(err)
			}
			durable, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			if err != nil {
				t.Fatal(err)
			}
			defer durable.Close()
			identity := replicaIdentity(rule.HostID, rule.ConnectorID, rule.ConnectorSessionID, rule.ConfigGeneration)
			carrier, _ := testEdgePreviewCarrierPair(t, identity)
			state := replicaState(rule, rule.ConfigGeneration, rule.AssignmentID, "zone_a", time.Millisecond, 4)
			if mode == "foreign_config" {
				state.RouteBindings[0].ConfigContentHash = "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
			}
			if mode == "unbound" {
				if err = durable.AttachBound(carrier, "machine-key", "machine-thumb"); err != nil {
					t.Fatal(err)
				}
			} else if mode != "unadmitted" {
				if err = durable.AttachReplica(carrier, "machine-key", "machine-thumb", state); err != nil {
					t.Fatal(err)
				}
			}
			authority := &sharedTLSOutageAuthority{}
			// Restricted routes have no public forwarding grant; use the same
			// admitted-carrier owner as production assembly.
			shared := newSharedTLSListener(raw, authority, durable, rules.HasHTTPSHostname, "infrastructure.test", func(host string) bool { return durable.HasAdmittedHTTPSHostname(host, rules) }, nil, nil)
			assertSharedTLSCarrierAuthority(t, raw, shared, authority, clientTLS, serverTLS, time.Time{}, mode == "private" || mode == "team", func() error { return durable.Detach(carrier) })
		})
	}
}

type takedownAuthority struct {
	tlsAuthorityFixture
	denied map[string]bool
}

func (a *takedownAuthority) Withheld(host string) bool { return a.denied[host] }

// A taken-down route must still complete TLS so the request can be answered with the takedown page;
// otherwise it looked like an unknown name and the connection was closed during the handshake. A name
// that is simply unknown stays closed.
func TestSharedTLSTakenDownRouteCompletesTLSAndUnknownNameDoesNot(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	authority := &takedownAuthority{denied: map[string]bool{match.Host: true}}
	// The route matcher knows the managed hostname; the snapshot has no decision for it.
	shared := newTestSharedTLSListener(t, raw, authority, registry, func(host string) bool { return host == match.Host }, "")
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	connection, err := dialTLS(raw.Addr().String(), clientTLS)
	if err != nil {
		t.Fatalf("a taken-down route did not complete TLS: %v", err)
	}
	connection.Close()
	authority.denied = nil
	connection, err = dialTLS(raw.Addr().String(), clientTLS)
	if err == nil {
		connection.Close()
		t.Fatal("a route with no decision and no takedown completed TLS")
	}
}

type ownerOfflineAuthority struct {
	tlsAuthorityFixture
	host   string
	asleep atomic.Bool
}

func (a *ownerOfflineAuthority) OwnerOffline(host string) bool {
	return a.asleep.Load() && host == a.host
}

// tunnelOfflineAuthority lists host as a tunnel whose machine stopped serving it while stopped is set.
type tunnelOfflineAuthority struct {
	tlsAuthorityFixture
	host    string
	stopped atomic.Bool
}

func (a *tunnelOfflineAuthority) TunnelOffline(host string) bool {
	return a.stopped.Load() && host == a.host
}

// serverWithheldAuthority lists host as withheld for the server's own failure while failed is set.
type serverWithheldAuthority struct {
	tlsAuthorityFixture
	host   string
	failed atomic.Bool
}

func (a *serverWithheldAuthority) Unavailable(host string) bool {
	return a.failed.Load() && host == a.host
}

// 2026-11-17 prod: a foreground preview whose machine slept answered the branded 404 for 15 min instead of its
// "machine offline" 503. The carrier was gone, so the route matcher no longer named the host and the offline grant
// (inside the matcher gate) never ran. The server's offline list alone must reach the HTTPS handler; so must its
// list of routes withheld for its own failure (their page is a 503, never the unknown-name 404).
func TestSharedTLSOwnerOfflinePreviewWithNoCarrierReachesTheHTTPSHandler(t *testing.T) {
	offline := &ownerOfflineAuthority{}
	withheld := &serverWithheldAuthority{}
	stopped := &tunnelOfflineAuthority{}
	for name, c := range map[string]struct {
		authority PublicTCPAuthority
		host      *string
		listed    *atomic.Bool
	}{"owner offline": {offline, &offline.host, &offline.asleep}, "server withheld": {withheld, &withheld.host, &withheld.failed},
		// G-17: a stopped tunnel with no holder to forward to answered the unknown-name 404 on this edge.
		"tunnel stopped": {stopped, &stopped.host, &stopped.stopped}} {
		t.Run(name, func(t *testing.T) { testListedNameReachesTheHTTPSHandler(t, c.authority, c.host, c.listed) })
	}
}

func testListedNameReachesTheHTTPSHandler(t *testing.T, authority PublicTCPAuthority, host *string, listed *atomic.Bool) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	*host = match.Host
	listed.Store(true)
	shared := newTestSharedTLSListener(t, raw, authority, registry, func(string) bool { return false }, "")
	shared.ServeUnknownNamesWithPage(serverTLS)
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	client := &http.Client{Timeout: exchangeBudget, Transport: &http.Transport{TLSClientConfig: clientTLS, DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
	}}}
	response, err := client.Get("https://" + match.Host + "/")
	if err != nil {
		t.Fatalf("a listed name did not complete TLS: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want the HTTPS handler's 503 (not the unknown-name 404)", response.StatusCode)
	}
	listed.Store(false)
	if response, err = client.Get("https://" + match.Host + "/"); err == nil {
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("a name off the list: status %d, want the unknown-name 404", response.StatusCode)
		}
	}
}

// 2026-11-04: a stopped preview (no live decision, gone from the route matcher) dropped the TLS handshake.
// With the unknown-name page configured the edge completes a real handshake for that name and answers the
// branded 404 itself; the HTTPS handler (the path to an origin) is never reached.
func TestSharedTLSUnknownNameCompletesTLSWithNotFoundPageOnly(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	shared := newTestSharedTLSListener(t, raw, &takedownAuthority{}, registry, func(string) bool { return false }, "")
	shared.ServeUnknownNamesWithPage(serverTLS)
	reached := make(chan struct{}, 1)
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached <- struct{}{} })}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	client := &http.Client{Timeout: exchangeBudget, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
	}}}
	response, err := client.Get("https://" + match.Host + "/")
	if err != nil {
		t.Fatalf("an unknown name did not complete TLS: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound || !strings.Contains(string(body), notFoundMessage) {
		t.Fatalf("unknown name answer = %d %q", response.StatusCode, body)
	}
	select {
	case <-reached:
		t.Fatal("an unknown name reached the HTTPS handler")
	default:
	}
}

// A signed-in visitor of a name that completes TLS only on the unknown-name page gets the not-found page with the
// switch-account link, and a signed-out page load starts sign-in like any name behind it.
func TestSharedTLSUnknownNameIsTheDeniedPage(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	shared := newTestSharedTLSListener(t, raw, &takedownAuthority{}, registry, func(string) bool { return false }, "")
	shared.ServeUnknownNamesWithPage(serverTLS)
	authority := &browserAuthorityTest{}
	shared.browser = &BrowserAccess{Authority: authority}
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("an unknown name reached the HTTPS handler") })}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	client := &http.Client{Timeout: exchangeBudget, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{TLSClientConfig: clientTLS, DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
	}}}
	get := func(signedIn bool) (*http.Response, string) {
		request, _ := http.NewRequest("GET", "https://"+match.Host+"/", nil)
		request.Header.Set("Sec-Fetch-Mode", "navigate")
		request.Header.Set("Sec-Fetch-Dest", "document")
		if signedIn {
			request.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "token"})
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response, string(body)
	}
	response, body := get(true)
	if response.StatusCode != 404 || !strings.Contains(body, notFoundMessage) || !strings.Contains(body, "Use a different account") || response.Header.Get("Set-Cookie") == "" {
		t.Fatalf("signed-in: %d %q", response.StatusCode, body)
	}
	// A name that exists elsewhere (control's 403 to the lookup): "no access" with the link, never "not found".
	authority.lookup = &control.RequestFailure{Status: http.StatusForbidden, Err: control.ErrBrowserNoAccess}
	if response, body = get(true); response.StatusCode != 403 || !strings.Contains(body, "Use a different account") {
		t.Fatalf("signed-in, name exists: %d %q", response.StatusCode, body)
	}
	authority.lookup = nil
	// The sign-in callback runs on this page too: a name control says exists (403) ends on "no access", one it says does
	// not exist (404) on the same 404, both with the link.
	for handoff, want := range map[string]int{"bah_denied": 403, "bah_nothing": 404} {
		callback, _ := http.NewRequest("POST", "https://"+match.Host+browserCallbackPath, strings.NewReader("transaction_id=bat_test&handoff="+handoff))
		callback.Header.Set("Origin", "https://login.example.test")
		callback.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		callback.AddCookie(&http.Cookie{Name: browserHandoffCookie, Value: "bat_test.nonce"})
		if response, err = client.Do(callback); err != nil {
			t.Fatal(err)
		}
		callbackBody, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != want || !strings.Contains(string(callbackBody), "Use a different account") {
			t.Fatalf("callback %s: %d %q", handoff, response.StatusCode, callbackBody)
		}
	}
	if response, _ = get(false); response.StatusCode != 303 || !strings.HasPrefix(response.Header.Get("Location"), "https://login.example.test/.paperboat/access/login?transaction_id=") {
		t.Fatalf("signed-out: %d %q", response.StatusCode, response.Header.Get("Location"))
	}
}

// Right after a handover takeover a host re-attaches its carrier late (the test host 2026-11-09: 404s for up to 6 s):
// its name is held until admitted, and answered not-found only when the grace ends or nothing is held for it.
func TestSharedTLSNameAdmittedAfterTakeoverIsServedNotAnswered404(t *testing.T) {
	for _, tc := range []struct {
		name         string
		grace        time.Duration
		admitAtCheck int // the admission lookup that first answers yes (it is polled while the name is held); 0: never
		wantStatus   int
	}{
		{"host re-attaches while the name is held", time.Minute, 4, http.StatusNoContent},
		{"never re-attaches: not found when the grace ends", 600 * time.Millisecond, 0, http.StatusNotFound},
		{"no takeover: not found at once, the name is not held", 0, 0, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			match, _ := browserTestMatch()
			clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
			clientTLS.ServerName = match.Host
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer registry.Close()
			var checks atomic.Int32
			admitted := func(string) bool { return tc.admitAtCheck > 0 && int(checks.Add(1)) >= tc.admitAtCheck }
			shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", admitted, nil, nil)
			shared.ServeUnknownNamesWithPage(serverTLS)
			shared.routeGrace = func() time.Duration { return tc.grace }
			shared.holdableName = func(string) bool { return true }
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
			defer server.Close()
			go server.ServeTLS(shared, "", "")
			client := &http.Client{Timeout: exchangeBudget, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
			}}}
			response, err := client.Get("https://" + match.Host + "/")
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != tc.wantStatus {
				t.Fatalf("status %d, want %d", response.StatusCode, tc.wantStatus)
			}
		})
	}
}

// lateDecisionAuthority publishes a public preview's http decision only after `after` snapshots: the server confirms a preview's
// attachment on the replacement edge a moment after the handover.
type lateDecisionAuthority struct {
	host      string
	after     int32 // snapshots that answer nothing before the decision appears (a held name polls)
	snapshots atomic.Int32
}

func (a *lateDecisionAuthority) SnapshotForHost(ctx context.Context, hostname string) ([]connectorprotocol.IngressDecision, error) {
	return testSnapshotForHost(ctx, a, hostname)
}

func (a *lateDecisionAuthority) Snapshot(context.Context) ([]connectorprotocol.IngressDecision, error) {
	if a.snapshots.Add(1) <= a.after {
		return nil, nil
	}
	d := publicTCPDecision(time.Now().UTC(), 443)
	d.Binding.Protocol, d.Binding.OriginScheme, d.Binding.PathPrefix = "http", "http", "/"
	d.Binding.ListenerID, d.Binding.PublicPort, d.Binding.Hostname = "", 0, a.host
	d.Binding.Lifecycle = connectorprotocol.TunnelEphemeral
	return []connectorprotocol.IngressDecision{d}, nil
}

func (a *lateDecisionAuthority) ResolveDecision(_ context.Context, d connectorprotocol.IngressDecision) (connectorprotocol.IngressDecision, error) {
	return d, nil
}

// A public preview is authorized by its ingress decision, not by HasAdmittedHTTPSHostname (restricted routes only):
// the held name must be re-authorized the same way (the test host 2026-11-09: a name held 14 s after its route attached).
func TestSharedTLSPublicPreviewDecisionAfterTakeoverIsServed(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	authority := &lateDecisionAuthority{host: match.Host, after: 4}
	shared := newSharedTLSListener(raw, authority, registry, func(string) bool { return true }, "", func(string) bool { return false },
		func(context.Context, string) error { return nil }, nil)
	shared.ServeUnknownNamesWithPage(serverTLS)
	shared.routeGrace = func() time.Duration { return time.Minute }
	shared.holdableName = func(string) bool { return true }
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	client := &http.Client{Timeout: exchangeBudget, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
	}}}
	response, err := client.Get("https://" + match.Host + "/")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent || authority.snapshots.Load() <= authority.after {
		t.Fatalf("status %d after %d snapshots, want 204 once the decision appeared (after %d)", response.StatusCode, authority.snapshots.Load(), authority.after)
	}
}

// R7 c2: a Pro public preview with a saved list of viewers has no public decision (the server drops it while the list
// is saved) and the snapshot marks its name sign-in. The node holding its live public carrier must still terminate TLS
// for it, so each signed-in viewer reaches the browser check; before this fix dispatch waited for a public http
// decision that never comes and answered every viewer from the not-found handler (404 after a good sign-in).
// Unmarked, or marked with no live carrier here, the name is still refused.
func TestSharedTLSListedPublicPreviewIsServedOnItsCarrier(t *testing.T) {
	for _, mode := range []string{"listed", "unmarked", "no carrier"} {
		t.Run(mode, func(t *testing.T) {
			const host = "listed.preview.example.test"
			identity := testEdgePreviewIdentity(1, 1)
			carrier, peer := testEdgePreviewCarrierPair(t, identity)
			defer carrier.Close()
			defer peer.Close()
			previews, err := NewDataCarrierPreviewRegistry(DataCarrierPreviewRegistryConfig{BaseDomain: "preview.example.test", ProcessEpoch: "epoch_0001"})
			if err != nil {
				t.Fatal(err)
			}
			defer previews.Close()
			if mode != "no carrier" {
				if err := previews.Attach(DataCarrierPreviewRoute{RouteID: "route_listed", Hostname: host, Kind: dataCarrierPreviewRouteKind, AccessMode: "public", EdgeProcessEpoch: "epoch_0001", Revision: 1, Server: carrier, PreviewID: "preview_listed", ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
					t.Fatal(err)
				}
			}
			matcher := NewPreviewCarrierRouteMatcher(previews)
			d := publicTCPDecision(time.Now().UTC(), 443)
			controlServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rules := []connectorprotocol.IngressIPRule{}
				if mode != "unmarked" {
					rules = append(rules, connectorprotocol.IngressIPRule{Hostname: host, SignIn: true})
				}
				json.NewEncoder(w).Encode(map[string]any{"complete": true, "decisions": []connectorprotocol.IngressDecision{}, "ip_rules": rules})
			}))
			defer controlServer.Close()
			controlClient, err := control.NewHTTPClient(control.HTTPConfig{BaseURL: controlServer.URL, Client: controlServer.Client(), Credential: strings.Repeat("x", 32), Timeout: exchangeBudget})
			if err != nil {
				t.Fatal(err)
			}
			authority := &control.IngressAuthority{Client: controlClient, NodeID: d.EdgeNodeID, ProcessEpoch: d.EdgeProcessEpoch}
			if _, err = authority.Snapshot(t.Context()); err != nil {
				t.Fatal(err)
			}
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			routes, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer routes.Close()
			// As paperboat-edge wires it (cmd/paperboat-edge buildServiceAssembly).
			previewHTTPSAuthority := func(ctx context.Context, hostname string) error {
				if authority.PreviewSignIn(hostname) {
					return matcher.AuthorizeSignInHTTPS(hostname)
				}
				return matcher.AuthorizePublicHTTPS(ctx, hostname, func(ctx context.Context, admission DataCarrierPreviewRoute) (connectorprotocol.IngressDecision, error) {
					return connectorprotocol.IngressDecision{}, connectorprotocol.ErrIngressDenied
				})
			}
			shared := newSharedTLSListener(raw, authority, routes, matcher.HasHTTPSHostname, "", nil, previewHTTPSAuthority, nil)
			clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
			clientTLS.ServerName = host
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })}
			defer server.Close()
			go server.ServeTLS(shared, "", "")
			conn, err := dialTLS(raw.Addr().String(), clientTLS)
			if err == nil {
				conn.Close()
			}
			if mode == "listed" && err != nil {
				t.Fatalf("listed public preview on its carrier: TLS refused: %v", err)
			}
			if mode != "listed" && err == nil {
				t.Fatal("an unmarked or carrier-less name was served")
			}
			if admit := shared.Admit(host); (admit == nil) != (mode == "listed") {
				t.Fatalf("Admit = %v (a peer's forwarded visitor is refused exactly when this node does not serve it)", admit)
			}
		})
	}
}

// The node's carrier tunnel name reaches this node's HTTPS handler without any route naming it and through a
// control outage; the same name is not served when it is not the tunnel name.
func TestSharedTLSCarrierTunnelNameIsServedHere(t *testing.T) {
	const host = "eu-alpha.runtime.test"
	for _, tunnel := range []string{host, ""} {
		t.Run("tunnel="+tunnel, func(t *testing.T) {
			clientTLS, serverTLS, _, _, _ := task24Certificates(t, host)
			clientTLS.ServerName = host
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer registry.Close()
			authority := &sharedTLSOutageAuthority{}
			authority.unavailable.Store(true)
			manager, err := NewPublicTCPListeners(PublicTCPListenerConfig{ListenHost: "127.0.0.1", InfrastructureHostname: "infrastructure.test", CarrierTunnelHostname: tunnel, Authority: authority, Routes: registry})
			if err != nil {
				raw.Close()
				t.Fatal(err)
			}
			shared, err := manager.WrapTLSListener(raw, func(string) bool { return false }, func(string) bool { return false })
			if err != nil {
				t.Fatal(err)
			}
			defer shared.Close()
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ready") })}
			defer server.Close()
			go server.ServeTLS(shared, "", "")
			transport := &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, raw.Addr().String())
			}}
			defer transport.CloseIdleConnections()
			response, err := (&http.Client{Transport: transport, Timeout: exchangeBudget}).Get("https://" + host + "/")
			if tunnel == "" {
				if err == nil {
					response.Body.Close()
					t.Fatal("a name with no route and no tunnel reached the HTTPS handler")
				}
				return
			}
			if err != nil {
				t.Fatalf("tunnel name during a control outage: %v", err)
			}
			defer response.Body.Close()
			if body, _ := io.ReadAll(response.Body); string(body) != "ready" {
				t.Fatalf("tunnel name answered %q, want this node's HTTPS handler", body)
			}
		})
	}
}
