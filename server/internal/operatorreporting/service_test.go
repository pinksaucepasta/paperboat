package operatorreporting

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIssuesOfTheConfiguredProjectsOnly(t *testing.T) {
	answer, status := `[{"id":"42","shortId":"PB-1","title":"the title","culprit":"private words","level":"error","status":"unresolved","count":"2","firstSeen":"2026-01-01T00:00:00Z","lastSeen":"2026-01-02T00:00:00Z","project":{"id":"99","slug":"native"}}]`, 200
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/0/projects/org/native/":
			_, _ = w.Write([]byte(`{"id":"99","slug":"native"}`))
		case "/api/0/projects/org/server/":
			_, _ = w.Write([]byte(`{"id":"100","slug":"server"}`))
		case "/api/0/organizations/org/issues/":
			q := r.URL.Query()
			if got := q["project"]; len(got) != 2 || q.Get("limit") != "10" || q.Get("cursor") != "0:50:0" || q.Has("statsPeriod") || q.Has("collapse") {
				t.Errorf("asked for %s", r.URL.RawQuery)
			}
			w.Header().Set("Link", `<https://tracker.example.test/api/0/issues/?cursor=0:0:1>; rel="previous"; results="false", <https://tracker.example.test/api/0/issues/?cursor=0:100:0>; rel="next"; results="true"`)
			if status == http.StatusFound {
				w.Header().Set("Location", "https://elsewhere.example.test/")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(answer))
		}
	}))
	defer server.Close()
	s := New(Config{BaseURL: server.URL + "/", Organization: "org", Projects: []string{"native", "server"}, Token: "test-token"})
	s.client.Transport = server.Client().Transport
	page, err := s.ListIssues(t.Context(), "0:50:0", 10)
	if err != nil || len(page.Issues) != 1 || page.NextCursor != "0:100:0" {
		t.Fatalf("%+v %v", page, err)
	}
	if v := page.Issues[0]; v.ShortID != "PB-1" || v.Title != "the title" || v.Count != 2 || v.Project != "native" || v.URL != server.URL+"/org/issues/42" {
		t.Fatalf("issue %+v", v)
	}
	if out, _ := json.Marshal(page); strings.Contains(string(out), "private") {
		t.Fatalf("a field that is not named left the tracker: %s", out)
	}

	good := answer
	for name, change := range map[string]func(){
		"another project":  func() { answer = strings.ReplaceAll(good, `"99"`, `"7"`) },
		"too large":        func() { answer = `"` + strings.Repeat("x", maxResponseBytes) + `"` },
		"a redirect":       func() { status = http.StatusFound },
		"too many at once": func() { status = http.StatusTooManyRequests },
	} {
		answer, status = good, 200
		change()
		if _, err := s.ListIssues(t.Context(), "0:50:0", 10); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	answer, status = good, 200
	latest := server.Config.Handler
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); strings.HasSuffix(r.URL.Path, "/issues/") {
			if q.Get("query") != "is:resolved" || q.Get("sort") != "-last_seen" || q.Get("limit") != "100" {
				t.Errorf("asked for %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(answer))
			return
		}
		latest.ServeHTTP(w, r)
	})
	if list, err := s.Latest(t.Context(), "is:resolved"); err != nil || len(list) != 1 || list[0].Count != 2 {
		t.Errorf("latest: %+v %v", list, err)
	}
	answer = strings.ReplaceAll(good, `"count":"2"`, `"count":""`)
	if _, err := s.Latest(t.Context(), "is:resolved"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("an issue without a count: %v", err)
	}
	if _, err := s.ListIssues(t.Context(), "a\nb", 10); !errors.Is(err, ErrInvalid) {
		t.Errorf("a broken cursor: %v", err)
	}
	if New(Config{}) != nil {
		t.Error("a tracker without an address")
	}
}

// The tracker is another machine: a request to it is given up on, not waited for.
func TestATrackerThatDoesNotAnswerIsGivenUpOn(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)
	s := New(Config{BaseURL: server.URL + "/", Organization: "org", Projects: []string{"native"}, Token: "test-token"})
	if s.client.Timeout <= 0 || s.client.Timeout > requestTimeout {
		t.Fatalf("client timeout %s", s.client.Timeout)
	}
	s.client.Transport, s.client.Timeout = server.Client().Transport, 100*time.Millisecond
	if _, err := s.ListIssues(t.Context(), "", 10); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a tracker that does not answer: %v", err)
	}
}
