package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/testauth"
)

// The console's wait answers a signed-in browser with a generation and nothing else, hears a change at once, and answers
// 401 when the session ended while it was held.
func TestMachineListEventsPostgres(t *testing.T) {
	f := newSendPrepareFixture(t)
	email := "events-" + f.suffix + "@invalid.test"
	cookies := loginCookies(t, f.router, "events_"+f.suffix+":"+email+":events")
	account := userIDByEmail(t, f.store, email)
	service := auth.NewService(f.store, audit.NewWriter(f.store), testauth.FakeSignInVerifier{}, []string{"test-session-key"}, true, "https://login.example.test")
	hub := machineevents.NewHub(f.store.Pool(), f.store.Direct())
	listening := hub.Watch("account:" + account) // before the listener: its start wakes only who already watches
	go func() {
		for f.ctx.Err() == nil {
			_ = hub.ListenFor(f.ctx, 10*time.Second)
		}
	}()
	if woken, err := listening.Wait(f.ctx, 10*time.Second); err != nil || !woken {
		t.Fatalf("the listener never started: %v %v", woken, err)
	}
	listening.Close()
	handler := requireBrowserSession(service, machineListEvents(hub, service))
	ask := func(cookies []*http.Cookie, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, MachineListEventsPath+query, nil).WithContext(f.ctx)
		addCookies(r, cookies)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	generation := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		var body struct{ Data map[string]string }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || len(body.Data) != 1 || body.Data["generation"] == "" {
			t.Fatalf("answer = %d %s, want a generation only", w.Code, w.Body.String())
		}
		return body.Data["generation"]
	}
	if w := ask(nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no session = %d", w.Code)
	}
	// A session due for rotation keeps its cookie here: the new one would arrive only when the wait ends.
	f.exec(`UPDATE paperboat.sessions SET expires_at=now()+interval '1 minute' WHERE user_id=$1`, account)
	first := ask(cookies, "")
	known := generation(first)
	if set := first.Header().Values("Set-Cookie"); len(set) != 0 {
		t.Fatal("the wait rotated the session cookie")
	}
	held := func(during func()) (*httptest.ResponseRecorder, time.Duration) {
		t.Helper()
		out := make(chan *httptest.ResponseRecorder, 1)
		go func() { out <- ask(cookies, "?generation="+url.QueryEscape(known)) }()
		for !hub.Watching("account:" + account) {
			if f.ctx.Err() != nil {
				t.Fatal("the wait ended before the change")
			}
			time.Sleep(time.Millisecond)
		}
		during()
		started := time.Now()
		return <-out, time.Since(started)
	}
	publish := func() { f.exec(`SELECT paperboat.publish_account_topic(ARRAY[$1::text],'inventory')`, account) }
	w, took := held(publish)
	if next := generation(w); next == known || took > time.Second {
		t.Fatalf("a change: generation %s -> %s after %v", known, next, took)
	} else {
		known = next
	}
	w, _ = held(func() {
		f.exec(`UPDATE paperboat.sessions SET revoked_at=now() WHERE user_id=$1`, account)
		publish()
	})
	if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "generation") {
		t.Fatalf("a session revoked while its wait was held = %d %s", w.Code, w.Body.String())
	}
}

type inventoryEventsFake struct {
	known    string
	waited   int
	err      error
	inactive bool
}

func (f *inventoryEventsFake) WaitInventory(_ context.Context, _, _, known string, _ time.Duration) (string, error) {
	f.waited, f.known = f.waited+1, known
	return "7", f.err
}

func (f *inventoryEventsFake) SessionActive(context.Context, string, string) (bool, error) {
	return !f.inactive, nil
}

func TestMachineListEventsRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		query  string
		fake   inventoryEventsFake
		status int
		waited int
	}{
		"the last generation": {"?generation=6", inventoryEventsFake{}, http.StatusOK, 1},
		"too long":            {"?generation=" + strings.Repeat("9", 65), inventoryEventsFake{}, http.StatusBadRequest, 0},
		"twice":               {"?generation=1&generation=2", inventoryEventsFake{}, http.StatusBadRequest, 0},
		"past the cap":        {"", inventoryEventsFake{err: machineevents.ErrTooManyWaits}, http.StatusTooManyRequests, 1},
		"database down":       {"", inventoryEventsFake{err: errors.New("down")}, http.StatusServiceUnavailable, 1},
		"session ended":       {"", inventoryEventsFake{inactive: true}, http.StatusUnauthorized, 1},
	} {
		r := httptest.NewRequest(http.MethodGet, MachineListEventsPath+c.query, nil)
		r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "a"}, Session: auth.Session{ID: "s"}}))
		w := httptest.NewRecorder()
		machineListEvents(&c.fake, &c.fake).ServeHTTP(w, r)
		if w.Code != c.status || c.fake.waited != c.waited || c.status == http.StatusTooManyRequests && w.Header().Get("Retry-After") == "" {
			t.Errorf("%s = %d %s (waited %d)", name, w.Code, w.Body.String(), c.fake.waited)
		}
	}
	// API tokens are refused, and only the GET skips the request timeout.
	r := httptest.NewRequest(http.MethodGet, MachineListEventsPath, nil)
	r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "a"}, APIToken: &apitokens.Principal{TokenID: "t"}}))
	w := httptest.NewRecorder()
	fake := &inventoryEventsFake{}
	requireBrowserSession(nil, machineListEvents(fake, fake)).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || fake.waited != 0 {
		t.Errorf("api token = %d", w.Code)
	}
	if !isStreamingRoute(httptest.NewRequest(http.MethodGet, MachineListEventsPath, nil)) || isStreamingRoute(httptest.NewRequest(http.MethodPost, MachineListEventsPath, nil)) {
		t.Error("the request timeout applies to the wait, or not to a POST")
	}
}
