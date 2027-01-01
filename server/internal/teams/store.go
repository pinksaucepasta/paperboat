package teams

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/config"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
)

type Service struct {
	db   *db.DB
	mail config.TransactionalMail
	// links: an invitation is a one-time link that also makes the account (package signinlinks).
	links  bool
	policy config.WorkspacePolicy
}

func NewService(store *db.DB) *Service {
	d := config.Default()
	return &Service{db: store, mail: d.Mail, policy: d.WorkspacePolicy}
}

// ConfigurePolicy supplies the workspace policy limits before serving requests.
func (s *Service) ConfigurePolicy(p config.WorkspacePolicy) { s.policy = p }

// UseLinks makes invitations one-time links, on a server with its own accounts.
func (s *Service) UseLinks() { s.links = true }

// ConfigureMail supplies deployment policy before serving requests.
func (s *Service) ConfigureMail(policy config.TransactionalMail) {
	s.mail = policy
}

// Lock serializes team-touching writes; call it first in the transaction (see db.LockTeamWrites).
func Lock(ctx context.Context, tx *db.Tx) error {
	return db.LockTeamWrites(ctx, tx)
}

// LockReads orders a transaction that reads any team's state (who may do this) against every team writer, but not against
// others like it; call it first in the transaction (see db.LockTeamReads).
func LockReads(ctx context.Context, tx *db.Tx) error {
	return db.LockTeamReads(ctx, tx)
}

// LockFor serializes writes of one team against that team's writers only (see db.LockTeamWritesFor), so unrelated
// teams never queue on each other. team "" (personal scope, team unknown before the transaction) takes Lock.
func LockFor(ctx context.Context, tx *db.Tx, team string) error {
	if team == "" {
		return Lock(ctx, tx)
	}
	return db.LockTeamWritesFor(ctx, tx, team)
}

// invitationTeam is the team an invitation belongs to, fixed when it is created. It is read before the transaction
// so the transaction can lock that team first; "" when there is no such invitation (the transaction reports it).
func (s *Service) invitationTeam(ctx context.Context, id string) (string, error) {
	var team string
	err := s.db.Pool().QueryRow(ctx, `SELECT team_id FROM paperboat.team_invitations WHERE invitation_id=$1`, id).Scan(&team)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return team, err
}

// Team structure writes (creating a team, invitations, membership and settings changes) queue on one session lock
// taken before their serializable snapshot (db.InTxUnderSessionLock). Run concurrently they abort each other with
// 40001 across teams: the per-account team cap (capacity) and the small membership tables put every team's reads
// and writes on the same pages. No other transaction takes it, so ENV and other accounts never wait for it.
const membershipLockKey, membershipLockSeed = "team-membership", 1885687002

func (s *Service) inMembershipTx(ctx context.Context, fn func(context.Context, *db.Tx) error) error {
	return MembershipTx(ctx, s.db, fn)
}

// MembershipTx is that transaction for a package without a Service (server/ee/teamidentity).
func MembershipTx(ctx context.Context, store *db.DB, fn func(context.Context, *db.Tx) error) error {
	return store.InTxUnderSessionLock(ctx, membershipLockKey, membershipLockSeed, fn)
}

// InMembershipTx is the transaction for making an account that may join a team with it (package signin).
func (s *Service) InMembershipTx(ctx context.Context, fn func(context.Context, *db.Tx) error) error {
	return s.inMembershipTx(ctx, fn)
}

// LockTeam serializes writes that touch only this team (see db.LockTeamWritesFor).
func LockTeam(ctx context.Context, tx *db.Tx, team string) error {
	return db.LockTeamWritesFor(ctx, tx, team)
}

// mutationEvents names the audit event of each kind of team change (mutate).
var mutationEvents = map[string]string{
	"rename": "team.renamed", "delete": "team.deleted", "transfer": "team.ownership_transferred",
	"private_access": "team.private_access_changed",
	"env_names":      "environment.names_setting_changed", "attach": "team.tunnels_changed", "grant": "team.access_granted",
	"role": "member.role_changed", "remove": "member.removed", "leave": "member.left", "cancel_invite": "invitation.cancelled",
	"machine_grant": "machine.access_granted", "machine_share": "machine.shared", "machine_unshare": "machine.unshared",
	"machine_request": "machine.team_requested", "machine_approve": "machine.team_accepted", "machine_decline": "machine.team_declined",
	"machine_remove": "machine.team_removed", "machine_transfer_to_team": "machine.moved_to_team",
	"machine_transfer_to_personal": "machine.moved_to_personal",
	"terminal_session_grant":       "terminal.shared", "terminal_session_end": "terminal.share_ended",
}

