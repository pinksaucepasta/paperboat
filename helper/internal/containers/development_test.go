package containers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// make dev's server is not one pbh installed: the machine asks it where it was told to, under the server's own name.
func TestMachineAsksTheServerOnLoopback(t *testing.T) {
	asked := ""
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { asked = r.Host }))
	defer server.Close()
	client, err := Machine{ServerURL: "https://api.example.test", Loopback: strings.TrimPrefix(server.URL, "http://")}.Client(t.TempDir(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Get("https://api.example.test/readyz")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if asked != "api.example.test" {
		t.Errorf("asked for %q", asked)
	}
}
