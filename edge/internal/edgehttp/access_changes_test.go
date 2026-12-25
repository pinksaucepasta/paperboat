package edgehttp

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// retryInAMinute is a lookup failure that puts the regular check far away, so only a notice can bring the next one.
type retryInAMinute struct{}

func (retryInAMinute) Error() string             { return "control unavailable, retry later" }
func (retryInAMinute) RetryAfter() time.Duration { return time.Minute }

type accessState struct {
	down, revoked atomic.Bool
	calls         atomic.Int32
	first         func()        // runs while the first browser question is with the server
	ttl           time.Duration // of a browser answer; only one living over 5 s is kept for an access key
}

func (s *accessState) awaitCalls(t *testing.T, n int32) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); s.calls.Load() < n; {
		if time.Now().After(deadline) {
			t.Fatalf("%d access checks, want %d", s.calls.Load(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type changingBrowserAuthority struct {
	*browserAuthorityTest
	state *accessState
}

func (a changingBrowserAuthority) Authorize(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
	if a.state.calls.Add(1) == 1 && a.state.first != nil {
		a.state.first()
	}
	if a.state.down.Load() {
		return connectorprotocol.IngressDecision{}, retryInAMinute{}
	}
	if a.state.revoked.Load() {
		return connectorprotocol.IngressDecision{}, control.ErrBrowserDenied
	}
	d := a.decision
	d.IssuedAt = time.Now().UTC()
	d.ExpiresAt = d.IssuedAt.Add(max(a.state.ttl, 4*time.Second))
	return d, nil
}

type changingGrantAuthority struct{ state *accessState }

func (a changingGrantAuthority) AuthorizePrivateAccessGrant(context.Context, string, connectorprotocol.PrivateAccessRequest) (control.PrivateAccessGrantDecision, error) {
	return control.PrivateAccessGrantDecision{Allowed: true, ExpiresAt: time.Now().UTC().Add(30 * time.Second)}, nil
}

func (a changingGrantAuthority) RevalidatePrivateAccessGrant(ctx context.Context, grant string, request connectorprotocol.PrivateAccessRequest, _ string) (control.PrivateAccessGrantDecision, error) {
	a.state.calls.Add(1)
	if a.state.down.Load() {
		return control.PrivateAccessGrantDecision{}, retryInAMinute{}
	}
	if a.state.revoked.Load() {
		return control.PrivateAccessGrantDecision{}, control.ErrPrivateAccessGrantForbidden
	}
	return a.AuthorizePrivateAccessGrant(ctx, grant, request)
}

// openBrowserStream admits one browser request on a temporary or lasting tunnel; done closes when the edge ends it.
func openBrowserStream(t *testing.T, changes *AccessChanges, state *accessState, temporary bool) (done <-chan struct{}, routeID string) {
	t.Helper()
	m, d := browserTestMatch()
	m.Rule.Temporary = temporary
	b := &BrowserAccess{Changes: changes, Authority: changingBrowserAuthority{&browserAuthorityTest{decision: d}, state}}
	r := httptest.NewRequest("GET", "https://"+m.Host+"/", nil)
	r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "token"})
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	allowed, finish, ok := b.authorize(w, r, m, "")
	if !ok {
		t.Fatalf("authorize status=%d", w.Code)
	}
	t.Cleanup(finish)
	return allowed.Context().Done(), ruleRouteID(m.Rule)
}

// openNativeStream opens one private access stream; done closes when the edge ends it.
func openNativeStream(t *testing.T, changes *AccessChanges, state *accessState, temporary bool) (<-chan struct{}, string) {
	t.Helper()
	identity := testEdgeLeaseIdentity(2, 3)
	server, client := testEdgeLeaseCarrierPair(t, identity)
	request := edgePrivateAccessRequest(time.Now().UTC())
	request.AccountID, request.MachineID, request.CarrierSessionID = identity.AccountID, identity.HostID, identity.SessionID
	request.ProcessGeneration, request.ConfigGeneration = identity.ProcessGeneration, identity.Generation
	if temporary {
		request.RouteID = tunnelv1.DefaultRouteID(request.ResourceID)
	}
	targetEdge, targetOrigin := net.Pipe()
	t.Cleanup(func() { _ = targetOrigin.Close() })
	bridge, err := NewPrivateAccessStreamBridge(PrivateAccessStreamBridgeConfig{Changes: changes, Authorizer: changingGrantAuthority{state}, Target: PrivateAccessTargetFunc(func(context.Context, connectorprotocol.PrivateAccessRequest) (io.ReadWriteCloser, error) {
		return targetEdge, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = bridge.Serve(ctx, server) }()
	t.Cleanup(func() { cancel(); _ = server.Close(); <-served })
	stream, err := client.OpenStream(context.Background(), connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: request.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: identity.SessionID, ProcessGeneration: identity.ProcessGeneration, Generation: identity.Generation, RouteID: request.RouteID, RequestID: request.RequestID, Kind: connectorprotocol.PrivateAccessHTTP})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	if err := connectorprotocol.WritePrivateAccessOpen(stream, connectorprotocol.PrivateAccessOpen{Schema: connectorprotocol.PrivateAccessSchema, Kind: connectorprotocol.PrivateAccessKind, Grant: "signed-grant", Request: request}); err != nil {
		t.Fatal(err)
	}
	if result, err := connectorprotocol.ReadPrivateAccessResult(stream, time.Now()); err != nil || result.Status != http.StatusOK {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	ended := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, targetOrigin); close(ended) }() // ends when the edge closes its target
	return ended, request.RouteID
}

// Open browser and native private streams whose access was taken away end at once on the notice, or at the regular
// check without one; a stream whose access still holds stays open.
func TestAccessChangeEndsOpenStreams(t *testing.T) {
	kinds := map[string]func(*testing.T, *AccessChanges, *accessState, bool) (<-chan struct{}, string){"browser": openBrowserStream, "native": openNativeStream}
	for kind, open := range kinds {
		for name, temporary := range map[string]bool{"temporary": true, "lasting": false} {
			t.Run(kind+"/"+name+"/notice", func(t *testing.T) {
				changes, state := &AccessChanges{}, &accessState{}
				done, routeID := open(t, changes, state, temporary)
				// A failed check with a minute's Retry-After: from here only a notice brings the next one in time.
				state.down.Store(true)
				state.awaitCalls(t, state.calls.Load()+1)
				time.Sleep(50 * time.Millisecond)
				state.down.Store(false)
				state.revoked.Store(true)
				changes.Changed([]string{routeID}, false)
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("stream outlived the notice")
				}
			})
			t.Run(kind+"/"+name+"/regular check", func(t *testing.T) {
				changes, state := &AccessChanges{}, &accessState{}
				done, _ := open(t, changes, state, temporary)
				state.revoked.Store(true)
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("stream outlived the regular check")
				}
			})
			t.Run(kind+"/"+name+"/holds", func(t *testing.T) {
				changes, state := &AccessChanges{}, &accessState{}
				done, routeID := open(t, changes, state, temporary)
				changes.Changed([]string{routeID}, false)
				select {
				case <-done:
					t.Fatal("stream with access ended")
				case <-time.After(1500 * time.Millisecond):
				}
			})
		}
	}
}

// A notice forgets the kept access key answers of its route only.
func TestAccessChangeForgetsKeptKeyAnswers(t *testing.T) {
	m, d := browserTestMatch()
	state := &accessState{ttl: 10 * time.Second}
	b := &BrowserAccess{Changes: &AccessChanges{}, Authority: changingBrowserAuthority{&browserAuthorityTest{decision: d}, state}}
	ask := func() {
		r := httptest.NewRequest("GET", "https://"+m.Host+"/", nil)
		r = r.WithContext(context.WithValue(r.Context(), accessKeysContextKey{}, accessKeys{values: []string{"pbk_good"}}))
		_, finish, ok := b.authorize(httptest.NewRecorder(), r, m, "")
		if !ok {
			t.Fatal("key refused")
		}
		finish()
	}
	ask()
	ask()
	kept := state.calls.Load()
	b.ForgetAnswers([]string{"another_route"}, false)
	ask()
	if got := state.calls.Load(); got != kept {
		t.Fatalf("another route's notice forgot the answer: %d calls, had %d", got, kept)
	}
	b.ForgetAnswers([]string{ruleRouteID(m.Rule)}, false)
	ask()
	if got := state.calls.Load(); got <= kept {
		t.Fatalf("the kept answer survived its route's notice: %d calls", got)
	}
}

// Access taken away while the server's answer is on its way: the answer is not kept, and the stream it opened is
// asked about at once.
func TestAccessChangeDuringAuthorizationIsNotKept(t *testing.T) {
	m, d := browserTestMatch()
	state := &accessState{ttl: 10 * time.Second}
	changes := &AccessChanges{}
	b := &BrowserAccess{Changes: changes, Authority: changingBrowserAuthority{&browserAuthorityTest{decision: d}, state}}
	state.first = func() {
		changes.Changed([]string{ruleRouteID(m.Rule)}, false)
		b.ForgetAnswers([]string{ruleRouteID(m.Rule)}, false)
	}
	ask := func() func() {
		r := httptest.NewRequest("GET", "https://"+m.Host+"/", nil)
		r = r.WithContext(context.WithValue(r.Context(), accessKeysContextKey{}, accessKeys{values: []string{"pbk_good"}}))
		_, finish, ok := b.authorize(httptest.NewRecorder(), r, m, "")
		if !ok {
			t.Fatal("key refused")
		}
		return finish
	}
	began := time.Now()
	finish := ask()
	state.awaitCalls(t, 2)
	if took := time.Since(began); took > 700*time.Millisecond {
		t.Fatalf("the stream was asked about after %s, want at once", took)
	}
	finish()
	before := state.calls.Load()
	ask()()
	if state.calls.Load() == before {
		t.Fatal("the answer from before the change was kept")
	}
}
