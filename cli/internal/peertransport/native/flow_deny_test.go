package native

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
)

const flowTestBinding = `{"schema":"paperboat.native-private-target/v1","resource_kind":"machine_service","resource_id":"machine_1","resource_generation":1,"route_id":"tcp:5432","route_generation":1,"target_generation":1,"owner_endpoint_id":"machine_1","protocol":"tcp","target_scheme":"tcp","target_address":"127.0.0.1:5432","expires_at":"2030-01-01T00:00:00Z","user_id":"user_1","cli_client_session_id":"cli_1","access_session_id":"access_1","installation_generation":1,"boot_id":"boot_1","policy_generation":1,"announcement_generation":1}`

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

// A target is logged only when it decodes as a valid binding for its consumer; free-form text never reaches the log,
// nor does anything about an exit node's destination.
func TestFlowTargetDecodesShapeAndProtocol(t *testing.T) {
	expired := strings.Replace(flowTestBinding, "2030-", "2000-", 1)
	lan := func(kind string) string {
		return strings.NewReplacer("machine_service", kind, "127.0.0.1:5432", "192.168.1.9:5432").Replace(flowTestBinding)
	}
	for _, tc := range []struct {
		header streamauth.Header
		want   string
		exit   bool
	}{
		{streamauth.Header{Consumer: "private_tcp", Target: flowTestBinding}, "5432", false},
		{streamauth.Header{Consumer: "private_tcp", Target: expired}, "5432", false},     // expired still names its port
		{streamauth.Header{Consumer: "private_udp", Target: flowTestBinding}, "", false}, // a tcp binding on a udp stream
		{streamauth.Header{Consumer: "private_tcp", Target: lan("machine_lan_service")}, "192.168.1.9:5432", false},
		{streamauth.Header{Consumer: "private_tcp", Target: lan("machine_exit")}, "", true},
		{streamauth.Header{Consumer: "private_tcp", Target: `{"route_id":"` + string(make([]byte, 300)) + `"}`}, "", false},
		{streamauth.Header{Consumer: "ssh", LoginUser: "deploy"}, "deploy", false},
		{streamauth.Header{Consumer: "terminal", Target: flowTestBinding}, "", false},
	} {
		if got, exit := flowTarget(tc.header); got != tc.want || exit != tc.exit {
			t.Errorf("flowTarget(%s) = %q %v, want %q %v", tc.header.Consumer, got, exit, tc.want, tc.exit)
		}
	}
}

// The workspace keeps one person's team and personal connections apart in the flow log.
func TestCredentialWorkspace(t *testing.T) {
	token := "e30." + base64.RawURLEncoding.EncodeToString([]byte(`{"workspace_id":"team_1"}`)) + ".sig"
	if got := credentialWorkspace(token); got != "team_1" {
		t.Fatalf("workspace %q", got)
	}
	for _, bad := range []string{"", "credential", "a.!.c"} {
		if got := credentialWorkspace(bad); got != "" {
			t.Errorf("workspace of %q = %q", bad, got)
		}
	}
}

// Without a credential, a stream asks for one more destination of an exit node in use: only for the login and account the
// session proved, only through this machine, and never for a port or service of it.
func TestOfflineExitNamesTheProvenPeer(t *testing.T) {
	exit := func(change func(*nativeprivate.Binding)) []byte {
		binding, err := nativeprivate.Decode([]byte(flowTestBinding), time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		binding.ResourceKind, binding.RouteID, binding.TargetAddress, binding.ExpiresAt = nativeprivate.KindExit, "tcp:443", "example.com:443", time.Now().Add(time.Minute)
		change(&binding)
		raw, _ := json.Marshal(binding)
		return raw
	}
	self := tailnet.NetworkBinding{MachineID: "machine_1"}
	session := &Session{owner: &Owner{}, peerID: "cli_1", binding: tailnet.NetworkBinding{AccountID: "user_1", EndpointID: "cli_1"}}
	for name, tc := range map[string]struct {
		target []byte
		want   string
	}{
		"its own exit access": {exit(func(*nativeprivate.Binding) {}), ""},
		"another login":       {exit(func(b *nativeprivate.Binding) { b.CLIClientSessionID = "cli_2" }), DenyScope},
		"another account":     {exit(func(b *nativeprivate.Binding) { b.UserID = "user_2" }), DenyScope},
		"another machine":     {exit(func(b *nativeprivate.Binding) { b.ResourceID, b.OwnerEndpointID = "machine_2", "machine_2" }), DenyScope},
		"a port of it":        {[]byte(flowTestBinding), DenyScope},
		"a late one":          {exit(func(b *nativeprivate.Binding) { b.ExpiresAt = time.Now().Add(-time.Minute) }), DenyHeaderInvalid},
	} {
		header, err := streamauth.NewOfflineExit("operation_1", "stream_1", time.Now().Add(time.Minute), 1<<20, tc.target)
		if err != nil {
			t.Fatal(name, err)
		}
		host, client := net.Pipe()
		conn, reason, err := session.acceptOfflineExit(host, header, self)
		if reason != tc.want || (err == nil) != (tc.want == "") || (conn != nil) != (tc.want == "") {
			t.Errorf("%s: reason %q, error %v, want %q", name, reason, err, tc.want)
		}
		_, _ = host.Close(), client.Close()
	}
}
