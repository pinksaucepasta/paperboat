package policy

import (
	"slices"
	"strings"
	"testing"
)

func configSyncFile(repository, more string) []byte {
	return []byte(`{
  // CI machines
  "config_sync": [{"dst": ["machine:*"], "repository": "` + repository + `"` + more + `}]
}`)
}

func TestSavingNamesAConnectedRepository(t *testing.T) {
	for _, name := range []string{"acme/prod", "ACME/Prod", "prod", "on-site"} {
		if _, _, errs := Validate(configSyncFile(name, ""), team(), Limits{}); len(errs) > 0 {
			t.Errorf("%s: %v", name, errs)
		}
	}
	twice := team()
	twice.Repositories = append(twice.Repositories, Repository{ID: "43", Name: "other/prod"})
	for _, c := range []struct {
		name, more string
		inv        Inventory
		want       string
	}{
		{"acme/none", "", team(), `no connected repository is called "acme/none"`},
		{"https://git.example.test/acme/prod.git", "", team(), "not its address"},
		{"git@git.example.test:acme/prod.git", "", team(), "not its address"},
		{"/srv/config.git", "", team(), "not its address"},
		{"prod", "", twice, "more than one connected repository"},
		{"#41 acme/prod", "", team(), "not an ID"},
		{"on-site", `, "start": "automatic"`, team(), "config sync starts by itself only from a GitHub repository"},
	} {
		if _, _, errs := Validate(configSyncFile(c.name, c.more), c.inv, Limits{}); len(errs) != 1 || !strings.Contains(errs[0].Message, c.want) {
			t.Errorf("%s: %v", c.name, errs)
		}
	}
	if _, _, errs := Validate(configSyncFile("on-site", ""), personal(), Limits{}); !slices.Contains(codes(errs), "/config_sync/0/repository unknown_repository") {
		t.Errorf("a team's repository counted in a personal workspace: %v", errs)
	}
}

// The stored file holds the repository's ID: a renamed one stays the rule's, and a disconnected one never becomes another
// that gets its name.
func TestAStoredRuleKeepsItsRepository(t *testing.T) {
	stored, err := Internalize(configSyncFile("prod", ""), team())
	if err != nil || !strings.Contains(string(stored), `"repository": "#41 acme/prod"`) || !strings.Contains(string(stored), "// CI machines") {
		t.Fatalf("%v: %s", err, stored)
	}
	shown := func(inv Inventory) string {
		t.Helper()
		out, err := Externalize(stored, inv)
		if err != nil {
			t.Fatal(err)
		}
		if _, errs := Parse(out); len(errs) > 0 {
			t.Fatal(errs)
		}
		return string(out)
	}
	renamed := team()
	renamed.Repositories[0].Name = "acme/live"
	if out := shown(renamed); !strings.Contains(out, `"repository": "acme/live"`) {
		t.Fatalf("renamed: %s", out)
	}

	gone := team()
	gone.Repositories = append(gone.Repositories[1:], Repository{ID: "41", Name: "acme/prod", Gone: true})
	out := shown(gone)
	if !strings.Contains(out, `"repository": "acme/prod"`) {
		t.Fatalf("disconnected: %s", out)
	}
	if _, _, errs := Validate([]byte(out), gone, Limits{}); len(errs) > 0 {
		t.Fatalf("a disconnected repository keeps the rest of the file from being saved: %v", errs)
	}
	if again, _ := Internalize([]byte(out), gone); string(again) != string(stored) {
		t.Fatalf("saved again: %s", again)
	}

	taken := gone
	taken.Repositories = append(slices.Clone(gone.Repositories), Repository{ID: "99", Name: "acme/prod", ServerReads: true})
	out = shown(taken)
	if again, _ := Internalize([]byte(out), taken); string(again) != string(stored) {
		t.Fatalf("the rule moved to another repository of the same name: %s", again)
	}
	if _, _, errs := Validate([]byte(out), taken, Limits{}); len(errs) != 1 || !strings.Contains(errs[0].Message, `write "repository": "acme/prod" to use that one`) {
		t.Fatalf("%v", errs)
	}
	if got := StoredRepositories(stored); len(got) != 1 || got[0].ID != "41" || got[0].Name != "acme/prod" {
		t.Fatalf("%+v", got)
	}
}
