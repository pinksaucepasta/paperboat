package teams

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// ExplainPolicy answers "may src do action on dst, and why", "who may do action on dst" or
// "what may src do" (src: the caller when nothing is given), on the saved policy or on a draft. Members who may not read
// the policy ask only about themselves and about who reaches a machine they shared, on the saved policy, and get no rule
// numbers; what they cannot reach answers like what does not exist.
func (s *Service) ExplainPolicy(ctx context.Context, account, ws string, r PolicyExplainRequest) (PolicyExplanation, error) {
	var out PolicyExplanation
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = PolicyExplanation{}
		sc, err := scopeTx(ctx, tx, account, ws)
		if err != nil {
			return err
		}
		var drafts []string
		if r.Policy != nil {
			drafts = append(drafts, *r.Policy)
		}
		inv, err := policyInventoryTx(ctx, tx, sc.w, drafts...)
		if err != nil {
			return err
		}
		inv.KeepsGroups = r.Policy == nil // the saved file goes on when a group of the provider is gone
		if r.NewMachine {
			if r.Src+r.Dst+r.Action+r.APIToken+r.Recipe != "" {
				return &PolicyInvalidError{Errors: policy.Errors{{Path: "/new_machine", Code: "invalid", Message: "ask about a new machine without src, dst, action, api_token or recipe"}}}
			}
			machine := policy.Machine{ID: newMachine, Alias: newMachine, AddedBy: account}
			if sc.w.TeamID == "" {
				machine.PersonalOwner = account
			}
			inv.Machines = append(inv.Machines, machine)
		}
		if r.Src == "" && r.Dst == "" && r.Recipe == "" {
			r.Src = userLabel(inv, account) // no question at all: what may I do
		}
		if r.Src != "" && !strings.Contains(r.Src, ":") {
			r.Src = "user:" + r.Src // an address alone names the same person
		}
		reader := sc.readsPolicy()
		ownMachine := r.Src == "" && r.Recipe == "" && r.APIToken == "" && r.Action != "" && slices.ContainsFunc(inv.Machines, func(m policy.Machine) bool {
			return m.PersonalOwner == account && strings.EqualFold(r.Dst, "machine:"+inv.MachineName(m.ID))
		})
		if !reader {
			// Before any name is looked up: every other question is refused the same way.
			if r.Policy != nil {
				return ErrPolicyReadForbidden
			}
			if self := userLabel(inv, account); !ownMachine && !strings.EqualFold(r.Src, self) && (r.Src != "" || r.Recipe == "") {
				return ErrPolicyExplainForbidden
			}
		}
		source := ""
		if r.Policy != nil {
			source = *r.Policy
		} else {
			p, err := policyTx(ctx, tx, sc.w)
			if err != nil {
				return err
			}
			source = string(external(p.source, inv))
		}
		token, recipe := "", ""
		if r.APIToken != "" {
			if token, err = apiTokenScopeTx(ctx, tx, sc, r.Src, r.APIToken, &inv); err != nil {
				return err
			}
		}
		if r.Recipe != "" {
			if recipe, err = recipeReachTx(ctx, tx, sc, &r, &inv); err != nil {
				return err
			}
		}
		doc, c, errs := policy.Validate([]byte(source), inv, s.policy.Limits())
		if compileFailed(errs) {
			return &PolicyInvalidError{Errors: errs}
		}
		var src string
		if r.Src != "" {
			id, ok := c.User(r.Src)
			if !ok {
				return &PolicyInvalidError{Errors: policy.Errors{{Path: "/src", Code: "unknown_user", Message: r.Src + " is not a member of this workspace"}}}
			}
			src = id
		}
		if !reader && !ownMachine && src != account {
			return ErrPolicyExplainForbidden
		}
		var target policy.Target
		if r.Dst != "" {
			names, unknown := c, " is not in this workspace"
			if !reader {
				names, unknown = c.SeenBy(account), " is not in this workspace, or you cannot reach it"
			}
			t, ok := names.Target(r.Dst)
			if !ok {
				return &PolicyInvalidError{Errors: policy.Errors{{Path: "/dst", Code: "unknown_target", Message: r.Dst + unknown}}}
			}
			target = t
		}
		switch {
		case r.NewMachine:
			guardrail, err := guardrailTx(ctx, tx, sc)
			if err != nil {
				return err
			}
			out.NewMachine = newMachineAccess(c, inv, account, reader, guardrail != "")
		case src != "" && r.Dst != "" && r.Action != "":
			d := PolicyDecision{Decision: c.Decide(src, target, r.Action, r.Port)}
			if token != "" {
				d.Decision = c.DecideToken(token, src, target, r.Action, r.Port)
			}
			if recipe != "" && d.Decision.Allowed {
				// Both narrow the creator: a request through both must pass both.
				d.Decision = c.DecideRecipe(recipe, src, target, r.Action, r.Port)
			}
			if g, err := guardrailTx(ctx, tx, sc); err != nil {
				return err
			} else if g != "" && d.Reason != "owner" && (g != "team_not_entitled" || d.Reason != "admin") {
				// "admin" is looking after the team's machines, which needs no plan (machine_management_allowed).
				d.Allowed, d.Guardrail = false, g
			}
			if d.Allowed && sc.w.TeamID != "" {
				// Require SSO is per member: the same guardrail team_machine_bound_for applies.
				var ssoOK bool
				if err := tx.QueryRow(ctx, `SELECT team_member_sso_ok($1,$2)`, sc.w.TeamID, src).Scan(&ssoOK); err != nil {
					return err
				}
				if !ssoOK {
					d.Allowed, d.Guardrail = false, "team_sso_required"
				}
			}
			if d.Allowed && target.Kind == "env" {
				var delivered bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_vault_teams t JOIN environment_vault_team_members e USING(team_id) WHERE t.team_id=$1 AND e.account_id=$2 AND e.grant_epoch=t.key_epoch)`, sc.w.TeamID, src).Scan(&delivered); err != nil {
					return err
				}
				if !delivered {
					d.KeyDelivered = &delivered
				}
			}
			if d.Allowed && r.Action == policy.ActionFiles && sc.w.TeamID != "" {
				d.HoldFiles = doc.HoldsFiles()
			}
			out.Decision = &d
		case r.Dst != "" && r.Action != "":
			out.WhoCan = limitRows(c.WhoCan(target, r.Action), s.policy.ExplainMaxRows)
		case src != "":
			out.WhatCan = limitRows(c.WhatCan(src), s.policy.ExplainMaxRows)
		default:
			return &PolicyInvalidError{Errors: policy.Errors{{Code: "required", Message: "give src, dst and action; or dst and action; or src"}}}
		}
		if !reader {
			if out.Decision != nil {
				out.Decision.Rules = nil
			}
			for _, list := range [][]policy.Access{out.WhatCan, out.WhoCan} {
				for i := range list {
					list[i].Rules, list[i].Except = nil, nil // a member is not told of what they cannot reach
				}
			}
		}
		return nil
	})
	return out, err
}

// newMachine stands for a machine that is not there yet; the space keeps it apart from every real name.
const newMachine = "new machine"

// newMachineAccess asks the policy about each member and every action that Machine access can give; closed: a guardrail
// refuses them all.
func newMachineAccess(c policy.Compiled, inv policy.Inventory, account string, reader, closed bool) *NewMachineAccess {
	out, people := &NewMachineAccess{}, 0
	for _, m := range inv.Members {
		if closed || !slices.ContainsFunc(policy.MachineCapabilities, func(action string) bool {
			return c.Decide(m.AccountID, policy.Target{Kind: "machine", ID: newMachine}, action, 0).Allowed
		}) {
			continue
		}
		people++
		out.You = out.You || m.AccountID == account
		if reader && len(out.Names) < 2 {
			out.Names = append(out.Names, m.Email)
		}
	}
	if reader {
		out.People, out.Everyone = &people, people == len(inv.Members)
	}
	return out
}

func limitRows(a []policy.Access, n int) []policy.Access {
	if len(a) > n {
		return a[:n]
	}
	if a == nil {
		return []policy.Access{}
	}
	return a
}

// guardrailTx names a workspace-wide guardrail that denies everything the policy allows.
func guardrailTx(ctx context.Context, tx *db.Tx, sc policyScope) (string, error) {
	if sc.w.TeamID == "" {
		return "", nil
	}
	if sc.team.Suspended {
		return "team_suspended", nil
	}
	var paid bool
	if err := tx.QueryRow(ctx, `SELECT team_paid_entitled($1)`, sc.w.TeamID).Scan(&paid); err != nil {
		return "", err
	}
	if !paid {
		return "team_not_entitled", nil
	}
	return "", nil
}

func (s *Service) PolicyVersions(ctx context.Context, account, ws string, limit int, cursor string) (paging.Page[PolicyVersion], error) {
	out := paging.New[PolicyVersion](nil)
	limit, err := pageLimit(limit)
	if err != nil {
		return out, err
	}
	key, err := decodePageCursor(ws, "policy-versions", cursor, 1)
	if err != nil {
		return out, err
	}
	before := int64(0)
	if key != nil {
		if before, err = strconv.ParseInt(key[0], 10, 64); err != nil || before < 1 {
			return out, ErrInvalid
		}
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		out = paging.New[PolicyVersion](nil)
		sc, err := scopeTx(ctx, tx, account, ws)
		if err != nil {
			return err
		}
		if !sc.readsPolicy() {
			return ErrPolicyReadForbidden
		}
		p, err := policyTx(ctx, tx, sc.w)
		if err != nil {
			return err
		}
		inv, err := policyInventoryTx(ctx, tx, sc.w)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM workspace_policy_versions WHERE policy_id=$1`, p.id).Scan(&out.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT version,digest,created_at,coalesce(author,''),coalesce(api_token,''),coalesce(recipe,''),message,gained,lost,kind
FROM workspace_policy_versions WHERE policy_id=$1 AND ($2::bigint = 0 OR version < $2) ORDER BY version DESC LIMIT $3`, p.id, before, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v PolicyVersion
			var author string
			if err = rows.Scan(&v.Version, &v.Digest, &v.CreatedAt, &author, &v.APIToken, &v.Recipe, &v.Message, &v.Gained, &v.Lost, &v.Kind); err != nil {
				return err
			}
			v.Author = userLabel(inv, author)
			out.Items = append(out.Items, v)
		}
		return rows.Err()
	})
	if err != nil {
		return paging.New[PolicyVersion](nil), err
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		out.NextCursor = encodePageCursor(ws, "policy-versions", strconv.FormatInt(int64(out.Items[limit-1].Version), 10))
	}
	return out, nil
}

// compileFailed reports errors other than failing in-file tests: the policy cannot be evaluated.
func compileFailed(errs policy.Errors) bool {
	for _, e := range errs {
		if e.Code != "test_failed" && !strings.HasPrefix(e.Path, "/tests/") {
			return true
		}
	}
	return false
}

// apiTokenScopeTx finds src's live API token by name in this workspace and, when it has a
// scope, adds it to inv so that the explanation applies the scope.
func apiTokenScopeTx(ctx context.Context, tx *db.Tx, sc policyScope, src, name string, inv *policy.Inventory) (string, error) {
	var account string
	for _, m := range inv.Members {
		if "user:"+strings.ToLower(m.Email) == strings.ToLower(src) {
			account = m.AccountID
		}
	}
	var id string
	var scope []byte
	err := tx.QueryRow(ctx, `SELECT id,scope FROM api_tokens WHERE account_id=$1 AND team_id IS NOT DISTINCT FROM nullif($2,'') AND name=$3 AND revoked_at IS NULL AND expires_at>now()`, account, sc.w.TeamID, name).Scan(&id, &scope)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &PolicyInvalidError{Errors: policy.Errors{{Path: "/api_token", Code: "unknown_api_token", Message: src + " has no live API token named " + name + " in this workspace"}}}
	}
	if err != nil || scope == nil {
		return id, err
	}
	var entries []policy.ScopeEntry
	if err = json.Unmarshal(scope, &entries); err != nil {
		return "", err
	}
	inv.Tokens = append(inv.Tokens, policy.Token{ID: id, Creator: account, Scope: entries})
	return id, nil
}

// recipeReachTx finds the workspace's live recipe by name, adds its reach to inv and makes its
// creator the question's src when none is given.
func recipeReachTx(ctx context.Context, tx *db.Tx, sc policyScope, r *PolicyExplainRequest, inv *policy.Inventory) (string, error) {
	var id, creator, email string
	var canonical, sealed []byte
	err := tx.QueryRow(ctx, `SELECT r.id, r.account_id, u.primary_email, r.sealed FROM recipes r JOIN users u ON u.id=r.account_id
	 WHERE r.name=$1 AND r.revoked_at IS NULL AND coalesce(r.team_id,'')=$2 AND (r.account_id=$3 OR r.team_id IS NOT NULL AND $4)`,
		r.Recipe, sc.w.TeamID, sc.actor.AccountID, sc.readsPolicy()).Scan(&id, &creator, &email, &sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &PolicyInvalidError{Errors: policy.Errors{{Path: "/recipe", Code: "unknown_recipe", Message: "this workspace has no recipe named " + r.Recipe}}}
	}
	if err != nil {
		return "", err
	}
	var stored struct {
		Reach []policy.ScopeEntry `json:"reach"`
	}
	if _, canonical, err = tx.UnsealRecipe(sealed); err != nil {
		return "", err
	}
	if err = json.Unmarshal(canonical, &stored); err != nil {
		return "", err
	}
	if r.Src == "" {
		r.Src = "user:" + strings.ToLower(email)
	}
	inv.Recipes = append(inv.Recipes, policy.Recipe{ID: id, Creator: creator, Reach: stored.Reach})
	return id, nil
}
