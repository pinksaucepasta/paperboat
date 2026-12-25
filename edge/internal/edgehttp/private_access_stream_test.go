package edgehttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type privateAccessGrantAuthorizerFunc func(context.Context, string, connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error)

func (f privateAccessGrantAuthorizerFunc) AuthorizePrivateAccessGrant(ctx context.Context, grant string, request connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error) {
	return f(ctx, grant, request)
}

func (f privateAccessGrantAuthorizerFunc) RevalidatePrivateAccessGrant(ctx context.Context, grant string, request connectorprotocol.PrivateAccessRequest, _ string) (control.PrivateAccessGrantDecision, error) {
	return f(ctx, grant, request)
}

type privateTCPRouteSnapshot struct{ rules []route.RouteRule }

// Snapshot serves the rules as the durable admissions the route worker installs.
func (s privateTCPRouteSnapshot) Snapshot() []datacarrier.DurableAdmission {
	admissions := make([]datacarrier.DurableAdmission, 0, len(s.rules))
	for _, r := range s.rules {
		admissions = append(admissions, datacarrier.DurableAdmission{Identity: datacarrier.Identity{AccountID: r.AccountID, HostID: r.HostID, TunnelID: r.TunnelID, ConnectorID: r.ConnectorID, SessionID: r.ConnectorSessionID, ProcessGeneration: r.ConnectorProcessGeneration, Generation: r.ConfigGeneration},
			EdgeNodeID: r.Node, EdgeProcessEpoch: r.EdgeProcessEpoch, AssignmentID: r.AssignmentID, RouteID: r.RouteID, AssignmentGeneration: r.AssignmentGeneration, RouteGeneration: r.RouteGeneration, ConfigContentHash: r.ConfigContentHash, State: "active"})
	}
	return admissions
}

