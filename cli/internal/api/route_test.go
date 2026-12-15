package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// The API client's process transport, and the control-origin wrapper every daemon and hostd client puts around
// its transport (errorreport.TransportOperation, also with no transport given), carry PAPERBOAT_ROUTE.
func TestServerClientsSendTheRouteHeader(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get(httptransport.RouteHeader))
	}))
	defer server.Close()
	clients := map[string]*http.Client{
		"api client":            defaultHTTPClient(),
		"daemon control origin": {Transport: errorreport.TransportOperation(processHTTPTransport, server.URL, "test")},
		"origin, no transport":  {Transport: errorreport.TransportOperation(nil, server.URL, "test")},
	}
	for name, client := range clients {
		for _, want := range []string{"", "next"} {
			t.Setenv(httptransport.RouteEnv, want)
			before := len(seen)
			response, err := client.Get(server.URL)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			response.Body.Close()
			if len(seen) != before+1 || seen[before] != want {
				t.Fatalf("%s with %s=%q: header %v", name, httptransport.RouteEnv, want, seen[before:])
			}
		}
	}
}
