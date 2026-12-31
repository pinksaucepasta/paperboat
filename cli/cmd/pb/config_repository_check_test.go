package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// pb config repository connect reads the repository first: any Git repository with the branch
// and a commit is accepted, a broken .paperboat/config-sync.jsonc or a missing branch is refused
// with what to fix, and nothing is left behind in the state directory.
func TestCheckConfigRepositoryAcceptsAnyValidRepositoryAndNamesWhatIsWrong(t *testing.T) {
	state := shorttemp.Dir(t)
	check := func(endpoint, branch string) error {
		return checkConfigRepository(context.Background(), state, endpoint, "local", branch, nil)
	}
	for _, source := range []string{"", `{"mode": "pull_only"}`} {
		if err := check(configSyncSourceBare(t, source), "main"); err != nil {
			t.Fatalf("valid repository %q refused: %v", source, err)
		}
	}
	err := check(configSyncSourceBare(t, `{"mode": [`), "main")
	if err == nil || !strings.Contains(err.Error(), configsync.SharedSourceConfigPath) || !strings.Contains(err.Error(), "line") {
		t.Fatalf("broken manifest: %v", err)
	}
	err = check(configSyncSourceBare(t, `{"colour": 1}`), "main")
	if err == nil || !strings.Contains(err.Error(), `unknown key "colour"`) {
		t.Fatalf("unknown manifest key: %v", err)
	}
	var rejection commandRejection
	if err := check(configSyncSourceBare(t, ""), "live"); !errors.As(err, &rejection) || rejection.reason != commandRejectConfigRepositoryBranch {
		t.Fatalf("missing branch: %v", err)
	}
	empty := filepath.Join(shorttemp.Dir(t), "empty.git")
	if _, err := git.PlainInit(empty, true); err != nil {
		t.Fatal(err)
	}
	if err := check(empty, "main"); err == nil {
		t.Fatal("an empty repository was accepted")
	}
	if err := checkConfigRepository(context.Background(), state, "ssh://git@git.example.test/config.git", "ssh", "main", nil); err == nil || !strings.Contains(err.Error(), "--credentials-file") {
		t.Fatalf("SSH without credentials: %v", err)
	}
	if entries, _ := os.ReadDir(state); len(entries) != 0 {
		t.Fatalf("check left %d entries in the state directory", len(entries))
	}
}

