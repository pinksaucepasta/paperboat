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

type contextKey string

const contextKeyValue contextKey = "covr3win14-peer-broker"

func brokerContext() context.Context {
	return context.WithValue(context.Background(), contextKeyValue, "covr3win14-context")
}

func contextValue(ctx context.Context) any {
	if ctx == nil {
		return nil
	}
	return ctx.Value(contextKeyValue)
}

func testPeer() localapi.Peer {
	return localapi.Peer{SID: "S-1-5-21-1000-2000-3000-1001", PID: 4242, Admin: true}
}

func pendingRequest() localapi.PeerStreamRequest {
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

func pipeConn() (net.Conn, error) {
	client, server := net.Pipe()
	_ = server.Close()
	return client, nil
}

func TestPeerStreamBrokerRefusesPendingWithoutIssue(t *testing.T) {
	var openCalls int
	broker := peerStreamBroker{
		open: func(_ context.Context, _ localapi.Peer, _ localapi.PeerStreamRequest) (net.Conn, error) {
			openCalls++
			return pipeConn()
		},
	}
	conn, err := broker.OpenPeerStream(brokerContext(), testPeer(), pendingRequest())
	if conn != nil {
		_ = conn.Close()
		t.Fatalf("pending request without issue: conn=%v, want nil", conn)
	}
	if !errors.Is(err, ErrInvalidInventoryConfig) {
		t.Fatalf("pending request without issue: err=%v, want ErrInvalidInventoryConfig", err)
	}
	if openCalls != 0 {
		t.Fatalf("pending request without issue: open called %d times, want 0", openCalls)
	}
}

func TestPeerStreamBrokerPendingIssueErrorSkipsOpen(t *testing.T) {
	issueSentinel := errors.New("covr3win14 issue failed")
	wantRequest := pendingRequest()
	var issueCalls int
	var openCalls int
	var issueContextValue any
	var issuedRequest localapi.PeerStreamRequest
	broker := peerStreamBroker{
		issue: func(ctx context.Context, request localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
			issueCalls++
			issuedRequest = request
			issueContextValue = contextValue(ctx)
			issued := request
			issued.Credential = "credential-must-not-reach-open"
			return issued, issueSentinel
		},
		open: func(_ context.Context, _ localapi.Peer, _ localapi.PeerStreamRequest) (net.Conn, error) {
			openCalls++
			return pipeConn()
		},
	}
	conn, err := broker.OpenPeerStream(brokerContext(), testPeer(), wantRequest)
	if conn != nil {
		_ = conn.Close()
		t.Fatalf("issue error: conn=%v, want nil", conn)
	}
	if !errors.Is(err, issueSentinel) {
		t.Fatalf("issue error: err=%v, want the issue sentinel", err)
	}
	if issueCalls != 1 || openCalls != 0 {
		t.Fatalf("issue error: issue=%d open=%d, want issue=1 open=0", issueCalls, openCalls)
	}
	if !reflect.DeepEqual(issuedRequest, wantRequest) {
		t.Fatalf("issue error: issue got %+v, want the pending request %+v", issuedRequest, wantRequest)
	}
	if issueContextValue != "covr3win14-context" {
		t.Fatalf("issue error: issue context value=%v, want covr3win14-context", issueContextValue)
	}
}

func TestPeerStreamBrokerSkipsIssueForCredentialedResumeAndOffline(t *testing.T) {
	issueSentinel := errors.New("covr3win14 issue must not be called")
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
			wantRequest := pendingRequest()
			tc.mutate(&wantRequest)
			wantPeer := testPeer()
			var issueCalls int
			var openCalls int
			var openedPeer localapi.Peer
			var openedRequest localapi.PeerStreamRequest
			var openContextValue any
			broker := peerStreamBroker{
				issue: func(_ context.Context, _ localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
					issueCalls++
					return localapi.PeerStreamRequest{}, issueSentinel
				},
				open: func(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (net.Conn, error) {
					openCalls++
					openedPeer = peer
					openedRequest = request
					openContextValue = contextValue(ctx)
					return pipeConn()
				},
			}
			conn, err := broker.OpenPeerStream(brokerContext(), wantPeer, wantRequest)
			if err != nil {
				t.Fatalf("%s: OpenPeerStream: %v", tc.name, err)
			}
			if conn == nil {
				t.Fatalf("%s: conn=nil, want the open connection", tc.name)
			}
			defer func() { _ = conn.Close() }()
			if issueCalls != 0 || openCalls != 1 {
				t.Fatalf("%s: issue=%d open=%d, want issue=0 open=1", tc.name, issueCalls, openCalls)
			}
			if !reflect.DeepEqual(openedPeer, wantPeer) {
				t.Fatalf("%s: open peer=%+v, want %+v", tc.name, openedPeer, wantPeer)
			}
			if !reflect.DeepEqual(openedRequest, wantRequest) {
				t.Fatalf("%s: open request=%+v, want %+v unchanged", tc.name, openedRequest, wantRequest)
			}
			if openContextValue != "covr3win14-context" {
				t.Fatalf("%s: open context value=%v, want covr3win14-context", tc.name, openContextValue)
			}
		})
	}
}

