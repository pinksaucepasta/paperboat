package teams

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// ErrPolicyReadForbidden means a member without the right to manage access asked for the policy or tested a draft.
var ErrPolicyReadForbidden = errors.New("members cannot read the access policy")

// ErrPolicyExplainForbidden means a member asked about someone else's access.
var ErrPolicyExplainForbidden = errors.New("members can explain only their own access")

type PolicyNames struct {
	Users []string `json:"users"`
	// UserNames is what each of Users is called, by e-mail; who has no name is left out.
	UserNames map[string]string `json:"user_names"`
	Machines  []string          `json:"machines"`
	Tunnels   []string          `json:"tunnels"`
	Services  []string          `json:"services"`
	Tags      []string          `json:"tags"`
	Groups    []string          `json:"groups"`
}

type PolicyView struct {
	Workspace           string               `json:"workspace"`
	Version             uint64               `json:"version"`
	Policy              string               `json:"policy"`
	Digest              string               `json:"digest"`
	UpdatedAt           time.Time            `json:"updated_at"`
	UpdatedBy           string               `json:"updated_by,omitempty"`
	UpdatedWithAPIToken string               `json:"updated_with_api_token,omitempty"`
	UpdatedWithRecipe   string               `json:"updated_with_recipe,omitempty"`
	Message             string               `json:"message"`
	CanEdit             string               `json:"can_edit"`
	Names               PolicyNames          `json:"names"`
	Actions             policy.PolicyActions `json:"actions"`
	// Warnings are about the current file: rules that do not hold for everybody yet.
	Warnings []string `json:"warnings,omitempty"`
}

type PolicyTests struct {
	Passed int `json:"passed"`
	Failed int `json:"failed"`
}

type PolicyValidation struct {
	Valid         bool            `json:"valid"`
	Errors        policy.Errors   `json:"errors"`
	Tests         PolicyTests     `json:"tests"`
	AccessChanges []policy.Change `json:"access_changes"`
	Confirm       string          `json:"confirm,omitempty"`
}

type PolicySaveRequest struct {
	Policy          string `json:"policy"`
	ExpectedVersion uint64 `json:"expected_version"`
	Message         string `json:"message,omitempty"`
	Confirm         string `json:"confirm,omitempty"`
}

type PolicyRestoreRequest struct {
	Version         uint64 `json:"version"`
	ExpectedVersion uint64 `json:"expected_version"`
	Message         string `json:"message,omitempty"`
	Confirm         string `json:"confirm,omitempty"`
}

type PolicyExplainRequest struct {
	Policy *string `json:"policy,omitempty"`
	Src    string  `json:"src,omitempty"`
	Dst    string  `json:"dst,omitempty"`
	Action string  `json:"action,omitempty"`
	Port   int     `json:"port,omitempty"`
	// APIToken names one of src's API tokens: the answer then includes the token's scope.
	APIToken string `json:"api_token,omitempty"`
	// Recipe names a recipe of the workspace: the answer is for its machines (src defaults to
	// its creator), narrowed by its reach.
	Recipe string `json:"recipe,omitempty"`
	// NewMachine asks, alone or with a draft, who could use a machine the caller adds to the workspace now.
	NewMachine bool `json:"new_machine,omitempty"`
}

// NewMachineAccess is who the rules let use a machine the caller would add now, before anybody is given it.
type NewMachineAccess struct {
	// You: the caller could. Everyone: every member could; People counts them and Names has the first two e-mails.
	// The last three are left out for a member who may not read the policy.
	You      bool     `json:"you"`
	Everyone bool     `json:"everyone,omitempty"`
	People   *int     `json:"people,omitempty"`
	Names    []string `json:"names,omitempty"`
}

type PolicyDecision struct {
	policy.Decision
	Guardrail string `json:"guardrail,omitempty"`
	// KeyDelivered is false when the policy lets a member use the team ENV but no key holder
	// has delivered them the team key yet (pb env grants sync); absent otherwise.
	KeyDelivered *bool `json:"key_delivered,omitempty"`
	// HoldFiles is the team's hold_files, for an allowed files action on a machine of it; absent otherwise.
	HoldFiles string `json:"hold_files,omitempty"`
}

