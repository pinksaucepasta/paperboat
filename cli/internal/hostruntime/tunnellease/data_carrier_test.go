package tunnellease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func TestDataCarrierLeaseHubDispatchesInterleavedRoutesWithoutCrossConsumption(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testLeaseCarrierIdentity(1)
	pair := newLeaseCarrierPair(t, ctx, identity)
	defer pair.close()

	hub, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pair.active, Identity: identity, QueueDepth: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	registrationA, err := hub.Register("tunnel_a")
	if err != nil {
		t.Fatal(err)
	}
	registrationB, err := hub.Register("tunnel_b")
	if err != nil {
		t.Fatal(err)
	}

	openA := testLeaseStreamOpen(identity, "tunnel_a", "request_a_1")
	openB := testLeaseStreamOpen(identity, "tunnel_b", "request_b_1")
	streamA := pair.openEdgeStream(t, openA)
	streamB := pair.openEdgeStream(t, openB)
	acceptedA, acceptedOpenA := acceptLeaseRegistration(t, registrationA)
	acceptedB, acceptedOpenB := acceptLeaseRegistration(t, registrationB)
	if acceptedOpenA != openA || acceptedOpenB != openB {
		t.Fatalf("interleaved dispatch crossed routes: A=%+v B=%+v", acceptedOpenA, acceptedOpenB)
	}
	_ = streamA.Close()
	_ = streamB.Close()
	_ = acceptedA.Close()
	_ = acceptedB.Close()

	if err := registrationA.Close(); err != nil {
		t.Fatal(err)
	}
	closedCtx, closeCancel := context.WithTimeout(ctx, time.Second)
	defer closeCancel()
	if _, _, err := registrationA.Accept(closedCtx); !errors.Is(err, ErrDataCarrierLeaseClosed) {
		t.Fatalf("closed route accept error = %v, want %v", err, ErrDataCarrierLeaseClosed)
	}
	openB2 := testLeaseStreamOpen(identity, "tunnel_b", "request_b_2")
	streamB2 := pair.openEdgeStream(t, openB2)
	acceptedB2, acceptedOpenB2 := acceptLeaseRegistration(t, registrationB)
	if acceptedOpenB2 != openB2 {
		t.Fatalf("remaining route open = %+v, want %+v", acceptedOpenB2, openB2)
	}
	_ = streamB2.Close()
	_ = acceptedB2.Close()
}

func TestDataCarrierLeaseHubReplacementFencesOldGeneration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identityOne := testLeaseCarrierIdentity(1)
	pairOne := newLeaseCarrierPair(t, ctx, identityOne)
	defer pairOne.close()
	hubOne, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pairOne.active, Identity: identityOne})
	if err != nil {
		t.Fatal(err)
	}
	registrationOne, err := hubOne.Register("tunnel_replace")
	if err != nil {
		t.Fatal(err)
	}

	if err := hubOne.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registrationOne.Accept(ctx); !errors.Is(err, ErrDataCarrierLeaseHubClosed) {
		t.Fatalf("old generation accept error = %v, want %v", err, ErrDataCarrierLeaseHubClosed)
	}
	// A stale stream is never dispatched after the old hub has been fenced.
	stale := pairOne.openEdgeStream(t, testLeaseStreamOpen(identityOne, "tunnel_replace", "stale_request"))
	_ = stale.Close()

	identityTwo := testLeaseCarrierIdentity(2)
	pairTwo := newLeaseCarrierPair(t, ctx, identityTwo)
	defer pairTwo.close()
	hubTwo, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pairTwo.active, Identity: identityTwo})
	if err != nil {
		t.Fatal(err)
	}
	defer hubTwo.Close()
	registrationTwo, err := hubTwo.Register("tunnel_replace")
	if err != nil {
		t.Fatal(err)
	}
	current := testLeaseStreamOpen(identityTwo, "tunnel_replace", "current_request")
	stream := pairTwo.openEdgeStream(t, current)
	accepted, acceptedOpen := acceptLeaseRegistration(t, registrationTwo)
	if acceptedOpen != current {
		t.Fatalf("replacement open = %+v, want %+v", acceptedOpen, current)
	}
	_ = stream.Close()
	_ = accepted.Close()
}

func TestDataCarrierLeaseHubCloseBeforeRegistrationDoesNotBlock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testLeaseCarrierIdentity(1)
	pair := newLeaseCarrierPair(t, ctx, identity)
	defer pair.close()
	hub, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pair.active, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- hub.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("hub close blocked before first registration")
	}
}

