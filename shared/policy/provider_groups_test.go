package policy

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// company is team with groups of its sign-in provider: bo and cy are in Eng Team, cy in it-ops.
func company() Inventory {
	inv := team()
	inv.Domains = []string{"acme.test", "acme-corp.test"}
	inv.ProviderGroups = []ProviderGroup{{ID: "scg_1", Name: "Eng Team", Accounts: []string{"bo", "cy"}}, {ID: "scg_2", Name: "it-ops", Accounts: []string{"cy"}}, {ID: "scg_3", Name: "sales@acme.test"}}
	for i, by := range []string{"ana", "bo", "cy"} {
		inv.Machines[i].AddedBy = by
	}
	return inv
}

const companyFile = `{
  // who builds
  "rules": [
    {"src": ["group:Eng Team@acme.test"], "dst": ["machine:db1"], "allow": ["exec", "files"]},
    {"src": ["group:it-ops@acme.test"], "dst": ["machine:db1"], "deny": ["files"]},
    {"src": ["user:ana@example.test"], "dst": ["added-by:group:Eng Team@acme.test"], "deny": ["files"]}],
  "approve_new_machines": {"except": ["group:it-ops@acme.test"]},
  "config_sync": [{"dst": ["added-by:group:it-ops@acme.test"], "repository": "acme/prod"}],
  "tests": [{"src": "user:bo@example.test", "dst": "machine:db1", "allow": ["exec", "files"]}, {"src": "user:cy@example.test", "dst": "machine:db1", "allow": ["exec"], "deny": ["files"]}]}`

func TestProviderGroupsGiveAndDeny(t *testing.T) {
	inv := company()
	c := mustCompile(t, companyFile, inv)
	if c.Decide("ana", machine("m-web1"), "exec", 0).Allowed {
		t.Error("somebody in no group got access")
	}
	stored := c.Store()
	if want := map[string][]string{"group:#scg_1 Eng Team@acme.test": {"bo", "cy"}, "group:#scg_2 it-ops@acme.test": {"cy"}}; !reflect.DeepEqual(stored.Groups, want) {
		t.Errorf("stored %v", stored.Groups)
	}
	if !slices.Equal(stored.ApproveExcept, []string{"cy"}) || !slices.Equal(stored.Tags["added-by:group:#scg_1 Eng Team@acme.test"], []string{"m-runner", "m-web1"}) {
		t.Errorf("stored %v %v", stored.ApproveExcept, stored.Tags)
	}
	internal, err := Internalize([]byte(companyFile), inv)
	if err != nil || strings.Contains(string(internal), `"group:Eng`) || !strings.Contains(string(internal), `"added-by:group:#scg_2 it-ops@acme.test"`) {
		t.Fatalf("internalized %v: %s", err, internal)
	}
	if out, err := Externalize(internal, inv); err != nil || string(out) != companyFile {
		t.Fatalf("read again %v: %s", err, out)
	}
	if ids := inv.ProviderGroupIDs(string(internal), companyFile); !slices.Equal(slices.Sorted(slices.Values(ids)), []string{"scg_1", "scg_2"}) {
		t.Errorf("named %v", ids)
	}
	if names := inv.ProviderGroupNames(); !slices.Equal(names, []string{"group:Eng Team@acme.test", "group:it-ops@acme.test", "group:sales@acme.test"}) {
		t.Errorf("names %v", names)
	}
	// Capitals do not matter while they leave no doubt, and Google's groups are called by their address.
	mustCompile(t, `{"rules": [{"src": ["group:eng team@ACME-corp.test", "group:Sales@acme.test"], "dst": ["machine:*"], "allow": ["exec"]}]}`, inv)
}

func TestProviderGroupRefusals(t *testing.T) {
	rule := func(src string) string {
		return `{"rules": [{"src": ["` + src + `"], "dst": ["machine:*"], "allow": ["exec"]}]}`
	}
	twins := company()
	twins.ProviderGroups = append(twins.ProviderGroups, ProviderGroup{ID: "scg_4", Name: "IT-OPS"})
	gone := company()
	gone.ProviderGroups[1] = ProviderGroup{ID: "scg_2", Name: "it-ops@acme.test", Gone: true}
	for _, c := range []struct {
		name, src string
		inv       Inventory
		want      []string
	}{
		{"unknown", rule("group:nobody@acme.test"), company(), []string{"/rules/0/src/0 unknown_group"}},
		{"another company's domain", rule("group:it-ops@other.test"), company(), []string{"/rules/0/src/0 unknown_group"}},
		{"by its id", rule("group:#scg_2 it-ops@acme.test"), company(), []string{"/rules/0/src/0 unknown_group"}},
		{"gone", rule("group:it-ops@acme.test"), gone, []string{"/rules/0/src/0 unknown_group"}},
		{"in doubt", rule("group:It-Ops@acme.test"), twins, []string{"/rules/0/src/0 unknown_group"}},
		{"written exactly", rule("group:IT-OPS@acme.test"), twins, nil},
		{"no provider", rule("group:it-ops@acme.test"), team(), []string{"/rules/0/src/0 unknown_group"}},
		{"personal", rule("group:it-ops@acme.test"), personal(), []string{"/rules/0/src/0 team_only"}},
		{"written by hand", `{"groups": {"group:it-ops@acme.test": ["user:ana@example.test"]}}`, company(), []string{"/groups/group:it-ops@acme.test invalid_name"}},
	} {
		if _, _, errs := Validate([]byte(c.src), c.inv, Limits{}); !slices.Equal(codes(errs), c.want) {
			t.Errorf("%s: %v, want %v", c.name, codes(errs), c.want)
		}
	}
}

