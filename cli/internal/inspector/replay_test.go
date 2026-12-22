package inspector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func replayTestSetup(t *testing.T, policy ResourcePolicy, configured bool) (*Store, *Manager, string) {
	t.Helper()
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	if !configured {
		policy = testPolicy()
	}
	if err := store.SetPolicy("tunnel_01", policy); err != nil {
		t.Fatal(err)
	}
	pending, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("POST /api/items?session=secret HTTP/1.1\r\nHost: origin.example\r\nContent-Type: application/json\r\nAuthorization: Bearer secret\r\nContent-Length: 15\r\n\r\n{\"message\":\"hi\"}")
	record, err := store.Finish(pending, completeJSON("POST", "https://app.example.test/api/items?session=secret", []byte(`{"message":"hi"}`), []byte(`{"ok":true}`), raw, now))
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(store)
	if manager == nil {
		t.Fatal("nil manager")
	}
	return store, manager, record.ID
}

func replayTestRequest(id string, now time.Time) ReplayRequest {
	return ReplayRequest{
		PrincipalID:        "user_01",
		ResourceID:         "tunnel_01",
		CaptureID:          id,
		ResourceGeneration: 3,
		RouteGeneration:    3,
		TargetGeneration:   3,
		IdempotencyKey:     "replay_key_01",
		AuthorityReadAt:    now,
		ExpiresAt:          now.Add(time.Minute),
	}
}

func TestReplayPreservesBytesAndAudits(t *testing.T) {
	now := time.Now().UTC()
	store, manager, id := replayTestSetup(t, ResourcePolicy{}, false)
	var calls int32
	forward := func(ctx context.Context, method, requestURI string, header http.Header, body []byte) (int, http.Header, []byte, bool, error) {
		atomic.AddInt32(&calls, 1)
		if method != "POST" || requestURI != "/api/items?session=secret" {
			t.Errorf("replay target = %s %s", method, requestURI)
		}
		// Reserved credentials must be stripped; application auth is reused.
		if header.Get("X-Paperboat-Internal") != "" || header.Get("Content-Length") != "" {
			t.Errorf("framing/reserved headers leaked: %v", header)
		}
		if got := header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("application authorization lost: %q", got)
		}
		if string(body) != `{"message":"hi"}` {
			t.Errorf("body altered: %q", body)
		}
		return 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{"ok":true}`), false, nil
	}
	result, err := manager.Replay(context.Background(), replayTestRequest(id, now), forward)
	if err != nil {
		t.Fatal(err)
	}
	if result.Method != "POST" || result.ResponseStatus != 200 || result.CaptureID != id || result.OperationID == "" {
		t.Fatalf("result = %+v", result)
	}
	if result.SideEffects == "" || result.ReplayRecordID == "" {
		t.Fatalf("result must show side effects and separate response record: %+v", result)
	}
	// The stored replay record names the capture it replayed, so a viewer can
	// mark it without remembering which replays it started.
	store.mu.Lock()
	replayed, original := store.records[result.ReplayRecordID], store.records[id]
	store.mu.Unlock()
	if replayed == nil || replayed.ReplayOf != id || original.ReplayOf != "" {
		t.Fatalf("replay record = %+v, original ReplayOf = %q", replayed, original.ReplayOf)
	}
	if calls != 1 {
		t.Fatalf("origin calls = %d, want 1", calls)
	}
	audit := manager.Audit()
	if len(audit) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(audit))
	}
	entry := audit[0]
	if entry.Actor != "user_01" || entry.Action != "replay" || entry.CaptureID != id || entry.OperationID != result.OperationID || entry.Outcome != "succeeded" {
		t.Fatalf("audit = %+v", entry)
	}
}

func TestReplayIdempotencyPreventsSecondOriginRequest(t *testing.T) {
	now := time.Now().UTC()
	_, manager, id := replayTestSetup(t, ResourcePolicy{}, false)
	var calls int32
	forward := func(context.Context, string, string, http.Header, []byte) (int, http.Header, []byte, bool, error) {
		atomic.AddInt32(&calls, 1)
		return 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{"ok":true}`), false, nil
	}
	request := replayTestRequest(id, now)
	first, err := manager.Replay(context.Background(), request, forward)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Replay(context.Background(), request, forward)
	if err != nil || second.OperationID != first.OperationID || calls != 1 {
		t.Fatalf("duplicate = %+v err=%v calls=%d", second, err, calls)
	}
	conflict := request
	conflict.CaptureID = "other"
	if _, err := manager.Replay(context.Background(), conflict, forward); !errors.Is(err, ErrReplayConflict) {
		t.Fatalf("conflicting key must conflict, got %v", err)
	}
}

