package policy

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// team is a team workspace: ana owns it, bo is an admin, cy a member. db1 and runner are
// team machines, web1 is cy's personal machine shared into the team, p1 a preview on web1.
func team() Inventory {
	return Inventory{
		Team:   true,
		TeamID: "acme",
		Members: []Member{
			{AccountID: "ana", Email: "ana@example.test", Role: "owner"},
			{AccountID: "bo", Email: "bo@example.test", Role: "admin"},
			{AccountID: "cy", Email: "Cy@example.test", Role: "member"},
		},
		Machines: []Machine{
			{ID: "m-db1", Alias: "db1"},
			{ID: "m-runner", Alias: "runner"},
			{ID: "m-web1", Alias: "web1", PersonalOwner: "cy"},
		},
		Resources: []Resource{{Kind: "preview", ID: "pv-1", Name: "p1", MachineID: "m-web1", Owner: "cy"}},
		// bo published a LAN host through db1, cy a LAN range through web1, ana a name for a port of runner.
		Services: []Service{
			{ID: "sv-nas", Name: "nas", MachineID: "m-db1", Kind: "host", Publisher: "bo"},
			{ID: "sv-lan", Name: "lan", MachineID: "m-web1", Kind: "subnet", Publisher: "cy"},
			{ID: "sv-app", Name: "app", MachineID: "m-runner", Kind: "port", Publisher: "ana"},
		},
	}
}

func personal() Inventory {
	return Inventory{
		Members:  []Member{{AccountID: "ana", Email: "ana@example.test", Role: "owner"}},
		Machines: []Machine{{ID: "m-laptop", Alias: "laptop", PersonalOwner: "ana"}, {ID: "m-ci", Alias: "ci", PersonalOwner: "ana"}},
	}
}

func mustCompile(t *testing.T, src string, inv Inventory) Compiled {
	t.Helper()
	_, c, errs := Validate([]byte(src), inv, Limits{})
	if len(errs) > 0 {
		t.Fatalf("Validate: %v", errs)
	}
	return c
}

func machine(id string) Target { return Target{Kind: "machine", ID: id} }

func codes(errs Errors) []string {
	var out []string
	for _, e := range errs {
		out = append(out, e.Path+" "+e.Code)
	}
	return out
}

func TestParseReportsShapeErrorsWithPaths(t *testing.T) {
	src := `{
		// comments and trailing commas are fine
		"rules": [
			{"src": ["role:member"], "dst": "machine:db1", "allow": ["exec"], "extra": 1,},
			{"src": [], "dst": [], "allow": ["exec"], "deny": ["exec"]},
			{"src": ["*"]},
			{"src": ["*"], "dst": ["tag:x"], "allow": ["private_access"], "ports": [0, "9-3", 22, "80-90"]},
		],
		"tags": {"tag:a": [], "tag:a": []},
		"surprise": true,
	}`
	_, errs := Parse([]byte(src))
	want := []string{
		"/rules/0/dst wrong_type",
		"/rules/0/extra unknown_field",
		"/rules/1 allow_or_deny",
		"/rules/2 allow_or_deny",
		"/rules/2/dst required",
		"/rules/3/ports/0 invalid_port",
		"/rules/3/ports/1 invalid_port",
		"/surprise unknown_field",
		"/tags/tag:a duplicate_key",
	}
	if got := codes(errs); !reflect.DeepEqual(got, want) {
		t.Fatalf("errors\n got %q\nwant %q", got, want)
	}
	_, again := Parse([]byte(src))
	if !reflect.DeepEqual(errs, again) {
		t.Fatal("the same file gave a different error list")
	}
}

func TestParseRejectsSyntax(t *testing.T) {
	_, errs := Parse([]byte(`{"rules": [`))
	if len(errs) != 1 || errs[0].Code != "syntax" || errs[0].Path != "" {
		t.Fatalf("got %v", errs)
	}
}

