package tunnellease

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// exitSession is an exit node: answer is its reply byte, refuse closes the stream as a refused admission does.
type exitSession struct {
	opened *[]streamauth.Header
	answer byte
	refuse bool
}

func (s exitSession) OpenAuthorized(_ context.Context, header streamauth.Header, _, _ string) (net.Conn, error) {
	*s.opened = append(*s.opened, header)
	if s.refuse {
		return nil, errors.New("refused")
	}
	client, host := net.Pipe()
	go func() { defer host.Close(); _, _ = host.Write([]byte{s.answer}); _, _ = io.Copy(host, host) }()
	return client, nil
}
func (exitSession) Close() error { return nil }

// An exit node in use takes new destinations under its last access while the server is away or lists it as offline. The exit
// node's refusal ends that, and one that was not in use is refused without a try.
func TestExitInUseNeedsNoServerForANewDestination(t *testing.T) {
	now := time.Now().UTC()
	var opened []streamauth.Header
	var serverErr error
	asked, session := 0, exitSession{opened: &opened}
	access, err := NewNativePrivateTCPAccess(NativePrivateTCPAccessConfig{Now: func() time.Time { return now },
		Grants: nativePrivateGrantIssuerFunc(func(_ context.Context, request api.NativePrivateGrantRequest) (api.NativePrivateGrant, error) {
			asked++
			grant := machineGrant(now)
			grant.Target.ResourceKind, grant.Target.RouteID, grant.Target.TargetAddress = nativeprivate.KindExit, request.RouteID, request.TargetAddress
			if serverErr != nil {
				return api.NativePrivateGrant{}, serverErr
			}
			return grant, nil
		}),
		DialSession: func(context.Context, string, uint64) (NativePrivateSession, error) { return session, serverErr }, // a new grant needs the server here too
		DialKnown:   func(context.Context, string, uint64) (NativePrivateSession, error) { return session, nil }})
	if err != nil {
		t.Fatal(err)
	}
	dial := func(host string, offline bool) error {
		conn, err := access.DialLAN(t.Context(), lanroute.Target{Kind: nativeprivate.KindExit, MachineID: "machine", Workspace: "personal", Address: host, Offline: offline})
		if conn != nil {
			_ = conn.Close()
		}
		return err
	}
	if err := dial("example.com:443", true); !errors.Is(err, lanroute.ErrOffline) || asked+len(opened) != 0 {
		t.Fatalf("offline and not in use: %v, asked %d, opened %d", err, asked, len(opened))
	}
	if err := dial("example.com:443", false); err != nil {
		t.Fatal(err)
	}
	serverErr = errors.New("connection refused")
	if err := dial("new.example.com:443", false); err != nil {
		t.Fatal(err)
	}
	if last := opened[len(opened)-1]; !last.Offline || last.Credential != "" || !strings.Contains(last.Target, "new.example.com:443") {
		t.Fatalf("header %+v", last)
	}
	before := asked
	if err := dial("other.example.com:443", false); err != nil || asked != before {
		t.Fatalf("the silent server was asked first again: %v", err)
	}
	if err := dial("back.example.com:443", true); err != nil {
		t.Fatalf("still listed as offline after an outage: %v", err)
	}
	session.answer = byte(nativeprivate.TargetRefused)
	if err := dial("closed.example.com:443", false); !errors.Is(err, lanroute.ErrPortClosed) {
		t.Fatalf("a destination that refuses: %v", err)
	}
	session.answer = 0
	if err := dial("example.com:22", false); err == nil {
		t.Fatal("a port that was never allowed")
	}
	session.refuse = true
	serverErr = &api.APIError{Status: http.StatusForbidden, Code: "forbidden"}
	if err := dial("gone.example.com:443", false); !errors.Is(err, lanroute.ErrNoAccess) {
		t.Fatalf("a withdrawn exit node: %v", err)
	}
	session.refuse = false
	tries := len(opened)
	if err := dial("again.example.com:443", false); !errors.Is(err, lanroute.ErrNoAccess) || len(opened) != tries {
		t.Fatalf("the exit node was asked again after it refused: %v", err)
	}
}