func TestPrivateTCPFullAuthenticatedEdgePath(t *testing.T) {
	now := time.Now().UTC()
	durableIdentity := datacarrier.Identity{AccountID: "account_1", HostID: "owner_1", TunnelID: "tunnel_1", ConnectorID: "connector_1", SessionID: "session_1", ProcessGeneration: 2, Generation: 3}
	accessorIdentity := durableIdentity
	accessorIdentity.HostID = "accessor_1"
	request := edgePrivateAccessRequest(now)
	request.AccountID, request.MachineID = accessorIdentity.AccountID, accessorIdentity.HostID
	request.ResourceID, request.RouteID = durableIdentity.TunnelID, "route_1"
	request.Audience, request.Protocol = "paperboat-tunnel-tcp", "tcp"
	request.Method, request.Host, request.Path = "", "", ""
	request.ConnectorID, request.CarrierSessionID = durableIdentity.ConnectorID, durableIdentity.SessionID
	request.ProcessGeneration, request.ConfigGeneration = durableIdentity.ProcessGeneration, durableIdentity.Generation
	rule := route.RouteRule{ID: request.RouteID, RouteID: request.RouteID, RouteGeneration: request.RouteGeneration, AssignmentID: "assignment_private_tcp", AssignmentGeneration: request.AssignmentGeneration, ResourceKind: "tunnel", SessionGeneration: request.SessionGeneration, AccountID: request.AccountID, HostID: durableIdentity.HostID, TunnelID: request.ResourceID, ConnectorID: request.ConnectorID, ConnectorSessionID: request.CarrierSessionID, ConnectorProcessGeneration: request.ProcessGeneration, ConfigGeneration: request.ConfigGeneration, ConfigContentHash: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Node: request.EdgeNodeID, EdgeProcessEpoch: request.EdgeProcessEpoch, Kind: route.TunnelPrivateTCP, Protocol: "private_tcp", AccessMode: "private"}

	t.Run("allow duplex beyond TTL until revocation", func(t *testing.T) {
		accessorServer, accessorClient := testEdgeLeaseCarrierPair(t, accessorIdentity)
		durableServer, durableClient := testEdgeLeaseCarrierPair(t, durableIdentity)
		registry, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
		if err != nil {
			t.Fatal(err)
		}
		defer registry.Close()
		state := replicaState(rule, durableIdentity.Generation, rule.AssignmentID, "zone_1", time.Millisecond, 4)
		if err := registry.AttachReplica(durableServer, "owner-key", "owner-thumb", state); err != nil {
			t.Fatal(err)
		}
		routeTarget := PrivateAccessRouteTarget{HTTP: PrivateAccessTargetFunc(func(context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
			t.Fatal("TCP reached Caddy target")
			return nil, nil
		}), Admissions: privateTCPRouteSnapshot{rules: []route.RouteRule{rule}}, Carriers: registry}
		var revoked atomic.Bool
		bridge, err := NewPrivateAccessStreamBridge(PrivateAccessStreamBridgeConfig{Authorizer: privateAccessGrantAuthorizerFunc(func(context.Context, string, connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error) {
			if revoked.Load() {
				return control.PrivateAccessGrantDecision{}, control.ErrPrivateAccessGrantForbidden
			}
			return control.PrivateAccessGrantDecision{DecisionID: "decision_private_live", Allowed: true, ExpiresAt: time.Now().Add(60 * time.Millisecond)}, nil
		}), Target: routeTarget, Clock: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { _ = bridge.Serve(ctx, accessorServer) }()
		originEdge, origin := net.Pipe()
		defer origin.Close()
		connectorDone := make(chan error, 1)
		connectorReady := make(chan error, 1)
		go func() {
			stream, open, err := durableClient.AcceptStream(ctx)
			if err != nil {
				connectorReady <- err
				connectorDone <- err
				return
			}
			if open.Kind != "tcp_private" || open.RouteID != rule.RouteID {
				err = errors.New("wrong durable stream")
				connectorReady <- err
				connectorDone <- err
				return
			}
			connectorReady <- nil
			payload := make([]byte, len("client-to-origin"))
			if _, err = io.ReadFull(stream, payload); err == nil {
				_, err = originEdge.Write(payload)
			}
			if err == nil {
				payload = make([]byte, len("origin-to-client"))
				_, err = io.ReadFull(originEdge, payload)
				if err == nil {
					_, err = stream.Write(payload)
				}
			}
			connectorDone <- err
		}()
		stream, err := accessorClient.OpenStream(ctx, connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: request.AccountID, TunnelID: accessorIdentity.TunnelID, ConnectorID: accessorIdentity.ConnectorID, SessionID: request.CarrierSessionID, ProcessGeneration: request.ProcessGeneration, Generation: request.ConfigGeneration, RouteID: request.RouteID, RequestID: request.RequestID, Kind: connectorprotocol.PrivateAccessTCP})
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		if err := connectorprotocol.WritePrivateAccessOpen(stream, connectorprotocol.PrivateAccessOpen{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Grant: "grant", Request: request}); err != nil {
			t.Fatal(err)
		}
		result, err := connectorprotocol.ReadPrivateAccessResult(stream, now)
		if err != nil || result.Status != http.StatusOK {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if err := <-connectorReady; err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		go func() { _, _ = io.WriteString(stream, "client-to-origin") }()
		got := make([]byte, len("client-to-origin"))
		if _, err := io.ReadFull(origin, got); err != nil || string(got) != "client-to-origin" {
			t.Fatalf("origin got=%q err=%v", got, err)
		}
		go func() { _, _ = io.WriteString(origin, "origin-to-client") }()
		got = make([]byte, len("origin-to-client"))
		if _, err := io.ReadFull(stream, got); err != nil || string(got) != "origin-to-client" {
			t.Fatalf("client got=%q err=%v", got, err)
		}
		revoked.Store(true)
		cut := make(chan error, 1)
		go func() { var b [1]byte; _, err := stream.Read(b[:]); cut <- err }()
		select {
		case err := <-cut:
			if err == nil {
				t.Fatal("revocation did not cut private stream")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("revocation retained private stream")
		}
		cancel()
		_ = originEdge.Close()
		select {
		case <-connectorDone:
		case <-time.After(time.Second):
			t.Fatal("durable bridge did not stop")
		}
	})

	for _, tc := range []struct {
		name        string
		mutate      func(*connectorprotocol.PrivateAccessRequest)
		allowed     bool
		withCarrier bool
		want        int
	}{{"wrong account", func(r *connectorprotocol.PrivateAccessRequest) { r.AccountID = "account_other" }, false, true, http.StatusForbidden}, {"stale assignment", func(r *connectorprotocol.PrivateAccessRequest) { r.AssignmentGeneration++ }, true, true, http.StatusServiceUnavailable}, {"removed carrier", func(*connectorprotocol.PrivateAccessRequest) {}, true, false, http.StatusServiceUnavailable}} {
		t.Run(tc.name, func(t *testing.T) {
			accessorServer, accessorClient := testEdgeLeaseCarrierPair(t, accessorIdentity)
			registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer registry.Close()
			var opened atomic.Int32
			var negativeDurableServer *datacarrier.Server
			if tc.withCarrier {
				durableServer, durableClient := testEdgeLeaseCarrierPair(t, durableIdentity)
				negativeDurableServer = durableServer
				state := replicaState(rule, durableIdentity.Generation, rule.AssignmentID, "zone_1", time.Millisecond, 2)
				if err := registry.AttachReplica(durableServer, "owner-key", "owner-thumb", state); err != nil {
					t.Fatal(err)
				}
				acceptCtx, stopAccept := context.WithCancel(context.Background())
				defer stopAccept()
				go func() {
					stream, _, err := durableClient.AcceptStream(acceptCtx)
					if err == nil {
						opened.Add(1)
						_ = stream.Close()
					}
				}()
			}
			targetRules := privateTCPRouteSnapshot{rules: []route.RouteRule{rule}}
			bridge, _ := NewPrivateAccessStreamBridge(PrivateAccessStreamBridgeConfig{Authorizer: privateAccessGrantAuthorizerFunc(func(context.Context, string, connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error) {
				if !tc.allowed {
					return control.PrivateAccessGrantDecision{Allowed: false}, nil
				}
				return control.PrivateAccessGrantDecision{Allowed: true, ExpiresAt: now.Add(30 * time.Second)}, nil
			}), Target: PrivateAccessTargetFunc(func(ctx context.Context, got connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
				return (PrivateAccessRouteTarget{Admissions: targetRules, Carriers: registry}).OpenPrivateAccessTarget(ctx, got)
			}), Clock: func() time.Time { return now }})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() { _ = bridge.Serve(ctx, accessorServer) }()
			gotRequest := request
			tc.mutate(&gotRequest)
			metadata := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: gotRequest.AccountID, TunnelID: accessorIdentity.TunnelID, ConnectorID: accessorIdentity.ConnectorID, SessionID: gotRequest.CarrierSessionID, ProcessGeneration: gotRequest.ProcessGeneration, Generation: gotRequest.ConfigGeneration, RouteID: gotRequest.RouteID, RequestID: gotRequest.RequestID, Kind: connectorprotocol.PrivateAccessTCP}
			// Wrong account is rejected by policy while retaining the authenticated
			// carrier metadata, so metadata itself cannot become authority.
			if tc.name == "wrong account" {
				metadata.AccountID = accessorIdentity.AccountID
				gotRequest.AccountID = accessorIdentity.AccountID
			}
			stream, err := accessorClient.OpenStream(ctx, metadata)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if err := connectorprotocol.WritePrivateAccessOpen(stream, connectorprotocol.PrivateAccessOpen{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Grant: "grant", Request: gotRequest}); err != nil {
				t.Fatal(err)
			}
			result, err := connectorprotocol.ReadPrivateAccessResult(stream, now)
			if err != nil || result.Status != tc.want {
				t.Fatalf("result=%+v err=%v want=%d", result, err, tc.want)
			}
			if opened.Load() != 0 || negativeDurableServer != nil && negativeDurableServer.ActiveStreams() != 0 {
				t.Fatalf("origin target opened=%d", opened.Load())
			}
		})
	}
}

func edgePrivateAccessRequest(now time.Time) connectorprotocol.PrivateAccessRequest {
	return connectorprotocol.PrivateAccessRequest{
		AccountID: "account_1", ResourceKind: "tunnel", ResourceID: "tunnel_1", RouteID: "tunnel_1",
		Audience: "paperboat-tunnel-http", MachineID: "machine_1", SessionID: "installation_1", InstallationGeneration: 1,
		ExpiresAt: now.Add(time.Minute), Nonce: "nonce_1", CarrierSessionID: "session_1", ConnectorID: "connector_1",
		RouteGeneration: 1, ProcessGeneration: 2, ConfigGeneration: 3, SessionGeneration: 4, AssignmentGeneration: 5,
		EdgeNodeID: "edge_1", EdgeProcessEpoch: "epoch_1", Protocol: "http", Method: http.MethodConnect,
		Host: "private.tunnels.example.test", Path: "/", IdempotencyKey: "access_1", RequestID: "request_1", CorrelationID: "correlation_1",
	}
}

func TestPrivateAccessStreamBridgeAuthorizesBeforeOpaqueDuplex(t *testing.T) {
	now := time.Now().UTC()
	identity := testEdgeLeaseIdentity(2, 3)
	server, client := testEdgeLeaseCarrierPair(t, identity)
	request := edgePrivateAccessRequest(now)
	request.AccountID = identity.AccountID
	request.MachineID = identity.HostID
	request.CarrierSessionID = identity.SessionID
	request.ProcessGeneration = identity.ProcessGeneration
	request.ConfigGeneration = identity.Generation
	targetEdge, targetOrigin := net.Pipe()
	defer targetOrigin.Close()
	authorizer := privateAccessGrantAuthorizerFunc(func(_ context.Context, grant string, got connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error) {
		if grant != "signed-grant" || got != request {
			t.Fatalf("grant=%q request=%+v", grant, got)
		}
		return control.PrivateAccessGrantDecision{Allowed: true, ExpiresAt: now.Add(30 * time.Second)}, nil
	})
	bridge, err := NewPrivateAccessStreamBridge(PrivateAccessStreamBridgeConfig{Authorizer: authorizer, Target: PrivateAccessTargetFunc(func(context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
		return targetEdge, nil
	}), Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- bridge.Serve(runCtx, server) }()
	metadata := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: request.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: request.CarrierSessionID, ProcessGeneration: request.ProcessGeneration, Generation: request.ConfigGeneration, RouteID: request.RouteID, RequestID: request.RequestID, Kind: connectorprotocol.PrivateAccessHTTP}
	stream, err := client.OpenStream(context.Background(), metadata)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := connectorprotocol.WritePrivateAccessOpen(stream, connectorprotocol.PrivateAccessOpen{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Grant: "signed-grant", Request: request}); err != nil {
		t.Fatal(err)
	}
	result, err := connectorprotocol.ReadPrivateAccessResult(stream, now)
	if err != nil || result.Status != http.StatusOK {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	writeDone := make(chan error, 1)
	go func() { _, err := io.WriteString(stream, "browser-tls"); writeDone <- err }()
	got := make([]byte, len("browser-tls"))
	if _, err := io.ReadFull(targetOrigin, got); err != nil || string(got) != "browser-tls" {
		t.Fatalf("target bytes=%q err=%v", got, err)
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	cancel()
	_ = server.Close()
	select {
	case <-serveDone:
	case <-time.After(time.Second):
		t.Fatal("bridge did not stop")
	}
}

func TestPrivateAccessStreamBridgeMapsAuthorizationFailures(t *testing.T) {
	for _, test := range []struct {
		err    error
		status int
	}{{control.ErrPrivateAccessGrantUnauthorized, http.StatusUnauthorized}, {control.ErrPrivateAccessGrantForbidden, http.StatusForbidden}, {control.ErrPrivateAccessGrantUnavailable, http.StatusServiceUnavailable}} {
		if got := privateAccessErrorStatus(test.err); got != test.status {
			t.Fatalf("error %v status=%d want=%d", test.err, got, test.status)
		}
	}
	if !errors.Is(ErrPrivateAccessStreamInvalid, ErrPrivateAccessStreamInvalid) {
		t.Fatal("sentinel mismatch")
	}
}

func TestPrivateTCPRuleMatchesTheEngineRouteRuleAndRequiresExactGenerations(t *testing.T) {
	request := edgePrivateAccessRequest(time.Now().UTC())
	request.RouteID = "route_1"
	request.Audience = "paperboat-tunnel-tcp"
	request.Protocol = "tcp"
	request.Method, request.Host, request.Path = "", "", ""
	rule := route.RouteRule{RouteID: request.RouteID, RouteGeneration: request.RouteGeneration, AssignmentGeneration: request.AssignmentGeneration, ResourceKind: "tunnel", AccountID: request.AccountID, TunnelID: "route_runtime_carrier_binding", ConnectorID: request.ConnectorID, ConnectorSessionID: request.CarrierSessionID, ConnectorProcessGeneration: request.ProcessGeneration, ConfigGeneration: request.ConfigGeneration, Node: request.EdgeNodeID, EdgeProcessEpoch: request.EdgeProcessEpoch, Kind: route.TunnelPrivateTCP, Protocol: "private_tcp", AccessMode: "private"}
	if got, err := privateTCPRule([]route.RouteRule{rule}, request); err != nil || got.RouteID != rule.RouteID {
		t.Fatalf("exact route got=%+v err=%v", got, err)
	}
	stale := request
	stale.AssignmentGeneration++
	if _, err := privateTCPRule([]route.RouteRule{rule}, stale); !errors.Is(err, ErrPrivateAccessStreamInvalid) {
		t.Fatalf("stale assignment error=%v", err)
	}
	if _, err := privateTCPRule([]route.RouteRule{rule, rule}, request); !errors.Is(err, ErrPrivateAccessStreamInvalid) {
		t.Fatalf("duplicate route error=%v", err)
	}
}

type privateTLSStreamConn struct{ *testCarrierStream }

func (c privateTLSStreamConn) LocalAddr() net.Addr  { return &net.TCPAddr{} }
func (c privateTLSStreamConn) RemoteAddr() net.Addr { return &net.TCPAddr{} }

func TestPrivateAccessTargetFailureRecoveryAndJoinedShutdown(t *testing.T) {
	now := time.Now().UTC()
	identity := testEdgeLeaseIdentity(2, 3)
	server, client := testEdgeLeaseCarrierPair(t, identity)
	request := edgePrivateAccessRequest(now)
	request.AccountID, request.MachineID, request.CarrierSessionID = identity.AccountID, identity.HostID, identity.SessionID
	request.ProcessGeneration, request.ConfigGeneration = identity.ProcessGeneration, identity.Generation
	target, origin := net.Pipe()
	defer origin.Close()
	failures := make(chan error, 4)
	var opens atomic.Int32
	bridge, err := NewPrivateAccessStreamBridge(PrivateAccessStreamBridgeConfig{
		Authorizer: privateAccessGrantAuthorizerFunc(func(context.Context, string, connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error) {
			return control.PrivateAccessGrantDecision{Allowed: true, ExpiresAt: now.Add(time.Minute)}, nil
		}),
		Target: PrivateAccessTargetFunc(func(context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
			if opens.Add(1) == 1 {
				return nil, syscall.EIO
			}
			return target, nil
		}),
		OnFailure: func(ctx context.Context, phase string, cause error) { failures <- cause },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- bridge.Serve(ctx, server) }()
	open := func(id string, want int) *testCarrierStream {
		r := request
		r.RequestID = id
		stream, err := client.OpenStream(ctx, connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: r.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: r.CarrierSessionID, ProcessGeneration: r.ProcessGeneration, Generation: r.ConfigGeneration, RouteID: r.RouteID, RequestID: id, Kind: connectorprotocol.PrivateAccessHTTP})
		if err != nil {
			t.Fatal(err)
		}
		if err := connectorprotocol.WritePrivateAccessOpen(stream, connectorprotocol.PrivateAccessOpen{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Grant: "private-grant", Request: r}); err != nil {
			t.Fatal(err)
		}
		result, err := connectorprotocol.ReadPrivateAccessResult(stream, now)
		if err != nil || result.Status != want {
			t.Fatalf("unexpected access result: %d cause %T", result.Status, err)
		}
		return stream
	}
	failed := open("request_failed", http.StatusServiceUnavailable)
	failed.Close()
	select {
	case err := <-failures:
		if !errors.Is(err, syscall.EIO) {
			t.Fatal("lost open cause")
		}
	case <-time.After(time.Second):
		t.Fatal("missing open diagnostic")
	}
	recovered := open("request_recovered", http.StatusOK)
	defer recovered.Close()
	sent := make(chan error, 1)
	go func() { _, err := io.WriteString(recovered, "opaque"); sent <- err }()
	payload := make([]byte, 6)
	if _, err := io.ReadFull(origin, payload); err != nil || string(payload) != "opaque" {
		t.Fatal("target did not recover")
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("accepted stream workers did not join")
	}
	select {
	case err := <-failures:
		var types []string
		requestErrorLeaves(err, func(leaf error) bool {
			label := fmt.Sprintf("%T", leaf)
			if leaf == io.ErrClosedPipe {
				label = "closed_pipe"
			}
			if leaf == context.Canceled {
				label = "canceled"
			}
			if leaf == io.EOF {
				label = "eof"
			}
			if leaf == yamux.ErrStreamClosed {
				label = "stream_closed"
			}
			if leaf == yamux.ErrStreamReset {
				label = "stream_reset"
			}
			if leaf == yamux.ErrTimeout {
				label = "timeout"
			}
			types = append(types, label)
			return false
		}, false)
		t.Fatalf("normal shutdown produced extra failure: %v", types)
	default:
	}
}

func TestPrivateAccessObserverPreservesMixedCausesAndSkipsOwnedAttempt(t *testing.T) {
	var got []error
	b := &PrivateAccessStreamBridge{onFailure: func(_ context.Context, _ string, err error) { got = append(got, err) }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b.observe(ctx, "private_stream_copy", errors.Join(context.Canceled, io.EOF))
	attempt := &control.RequestFailure{Status: 503, Cause: syscall.ECONNREFUSED}
	b.observe(ctx, "private_stream_authorize", fmt.Errorf("%w", attempt))
	b.observe(ctx, "private_stream_authorize", errors.Join(attempt, syscall.EIO))
	b.observe(ctx, "private_stream_copy", errors.Join(context.Canceled, syscall.EIO))
	if len(got) != 2 || !errors.Is(got[0], syscall.EIO) || !errors.Is(got[1], syscall.EIO) {
		t.Fatal("mixed failure policy")
	}
}

func TestPrivateAccessShutdownJoinsBlockedOpenEnvelope(t *testing.T) {
	identity := testEdgeLeaseIdentity(2, 3)
	server, client := testEdgeLeaseCarrierPair(t, identity)
	bridge, err := NewPrivateAccessStreamBridge(PrivateAccessStreamBridgeConfig{
		Authorizer: privateAccessGrantAuthorizerFunc(func(context.Context, string, connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error) {
			t.Error("incomplete request reached authorization")
			return control.PrivateAccessGrantDecision{}, nil
		}),
		Target: PrivateAccessTargetFunc(func(context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
			t.Error("incomplete request reached target")
			return nil, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	stream, err := client.OpenStream(ctx, connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: identity.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: identity.SessionID, ProcessGeneration: identity.ProcessGeneration, Generation: identity.Generation, RouteID: "route_incomplete", RequestID: "request_incomplete", Kind: connectorprotocol.PrivateAccessHTTP})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	accepted, metadata, err := server.AcceptAccessStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() { done <- bridge.serveStream(ctx, accepted, metadata, identity) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("blocked envelope prevented shutdown")
	}
	if server.ActiveStreams() != 0 {
		t.Fatal("accepted stream permit leaked")
	}
}

// The exact private TCP assignment comes from the route's active durable admission (the HTTP matcher
// never holds private TCP rules); staged admissions and other routes are not candidates.
func TestPrivateTCPAdmissionRulesUseTheRoutesActiveAdmission(t *testing.T) {
	identity := datacarrier.Identity{AccountID: "account_1", HostID: "owner_1", TunnelID: "route_runtime_1", ConnectorID: "owner_1", SessionID: "session_1", ProcessGeneration: 3, Generation: 1}
	active := datacarrier.DurableAdmission{Identity: identity, EdgeNodeID: "node_1", EdgeProcessEpoch: "epoch_1", AssignmentID: "epa_route_tcp", RouteID: "route_tcp", AssignmentGeneration: 2, RouteGeneration: 1, ConfigContentHash: "sha256:aa", State: "active"}
	staged, other := active, active
	staged.State, staged.AssignmentGeneration = "staged", 3
	other.RouteID, other.AssignmentID = "route_http", "epa_route_http"
	rules := privateTCPAdmissionRules([]datacarrier.DurableAdmission{other, staged, active}, "route_tcp")
	if len(rules) != 1 {
		t.Fatalf("rules=%+v", rules)
	}
	r := rules[0]
	if r.Kind != route.TunnelPrivateTCP || r.ConnectorSessionID != "session_1" || r.TunnelID != "route_runtime_1" || r.AssignmentGeneration != 2 || r.ConfigGeneration != 1 || r.Node != "node_1" {
		t.Fatalf("rule=%+v", r)
	}
}

// F21-37: a quiet private TCP stream (the helper/pb access tunnel path) is closed after the idle
// limit and gives its slot back; data moving in either direction keeps it open.
func TestPrivateTCPStreamClosesWhenIdle(t *testing.T) {
	now := time.Now().UTC()
	identity := testEdgeLeaseIdentity(2, 3)
	server, client := testEdgeLeaseCarrierPair(t, identity)
	request := edgePrivateAccessRequest(now)
	request.RouteID, request.Audience = "route_1", "paperboat-tunnel-tcp"
	request.Protocol, request.Method, request.Host, request.Path = "tcp", "", "", ""
	request.AccountID, request.MachineID, request.CarrierSessionID, request.ConnectorID = identity.AccountID, identity.HostID, identity.SessionID, identity.ConnectorID
	request.ProcessGeneration, request.ConfigGeneration = identity.ProcessGeneration, identity.Generation
	targetEdge, targetOrigin := net.Pipe()
	defer targetOrigin.Close()
	authorizer := privateAccessGrantAuthorizerFunc(func(context.Context, string, connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error) {
		return control.PrivateAccessGrantDecision{Allowed: true, ExpiresAt: now.Add(time.Minute)}, nil
	})
	bridge, err := NewPrivateAccessStreamBridge(PrivateAccessStreamBridgeConfig{Authorizer: authorizer, IdleTimeout: 300 * time.Millisecond, Target: PrivateAccessTargetFunc(func(context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
		return targetEdge, nil
	}), Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = bridge.Serve(runCtx, server) }()
	metadata := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: request.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: request.CarrierSessionID, ProcessGeneration: request.ProcessGeneration, Generation: request.ConfigGeneration, RouteID: request.RouteID, RequestID: request.RequestID, Kind: connectorprotocol.PrivateAccessTCP}
	stream, err := client.OpenStream(context.Background(), metadata)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := connectorprotocol.WritePrivateAccessOpen(stream, connectorprotocol.PrivateAccessOpen{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Grant: "signed-grant", Request: request}); err != nil {
		t.Fatal(err)
	}
	if result, err := connectorprotocol.ReadPrivateAccessResult(stream, now); err != nil || result.Status != http.StatusOK {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	// Traffic every 150 ms keeps it open past the 300 ms limit.
	for i := 0; i < 4; i++ {
		go io.WriteString(stream, "x")
		one := make([]byte, 1)
		if _, err := io.ReadFull(targetOrigin, one); err != nil {
			t.Fatalf("active stream closed at round %d: %v", i, err)
		}
		time.Sleep(150 * time.Millisecond)
	}
	// Silence: the origin side sees the close within the limit.
	_ = targetOrigin.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := targetOrigin.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("idle stream not closed: %v", err)
	}
}