func TestCompileChecksNamesAgainstTheWorkspace(t *testing.T) {
	src := `{
		"groups": {"group:ops": ["user:nobody@example.test"], "oncall": []},
		"tags": {"tag:prod": ["machine:db9", "machine:*"]},
		"rules": [
			{"src": ["group:nope", "role:boss", "bo@example.test"], "dst": ["tag:missing"], "allow": ["exec"]},
			{"src": ["*"], "dst": ["machine:db1", "env:team"], "allow": ["exec"]},
			{"src": ["*"], "dst": ["preview:p1"], "allow": ["terminal", "teleport"]},
			{"src": ["*"], "dst": ["machine:db1"], "allow": ["exec"], "ports": [22]},
		]
	}`
	d, errs := Parse([]byte(src))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	_, errs = Compile(d, team(), Limits{})
	want := []string{
		"/groups/group:ops/0 unknown_user",
		"/groups/oncall invalid_name",
		"/rules/0/dst/0 unknown_tag",
		"/rules/0/src/0 unknown_group",
		"/rules/0/src/1 unknown_role",
		"/rules/0/src/2 invalid_subject",
		"/rules/1/dst/1 mixed_targets",
		"/rules/2/allow/0 action_not_for_target",
		"/rules/2/allow/1 unknown_action",
		"/rules/3/ports ports_need_private_access",
		"/tags/tag:prod/0 unknown_machine",
		"/tags/tag:prod/1 not_allowed_in_tag",
	}
	if got := codes(errs); !reflect.DeepEqual(got, want) {
		t.Fatalf("errors\n got %q\nwant %q", got, want)
	}
}

func TestTeamOnlyFieldsAreRefusedInAPersonalWorkspace(t *testing.T) {
	d, _ := Parse([]byte(`{"allow_private_access": true, "rules": [{"src": ["*"], "dst": ["env:team"], "allow": ["env_read"]}]}`))
	_, errs := Compile(d, personal(), Limits{})
	if got := codes(errs); !reflect.DeepEqual(got, []string{"/allow_private_access team_only", "/rules/0/dst/0 team_only"}) {
		t.Fatalf("got %q", got)
	}
}

func TestLimits(t *testing.T) {
	_, _, errs := Validate([]byte(`{"rules": []}`), team(), Limits{MaxBytes: 4})
	if len(errs) != 1 || errs[0].Code != "too_large" {
		t.Fatalf("got %v", errs)
	}
	d, _ := Parse([]byte(`{"tags": {"tag:a": ["machine:db1", "machine:runner"]}, "rules": [{"src": ["*"], "dst": ["tag:a"], "allow": ["exec"]}, {"src": ["*"], "dst": ["tag:a"], "allow": ["files"]}]}`))
	_, errs = Compile(d, team(), Limits{MaxRules: 1, MaxEntriesPerList: 1})
	if got := codes(errs); !reflect.DeepEqual(got, []string{"/rules limit", "/tags/tag:a limit"}) {
		t.Fatalf("got %q", got)
	}
}

func TestPlanExampleCompilesAndDecides(t *testing.T) {
	c := mustCompile(t, `{
		"allow_private_access": true,
		"groups": {"group:oncall": ["user:cy@example.test"]},
		"tags": {"tag:prod": ["machine:db1"], "tag:ci": ["machine:runner"]},
		"rules": [
			{"src": ["role:member"], "dst": ["tag:ci"], "allow": ["terminal", "exec", "files"]},
			{"src": ["group:oncall"], "dst": ["tag:prod"], "allow": ["*"]},
			{"src": ["group:oncall"], "dst": ["tag:prod"], "allow": ["private_access"], "ports": [5432]},
			{"src": ["*"], "dst": ["tag:prod"], "deny": ["managed_ssh"], "note": "no SSH on prod"},
			{"src": ["group:oncall"], "dst": ["env:team"], "allow": ["env_read"]},
		],
		"tests": [
			{"src": "user:cy@example.test", "dst": "machine:db1", "allow": ["exec", "private_access:5432", "private_access:2000"], "deny": ["managed_ssh", "private_access:22"]},
			{"src": "user:bo@example.test", "dst": "machine:runner", "allow": ["exec"], "deny": ["managed_ssh"]},
			{"src": "user:bo@example.test", "dst": "machine:db1", "deny": ["exec"]},
			{"src": "user:cy@example.test", "dst": "env:team", "allow": ["env_read"], "deny": ["env_write"]},
		],
	}`, team())
	d := c.Decide("cy", machine("m-db1"), ActionManagedSSH, 0)
	if d.Allowed || d.Reason != "denied_by_rule" || !slices.Equal(d.Rules, []string{"/rules/3"}) {
		t.Fatalf("deny must win and name its rule: %+v", d)
	}
	d = c.Decide("cy", machine("m-db1"), ActionExec, 0)
	if !d.Allowed || !slices.Equal(d.Rules, []string{"/rules/1"}) {
		t.Fatalf("got %+v", d)
	}
	if d := c.Decide("cy", machine("m-db1"), ActionPrivateAccess, 0); !d.Allowed || !slices.Equal(d.Rules, []string{"/rules/1", "/rules/2"}) {
		t.Fatalf("got %+v", d)
	}
}