func TestDataCarrierLeaseCarrierPublishesReadyProjection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testLeaseCarrierIdentity(1)
	pair := newLeaseCarrierPair(t, ctx, identity)
	defer pair.close()
	hub, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pair.active, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	carrier, err := NewDataCarrierLeaseCarrier(DataCarrierLeaseCarrierConfig{
		Hub:      hub,
		Identity: identity,
		DialOrigin: func(context.Context, LeaseTarget) (io.ReadWriteCloser, error) {
			return &leaseTestOrigin{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	lease := Lease{ID: "tunnel_ready", Target: LeaseTarget{Scheme: "tcp", Address: "127.0.0.1:1"}, State: "registering", AllocationState: "pending", EdgeState: "pending", OriginState: "pending"}
	ready := make(chan Lease, 1)
	runDone := make(chan error, 1)
	go func() {
		runDone <- carrier.Run(ctx, lease, func(observed Lease) error {
			ready <- observed
			return nil
		})
	}()
	select {
	case observed := <-ready:
		if observed.State != "ready" || observed.AllocationState != "ready" || observed.EdgeState != "ready" || observed.OriginState != "ready" {
			t.Fatalf("ready projection = %+v", observed)
		}
		if lease.State != "registering" || lease.AllocationState != "pending" || lease.EdgeState != "pending" || lease.OriginState != "pending" {
			t.Fatalf("input lease mutated = %+v", lease)
		}
	case <-time.After(time.Second):
		t.Fatal("carrier did not report readiness")
	}
	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("carrier run after cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("carrier did not stop after cancellation")
	}
	_ = carrier.Close(context.Background())
}

func TestDataCarrierLeaseCarrierReportsOriginStreamFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testLeaseCarrierIdentity(1)
	pair := newLeaseCarrierPair(t, ctx, identity)
	defer pair.close()
	hub, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pair.active, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	streamFailure := errors.New("origin read failed")
	observed := make(chan error, 1)
	carrier, err := NewDataCarrierLeaseCarrier(DataCarrierLeaseCarrierConfig{
		Hub: hub, Identity: identity,
		DialOrigin: func(context.Context, LeaseTarget) (io.ReadWriteCloser, error) {
			return &failingLeaseOrigin{err: streamFailure}, nil
		},
		ObserveStreamError: func(err error) { observed <- err },
	})
	if err != nil {
		t.Fatal(err)
	}
	lease := Lease{ID: "tunnel_failure", Target: LeaseTarget{Scheme: "tcp", Address: "127.0.0.1:1"}}
	ready := make(chan struct{})
	runDone := make(chan error, 1)
	go func() {
		runDone <- carrier.Run(ctx, lease, func(Lease) error {
			close(ready)
			return nil
		})
	}()
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("carrier did not become ready")
	}
	stream := pair.openEdgeStream(t, testLeaseStreamOpen(identity, lease.ID, "request_failure"))
	defer stream.Close()
	select {
	case err := <-observed:
		var retryable *RetryableCarrierError
		if !errors.Is(err, ErrDataCarrierLeaseForward) || !errors.Is(err, streamFailure) || !errors.As(err, &retryable) {
			t.Fatalf("observed stream error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("stream failure was hidden")
	}
	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("carrier did not stop")
	}
}

type failingLeaseOrigin struct{ err error }

func (o *failingLeaseOrigin) Read([]byte) (int, error) { return 0, o.err }
func (*failingLeaseOrigin) Write(payload []byte) (int, error) {
	return len(payload), nil
}
func (*failingLeaseOrigin) Close() error { return nil }

type leaseTestOrigin struct{ bytes.Buffer }

func (*leaseTestOrigin) Close() error { return nil }

type leaseCarrierPair struct {
	active *connector.ActiveDataCarrier
	edge   *connector.DataCarrier
}

func newLeaseCarrierPair(t *testing.T, ctx context.Context, identity connector.DataCarrierIdentity) *leaseCarrierPair {
	t.Helper()
	poolConfig := connector.DefaultDataCarrierPoolConfig()
	poolConfig.Targets = []connector.DataCarrierTarget{{EdgeID: "edge-browser", ProcessEpoch: "epoch-1234567890123456789012345678", FailureDomain: "domain-a"}}
	poolConfig.MaximumCarriers = 1
	poolConfig.Preferred = connector.TCPMux
	poolConfig.Fallback = connector.TCPMux
	poolConfig.SingleTransport = true
	poolConfig.FailureDomains = []string{"domain-a"}
	poolConfig.Session = identity
	carrierConfig := poolConfig.Carrier
	pair := &leaseCarrierPair{}
	dialer := connector.DataCarrierDialer(func(_ context.Context, request connector.DataCarrierDialRequest) (connector.DataCarrierDialResult, error) {
		local, remote := net.Pipe()
		edge, err := newLeaseEdgeCarrier(ctx, remote, carrierConfig, identity)
		if err != nil {
			_ = local.Close()
			_ = remote.Close()
			return connector.DataCarrierDialResult{}, err
		}
		pair.edge = edge
		return connector.DataCarrierDialResult{Link: local, PeerIdentity: identity, Transport: request.Transport, EdgeID: request.EdgeID, FailureDomain: request.FailureDomain}, nil
	})
	prepared, err := connector.PrepareDataCarrierRequest(ctx, connector.DataCarrierPrepareRequest{Identity: identity, Config: poolConfig, Dialer: dialer})
	if err != nil {
		t.Fatalf("prepare carrier: %v", err)
	}
	active, err := prepared.Activate(ctx)
	if err != nil {
		t.Fatalf("activate carrier: %v", err)
	}
	pair.active = active
	return pair
}

func (p *leaseCarrierPair) openEdgeStream(t *testing.T, open connector.StreamOpen) interface{ Close() error } {
	t.Helper()
	if p == nil || p.edge == nil {
		t.Fatal("missing edge carrier")
	}
	stream, err := p.edge.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("open edge stream: %v", err)
	}
	if err := connectorprotocol.WriteStreamOpen(stream, open); err != nil {
		_ = stream.Close()
		t.Fatalf("write stream open: %v", err)
	}
	return stream
}

func (p *leaseCarrierPair) close() {
	if p == nil {
		return
	}
	if p.active != nil {
		_ = p.active.Close(context.Background())
	}
	if p.edge != nil {
		_ = p.edge.Close()
	}
}

func acceptLeaseRegistration(t *testing.T, registration *DataCarrierLeaseRegistration) (*connector.DataCarrierStream, connector.StreamOpen) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	stream, open, err := registration.Accept(ctx)
	if err != nil {
		t.Fatalf("accept route stream: %v", err)
	}
	return stream, open
}

