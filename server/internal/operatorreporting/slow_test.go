package operatorreporting

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSlowRequestsOfTheConfiguredProjectsOnly(t *testing.T) {
	const good = `[{"id":7,"project":2,"transaction":"/machines/[id]","op":"pageload","method":"GET","count":12,"avgDuration":900.5,"p50":450.5,"p95":2100,"errorCount":0,"firstSeen":"2026-01-01T00:00:00Z","lastSeen":"2026-01-02T00:00:00Z","errorRate":0.0,"throughput":null}]`
	answer, status := good, 200
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/0/projects/org/console/":
			_, _ = w.Write([]byte(`{"id":"2","slug":"console"}`))
		case "/api/0/organizations/org/transaction-groups/":
			if q := r.URL.Query(); q.Get("project") != "2" || q.Get("sort") != "-avg_duration" || q.Get("limit") != "10" {
				t.Errorf("asked for %s", r.URL.RawQuery)
			}
			w.Header().Set("Link", `<https://tracker.example.test/api/0/x/?cursor=abc>; rel="next"; results="true"; cursor="abc"`)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(answer))
		}
	}))
	defer server.Close()
	s := New(Config{BaseURL: server.URL, Organization: "org", Projects: []string{"console"}, Token: "test-token"})
	s.client.Transport = server.Client().Transport
	page, err := s.SlowRequests(t.Context(), "", 10)
	if err != nil || len(page.Items) != 1 || page.NextCursor != "abc" {
		t.Fatalf("%+v %v", page, err)
	}
	if v := page.Items[0]; v.Project != "console" || v.Name != "GET /machines/[id]" || v.Typical != 450.5 || v.Slow != 2100 || v.Count != 12 || v.URL != server.URL+"/org/performance/transaction-groups/7" {
		t.Fatalf("%+v", v)
	}
	answer = strings.Replace(good, `"project":2`, `"project":9`, 1)
	if _, err := s.SlowRequests(t.Context(), "", 10); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("another project's: %v", err)
	}
	status = http.StatusNotFound // a tracker that is not GlitchTip
	if page, err := s.SlowRequests(t.Context(), "", 10); err != nil || page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("without the list: %+v %v", page, err)
	}
}
