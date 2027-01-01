package supportreport

import (
	"context"
	"net/http"
	"testing"
)

// An edge error page's reference is stored as given, so the lookup that finds any support reference finds it.
func TestRecordReferencedStoresTheRefusalUnderTheGivenReference(t *testing.T) {
	store := &memoryStore{}
	s, err := New(store, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reference := NewReference()
	s.RecordReferenced(context.Background(), reference, "http_edge", "edge_error_page", 503)
	s.process(context.Background(), <-s.queue)
	if len(store.records) != 1 {
		t.Fatalf("stored %d records", len(store.records))
	}
	got := store.records[0]
	if got.Reference != reference || got.Operation != "http_edge" || got.Code != "edge_error_page" || got.HTTPStatus != 503 || got.Outcome != "rejected" {
		t.Fatalf("record = %+v", got)
	}
}

func TestRecordReferencedIgnoresAReferenceThatIsNotOne(t *testing.T) {
	store := &memoryStore{}
	s, err := New(store, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, bad := range []string{"", "aaa82dd9af95", "support_not-a-uuid"} {
		s.RecordReferenced(context.Background(), bad, "http_edge", "edge_error_page", 502)
	}
	if len(s.queue) != 0 {
		t.Fatalf("%d records queued for invalid references", len(s.queue))
	}
}

func TestNormalAnswersAreNotRecorded(t *testing.T) {
	store := &memoryStore{}
	s, err := New(store, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct {
		status int
		code   string
		skip   bool
	}{
		{400, "authorization_pending", true},
		{404, "not_on_this_server", true},
		{404, "edge_error_page", false},
		{404, "config_not_assigned", true},
		{401, "unauthenticated", false},
		{403, "forbidden", false},
		{409, "bucket_not_configured", false},
		{502, "edge_error_page", false},
	} {
		if got := NormalAnswer(tc.status, tc.code); got != tc.skip {
			t.Errorf("NormalAnswer(%d, %q) = %v, want %v", tc.status, tc.code, got, tc.skip)
		}
		ref := NewReference()
		ctx := WithFailureIdentity(context.Background(), "usr_1", "req_1", ref)
		s.RecordRejection(ctx, "paperboat-server", "http_other", tc.code, WithDiagnosticStatus(tc.status, nil))
		s.RecordReferenced(ctx, ref, "http_edge", tc.code, tc.status)
		want := 2
		if tc.skip {
			want = 0
		}
		if len(s.queue) != want {
			t.Fatalf("%d %s queued %d records, want %d", tc.status, tc.code, len(s.queue), want)
		}
		for len(s.queue) > 0 {
			<-s.queue
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A record names an event of the tracker only when one was sent: the admin panel asks for each, and one never sent is 404.
func TestRecordOfAnUnsentEventNamesNone(t *testing.T) {
	store := &memoryStore{}
	s, err := New(store, Config{Enabled: true, DSN: "https://key@errors.example.test/1", Release: "paperboat:test", Environment: "test", Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 30 { // more of one failure than its flood limit lets through
		s.Capture(NewReference(), "", "request_1", "authorize", "internal_error", true, nil)
		s.process(context.Background(), <-s.queue)
	}
	last := store.records[len(store.records)-1]
	if store.records[0].EventID == "" || last.EventID != "" || last.Reporting != "filtered" {
		t.Fatalf("first %+v, last %+v", store.records[0], last)
	}
}