// changedSettings are a team's settings before and after a change.
func changedSettings(before, after Team) []audit.Change {
	return audit.Changed(
		audit.Change{Field: "name", Before: before.DisplayName, After: after.DisplayName},
		audit.Change{Field: "owner", Before: before.OwnerAccount, After: after.OwnerAccount},
		audit.Change{Field: "approve_new_machines", Before: before.ApproveNewMachines, After: after.ApproveNewMachines},
		audit.Change{Field: "allow_private_access", Before: before.AllowPrivateAccess, After: after.AllowPrivateAccess},
		audit.Change{Field: "env_names_listable", Before: before.ENVNamesListable, After: after.ENVNamesListable},
	)
}

func AuditTx(ctx context.Context, tx *db.Tx, account, team, event, operation string, metadata map[string]any, changes ...audit.Change) error {
	metadata, err := activityMetadata(metadata, true)
	if err != nil {
		return err
	}
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: event, ResourceType: "team", ResourceID: team, IdempotencyKey: account + ":" + operation, Metadata: metadata, Changes: changes})
}

// ReadTx reads a team and locks its row, for a change that depends on what it read.
func ReadTx(ctx context.Context, tx *db.Tx, id string) (Team, error) {
	return readTxFor(ctx, tx, id, " FOR UPDATE", false, nil)
}

// readForWriteTx is ReadTx for a write that decides on a few accounts only: it locks the team row the same way and
// reads everything ReadTx reads except the member rows, of which it keeps only accounts' (member, currentMember and
// check then decide exactly as on the full read). MemberCount counts every active member. A write at 10,000 members
// would otherwise load them all under the team lock.
func readForWriteTx(ctx context.Context, tx *db.Tx, id string, accounts []string) (Team, error) {
	if accounts == nil {
		return ReadTx(ctx, tx, id)
	}
	return readTxFor(ctx, tx, id, " FOR UPDATE", false, accounts)
}

// readSummaryTx reads a team without locking it, inside a read-only snapshot, and without its member, grant
// and machine rows: it carries their counts, and clients page the rows (pages.go). viewer is whom ViewFor may show it to.
func readSummaryTx(ctx context.Context, tx *db.Tx, id, viewer string) (Team, error) {
	return readTxFor(ctx, tx, id, "", true, []string{viewer})
}

// grantRowFilter selects the stored grants a team shows; the team ENV's and inspect/replay grants are the policy's.
const grantRowFilter = `resource_kind<>'env' AND permission NOT IN ('inspect','replay')`

