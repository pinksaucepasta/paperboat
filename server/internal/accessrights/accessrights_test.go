package accessrights

import (
	"errors"
	"testing"
)

// What cannot be decided gives nobody a right, before the database is asked (there is none here).
func TestAnIncompleteOrUnknownResourceGivesNoRight(t *testing.T) {
	whole := Resource{Kind: "tunnel", ID: "tun_1", Owner: "usr_1", Machine: "mch_1", Action: "tunnel_manage"}
	without := func(change func(*Resource)) Resource {
		r := whole
		change(&r)
		return r
	}
	for name, c := range map[string]struct {
		actor string
		r     Resource
	}{
		"no actor":                {"", whole},
		"no kind":                 {"usr_1", without(func(r *Resource) { r.Kind = "" })},
		"no id":                   {"usr_1", without(func(r *Resource) { r.ID = "" })},
		"no owner":                {"usr_1", without(func(r *Resource) { r.Owner = "" })},
		"no machine":              {"usr_1", without(func(r *Resource) { r.Machine = "" })},
		"no action":               {"usr_1", without(func(r *Resource) { r.Action = "" })},
		"neither kind nor action": {"usr_1", without(func(r *Resource) { r.Kind, r.Action = "", "" })},
		"an unknown kind":         {"usr_1", without(func(r *Resource) { r.Kind = "terminal" })},
		"another kind's action":   {"usr_1", without(func(r *Resource) { r.Action = "files" })},
	} {
		if right, err := Of(t.Context(), nil, c.actor, c.r, true); !errors.Is(err, ErrNoRight) || right != (Right{}) {
			t.Errorf("%s = %+v, %v", name, right, err)
		}
	}
}