func TestReplayDeniesViewerStaleAndIncomplete(t *testing.T) {
	now := time.Now().UTC()
	store, manager, id := replayTestSetup(t, ResourcePolicy{}, false)
	forward := func(context.Context, string, string, http.Header, []byte) (int, http.Header, []byte, bool, error) {
		return 200, nil, nil, false, nil
	}
	// Stale generations and stale authority are honest typed failures.
	stale := replayTestRequest(id, now)
	stale.ResourceGeneration = 2
	if _, err := manager.Replay(context.Background(), stale, forward); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("stale generation = %v", err)
	}
	expired := replayTestRequest(id, now)
	expired.AuthorityReadAt = now.Add(-time.Minute)
	if _, err := manager.Replay(context.Background(), expired, forward); !errors.Is(err, ErrStaleAuthority) {
		t.Fatalf("stale authority = %v", err)
	}
	// Truncated captures are honestly ineligible, never silently replayed.
	policy := testPolicy()
	if err := store.SetPolicy("tunnel_02", policy); err != nil {
		t.Fatal(err)
	}
	pending, _ := store.TryBegin("tunnel_02")
	big := make([]byte, BodyMaxBytes+8)
	for i := range big {
		big[i] = 'a'
	}
	completed := completeJSON("POST", "https://app.example.test/x", big, []byte(`{"ok":true}`), []byte("POST /x HTTP/1.1\r\n\r\n{}"), now)
	completed.RequestTruncated = true
	completed.RawTruncated = true
	truncated, err := store.Finish(pending, completed)
	if err != nil {
		t.Fatal(err)
	}
	truncatedReq := replayTestRequest(truncated.ID, now)
	truncatedReq.ResourceID = "tunnel_02"
	if _, err := manager.Replay(context.Background(), truncatedReq, forward); !errors.Is(err, ErrReplayIneligible) {
		t.Fatalf("truncated replay = %v, want ineligible", err)
	}
	// Missing raw (body capture without raw opt-in) is ineligible.
	noRawPolicy := testPolicy()
	noRawPolicy.CaptureRaw = false
	if err := store.SetPolicy("tunnel_03", noRawPolicy); err != nil {
		t.Fatal(err)
	}
	pending, _ = store.TryBegin("tunnel_03")
	plain, err := store.Finish(pending, completeJSON("GET", "https://app.example.test/", nil, nil, nil, now))
	if err != nil {
		t.Fatal(err)
	}
	noRawReq := replayTestRequest(plain.ID, now)
	noRawReq.ResourceID = "tunnel_03"
	if _, err := manager.Replay(context.Background(), noRawReq, forward); !errors.Is(err, ErrReplayIneligible) {
		t.Fatalf("raw-missing replay = %v, want ineligible", err)
	}
}

func TestReplaySurfacesOriginRejectionWithoutResigning(t *testing.T) {
	now := time.Now().UTC()
	_, manager, id := replayTestSetup(t, ResourcePolicy{}, false)
	forward := func(context.Context, string, string, http.Header, []byte) (int, http.Header, []byte, bool, error) {
		return 401, http.Header{"Content-Type": {"text/plain"}}, []byte("expired signature"), false, nil
	}
	result, err := manager.Replay(context.Background(), replayTestRequest(id, now), forward)
	if err != nil || result.ResponseStatus != 401 {
		t.Fatalf("expired signature must surface as origin result: %+v err=%v", result, err)
	}
}

func TestReplayConcurrencyAndAuditBounds(t *testing.T) {
	now := time.Now().UTC()
	_, manager, id := replayTestSetup(t, ResourcePolicy{}, false)
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var concurrent int32
	var peak int32
	forward := func(ctx context.Context, _, _ string, _ http.Header, _ []byte) (int, http.Header, []byte, bool, error) {
		current := atomic.AddInt32(&concurrent, 1)
		for {
			observed := atomic.LoadInt32(&peak)
			if current <= observed || atomic.CompareAndSwapInt32(&peak, observed, current) {
				break
			}
		}
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		atomic.AddInt32(&concurrent, -1)
		return 200, nil, nil, false, nil
	}
	// Daemon allows 4 concurrent replays across resources; per-resource allows 1.
	firstErr := make(chan error, 1)
	go func() {
		request := replayTestRequest(id, now)
		_, err := manager.Replay(context.Background(), request, forward)
		firstErr <- err
	}()
	<-started
	second := replayTestRequest(id, now)
	second.IdempotencyKey = "replay_key_02"
	done := make(chan error, 1)
	go func() { _, err := manager.Replay(context.Background(), second, forward); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrTooManyReads) {
			t.Fatalf("second concurrent replay on same resource = %v, want too-many", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("per-resource concurrency was not enforced")
	}
	close(release)
	if err := <-firstErr; err != nil {
		t.Fatal(err)
	}
}

func TestAdmittedReplayOutlivesCredentialAndHonorsRevocation(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "revoked"}[revoke], func(t *testing.T) {
			_, manager, id := replayTestSetup(t, ResourcePolicy{}, false)
			request := replayTestRequest(id, time.Now())
			request.ExpiresAt = time.Now().Add(50 * time.Millisecond)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered := make(chan struct{})
			var cut atomic.Bool
			release := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, err := manager.Replay(ctx, request, func(work context.Context, _ string, _ string, _ http.Header, _ []byte) (int, http.Header, []byte, bool, error) {
					close(entered)
					select {
					case <-work.Done():
						cut.Store(true)
						return 0, nil, nil, false, work.Err()
					case <-release:
						return 200, http.Header{"Content-Type": {"application/json"}}, []byte(`{}`), false, nil
					}
				})
				done <- err
			}()
			<-entered
			select {
			case err := <-done:
				t.Fatal("credential expiry ended admitted replay", err)
			case <-time.After(time.Until(request.ExpiresAt) + 30*time.Millisecond):
			}
			if revoke {
				cancel()
			} else {
				close(release)
			}
			select {
			case err := <-done:
				if revoke && (!cut.Load() || !errors.Is(err, ErrAmbiguousReplay)) || !revoke && err != nil {
					t.Fatal("unexpected replay outcome", err)
				}
			case <-time.After(time.Second):
				t.Fatal("replay ignored completion or revocation")
			}
		})
	}
}

