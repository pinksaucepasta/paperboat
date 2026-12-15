package httptransport

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The route is sent as Paperboat-Route on every request: from the persisted setting (the registered source), or
// from PAPERBOAT_ROUTE, which wins. Nothing is sent when neither is set, an explicit header is left alone, a
// malformed value fails the request instead of reaching the old server, and the caller's request is never modified.
func TestTransportSendsTheRouteOnlyWhenSet(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get(RouteHeader))
	}))
	defer server.Close()
	config := DevelopmentConfig()
	config.ProxySource = StaticProxySource{}
	transport, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: transport}
	do := func(explicit string) (*http.Request, error) {
		request, _ := http.NewRequest(http.MethodGet, server.URL, nil)
		if explicit != "" {
			request.Header.Set(RouteHeader, explicit)
		}
		response, err := client.Do(request)
		if err == nil {
			response.Body.Close()
		}
		return request, err
	}
	persisted := ""
	SetRouteSource(func() string { return persisted })
	t.Cleanup(func() { SetRouteSource(func() string { return "" }) })

	t.Setenv(RouteEnv, "")
	if _, err := do(""); err != nil || seen[0] != "" {
		t.Fatalf("unset: header %q, %v", seen[0], err)
	}
	persisted = "next" // `pb config set route next`, seen by the next request of a running process
	if _, err := do(""); err != nil || seen[1] != "next" {
		t.Fatalf("persisted: header %q, %v", seen[1], err)
	}
	persisted = "" // `pb config set route default`
	if _, err := do(""); err != nil || seen[2] != "" {
		t.Fatalf("cleared: header %q, %v", seen[2], err)
	}
	persisted = "next"
	t.Setenv(RouteEnv, "canary")
	request, err := do("")
	if err != nil || seen[3] != "canary" {
		t.Fatalf("environment over persisted: header %q, %v", seen[3], err)
	}
	if request.Header.Get(RouteHeader) != "" {
		t.Fatal("the caller's request was modified")
	}
	if _, err := do("beta"); err != nil || seen[4] != "beta" {
		t.Fatalf("explicit header: %q, %v", seen[4], err)
	}
	for _, bad := range []string{"Next", "ne xt", "next\r\nX-Evil: 1", "-next", strings.Repeat("a", 33)} {
		for _, fromEnv := range []bool{true, false} {
			t.Setenv(RouteEnv, "")
			persisted = ""
			if fromEnv {
				t.Setenv(RouteEnv, bad)
			} else {
				persisted = bad
			}
			before := len(seen)
			if _, err := do(""); err == nil || strings.Contains(err.Error(), "X-Evil") || len(seen) != before {
				t.Fatalf("value %q (env %v): error %v, requests %d -> %d", bad, fromEnv, err, before, len(seen))
			}
		}
	}
}