func TestDefaultDenyAndNoImpliedInspector(t *testing.T) {
	c := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:web1"], "allow": ["preview_manage"]}]}`, team())
	pv := Target{Kind: "preview", ID: "pv-1"}
	if d := c.Decide("bo", pv, ActionInspect, 0); d.Allowed || d.Reason != "no_rule" {
		t.Fatalf("preview_manage must not imply inspect: %+v", d)
	}
	if d := c.Decide("bo", machine("m-db1"), ActionTerminal, 0); d.Allowed || d.Reason != "no_rule" {
		t.Fatalf("default deny: %+v", d)
	}
	if d := c.Decide("stranger", machine("m-db1"), ActionTerminal, 0); d.Allowed || d.Reason != "unknown_subject" {
		t.Fatalf("got %+v", d)
	}
}

func TestDenyBeatsOwnerOnTheirMachine(t *testing.T) {
	c := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:laptop"], "deny": ["terminal", "exec"]}]}`, personal())
	if d := c.Decide("ana", machine("m-laptop"), ActionTerminal, 0); d.Allowed || d.Reason != "denied_by_rule" {
		t.Fatalf("a deny turns the service off for the owner too: %+v", d)
	}
	if d := c.Decide("ana", machine("m-laptop"), ActionFiles, 0); !d.Allowed || d.Reason != "owner" {
		t.Fatalf("a service the policy does not deny stays the owner's: %+v", d)
	}
}

// A deny on some ports takes those ports from the owner, and saving it lists the change.
func TestOwnerPartialPortDeny(t *testing.T) {
	before := mustCompile(t, `{"rules": []}`, personal())
	c := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:laptop"], "deny": ["private_access"], "ports": [5432]}]}`, personal())
	if d := c.Decide("ana", machine("m-laptop"), ActionPrivateAccess, 5432); d.Allowed {
		t.Fatalf("the owner keeps a denied port: %+v", d)
	}
	if d := c.Decide("ana", machine("m-laptop"), ActionPrivateAccess, 22); !d.Allowed {
		t.Fatalf("the owner loses a port nobody denied: %+v", d)
	}
	if d := c.Decide("ana", machine("m-laptop"), ActionPrivateAccess, 0); !d.Allowed {
		t.Fatalf("some port stays open: %+v", d)
	}
	if got := Changes(before, c); len(got) != 2 || got[0].Change != "lost" || got[1].Ports != "1-5431,5433-65535" {
		t.Fatalf("changes=%+v", got)
	}
}

// Saving a deny that takes the owner's terminal away lists that loss, so the save asks to confirm it.
func TestChangesListTheOwnerLosingAServiceToADeny(t *testing.T) {
	before := mustCompile(t, `{"rules": []}`, personal())
	after := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:laptop"], "deny": ["terminal"]}]}`, personal())
	got := Changes(before, after)
	if len(got) != 1 || got[0].Change != "lost" || got[0].Action != ActionTerminal || got[0].Reason != "owner" {
		t.Fatalf("changes=%+v", got)
	}
	if back := Changes(after, before); len(back) != 1 || back[0].Change != "gained" {
		t.Fatalf("removing the deny gives it back: %+v", back)
	}
}

// A service a shared machine's own personal policy turns off is off in the team too, whatever the team grants.
func TestTeamDecideSeesTheMachinesOwnOff(t *testing.T) {
	inv := team()
	inv.Machines[2].Off = []string{ActionTerminal}
	c := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:web1"], "allow": ["terminal", "files"]}]}`, inv)
	if d := c.Decide("bo", machine("m-web1"), ActionTerminal, 0); d.Allowed {
		t.Fatalf("the machine's own deny beats a team grant: %+v", d)
	}
	if d := c.Decide("bo", machine("m-web1"), ActionFiles, 0); !d.Allowed {
		t.Fatalf("a service the machine keeps on follows the team rule: %+v", d)
	}
}

func TestTeamOwnershipGivesOnlyInspectorRights(t *testing.T) {
	c := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:*"], "deny": ["inspect", "replay"]}]}`, team())
	pv := Target{Kind: "preview", ID: "pv-1"}
	if d := c.Decide("cy", pv, ActionReplay, 0); !d.Allowed || d.Reason != "owner" {
		t.Fatalf("the preview owner may always replay: %+v", d)
	}
	if d := c.Decide("cy", machine("m-web1"), ActionTerminal, 0); d.Allowed {
		t.Fatalf("in a team workspace a shared machine's owner needs a rule like everyone else (today's behaviour): %+v", d)
	}
	if d := c.Decide("bo", pv, ActionInspect, 0); d.Allowed || d.Reason != "denied_by_rule" {
		t.Fatalf("a deny on the machine covers its previews: %+v", d)
	}
}

