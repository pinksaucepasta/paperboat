package operatorreporting

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testEventID = "0123456789abcdef0123456789abcdef"

func testEvent() string {
	frames := []string{}
	for i := range 60 {
		frames = append(frames, fmt.Sprintf(`{"function":"call%d","filename":"file.go","lineNo":%d,"inApp":true,"vars":{"secret":"private"},"context":[[1,"private"]]}`, i, i+1))
	}
	crumbs := []string{}
	for i := range 40 {
		crumbs = append(crumbs, fmt.Sprintf(`{"timestamp":"2026-01-01T00:00:00Z","category":"log","message":"step %d","data":{"secret":"private"}}`, i))
	}
	return `{"groupID":"42","user":{"email":"private"},"contexts":{"device":{"name":"private"}},
"tags":[{"key":"release","value":"abc"},{"key":"environment","value":"production"},{"key":"support_reference","value":"support_1"},
{"key":"stage","value":"a\u0007b\u202e` + strings.Repeat("x", 600) + `"},{"key":"server_name","value":"private"},{"key":"user.email","value":"private"}],
"entries":[{"type":"request","data":{"url":"private","headers":[["Cookie","private"]]}},
{"type":"exception","data":{"values":[{"type":"cause","value":"first"},{"type":"internal_error","value":"thrown","stacktrace":{"frames":[` + strings.Join(frames, ",") + `]}}]}},
{"type":"breadcrumbs","data":{"values":[` + strings.Join(crumbs, ",") + `]}}]}`
}

func TestTheDetailsOfOneIssueAndEvent(t *testing.T) {
	issueProject, status := `{"id":"100","slug":"server"}`, 200
	asked := []string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if status != 200 {
			w.WriteHeader(status)
			return
		}
		switch r.URL.Path {
		case "/api/0/projects/org/native/":
			_, _ = w.Write([]byte(`{"id":"99","slug":"native"}`))
		case "/api/0/projects/org/server/":
			_, _ = w.Write([]byte(`{"id":"100","slug":"server"}`))
		case "/api/0/issues/42/":
			_, _ = w.Write([]byte(`{"id":"42","shortId":"PB-1","title":"internal_error: thrown","level":"error","status":"unresolved","count":"3","firstSeen":"2026-01-01T00:00:00Z","lastSeen":"2026-01-02T00:00:00Z","project":` + issueProject + `}`))
		case "/api/0/projects/org/server/events/" + testEventID + "/", "/api/0/issues/42/events/latest/":
			_, _ = w.Write([]byte(testEvent()))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	s := New(Config{BaseURL: server.URL, Organization: "org", Projects: []string{"native", "server"}, Token: "test-token"})
	s.client.Transport = server.Client().Transport

	for name, read := range map[string]func() (Detail, error){
		"event": func() (Detail, error) { return s.Event(t.Context(), testEventID) },
		"issue": func() (Detail, error) { return s.IssueDetail(t.Context(), "server", "42") },
	} {
		d, err := read()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d.Project != "server" || d.ID != "42" || d.Title != "internal_error: thrown" || d.Count != 3 || d.FirstSeen.IsZero() || d.URL != server.URL+"/org/issues/42" {
			t.Fatalf("%s: issue %+v", name, d.Issue)
		}
		if d.Type != "internal_error" || d.Value != "thrown" || d.Release != "abc" || d.Environment != "production" || d.Tags["support_reference"] != "support_1" || len(d.Tags) != 2 {
			t.Fatalf("%s: %q %q %q %q %v", name, d.Type, d.Value, d.Release, d.Environment, d.Tags)
		}
		if stage := d.Tags["stage"]; !strings.HasPrefix(stage, "a b x") || len([]rune(stage)) != maxText {
			t.Fatalf("%s: tag %d %q", name, len(stage), stage[:10])
		}
		if len(d.Frames) != maxFrames || d.Frames[0] != (Frame{Function: "call59", File: "file.go", Line: 60, InApp: true}) {
			t.Fatalf("%s: %d frames, first %+v", name, len(d.Frames), d.Frames[0])
		}
		if len(d.Breadcrumbs) != maxBreadcrumbs || d.Breadcrumbs[0].Message != "step 10" || d.Breadcrumbs[0].Time == nil {
			t.Fatalf("%s: %d breadcrumbs %+v", name, len(d.Breadcrumbs), d.Breadcrumbs[0])
		}
		if out, _ := json.Marshal(d); strings.Contains(string(out), "private") {
			t.Fatalf("%s: a field that is not named left the tracker: %s", name, out)
		}
	}

	asked = nil
	for name, got := range map[string]error{
		"an event id with a path": second(s.Event(t.Context(), "../../users/000000000000000000000")),
		"a short event id":        second(s.Event(t.Context(), "abc")),
		"an issue id with a path": second(s.IssueDetail(t.Context(), "server", "42/../../users")),
	} {
		if !errors.Is(got, ErrInvalid) {
			t.Errorf("%s: %v", name, got)
		}
	}
	if err := second(s.IssueDetail(t.Context(), "other", "42")); !errors.Is(err, ErrNotFound) {
		t.Errorf("a project that is not configured: %v", err)
	}
	if len(asked) != 0 {
		t.Errorf("a refused request reached the tracker: %v", asked)
	}
	if err := second(s.Event(t.Context(), strings.Repeat("f", 32))); !errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) {
		t.Errorf("an event the tracker does not have: %v", err)
	}

	issueProject = `{"id":"7","slug":"server"}`
	asked = nil
	if err := second(s.IssueDetail(t.Context(), "server", "42")); !errors.Is(err, ErrNotFound) {
		t.Errorf("another organization's issue: %v", err)
	}
	for _, path := range asked {
		if strings.Contains(path, "events") {
			t.Errorf("another project's event was read: %s", path)
		}
	}
	issueProject = `{"id":"7","slug":"elsewhere"}`
	if err := second(s.Event(t.Context(), testEventID)); !errors.Is(err, ErrUnavailable) {
		t.Errorf("an event with another project's issue: %v", err)
	}

	status = http.StatusBadGateway
	for name, err := range map[string]error{"event": second(s.Event(t.Context(), testEventID)), "issue": second(s.IssueDetail(t.Context(), "server", "42"))} {
		if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s with the tracker down: %v", name, err)
		}
	}
}