type PolicyExplanation struct {
	Decision *PolicyDecision `json:"decision,omitempty"`
	WhoCan   []policy.Access `json:"who_can,omitempty"`
	WhatCan  []policy.Access `json:"what_can,omitempty"`
	// NewMachine answers new_machine.
	NewMachine *NewMachineAccess `json:"new_machine,omitempty"`
}

type PolicyVersion struct {
	Version   uint64    `json:"version"`
	Digest    string    `json:"digest"`
	CreatedAt time.Time `json:"created_at"`
	Author    string    `json:"author,omitempty"`
	APIToken  string    `json:"api_token,omitempty"`
	Recipe    string    `json:"recipe,omitempty"`
	Message   string    `json:"message"`
	Gained    int       `json:"gained"`
	Lost      int       `json:"lost"`
	Kind      string    `json:"kind"`
}

// policyScope is one request's view of a workspace: who is asking and what they may do.
type policyScope struct {
	w       Workspace
	id      string // "personal" or the team slug
	team    Team   // zero for personal
	actor   Member
	canEdit string // all, own_machines (their access and tags, through the per-machine calls) or none
	active  bool   // false while the team is suspended: reads only
}

// ReadsPolicy reports whether a role sees the rules and every name in them: owners, admins and auditors. Every other
// member, also one who shared a machine, sees only what they reach (policy.Compiled.SeenBy) and, on the machines they
// shared, who else reaches those.
func ReadsPolicy(role string) bool { return Allowed(role, PermissionAuditRead) }

func (sc policyScope) readsPolicy() bool { return ReadsPolicy(sc.actor.Role) }

// ReadsPolicyTx is ReadsPolicy for account's current role in team.
func ReadsPolicyTx(ctx context.Context, tx *db.Tx, account, team string) (bool, error) {
	role, err := viewerRoleTx(ctx, tx, team, account)
	return err == nil && ReadsPolicy(role), err
}

// scopeTx resolves ws for account under Lock.
func scopeTx(ctx context.Context, tx *db.Tx, account, ws string) (policyScope, error) {
	if err := Lock(ctx, tx); err != nil {
		return policyScope{}, err
	}
	if ws == "personal" {
		return policyScope{w: Workspace{Owner: account}, id: ws, actor: Member{AccountID: account, Role: "owner"}, canEdit: "all", active: true}, nil
	}
	t, err := ReadTx(ctx, tx, ws)
	if err != nil {
		return policyScope{}, err
	}
	m, ok := currentMember(t, account)
	if !ok || t.Deleted {
		return policyScope{}, ErrForbidden
	}
	if err := SSOGuardTx(ctx, tx, ws, account); err != nil {
		return policyScope{}, err
	}
	if t.OwnerAccount == account {
		m.Role = "owner"
	}
	sc := policyScope{w: Workspace{TeamID: ws}, id: ws, team: t, actor: m, canEdit: "none", active: !t.Suspended}
	switch {
	case Allowed(m.Role, PermissionSettingsManage):
		sc.canEdit = "all"
	case slices.ContainsFunc(t.Machines, func(b MachineBinding) bool { return b.Active && b.OwnerAccount == account }):
		sc.canEdit = "own_machines"
	}
	return sc, nil
}

// SeesUsageTx reports whether account sees the whole team's usage, whose rows name every machine: whoever reads the
// policy or manages billing.
func SeesUsageTx(ctx context.Context, tx *db.Tx, account, team string) (bool, error) {
	role, err := viewerRoleTx(ctx, tx, team, account)
	if err != nil || Allowed(role, PermissionBillingManage) {
		return err == nil, err
	}
	return ReadsPolicyTx(ctx, tx, account, team)
}

