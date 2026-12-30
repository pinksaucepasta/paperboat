package teams

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// Who may use the team's machines, as the policy decides it: access given on a machine by hand (a simple rule) and what
// every other rule gives. Rows are counts and bounded lists, so a team of thousands costs a page what a small one does.

// maximumAccessAccounts bounds the people one question or change is about.
const maximumAccessAccounts = 100

// MachineAccess is who has access to one machine.
type MachineAccess struct {
	MachineID string `json:"machine_id"`
	// Team is what every member may do.
	Team []string `json:"team"`
	// People is how many members may do more than that.
	People int `json:"people"`
}

// MachineAccessEntry is what everybody in the team (AccountID empty) or one member may do on a machine: Granted is given
// there by hand and can be changed there, Policy is given by the policy's other rules, Blocked is what a deny takes away,
// granted or not.
type MachineAccessEntry struct {
	AccountID string   `json:"account_id"`
	Granted   []string `json:"granted"`
	Policy    []string `json:"policy"`
	Blocked   []string `json:"blocked"`
	// BlockedPorts are the ports of private_access that the owner of a personal machine denies there in Personal, like
	// "22,8000-8100"; empty when Blocked has private_access.
	BlockedPorts string `json:"blocked_ports"`
	// TeamBlockedPorts are the ones the team's policy denies, on the machine or on a service that names the port, likewise.
	TeamBlockedPorts string `json:"team_blocked_ports"`
}

// MachineAccessDetail is one machine's entries, everybody first.
type MachineAccessDetail struct {
	MachineID string               `json:"machine_id"`
	Items     []MachineAccessEntry `json:"items"`
}

// MachineAccessChange gives (Add) and takes (Remove) actions on one machine, for everybody in the team and for each of
// AccountIDs: all of it or nothing. What it does not name stays as it is for each of them.
type MachineAccessChange struct {
	OperationID        string   `json:"operation_id"`
	ExpectedGeneration uint64   `json:"expected_generation"`
	MachineID          string   `json:"machine_id"`
	Everyone           bool     `json:"everyone,omitempty"`
	AccountIDs         []string `json:"account_ids,omitempty"`
	Add                []string `json:"add,omitempty"`
	Remove             []string `json:"remove,omitempty"`
}

func (r MachineAccessChange) valid() bool {
	if !validID(r.MachineID) || !r.Everyone && len(r.AccountIDs) == 0 || len(r.AccountIDs) > maximumAccessAccounts || slices.ContainsFunc(r.AccountIDs, func(id string) bool { return !validID(id) }) {
		return false
	}
	named := slices.Concat(r.Add, r.Remove)
	slices.Sort(named)
	return len(named) > 0 && len(slices.Compact(slices.Clone(named))) == len(named) && !slices.ContainsFunc(named, func(c string) bool { return !ValidMachineCapability(c) })
}

// ChangeMachineAccess applies r for whoever manages access to the machine: owners and admins, and its owner.
func (s *Service) ChangeMachineAccess(ctx context.Context, account, team string, r MachineAccessChange) (Team, error) {
	if !r.valid() {
		return Team{}, ErrInvalid
	}
	return s.mutate(ctx, account, team, r.OperationID, "machine_grant", r.ExpectedGeneration, r, func(ctx context.Context, tx *db.Tx, t Team, actor Member) error {
		if err := managesMachineAccessTx(ctx, tx, team, account, r.MachineID, actor); err != nil {
			return err
		}
		accounts := slices.Clone(r.AccountIDs)
		if r.Everyone {
			accounts = append(accounts, "")
		}
		return changeMachineAccessTx(ctx, tx, s.policy, team, account, r.MachineID, accounts, r.Add, r.Remove, true)
	})
}

