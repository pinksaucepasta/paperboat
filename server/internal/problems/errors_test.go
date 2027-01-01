package problems

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/operatorreporting"
)

func TestErrorsNewBackAndOften(t *testing.T) {
	old := testNow.Add(-240 * time.Hour)
	issue := func(id string, count int64, first, last time.Time) operatorreporting.Issue {
		return operatorreporting.Issue{ID: id, Project: "server", ShortID: "SERVER-" + id, URL: "https://errors.example.test/issues/" + id, Count: count, FirstSeen: first, LastSeen: last}
	}
	look := nextErrors(ErrorLook{}, []operatorreporting.Issue{issue("1", 500, old, testNow)}, []operatorreporting.Issue{issue("9", 3, old, testNow)}, testNow)
	found := func(at time.Time) []string {
		out := []string{}
		for _, f := range Findings(World{Now: at, Errors: &look}) {
			out = append(out, string(f.Level)+" "+f.Title)
		}
		return out
	}
	check := func(at time.Time, want ...string) {
		t.Helper()
		if got := found(at); !slices.Equal(got, append([]string{}, want...)) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	check(testNow) // what was there at first is not new

	at := testNow.Add(5 * time.Minute)
	look = nextErrors(look, []operatorreporting.Issue{issue("1", 505, old, at), issue("2", 1, at, at), issue("9", 4, old, at), issue("5", 1, at, at.Add(-48*time.Hour))}, nil, at)
	check(at, "later New error SERVER-2", "later Error SERVER-9 came back")

	later := at.Add(5 * time.Minute)
	look = nextErrors(look, []operatorreporting.Issue{issue("1", 510, old, at), issue("2", 11, testNow, at)}, nil, later)
	check(later, "today Error SERVER-1 happens often", "today Error SERVER-2 happens often")

	for _, m := range []time.Duration{40, 80} {
		look = nextErrors(look, []operatorreporting.Issue{issue("2", 11, testNow, at)}, nil, at.Add(m*time.Minute))
	}
	quiet := at.Add(80 * time.Minute)
	check(quiet, "later New error SERVER-2") // it stopped

	away := quiet.Add(21 * time.Minute)
	check(away, "later New error SERVER-2", "today The error tracker stopped answering")
	kept := Problem{Key: "error:server/2", Source: "errors"}
	// The problem says no address; it opens the error inside the admin panel.
	for _, f := range Findings(World{Now: quiet, Errors: &look}) {
		p := Problem{Key: f.Key}
		if strings.Contains(f.Detail, "://") || p.link() != "/errors/tracker/server/2" {
			t.Errorf("detail %q, link %q", f.Detail, p.link())
		}
	}
	if !held(kept, World{Now: away, Errors: &look}) || held(kept, World{Now: quiet, Errors: &look}) || held(kept, World{Now: away}) {
		t.Error("an error is kept while the tracker is away, and only then")
	}
}