func readTxFor(ctx context.Context, tx *db.Tx, id, lock string, summary bool, accounts []string) (Team, error) {
	out := Team{TeamID: id, Members: []Member{}, Grants: []Grant{}, Machines: []MachineBinding{}, MachineGrants: []MachineGrant{}, MachineRequests: []MachineAdmission{}, TerminalSessionGrants: []TerminalSessionGrant{}}
	err := tx.QueryRow(ctx, `SELECT sso_required,approve_new_machines,env_names_listable,coalesce((SELECT p.allow_private_access FROM workspace_policies p WHERE p.team_id=$1),false),coalesce(display_name,team_id),coalesce(display_name,team_id),owner_account,generation,deleted_at IS NOT NULL,suspended,CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN suspended THEN 'suspended' ELSE coalesce((SELECT 'ready' FROM environment_vault_teams WHERE team_id=$1),'not_initialized') END FROM teams WHERE team_id=$1`+lock, id).Scan(&out.SSORequired, &out.ApproveNewMachines, &out.ENVNamesListable, &out.AllowPrivateAccess, &out.Name, &out.DisplayName, &out.OwnerAccount, &out.Generation, &out.Deleted, &out.Suspended, &out.ENVStatus)
	if err != nil {
		return out, mapTeamReadNotFound(err)
	}
	var stored []byte
	if summary {
		err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM team_members WHERE team_id=$1 AND active),
 (SELECT count(*) FROM team_resource_grants WHERE team_id=$1 AND `+grantRowFilter+`),
 (SELECT count(*) FROM team_resource_bindings b JOIN live_user_machines m ON m.id=b.resource_id WHERE b.team_id=$1 AND b.resource_kind='machine' AND b.active),
 (SELECT coalesce(jsonb_object_agg(account_id,n),'{}') FROM (SELECT account_id,count(*) AS n FROM team_resource_grants WHERE team_id=$1 AND `+grantRowFilter+` GROUP BY account_id) g)`, id).Scan(&out.MemberCount, &out.GrantCount, &out.MachineCount, &stored)
		if err == nil {
			err = json.Unmarshal(stored, &out.storedGrants)
		}
		if err != nil {
			return out, err
		}
	} else if err = readMembersAndGrantsTx(ctx, tx, id, accounts, &out); err != nil {
		return out, err
	} else {
		out.storedGrants = map[string]int{}
		for _, g := range out.Grants {
			out.storedGrants[g.AccountID]++
		}
	}
	teamPolicy, err := teamPolicyTx(ctx, tx, id, accounts)
	if err != nil {
		return out, err
	}
	out.policy = teamPolicy
	if policy := policyGrants(teamPolicy, id); summary {
		out.GrantCount += len(policy)
	} else {
		out.Grants = append(out.Grants, policy...)
	}
	rows, err := tx.Query(ctx, `SELECT terminal_session_id,audience,coalesce(account_id,''),role,generation,active FROM team_terminal_session_grants WHERE team_id=$1 ORDER BY terminal_session_id,audience,account_id`, id)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var g TerminalSessionGrant
		if err = rows.Scan(&g.TerminalSessionID, &g.Audience, &g.AccountID, &g.Role, &g.Generation, &g.Active); err != nil {
			rows.Close()
			return out, err
		}
		out.TerminalSessionGrants = append(out.TerminalSessionGrants, g)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if !summary {
		if err = readMachinesTx(ctx, tx, id, &out); err != nil {
			return out, err
		}
		out.GrantCount, out.MachineCount = len(out.Grants), len(out.Machines)
		for _, m := range out.Members {
			if m.Active {
				out.MemberCount++
			}
		}
		if accounts != nil {
			if err = tx.QueryRow(ctx, `SELECT count(*) FROM team_members WHERE team_id=$1 AND active`, id).Scan(&out.MemberCount); err != nil {
				return out, err
			}
		}
	}
	out.MachineGrants = machineGrants(teamPolicy)
	err = readMachineRequestsTx(ctx, tx, id, &out)
	return out, err
}

func mapTeamReadNotFound(err error) error {
	if err == pgx.ErrNoRows {
		return ErrNotFound
	}
	return err
}

// AuthorizeTx requires Lock first. Decisions describe current authoritative state;
// consumers must revalidate generations before forwarding or using cached access.
func AuthorizeTx(ctx context.Context, tx *db.Tx, account, team, kind, id, permission string) (Decision, error) {
	return authorizeTx(ctx, tx, account, team, kind, id, permission, " FOR UPDATE OF t")
}

// AuthorizeSharedTx is AuthorizeTx without the team's row lock, for a check that runs at a script's request rate: such checks
// of one team do not queue behind each other. The read fence still orders it against the team's writers.
func AuthorizeSharedTx(ctx context.Context, tx *db.Tx, account, team, kind, id, permission string) (Decision, error) {
	return authorizeTx(ctx, tx, account, team, kind, id, permission, "")
}

func authorizeTx(ctx context.Context, tx *db.Tx, account, team, kind, id, permission, lock string) (Decision, error) {
	var accountActive bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND status='active')`, account).Scan(&accountActive); err != nil {
		return Decision{}, err
	}
	if !accountActive {
		return Decision{}, ErrForbidden
	}
	if kind == "machine" {
		return AuthorizeMachineTx(ctx, tx, account, team, id, permission)
	}
	var d Decision
	var paid bool
	if err := tx.QueryRow(ctx, `SELECT team_paid_entitled($1)`, team).Scan(&paid); err != nil {
		return d, err
	}
	if !paid {
		return d, ErrForbidden
	}
	// Only the caller's membership and this resource's rows decide.
	d = Decision{TeamID: team, AccountID: account, ResourceKind: kind, ResourceID: id, Permission: permission}
	var member bool
	err := tx.QueryRow(ctx, `SELECT t.generation,coalesce(m.membership_generation,0),coalesce(CASE WHEN t.owner_account=$2 THEN 'owner' ELSE m.role END,''),
 t.deleted_at IS NULL AND NOT t.suspended AND coalesce(m.active,false)
 FROM teams t LEFT JOIN team_members m ON m.team_id=t.team_id AND m.account_id=$2 WHERE t.team_id=$1`+lock, team, account).Scan(&d.TeamGeneration, &d.MembershipGeneration, &d.Role, &member)
	if err != nil {
		return Decision{}, mapTeamReadNotFound(err)
	}
	if !member {
		return Decision{}, ErrForbidden
	}
	var active bool
	err = tx.QueryRow(ctx, `SELECT active,generation FROM team_resource_bindings WHERE team_id=$1 AND resource_kind=$2 AND resource_id=$3`, team, kind, id).Scan(&active, &d.BindingGeneration)
	if err == pgx.ErrNoRows || err == nil && !active {
		return d, ErrForbidden
	}
	if err != nil {
		return d, err
	}
	if kind == "tunnel" || kind == "lazy_policy" {
		var current bool
		query := `SELECT EXISTS(SELECT 1 FROM tunnels t JOIN team_resource_bindings b ON b.resource_id=t.id AND b.owner_account=t.account_id WHERE b.team_id=$1 AND b.resource_kind='tunnel' AND t.id=$2 AND t.deleted_at IS NULL AND ` + endpoints.UnlapsedTunnel + `)`
		if kind == "lazy_policy" {
			query = `SELECT EXISTS(SELECT 1 FROM lazy_access_policies r JOIN team_resource_bindings b ON b.resource_id=r.id AND b.owner_account=r.account_id WHERE b.team_id=$1 AND b.resource_kind='lazy_policy' AND r.id=$2 AND r.deleted_at IS NULL AND r.expires_at>now())`
		}
		if err = tx.QueryRow(ctx, query, team, id).Scan(&current); err != nil {
			return d, err
		}
		if !current {
			return d, ErrForbidden
		}
	}
	if kind == "env" || policyResourceAction(kind, permission) {
		// The team ENV and tunnel inspect/replay follow the team policy; a policy save
		// advances GrantGeneration, which fences what was authorized under the old version.
		var allowed bool
		var version uint64
		allowed = kind == "env" && id == team
		q, args := `SELECT team_env_permission($1,$2)='write' OR (team_env_permission($1,$2)='read' AND $3::text='read')`, []any{account, team, permission}
		if kind != "env" {
			allowed = true
			q, args = `SELECT workspace_policy_resource_allowed($1,$2,$4,$5,$3)`, []any{account, team, permission, kind, id}
		}
		var decided bool
		if err = tx.QueryRow(ctx, q+`,coalesce((SELECT version FROM workspace_policies WHERE team_id=$2),0)`, args...).Scan(&decided, &version); err != nil {
			return d, err
		}
		allowed = allowed && decided
		if !allowed {
			return d, ErrForbidden
		}
		d.GrantGeneration = version
		return d, nil
	}
	// The member's own grants on this resource (policy grants are only the env and inspect/replay, decided above).
	rows, err := tx.Query(ctx, `SELECT permission,generation FROM team_resource_grants g
 WHERE team_id=$1 AND account_id=$2 AND resource_kind=$3 AND resource_id=$4 AND active AND permission NOT IN ('inspect','replay') AND grant_counts(g)
 ORDER BY permission`, team, account, kind, id)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var granted string
		var generation uint64
		if err = rows.Scan(&granted, &generation); err != nil {
			return d, err
		}
		if permits(kind, granted, permission) {
			d.GrantGeneration = generation
			return d, nil
		}
	}
	if err = rows.Err(); err != nil {
		return d, err
	}
	rows.Close()
	if kind == "tunnel" && permission == "use" {
		var open bool
		var version uint64
		if err = tx.QueryRow(ctx, `SELECT machine_made_tunnel_open($1,$2,$3),coalesce((SELECT version FROM workspace_policies WHERE team_id=$2),0)`, account, team, id).Scan(&open, &version); err != nil {
			return d, err
		}
		if open {
			d.GrantGeneration = version // a policy save takes it away, as it does an inspect right
			return d, nil
		}
	}
	return d, ErrForbidden
}
func (s *Service) Authorize(ctx context.Context, account, team, kind, id, permission string) (Decision, error) {
	var out Decision
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := Lock(ctx, tx); err != nil {
			return err
		}
		var err error
		out, err = AuthorizeTx(ctx, tx, account, team, kind, id, permission)
		return err
	})
	return out, err
}