func TestMachineInspectRuleCoversItsPreviews(t *testing.T) {
	c := mustCompile(t, `{"rules": [{"src": ["user:bo@example.test"], "dst": ["machine:web1"], "allow": ["inspect"]}]}`, team())
	pv := Target{Kind: "preview", ID: "pv-1"}
	if d := c.Decide("bo", pv, ActionInspect, 0); !d.Allowed || !slices.Equal(d.Rules, []string{"/rules/0"}) {
		t.Fatalf("got %+v", d)
	}
	if d := c.Decide("bo", pv, ActionReplay, 0); d.Allowed {
		t.Fatalf("inspect must not imply replay: %+v", d)
	}
}

func TestPrivateAccessPortsAndTeamSwitch(t *testing.T) {
	src := `{%s "rules": [
		{"src": ["*"], "dst": ["machine:db1"], "allow": ["private_access"]},
		{"src": ["*"], "dst": ["machine:db1"], "allow": ["private_access"], "ports": [22]},
		{"src": ["*"], "dst": ["machine:db1"], "deny": ["private_access"], "ports": ["3000-3999"]},
	]}`
	off := mustCompile(t, strings.Replace(src, "%s", "", 1), team())
	if d := off.Decide("cy", machine("m-db1"), ActionPrivateAccess, 8080); d.Allowed || d.Reason != "private_access_off" {
		t.Fatalf("allow_private_access defaults to false in a team: %+v", d)
	}
	if len(off.Enforced()) != 0 {
		t.Fatalf("enforced grants must drop private_access when the team switch is off: %v", off.Enforced())
	}
	on := mustCompile(t, strings.Replace(src, "%s", `"allow_private_access": true,`, 1), team())
	for port, want := range map[int]string{22: "rule", 80: "rule", 443: "rule", 500: "port_not_allowed", 3500: "denied_by_rule", 8080: "rule"} {
		if d := on.Decide("cy", machine("m-db1"), ActionPrivateAccess, port); d.Reason != want {
			t.Fatalf("port %d: got %+v, want %s", port, d, want)
		}
	}
	g := on.Enforced()[0]
	if got := portsLabel(g.Ports); got != "22,80,443,1024-2999,4000-65535" {
		t.Fatalf("ports %s", got)
	}
}

func TestRecipeReachNarrowsItsCreator(t *testing.T) {
	inv := personal()
	inv.Recipes = []Recipe{{ID: "recipe-agent", Creator: "ana", Reach: []ScopeEntry{{Dst: []string{"tag:ci"}, Allow: []string{"exec"}}}}, {ID: "recipe-ci", Creator: "ana"}}
	c := mustCompile(t, `{"tags": {"tag:ci": ["machine:ci"]}}`, inv)
	if d := c.DecideRecipe("recipe-agent", "ana", machine("m-ci"), ActionExec, 0); !d.Allowed {
		t.Fatalf("the reach allows exec on tag:ci: %+v", d)
	}
	for _, q := range []struct {
		recipe string
		target Target
		action string
	}{{"recipe-agent", machine("m-ci"), ActionTerminal}, {"recipe-agent", machine("m-laptop"), ActionExec}, {"recipe-ci", machine("m-laptop"), ActionExec}} {
		if d := c.DecideRecipe(q.recipe, "ana", q.target, q.action, 0); d.Allowed || d.Reason != "outside_recipe_reach" {
			t.Fatalf("%s %v %s: %+v", q.recipe, q.target, q.action, d)
		}
	}
	untagged := mustCompile(t, `{}`, inv)
	if d := untagged.DecideRecipe("recipe-agent", "ana", machine("m-ci"), ActionExec, 0); d.Allowed {
		t.Fatalf("a reach whose tag is gone matches nothing: %+v", d)
	}
	if errs := untagged.ValidateScope(inv.Recipes[0].Reach); len(errs) != 0 {
		t.Fatalf("a recipe may reach a tag no machine carries yet: %v", errs)
	}
}