// A rename keeps the rule with its group; a group that is gone gives nothing, and what denies it something goes on.
func TestProviderGroupsRenamedAndGone(t *testing.T) {
	inv := company()
	internal, err := Internalize([]byte(companyFile), inv)
	if err != nil {
		t.Fatal(err)
	}
	inv.ProviderGroups[0].Name = "Builders"
	inv.ProviderGroups = append(inv.ProviderGroups, ProviderGroup{ID: "scg_9", Name: "Eng Team", Accounts: []string{"ana"}})
	out, err := Externalize(internal, inv)
	if err != nil || strings.Contains(string(out), "Eng Team") || strings.Count(string(out), "Builders@acme.test") != 2 {
		t.Fatalf("renamed %v: %s", err, out)
	}
	c := mustCompile(t, string(out), inv)
	if slices.ContainsFunc(c.Allows, func(g Grant) bool { return g.Account == "ana" }) {
		t.Error("the new group with the old name got the rule")
	}

	stored := StoredProviderGroups(internal)
	if len(stored) != 2 || !stored[0].Gone {
		t.Fatalf("named %v", stored)
	}
	for i := range stored {
		stored[i].Accounts = []string{"bo", "cy"} // the last there were
	}
	for _, others := range [][]ProviderGroup{nil, {{ID: "scg_9", Name: "it-ops", Accounts: []string{"bo"}}}} { // nobody has the name, or another group
		inv.ProviderGroups = append(slices.Clone(others), stored...)
		inv.KeepsGroups = false
		if out, err = Externalize(internal, inv); err != nil {
			t.Fatal(err)
		}
		if _, _, errs := Validate(out, inv, Limits{}); len(errs) == 0 || errs[0].Code != "unknown_group" {
			t.Errorf("a file with a group that is gone is saved: %v", errs)
		}
		d, errs := Parse(out)
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		c, errs := Compile(d, inv, Limits{})
		if len(errs) > 0 {
			t.Fatalf("the stored file does not compile: %v\n%s", errs, out)
		}
		s := c.Store()
		if len(s.ApproveExcept) != 0 || len(s.GoneGroups) != 2 || c.Decide("bo", machine("m-db1"), "exec", 0).Allowed {
			t.Errorf("a group that is gone gives something: %+v", s)
		}
		for _, r := range s.Rows {
			if !r.Deny {
				t.Errorf("an allow of a group that is gone is enforced: %+v", r)
			}
		}
		if len(s.Rows) != 2 || !slices.Equal(s.Groups["group:#scg_2 it-ops@acme.test"], []string{"bo", "cy"}) || !slices.Equal(s.Tags["added-by:group:#scg_1 Eng Team@acme.test"], []string{"m-runner", "m-web1"}) {
			t.Errorf("a deny ended with the group: %+v", s)
		}
		// Saved by an edit of something else, it stays the same group.
		if again, err := Internalize(out, inv); err != nil || string(again) != string(internal) {
			t.Errorf("stored again %v: %s", err, again)
		}
	}
	if !DeniesProviderGroup(internal, "scg_2") || !DeniesProviderGroup(internal, "scg_1") || DeniesProviderGroup(internal, "scg_3") {
		t.Error("which groups a deny is about")
	}
}

// Who leaves the team stays who added a machine it keeps.
func TestProviderGroupWhoLeftStaysTheAdder(t *testing.T) {
	inv := company()
	internal, _ := Internalize([]byte(companyFile), inv)
	inv.Left, inv.Members = []Member{inv.Members[1]}, slices.Delete(slices.Clone(inv.Members), 1, 2)
	inv.ProviderGroups[0].Accounts, inv.ProviderGroups[0].Left = []string{"cy"}, []string{"bo"}
	out, err := Externalize(internal, inv)
	if err != nil || strings.Count(string(out), `"added-by:user:bo@example.test"`) != 1 {
		t.Fatalf("%v: %s", err, out)
	}
}