func InvalidateENVTx(ctx context.Context, tx *db.Tx, team string) error {
	_, err := tx.Exec(ctx, `UPDATE environment_vault_layer_fences SET generation=generation+1 WHERE owner_kind='team' AND owner_id=$1`, team)
	return err
}

// RemoveMemberTx revokes immediately, without requiring keys to finish rekey.
// The caller authorizes the target and advances the team's generation atomically.
func RemoveMemberTx(ctx context.Context, tx *db.Tx, team, account string) error {
	if err := fenceDepartingRelayTx(ctx, tx, team, account); err != nil {
		return err
	}
	for _, q := range []string{`UPDATE team_resource_bindings SET active=false,generation=generation+1 WHERE team_id=$1 AND resource_kind='terminal_session' AND owner_account=$2 AND active`, `UPDATE team_terminal_session_grants SET active=false,generation=generation+1 WHERE team_id=$1 AND account_id=$2 AND active`, `UPDATE team_resource_bindings b SET active=false,generation=b.generation+1 FROM user_machines m WHERE b.team_id=$1 AND b.resource_kind='machine' AND b.resource_id=m.id AND m.user_id=$2 AND m.owner_team_id IS NULL AND b.active`, `UPDATE team_members SET active=false,membership_generation=membership_generation+1 WHERE team_id=$1 AND account_id=$2 AND active`, `UPDATE team_resource_grants SET active=false,generation=generation+1 WHERE team_id=$1 AND account_id=$2 AND active`, `UPDATE environment_vault_team_members SET grant_epoch=0 WHERE team_id=$1 AND account_id=$2`, `DELETE FROM environment_vault_team_grants WHERE team_id=$1 AND account_id=$2`, `DELETE FROM recording_key_grants WHERE team_id=$1 AND account_id=$2`, `UPDATE team_invitations SET cancelled_at=now() WHERE team_id=$1 AND (recipient_account=$2 OR created_by=$2) AND accepted_at IS NULL AND cancelled_at IS NULL`, `UPDATE team_invitations i SET cancelled_at=now() FROM users u WHERE i.team_id=$1 AND u.id=$2 AND u.email_verified AND i.recipient_account IS NULL AND paperboat.canonical_email_address(i.recipient_email)=paperboat.canonical_email_address(u.primary_email) AND i.accepted_at IS NULL AND i.cancelled_at IS NULL`, `DELETE FROM team_machine_requests WHERE team_id=$1 AND requested_by=$2`} {
		if _, err := tx.Exec(ctx, q, team, account); err != nil {
			return err
		}
	}
	if err := revokeDepartingResourcesTx(ctx, tx, team, account); err != nil {
		return err
	}
	// The member and the personal machines they shared leave the policy for good.
	if err := refreshPolicyTx(ctx, tx, Workspace{TeamID: team}, ""); err != nil {
		return err
	}
	return nil
}
func replay(ctx context.Context, tx *db.Tx, account, op, kind string, request, out any) (bool, []byte, error) {
	if !validID(account) || !validID(op) {
		return false, nil, ErrInvalid
	}
	raw, err := json.Marshal([]any{kind, request})
	if err != nil {
		return false, nil, err
	}
	hash := sha256.Sum256(raw)
	var digest, data []byte
	err = tx.QueryRow(ctx, `SELECT request_digest,result FROM team_operations WHERE account_id=$1 AND operation_id=$2`, account, op).Scan(&digest, &data)
	if err == pgx.ErrNoRows {
		return false, hash[:], nil
	}
	if err != nil {
		return false, nil, err
	}
	if !bytes.Equal(hash[:], digest) {
		return false, nil, ErrConflict
	}
	if err = json.Unmarshal(data, out); err != nil {
		return false, nil, err
	}
	return true, hash[:], nil
}

