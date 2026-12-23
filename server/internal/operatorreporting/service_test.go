package operatorreporting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func TestSafeSentryDTOsAndPagination(t *testing.T) {
	raw := sentryEvent{EventID: "0123456789abcdef0123456789abcdef", Title: strings.Repeat("x", 600), Tags: []sentryTag{
		{Key: "support_reference", Value: "support_01234567-89ab-4def-8123-456789abcdef"},
		{Key: "component", Value: "paperboat-server"}, {Key: "code", Value: "private_token_sentinel"}, {Key: "request_body", Value: "secret"},
	}}
	event := raw.safe()
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if event.SupportReference == "" || strings.Contains(string(encoded), "secret") || strings.Contains(string(encoded), "private_token_sentinel") || strings.Contains(string(encoded), strings.Repeat("x", 100)) {
		t.Fatalf("unsafe event: %s", encoded)
	}
	link := `<https://tracker.example.test/api/0/issues/?cursor=0:0:1>; rel="previous"; results="false", <https://tracker.example.test/api/0/issues/?cursor=0:100:0>; rel="next"; results="true"`
	if got := nextCursor(link); got != "0:100:0" {
		t.Fatalf("cursor=%q", got)
	}
	cursor := localCursor{Reference: "support_01234567-89ab-4def-8123-456789abcdef", OwnerID: "owner_1"}
	if got, ok := decodeLocalCursor(encodeLocalCursor(cursor)); !ok || got != cursor {
		t.Fatalf("local cursor=%+v ok=%v", got, ok)
	}
	project := sentryProject{ID: "99", Slug: "paperboat"}
	if !(sentryIssue{Project: project}).inProject(project) || (sentryIssue{Project: sentryProject{ID: "100", Slug: "other"}}).inProject(project) {
		t.Fatal("issue project boundary failed")
	}
}

func TestClassifyDBPreservesUnavailableCause(t *testing.T) {
	cause := errors.New("database token must not be logged")
	classified := classifyDB(cause)
	if !errors.Is(classified, ErrUnavailable) || !errors.Is(classified, cause) {
		t.Fatalf("classified error lost cause: %v", classified)
	}
}

func TestExpectedReportingErrorRequiresPureCompleteCause(t *testing.T) {
	if !reportingErrorOnly(fmt.Errorf("provider: %w", ErrNotFound), ErrNotFound) {
		t.Fatal("pure wrapped provider outcome was not recognized")
	}
	if !reportingErrorOnly(errors.Join(ErrNotFound, ErrNotFound), ErrNotFound) {
		t.Fatal("repeated pure outcome was mistaken for an error cycle")
	}
	for name, err := range map[string]error{
		"joined I/O failure": errors.Join(ErrNotFound, syscall.EIO),
		"unknown sibling":    errors.Join(ErrForbidden, errors.New("unexpected failure")),
	} {
		t.Run(name, func(t *testing.T) {
			if reportingErrorOnly(err, ErrNotFound, ErrForbidden) {
				t.Fatal("mixed failure was treated as an expected provider outcome")
			}
		})
	}
	cycle := &reportingCycleError{}
	cycle.next = errors.Join(ErrForbidden, cycle)
	if reportingErrorOnly(cycle, ErrForbidden) {
		t.Fatal("cyclic failure was treated as an expected outcome")
	}
	var typedNil *reportingCycleError
	if reportingErrorOnly(typedNil, ErrForbidden) {
		t.Fatal("typed-nil failure was treated as an expected outcome")
	}

	cause := syscall.EIO
	classified := classifyDB(errors.Join(ErrForbidden, cause))
	if !errors.Is(classified, ErrUnavailable) || !errors.Is(classified, cause) || reportingErrorOnly(classified, ErrForbidden) {
		t.Fatalf("mixed authorization/database failure was not kept operational: %v", classified)
	}
	pureCancel := classifyDB(fmt.Errorf("provider request canceled: %w", context.Canceled))
	if !errors.Is(pureCancel, context.Canceled) || errors.Is(pureCancel, ErrUnavailable) {
		t.Fatalf("pure wrapped cancellation was not preserved: %v", pureCancel)
	}
}

