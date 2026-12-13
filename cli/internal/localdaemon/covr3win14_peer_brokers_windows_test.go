//go:build windows

package localdaemon

import (
	"context"
	"errors"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

type covR3win14ContextKey string

const covR3win14ContextKeyValue covR3win14ContextKey = "covr3win14-peer-broker"

func covR3win14BrokerContext() context.Context {
	return context.WithValue(context.Background(), covR3win14ContextKeyValue, "covr3win14-context")
}

func covR3win14ContextValue(ctx context.Context) any {
	if ctx == nil {
		return nil
	}
	return ctx.Value(covR3win14ContextKeyValue)
}

func covR3win14Peer() localapi.Peer {
	return localapi.Peer{SID: "S-1-5-21-1000-2000-3000-1001", PID: 4242, Admin: true}
}

func covR3win14PendingRequest() localapi.PeerStreamRequest {
	return localapi.PeerStreamRequest{
		Schema:            localapi.PeerStreamSchemaV1,
		MachineID:         "machine_1",
		EnvironmentID:     "environment_1",
		MachineGeneration: 1,
		Consumer:          "terminal",
		OperationID:       "terminal_covr3win14_1",
		Deadline:          time.Now().Add(time.Hour),
		MaximumBytes:      1 << 20,
	}
}

func covR3win14PipeConn() (net.Conn, error) {
	client, server := net.Pipe()
	_ = server.Close()
	return client, nil
}

func TestCovR3Win14PeerStreamBrokerRefusesPendingWithoutIssue(t *testing.T) {
	var covR3win14OpenCalls int
	broker := peerStreamBroker{
		open: func(_ context.Context, _ localapi.Peer, _ localapi.PeerStreamRequest) (net.Conn, error) {
			covR3win14OpenCalls++
			return covR3win14PipeConn()
		},
	}
	conn, err := broker.OpenPeerStream(covR3win14BrokerContext(), covR3win14Peer(), covR3win14PendingRequest())
	if conn != nil {
		_ = conn.Close()
		t.Fatalf("pending request without issue: conn=%v, want nil", conn)
	}
	if !errors.Is(err, ErrInvalidInventoryConfig) {
		t.Fatalf("pending request without issue: err=%v, want ErrInvalidInventoryConfig", err)
	}
	if covR3win14OpenCalls != 0 {
		t.Fatalf("pending request without issue: open called %d times, want 0", covR3win14OpenCalls)
	}
}

func TestCovR3Win14PeerStreamBrokerPendingIssueErrorSkipsOpen(t *testing.T) {
	covR3win14IssueSentinel := errors.New("covr3win14 issue failed")
	wantRequest := covR3win14PendingRequest()
	var covR3win14IssueCalls int
	var covR3win14OpenCalls int
	var covR3win14IssueContextValue any
	var covR3win14IssuedRequest localapi.PeerStreamRequest
	broker := peerStreamBroker{
		issue: func(ctx context.Context, request localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
			covR3win14IssueCalls++
			covR3win14IssuedRequest = request
			covR3win14IssueContextValue = covR3win14ContextValue(ctx)
			issued := request
			issued.Credential = "credential-must-not-reach-open"
			return issued, covR3win14IssueSentinel
		},
		open: func(_ context.Context, _ localapi.Peer, _ localapi.PeerStreamRequest) (net.Conn, error) {
			covR3win14OpenCalls++
			return covR3win14PipeConn()
		},
	}
	conn, err := broker.OpenPeerStream(covR3win14BrokerContext(), covR3win14Peer(), wantRequest)
	if conn != nil {
		_ = conn.Close()
		t.Fatalf("issue error: conn=%v, want nil", conn)
	}
	if !errors.Is(err, covR3win14IssueSentinel) {
		t.Fatalf("issue error: err=%v, want the issue sentinel", err)
	}
	if covR3win14IssueCalls != 1 || covR3win14OpenCalls != 0 {
		t.Fatalf("issue error: issue=%d open=%d, want issue=1 open=0", covR3win14IssueCalls, covR3win14OpenCalls)
	}
	if !reflect.DeepEqual(covR3win14IssuedRequest, wantRequest) {
		t.Fatalf("issue error: issue got %+v, want the pending request %+v", covR3win14IssuedRequest, wantRequest)
	}
	if covR3win14IssueContextValue != "covr3win14-context" {
		t.Fatalf("issue error: issue context value=%v, want covr3win14-context", covR3win14IssueContextValue)
	}
}

func TestCovR3Win14PeerStreamBrokerSkipsIssueForCredentialedResumeAndOffline(t *testing.T) {
	covR3win14IssueSentinel := errors.New("covr3win14 issue must not be called")
	cases := []struct {
		name   string
		mutate func(*localapi.PeerStreamRequest)
	}{
		{"credentialed", func(request *localapi.PeerStreamRequest) { request.Credential = "credential-covr3win14" }},
		{"resume", func(request *localapi.PeerStreamRequest) { request.Resume = true }},
		{"offline", func(request *localapi.PeerStreamRequest) { request.Offline = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantRequest := covR3win14PendingRequest()
			tc.mutate(&wantRequest)
			wantPeer := covR3win14Peer()
			var covR3win14IssueCalls int
			var covR3win14OpenCalls int
			var covR3win14OpenedPeer localapi.Peer
			var covR3win14OpenedRequest localapi.PeerStreamRequest
			var covR3win14OpenContextValue any
			broker := peerStreamBroker{
				issue: func(_ context.Context, _ localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
					covR3win14IssueCalls++
					return localapi.PeerStreamRequest{}, covR3win14IssueSentinel
				},
				open: func(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (net.Conn, error) {
					covR3win14OpenCalls++
					covR3win14OpenedPeer = peer
					covR3win14OpenedRequest = request
					covR3win14OpenContextValue = covR3win14ContextValue(ctx)
					return covR3win14PipeConn()
				},
			}
			conn, err := broker.OpenPeerStream(covR3win14BrokerContext(), wantPeer, wantRequest)
			if err != nil {
				t.Fatalf("%s: OpenPeerStream: %v", tc.name, err)
			}
			if conn == nil {
				t.Fatalf("%s: conn=nil, want the open connection", tc.name)
			}
			defer func() { _ = conn.Close() }()
			if covR3win14IssueCalls != 0 || covR3win14OpenCalls != 1 {
				t.Fatalf("%s: issue=%d open=%d, want issue=0 open=1", tc.name, covR3win14IssueCalls, covR3win14OpenCalls)
			}
			if !reflect.DeepEqual(covR3win14OpenedPeer, wantPeer) {
				t.Fatalf("%s: open peer=%+v, want %+v", tc.name, covR3win14OpenedPeer, wantPeer)
			}
			if !reflect.DeepEqual(covR3win14OpenedRequest, wantRequest) {
				t.Fatalf("%s: open request=%+v, want %+v unchanged", tc.name, covR3win14OpenedRequest, wantRequest)
			}
			if covR3win14OpenContextValue != "covr3win14-context" {
				t.Fatalf("%s: open context value=%v, want covr3win14-context", tc.name, covR3win14OpenContextValue)
			}
		})
	}
}

func TestCovR3Win14PeerStreamBrokerOpensIssuedRequest(t *testing.T) {
	wantOriginal := covR3win14PendingRequest()
	wantIssued := wantOriginal
	wantIssued.Credential = "issued-credential-covr3win14"
	wantIssued.AccessSessionID = "access-session-covr3win14"
	wantPeer := covR3win14Peer()
	var covR3win14IssueCalls int
	var covR3win14OpenCalls int
	var covR3win14IssueContextValue any
	var covR3win14OpenContextValue any
	var covR3win14IssuedRequest localapi.PeerStreamRequest
	var covR3win14OpenedPeer localapi.Peer
	var covR3win14OpenedRequest localapi.PeerStreamRequest
	broker := peerStreamBroker{
		issue: func(ctx context.Context, request localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
			covR3win14IssueCalls++
			covR3win14IssuedRequest = request
			covR3win14IssueContextValue = covR3win14ContextValue(ctx)
			return wantIssued, nil
		},
		open: func(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (net.Conn, error) {
			covR3win14OpenCalls++
			covR3win14OpenedPeer = peer
			covR3win14OpenedRequest = request
			covR3win14OpenContextValue = covR3win14ContextValue(ctx)
			return covR3win14PipeConn()
		},
	}
	conn, err := broker.OpenPeerStream(covR3win14BrokerContext(), wantPeer, wantOriginal)
	if err != nil {
		t.Fatalf("pending request: %v", err)
	}
	if conn == nil {
		t.Fatal("pending request: conn=nil, want the open connection")
	}
	defer func() { _ = conn.Close() }()
	if covR3win14IssueCalls != 1 || covR3win14OpenCalls != 1 {
		t.Fatalf("pending request: issue=%d open=%d, want issue=1 open=1", covR3win14IssueCalls, covR3win14OpenCalls)
	}
	if !reflect.DeepEqual(covR3win14IssuedRequest, wantOriginal) {
		t.Fatalf("pending request: issue got %+v, want %+v", covR3win14IssuedRequest, wantOriginal)
	}
	if !reflect.DeepEqual(covR3win14OpenedRequest, wantIssued) {
		t.Fatalf("pending request: open got %+v, want the issued request %+v", covR3win14OpenedRequest, wantIssued)
	}
	if !reflect.DeepEqual(covR3win14OpenedPeer, wantPeer) {
		t.Fatalf("pending request: open peer=%+v, want %+v", covR3win14OpenedPeer, wantPeer)
	}
	if covR3win14IssueContextValue != "covr3win14-context" || covR3win14OpenContextValue != "covr3win14-context" {
		t.Fatalf("pending request: issue ctx=%v open ctx=%v, want both covr3win14-context",
			covR3win14IssueContextValue, covR3win14OpenContextValue)
	}
}

func TestCovR3Win14PeerStreamBrokerRefusesWhenOpenUnwired(t *testing.T) {
	t.Run("credentialed", func(t *testing.T) {
		request := covR3win14PendingRequest()
		request.Credential = "credential-covr3win14"
		var covR3win14IssueCalls int
		broker := peerStreamBroker{
			issue: func(_ context.Context, _ localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
				covR3win14IssueCalls++
				return localapi.PeerStreamRequest{}, errors.New("covr3win14 issue must not be called")
			},
		}
		conn, err := broker.OpenPeerStream(covR3win14BrokerContext(), covR3win14Peer(), request)
		if conn != nil {
			_ = conn.Close()
			t.Fatalf("credentialed without open: conn=%v, want nil", conn)
		}
		if err == nil || err.Error() != "peer stream broker is unavailable" {
			t.Fatalf("credentialed without open: err=%v, want peer stream broker is unavailable", err)
		}
		if covR3win14IssueCalls != 0 {
			t.Fatalf("credentialed without open: issue called %d times, want 0", covR3win14IssueCalls)
		}
	})
	t.Run("pending after issue", func(t *testing.T) {
		var covR3win14IssueCalls int
		broker := peerStreamBroker{
			issue: func(_ context.Context, request localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
				covR3win14IssueCalls++
				request.Credential = "issued-credential-covr3win14"
				return request, nil
			},
		}
		conn, err := broker.OpenPeerStream(covR3win14BrokerContext(), covR3win14Peer(), covR3win14PendingRequest())
		if conn != nil {
			_ = conn.Close()
			t.Fatalf("pending without open: conn=%v, want nil", conn)
		}
		if err == nil || err.Error() != "peer stream broker is unavailable" {
			t.Fatalf("pending without open: err=%v, want peer stream broker is unavailable", err)
		}
		if covR3win14IssueCalls != 1 {
			t.Fatalf("pending without open: issue called %d times, want 1", covR3win14IssueCalls)
		}
	})
}

func TestCovR3Win14PeerProbeBrokerRefusesWhenUnwired(t *testing.T) {
	broker := peerProbeBroker{}
	result, err := broker.ProbePeer(covR3win14BrokerContext(), covR3win14Peer(), covR3win14PendingRequest())
	if !reflect.DeepEqual(result, localapi.PeerProbeResult{}) {
		t.Fatalf("unwired probe: result=%+v, want the zero result", result)
	}
	if err == nil || err.Error() != "peer probe broker is unavailable" {
		t.Fatalf("unwired probe: err=%v, want peer probe broker is unavailable", err)
	}
}

func TestCovR3Win14PeerProbeBrokerPassesThroughVerbatim(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		wantResult := localapi.PeerProbeResult{Path: "direct_udp", RTTNanoseconds: 1234567}
		wantPeer := covR3win14Peer()
		wantRequest := covR3win14PendingRequest()
		var covR3win14ProbeCalls int
		var covR3win14ContextValueSeen any
		var covR3win14ProbePeer localapi.Peer
		var covR3win14ProbeRequest localapi.PeerStreamRequest
		broker := peerProbeBroker{
			probe: func(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (localapi.PeerProbeResult, error) {
				covR3win14ProbeCalls++
				covR3win14ProbePeer = peer
				covR3win14ProbeRequest = request
				covR3win14ContextValueSeen = covR3win14ContextValue(ctx)
				return wantResult, nil
			},
		}
		result, err := broker.ProbePeer(covR3win14BrokerContext(), wantPeer, wantRequest)
		if err != nil {
			t.Fatalf("probe success: %v", err)
		}
		if !reflect.DeepEqual(result, wantResult) {
			t.Fatalf("probe success: result=%+v, want %+v", result, wantResult)
		}
		if covR3win14ProbeCalls != 1 {
			t.Fatalf("probe success: probe called %d times, want 1", covR3win14ProbeCalls)
		}
		if !reflect.DeepEqual(covR3win14ProbePeer, wantPeer) || !reflect.DeepEqual(covR3win14ProbeRequest, wantRequest) {
			t.Fatalf("probe success: probe got peer=%+v request=%+v, want peer=%+v request=%+v",
				covR3win14ProbePeer, covR3win14ProbeRequest, wantPeer, wantRequest)
		}
		if covR3win14ContextValueSeen != "covr3win14-context" {
			t.Fatalf("probe success: context value=%v, want covr3win14-context", covR3win14ContextValueSeen)
		}
	})
	t.Run("error", func(t *testing.T) {
		covR3win14ProbeSentinel := errors.New("covr3win14 probe failed")
		wantResult := localapi.PeerProbeResult{Path: "relay", RTTNanoseconds: 42}
		broker := peerProbeBroker{
			probe: func(_ context.Context, _ localapi.Peer, _ localapi.PeerStreamRequest) (localapi.PeerProbeResult, error) {
				return wantResult, covR3win14ProbeSentinel
			},
		}
		result, err := broker.ProbePeer(covR3win14BrokerContext(), covR3win14Peer(), covR3win14PendingRequest())
		if !errors.Is(err, covR3win14ProbeSentinel) {
			t.Fatalf("probe error: err=%v, want the probe sentinel", err)
		}
		if !reflect.DeepEqual(result, wantResult) {
			t.Fatalf("probe error: result=%+v, want %+v unchanged", result, wantResult)
		}
	})
}