// receipt is t without whom and what it holds.
func receipt(t Team) Team {
	t.Members = []Member{}
	t.Grants = []Grant{}
	t.Machines = []MachineBinding{}
	t.MachineGrants = []MachineGrant{}
	t.MachineRequests = []MachineAdmission{}
	t.TerminalSessionGrants = []TerminalSessionGrant{}
	return t
}

func save(ctx context.Context, tx *db.Tx, account, op string, digest []byte, out any) error {
	// Store a bounded receipt; retries read current authorized membership/grants.
	if t, ok := out.(Team); ok {
		out = receipt(t)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if len(raw) > MaximumReceiptBytes {
		return fmt.Errorf("%w: %d of %d bytes", ErrReceiptTooLarge, len(raw), MaximumReceiptBytes)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO team_operations(account_id,operation_id,request_digest,result,created_at) VALUES($1,$2,$3,$4,clock_timestamp())`, account, op, digest, raw); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM team_operations WHERE account_id=$1 AND operation_id IN(SELECT operation_id FROM team_operations WHERE account_id=$1 ORDER BY created_at DESC,operation_id DESC OFFSET $2)`, account, MaximumOperationReceipts); err != nil {
		return err
	}
	team := ""
	switch v := out.(type) {
	case Team:
		team = v.TeamID
	case Invitation:
		team = v.TeamID
	}
	if team != "" {
		return pruneInvitationsTx(ctx, tx, team)
	}
	return nil
}
func advance(ctx context.Context, tx *db.Tx, team string) error {
	_, err := tx.Exec(ctx, `UPDATE teams SET generation=generation+1 WHERE team_id=$1`, team)
	return err
}
func check(t Team, account string, expected uint64) (Member, error) {
	m, ok := member(t, account)
	if t.Deleted || !ok {
		return m, ErrForbidden
	}
	if expected != t.Generation || expected == 0 || expected >= MaximumCounter {
		return m, ErrConflict
	}
	return m, nil
}

// Get and List read one snapshot without the server-wide team lock: a read decides no write, and holding the lock
// made every team change and workspace-scoped request on the server wait for the read.
func (s *Service) Get(ctx context.Context, account, team string) (Team, error) {
	var out Team
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		out, err = readSummaryTx(ctx, tx, team, account)
		if err != nil {
			return err
		}
		if out.MyRole, err = viewerRoleTx(ctx, tx, team, account); err != nil {
			return err
		}
		if out.MyRole == "" || out.Deleted {
			return ErrForbidden
		}
		return nil
	})
	if err != nil || !out.SSORequired && db.Credential(ctx) == "" {
		return out, err
	}
	// The SSO check records a bypass when it allows one, so it writes in its own transaction.
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return SSOGuardTx(ctx, tx, team, account) })
	return out, err
}
func (s *Service) List(ctx context.Context, account string) ([]Team, error) {
	out := []Team{}
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = out[:0] // a replay starts over (InReadOnlySnapshot)
		rows, err := tx.Query(ctx, `SELECT t.team_id,CASE WHEN t.owner_account=m.account_id THEN 'owner' ELSE m.role END FROM teams t JOIN team_members m USING(team_id) WHERE m.account_id=$1 AND m.active AND t.deleted_at IS NULL ORDER BY t.team_id LIMIT $2`, account, MaximumTeamsPerAccount()+1)
		if err != nil {
			return err
		}
		ids, roles := []string{}, map[string]string{}
		for rows.Next() {
			var id, role string
			if err = rows.Scan(&id, &role); err != nil {
				rows.Close()
				return err
			}
			ids, roles[id] = append(ids, id), role
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(ids) > MaximumTeamsPerAccount() {
			return &LimitError{Kind: "team", Used: len(ids), Limit: MaximumTeamsPerAccount()}
		}
		for _, id := range ids {
			t, err := readSummaryTx(ctx, tx, id, account)
			if err != nil {
				return err
			}
			t.MyRole = roles[id]
			if t.SSORequired {
				var ok bool
				if err = tx.QueryRow(ctx, `SELECT team_member_sso_ok($1,$2)`, id, account).Scan(&ok); err != nil {
					return err
				}
				t.SSOSignedIn = &ok
				if !ok {
					// Without a recent SSO sign-in the team shows only that it needs one.
					t = Team{TeamID: t.TeamID, MyRole: t.MyRole, Name: t.Name, DisplayName: t.DisplayName, Generation: t.Generation, SSORequired: true, SSOSignedIn: &ok,
						Members: []Member{}, Grants: []Grant{}, Machines: []MachineBinding{}, MachineGrants: []MachineGrant{}, MachineRequests: []MachineAdmission{}, TerminalSessionGrants: []TerminalSessionGrant{}}
				}
			}
			out = append(out, t)
		}
		return nil
	})
	return out, err
}

