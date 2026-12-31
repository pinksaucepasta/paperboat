package policy

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestConfigSyncRulesValidateAndPickTheFirstMatch(t *testing.T) {
	src := `{
		"tags": {"tag:prod": ["machine:db1"], "tag:ci": ["machine:runner"]},
		"config_sync": [
			{"dst": ["tag:prod"], "repository": "acme/prod", "branch": "live"},
			{"dst": ["machine:*"], "repository": "dotfiles"},
		]
	}`
	d, _, errs := Validate([]byte(src), team(), Limits{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	r, target, ok := d.ConfigSyncFor([]string{"tag:ci", "tag:prod"})
	if !ok || target != "tag:prod" || r.Repository != "acme/prod" || r.Branch != "live" {
		t.Fatalf("prod machine got %+v %q %v", r, target, ok)
	}
	r, target, ok = d.ConfigSyncFor(nil)
	if !ok || target != "machine:*" || r.Repository != "dotfiles" {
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
			{"dst": ["tag:missing", "machine:db1"], "repository": " "},
			{"dst": [], "repository": "acme/prod", "branch": "a..b"},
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
		"/config_sync/0/repository unknown_repository",
		"/config_sync/1/branch invalid_branch",
		"/config_sync/1/dst required",
		"/config_sync/3/repository unknown_repository",
	}
	if got := codes(errs); !reflect.DeepEqual(got, want) {
		t.Fatalf("compile errors\n got %q\nwant %q", got, want)
	}
}

func TestStartIsATeamsChoice(t *testing.T) {
	src := func(value string) []byte {
		return []byte(`{"config_sync":[{"dst":["machine:*"],"repository":"acme/prod","start":` + value + `}]}`)
	}
	d, _, errs := Validate(src(`"automatic"`), team(), Limits{})
	if len(errs) > 0 || d.ConfigSync[0].Start != "automatic" {
		t.Fatalf("%+v %v", d.ConfigSync, errs)
	}
	for _, value := range []string{`"pull_only"`, `"manual"`, `""`} {
		if _, errs := Parse(src(value)); !slices.Contains(codes(errs), "/config_sync/0/start invalid_start") {
			t.Errorf("%s: %v", value, codes(errs))
		}
	}
	if _, errs := Parse(src(`true`)); len(errs) == 0 {
		t.Error("true was read as a start")
	}
	personal := team()
	personal.Team = false
	if _, _, errs := Validate(src(`"automatic"`), personal, Limits{}); !slices.Contains(codes(errs), "/config_sync/0/start team_only") {
		t.Errorf("personal policy: %v", codes(errs))
	}
}

func TestTheOldSyncSaysWhatToWrite(t *testing.T) {
	_, errs := Parse([]byte(`{"config_sync":[{"dst":["machine:*"],"repository":"acme/prod","sync":"pull_only"}]}`))
	if len(errs) != 1 || !strings.Contains(errs[0].Message, `Write "start": "automatic"`) {
		t.Fatalf("%v", errs)
	}
}

// Two rules for one target would leave the second without effect: the save is refused and names both lines. Rules for
// different tags may meet on one machine, and a stored file stays readable.
func TestOneTargetHasOneConfigSyncRule(t *testing.T) {
	src := func(second string) []byte {
		return []byte("{\"tags\": {\"tag:ci\": [\"machine:db1\"], \"tag:web\": [\"machine:db1\"]}, \"config_sync\": [\n" +
			`{"dst": ["tag:ci"], "repository": "acme/prod"},` + "\n" + `{"dst": ["tag:web", "` + second + `"], "repository": "acme/other"}]}`)
	}
	inv := team()
	inv.Repositories = append(slices.Clone(inv.Repositories), Repository{ID: "r_other", Name: "acme/other"})
	_, _, errs := Validate(src("tag:ci"), inv, Limits{})
	if !slices.Contains(codes(errs), "/config_sync/1/dst/1 duplicate_target") || !strings.Contains(errs[0].Message, "line 3, ") || !strings.Contains(errs[0].Message, "line 2 already chooses a repository for tag:ci") {
		t.Fatalf("%v", errs)
	}
	if _, errs := Parse(src("tag:ci")); len(errs) != 0 {
		t.Fatalf("a stored file is not readable any more: %v", errs)
	}
	if _, _, errs := Validate(src("machine:*"), inv, Limits{}); len(errs) != 0 {
		t.Fatalf("two tags of one machine: %v", errs)
	}
}

// Removing a tag drops the config_sync rules that only targeted it; repository names are never
// treated as references to people or machines.
func TestRewriteDropsConfigSyncRulesThatLostTheirTargets(t *testing.T) {
	src := `{"config_sync": [
		{"dst": ["tag:gone"], "repository": "acme/prod"},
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
		return []byte(`{"config_sync":[{"dst":["machine:*"],"repository":"acme/prod"` + value + `}]}`)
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
