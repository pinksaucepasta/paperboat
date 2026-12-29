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