func pruneInvitationsTx(ctx context.Context, tx *db.Tx, team string) error {
	_, err := tx.Exec(ctx, `DELETE FROM team_invitations WHERE team_id=$1 AND invitation_id IN(SELECT invitation_id FROM team_invitations WHERE team_id=$1 AND (accepted_at IS NOT NULL OR cancelled_at IS NOT NULL) ORDER BY COALESCE(accepted_at,cancelled_at) DESC,invitation_id DESC OFFSET $2)`, team, MaximumInvitationHistory)
	return err
}

// directoryRoleSQL: a mapped group gives the member m their role, one of the directory or one named at their last sign-in.
const directoryRoleSQL = `(EXISTS(SELECT 1 FROM team_scim_members g JOIN team_directory_group_roles r ON r.team_id=g.team_id AND r.group_id=g.group_id WHERE g.team_id=m.team_id AND g.user_id=m.directory_user_id)
 OR m.directory_user_id IS NOT DISTINCT FROM 'grp:'||m.account_id AND EXISTS(SELECT 1 FROM team_company_identities i JOIN team_directory_group_roles r ON r.team_id=i.team_id AND r.group_id=ANY(i.groups) WHERE i.team_id=m.team_id AND i.account_id=m.account_id))`

// readMembersAndGrantsTx reads every member row, or only accounts' when accounts is not nil.
func readMembersAndGrantsTx(ctx context.Context, tx *db.Tx, id string, accounts []string, out *Team) error {
	query, args := `SELECT m.account_id,m.membership_generation,CASE WHEN m.account_id=$2 THEN 'owner' ELSE m.role END,m.active,u.primary_email,u.display_name,m.joined_at,m.directory_user_id IS NOT NULL,`+directoryRoleSQL+`,m.sso_exempt FROM team_members m JOIN users u ON u.id=m.account_id WHERE m.team_id=$1`, []any{id, out.OwnerAccount}
	if accounts != nil {
		query, args = query+` AND m.account_id=ANY($3::text[])`, append(args, accounts)
	}
	rows, err := tx.Query(ctx, query+` ORDER BY m.account_id`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var m Member
		if err = rows.Scan(&m.AccountID, &m.MembershipGeneration, &m.Role, &m.Active, &m.Email, &m.DisplayName, &m.JoinedAt, &m.DirectoryManaged, &m.DirectoryRole, &m.SSOExempt); err != nil {
			rows.Close()
			return err
		}
		out.Members = append(out.Members, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	// The team ENV's and inspect/replay grants are the policy's (policyGrants), so grantRowFilter leaves
	// them out of the rows.
	rows, err = tx.Query(ctx, `SELECT account_id,resource_kind,resource_id,permission,generation,active FROM team_resource_grants WHERE team_id=$1 AND `+grantRowFilter+` ORDER BY resource_kind,resource_id,account_id`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var g Grant
		if err = rows.Scan(&g.AccountID, &g.ResourceKind, &g.ResourceID, &g.Permission, &g.Generation, &g.Active); err != nil {
			return err
		}
		out.Grants = append(out.Grants, g)
	}
	return rows.Err()
}

// viewerRoleTx is the account's role in a team, or "" when it is not a current member.
func viewerRoleTx(ctx context.Context, tx *db.Tx, team, account string) (string, error) {
	var role string
	err := tx.QueryRow(ctx, `SELECT CASE WHEN t.owner_account=m.account_id THEN 'owner' ELSE m.role END FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.account_id=$2 AND m.active WHERE t.team_id=$1`, team, account).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return role, err
}