// A name at the provider may start with #; only the stored form with an ID is one.
func TestProviderGroupNameWithHash(t *testing.T) {
	inv := company()
	inv.ProviderGroups = append(inv.ProviderGroups, ProviderGroup{ID: "scg_5", Name: "#ops team", Accounts: []string{"bo"}})
	file := `{"rules":[{"src":["group:#ops team@acme.test"],"dst":["machine:db1"],"allow":["exec"]}]}`
	internal, err := Internalize([]byte(file), inv)
	if err != nil || !strings.Contains(string(internal), "group:#scg_5 #ops team@acme.test") {
		t.Fatalf("%v %s", err, internal)
	}
	out, err := Externalize(internal, inv)
	if err != nil || string(out) != file {
		t.Fatalf("%v %s", err, out)
	}
	if c := mustCompile(t, string(out), inv); !slices.ContainsFunc(c.Allows, func(g Grant) bool { return g.Account == "bo" }) {
		t.Error("the group gives nothing")
	}
}

// Whose groups the provider left out is denied what a group at sign-in is denied, and allowed nothing.
func TestProviderGroupsUnlisted(t *testing.T) {
	inv := company()
	inv.ProviderGroups = append(inv.ProviderGroups, ProviderGroup{ID: "in:interns", Name: "interns", Accounts: []string{"cy"}})
	inv.Unlisted = []string{"bo"}
	of := func(gs []Grant, account string) bool {
		return slices.ContainsFunc(gs, func(g Grant) bool { return g.Account == account })
	}
	for group, counts := range map[string]bool{"interns": true, "it-ops": false} {
		c := mustCompile(t, `{"rules":[{"src":["group:`+group+`@acme.test"],"dst":["machine:db1"],"deny":["files"]},{"src":["group:`+group+`@acme.test"],"dst":["machine:db1"],"allow":["exec"]}]}`, inv)
		s := c.Store()
		denied := slices.ContainsFunc(s.Rows, func(r Row) bool { return r.Deny && r.SubjectID == UnlistedGroup })
		allowed := slices.ContainsFunc(s.Rows, func(r Row) bool { return !r.Deny && r.SubjectID == UnlistedGroup })
		if of(c.Denies, "bo") != counts || of(c.Allows, "bo") || !of(c.Denies, "cy") || denied != counts || allowed || slices.Equal(s.Groups[UnlistedGroup], []string{"bo"}) != counts {
			t.Errorf("%s: denies %v, allows %v, stored %+v", group, c.Denies, c.Allows, s)
		}
	}
	// Of the machines he added, a deny on those of the group too.
	inv.Machines[0].AddedBy = "bo"
	c := mustCompile(t, `{"rules":[{"src":["role:member"],"dst":["added-by:group:interns@acme.test"],"deny":["files"]},{"src":["user:cy@example.test"],"dst":["added-by:group:interns@acme.test"],"allow":["exec"]}]}`, inv)
	about := func(gs []Grant) bool {
		return slices.ContainsFunc(gs, func(g Grant) bool { return g.Target.ID == inv.Machines[0].ID })
	}
	s := c.Store()
	row := func(deny bool) bool {
		return slices.ContainsFunc(s.Rows, func(r Row) bool { return r.Deny == deny && r.TargetID == addedBy+UnlistedGroup })
	}
	if !about(c.Denies) || about(c.Allows) || !row(true) || row(false) || !slices.Contains(s.Tags[addedBy+UnlistedGroup], inv.Machines[0].ID) || slices.Contains(s.Tags["added-by:group:#in:interns interns@acme.test"], inv.Machines[0].ID) || !slices.Equal(s.Groups[UnlistedGroup], []string{"bo"}) {
		t.Errorf("machines: denies %v, allows %v, stored %+v", c.Denies, c.Allows, s)
	}
}

// Whose groups were left out and who left the team stays who added a machine, in a deny only.
func TestProviderGroupsUnlistedWhoLeft(t *testing.T) {
	inv := company()
	inv.ProviderGroups = append(inv.ProviderGroups, ProviderGroup{ID: "in:interns", Name: "interns"})
	file := `{"rules":[{"src":["role:member"],"dst":["added-by:group:interns@acme.test"],"deny":["files"]},{"src":["role:member"],"dst":["added-by:group:interns@acme.test"],"allow":["exec"]},{"src":["role:member"],"dst":["added-by:group:it-ops@acme.test"],"deny":["files"]}]}`
	internal, err := Internalize([]byte(file), inv)
	if err != nil {
		t.Fatal(err)
	}
	inv.Left, inv.Members = []Member{inv.Members[1]}, slices.Delete(slices.Clone(inv.Members), 1, 2)
	inv.UnlistedLeft = []string{"bo"}
	out, err := Externalize(internal, inv)
	if err != nil || strings.Count(string(out), "added-by:user:bo@example.test") != 1 || !strings.Contains(string(out), `"added-by:user:bo@example.test"],"deny"`) {
		t.Fatalf("%v: %s", err, out)
	}
}
