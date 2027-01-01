package teams

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

const (
	// AdmissionAccepted: the machine is shared into the team right away.
	AdmissionAccepted = "accepted"
	// AdmissionPending: the machine waits for an owner or admin.
	AdmissionPending = "pending"
)

// MachineAdmission is a machine that asked to join a team and has not been accepted: pending, or
// declined (kept so its owner sees the answer).
type MachineAdmission struct {
	MachineID   string     `json:"machine_id"`
	Alias       string     `json:"alias"`
	RequestedBy string     `json:"requested_by"`
	State       string     `json:"state"`
	RequestedAt time.Time  `json:"requested_at"`
	DecidedBy   string     `json:"decided_by,omitempty"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
}

// admissionFor is what happens to a machine the actor adds: owners and admins add directly, other
// members wait when the team asks for approval and its policy does not except them.
func admissionFor(ctx context.Context, tx *db.Tx, t Team, actor Member) (string, error) {
	if !t.ApproveNewMachines || Allowed(actor.Role, PermissionSettingsManage) {
		return AdmissionAccepted, nil
	}
	var waits bool
	if err := tx.QueryRow(ctx, `SELECT `+WaitsForApprovalSQL+` FROM teams t WHERE t.team_id=$2`, actor.AccountID, t.TeamID).Scan(&waits); err != nil {
		return "", err
	}
	if waits {
		return AdmissionPending, nil
	}
	return AdmissionAccepted, nil
}

// WaitsForApprovalSQL is whether machines that member $1 adds to team t wait for an owner or admin (an owner's or
// admin's never do): approve_new_machines without the people it excepts.
const WaitsForApprovalSQL = `(t.approve_new_machines AND t.owner_account<>$1
 AND NOT EXISTS(SELECT 1 FROM team_members a WHERE a.team_id=t.team_id AND a.account_id=$1 AND a.active AND a.role='admin') AND NOT EXISTS(SELECT 1 FROM workspace_policies p JOIN workspace_policy_groups g ON g.policy_id=p.id
 WHERE p.team_id=t.team_id AND g.group_name='` + approveExceptGroup + `' AND g.account_id=$1))`

// MachineAcceptedSQL is whether team t takes account's own machine: always while it is shared into the team. One that was
// never shared is taken where the account's machines need no approval, unless the team declined it; one whose share ended is not.
func MachineAcceptedSQL(account, machine string) string {
	binding := `EXISTS(SELECT 1 FROM team_resource_bindings b WHERE b.team_id=t.team_id AND b.resource_kind='machine' AND b.resource_id=` + machine
	return `(` + binding + ` AND b.active) OR (NOT ` + strings.ReplaceAll(WaitsForApprovalSQL, "$1", account) + ` AND NOT ` + binding + `)
 AND NOT EXISTS(SELECT 1 FROM team_machine_requests r WHERE r.team_id=t.team_id AND r.machine_id=` + machine + ` AND r.state='declined')))`
}

// AdmissionFor tells what adding a machine to the team would do for this account.
func (s *Service) AdmissionFor(ctx context.Context, account, team string) (string, error) {
	var out string
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := Lock(ctx, tx); err != nil {
			return err
		}
		t, err := ReadTx(ctx, tx, team)
		if err != nil {
			return err
		}
		actor, ok := member(t, account)
		if t.Deleted || !ok {
			return ErrForbidden
		}
		out, err = admissionFor(ctx, tx, t, actor)
		return err
	})
	return out, err
}

func requestMachineTx(ctx context.Context, tx *db.Tx, team, machine, account string) error {
	_, err := tx.Exec(ctx, `INSERT INTO team_machine_requests(team_id,machine_id,requested_by,state) VALUES($1,$2,$3,'pending') ON CONFLICT(team_id,machine_id) DO UPDATE SET requested_by=EXCLUDED.requested_by,state='pending',requested_at=now(),decided_by=NULL,decided_at=NULL`, team, machine, account)
	return err
}

func readMachineRequestsTx(ctx context.Context, tx *db.Tx, team string, out *Team) error {
	rows, err := tx.Query(ctx, `SELECT r.machine_id,m.alias,r.requested_by,r.state,r.requested_at,coalesce(r.decided_by,''),r.decided_at FROM team_machine_requests r JOIN live_user_machines m ON m.id=r.machine_id WHERE r.team_id=$1 ORDER BY r.requested_at,r.machine_id`, team)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a MachineAdmission
		if err = rows.Scan(&a.MachineID, &a.Alias, &a.RequestedBy, &a.State, &a.RequestedAt, &a.DecidedBy, &a.DecidedAt); err != nil {
			return err
		}
		out.MachineRequests = append(out.MachineRequests, a)
	}
	return rows.Err()
}

// ViewFor shows account the team as it may see it: everything to whoever reads the policy; other members see the access
// rules about themselves or every member on machines they reach, and every rule on the machines they shared, and the
// machine and grant counts of what the pages list for them. Only owners and admins see others' machine requests.
func ViewFor(t Team, account string) Team {
	t.MyRole = viewerRole(t, account)
	if !Allowed(t.MyRole, PermissionSettingsManage) {
		t.MachineRequests = kept(t.MachineRequests, func(r MachineAdmission) bool { return r.RequestedBy == account })
	}
	if ReadsPolicy(t.MyRole) {
		return t
	}
	seen := t.policy.compiled().SeenBy(account).MachineIDs()
	t.MachineGrants = kept(t.MachineGrants, func(g MachineGrant) bool {
		return ownsMachine(t.policy.inv, account, g.MachineID) ||
			slices.Contains(seen, g.MachineID) && (g.Audience == "all_members" || g.AccountID == account)
	})
	t.TerminalSessionGrants = kept(t.TerminalSessionGrants, func(g TerminalSessionGrant) bool { return g.Audience == "all_members" || g.AccountID == account })
	t.MachineCount, t.GrantCount = len(seen), t.storedGrants[account]
	for _, g := range policyGrants(t.policy, t.TeamID) {
		if g.AccountID == account {
			t.GrantCount++
		}
	}
	return t
}

func kept[T any](all []T, keep func(T) bool) []T {
	out := []T{}
	for _, v := range all {
		if keep(v) {
			out = append(out, v)
		}
	}
	return out
}

// requestRowTx locks the pending or declined request of a machine.
func requestRowTx(ctx context.Context, tx *db.Tx, team, machine string) (requestedBy string, err error) {
	err = tx.QueryRow(ctx, `SELECT requested_by FROM team_machine_requests WHERE team_id=$1 AND machine_id=$2 FOR UPDATE`, team, machine).Scan(&requestedBy)
	if err == pgx.ErrNoRows {
		err = ErrNotFound
	}
	return requestedBy, err
}

// viewerRole is the account's role from the team's members when they are read, else the role the read recorded.
func viewerRole(t Team, account string) string {
	if actor, ok := currentMember(t, account); ok {
		return actor.Role
	}
	return t.MyRole
}
