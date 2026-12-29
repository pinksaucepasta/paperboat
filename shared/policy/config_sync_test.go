package policy

import (
	"reflect"
	"slices"
	"strconv"
	"testing"
)

func TestConfigSyncRulesValidateAndPickTheFirstMatch(t *testing.T) {
	src := `{
		"tags": {"tag:prod": ["machine:db1"], "tag:ci": ["machine:runner"]},
		"config_sync": [
			{"dst": ["tag:prod"], "repository": "https://git.example.test/acme/prod.git", "branch": "live"},
			{"dst": ["machine:*"], "repository": "git@git.example.test:acme/dotfiles.git"},
		]
	}`
	d, _, errs := Validate([]byte(src), team(), Limits{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	r, target, ok := d.ConfigSyncFor([]string{"tag:ci", "tag:prod"})
	if !ok || target != "tag:prod" || r.Repository != "https://git.example.test/acme/prod.git" || r.Branch != "live" {
		t.Fatalf("prod machine got %+v %q %v", r, target, ok)
	}
	r, target, ok = d.ConfigSyncFor(nil)
	if !ok || target != "machine:*" || r.Repository != "git@git.example.test:acme/dotfiles.git" {
		t.Fatalf("untagged machine got %+v %q %v", r, target, ok)
	}
	if _, _, ok := (Document{}).ConfigSyncFor([]string{"tag:prod"}); ok {
		t.Fatal("a policy without config_sync matched")
	}
}

func TestConfigSyncRulesRefuseBadTargetsRepositoriesAndBranches(t *testing.T) {
	src := `{
		"tags": {"tag:prod": ["machine:db1"]},
		"config_sync": [
			{"dst": ["tag:missing", "machine:db1"], "repository": "not a url"},
			{"dst": [], "repository": "https://git.example.test/x.git", "branch": "a..b"},
			{"dst": ["tag:prod"], "repository": "/srv/config.git", "mode": "push"},
			{"dst": ["tag:prod"]},
		]
	}`
	d, errs := Parse([]byte(src))
	if got, want := codes(errs), []string{"/config_sync/2/mode unknown_field", "/config_sync/3/repository required"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parse errors\n got %q\nwant %q", got, want)
	}
	_, errs = Compile(d, team(), Limits{})
	want := []string{
		"/config_sync/0/dst/0 unknown_target",
		"/config_sync/0/dst/1 unknown_target",
		"/config_sync/0/repository invalid_repository",
		"/config_sync/1/branch invalid_branch",
		"/config_sync/1/dst required",
		"/config_sync/3/repository invalid_repository",
	}
	if got := codes(errs); !reflect.DeepEqual(got, want) {
		t.Fatalf("compile errors\n got %q\nwant %q", got, want)
	}
}

func TestSyncIsATeamsChoiceAndOnlyPulls(t *testing.T) {
	src := func(value string) []byte {
		return []byte(`{"config_sync":[{"dst":["machine:*"],"repository":"https://git.example.test/x.git","sync":` + value + `}]}`)
	}
	d, _, errs := Validate(src(`"pull_only"`), team(), Limits{})
	if len(errs) > 0 || d.ConfigSync[0].Sync != "pull_only" {
		t.Fatalf("%+v %v", d.ConfigSync, errs)
	}
	for _, value := range []string{`"push_only"`, `"bidirectional"`, `""`} {
		if _, errs := Parse(src(value)); !slices.Contains(codes(errs), "/config_sync/0/sync invalid_sync") {
			t.Errorf("%s: %v", value, codes(errs))
		}
	}
	if _, errs := Parse(src(`true`)); len(errs) == 0 {
		t.Error("true was read as a mode")
	}
	personal := team()
	personal.Team = false
	if _, _, errs := Validate(src(`"pull_only"`), personal, Limits{}); !slices.Contains(codes(errs), "/config_sync/0/sync team_only") {
		t.Errorf("personal policy: %v", codes(errs))
	}
}

// Removing a tag drops the config_sync rules that only targeted it; repository URLs are never
// treated as references.
func TestRewriteDropsConfigSyncRulesThatLostTheirTargets(t *testing.T) {
	src := `{"config_sync": [
		{"dst": ["tag:gone"], "repository": "https://git.example.test/tag:gone.git"},
		{"dst": ["tag:gone", "tag:kept"], "repository": "tag:gone", "branch": "tag:gone"},
	]}`
	out, changed, err := rewriteSymbols([]byte(src), nil, map[string]bool{"tag:gone": true})
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	d, errs := Parse(out)
	if len(errs) > 0 || len(d.ConfigSync) != 1 || !reflect.DeepEqual(d.ConfigSync[0], ConfigSyncRule{Dst: []string{"tag:kept"}, Repository: "tag:gone", Branch: "tag:gone"}) {
		t.Fatalf("rewritten %s: %+v %v", out, d.ConfigSync, errs)
	}
}

func TestAllowOtherRepositoryIsATeamsChoice(t *testing.T) {
	src := func(value string) []byte {
		return []byte(`{"config_sync":[{"dst":["machine:*"],"repository":"https://git.example.test/x.git"` + value + `}]}`)
	}
	for value, want := range map[string]string{"": "default", `,"allow_other_repository":true`: "true", `,"allow_other_repository":false`: "false"} {
		d, _, errs := Validate(src(value), team(), Limits{})
		if len(errs) > 0 {
			t.Fatalf("%s: %v", value, errs)
		}
		got := "default"
		if allow := d.ConfigSync[0].AllowOtherRepository; allow != nil {
			got = strconv.FormatBool(*allow)
		}
		if got != want {
			t.Errorf("%q reads as %s", value, got)
		}
	}
	personal := team()
	personal.Team = false
	if _, _, errs := Validate(src(`,"allow_other_repository":false`), personal, Limits{}); !slices.Contains(codes(errs), "/config_sync/0/allow_other_repository team_only") {
		t.Errorf("personal policy: %v", codes(errs))
	}
	if _, errs := Parse(src(`,"allow_other_repository":"no"`)); len(errs) == 0 {
		t.Error("a text was read as a choice")
	}
}
