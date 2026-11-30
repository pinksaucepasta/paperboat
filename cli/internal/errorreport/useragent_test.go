package errorreport

import (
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
