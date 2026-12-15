package bootstrap

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/httptransport"
)

// The TUF fetches of the auto-updater and `pb update` (the release index, its metadata and the pb target) go
// through secureArtifactHTTPClient; with no client given it must send the route like every other server request.
func TestTUFFetchClientSendsTheRoute(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get(httptransport.RouteHeader))
	}))
	defer server.Close()
	for _, want := range []string{"", "next"} {
		t.Setenv(httptransport.RouteEnv, want)
		response, err := secureArtifactHTTPClient(nil, parsedOrigin(server.URL)).Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if seen[len(seen)-1] != want {
			t.Fatalf("route %q: server saw %q", want, seen[len(seen)-1])
		}
	}
}
