package errorreport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A control request built with no transport (pb one-shots) or Go's default agent reaches the server as paperboat/<version>
// (rehearsal 2026-11-30: one-shot renewals arrived as "Go-http-client/2.0").
func TestOwnedTransportSendsThePaperboatUserAgent(t *testing.T) {
	var agents []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { agents = append(agents, r.UserAgent()) }))
	defer server.Close()
	for _, base := range []http.RoundTripper{nil, http.DefaultTransport} {
		client := &http.Client{Transport: TransportOperation(base, server.URL, "identity_renewal")}
		response, err := client.Get(server.URL + "/v1/x")
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
	}
	for _, agent := range agents {
		if !strings.HasPrefix(agent, "paperboat/") {
			t.Fatalf("user agents %q, want paperboat/<version>", agents)
		}
	}
	if len(agents) != 2 {
		t.Fatalf("%d requests", len(agents))
	}
}

// The config worker's 404 config_not_assigned is a normal answer: asked for with WithExpectedStatus, the owned
// transport records no failure for it; any other status still counts.
func TestOwnedTransportExpectedStatusIsNoFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer server.Close()
	client := &http.Client{Transport: TransportOperation(nil, server.URL, "config_sync")}
	for _, tc := range []struct {
		expected int
		observed bool
	}{{http.StatusNotFound, false}, {http.StatusConflict, true}, {0, true}} {
		ctx := context.Background()
		if tc.expected != 0 {
			ctx = WithExpectedStatus(ctx, tc.expected)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/config/credentials", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if got := HTTPAttemptObserved(HTTPStatusFailure(response)); got != tc.observed {
			t.Fatalf("expected status %d: failure observed = %t, want %t", tc.expected, got, tc.observed)
		}
	}
}