// managesMachineAccessTx refuses who may not decide about a machine of the team, and a machine that is not in it.
func managesMachineAccessTx(ctx context.Context, tx *db.Tx, team, account, machine string, actor Member) error {
	owner, ownerTeam, err := machineOwnerTx(ctx, tx, machine)
	if err != nil {
		return err
	}
	if !Allowed(actor.Role, PermissionSettingsManage) && !(ownerTeam == "" && owner == account) || ownerTeam != "" && ownerTeam != team {
		return ErrForbidden
	}
	var bound bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_resource_bindings WHERE team_id=$1 AND resource_kind='machine' AND resource_id=$2 AND active AND owner_account=$3)`, team, machine, owner).Scan(&bound); err != nil {
		return err
	}
	if !bound {
		return ErrForbidden
	}
	return nil
}

// changeMachineAccessTx edits the simple rules of machine for each of accounts ("" is everybody) in one save;
// missing leaves out what an account has through the policy's other rules, so it ends with those. The caller has checked
// rights and the binding.
func changeMachineAccessTx(ctx context.Context, tx *db.Tx, cfg config.WorkspacePolicy, team, actor, machine string, accounts, add, remove []string, missing bool) error {
	return setPolicyTx(ctx, tx, Workspace{TeamID: team}, cfg, actor, accounts, "Machine access changed", func(ext []byte, inv policy.Inventory) ([]byte, error) {
		if !slices.ContainsFunc(inv.Machines, func(m policy.Machine) bool { return m.ID == machine }) {
			return nil, ErrForbidden
		}
		d, errs := policy.Parse(ext)
		if len(errs) > 0 {
			return nil, &PolicyInvalidError{Errors: errs}
		}
		rest, errs := policy.Compile(policy.WithoutSimpleRules(d), inv, policy.Limits{})
		if len(errs) > 0 {
			return nil, &PolicyInvalidError{Errors: errs}
		}
		target := "machine:" + inv.MachineName(machine)
		for _, account := range accounts {
			subject, ok := accessSubject(inv, account)
			if !ok {
				return nil, ErrForbidden
			}
			before, give := simpleActions(d, subject, target), add
			if missing {
				given := givenByPolicy(rest, inv, account, machine)
				give = kept(add, func(a string) bool { return !slices.Contains(given, a) })
			}
			after := slices.DeleteFunc(slices.Concat(before, give), func(a string) bool { return slices.Contains(remove, a) })
			slices.Sort(after)
			if after = slices.Compact(after); slices.Equal(before, after) {
				continue
			}
			var err error
			if ext, err = policy.SetSimpleRule(ext, subject, target, after); err != nil {
				return nil, err
			}
		}
		return ext, nil
	})
}

// accessSubject is the src of a simple rule about account, everybody for "".
func accessSubject(inv policy.Inventory, account string) (string, bool) {
	if account == "" {
		return "role:member", true
	}
	for _, m := range inv.Members {
		if m.AccountID == account {
			return "user:" + strings.ToLower(m.Email), true
		}
	}
	return "", false
}

// simpleActions are the actions d's simple rules give subject on target, sorted.
func simpleActions(d policy.Document, subject, target string) []string {
	out := []string{}
	for _, r := range policy.SimpleRules(d) {
		if strings.EqualFold(r.Subject, subject) && r.Target == target {
			out = append(out, r.Allow...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// machineAccessPolicyTx reads a team's policy for questions about accounts and the machines keep says yes to: rules, tags
// and denies about other machines are left out, so it stays small. others is as in policyInventoryForTx.
func machineAccessPolicyTx(ctx context.Context, tx *db.Tx, team string, accounts []string, keep func(policy.Machine) bool) (policy.Inventory, policy.Document, map[string]int, error) {
	var source string
	if err := tx.QueryRow(ctx, `SELECT source FROM workspace_policies WHERE team_id=$1`, team).Scan(&source); err == pgx.ErrNoRows {
		source = teamDefaultPolicy
	} else if err != nil {
		return policy.Inventory{}, policy.Document{}, nil, err
	}
	inv, others, err := policyInventoryForTx(ctx, tx, Workspace{TeamID: team}, source, accounts)
	if err != nil {
		return inv, policy.Document{}, nil, err
	}
	slices.SortFunc(inv.Machines, func(a, b policy.Machine) int { return strings.Compare(a.ID, b.ID) }) // as cursors compare
	inv.Machines = kept(inv.Machines, keep)
	inv.Services, inv.Resources = nil, nil
	d, errs := policy.Parse(external(source, inv))
	if len(errs) > 0 {
		return inv, policy.Document{}, nil, errs
	}
	return inv, d, others, nil
}

// machineActions are the machine actions d gives account on machine.
func machineActions(c policy.Compiled, account, machine string) []string {
	return kept(MachineCapabilities, func(action string) bool {
		return c.Decide(account, policy.Target{Kind: "machine", ID: machine}, action, 0).Allowed
	})
}

// teamActions are the machine actions every member has on machine.
func teamActions(c policy.Compiled, inv policy.Inventory, machine string) []string {
	out := slices.Clone(MachineCapabilities)
	for _, m := range inv.Members {
		have := machineActions(c, m.AccountID, machine)
		out = kept(out, func(action string) bool { return slices.Contains(have, action) })
	}
	return out
}

// givenByPolicy are the actions that rest, a policy without its simple rules, gives account ("" is everybody) on
// machine as a simple rule would: private_access only with every port one opens, or the rest could not be given by hand.
func givenByPolicy(rest policy.Compiled, inv policy.Inventory, account, machine string) []string {
	accounts := []string{account}
	if account == "" {
		accounts = nil
		for _, m := range inv.Members {
			accounts = append(accounts, m.AccountID)
		}
	}
	return kept(MachineCapabilities, func(action string) bool {
		ports := []int{0}
		if action == policy.ActionPrivateAccess {
			ports = []int{80, 443, 1024, 65535} // the ends of the default ports
		}
		return !slices.ContainsFunc(accounts, func(account string) bool {
			return slices.ContainsFunc(ports, func(port int) bool {
				return !rest.Decide(account, policy.Target{Kind: "machine", ID: machine}, action, port).Allowed
			})
		})
	})
}

// blockedActions are the machine actions a deny takes from account ("" is everybody) on machine.
func blockedActions(c policy.Compiled, inv policy.Inventory, account, machine string) []string {
	return kept(MachineCapabilities, func(action string) bool {
		for _, m := range inv.Members {
			if (account == "" || m.AccountID == account) && c.Decide(m.AccountID, policy.Target{Kind: "machine", ID: machine}, action, 0).Reason != "denied_by_rule" {
				return false
			}
		}
		return true
	})
}

// MachineAccessList pages who has access to each machine of the team, by machine ID: every machine for who reads the
// policy, else the ones account shared.
func (s *Service) MachineAccessList(ctx context.Context, account, team, cursor string, limit int) (paging.Page[MachineAccess], error) {
	out := paging.New[MachineAccess](nil)
	limit, err := pageLimit(limit)
	if err != nil {
		return out, err
	}
	key, err := decodePageCursor(team, "machine-access", cursor, 1)
	if err != nil {
		return out, err
	}
	after := ""
	if key != nil {
		after = key[0]
	}
	err = s.readPage(ctx, account, team, func(ctx context.Context, tx *db.Tx) error {
		total := 0
		out = paging.New[MachineAccess](nil) // a replay starts over
		reader, err := ReadsPolicyTx(ctx, tx, account, team)
		if err != nil {
			return err
		}
		page, more := 0, false
		inv, d, others, err := machineAccessPolicyTx(ctx, tx, team, []string{account}, func(m policy.Machine) bool { // in ID order
			if !reader && m.PersonalOwner != account {
				return false
			}
			total++
			if m.ID <= after {
				return false
			}
			more = page == limit
			if more {
				return false
			}
			page++
			return true
		})
		if err != nil {
			return err
		}
		out.Total = &total
		c, errs := policy.Compile(d, inv, policy.Limits{})
		if len(errs) > 0 {
			return errs
		}
		for _, m := range inv.Machines {
			row := MachineAccess{MachineID: m.ID, Team: teamActions(c, inv, m.ID)}
			for _, member := range inv.Members {
				if slices.ContainsFunc(machineActions(c, member.AccountID, m.ID), func(a string) bool { return !slices.Contains(row.Team, a) }) {
					row.People += max(1, others["user:"+member.Email])
				}
			}
			out.Items = append(out.Items, row)
		}
		if more {
			out.NextCursor = encodePageCursor(team, "machine-access", out.Items[len(out.Items)-1].MachineID)
		}
		return nil
	})
	return out, err
}

// MachineAccess answers what everybody and each of accounts may do on one machine, to whoever manages its access.
func (s *Service) MachineAccess(ctx context.Context, account, team, machine string, accounts []string) (MachineAccessDetail, error) {
	out := MachineAccessDetail{MachineID: machine}
	if !validID(machine) || len(accounts) > maximumAccessAccounts || slices.ContainsFunc(accounts, func(id string) bool { return !validID(id) }) {
		return out, ErrInvalid
	}
	err := s.readPage(ctx, account, team, func(ctx context.Context, tx *db.Tx) error {
		out.Items = nil
		reader, err := ReadsPolicyTx(ctx, tx, account, team)
		if err != nil {
			return err
		}
		inv, d, _, err := machineAccessPolicyTx(ctx, tx, team, append([]string{account}, accounts...), func(m policy.Machine) bool { return m.ID == machine })
		if err != nil {
			return err
		}
		if len(inv.Machines) == 0 || !reader && inv.Machines[0].PersonalOwner != account {
			return ErrForbidden
		}
		whole, errs := policy.Compile(d, inv, policy.Limits{})
		if len(errs) > 0 {
			return errs
		}
		rest, errs := policy.Compile(policy.WithoutSimpleRules(d), inv, policy.Limits{})
		if len(errs) > 0 {
			return errs
		}
		target := "machine:" + inv.MachineName(machine)
		out.Items = append(out.Items, MachineAccessEntry{Granted: simpleActions(d, "role:member", target), Policy: givenByPolicy(rest, inv, "", machine), Blocked: blockedActions(whole, inv, "", machine)})
		for _, id := range accounts {
			subject, ok := accessSubject(inv, id)
			if !ok {
				return ErrNotFound
			}
			out.Items = append(out.Items, MachineAccessEntry{AccountID: id, Granted: simpleActions(d, subject, target), Policy: givenByPolicy(rest, inv, id, machine), Blocked: blockedActions(whole, inv, id, machine)})
		}
		return blockedPortsTx(ctx, tx, team, machine, inv.Machines[0].PersonalOwner != "", out.Items)
	})
	return out, err
}

// blockedPortsTx fills in which ports of private_access are blocked for each of items, and blocks the action for whom the
// team's policy leaves no port to open by hand: the policy says that of a deny only where a rule allows something.
func blockedPortsTx(ctx context.Context, tx *db.Tx, team, machine string, personal bool, items []MachineAccessEntry) error {
	accounts := []string{}
	for _, item := range items {
		accounts = append(accounts, item.AccountID)
	}
	byHand := []string{}
	for _, p := range policy.DefaultPrivatePorts {
		byHand = append(byHand, fmt.Sprintf("[%d,%d]", p.From, p.To))
	}
	const list = `(SELECT coalesce(string_agg(CASE WHEN upper(r)-lower(r)=1 THEN lower(r)::text ELSE lower(r)||'-'||upper(r)-1 END,',' ORDER BY r),'') FROM unnest(`
	rows, err := tx.Query(ctx, `SELECT CASE WHEN $4 THEN `+list+`machine_policy_denied_ports(a.id,$2,'private_access')) r) ELSE '' END,
	 `+list+`p.denied+workspace_policy_service_denied_ports(a.id,$3,$2)) r), isempty($5::text::int4multirange+p.given-p.denied)
	 FROM unnest($1::text[]) WITH ORDINALITY a(id,n) CROSS JOIN LATERAL workspace_policy_port_rules(a.id,$3,$2,'private_access') p ORDER BY a.n`,
		accounts, machine, team, personal, "{"+strings.Join(byHand, ",")+"}")
	if err != nil {
		return err
	}
	defer rows.Close()
	for i := 0; rows.Next(); i++ {
		var owner, ours string
		var closed bool
		if err := rows.Scan(&owner, &ours, &closed); err != nil {
			return err
		}
		blocked := slices.Contains(items[i].Blocked, policy.ActionPrivateAccess)
		if closed && !blocked {
			items[i].Blocked = append(items[i].Blocked, policy.ActionPrivateAccess)
		}
		if !closed && !blocked {
			items[i].BlockedPorts, items[i].TeamBlockedPorts = owner, ours
		}
	}
	return rows.Err()
}
