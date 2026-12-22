package policy

import (
	"reflect"
	"slices"
	"testing"
)

func seenFixture(t *testing.T, src string) Compiled {
	t.Helper()
	inv := Inventory{Team: true, TeamID: "t", Members: []Member{{AccountID: "ana", Email: "ana@example.test", Role: "owner"}, {AccountID: "bo", Email: "bo@example.test", Role: "member"}},
		Machines:  []Machine{{ID: "m1", Alias: "db"}, {ID: "m2", Alias: "secret"}, {ID: "m3", Alias: "mine", PersonalOwner: "bo"}, {ID: "m4", Alias: "nas"}, {ID: "m5", Alias: "taped"}},
		Resources: []Resource{{Kind: "tunnel", ID: "t1", Name: "open", MachineID: "m1", Owner: "ana"}, {Kind: "tunnel", ID: "t2", Name: "hidden", MachineID: "m2", Owner: "ana"}},
		Services: []Service{{ID: "s1", Name: "files", MachineID: "m4", Kind: "host", Target: "192.0.2.5", Publisher: "ana"}, {ID: "s2", Name: "vault", MachineID: "m4", Kind: "host", Target: "192.0.2.6", Publisher: "ana"},
			{ID: "s3", Name: "web", MachineID: "m1", Kind: "port", Port: 3000, Publisher: "ana"}, {ID: "s4", MachineID: "m1", Kind: "port", Port: 22, Gone: true}}}
	_, c, errs := Validate([]byte(src), inv, Limits{})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	return c
}

func TestSeenByNamesOnlyWhatTheMemberReaches(t *testing.T) {
	c := seenFixture(t, `{"allow_private_access": true, "tags": {"tag:open": ["machine:db", "machine:secret"], "tag:closed": ["machine:secret"]}, "rules": [
	 {"src": ["user:bo@example.test"], "dst": ["machine:db"], "allow": ["terminal", "inspect"]},
	 {"src": ["user:bo@example.test"], "dst": ["service:nas/files"], "allow": ["private_access"]},
	 {"src": ["user:bo@example.test"], "dst": ["machine:taped"], "allow": ["record"]}]}`)
	seen := c.SeenBy("bo")
	if ids := seen.MachineIDs(); !slices.Equal(ids, []string{"m1", "m3", "m4"}) {
		t.Fatalf("machines %v", ids)
	}
	if want := map[string][]string{"tag:open": {"m1"}}; !reflect.DeepEqual(seen.Tags(), want) {
		t.Fatalf("tags %v", seen.Tags())
	}
	for name, want := range map[string]bool{"machine:db": true, "machine:secret": false, "machine:taped": false, "tunnel:open": true, "tunnel:hidden": false,
		"service:nas/files": true, "service:nas/vault": false, "service:db/web": false, "env:team": true} {
		if _, ok := seen.Target(name); ok != want {
			t.Errorf("%s known %v, want %v", name, ok, want)
		}
	}
	// A scope naming what they cannot reach fails exactly like one naming nothing at all.
	fails := func(dst string) Errors {
		_, errs := seen.TokenScopeRows([]ScopeEntry{{Dst: []string{dst}, Allow: []string{"terminal"}}})
		return errs
	}
	for _, pair := range [][2]string{{"machine:secret", "machine:absent"}, {"tag:closed", "tag:absent"}} {
		a, b := fails(pair[0]), fails(pair[1])
		if len(a) != 1 || len(b) != 1 || a[0].Code != b[0].Code {
			t.Errorf("%s: %v, %s: %v", pair[0], a, pair[1], b)
		}
	}
	if errs := fails("tag:open"); len(errs) > 0 {
		t.Error(errs)
	}
}

func TestWhatCanLeavesOutWhatAMachineTurnsOff(t *testing.T) {
	c := seenFixture(t, `{"rules": [{"src": ["user:bo@example.test"], "dst": ["machine:db"], "allow": ["terminal", "files"]}]}`)
	for i, m := range c.x.inv.Machines {
		if m.ID == "m1" {
			c.x.inv.Machines[i].Off = []string{"files"}
			c.x.byMachineID["m1"] = c.x.inv.Machines[i]
		}
	}
	for _, a := range c.WhatCan("bo") {
		if a.Target == "machine:db" && a.Action != "terminal" {
			t.Errorf("lists %s, which the machine's own policy turns off", a.Action)
		}
	}
}