func (s *Service) Policy(ctx context.Context, account, ws string, version uint64) (PolicyView, error) {
	var out PolicyView
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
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
		if version != 0 && version != p.version {
			var kind string
			err = tx.QueryRow(ctx, `SELECT source,digest,created_at,coalesce(author,''),coalesce(api_token,''),coalesce(recipe,''),message,kind FROM workspace_policy_versions WHERE policy_id=$1 AND version=$2`, p.id, version).
				Scan(&p.source, &p.digest, &p.updatedAt, &p.updatedBy, &p.apiToken, &p.recipe, &p.message, &kind)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrPolicyUnavailable
			}
			if err != nil {
				return err
			}
			p.version = version
		}
		inv, err := policyInventoryTx(ctx, tx, sc.w)
		if err != nil {
			return err
		}
		out = viewOf(sc, p, inv)
		if version == 0 {
			out.Warnings, err = policyWarningsTx(ctx, tx, sc.w.TeamID, p.source)
		}
		return err
	})
	return out, err
}

func viewOf(sc policyScope, p storedPolicy, inv policy.Inventory) PolicyView {
	names := PolicyNames{Users: []string{}, UserNames: map[string]string{}, Machines: []string{}, Tunnels: []string{}, Services: []string{}, Tags: []string{}, Groups: []string{}}
	for _, m := range inv.Members {
		names.Users = append(names.Users, strings.ToLower(m.Email))
		if m.Name != "" {
			names.UserNames[strings.ToLower(m.Email)] = m.Name
		}
	}
	machineNames := inv.MachineNames()
	for _, m := range inv.Machines {
		names.Machines = append(names.Machines, machineNames[m.ID])
	}
	for _, r := range inv.Resources {
		names.Tunnels = append(names.Tunnels, r.Name)
	}
	for _, s := range inv.Services {
		if mn := machineNames[s.MachineID]; !s.Gone && mn != "" {
			names.Services = append(names.Services, mn+"/"+s.Name)
		}
	}
	if d, errs := policy.Parse(external(p.source, inv)); len(errs) == 0 {
		for t := range d.Tags {
			names.Tags = append(names.Tags, t)
		}
		for g := range d.Groups {
			names.Groups = append(names.Groups, g)
		}
	}
	names.Groups = append(names.Groups, inv.ProviderGroupNames()...)
	slices.Sort(names.Tunnels)
	slices.Sort(names.Services)
	slices.Sort(names.Tags)
	slices.Sort(names.Groups)
	return PolicyView{Workspace: sc.id, Version: p.version, Policy: string(external(p.source, inv)), Digest: p.digest, UpdatedAt: p.updatedAt,
		UpdatedBy: userLabel(inv, p.updatedBy), UpdatedWithAPIToken: p.apiToken, UpdatedWithRecipe: p.recipe, Message: p.message, CanEdit: sc.canEdit, Names: names,
		Actions: policy.ActionsByTarget(sc.w.TeamID != "")}
}

func userLabel(inv policy.Inventory, account string) string {
	for _, m := range inv.Members {
		if m.AccountID == account {
			return "user:" + strings.ToLower(m.Email)
		}
	}
	return ""
}

// ValidatePolicy is a dry run: errors, test results and the access changes against the saved
// version.
func (s *Service) ValidatePolicy(ctx context.Context, account, ws string, source []byte) (PolicyValidation, error) {
	var out PolicyValidation
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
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
		inv, err := policyInventoryTx(ctx, tx, sc.w, string(source))
		if err != nil {
			return err
		}
		d, next, errs := policy.Validate(source, inv, s.policy.Limits())
		out = PolicyValidation{Valid: len(errs) == 0, Errors: errs, AccessChanges: []policy.Change{}}
		if out.Errors == nil {
			out.Errors = policy.Errors{}
		}
		failed := map[string]bool{}
		for _, e := range errs {
			if parts := strings.SplitN(e.Path, "/", 4); len(parts) >= 3 && parts[1] == "tests" {
				failed[parts[2]] = true
			}
		}
		if !compileFailed(errs) {
			out.Tests = PolicyTests{Passed: len(d.Tests) - len(failed), Failed: len(failed)}
			out.AccessChanges = policy.Changes(compileStored(p.source, inv), next)
			if out.AccessChanges == nil {
				out.AccessChanges = []policy.Change{}
			}
			if len(out.AccessChanges) > 0 {
				out.Confirm = confirmation(out.AccessChanges)
			}
		}
		return nil
	})
	return out, err
}