// An edited replay sends the changed request to the same service, keeps what the edit left out, and is itself stored
// with what was sent, so it can be changed again.
func TestEditedReplay(t *testing.T) {
	now := time.Now().UTC()
	store, manager, id := replayTestSetup(t, ResourcePolicy{}, false)
	type sent struct {
		method, uri, body string
		header            http.Header
	}
	var last sent
	forward := func(_ context.Context, method, uri string, header http.Header, body []byte) (int, http.Header, []byte, bool, error) {
		last = sent{method, uri, string(body), header.Clone()}
		return 200, nil, []byte("ok"), false, nil
	}
	body := []byte(`{"message":"changed"}`)
	req := replayTestRequest(id, now)
	req.PathPrefix = "/api"
	req.Edit = &ReplayEdit{Method: "put", Path: "/api/items/7?x=1", Headers: map[string][]string{"X-Test": {"a", "b"}, "Authorization": nil}, Body: &body}
	result, err := manager.Replay(context.Background(), req, forward)
	if err != nil {
		t.Fatal(err)
	}
	if last.method != "PUT" || last.uri != "/api/items/7?x=1" || last.body != string(body) || len(last.header["X-Test"]) != 2 || last.header.Get("Authorization") != "" || last.header.Get("Content-Type") != "application/json" || last.header.Get("Host") != "origin.example" {
		t.Fatalf("sent %+v", last)
	}
	stored, err := store.Get(context.Background(), testCredential("tunnel_01", "user_01", ActionInspect, now), result.ReplayRecordID)
	if err != nil || stored.Method != "PUT" || stored.URL != "https://app.example.test/api/items/7?x=1" || string(stored.RequestBody) != string(body) || stored.ReplayIneligible != "" || stored.ReplayOf != id {
		t.Fatalf("stored %+v, %v", stored, err)
	}
	again := replayTestRequest(result.ReplayRecordID, now)
	again.IdempotencyKey = "again"
	if _, err := manager.Replay(context.Background(), again, forward); err != nil || last.uri != "/api/items/7?x=1" || last.body != string(body) {
		t.Fatalf("replaying the edited replay sent %+v, %v", last, err)
	}
	// The same key with another edit is another request.
	req.Edit = &ReplayEdit{Method: "POST"}
	if _, err := manager.Replay(context.Background(), req, forward); !errors.Is(err, ErrReplayConflict) {
		t.Fatalf("same key, other edit = %v", err)
	}
}

func TestEditedReplayStaysOnItsRouteAndKeepsTheEdgeHeaders(t *testing.T) {
	now := time.Now().UTC()
	_, manager, id := replayTestSetup(t, ResourcePolicy{}, false)
	forward := func(context.Context, string, string, http.Header, []byte) (int, http.Header, []byte, bool, error) {
		t.Error("a refused edit reached the service")
		return 200, nil, nil, false, nil
	}
	for reason, edits := range map[string][]ReplayEdit{
		"edit_path_outside": {{Path: "/admin"}, {Path: "/apix"}, {Path: "/api/../admin"}, {Path: "/api/%2e%2e/admin"}, {Path: `/api/..%5cadmin`}},
		"edit_path":         {{Path: "admin"}, {Path: "//elsewhere.example/x"}, {Path: "https://elsewhere.example/"}, {Path: "/a b\r\nX: y"}},
		"edit_header": {
			{Headers: map[string][]string{"Host": {"elsewhere.example"}}}, {Headers: map[string][]string{"X-Forwarded-For": {"1.2.3.4"}}},
			{Headers: map[string][]string{"Paperboat-Visitor-Assertion": {"x"}}}, {Headers: map[string][]string{"X-A": {"a\r\nB: c"}}}, {Headers: map[string][]string{"Bad Name": {"x"}}},
		},
		"unsupported": {{Method: "CONNECT"}, {Headers: map[string][]string{}, Method: "TRACE"}},
	} {
		for i, edit := range edits {
			req := replayTestRequest(id, now)
			req.IdempotencyKey = fmt.Sprintf("%s-%d", reason, i)
			req.PathPrefix = "/api"
			req.Edit = &edit
			var refused *IneligibleError
			if _, err := manager.Replay(context.Background(), req, forward); !errors.As(err, &refused) || refused.Reason != reason {
				t.Errorf("%+v = %v, want %s", edit, err, reason)
			}
		}
	}
}
