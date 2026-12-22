package inspector

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func testCredential(resourceID, principal string, action Action, now time.Time) Credential {
	return Credential{
		PrincipalID:        principal,
		Action:             action,
		ResourceID:         resourceID,
		ResourceGeneration: 3,
		RouteGeneration:    3,
		TargetGeneration:   3,
		AuthorityReadAt:    now,
		ExpiresAt:          now.Add(time.Minute),
	}
}

func testPolicy() ResourcePolicy {
	return ResourcePolicy{
		Enabled:             true,
		CaptureRequestBody:  true,
		CaptureResponseBody: true,
		CaptureRaw:          true,
		ResourceGeneration:  3,
		RouteGeneration:     3,
		TargetGeneration:    3,
	}
}

func completeJSON(method, rawURL string, requestBody, responseBody []byte, raw []byte, now time.Time) CompletedCapture {
	requestHeaders := http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer secret"}, "X-Paperboat-Internal": {"internal"}}
	responseHeaders := http.Header{"Content-Type": {"application/json"}, "Set-Cookie": {"session=secret"}}
	return CompletedCapture{
		Method:             method,
		RawURL:             rawURL,
		RequestHeaders:     requestHeaders,
		ResponseHeaders:    responseHeaders,
		RequestBody:        requestBody,
		ResponseBody:       responseBody,
		ResponseStatus:     200,
		ResourceGeneration: 3,
		RouteGeneration:    3,
		TargetGeneration:   3,
		StartedAt:          now,
		FinishedAt:         now.Add(20 * time.Millisecond),
		RawRequest:         raw,
	}
}

func TestDisabledByDefault(t *testing.T) {
	store := NewStore()
	if _, err := store.TryBegin("tunnel_01"); err != ErrDisabled {
		t.Fatalf("expected ErrDisabled, got %v", err)
	}
}

// Captures keep requests as sent, like ngrok: headers, query and body in full.
func TestCaptureKeepsHeadersQueryAndBodyAsSent(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	pending, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	requestBody := []byte(`{"message":"hello","password":"hunter2","nested":{"api_key":"abc"}}`)
	responseBody := []byte(`{"ok":true,"token":"zzz"}`)
	record, err := store.Finish(pending, completeJSON("POST", "https://app.example.test/api/items?session=secret&next=/x", requestBody, responseBody, []byte("POST /api/items HTTP/1.1\r\n\r\n{}"), now))
	if err != nil {
		t.Fatal(err)
	}
	// Headers are stored in full for people allowed to inspect.
	if got := record.RequestHeaders.Get("Authorization"); got != "Bearer secret" {
		t.Fatalf("authorization = %q, want it in full", got)
	}
	if got := record.RequestHeaders.Get("X-Paperboat-Internal"); got != "internal" {
		t.Fatalf("x-paperboat-internal = %q, want it in full", got)
	}
	if got := record.ResponseHeaders.Get("Set-Cookie"); got != "session=secret" {
		t.Fatalf("set-cookie = %q, want it in full", got)
	}
	if got := record.RequestHeaders.Get("Content-Type"); got != "application/json" {
		t.Fatalf("content-type lost: %q", got)
	}
	if want := "https://app.example.test/api/items?session=secret&next=/x"; record.URL != want {
		t.Fatalf("url = %q, want %q", record.URL, want)
	}
	if string(record.RequestBody) != string(requestBody) {
		t.Fatalf("request body = %s, want it as sent", record.RequestBody)
	}
	if string(record.ResponseBody) != string(responseBody) {
		t.Fatalf("response body = %s, want it as sent", record.ResponseBody)
	}
	if record.RequestBodyState != StateComplete || record.ResponseBodyState != StateComplete {
		t.Fatalf("body states = %q/%q", record.RequestBodyState, record.ResponseBodyState)
	}
}