func TestDetailKeepsRepoPathFromFrameAbsPath(t *testing.T) {
	var d Detail
	data := []byte(`{"values":[{"type":"internal_error","value":"boom","stacktrace":{"frames":[
		{"function":"serve","filename":"http.go","absPath":"github.com/pinksaucepasta/paperboat/server/internal/httpapi/http.go","lineNo":306,"inApp":true},
		{"function":"local","filename":"errors.go","absPath":"/home/alice/paperboat/server/internal/httpapi/errors.go","lineNo":42,"inApp":true},
		{"function":"web","filename":"app:///_next/static/chunks/main.js","lineNo":9,"inApp":true}
	]}}]}`)
	if err := d.exception(data); err != nil {
		t.Fatal(err)
	}
	want := []string{"app:///_next/static/chunks/main.js", "errors.go", "server/internal/httpapi/http.go"}
	if len(d.Frames) != len(want) {
		t.Fatalf("frames = %+v", d.Frames)
	}
	for i, w := range want {
		if d.Frames[i].File != w {
			t.Errorf("frame %d file = %q, want %q", i, d.Frames[i].File, w)
		}
	}
}

func second(_ Detail, err error) error { return err }

func TestTheTrackersOwnAddressOfAnIssueIsTakenOnlyWhenItIsTheTrackers(t *testing.T) {
	s := New(Config{BaseURL: "https://errors.example.test", Organization: "org"})
	made := "https://errors.example.test/org/issues/7"
	for permalink, want := range map[string]string{
		"https://errors.example.test/organizations/org/issues/7/": "https://errors.example.test/organizations/org/issues/7/",
		"https://org.errors.example.test/issues/7/":               "https://org.errors.example.test/issues/7/",
		"": made, "Not implemented": made, "javascript:alert(1)": made,
		"http://errors.example.test/issues/7/": made, "https://elsewhere.example.test/issues/7/": made,
		"https://errors.example.test.evil.test/7": made, "https://user@errors.example.test/7": made,
	} {
		if got := s.page(permalink, "7"); got != want {
			t.Errorf("%q: %q, want %q", permalink, got, want)
		}
	}
}
