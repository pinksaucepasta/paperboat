package operatorreporting

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogsOfTheConfiguredProjectsOnly(t *testing.T) {
	const reference = "support_01234567-89ab-4def-8123-456789abcdef"
	const good = `[{"id":"019b0000-0000-7000-8000-000000000001","timestamp":"2026-01-02T00:00:00Z","level":"warn","body":"http_end ` + reference + `","service":"","traceID":null,"data":{"status":"503","route":"GET /v1/machines","component":"paperboat-server","sentry.sdk.name":"x","support_reference":"` + reference + `","count":3},"projectId":1}]`
	answer, status := good, 200
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/0/projects/org/server/":
			_, _ = w.Write([]byte(`{"id":"1","slug":"server"}`))
		case "/api/0/projects/org/console/":
			t.Error("asked for a part that was not asked for")
		case "/api/0/organizations/org/logs/":
			if q := r.URL.Query(); q.Get("project") != "1" || strings.Join(q["level"], ",") != "warn,error,fatal" || q.Get("query") != "end" || q.Get("start") == "" {
				t.Errorf("asked for %s", r.URL.RawQuery)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(answer))
		}
	}))
	defer server.Close()
	s := New(Config{BaseURL: server.URL, Organization: "org", Projects: []string{"server", "console"}, Token: "test-token"})
	s.client.Transport = server.Client().Transport
	filter := LogFilter{Text: "end", Part: "server", Level: "warn", Hours: 24}
	page, err := s.Logs(t.Context(), filter, "", 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	if v := page.Items[0]; v.Project != "server" || v.Text != "http_end" || v.Reference != reference || len(v.Fields) != 2 || v.Fields["status"] != "503" || v.Fields["route"] != "GET /v1/machines" {
		t.Fatalf("%+v", v)
	}
	answer = strings.Replace(good, `"projectId":1`, `"projectId":9`, 1)
	if _, err := s.Logs(t.Context(), filter, "", 10); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("another project's: %v", err)
	}
	status = http.StatusNotFound // a tracker that is not GlitchTip
	if page, err := s.Logs(t.Context(), filter, "", 10); err != nil || page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("without the list: %+v %v", page, err)
	}
	for _, bad := range []LogFilter{{Part: "someone-elses"}, {Level: "all"}, {Hours: -1}, {Text: strings.Repeat("x", 201)}} {
		if _, err := s.Logs(t.Context(), bad, "", 10); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}
