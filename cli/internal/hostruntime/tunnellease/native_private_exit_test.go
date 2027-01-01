package tunnellease

import (
	"context"
	"errors"
	"fmt"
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
	refuse bool // closes the stream without an answer, as a lost connection does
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

// useExit dials through an exit node as the daemon does; issue is the server's answer to each grant request.
func useExit(t *testing.T, issue func(context.Context) error) (dial func(host string, offline bool) error, exit *exitSession, opened *[]streamauth.Header) {
	t.Helper()
	now := time.Now().UTC()
	opened = &[]streamauth.Header{}
	exit = &exitSession{opened: opened}
	var serverErr error
	access, err := NewNativePrivateTCPAccess(NativePrivateTCPAccessConfig{Now: func() time.Time { return now },
		Grants: nativePrivateGrantIssuerFunc(func(ctx context.Context, request api.NativePrivateGrantRequest) (api.NativePrivateGrant, error) {
			if serverErr = issue(ctx); serverErr != nil {
				return api.NativePrivateGrant{}, serverErr
			}
			grant := machineGrant(now)
			grant.Target.ResourceKind, grant.Target.RouteID, grant.Target.TargetAddress = nativeprivate.KindExit, request.RouteID, request.TargetAddress
			return grant, nil
		}),
		DialSession: func(context.Context, string, uint64) (NativePrivateSession, error) { return exit, serverErr }, // a new grant needs the server here too
		DialKnown:   func(context.Context, string, uint64) (NativePrivateSession, error) { return exit, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return func(host string, offline bool) error {
		conn, err := access.DialLAN(t.Context(), lanroute.Target{Kind: nativeprivate.KindExit, MachineID: "machine", Workspace: "personal", Address: host, Offline: offline})
		if conn != nil {
			_ = conn.Close()
		}
		return err
	}, exit, opened
}

// An exit node in use takes new destinations under its last access while the server is away or lists it as offline. A lost
// connection to it does not end that, its refusal does; one that was not in use is refused without a try.
func TestExitInUseNeedsNoServerForANewDestination(t *testing.T) {
	var serverErr error
	asked := 0
	dial, exit, opened := useExit(t, func(context.Context) error { asked++; return serverErr })
	if err := dial("example.com:443", true); !errors.Is(err, lanroute.ErrOffline) || asked+len(*opened) != 0 {
		t.Fatalf("offline and not in use: %v, asked %d, opened %d", err, asked, len(*opened))
	}
	if err := dial("example.com:443", false); err != nil {
		t.Fatal(err)
	}
	serverErr = errors.New("connection refused")
	if err := dial("new.example.com:443", false); err != nil {
		t.Fatal(err)
	}
	if last := (*opened)[len(*opened)-1]; !last.Offline || last.Credential != "" || !strings.Contains(last.Target, "new.example.com:443") {
		t.Fatalf("header %+v", last)
	}
	before := asked
	if err := dial("other.example.com:443", false); err != nil || asked != before {
		t.Fatalf("the silent server was asked first again: %v", err)
	}
	if err := dial("back.example.com:443", true); err != nil {
		t.Fatalf("still listed as offline after an outage: %v", err)
	}
	exit.answer = byte(nativeprivate.TargetRefused)
	if err := dial("closed.example.com:443", false); !errors.Is(err, lanroute.ErrPortClosed) {
		t.Fatalf("a destination that refuses: %v", err)
	}
	exit.answer = 0
	if err := dial("example.com:22", false); err == nil {
		t.Fatal("a port that was never allowed")
	}
	exit.refuse = true
	if err := dial("lost.example.com:443", false); err == nil {
		t.Fatal("a lost connection")
	}
	exit.refuse = false
	if err := dial("again.example.com:443", false); err != nil {
		t.Fatalf("one lost connection ended the access: %v", err)
	}
	exit.answer = refusedUnavailable
	if err := dial("busy.example.com:443", false); err == nil {
		t.Fatal("an exit node that cannot answer")
	}
	exit.answer = 1 // the access is refused
	if err := dial("gone.example.com:443", false); err == nil {
		t.Fatal("a withdrawn exit node")
	}
	exit.answer = 0
	tries := len(*opened)
	if err := dial("later.example.com:443", false); err == nil || len(*opened) != tries {
		t.Fatalf("the exit node was asked again after it refused: %v", err)
	}
}

// The server's no is final, also for an access known a moment ago; that the machine is offline is no refusal.
func TestTheServersRefusalEndsAnExitInUse(t *testing.T) {
	var serverErr error
	dial, _, opened := useExit(t, func(context.Context) error { return serverErr })
	if err := dial("example.com:443", false); err != nil {
		t.Fatal(err)
	}
	serverErr = &api.APIError{Status: http.StatusConflict, Code: "machine_offline"}
	if err := dial("new.example.com:443", false); err != nil {
		t.Fatalf("the server has it offline: %v", err)
	}
	away := errors.New("connection refused")
	for _, answer := range []*api.APIError{{Status: http.StatusForbidden, Code: "denied_by_rule"}, {Status: http.StatusTooManyRequests, Code: "rate_limited"}} {
		serverErr = nil
		dial, _, opened := useExit(t, func(context.Context) error { return serverErr })
		if err := dial("example.com:443", false); err != nil {
			t.Fatal(err)
		}
		tries := len(*opened)
		serverErr = answer
		if err := dial("one.example.com:443", false); err == nil || len(*opened) != tries {
			t.Fatalf("%s: the exit node was tried after the server's no: %v", answer.Code, err)
		}
		serverErr = away
		if err := dial("other.example.com:443", false); err != nil {
			t.Fatalf("%s for one destination ended the access: %v", answer.Code, err)
		}
	}
	for status, refusal := range map[string]error{"403": &api.APIError{Status: http.StatusForbidden, Code: "forbidden"},
		"401": &api.APIError{Status: http.StatusUnauthorized, Code: "unauthenticated"}, "held back after a 401": fmt.Errorf("held back: %w", api.ErrUnauthenticated)} {
		tries := len(*opened)
		serverErr = refusal
		if err := dial("gone.example.com:443", false); err == nil || len(*opened) != tries {
			t.Fatalf("%s: the exit node was tried after the server's no: %v", status, err)
		}
		serverErr = errors.New("connection refused")
		if err := dial("gone.example.com:443", false); err == nil || len(*opened) != tries {
			t.Fatalf("%s: the access outlived the server's no: %v", status, err)
		}
		serverErr = nil
		if err := dial("example.com:443", false); err != nil {
			t.Fatal(err)
		}
	}
}

// A server that takes connections and never answers costs one connection exitGrantWait, and the next ones nothing.
func TestExitInUseOutlivesAServerThatHangs(t *testing.T) {
	old := exitGrantWait
	exitGrantWait = 100 * time.Millisecond
	t.Cleanup(func() { exitGrantWait = old })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	hangs, asked := false, 0
	dial, _, _ := useExit(t, func(ctx context.Context) error {
		asked++
		if !hangs {
			return nil
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+listener.Addr().String(), nil)
		if err != nil {
			return err
		}
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			_ = response.Body.Close()
		}
		return err
	})
	if err := dial("example.com:443", false); err != nil {
		t.Fatal(err)
	}
	hangs = true
	start := time.Now()
	if err := dial("new.example.com:443", false); err != nil || time.Since(start) > 5*time.Second {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
	before := asked
	if err := dial("other.example.com:443", false); err != nil || asked != before {
		t.Fatalf("the hanging server was asked first again: %v", err)
	}
}