type reportingCycleError struct{ next error }

func (*reportingCycleError) Error() string   { return "cycle" }
func (e *reportingCycleError) Unwrap() error { return e.next }

func TestPreAuthorizePreservesClosedPoolCause(t *testing.T) {
	store, err := db.Open(config.Database{Driver: "postgres", DSN: "postgres://user:pass@127.0.0.1:1/paperboat?sslmode=disable"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	service := &Service{store: store, baseURL: &url.URL{Scheme: "https", Host: "sentry.example.test"}}
	err = service.preAuthorize(t.Context(), auth.User{ID: "usr_test"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("pre-authorization error = %v, want unavailable", err)
	}
	if err == ErrUnavailable {
		t.Fatal("pre-authorization discarded the closed-pool cause")
	}
}

func TestHTTPClientIsBoundedAndDoesNotRedirect(t *testing.T) {
	var token string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"1"}`))
		case "/rate":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/redirect":
			http.Redirect(w, r, "https://example.invalid/", http.StatusFound)
		case "/large":
			_, _ = w.Write(make([]byte, maxResponseBytes+1))
		case "/server-error":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	s := &Service{baseURL: u, token: "top-secret", client: server.Client()}
	s.client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	var value map[string]any
	if _, err := s.get(t.Context(), "/ok", nil, &value); err != nil || value["id"] != "1" || token != "Bearer top-secret" {
		t.Fatalf("value=%v token=%q err=%v", value, token, err)
	}
	if _, err := s.get(t.Context(), "/rate", nil, &value); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("rate err=%v", err)
	}
	if _, err := s.get(t.Context(), "/redirect", nil, &value); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("redirect err=%v", err)
	}
	if _, err := s.get(t.Context(), "/large", nil, &value); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("large err=%v", err)
	}
	if _, err := s.get(t.Context(), "/server-error", nil, &value); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("provider failure err=%v", err)
	} else {
		var status interface{ DiagnosticStatus() int }
		if !errors.As(err, &status) || status.DiagnosticStatus() != http.StatusBadGateway {
			t.Fatalf("provider status cause was not retained: %v", err)
		}
	}
}

type errorRoundTripper struct{ err error }

func (r errorRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, r.err }

func TestSentryTransportFailureRetainsCause(t *testing.T) {
	cause := errors.New("transport details must not be discarded")
	s := &Service{
		baseURL: &url.URL{Scheme: "https", Host: "sentry.example.test"},
		token:   "top-secret",
		client:  &http.Client{Transport: errorRoundTripper{err: cause}},
	}
	_, err := s.get(t.Context(), "/api/0/issues/", nil, new(any))
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, cause) {
		t.Fatalf("transport cause was lost: %v", err)
	}
}

func TestProviderRequestCancellationRetainsIndependentTransportCause(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cause := syscall.EIO
	s := &Service{
		baseURL: &url.URL{Scheme: "https", Host: "sentry.example.test"},
		client:  &http.Client{Transport: cancelRoundTripper{cancel: cancel, err: cause}},
	}
	_, err := s.get(ctx, "/api/0/issues/", nil, new(any))
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
		t.Fatalf("cancellation masked transport cause: %v", err)
	}
}

type cancelRoundTripper struct {
	cancel context.CancelFunc
	err    error
}

func (r cancelRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	r.cancel()
	return nil, r.err
}

func TestProviderBodyCloseFailureRetainsCause(t *testing.T) {
	cause := syscall.EIO
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       closeErrorBody{Reader: strings.NewReader(`{"id":"safe"}`), closeErr: cause},
	}
	s := &Service{
		baseURL: &url.URL{Scheme: "https", Host: "sentry.example.test"},
		client:  &http.Client{Transport: responseRoundTripper{response: response}},
	}
	_, err := s.get(t.Context(), "/api/0/issues/", nil, new(map[string]string))
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, cause) {
		t.Fatalf("body close cause was lost: %v", err)
	}
}

type closeErrorBody struct {
	*strings.Reader
	closeErr error
}

func (b closeErrorBody) Close() error { return b.closeErr }

type responseRoundTripper struct{ response *http.Response }

func (r responseRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return r.response, nil
}

func TestNewRequiresStoreAndAnExplicitProviderOrigin(t *testing.T) {
	if _, err := New(nil, nil, Config{}); !errors.Is(err, ErrInvalid) { // store is always required
		t.Fatalf("nil store err=%v", err)
	}
}

func TestOperatorReportingDatabaseAndSentryReads(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	// Keep the pool open until the later fixture cleanup has removed its rows.
	t.Cleanup(func() { _ = store.Close() })
	if err = db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ReplaceAll(time.Now().UTC().Format("150405.000000000"), ".", "")
	actorID, ownerID := "usr_reporting_"+suffix, "usr_owner_"+suffix
	ownerID2 := ownerID + "z"
	ref, eventID, issueID := "support_01234567-89ab-4def-8123-456789abcdef", "0123456789abcdef0123456789abcdef", "42"
	_, err = store.Pool().Exec(t.Context(), `INSERT INTO operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@test','unused test login','active','support')`, actorID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Pool().Exec(t.Context(), `INSERT INTO users(id,workos_subject,primary_email,status,role) VALUES($1,$1,$1||'@test','active','user'),($2,$2,$2||'@test','active','user')`, ownerID, ownerID2)
	if err != nil {
		t.Fatal(err)
	}
	// The support_reference's two reports belong to two owners, each in its own group.
	for i, report := range []struct{ owner, event, reporting string }{{ownerID, eventID, "unconfirmed"}, {ownerID2, "", "disabled"}} {
		fingerprint := "fp-" + suffix
		if _, err = store.Pool().Exec(t.Context(), `INSERT INTO support_report_groups(owner_id,fingerprint,component,operation,stage,code,cause,error_type,http_status,outcome,source_file,source_function,source_line,severity,errno,first_seen,last_seen,occurrences,expires_at) VALUES($1,$2,'paperboat-server','http_other','serve','panic','none','none',0,'failed','main.go','serve',10,'error',0,now(),now(),1,now()+interval '1 hour')`, report.owner, fingerprint); err != nil {
			t.Fatal(err)
		}
		if _, err = store.Pool().Exec(t.Context(), `INSERT INTO support_report_occurrences(id,owner_id,support_reference,fingerprint,request_id,correlation_id,release,created_at,expires_at,sentry_event_id,reporting) VALUES($1,$2,$3,$4,'req','','dev',now(),now()+interval '1 hour',$5,$6)`, fmt.Sprintf("pb-report%d-%s", i, suffix), report.owner, ref, fingerprint, report.event, report.reporting); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM support_report_occurrences WHERE support_reference=$1`, ref); err != nil {
			t.Errorf("remove support reference fixture: %v", err)
		}
		if _, err := store.Pool().Exec(context.Background(), `DELETE FROM support_report_groups WHERE fingerprint=$1`, "fp-"+suffix); err != nil {
			t.Errorf("remove support group fixture: %v", err)
		}
		// Audit rows are append-only and retain their actors. The acceptance
		// runner owns and drops the isolated database; never bypass that policy.
	})

	revokeOnIssue := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/0/organizations/test-org/issues/":
			if r.URL.Query().Has("statsPeriod") || r.URL.Query().Has("collapse") {
				t.Error("issue query must omit empty periods, and collapse: it can take the count and the dates out of the answer")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if revokeOnIssue {
				_, _ = store.Pool().Exec(r.Context(), `UPDATE operator_accounts SET status='disabled' WHERE id=$1`, actorID)
			}
			if got := r.URL.Query()["project"]; len(got) != 2 || got[0] != "99" || got[1] != "100" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`[{"id":"42","shortId":"PB-1","title":"panic","status":"unresolved","count":"2","firstSeen":"2026-01-01T00:00:00Z","lastSeen":"2026-01-02T00:00:00Z","project":{"id":"99","slug":"test-project"}}]`))
		case "/api/0/projects/test-org/test-project/":
			_, _ = w.Write([]byte(`{"id":"99","slug":"test-project"}`))
		case "/api/0/projects/test-org/native/":
			_, _ = w.Write([]byte(`{"id":"100","slug":"native"}`))
		case "/api/0/projects/test-org/test-project/events/" + eventID + "/":
			_, _ = w.Write([]byte(`{"eventID":"` + eventID + `","groupID":"42","dateCreated":"2026-01-02T00:00:00Z","title":"panic","tags":[{"key":"support_reference","value":"` + ref + `"},{"key":"request_body","value":"must-not-return"}]}`))
		case "/api/0/organizations/test-org/issues/42/":
			_, _ = w.Write([]byte(`{"id":"42","title":"panic","status":"unresolved","count":"2","firstSeen":"2026-01-01T00:00:00Z","lastSeen":"2026-01-02T00:00:00Z","project":{"id":"99","slug":"test-project"},"latestEvent":{"request":{"data":"must-not-return"}}}`))
		case "/api/0/organizations/test-org/issues/42/events/":
			_, _ = w.Write([]byte(`[{"eventID":"` + eventID + `","dateCreated":"2026-01-02T00:00:00Z","title":"panic","tags":[{"key":"support_reference","value":"` + ref + `"}]}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	svc, err := New(store, nil, Config{BaseURL: server.URL, Organization: "test-org", Projects: []string{"test-project", "native"}, Token: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	svc.client = server.Client()
	svc.client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	actor := auth.User{ID: actorID, Role: auth.RoleAdmin}
	local, err := svc.ListLocalReferences(t.Context(), actor, "", 1)
	if err != nil || len(local.References) != 1 || local.References[0].Reference != ref || local.NextAfter == "" {
		t.Fatalf("local=%+v err=%v", local, err)
	}
	local2, err := svc.ListLocalReferences(t.Context(), actor, local.NextAfter, 1)
	if err != nil || len(local2.References) != 1 || local2.References[0].OwnerID != ownerID2 {
		t.Fatalf("local2=%+v err=%v", local2, err)
	}
	issues, err := svc.ListIssues(t.Context(), actor, "", 10)
	if err != nil || len(issues.Issues) != 1 || issues.Issues[0].ID != issueID {
		t.Fatalf("issues=%+v err=%v", issues, err)
	}
	detail, err := svc.GetIssue(t.Context(), actor, issueID, 1)
	if err != nil || len(detail.Events) != 1 || detail.Events[0].SupportReference != ref {
		t.Fatalf("detail=%+v err=%v", detail, err)
	}
	resolved, err := svc.ResolveReference(t.Context(), actor, ref, ownerID)
	if err != nil || resolved.Issue.ID != issueID || resolved.Event.SupportReference != ref {
		t.Fatalf("resolved=%+v err=%v", resolved, err)
	}
	b, _ := json.Marshal(resolved)
	if strings.Contains(string(b), "must-not-return") {
		t.Fatalf("unsafe response: %s", b)
	}
	var audits int
	if err = store.Pool().QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE actor_user_id=$1 AND event_type='operator_reporting.read'`, actorID).Scan(&audits); err != nil || audits != 5 {
		t.Fatalf("audits=%d err=%v", audits, err)
	}
	revokeOnIssue = true
	if _, err = svc.ListIssues(t.Context(), actor, "", 10); !errors.Is(err, ErrForbidden) {
		t.Fatalf("revoked between fetch and audit err=%v", err)
	}
	if err = store.Pool().QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE actor_user_id=$1 AND event_type='operator_reporting.read'`, actorID).Scan(&audits); err != nil || audits != 5 {
		t.Fatalf("revoked disclosure wrote audit: %d err=%v", audits, err)
	}
}
