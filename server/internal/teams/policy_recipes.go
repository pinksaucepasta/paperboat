package teams

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// RecipeReachRowsTx checks a recipe's reach against the workspace's current policy (machine,
// tag and tunnel names) and returns its enforcement rows for recipe_reach_rules.
func RecipeReachRowsTx(ctx context.Context, tx *db.Tx, w Workspace, scope []policy.ScopeEntry) ([]policy.Row, policy.Errors, error) {
	cur, err := policyTx(ctx, tx, w)
	if err != nil {
		return nil, nil, err
	}
	inv, err := policyInventoryTx(ctx, tx, w)
	if err != nil {
		return nil, nil, err
	}
	rows, errs := compileStored(cur.source, inv).ScopeRows(scope)
	return rows, errs, nil
}

// SetRecipeMachineTagsTx puts a machine just paired from a recipe into the recipe's tags (names
// without "tag:"), as one policy version authored by the recipe, inside the pairing transaction
// so the machine never exists untagged. The caller holds Lock.
func SetRecipeMachineTagsTx(ctx context.Context, tx *db.Tx, w Workspace, actor, recipeName, machineID string, tags []string) error {
	if len(tags) == 0 {
		return nil
	}
	return changeRecipeMachineTagsTx(ctx, tx, w, actor, recipeName, []string{machineID}, tags, nil, true)
}

// ChangeRecipeMachineTagsTx follows an edited recipe: its machines get the added tags and lose the dropped ones, all as
// one policy version. Every other tag of theirs stays. A machine that left the workspace is passed over. The caller holds
// Lock.
func ChangeRecipeMachineTagsTx(ctx context.Context, tx *db.Tx, w Workspace, actor, recipeName string, machineIDs, add, drop []string) error {
	if len(machineIDs) == 0 || len(add)+len(drop) == 0 {
		return nil
	}
	return changeRecipeMachineTagsTx(ctx, tx, w, actor, recipeName, machineIDs, add, drop, false)
}

func changeRecipeMachineTagsTx(ctx context.Context, tx *db.Tx, w Workspace, actor, recipeName string, machineIDs, add, drop []string, mustExist bool) error {
	cur, err := policyTx(ctx, tx, w)
	if err != nil {
		return err
	}
	inv, err := policyInventoryTx(ctx, tx, w)
	if err != nil {
		return err
	}
	src := external(cur.source, inv)
	var changed []string
	for _, id := range machineIDs {
		if !slices.ContainsFunc(inv.Machines, func(m policy.Machine) bool { return m.ID == id }) {
			if mustExist {
				return ErrPolicyMachineNotFound
			}
			continue
		}
		name := "machine:" + inv.MachineName(id)
		d, _ := policy.Parse(src)
		have := policy.MachineTags(d, name)
		want := slices.DeleteFunc(slices.Clone(have), func(tag string) bool { return slices.Contains(drop, strings.TrimPrefix(tag, "tag:")) })
		for _, t := range add {
			if !slices.Contains(want, "tag:"+t) {
				want = append(want, "tag:"+t)
			}
		}
		slices.Sort(want)
		if slices.Equal(want, slices.Sorted(slices.Values(have))) {
			continue // as it is (a resumed setup, a tag also given by hand)
		}
		if src, err = policy.SetMachineTags(src, name, want); err != nil {
			return err
		}
		changed = append(changed, strings.TrimPrefix(name, "machine:"))
	}
	if len(changed) == 0 {
		return nil
	}
	of := changed[0]
	if len(changed) > 1 {
		of = strconv.Itoa(len(changed)) + " machines"
	}
	_, _, err = savePolicyTx(ctx, tx, w, config.WorkspacePolicy{}, policySave{actor: actor, recipe: recipeName, source: src,
		message: "Tags of " + of + " set by recipe " + recipeName, kind: "saved", confirmed: true})
	return err
}