func TestBodyOptInShowsTruncationAndDrop(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	policy := testPolicy()
	policy.CaptureRequestBody = false
	if err := store.SetPolicy("tunnel_01", policy); err != nil {
		t.Fatal(err)
	}
	pending, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	record, err := store.Finish(pending, completeJSON("POST", "https://app.example.test/x", []byte(`{"a":1}`), []byte(`{"ok":true}`), nil, now))
	if err != nil {
		t.Fatal(err)
	}
	if record.RequestBodyState != StateDropped || len(record.RequestBody) != 0 {
		t.Fatalf("disabled request body must drop without bytes: %+v", record.RequestBodyState)
	}
	if record.ResponseBodyState != StateComplete {
		t.Fatalf("enabled response body must complete: %+v", record.ResponseBodyState)
	}

	// Truncated bodies keep an explicit truncated state instead of being
	// presented as complete.
	big := make([]byte, BodyMaxBytes+16)
	for i := range big {
		big[i] = 'a'
	}
	withRequestBody := testPolicy()
	withRequestBody.CaptureRequestBody = true
	withRequestBody.CaptureResponseBody = true
	if err := store.SetPolicy("tunnel_01", withRequestBody); err != nil {
		t.Fatal(err)
	}
	pending, err = store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	completed := completeJSON("POST", "https://app.example.test/x", big, []byte(`{"ok":true}`), nil, now)
	completed.RequestTruncated = true
	record, err = store.Finish(pending, completed)
	if err != nil {
		t.Fatal(err)
	}
	if record.RequestBodyState != StateTruncated {
		t.Fatalf("over-limit body must be truncated: %+v", record.RequestBodyState)
	}
	if record.State != StateTruncated {
		t.Fatalf("record state must reflect truncation: %+v", record.State)
	}

	// Binary bodies are kept as sent.
	pending, err = store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	completed = completeJSON("POST", "https://app.example.test/x", []byte{0, 1, 2, 3}, []byte(`{"ok":true}`), nil, now)
	record, err = store.Finish(pending, completed)
	if err != nil {
		t.Fatal(err)
	}
	if record.RequestBodyState != StateComplete || !bytes.Equal(record.RequestBody, []byte{0, 1, 2, 3}) {
		t.Fatalf("binary body must be kept as sent: %+v %v", record.RequestBodyState, record.RequestBody)
	}
}