func TestRecipeReachNeverExceedsCreator(t *testing.T) {
	inv := team()
	inv.Recipes = []Recipe{{ID: "recipe", Creator: "bo", Reach: []ScopeEntry{{Dst: []string{"machine:*"}, Allow: []string{"*"}}}}}
	c := mustCompile(t, `{"rules": [{"src": ["role:admin"], "dst": ["machine:runner"], "allow": ["exec"]}]}`, inv)
	if d := c.DecideRecipe("recipe", "bo", machine("m-db1"), ActionExec, 0); d.Allowed {
		t.Fatalf("got %+v", d)
	}
	if d := c.DecideRecipe("recipe", "bo", machine("m-runner"), ActionExec, 0); !d.Allowed {
		t.Fatalf("got %+v", d)
	}
}

func TestFailingTestBlocksAndNamesTheEntry(t *testing.T) {
	_, _, errs := Validate([]byte(`{
		"rules": [{"src": ["user:bo@example.test"], "dst": ["machine:db1"], "allow": ["exec"]}],
		"tests": [
			{"src": "user:bo@example.test", "dst": "machine:db1", "allow": ["exec", "terminal"], "deny": ["files", "exec"]},
			{"src": "user:zed@example.test", "dst": "machine:nope", "allow": ["warp"]},
		]
	}`), team(), Limits{})
	want := []string{"/tests/0/allow/1 test_failed", "/tests/0/deny/1 test_failed", "/tests/1/dst unknown_target", "/tests/1/src unknown_subject"}
	if got := codes(errs); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if !strings.Contains(errs[1].Message, "allowed by /rules/0") {
		t.Fatalf("a failed test explains the decision: %s", errs[1].Message)
	}
}

