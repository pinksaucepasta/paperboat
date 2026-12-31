package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// tagServer answers the machine list, the policy version and the machine tag PUT; the PUT is
// refused once with 412 to check the access-change review.
type tagServer struct {
	mu       sync.Mutex
	puts     []map[string]any
	refuse   bool
	machines []api.UserMachine
}

func (s *tagServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machines":
			// The server filters by one tag (with or without "tag:") and pages by keyset cursor.
			items := []api.UserMachine{}
			for _, m := range s.machines {
				if tag := r.URL.Query().Get("tag"); tag == "" || slices.Contains(m.Tags, "tag:"+strings.TrimPrefix(tag, "tag:")) {
					items = append(items, m)
				}
			}
			writeAPIData(t, w, map[string]any{"items": items, "total": len(items), "pagination": map[string]any{"limit": echoedLimit(r), "offset": 0, "total": len(items), "next_offset": nil}})
		case r.Method == http.MethodGet && r.URL.Path == policyBase:
			_, _ = io.WriteString(w, data(testPolicyJSON))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/workspaces":
			writeTestWorkspaces(t, w, "personal", "acme")
		case r.Method == http.MethodPut && (r.URL.Path == "/v1/workspaces/acme/machines/m1/tags" || r.URL.Path == "/v1/workspaces/acme/machines/m3/tags"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.puts = append(s.puts, body)
			if s.refuse && body["confirm"] == nil {
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = io.WriteString(w, apiFailure("policy_changes_unconfirmed", `{"access_changes":`+changesJSON+`,"confirm":"sha256:ok"}`))
				return
			}
			tags, _ := json.Marshal(body["tags"])
			_, _ = io.WriteString(w, data(`{"tags":`+string(tags)+`,"policy_version":8}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func newTagServer(t *testing.T) (*tagServer, string) {
	s := &tagServer{machines: []api.UserMachine{
		{ID: "m1", Alias: "db", State: "online", Online: true, Tags: []string{"tag:old"}},
		{ID: "m2", Alias: "web", State: "online", Online: true, Tags: []string{"tag:prod"}},
		{ID: "m3", Alias: "Pocket", State: "online", Online: true, Phone: &api.Phone{}},
	}}
	server := httptest.NewServer(s.handler(t))
	t.Cleanup(server.Close)
	return s, server.URL
}

func TestMachineTagAddRemoveReviewsAccessChanges(t *testing.T) {
	s, url := newTagServer(t)
	s.refuse = true
	code, out, errOut := runPolicyCLI(t, url, "machine", "tag", "db", "add", "prod", "tag:ci", "--yes")
	if code != 0 || !strings.Contains(out, "+ gained user:bo@example.test machine:db exec") || !strings.Contains(out, "Tags of db: tag:ci, tag:old, tag:prod (policy version 8)") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	if len(s.puts) != 2 || s.puts[1]["confirm"] != "sha256:ok" || s.puts[0]["expected_version"] != float64(7) {
		t.Fatalf("puts = %v", s.puts)
	}
	if got, _ := json.Marshal(s.puts[0]["tags"]); string(got) != `["tag:ci","tag:old","tag:prod"]` {
		t.Fatalf("add sends the full new list with prefixes: %s", got)
	}
	s.refuse = false
	code, out, errOut = runPolicyCLI(t, url, "machine", "tag", "db", "remove", "old", "--json")
	if code != 0 || !strings.Contains(out, `"policy_version": 8`) {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	if got, _ := json.Marshal(s.puts[2]["tags"]); string(got) != `[]` {
		t.Fatalf("removing the last tag sends an empty list: %s", got)
	}
	if code, _, errOut = runPolicyCLI(t, url, "machine", "tag", "db", "add", "Bad Tag"); code == 0 || !strings.Contains(errOut, "tag:<name>") {
		t.Fatalf("an invalid tag is refused before the network: code=%d err=%s", code, errOut)
	}
	if code, out, _ = runPolicyCLI(t, url, "machine", "tag", "db"); code != 0 || !strings.Contains(out, "tag:old") {
		t.Fatalf("pb machine tag <machine> shows its tags: code=%d out=%s", code, out)
	}
}

func TestMachineTagTakesAnApp(t *testing.T) {
	s, url := newTagServer(t)
	code, out, errOut := runPolicyCLI(t, url, "machine", "tag", "Pocket", "add", "ci")
	if code != 0 || len(s.puts) != 1 || !strings.Contains(out, "Tags of Pocket: tag:ci") {
		t.Fatalf("code=%d puts=%v out=%s err=%s", code, s.puts, out, errOut)
	}
}

func TestMachineListShowsAndFiltersTags(t *testing.T) {
	_, url := newTagServer(t)
	code, out, errOut := runPolicyCLI(t, url, "machine", "list")
	if code != 0 || !strings.Contains(out, "TAGS") || !strings.Contains(out, "tag:old") || !strings.Contains(out, "tag:prod") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runPolicyCLI(t, url, "machine", "list", "--tag", "prod")
	if code != 0 || strings.Contains(out, "db ") || !strings.Contains(out, "web") {
		t.Fatalf("--tag prod lists only tagged machines: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestMachineListShortName(t *testing.T) {
	_, url := newTagServer(t)
	_, long, _ := runPolicyCLI(t, url, "machine", "list")
	code, short, errOut := runPolicyCLI(t, url, "ls")
	if code != 0 || short != long || !strings.HasPrefix(short, "NAME") {
		t.Fatalf("pb ls: code=%d out=%q err=%s, want what pb machine list prints", code, short, errOut)
	}
}

func TestStatusShowsMachineTags(t *testing.T) {
	var out strings.Builder
	writeStatus(&out, localapi.Snapshot{DaemonState: "ready", Machines: []localapi.MachineStatus{{ID: "m1", Alias: "db", Tags: []string{"tag:ci", "tag:prod"}}, {ID: "m2", Alias: "web"}}}, false)
	if !strings.Contains(out.String(), "  Tags: tag:ci, tag:prod") || strings.Count(out.String(), "Tags:") != 1 {
		t.Fatalf("%s", out.String())
	}
}

func TestMachineTableShowsOnlyColumnsThatSaySomething(t *testing.T) {
	seen := time.Now().Add(-3 * time.Hour)
	mine := api.UserMachine{ID: "machine_1", Alias: "apple", State: "online", Online: true, Platform: "darwin", Ownership: "personal", CanManage: true, Permissions: []string{"terminal", "managed_ssh"}}
	asleep := api.UserMachine{ID: "machine_2", Alias: "db", State: "offline", LastSeenAt: &seen, Platform: "linux", Ownership: "personal", CanManage: true, Permissions: []string{"terminal"},
		Availability: api.AvailabilityPolicy{DesiredMode: "allow_sleep"}}
	shared := api.UserMachine{ID: "machine_3", Alias: "ci", State: "revoked", Platform: "linux", Ownership: "team", OwnerTeamID: "team_1", Permissions: []string{"terminal", "managed_ssh"}, Tags: []string{"tag:ci"}}
	table := func(wide bool, machines ...api.UserMachine) string {
		var out strings.Builder
		if err := writeMachineTable(&out, machines, wide, false); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got, want := table(false, mine, asleep), "NAME   STATE    LAST SEEN  SYSTEM\napple  online   now        macOS\ndb     offline  3h ago     Linux\n"; got != want {
		t.Fatalf("own machines:\n%s\nwant:\n%s", got, want)
	}
	app := api.UserMachine{ID: "machine_app", Alias: "pixel", State: "online", Online: true, Platform: "android", Ownership: "personal", CanManage: true, Permissions: []string{"files"}, Phone: &api.Phone{}}
	if got, want := table(false, app), "NAME   STATE   LAST SEEN  SYSTEM\npixel  online  now        App\n"; got != want {
		t.Fatalf("app machine:\n%s\nwant:\n%s", got, want)
	}
	if got := table(false, mine, shared); !strings.Contains(got, "OWNER") || !strings.Contains(got, "tag:ci") || !strings.Contains(got, "everything") ||
		!strings.Contains(got, "terminal, managed ssh") || !strings.Contains(got, "revoked") || strings.Contains(got, "machine_") || strings.Contains(got, "team_1") {
		t.Fatalf("with a shared machine:\n%s", got)
	}
	if got := table(true, mine); !strings.Contains(got, "machine_1") || !strings.Contains(got, "terminal, managed ssh, manage") || !strings.Contains(got, "TAGS") {
		t.Fatalf("--wide:\n%s", got)
	}
}