func TestViewerLacksInspectionAccess(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	pending, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Finish(pending, completeJSON("GET", "https://app.example.test/", nil, nil, []byte("GET / HTTP/1.1\r\n\r\n"), now)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	viewer := testCredential("tunnel_01", "user_01", Action("view"), now) // any action but inspect/replay is forbidden
	if _, err := store.List(ctx, viewer, "", 10); err != ErrForbidden {
		t.Fatalf("viewer list must be forbidden, got %v", err)
	}
	if _, err := store.Get(ctx, viewer, "anything"); err != ErrForbidden {
		t.Fatalf("viewer get must be forbidden, got %v", err)
	}
	inspector := testCredential("tunnel_01", "user_01", ActionInspect, now)
	page, err := store.List(ctx, inspector, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 {
		t.Fatalf("inspect must list 1 record, got %d", len(page.Records))
	}
	if !page.Enabled || !page.Bodies || !page.Raw {
		t.Fatalf("the page must report the capture state: %+v", page)
	}
}

func TestStaleGenerationAndAuthorityDenied(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	pending, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	record, err := store.Finish(pending, completeJSON("GET", "https://app.example.test/", nil, nil, nil, now))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stale := testCredential("tunnel_01", "user_01", ActionInspect, now)
	stale.ResourceGeneration = 2
	if _, err := store.Get(ctx, stale, record.ID); err != ErrStaleGeneration {
		t.Fatalf("stale generation must be denied, got %v", err)
	}
	// The route was changed after capture was switched on: its viewer still reads the page, without the older captures.
	newer := testCredential("tunnel_01", "user_01", ActionInspect, now)
	newer.ResourceGeneration, newer.RouteGeneration, newer.TargetGeneration = 4, 4, 4
	if page, err := store.List(ctx, newer, "", 10); err != nil || len(page.Records) != 0 || !page.Enabled {
		t.Fatalf("after a route change: %+v, %v", page, err)
	}
	expiredAuthority := testCredential("tunnel_01", "user_01", ActionInspect, now)
	expiredAuthority.AuthorityReadAt = now.Add(-time.Minute)
	if _, err := store.List(ctx, expiredAuthority, "", 10); err != ErrStaleAuthority {
		t.Fatalf("stale authority must be denied, got %v", err)
	}
}

func TestRetentionExpiryAndRevokePurge(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	current := now
	store.now = func() time.Time { return current }
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	pending, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	record, err := store.Finish(pending, completeJSON("GET", "https://app.example.test/", nil, nil, []byte("GET / HTTP/1.1\r\n\r\n"), now))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// A record stays replayable for as long as it can be read.
	current = now.Add(Retention - time.Minute)
	credential := testCredential("tunnel_01", "user_01", ActionInspect, current)
	if got, err := store.Get(ctx, credential, record.ID); err != nil || got.ReplayIneligible != "" {
		t.Fatalf("before retention ends: %+v, %v", got.ReplayIneligible, err)
	}
	// Full retention expiry purges the record.
	current = now.Add(Retention + time.Minute)
	credential.AuthorityReadAt = current
	credential.ExpiresAt = current.Add(time.Minute)
	if _, err := store.Get(ctx, credential, record.ID); err != ErrNotFound {
		t.Fatalf("expired record must be purged, got %v", err)
	}

	// Revocation purges immediately and denies retrieval.
	current = now
	store.now = func() time.Time { return current }
	pending, err = store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	record, err = store.Finish(pending, completeJSON("GET", "https://app.example.test/", nil, nil, nil, now))
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Revoke("tunnel_01")
	credential = testCredential("tunnel_01", "user_01", ActionInspect, current)
	if _, err := store.Get(ctx, credential, record.ID); err == nil {
		t.Fatal("revoked resource must deny retrieval")
	}
}

func TestPerResourceBudgetIsolation(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPolicy("tunnel_02", testPolicy()); err != nil {
		t.Fatal(err)
	}
	// Fill tunnel_01 to its record bound; tunnel_02 must stay usable.
	inserted := 0
	for i := 0; i < ResourceMaxRecords+10; i++ {
		pending, err := store.TryBegin("tunnel_01")
		if err != nil {
			break
		}
		completed := completeJSON("GET", "https://app.example.test/", nil, nil, nil, now.Add(time.Duration(i)*time.Millisecond))
		if _, err := store.Finish(pending, completed); err != nil {
			break
		}
		inserted++
	}
	if inserted != ResourceMaxRecords+10 {
		t.Fatalf("completed ring froze instead of evicting: inserted %d", inserted)
	}
	pending, err := store.TryBegin("tunnel_02")
	if err != nil {
		t.Fatalf("second resource must stay usable: %v", err)
	}
	store.Abandon(pending)
	stats := store.Stats()
	if stats.DaemonRecords != ResourceMaxRecords {
		t.Fatalf("daemon records = %d", stats.DaemonRecords)
	}
}

func TestLongURLIsTruncatedOnARuneBoundary(t *testing.T) {
	long := "https://example.test/path?q=" + strings.Repeat("é", URLMaxBytes)
	got, truncated := SanitizeURL(long)
	if !truncated || len(got) > URLMaxBytes || !utf8.ValidString(got) || !strings.HasPrefix(long, got) {
		t.Fatalf("url = %d bytes, truncated=%v, valid=%v", len(got), truncated, utf8.ValidString(got))
	}
	if got, truncated := SanitizeURL("https://example.test/" + strings.Repeat("path/", URLInputMaxBytes)); got != truncatedURL || !truncated {
		t.Fatalf("oversized URL = %q, %v", got, truncated)
	}
}

// X-43: bodies are kept as sent: text, binary and non-UTF-8 bytes alike; gzip is decoded; streams stay unsupported.
func TestBodiesAreStoredAsSentAndGzipIsDecoded(t *testing.T) {
	gz := func(data []byte) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		w.Write(data)
		w.Close()
		return buf.Bytes()
	}
	gzipHeader := http.Header{"Content-Encoding": {"gzip"}}
	if body, state := sanitizeBody([]byte("a=1&password=x"), nil, false, false, true); string(body) != "a=1&password=x" || state != StateComplete {
		t.Fatalf("form body = %q %q", body, state)
	}
	png := []byte{0x89, 'P', 'N', 'G', 0, 0xff}
	if body, state := sanitizeBody(png, nil, false, false, true); !bytes.Equal(body, png) || state != StateComplete {
		t.Fatalf("binary body = %q %q", body, state)
	}
	latin := []byte("caf\xe9")
	if body, state := sanitizeBody(latin, nil, false, false, true); !bytes.Equal(body, latin) || state != StateComplete || TextBody(body) {
		t.Fatalf("iso-8859-1 body = %q %q", body, state)
	}
	if body, state := sanitizeBody(gz([]byte(`{"a":1}`)), gzipHeader, false, false, true); string(body) != `{"a":1}` || state != StateComplete {
		t.Fatalf("gzip body = %q %q", body, state)
	}
	if body, state := sanitizeBody([]byte(`{"a":1}`), gzipHeader, false, false, true); string(body) != `{"a":1}` || state != StateComplete {
		t.Fatalf("already decoded body under a gzip header = %q %q", body, state)
	}
	bomb := gz(bytes.Repeat([]byte("a"), 4*BodyMaxBytes))
	if body, state := sanitizeBody(bomb, gzipHeader, false, false, true); len(body) != BodyMaxBytes || state != StateTruncated {
		t.Fatalf("gzip bomb = %d bytes %q", len(body), state)
	}
	if body, state := sanitizeBody(png, nil, false, true, true); body != nil || state != StateUnsupported {
		t.Fatalf("stream = %q %q", body, state)
	}
	long := []byte(strings.Repeat("é", BodyMaxBytes))
	body, state := sanitizeBody(long[:BodyMaxBytes], nil, true, false, true)
	if state != StateTruncated || !utf8.Valid(body) || len(body) == 0 || len(body) > BodyMaxBytes {
		t.Fatalf("truncated body = %d bytes %q", len(body), state)
	}
}

func TestPendingTapsHonorPolicyAndRawBound(t *testing.T) {
	store := NewStore()
	policy := testPolicy()
	policy.CaptureRequestBody = false
	if err := store.SetPolicy("tunnel_01", policy); err != nil {
		t.Fatal(err)
	}
	pending, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	requestTap := pending.RequestBodyTap()
	_, _ = requestTap.Write([]byte("must-not-retain"))
	if got := requestTap.Bytes(); len(got) != 0 {
		t.Fatalf("disabled request tap retained %q", got)
	}
	prefix := []byte("POST / HTTP/1.1\r\nHost: example.test\r\n\r\n")
	rawTap := pending.RawRequestTap(prefix)
	_, _ = rawTap.Write(make([]byte, RawMaxBytes))
	raw, truncated := rawTap.Take()
	if !truncated || len(raw) != RawMaxBytes || !strings.HasPrefix(string(raw), string(prefix)) {
		t.Fatalf("raw tap len/truncated/prefix = %d/%v/%v", len(raw), truncated, strings.HasPrefix(string(raw), string(prefix)))
	}
	if cap(raw) > RawMaxBytes {
		t.Fatalf("raw tap capacity exceeded bound: %d", cap(raw))
	}
	_, _ = rawTap.Write([]byte("late"))
	if len(rawTap.Bytes()) != 0 {
		t.Fatal("taken tap accepted late bytes")
	}
	store.Abandon(pending)
}

func TestInflightExpiryAndLateFinishAreFenced(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	policy := testPolicy()
	if err := store.SetPolicy("tunnel_01", policy); err != nil {
		t.Fatal(err)
	}
	old, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	tap := old.RawRequestTap([]byte("GET / HTTP/1.1\r\n\r\n"))
	if store.Stats().DaemonRecords != 1 || store.Stats().DaemonBytes == 0 {
		t.Fatal("active reservation not accounted")
	}
	now = now.Add(PendingRetention)
	if store.Stats().DaemonRecords != 0 {
		t.Fatal("expired active reservation retained")
	}
	if len(tap.Bytes()) != 0 {
		t.Fatal("expired active buffer retained")
	}
	_ = store.Revoke("tunnel_01")
	policy.Revoked = false
	if err := store.SetPolicy("tunnel_01", policy); err != nil {
		t.Fatal(err)
	}
	fresh, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Finish(old, completeJSON("GET", "https://example.test", nil, nil, nil, now)); err != ErrDisabled {
		t.Fatalf("late finish = %v", err)
	}
	if store.Stats().DaemonRecords != 1 {
		t.Fatal("late finish released fresh reservation")
	}
	store.Abandon(fresh)
}

func TestRunExpiresIdlePendingAtDeadlineAndPurgesOnCancel(t *testing.T) {
	store := NewStore()
	policy := testPolicy()
	policy.CaptureRaw = false
	if err := store.SetPolicy("tunnel_01", policy); err != nil {
		t.Fatal(err)
	}
	pending, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	pending.StartedAt = time.Now().UTC().Add(-PendingRetention + 30*time.Millisecond)
	tap := pending.RequestBodyTap()
	_, _ = tap.Write([]byte("retained"))
	store.mu.Lock()
	store.expiresLocked(pending.StartedAt.Add(PendingRetention))
	store.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		store.Run(ctx)
		close(done)
	}()
	time.Sleep(80 * time.Millisecond)
	store.mu.Lock()
	_, retained := store.pending[pending.ID]
	store.mu.Unlock()
	if retained || len(tap.Bytes()) != 0 {
		t.Fatal("idle deadline did not release pending capture")
	}

	fresh, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	freshTap := fresh.RequestBodyTap()
	_, _ = freshTap.Write([]byte("purge-me"))
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop")
	}
	if len(freshTap.Bytes()) != 0 {
		t.Fatal("shutdown retained active buffer")
	}
	if stats := store.Stats(); stats.DaemonRecords != 0 || stats.DaemonBytes != 0 {
		t.Fatalf("shutdown retained state: %+v", stats)
	}
}