// Precedence: a machine choice (--repository, the machine file, a machine-chosen assignment)
// beats a policy rule; a rule-chosen or missing assignment follows the rule, and a rule
// repository the owner has not connected is connected with the rule's branch.
func TestConfigSyncRuleChoicePrecedenceAndConnectOnApply(t *testing.T) {
	var connected map[string]string
	mine := []map[string]any{}
	rule := map[string]any{"matched": true, "team_id": "acme", "target": "tag:prod", "repository": "servers", "repository_url": "https://git.example.test/acme/prod.git", "branch": "live", "state": "connect_on_apply", "allow_other_repository": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/machines/m1/config-rule":
			writeAPIData(t, w, rule)
		case "GET /v1/config-repositories":
			writeAPIData(t, w, map[string]any{"items": mine, "pagination": map[string]any{"limit": 200, "offset": 0, "total": len(mine), "next_offset": nil}})
		case "POST /v1/config-repositories":
			json.NewDecoder(r.Body).Decode(&connected)
			writeAPIData(t, w, map[string]any{"id": "cfgrepo_prod", "display_name": connected["display_name"], "provider": "git"})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := api.New(srv.URL, config.Credential{}, srv.Client())
	ctx := context.Background()
	choose := func(machine configsync.SourceConfig, requested string, current api.ConfigAssignment) (string, api.ConfigMachineRule) {
		t.Helper()
		id, r, err := configSyncRuleChoice(ctx, client, "m1", machine, requested, current)
		if err != nil {
			t.Fatal(err)
		}
		return id, r
	}
	// Machine choices beat the rule.
	if id, r := choose(configsync.SourceConfig{}, "mine", api.ConfigAssignment{}); id != "mine" || r.Matched {
		t.Fatalf("--repository: %q %+v", id, r)
	}
	if id, _ := choose(configsync.SourceConfig{Pull: &configsync.RepositoryTarget{Repository: "file"}}, "", api.ConfigAssignment{}); id != "" {
		t.Fatalf("machine file: %q", id)
	}
	if id, _ := choose(configsync.SourceConfig{}, "", api.ConfigAssignment{ID: "a", ConsentState: "accepted", Source: "machine"}); id != "" {
		t.Fatalf("machine-chosen assignment: %q", id)
	}
	// No assignment: the rule decides and its repository is connected for the owner.
	id, r := choose(configsync.SourceConfig{}, "", api.ConfigAssignment{})
	if id != "#cfgrepo_prod" || r.RepositoryID != "cfgrepo_prod" || connected["external_ref"] != "https://git.example.test/acme/prod.git" || connected["branch"] != "live" || connected["display_name"] != "servers" {
		t.Fatalf("connect on apply: %q %+v %v", id, r, connected)
	}
	// Under the team's name, unless the owner has another by that name or this one by another: the server names it then.
	for _, taken := range []map[string]any{{"id": "a", "display_name": "Servers", "external_ref": "/srv/mine.git"}, {"id": "b", "display_name": "from-work", "external_ref": "https://git.example.test/acme/prod.git"}} {
		mine = []map[string]any{taken}
		if choose(configsync.SourceConfig{}, "", api.ConfigAssignment{}); connected["display_name"] != "" {
			t.Fatalf("beside %v connected as %q", taken, connected["display_name"])
		}
	}
	// A rule-chosen assignment follows the current rule; a connected repository is reused.
	connected = nil
	rule["state"], rule["repository_id"] = "connected", "cfgrepo_live"
	if id, _ := choose(configsync.SourceConfig{}, "", api.ConfigAssignment{ID: "a", ConsentState: "accepted", Source: "tag_rule"}); id != "#cfgrepo_live" || connected != nil {
		t.Fatalf("rule-chosen assignment: %q %v", id, connected)
	}
	// Applying what the team's policy syncs is accepting it: the same repository, only for one the team connected.
	rule["start"] = "automatic"
	for _, readOnly := range []bool{true, false} {
		rule["read_only"] = readOnly
		if id, r := choose(configsync.SourceConfig{}, "", api.ConfigAssignment{ID: "a", ConsentState: "accepted", Source: "team_policy"}); id != "#cfgrepo_live" || (r.Start == "automatic") != readOnly {
			t.Fatalf("policy sync, read only %v: %q %+v", readOnly, id, r)
		}
	}
	// One that is connected no more connects nothing, and the refusal says who connects it.
	gone := rule
	rule = map[string]any{"matched": true, "target": "machine:*", "repository": "servers", "branch": "main", "state": "not_connected", "allow_other_repository": true}
	for team, says := range map[string]string{"acme": "An owner or admin connects it", "": "Your policy chooses"} {
		rule["team_id"] = team
		if _, _, err := configSyncRuleChoice(ctx, client, "m1", configsync.SourceConfig{}, "", api.ConfigAssignment{}); err == nil || !strings.Contains(err.Error(), says) || connected != nil {
			t.Fatalf("a repository that is gone: %v %v", err, connected)
		}
	}
	rule = gone
	// A rule that allows no other repository beats every machine choice.
	rule["allow_other_repository"] = false
	if id, r := choose(configsync.SourceConfig{}, "", api.ConfigAssignment{ID: "a", ConsentState: "accepted", Source: "machine"}); id != "#cfgrepo_live" || !r.Matched {
		t.Fatalf("machine-chosen assignment under a fixed rule: %q %+v", id, r)
	}
	for _, machine := range []configsync.SourceConfig{{}, {Pull: &configsync.RepositoryTarget{Repository: "file"}}} {
		requested := "mine"
		if machine.Pull != nil {
			requested = ""
		}
		if _, _, err := configSyncRuleChoice(ctx, client, "m1", machine, requested, api.ConfigAssignment{}); err == nil || !strings.Contains(err.Error(), "repository: servers.") {
			t.Fatalf("another repository under a fixed rule: %v", err)
		}
	}
	rule = map[string]any{"matched": false, "state": "none", "allow_other_repository": true}
	if id, r := choose(configsync.SourceConfig{}, "", api.ConfigAssignment{}); id != "" || r.Matched {
		t.Fatalf("no rule: %q %+v", id, r)
	}
}
