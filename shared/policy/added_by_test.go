package policy

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAddedByCoversWhatThesePeopleAdded(t *testing.T) {
	inv := team()
	for i, by := range []string{"ana", "bo", "cy"} {
		inv.Machines[i].AddedBy = by
	}
	src := `{"groups": {"group:ops": ["user:ana@example.test", "user:bo@example.test"]},
  "approve_new_machines": {"except": ["group:ops", "user:cy@example.test"]},
  "rules": [
    {"src": ["user:cy@example.test"], "dst": ["added-by:group:ops"], "allow": ["exec", "files"]},
    {"src": ["user:cy@example.test"], "dst": ["added-by:user:bo@example.test"], "deny": ["files"]}],
  "tests": [{"src": "user:cy@example.test", "dst": "machine:db1", "allow": ["exec", "files"]},
    {"src": "user:cy@example.test", "dst": "machine:runner", "allow": ["exec"], "deny": ["files"]}]}`
	c := mustCompile(t, src, inv)
	stored := c.Store()
	if want := map[string][]string{"added-by:group:ops": {"m-db1", "m-runner"}, "added-by:user:#bo": {"m-runner"}}; !reflect.DeepEqual(stored.Tags, want) {
		t.Errorf("stored targets %v, want %v", stored.Tags, want)
	}
	if len(c.Tags()) != 0 {
		t.Errorf("a target is shown as a tag: %v", c.Tags())
	}
	if got := slices.Sorted(slices.Values(stored.ApproveExcept)); !slices.Equal(got, []string{"ana", "bo", "cy"}) {
		t.Errorf("excepted %v", got)
	}

	// Stored by account, so a new address changes nothing; a member who left is dropped with what named only them.
	internal, err := Internalize([]byte(src), inv)
	if err != nil || !strings.Contains(string(internal), `"added-by:user:#bo"`) || strings.Contains(string(internal), "@") {
		t.Fatalf("internalized %v: %s", err, internal)
	}
	inv.Members[1].Email = "new@example.test"
	if out, err := Externalize(internal, inv); err != nil || !strings.Contains(string(out), `"added-by:user:new@example.test"`) {
		t.Fatalf("externalized %v: %s", err, out)
	}
	inv.Members = slices.Delete(inv.Members, 1, 2)
	if out, err := Externalize(internal, inv); err != nil || strings.Contains(string(out), "added-by:user:") || !strings.Contains(string(out), "added-by:group:ops") {
		t.Fatalf("without the member %v: %s", err, out)
	}
}

func TestAddedByRefusals(t *testing.T) {
	rule := func(dst string) string {
		return `{"rules": [{"src": ["*"], "dst": ["` + dst + `"], "allow": ["exec"]}]}`
	}
	for _, c := range []struct {
		src  string
		inv  Inventory
		want string
	}{
		{rule("added-by:user:gone@example.test"), team(), "/rules/0/dst/0 unknown_user"},
		{rule("added-by:group:ops"), team(), "/rules/0/dst/0 unknown_group"},
		{rule("added-by:user:ana@example.test"), personal(), "/rules/0/dst/0 team_only"},
		{`{"approve_new_machines": {"except": ["group:ops"]}}`, team(), "/approve_new_machines/except/0 unknown_group"},
		{`{"config_sync": [{"dst": ["added-by:group:ops"], "repository": "https://git.example.test/c.git"}]}`, team(), "/config_sync/0/dst/0 unknown_group"},
	} {
		if _, _, errs := Validate([]byte(c.src), c.inv, Limits{}); !slices.Equal(codes(errs), []string{c.want}) {
			t.Errorf("%s: %v, want %s", c.src, codes(errs), c.want)
		}
	}
	c := mustCompile(t, `{}`, team())
	if errs := c.ValidateScope([]ScopeEntry{{Dst: []string{"added-by:user:ana@example.test"}, Allow: []string{"exec"}}}); !slices.Equal(codes(errs), []string{"/0/dst/0 invalid_target"}) {
		t.Errorf("a scope takes who added a machine: %v", errs)
	}
}