func TestPeerStreamBrokerOpensIssuedRequest(t *testing.T) {
	wantOriginal := pendingRequest()
	wantIssued := wantOriginal
	wantIssued.Credential = "issued-credential-covr3win14"
	wantIssued.AccessSessionID = "access-session-covr3win14"
	wantPeer := testPeer()
	var issueCalls int
	var openCalls int
	var issueContextValue any
	var openContextValue any
	var issuedRequest localapi.PeerStreamRequest
	var openedPeer localapi.Peer
	var openedRequest localapi.PeerStreamRequest
	broker := peerStreamBroker{
		issue: func(ctx context.Context, request localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
			issueCalls++
			issuedRequest = request
			issueContextValue = contextValue(ctx)
			return wantIssued, nil
		},
		open: func(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (net.Conn, error) {
			openCalls++
			openedPeer = peer
			openedRequest = request
			openContextValue = contextValue(ctx)
			return pipeConn()
		},
	}
	conn, err := broker.OpenPeerStream(brokerContext(), wantPeer, wantOriginal)
	if err != nil {
		t.Fatalf("pending request: %v", err)
	}
	if conn == nil {
		t.Fatal("pending request: conn=nil, want the open connection")
	}
	defer func() { _ = conn.Close() }()
	if issueCalls != 1 || openCalls != 1 {
		t.Fatalf("pending request: issue=%d open=%d, want issue=1 open=1", issueCalls, openCalls)
	}
	if !reflect.DeepEqual(issuedRequest, wantOriginal) {
		t.Fatalf("pending request: issue got %+v, want %+v", issuedRequest, wantOriginal)
	}
	if !reflect.DeepEqual(openedRequest, wantIssued) {
		t.Fatalf("pending request: open got %+v, want the issued request %+v", openedRequest, wantIssued)
	}
	if !reflect.DeepEqual(openedPeer, wantPeer) {
		t.Fatalf("pending request: open peer=%+v, want %+v", openedPeer, wantPeer)
	}
	if issueContextValue != "covr3win14-context" || openContextValue != "covr3win14-context" {
		t.Fatalf("pending request: issue ctx=%v open ctx=%v, want both covr3win14-context",
			issueContextValue, openContextValue)
	}
}

func TestPeerStreamBrokerRefusesWhenOpenUnwired(t *testing.T) {
	t.Run("credentialed", func(t *testing.T) {
		request := pendingRequest()
		request.Credential = "credential-covr3win14"
		var issueCalls int
		broker := peerStreamBroker{
			issue: func(_ context.Context, _ localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
				issueCalls++
				return localapi.PeerStreamRequest{}, errors.New("covr3win14 issue must not be called")
			},
		}
		conn, err := broker.OpenPeerStream(brokerContext(), testPeer(), request)
		if conn != nil {
			_ = conn.Close()
			t.Fatalf("credentialed without open: conn=%v, want nil", conn)
		}
		if err == nil || err.Error() != "peer stream broker is unavailable" {
			t.Fatalf("credentialed without open: err=%v, want peer stream broker is unavailable", err)
		}
		if issueCalls != 0 {
			t.Fatalf("credentialed without open: issue called %d times, want 0", issueCalls)
		}
	})
	t.Run("pending after issue", func(t *testing.T) {
		var issueCalls int
		broker := peerStreamBroker{
			issue: func(_ context.Context, request localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error) {
				issueCalls++
				request.Credential = "issued-credential-covr3win14"
				return request, nil
			},
		}
		conn, err := broker.OpenPeerStream(brokerContext(), testPeer(), pendingRequest())
		if conn != nil {
			_ = conn.Close()
			t.Fatalf("pending without open: conn=%v, want nil", conn)
		}
		if err == nil || err.Error() != "peer stream broker is unavailable" {
			t.Fatalf("pending without open: err=%v, want peer stream broker is unavailable", err)
		}
		if issueCalls != 1 {
			t.Fatalf("pending without open: issue called %d times, want 1", issueCalls)
		}
	})
}

func TestPeerProbeBrokerRefusesWhenUnwired(t *testing.T) {
	broker := peerProbeBroker{}
	result, err := broker.ProbePeer(brokerContext(), testPeer(), pendingRequest())
	if !reflect.DeepEqual(result, localapi.PeerProbeResult{}) {
		t.Fatalf("unwired probe: result=%+v, want the zero result", result)
	}
	if err == nil || err.Error() != "peer probe broker is unavailable" {
		t.Fatalf("unwired probe: err=%v, want peer probe broker is unavailable", err)
	}
}

func TestPeerProbeBrokerPassesThroughVerbatim(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		wantResult := localapi.PeerProbeResult{Path: "direct_udp", RTTNanoseconds: 1234567}
		wantPeer := testPeer()
		wantRequest := pendingRequest()
		var probeCalls int
		var contextValueSeen any
		var probePeer localapi.Peer
		var probeRequest localapi.PeerStreamRequest
		broker := peerProbeBroker{
			probe: func(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (localapi.PeerProbeResult, error) {
				probeCalls++
				probePeer = peer
				probeRequest = request
				contextValueSeen = contextValue(ctx)
				return wantResult, nil
			},
		}
		result, err := broker.ProbePeer(brokerContext(), wantPeer, wantRequest)
		if err != nil {
			t.Fatalf("probe success: %v", err)
		}
		if !reflect.DeepEqual(result, wantResult) {
			t.Fatalf("probe success: result=%+v, want %+v", result, wantResult)
		}
		if probeCalls != 1 {
			t.Fatalf("probe success: probe called %d times, want 1", probeCalls)
		}
		if !reflect.DeepEqual(probePeer, wantPeer) || !reflect.DeepEqual(probeRequest, wantRequest) {
			t.Fatalf("probe success: probe got peer=%+v request=%+v, want peer=%+v request=%+v",
				probePeer, probeRequest, wantPeer, wantRequest)
		}
		if contextValueSeen != "covr3win14-context" {
			t.Fatalf("probe success: context value=%v, want covr3win14-context", contextValueSeen)
		}
	})
	t.Run("error", func(t *testing.T) {
		probeSentinel := errors.New("covr3win14 probe failed")
		wantResult := localapi.PeerProbeResult{Path: "relay", RTTNanoseconds: 42}
		broker := peerProbeBroker{
			probe: func(_ context.Context, _ localapi.Peer, _ localapi.PeerStreamRequest) (localapi.PeerProbeResult, error) {
				return wantResult, probeSentinel
			},
		}
		result, err := broker.ProbePeer(brokerContext(), testPeer(), pendingRequest())
		if !errors.Is(err, probeSentinel) {
			t.Fatalf("probe error: err=%v, want the probe sentinel", err)
		}
		if !reflect.DeepEqual(result, wantResult) {
			t.Fatalf("probe error: result=%+v, want %+v unchanged", result, wantResult)
		}
	})
}
