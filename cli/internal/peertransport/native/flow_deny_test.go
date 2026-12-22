package native

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

const flowTestBinding = `{"schema":"paperboat.native-private-target/v1","resource_kind":"tunnel","resource_id":"tunnel_1","resource_generation":1,"route_id":"route_1","route_generation":1,"target_generation":1,"owner_endpoint_id":"machine_1","protocol":"tcp","target_scheme":"tcp","target_address":"127.0.0.1:5432","expires_at":"2030-01-01T00:00:00Z"}`

// admitDenied runs one stream with the given raw header through Admit and returns every flow-log refusal it recorded.
func admitDenied(t *testing.T, raw []byte, authorize func(context.Context, streamauth.Header) (string, error)) []DeniedStream {
	t.Helper()
	var denied []DeniedStream
	session := &Session{owner: &Owner{authority: &tailnet.Authority{}, denyIncoming: func(d DeniedStream) { denied = append(denied, d) }}, peerID: "cli_1", binding: tailnet.NetworkBinding{AccountID: "account_1", EndpointID: "cli_1"}}
	host, client := net.Pipe()
	go func() {
		_ = writeHeader(client, raw)
		_, _ = io.Copy(io.Discard, client)
	}()
	defer client.Close()
	if authorize == nil {
		authorize = func(context.Context, streamauth.Header) (string, error) { return "", errors.New("credential refused") }
	}
	if conn, _, err := session.Admit(context.Background(), host, authorize); err == nil {
		conn.Close()
		t.Fatal("stream admitted")
	}
	return denied
}

func encodeHeader(t *testing.T, header streamauth.Header) []byte {
	t.Helper()
	encoded, err := header.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// Every refused stream is one flow-log row with a typed reason, the session's peer, and a target only when it decoded.
func TestAdmitRecordsOneTypedDenialPerRefusedStream(t *testing.T) {
	future := time.Now().Add(time.Hour)
	terminal, _ := streamauth.New("operation_1", "terminal", "stream_1", "credential", future, 1<<20)
	unknown, _ := streamauth.New("operation_1", "gopher", "stream_1", "credential", future, 1<<20)
	expired := streamauth.Header{Version: streamauth.Version, OperationID: "operation_1", Consumer: "ssh", StreamID: "stream_1", Credential: "credential", DeadlineUnix: time.Now().Add(-time.Minute).Unix(), MaximumBytes: 1 << 20, LoginUser: "deploy"}
	offline, _ := streamauth.NewOffline("operation_1", "terminal", "stream_1", future, 1<<20)
	private, _ := streamauth.NewNativePrivate("operation_1", "private_tcp", "stream_1", "credential", future, 1<<20, []byte(flowTestBinding))
	unavailable := func(context.Context, streamauth.Header) (string, error) {
		return "", &AdmissionRefusal{Code: AdmissionUnavailable, Err: errors.New("worker busy")}
	}
	granted := func(context.Context, streamauth.Header) (string, error) { return "access_1", nil }
	for _, tc := range []struct {
		name      string
		raw       []byte
		authorize func(context.Context, streamauth.Header) (string, error)
		want      DeniedStream
	}{
		{"unreadable header", []byte(`{}`), nil, DeniedStream{Consumer: "unknown", Reason: DenyHeaderInvalid}},
		{"late header keeps consumer and login", encodeHeader(t, expired), nil, DeniedStream{Consumer: "ssh", Target: "deploy", Reason: DenyDeadlinePassed}},
		{"consumer this host does not serve", encodeHeader(t, unknown), nil, DeniedStream{Consumer: "unknown", Reason: DenyHeaderInvalid}},
		{"credential refused", encodeHeader(t, terminal), nil, DeniedStream{Consumer: "terminal", Reason: DenyCredential}},
		{"credential check unavailable", encodeHeader(t, terminal), unavailable, DeniedStream{Consumer: "terminal", Reason: DenyUnavailable}},
		{"credential check timed out", encodeHeader(t, terminal), func(context.Context, streamauth.Header) (string, error) { return "", context.DeadlineExceeded }, DeniedStream{Consumer: "terminal", Reason: DenyUnavailable}},
		{"signed state lacks the scope", encodeHeader(t, terminal), granted, DeniedStream{Consumer: "terminal", Reason: DenyScope}},
		{"offline without host admission", encodeHeader(t, offline), nil, DeniedStream{Consumer: "terminal", Reason: DenyUnavailable}},
		{"private tcp names its port", encodeHeader(t, private), nil, DeniedStream{Consumer: "private_tcp", Target: "5432", Reason: DenyCredential}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.want.PeerAccountID, tc.want.PeerEndpointID = "account_1", "cli_1"
			denied := admitDenied(t, tc.raw, tc.authorize)
			for i := range denied {
				if denied[i].Carriage == nil {
					t.Fatal("the refusal does not say what carried it")
				}
				denied[i].Carriage = nil
			}
			if len(denied) != 1 || denied[0] != tc.want {
				t.Fatalf("denied = %+v, want exactly %+v", denied, tc.want)
			}
		})
	}
	probe := streamauth.Header{Version: streamauth.Version, OperationID: "operation_1", Consumer: "health_probe", StreamID: "stream_1", Credential: "credential", DeadlineUnix: future.Unix(), MaximumBytes: 1 << 20}
	if denied := admitDenied(t, encodeHeader(t, probe), nil); len(denied) != 0 {
		t.Fatalf("health_probe was logged: %+v", denied)
	}
}

// A target is logged only when it decodes as a valid binding for its consumer; free-form text never reaches the log.
func TestFlowTargetDecodesShapeAndProtocol(t *testing.T) {
	httpBinding := `{"schema":"paperboat.native-private-target/v1","resource_kind":"preview","resource_id":"preview_1","resource_generation":1,"route_id":"route_1","route_generation":1,"target_generation":1,"owner_endpoint_id":"machine_1","protocol":"http","target_scheme":"http","target_address":"127.0.0.1:3000","expires_at":"2000-01-01T00:00:00Z"}`
	for _, tc := range []struct {
		header streamauth.Header
		want   string
	}{
		{streamauth.Header{Consumer: "private_tcp", Target: flowTestBinding}, "5432"},
		{streamauth.Header{Consumer: "private_http", Target: httpBinding}, "route_1"}, // expired still names its route
		{streamauth.Header{Consumer: "private_http", Target: flowTestBinding}, ""},    // a tcp binding on an http stream
		{streamauth.Header{Consumer: "private_tcp", Target: `{"route_id":"` + string(make([]byte, 300)) + `"}`}, ""},
		{streamauth.Header{Consumer: "ssh", LoginUser: "deploy"}, "deploy"},
		{streamauth.Header{Consumer: "terminal", Target: flowTestBinding}, ""},
	} {
		if got := flowTarget(tc.header); got != tc.want {
			t.Errorf("flowTarget(%s) = %q, want %q", tc.header.Consumer, got, tc.want)
		}
	}
}