// Who added a machine stays true of it when they leave the team: every rule that covered it through them still does, the
// file can be saved, and joining again gives them nothing.
func TestAddedByHoldsAfterTheyLeft(t *testing.T) {
	inv := team()
	inv.Machines[0].AddedBy, inv.Machines[1].AddedBy = "ana", "bo"
	src := `{"groups": {"group:ops": ["user:bo@example.test", "user:cy@example.test"]},
  "approve_new_machines": {"except": ["user:bo@example.test"]},
  "rules": [
    {"src": ["user:bo@example.test"], "dst": ["machine:*"], "allow": ["exec"]},
    {"src": ["group:ops"], "dst": ["machine:db1"], "allow": ["exec"]},
    {"src": ["role:member"], "dst": ["machine:*"], "allow": ["files", "terminal"]},
    {"src": ["*"], "dst": ["added-by:group:ops"], "deny": ["files"]},
    {"src": ["*"], "dst": ["added-by:user:bo@example.test"], "deny": ["terminal"]},
    {"src": ["*"], "dst": ["added-by:user:bo@example.test", "added-by:group:ops"], "allow": ["managed_ssh"]}],
  "config_sync": [{"dst": ["added-by:group:ops"], "repository": "https://git.example.test/c.git"}]}`
	stored, err := Internalize([]byte(src), inv)
	if err != nil {
		t.Fatal(err)
	}
	bo := inv.Members[1]
	inv.Left, inv.Members = []Member{{AccountID: bo.AccountID, Email: "Bo@example.test"}}, slices.Delete(slices.Clone(inv.Members), 1, 2)
	check := func(when string, file []byte) Compiled {
		t.Helper()
		c := mustCompile(t, string(file), inv)
		for action, want := range map[string]bool{"files": false, "terminal": false, "managed_ssh": true, "exec": false} {
			if got := c.Decide("cy", Target{Kind: "machine", ID: "m-runner"}, action, 0).Allowed; got != want {
				t.Errorf("%s: %s on what they added: %v, want %v", when, action, got, want)
			}
		}
		if !c.Decide("cy", Target{Kind: "machine", ID: "m-db1"}, "files", 0).Allowed {
			t.Errorf("%s: a machine of somebody else is covered too", when)
		}
		return c
	}
	file, err := Externalize(stored, inv)
	if err != nil || strings.Contains(string(file), "#") || strings.Contains(string(file), `"user:bo@`) || strings.Count(string(file), `"added-by:user:bo@example.test"`) != 4 {
		t.Fatalf("after they left %v: %s", err, file)
	}
	if left := check("left", file).Store(); len(left.ApproveExcept) != 0 || !slices.Equal(left.Tags["added-by:user:#bo"], []string{"m-runner"}) {
		t.Errorf("stored %v %v", left.ApproveExcept, left.Tags)
	}
	// Saved and read again, it stays as it is.
	if stored, err = Internalize(file, inv); err != nil || strings.Contains(string(stored), "@") {
		t.Fatalf("saved %v: %s", err, stored)
	}
	if again, err := Externalize(stored, inv); err != nil || string(again) != string(file) {
		t.Fatalf("read again %v: %s", err, again)
	}
	// Only as who added a machine: they are no subject and in no group.
	for _, src := range []string{`{"rules": [{"src": ["user:bo@example.test"], "dst": ["machine:*"], "allow": ["exec"]}]}`, `{"groups": {"group:ops": ["user:bo@example.test"]}}`} {
		if _, _, errs := Validate([]byte(src), inv, Limits{}); len(errs) != 1 || errs[0].Code != "unknown_user" {
			t.Errorf("%s: %v", src, codes(errs))
		}
	}
	// Back in the team, they are a member like any other, and what they added is still covered.
	inv.Left, inv.Members = nil, append(inv.Members, bo)
	if file, err = Externalize(stored, inv); err != nil {
		t.Fatal(err)
	}
	if c := check("back", file); c.Decide("bo", Target{Kind: "machine", ID: "m-db1"}, "exec", 0).Allowed {
		t.Error("joining again gave back what they had")
	}
}