func TestPolicyAndUsageChurnRemainBounded(t *testing.T) {
	store := NewStore()
	policy := testPolicy()
	for i := 0; i < DaemonMaxRecords; i++ {
		id := fmt.Sprintf("tunnel_%04d", i)
		if err := store.SetPolicy(id, policy); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetPolicy("tunnel_overflow", policy); err != ErrDropped {
		t.Fatalf("policy overflow = %v", err)
	}
	_ = store.Revoke("tunnel_0000")
	if err := store.SetPolicy("tunnel_replacement", policy); err != nil {
		t.Fatal(err)
	}
	if len(store.policies) != DaemonMaxRecords {
		t.Fatalf("policy entries = %d", len(store.policies))
	}
}

// A resource with no policy (capture never enabled, or purged) is "not enabled", not a stale credential.
func TestRetrievalWithoutAPolicyReportsCaptureNotEnabled(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	credential := testCredential("tunnel_01", "user_01", ActionInspect, now)
	if _, err := store.List(context.Background(), credential, "", 10); err != ErrDisabled {
		t.Fatalf("never enabled: %v", err)
	}
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	_ = store.Revoke("tunnel_01")
	if _, err := store.List(context.Background(), credential, "", 10); err != ErrDisabled {
		t.Fatalf("after purge: %v", err)
	}
}

// A request that started first but finished after a later one is still listed after the cursor
// a reader holds: pages follow the order records were stored, not their start time.
func TestListCursorKeepsARecordThatFinishedLate(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	slow, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	fast, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Finish(fast, completeJSON("GET", "https://app.example.test/fast", nil, nil, nil, now.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	credential := testCredential("tunnel_01", "user_01", ActionInspect, now)
	first, err := store.List(context.Background(), credential, "", 10)
	if err != nil || len(first.Records) != 1 {
		t.Fatalf("first page = %+v err=%v", first.Records, err)
	}
	if _, err := store.Finish(slow, completeJSON("GET", "https://app.example.test/slow", nil, nil, nil, now)); err != nil {
		t.Fatal(err)
	}
	next, err := store.List(context.Background(), credential, first.Records[0].ID, 10)
	if err != nil || len(next.Records) != 1 || next.Records[0].URL != "https://app.example.test/slow" {
		t.Fatalf("page after cursor = %+v err=%v, want the late /slow record", next.Records, err)
	}
}

// A page that loads many files at once is captured whole and keeps the history before it: a running request holds
// only the bytes it has read, and the ones past the in-flight limit are counted, never silently missing.
func TestBurstKeepsHistoryAndCountsWhatItMissed(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	finish := func(p *Pending) {
		t.Helper()
		if _, err := store.Finish(p, completeJSON("GET", "https://app.example.test/", nil, nil, nil, now)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.TryBegin("tunnel_01")
	if err != nil {
		t.Fatal(err)
	}
	finish(first)
	var burst []*Pending
	for range WorkQueueResourceMax {
		p, err := store.TryBegin("tunnel_01")
		if err != nil {
			t.Fatal(err)
		}
		p.Describe("GET", "https://app.example.test/asset.js")
		burst = append(burst, p)
	}
	if _, err := store.TryBegin("tunnel_01"); err != ErrDropped {
		t.Fatalf("past the limit = %v", err)
	}
	credential := testCredential("tunnel_01", "user_01", ActionInspect, now)
	page, err := store.List(context.Background(), credential, "", 10)
	if err != nil || len(page.Records) != 1 || len(page.Open) != WorkQueueResourceMax || page.Missed != 1 || page.Open[0].URL != "https://app.example.test/asset.js" {
		t.Fatalf("during the burst: records=%d open=%d missed=%d err=%v", len(page.Records), len(page.Open), page.Missed, err)
	}
	for _, p := range burst {
		finish(p)
	}
	if page, _ = store.List(context.Background(), credential, "", 100); len(page.Records) != WorkQueueResourceMax+1 || len(page.Open) != 0 {
		t.Fatalf("after the burst: records=%d open=%d", len(page.Records), len(page.Open))
	}
}

// The buffers of running requests stay inside one budget; a tap that finds it full keeps what it has and says so.
func TestInflightBytesStayInsideTheirBudget(t *testing.T) {
	store := NewStore()
	policy := testPolicy()
	var pendings []*Pending
	truncated := 0
	for i := range WorkQueueDaemonMax {
		id := fmt.Sprintf("tunnel_%d", i%8)
		if i < 8 {
			if err := store.SetPolicy(id, policy); err != nil {
				t.Fatal(err)
			}
		}
		p, err := store.TryBegin(id)
		if err != nil {
			t.Fatal(err)
		}
		pendings = append(pendings, p)
		tap := p.RawRequestTap(nil)
		_, _ = tap.Write(make([]byte, RawMaxBytes))
		if tap.truncated {
			truncated++
		}
		if tap.Total() != RawMaxBytes {
			t.Fatalf("total = %d", tap.Total())
		}
		if held := store.Stats().DaemonBytes; held > InflightMaxBytes {
			t.Fatalf("in-flight bytes = %d", held)
		}
	}
	if truncated == 0 {
		t.Fatal("the budget never filled")
	}
	for _, p := range pendings {
		store.Abandon(p)
	}
	if held := store.Stats().DaemonBytes; held != 0 {
		t.Fatalf("released captures still hold %d bytes", held)
	}
}

func TestDeflateAndZstdBodiesAreDecoded(t *testing.T) {
	want := []byte(`{"a":1}`)
	var deflated bytes.Buffer
	w := zlib.NewWriter(&deflated)
	_, _ = w.Write(want)
	_ = w.Close()
	encoder, _ := zstd.NewWriter(nil)
	for encoding, body := range map[string][]byte{"deflate": deflated.Bytes(), "zstd": encoder.EncodeAll(want, nil)} {
		if got, state := sanitizeBody(body, http.Header{"Content-Encoding": {encoding}}, false, false, true); !bytes.Equal(got, want) || state != StateComplete {
			t.Fatalf("%s = %q %q", encoding, got, state)
		}
	}
}

func TestBrotliBodiesAreDecodedWithinTheBodyLimit(t *testing.T) {
	pack := func(body []byte) []byte {
		var packed bytes.Buffer
		w := brotli.NewWriter(&packed)
		_, _ = w.Write(body)
		_ = w.Close()
		return packed.Bytes()
	}
	header := http.Header{"Content-Encoding": {"br"}}
	want := []byte(strings.Repeat(`{"a":1,"b":"two"}`, 100))
	if got, state := sanitizeBody(pack(want), header, false, false, true); !bytes.Equal(got, want) || state != StateComplete {
		t.Fatalf("decoded %d bytes, %q", len(got), state)
	}
	// 64 MiB in a few bytes: decoding stops at the limit.
	bomb := pack(make([]byte, 64<<20))
	if got, state := sanitizeBody(bomb, header, false, false, true); len(bomb) > 4096 || len(got) != BodyMaxBytes || state != StateTruncated {
		t.Fatalf("%d packed bytes became %d, %q", len(bomb), len(got), state)
	}
	// A body cut on the way still shows its start.
	noise := make([]byte, 40<<10)
	for i := range noise {
		noise[i] = 'a' + byte((i*i>>3^i)%23)
	}
	packed := pack(noise)
	if got, state := sanitizeBody(packed[:len(packed)*3/4], header, true, false, true); len(got) == 0 || !bytes.HasPrefix(noise, got) || state != StateTruncated {
		t.Fatalf("cut body gave %d bytes, %q", len(got), state)
	}
	// Bytes that are not Brotli stay as sent.
	for _, plain := range []string{`{"ok":true}`, "plain text", "\x00\x01\x02"} {
		if got, _ := sanitizeBody([]byte(plain), header, false, false, true); string(got) != plain {
			t.Fatalf("%q became %q", plain, got)
		}
	}
}

func TestListLeavesOutSmallerBodies(t *testing.T) {
	now := time.Now().UTC()
	store := NewStore()
	store.now = func() time.Time { return now }
	if err := store.SetPolicy("tunnel_01", testPolicy()); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, size := range []int64{10, 5000, 20, 7000, 9000} {
		pending, err := store.TryBegin("tunnel_01")
		if err != nil {
			t.Fatal(err)
		}
		completed := completeJSON("GET", "http://a/", nil, nil, nil, now)
		completed.ResponseBytes, completed.RequestBytes = size, size/10
		record, err := store.Finish(pending, completed)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, record.ID)
	}
	credential := testCredential("tunnel_01", "user_01", ActionInspect, now)
	page, err := store.ListFrom(context.Background(), credential, ids[0], 2, MinSizes{Response: 5000})
	if err != nil || len(page.Records) != 2 || page.Records[0].ID != ids[1] || page.Records[1].ID != ids[3] || page.NextCursor != ids[3] {
		t.Fatalf("page = %+v, %v", page, err)
	}
	page, err = store.ListFrom(context.Background(), credential, page.NextCursor, 2, MinSizes{Request: 700})
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != ids[4] || page.NextCursor != "" {
		t.Fatalf("second page = %+v, %v", page, err)
	}
}