func TestChangesListsGainedAndLost(t *testing.T) {
	before := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:db1"], "allow": ["exec", "terminal"]}]}`, team())
	after := mustCompile(t, `{"rules": [
		{"src": ["*"], "dst": ["machine:db1"], "allow": ["exec", "terminal"]},
		{"src": ["user:cy@example.test"], "dst": ["machine:db1"], "deny": ["terminal"]},
		{"src": ["user:bo@example.test"], "dst": ["machine:runner"], "allow": ["files"]},
	]}`, team())
	var got []string
	for _, ch := range Changes(before, after) {
		got = append(got, ch.Change+" "+ch.Subject+" "+ch.Target+" "+ch.Action)
	}
	want := []string{"gained user:bo@example.test machine:runner files", "lost user:cy@example.test machine:db1 terminal"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if len(Changes(after, after)) != 0 {
		t.Fatal("no change, no entries")
	}
}

func TestWhoCanAndWhatCan(t *testing.T) {
	c := mustCompile(t, `{"rules": [{"src": ["role:admin"], "dst": ["machine:db1"], "allow": ["exec"]}]}`, team())
	var who []string
	for _, a := range c.WhoCan(machine("m-db1"), ActionExec) {
		who = append(who, a.Subject)
	}
	if !reflect.DeepEqual(who, []string{"user:ana@example.test", "user:bo@example.test"}) {
		t.Fatalf("got %q", who)
	}
	what := c.WhatCan("cy")
	if len(what) != 3 || what[0].Reason != "owner" || what[0].Action != ActionInspect || what[2].Target != "service:web1/lan" {
		t.Fatalf("cy owns web1 and published its lan, so inspect/replay and that service only: %+v", what)
	}
}

func TestSameAliasNeedsTheOwnerQualifiedName(t *testing.T) {
	inv := team()
	inv.Machines = append(inv.Machines, Machine{ID: "m-web1b", Alias: "web1", PersonalOwner: "bo"})
	d, _ := Parse([]byte(`{"rules": [{"src": ["*"], "dst": ["machine:web1"], "allow": ["exec"]}]}`))
	if _, errs := Compile(d, inv, Limits{}); len(errs) != 1 || errs[0].Code != "ambiguous_machine" {
		t.Fatalf("got %v", errs)
	}
	c := mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:Bo@example.test/web1"], "allow": ["exec"]}]}`, inv)
	if d := c.Decide("ana", machine("m-web1b"), ActionExec, 0); !d.Allowed {
		t.Fatalf("got %+v", d)
	}
	if got := inv.MachineName("m-web1"); got != "cy@example.test/web1" {
		t.Fatalf("name %q", got)
	}
	if got := inv.MachineName("m-db1"); got != "db1" {
		t.Fatalf("name %q", got)
	}
	inv.Machines = append(inv.Machines, Machine{ID: "m-db1b", Alias: "db1", PersonalOwner: "bo"})
	c = mustCompile(t, `{"rules": [{"src": ["*"], "dst": ["machine:db1"], "allow": ["exec"]}]}`, inv)
	if d := c.Decide("ana", machine("m-db1"), ActionExec, 0); !d.Allowed || c.Decide("ana", machine("m-db1b"), ActionExec, 0).Allowed {
		t.Fatal("the team-owned machine keeps the plain alias")
	}
	if inv.MachineName("m-db1") != "db1" || inv.MachineName("m-db1b") != "bo@example.test/db1" {
		t.Fatal(inv.MachineName("m-db1"), inv.MachineName("m-db1b"))
	}
	names := inv.MachineNames()
	if len(names) != len(inv.Machines) {
		t.Fatalf("MachineNames has %d machines, the inventory %d", len(names), len(inv.Machines))
	}
	for _, m := range inv.Machines {
		if names[m.ID] != inv.MachineName(m.ID) {
			t.Fatalf("MachineNames[%s] = %q, MachineName %q", m.ID, names[m.ID], inv.MachineName(m.ID))
		}
	}
}

func TestPortRangeJSONRoundTrip(t *testing.T) {
	var got []PortRange
	if err := json.Unmarshal([]byte(`[22, "8000-8100"]`), &got); err != nil || len(got) != 2 || got[1].To != 8100 {
		t.Fatal(got, err)
	}
	out, _ := json.Marshal(got)
	if string(out) != `[22,"8000-8100"]` {
		t.Fatal(string(out))
	}
	if err := json.Unmarshal([]byte(`[0]`), &got); err == nil {
		t.Fatal("port 0 accepted")
	}
}

func TestExactRolesMatchOnlyThatRole(t *testing.T) {
	inv := team()
	inv.Members = append(inv.Members, Member{AccountID: "di", Email: "di@example.test", Role: "billing"})
	c := mustCompile(t, `{"rules": [{"src": ["role:billing"], "dst": ["machine:db1"], "allow": ["exec"]}]}`, inv)
	for account, want := range map[string]bool{"di": true, "ana": false, "bo": false, "cy": false} {
		if got := c.Decide(account, machine("m-db1"), ActionExec, 0).Allowed; got != want {
			t.Errorf("%s: %v", account, got)
		}
	}
	for _, r := range []struct {
		name, role string
		want       bool
	}{{"member", "billing", true}, {"admin", "owner", true}, {"admin", "billing", false}, {"owner", "admin", false}, {"auditor", "auditor", true}} {
		if RoleMatches(r.name, r.role) != r.want {
			t.Errorf("RoleMatches(%s, %s)", r.name, r.role)
		}
	}
}

func TestTeamOwnerKeepsTeamENVAgainstAnyDeny(t *testing.T) {
	c := mustCompile(t, `{"rules": [
		{"src": ["*"], "dst": ["env:team"], "deny": ["env_read", "env_write"]},
		{"src": ["role:admin"], "dst": ["env:team"], "allow": ["env_read", "env_write"]},
	]}`, team())
	env := Target{Kind: "env", ID: "acme"}
	for _, action := range []string{ActionENVRead, ActionENVWrite} {
		if d := c.Decide("ana", env, action, 0); !d.Allowed || d.Reason != "owner" {
			t.Fatalf("the team owner keeps the team ENV (%s): %+v", action, d)
		}
		if d := c.Decide("bo", env, action, 0); d.Allowed || d.Reason != "denied_by_rule" {
			t.Fatalf("an admin follows the rules (%s): %+v", action, d)
		}
	}
}

func TestChangesNeverListTheOwnerGuardrail(t *testing.T) {
	before := mustCompile(t, `{"rules": [{"src": ["role:admin"], "dst": ["env:team"], "allow": ["env_read", "env_write"]}]}`, team())
	after := mustCompile(t, `{"rules": []}`, team())
	var got []string
	for _, c := range Changes(before, after) {
		got = append(got, c.Change+" "+c.Subject+" "+c.Action)
	}
	want := []string{"lost user:bo@example.test env_read", "lost user:bo@example.test env_write"}
	if !slices.Equal(got, want) {
		t.Fatalf("the owner keeps the team ENV, so only the admin loses it: %q", got)
	}
}

func TestRecordingActionsNeedAnExplicitTeamRule(t *testing.T) {
	c := mustCompile(t, `{"tags": {"tag:prod": ["machine:db1"]}, "rules": [
		{"src": ["*"], "dst": ["machine:*"], "allow": ["*"]},
		{"src": ["role:member"], "dst": ["tag:prod"], "allow": ["record"]},
		{"src": ["user:bo@example.test"], "dst": ["tag:prod"], "deny": ["record"]},
		{"src": ["user:cy@example.test"], "dst": ["machine:db1"], "allow": ["recording_view"]}]}`, team())
	if d := c.Decide("cy", machine("m-db1"), ActionRecord, 0); !d.Allowed || !slices.Equal(d.Rules, []string{"/rules/1"}) {
		t.Fatalf("record rule: %+v", d)
	}
	if d := c.Decide("bo", machine("m-db1"), ActionRecord, 0); d.Allowed || d.Reason != "denied_by_rule" {
		t.Fatalf("a deny exempts: %+v", d)
	}
	if d := c.Decide("cy", machine("m-runner"), ActionRecord, 0); d.Allowed {
		t.Fatalf("* must not include record: %+v", d)
	}
	for _, who := range []string{"ana", "bo", "cy"} { // owner, admin, member: all covered by the * rule
		if d := c.Decide(who, machine("m-runner"), ActionRecordingView, 0); d.Allowed {
			t.Fatalf("* must not let %s replay: %+v", who, d)
		}
	}
	admins := mustCompile(t, `{"rules": [{"src": ["role:admin"], "dst": ["machine:*"], "allow": ["*"]}, {"src": ["*"], "dst": ["machine:*"], "deny": ["*"]}]}`, team())
	if d := admins.Decide("bo", machine("m-db1"), ActionRecordingView, 0); d.Allowed || d.Reason != "no_rule" {
		t.Fatalf("role:admin with * must not replay: %+v", d)
	}
	if d := c.Decide("ana", machine("m-db1"), ActionRecordingView, 0); d.Allowed {
		t.Fatalf("the owner needs a rule to replay: %+v", d)
	}
	if d := c.Decide("cy", machine("m-web1"), ActionRecordingView, 0); d.Allowed {
		t.Fatalf("a shared machine's owner needs a rule to replay: %+v", d)
	}
	if d := c.Decide("cy", machine("m-db1"), ActionRecordingView, 0); !d.Allowed {
		t.Fatalf("recording_view rule: %+v", d)
	}
	d, _ := Parse([]byte(`{"rules": [{"src": ["*"], "dst": ["machine:laptop"], "allow": ["record"]}, {"src": ["*"], "dst": ["env:team"], "allow": ["recording_view"]}]}`))
	_, errs := Compile(d, personal(), Limits{})
	if got := codes(errs); !slices.Contains(got, "/rules/0/allow/0 team_only") {
		t.Fatalf("record in a personal workspace: %q", got)
	}
	_, errs = Compile(d, team(), Limits{})
	if got := codes(errs); !slices.Contains(got, "/rules/1/allow/0 action_not_for_target") {
		t.Fatalf("recording_view on env: %q", got)
	}
}

func TestScopedAPITokenNarrowsItsCreator(t *testing.T) {
	inv := personal()
	inv.Tokens = []Token{{ID: "tok-ci", Creator: "ana", Scope: []ScopeEntry{{Dst: []string{"tag:ci"}, Allow: []string{"exec"}}}}}
	c := mustCompile(t, `{"tags": {"tag:ci": ["machine:ci"]}}`, inv)
	if d := c.DecideToken("tok-ci", "ana", machine("m-ci"), ActionExec, 0); !d.Allowed {
		t.Fatalf("the scope allows exec on tag:ci: %+v", d)
	}
	for _, q := range []struct {
		target Target
		action string
	}{{machine("m-ci"), ActionTerminal}, {machine("m-laptop"), ActionExec}} {
		if d := c.DecideToken("tok-ci", "ana", q.target, q.action, 0); d.Allowed || d.Reason != "outside_token_scope" {
			t.Fatalf("%v %s: %+v", q.target, q.action, d)
		}
	}
	if d := c.DecideToken("tok-unscoped", "ana", machine("m-laptop"), ActionTerminal, 0); !d.Allowed {
		t.Fatalf("an unscoped token acts as its creator: %+v", d)
	}
	untagged := mustCompile(t, `{}`, inv)
	if d := untagged.DecideToken("tok-ci", "ana", machine("m-ci"), ActionExec, 0); d.Allowed {
		t.Fatalf("a scope whose tag is gone matches nothing: %+v", d)
	}
	if errs := untagged.ValidateTokenScope(inv.Tokens[0].Scope); len(errs) != 1 || errs[0].Code != "unknown_tag" {
		t.Fatalf("creating a token with an unknown tag is refused: %v", errs)
	}
}

// A workspace that sets nothing gets public; each kind is set on its own.
func TestDefaultAccess(t *testing.T) {
	for src, want := range map[string]DefaultAccess{
		`{}`: {Previews: AccessPublic, Tunnels: AccessPublic},
		`{"default_access": {"previews": "private"}}`:                    {Previews: AccessPrivate, Tunnels: AccessPublic},
		`{"default_access": {"previews": "team", "tunnels": "private"}}`: {Previews: AccessTeam, Tunnels: AccessPrivate},
	} {
		d, errs := Parse([]byte(src))
		if len(errs) > 0 || d.Defaults() != want {
			t.Errorf("%s: %+v %v, want %+v", src, d.Defaults(), errs, want)
		}
	}
}

// A workspace that sets nothing may share a recording with anyone.
func TestRecordingShares(t *testing.T) {
	for src, want := range map[string]string{
		`{}`:                              RecordingSharingAnyone,
		`{"recording_sharing": "emails"}`: RecordingSharingEmails,
		`{"recording_sharing": "off"}`:    RecordingSharingOff,
	} {
		d, errs := Parse([]byte(src))
		if len(errs) > 0 || d.RecordingShares() != want {
			t.Errorf("%s: %q %v, want %q", src, d.RecordingShares(), errs, want)
		}
	}
}

// The rules that name a preview apply to the tunnel it was made permanent as, a deny over a broader allow above all.
func TestPreviewRulesApplyToThePermanentTunnel(t *testing.T) {
	inv := team()
	inv.Resources = append(inv.Resources, Resource{Kind: "tunnel", ID: "tn-1", Name: "api", MachineID: "m-web1", Owner: "cy", MadeFrom: "pv-1"},
		Resource{Kind: "tunnel", ID: "tn-2", Name: "other", MachineID: "m-web1", Owner: "cy"})
	allow := `{"src": ["user:bo@example.test"], "dst": ["%s"], "allow": ["inspect", "replay"]}`
	deny := `{"src": ["user:bo@example.test"], "dst": ["preview:p1"], "deny": ["inspect", "replay"]}`
	for _, action := range []string{"inspect", "replay"} {
		for _, broad := range []string{"machine:*", "machine:web1", "tunnel:api"} {
			c := mustCompile(t, `{"rules": [`+strings.Replace(allow, "%s", broad, 1)+`, `+deny+`]}`, inv)
			if c.Decide("bo", Target{Kind: "tunnel", ID: "tn-1"}, action, 0).Allowed {
				t.Errorf("%s over %s: the deny on the preview is lost on its tunnel", action, broad)
			}
			if broad != "tunnel:api" && !c.Decide("bo", Target{Kind: "tunnel", ID: "tn-2"}, action, 0).Allowed {
				t.Errorf("%s over %s: the deny reached another tunnel", action, broad)
			}
		}
		c := mustCompile(t, `{"rules": [`+strings.Replace(allow, "%s", "preview:p1", 1)+`]}`, inv)
		if !c.Decide("bo", Target{Kind: "tunnel", ID: "tn-1"}, action, 0).Allowed || c.Decide("bo", Target{Kind: "tunnel", ID: "tn-2"}, action, 0).Allowed {
			t.Errorf("%s: an allow on the preview applies to its tunnel and to no other", action)
		}
	}
	// What is shown to a person names the tunnel, whichever of the two names the rule has, and never the old preview.
	onTunnel := `{"src": ["user:bo@example.test"], "dst": ["tunnel:api"], "allow": ["inspect"]}`
	onPreview := `{"src": ["user:bo@example.test"], "dst": ["preview:p1"], "allow": ["inspect"]}`
	denied := `{"src": ["user:bo@example.test"], "dst": ["preview:p1"], "deny": ["inspect"]}`
	none := mustCompile(t, `{"rules": []}`, inv)
	inspects := func(c Compiled) (out []string) {
		for _, a := range c.WhatCan("bo") {
			if a.Action == "inspect" {
				out = append(out, a.Target)
			}
		}
		return out
	}
	for _, allow := range []string{onTunnel, onPreview, onTunnel + "," + onPreview} {
		c := mustCompile(t, `{"rules": [`+allow+`]}`, inv)
		if what := inspects(c); !slices.Equal(what, []string{"tunnel:api"}) {
			t.Errorf("%s: what bo can do = %+v", allow, what)
		}
		closed := mustCompile(t, `{"rules": [`+allow+`,`+denied+`]}`, inv)
		if what := inspects(closed); len(what) != 0 {
			t.Errorf("%s: denied, but shown as allowed: %+v", allow, what)
		}
		for _, after := range []Compiled{none, closed} {
			if got := Changes(c, after); len(got) != 1 || got[0].Change != "lost" || got[0].Target != "tunnel:api" {
				t.Errorf("%s: the change to confirm = %+v", allow, got)
			}
		}
	}
}