func testLeaseCarrierIdentity(generation uint64) connector.DataCarrierIdentity {
	return connector.DataCarrierIdentity{AccountID: "account_01", HostID: "host_01", TunnelID: "tunnel_01", ConnectorID: "connector_01", SessionID: "session_01", ProcessGeneration: 1, Generation: generation}
}

func testLeaseStreamOpen(identity connector.DataCarrierIdentity, routeID, requestID string) connector.StreamOpen {
	return connector.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: identity.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: identity.SessionID, ProcessGeneration: identity.ProcessGeneration, Generation: identity.Generation, RouteID: routeID, RequestID: requestID, Kind: "https"}
}

func TestLeaseRejectedStreamsEmitSafeDiagnosticsAndPreserveRoutes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testLeaseCarrierIdentity(1)
	pair := newLeaseCarrierPair(t, ctx, identity)
	defer pair.close()
	observed := make(chan error, 4)
	hub, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pair.active, Identity: identity, ObserveStreamError: func(err error) { observed <- err }})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	registration, err := hub.Register("tunnel_valid")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, cause string }{{"metadata", "invalid_request"}, {"identity", "permission_denied"}, {"route", "not_found"}} {
		t.Run(test.name, func(t *testing.T) {
			stream, err := pair.edge.OpenStream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			open := testLeaseStreamOpen(identity, "tunnel_valid", "private_request_value")
			if test.name == "identity" {
				open.AccountID = "private_account_value"
			}
			if test.name == "route" {
				open.RouteID = "private_unknown_route"
			}
			if test.name == "metadata" {
				_, err = io.WriteString(stream, "private_malformed_metadata")
				_ = stream.Close()
			} else {
				err = connectorprotocol.WriteStreamOpen(stream, open)
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case failure := <-observed:
				fault := errorreport.ProjectFault(ctx, "paperboat-daemon", "tunnel", "delivery", "transport_failed", failure)
				if fault.Cause != test.cause || fault.Stage != "stream_open" || fault.Code != "transport_failed" {
					t.Fatalf("diagnostic category = %+v", fault)
				}
				encoded, err := json.Marshal(fault)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(encoded), "private_") || strings.Contains(failure.Error(), "private_") {
					t.Fatal("diagnostic leaked stream values")
				}
			case <-time.After(time.Second):
				t.Fatal("rejected stream had no diagnostic")
			}
		})
	}
	valid := testLeaseStreamOpen(identity, "tunnel_valid", "request_valid")
	stream := pair.openEdgeStream(t, valid)
	defer stream.Close()
	accepted, open := acceptLeaseRegistration(t, registration)
	defer accepted.Close()
	if open != valid {
		t.Fatal("rejection disturbed valid route")
	}
}

// F21-168: a burst of streams for one route that arrives while the route's forwarder is busy is queued, not
// closed silently. The route queue held 16; 1,000 simultaneous public connections lost about 1% of them.
func TestDataCarrierLeaseHubQueuesABurstForOneRoute(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testLeaseCarrierIdentity(1)
	pair := newLeaseCarrierPair(t, ctx, identity)
	defer pair.close()
	hub, err := NewDataCarrierLeaseHub(ctx, DataCarrierLeaseHubConfig{Active: pair.active, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	registration, err := hub.Register("tunnel_a")
	if err != nil {
		t.Fatal(err)
	}
	const burst = 100
	for i := 0; i < burst; i++ {
		_ = pair.openEdgeStream(t, testLeaseStreamOpen(identity, "tunnel_a", fmt.Sprintf("request_%d", i)))
	}
	for i := 0; i < burst; i++ {
		accepted, _ := acceptLeaseRegistration(t, registration)
		_ = accepted.Close()
	}
}
