package policy

import (
	"slices"
	"strings"
	"testing"
)

// An app is tagged like a machine. It hosts nothing, so a tag on it gives nobody anything, and a rule that names the
// tag keeps working for the machines that carry it.
func TestAppsCarryTagsAndGetNothingFromThem(t *testing.T) {
	inv := personal()
	inv.Apps = []Machine{{ID: "m-pixel", Alias: "Pixel 6a", PersonalOwner: "ana"}, {ID: "m-tab1", Alias: "tab", PersonalOwner: "ana"},
		{ID: "m-tab2", Alias: "tab", PersonalOwner: "ana"}, {ID: "m-named", Alias: "laptop", PersonalOwner: "ana"}}
	untagged := mustCompile(t, `{}`, inv)
	c := mustCompile(t, `{"tags": {"tag:both": ["machine:ci", "machine:Pixel 6a"], "tag:apps": ["machine:Pixel 6a", "machine:m-tab2", "machine:m-named"]},
	 "rules": [{"src": ["*"], "dst": ["tag:both", "tag:apps"], "allow": ["*", "exit_node"]}, {"src": ["*"], "dst": ["tag:apps"], "allow": ["private_access"]}]}`, inv)
	if got := c.Tags()["tag:apps"]; !slices.Equal(got, []string{"m-pixel", "m-tab2", "m-named"}) {
		t.Fatalf("tag:apps = %v", got)
	}
	if got := c.Store().Tags["tag:both"]; !slices.Equal(got, []string{"m-ci", "m-pixel"}) {
		t.Fatalf("stored tag:both = %v", got)
	}
	for _, g := range append(slices.Clone(c.Grants), c.Allows...) {
		if g.Target.ID != "m-ci" {
			t.Fatalf("a tag on an app gave %+v", g)
		}
	}
	for _, id := range []string{"m-pixel", "m-tab2"} {
		for _, a := range MachineActions {
			if c.Decide("ana", machine(id), a, 22).Allowed {
				t.Fatalf("ana may %s on %s", a, id)
			}
		}
	}
	if changes := Changes(untagged, mustCompile(t, `{"tags": {"tag:apps": ["machine:Pixel 6a"]}}`, inv)); len(changes) > 0 {
		t.Fatalf("tagging an app changes access: %v", changes)
	}

	// Only "tags" may name an app, and a name two apps have needs the ID.
	for src, want := range map[string]string{
		`{"rules": [{"src": ["*"], "dst": ["machine:Pixel 6a"], "allow": ["exec"]}]}`: "unknown_machine",
		`{"tags": {"tag:a": ["machine:tab"]}}`:                                        "ambiguous_machine",
	} {
		_, _, errs := Validate([]byte(src), inv, Limits{})
		if len(errs) != 1 || errs[0].Code != want {
			t.Errorf("%s: %v, want %s", src, errs, want)
		}
	}

	// Stored by ID; rendered by name, or by ID when the name is another machine's or app's.
	stored, err := Internalize([]byte(`{"tags": {"tag:apps": ["machine:Pixel 6a", "machine:m-tab1", "machine:m-named"]}}`), inv)
	if err != nil || !strings.Contains(string(stored), `["machine:#m-pixel", "machine:#m-tab1", "machine:#m-named"]`) {
		t.Fatalf("stored %s %v", stored, err)
	}
	inv.Apps[0].Alias = "My Pixel"
	out, err := Externalize(stored, inv)
	if err != nil || !strings.Contains(string(out), `["machine:My Pixel", "machine:m-tab1", "machine:m-named"]`) {
		t.Fatalf("rendered %s %v", out, err)
	}
	if got := inv.MachineName("m-pixel"); got != "My Pixel" {
		t.Fatalf("name %q", got)
	}
	// An app that signed out leaves the file, as a removed machine does.
	inv.Apps = nil
	if out, _ = Externalize(stored, inv); !strings.Contains(string(out), `"tag:apps": []`) {
		t.Fatalf("after sign-out %s", out)
	}
}
