package reporting

import (
	"net/http"
	"testing"
)

// Reports follow the administrator's proxy (PAPERBOAT_HTTPS_PROXY), not only HTTPS_PROXY, so they arrive from a company
// network that allows only its proxy.
func TestReportsUseTheProcessProxyChoice(t *testing.T) {
	t.Setenv("PAPERBOAT_SENTRY_ENABLED", "true")
	t.Setenv("PAPERBOAT_SENTRY_DSN", "https://public@example.invalid/1")
	t.Setenv("PAPERBOAT_SENTRY_RELEASE", "paperboat-relay:1")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("PAPERBOAT_HTTPS_PROXY", "http://proxy.example.test:3128")
	r, err := New("paperboat-relay")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	observer, ok := r.client.Options().HTTPTransport.(sdkHTTPObserver)
	if !ok {
		t.Fatalf("transport %T", r.client.Options().HTTPTransport)
	}
	transport := observer.next.(*http.Transport)
	req, _ := http.NewRequest(http.MethodPost, "https://example.invalid/api/1/envelope/", nil)
	proxy, err := transport.Proxy(req)
	if err != nil || proxy == nil || proxy.Host != "proxy.example.test:3128" {
		t.Fatalf("report proxy = %v, %v; want the administrator proxy", proxy, err)
	}
}