func (s *Service) SavePolicy(ctx context.Context, account, ws string, r PolicySaveRequest) (PolicyView, error) {
	return s.writePolicy(ctx, account, ws, "", func(context.Context, *db.Tx, Workspace, storedPolicy) (policySave, error) {
		return policySave{actor: account, source: []byte(r.Policy), expected: r.ExpectedVersion, message: r.Message, confirm: r.Confirm, kind: "saved"}, nil
	})
}

func (s *Service) RestorePolicy(ctx context.Context, account, ws string, r PolicyRestoreRequest) (PolicyView, error) {
	return s.writePolicy(ctx, account, ws, "", func(ctx context.Context, tx *db.Tx, w Workspace, cur storedPolicy) (policySave, error) {
		var source string
		err := tx.QueryRow(ctx, `SELECT source FROM workspace_policy_versions WHERE policy_id=$1 AND version=$2`, cur.id, r.Version).Scan(&source)
		if errors.Is(err, pgx.ErrNoRows) {
			return policySave{}, ErrPolicyUnavailable
		}
		message := r.Message
		if message == "" {
			message = "Restored version " + strconv.FormatUint(r.Version, 10)
		}
		if err != nil {
			return policySave{}, err
		}
		inv, err := policyInventoryTx(ctx, tx, w)
		if err == nil && policy.LosesDeny([]byte(source), inv) {
			return policySave{}, &PolicyInvalidError{Errors: policy.Errors{{Path: "/rules", Code: "unknown_service", Message: "this version denies a service that is no longer published, and restoring it would drop that rule; publish the service and add the rule to the current file instead"}}}
		}
		return policySave{actor: account, source: external(source, inv), expected: r.ExpectedVersion, message: message, confirm: r.Confirm, kind: "restored"}, err
	})
}

// writePolicy saves what build returns. Only who manages the workspace's access may; machine, when set, is the one
// machine the change is about, and whoever shared it may too.
func (s *Service) writePolicy(ctx context.Context, account, ws, machine string, build func(context.Context, *db.Tx, Workspace, storedPolicy) (policySave, error)) (PolicyView, error) {
	var out PolicyView
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		sc, err := scopeTx(ctx, tx, account, ws)
		if err != nil {
			return err
		}
		inv, err := policyInventoryTx(ctx, tx, sc.w)
		if err != nil {
			return err
		}
		if !sc.active || sc.canEdit != "all" && !ownsMachine(inv, account, machine) {
			return ErrPolicyForbidden
		}
		cur, err := policyTx(ctx, tx, sc.w)
		if err != nil {
			return err
		}
		in, err := build(ctx, tx, sc.w, cur)
		if err != nil {
			return err
		}
		p, _, err := savePolicyTx(ctx, tx, sc.w, s.policy, in)
		if err != nil {
			return refusalFor(sc.actor.Role, err)
		}
		if inv, err = policyInventoryTx(ctx, tx, sc.w); err != nil {
			return err
		}
		out = viewOf(sc, p, inv)
		out.Warnings, err = policyWarningsTx(ctx, tx, sc.w.TeamID, p.source)
		return err
	})
	return out, err
}

// ownsMachine reports whether machine is one that account shared into the workspace.
func ownsMachine(inv policy.Inventory, account, machine string) bool {
	return slices.ContainsFunc(inv.Machines, func(m policy.Machine) bool { return m.ID == machine && m.PersonalOwner == account })
}
