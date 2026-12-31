package teamidentity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Sync is one worker tick: read new WorkOS events and mark their teams dirty, reconcile a bounded
// number of dirty teams against WorkOS, and process JIT sign-ins. Events only say which team
// changed; the reconcile reads the organization's whole current state, so missed, repeated or
// reordered events cannot leave a team wrong. A daily full reconcile catches anything else.
func (s *Service) Sync(ctx context.Context) error {
	if s.workos == nil {
		return nil
	}
	// One server process at a time; the lock is released at the end of the tick. When its connection fails
	// PostgreSQL drops the lock, so the tick stops rather than run beside another process's tick.
	acquired, lost, release, err := s.lockTick(ctx)
	if err != nil || !acquired {
		return err
	}
	defer release()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() {
		defer safego.Report()
		select {
		case <-lost:
			stop(errSyncLockLost)
		case <-ctx.Done():
		}
	}()
	err = s.syncTick(ctx)
	if cause := context.Cause(ctx); errors.Is(cause, errSyncLockLost) {
		return errors.Join(err, cause)
	}
	return err
}

// syncTick is the work of one tick, run under the session lock.
func (s *Service) syncTick(ctx context.Context) error {
	errs := []error{s.readEvents(ctx)}
	if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.team_identity_state s SET dirty=true FROM paperboat.teams t WHERE t.team_id=s.team_id AND t.workos_organization_id IS NOT NULL AND (s.synced_at IS NULL OR s.synced_at < now()-interval '1 day') AND NOT s.dirty`); err != nil {
		errs = append(errs, err)
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT s.team_id FROM paperboat.team_identity_state s JOIN paperboat.teams t USING(team_id) WHERE s.dirty AND t.workos_organization_id IS NOT NULL AND t.deleted_at IS NULL AND (s.retry_after IS NULL OR s.retry_after <= now()) ORDER BY s.retry_after NULLS FIRST, s.synced_at NULLS FIRST LIMIT 5`)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	var dirty []string
	for rows.Next() {
		var team string
		if err := rows.Scan(&team); err == nil {
			dirty = append(dirty, team)
		}
	}
	rows.Close()
	for _, team := range dirty {
		if err := s.Reconcile(ctx, team); err != nil {
			errs = append(errs, fmt.Errorf("reconcile team %s: %w", team, err))
		}
	}
	errs = append(errs, s.processJIT(ctx), s.deleteOrganizations(ctx))
	return errors.Join(errs...)
}

// syncRetryBackoff is how long a team whose WorkOS read failed waits before the next attempt: failing teams
// never hold the batch of five that healthy dirty teams need.
const syncRetryBackoff = time.Minute

// syncLockCheck is how often the sync pings the connection that holds its session lock.
const syncLockCheck = 5 * time.Second

var errSyncLockLost = errors.New("team identity sync lost its database connection and stopped; the next tick retries")

// lockTick takes the session lock that makes one server process run the sync at a time. The lock lives on one
// direct connection, which a heartbeat pings every syncLockCheck: a failed ping means PostgreSQL has dropped the
// lock, so lost closes. release ends the heartbeat and unlocks, and a connection that cannot unlock is closed.
func (s *Service) lockTick(ctx context.Context) (acquired bool, lost <-chan struct{}, release func(), err error) {
	conn, err := s.db.Direct().Acquire(ctx)
	if err != nil {
		return false, nil, nil, err
	}
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(160236)`).Scan(&acquired); err != nil || !acquired {
		conn.Release()
		return false, nil, nil, err
	}
	lostCh, stop, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(stopped)
		ticker := time.NewTicker(syncLockCheck)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			pingCtx, cancel := context.WithTimeout(context.Background(), syncLockCheck)
			pingErr := conn.Ping(pingCtx)
			cancel()
			if pingErr != nil {
				close(lostCh)
				return
			}
		}
	}()
	release = func() {
		close(stop)
		<-stopped
		unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(160236)`); err != nil {
			// A connection that failed to unlock must not go back to the pool with the lock.
			_ = conn.Conn().Close(unlockCtx)
		}
		conn.Release()
	}
	return true, lostCh, release, nil
}

// deleteOrganizations removes the WorkOS organization of deleted teams, so their SSO connection
// and directory stop and WorkOS stops billing for them.
func (s *Service) deleteOrganizations(ctx context.Context) error {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT team_id,workos_organization_id FROM paperboat.teams WHERE deleted_at IS NOT NULL AND workos_organization_id IS NOT NULL LIMIT 10`)
	if err != nil {
		return err
	}
	type org struct{ team, id string }
	var orgs []org
	for rows.Next() {
		var o org
		if err := rows.Scan(&o.team, &o.id); err == nil {
			orgs = append(orgs, o)
		}
	}
	rows.Close()
	var errs []error
	for _, o := range orgs {
		if err := s.workos.DeleteOrganization(ctx, o.id); err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.teams SET workos_organization_id=NULL,sso_required=false WHERE team_id=$1`, o.team); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) readEvents(ctx context.Context) error {
	var after string
	_ = s.db.SQL().QueryRowContext(ctx, `SELECT after_event FROM paperboat.workos_event_cursor WHERE singleton`).Scan(&after)
	for range 10 {
		events, next, err := s.workos.Events(ctx, after, 100)
		if err != nil {
			return err
		}
		// One statement per page: events only name teams, so the page marks them dirty together.
		var orgs, dirs []string
		for _, e := range events {
			orgs, dirs = append(orgs, e.OrganizationID), append(dirs, e.DirectoryID)
		}
		if len(events) > 0 {
			if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.team_identity_state s SET dirty=true FROM paperboat.teams t
 WHERE t.team_id=s.team_id AND NOT s.dirty AND (t.workos_organization_id = ANY($1::text[]) OR s.directory->>'id' = ANY($2::text[]))`, orgs, dirs); err != nil {
				return err
			}
		}
		if next != "" && next != after {
			if _, err := s.db.SQL().ExecContext(ctx, `INSERT INTO paperboat.workos_event_cursor(singleton,after_event) VALUES(true,$1) ON CONFLICT(singleton) DO UPDATE SET after_event=EXCLUDED.after_event,updated_at=now()`, next); err != nil {
				return err
			}
			after = next
		}
		if len(events) < 100 {
			return nil
		}
	}
	return nil
}

// Reconcile reads one team's organization from WorkOS and applies it: domains, connections,
// directory state and, when a directory is connected, its members.
func (s *Service) Reconcile(ctx context.Context, team string) error {
	var org string
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT coalesce(workos_organization_id,'') FROM paperboat.teams WHERE team_id=$1 AND deleted_at IS NULL`, team).Scan(&org); err != nil || org == "" {
		return err
	}
	state, err := s.workos.Organization(ctx, org)
	if err != nil {
		s.syncFailed(ctx, team, err)
		return err
	}
	plan, err := s.planDirectory(ctx, team, state)
	if err == nil && plan.newMembers > 0 && s.seats != nil {
		// Seats are bought before members are added, as the owner (who set up directory sync).
		err = s.seats.EnsureSeats(ctx, plan.owner, team, plan.seatsUsed+plan.newMembers, fmt.Sprintf("dsync-seats-%s-%d", team, plan.seatsUsed+plan.newMembers))
	}
	if err != nil {
		s.syncFailed(ctx, team, err)
		return err
	}
	var departed []departure
	var syncedAt time.Time
	if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) (err error) {
		if err = teams.LockFor(ctx, tx, team); err != nil {
			return err
		}
		if err = s.samlNoticeTx(ctx, tx, team, state.Connections); err != nil {
			return err
		}
		if err = writeState(ctx, tx, team, state); err != nil {
			return err
		}
		if departed, err = s.applyDirectoryTx(ctx, tx, team, state); err != nil || len(departed) == 0 {
			return err
		}
		// The team stays due until a sync finds nobody left to remove.
		return tx.QueryRow(ctx, `UPDATE team_identity_state SET dirty=true WHERE team_id=$1 RETURNING synced_at`, team).Scan(&syncedAt)
	}); err != nil {
		return err
	}
	var errs []error
	for _, d := range departed {
		if err := s.removeDeparted(ctx, team, d, syncedAt); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", d.account, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(errs...)
}

// departure is a member whose directory user is gone from the directory.
type departure struct{ account, directoryUser string }

// removeDeparted removes one person in a transaction of their own: a removal locks what the person's machines keep
// writing, so removing a whole department at once would lose to one of them on every try. A newer sync decides itself.
func (s *Service) removeDeparted(ctx context.Context, team string, d departure, syncedAt time.Time) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, team); err != nil {
			return err
		}
		var due bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_members m JOIN team_identity_state s ON s.team_id=m.team_id
 WHERE m.team_id=$1 AND m.account_id=$2 AND m.active AND m.directory_user_id=$3 AND s.synced_at=$4)`, team, d.account, d.directoryUser, syncedAt).Scan(&due); err != nil || !due {
			return err
		}
		if err := teams.DeprovisionMemberTx(ctx, tx, team, d.account); err != nil {
			return err
		}
		// Who is out of the directory starts afresh when it lists them again.
		if _, err := tx.Exec(ctx, `UPDATE team_members SET directory_user_id=NULL WHERE team_id=$1 AND account_id=$2 AND NOT active`, team, d.account); err != nil {
			return err
		}
		return teams.AdvanceTx(ctx, tx, team)
	})
}

func (s *Service) syncFailed(ctx context.Context, team string, cause error) {
	message := "Could not read SSO and directory state from WorkOS; retrying."
	if errors.Is(cause, ErrDirectoryTooLarge) {
		message = ErrDirectoryTooLarge.Error()
	}
	_, _ = s.db.SQL().ExecContext(context.WithoutCancel(ctx), `UPDATE paperboat.team_identity_state SET sync_error=$2, retry_after=now()+make_interval(secs => $3) WHERE team_id=$1`, team, message, syncRetryBackoff.Seconds())
}

func writeState(ctx context.Context, tx *db.Tx, team string, state OrganizationState) error {
	domains, _ := json.Marshal(nonNil(state.Domains))
	connections, _ := json.Marshal(nonNil(state.Connections))
	groups, _ := json.Marshal(nonNil(state.Groups))
	var directory []byte
	if state.Directory != nil {
		directory, _ = json.Marshal(state.Directory)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_identity_state(team_id,domains,connections,directory,directory_groups,directory_users,synced_at,sync_error,dirty)
 VALUES($1,$2,$3,$4,$5,$6,now(),NULL,false) ON CONFLICT(team_id) DO UPDATE SET domains=EXCLUDED.domains,connections=EXCLUDED.connections,
 directory=EXCLUDED.directory,directory_groups=EXCLUDED.directory_groups,directory_users=EXCLUDED.directory_users,synced_at=now(),sync_error=NULL,retry_after=NULL,dirty=false`,
		team, domains, connections, directory, groups, len(state.Users)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM team_sso_domains WHERE team_id=$1 AND source='workos'`, team); err != nil {
		return err
	}
	for _, d := range state.Domains {
		if d.State != "verified" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO team_sso_domains(domain,team_id) VALUES(lower($1),$2) ON CONFLICT(domain) DO NOTHING`, d.Domain, team); err != nil {
			return err
		}
	}
	return nil
}

func nonNil[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

// directoryPlan is the provisioning a reconcile will apply, computed before buying seats.
type directoryPlan struct {
	owner                 string
	seatsUsed, newMembers int
}

// desired maps each directory user that should be a member to its role (PLAN F19-05).
func desired(state OrganizationState, roles map[string]string, mappedOnly bool) map[string]DirectoryUser {
	precedence := map[string]int{"admin": 4, "billing": 3, "auditor": 2, "member": 1}
	out := map[string]DirectoryUser{}
	for _, u := range state.Users {
		if !u.Active || u.Email == "" || !strings.Contains(u.Email, "@") {
			continue
		}
		role, mapped := "member", false
		for _, g := range u.Groups {
			if r, ok := roles[g]; ok {
				mapped = true
				if precedence[r] > precedence[role] {
					role = r
				}
			}
		}
		if mappedOnly && !mapped {
			continue
		}
		u.Groups = []string{role}
		out[u.ID] = u
	}
	return out
}

// directoryOutSQL: the person (person.id in the directory) left the team or declined its invitation, so the sync adds
// and invites them no more. The team can still invite them by hand; leaving the directory forgets it (applyDirectoryTx).
const directoryOutSQL = `(EXISTS(SELECT 1 FROM paperboat.team_members m WHERE m.team_id=$1 AND NOT m.active AND m.directory_user_id=person.id)
 OR EXISTS(SELECT 1 FROM paperboat.team_invitations i WHERE i.team_id=$1 AND i.directory_user_id=person.id AND i.recipient_account IS NOT NULL AND i.cancelled_at IS NOT NULL AND i.accepted_at IS NULL))`

// planDirectory counts the members a reconcile will add, so their seats can be bought first.
func (s *Service) planDirectory(ctx context.Context, team string, state OrganizationState) (directoryPlan, error) {
	var plan directoryPlan
	if state.Directory == nil {
		return plan, nil
	}
	var mappedOnly bool
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT owner_account,directory_mapped_only FROM paperboat.teams WHERE team_id=$1`, team).Scan(&plan.owner, &mappedOnly); err != nil {
		return plan, err
	}
	roles, err := s.readGroupRoles(ctx, team)
	if err != nil {
		return plan, err
	}
	want := desired(state, roles, mappedOnly)
	ids, emails := make([]string, 0, len(want)), make([]string, 0, len(want))
	for _, u := range want {
		ids, emails = append(ids, u.ID), append(emails, u.Email)
	}
	err = s.db.SQL().QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND active) +
 (SELECT count(*) FROM paperboat.team_invitations WHERE team_id=$1 AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at>now()),
 (SELECT count(*) FROM unnest($2::text[],$3::text[]) AS person(id,email) WHERE NOT EXISTS(
   SELECT 1 FROM paperboat.team_members m JOIN paperboat.users u ON u.id=m.account_id WHERE m.team_id=$1 AND m.active AND u.primary_email=person.email)
  AND NOT EXISTS(SELECT 1 FROM paperboat.team_invitations i WHERE i.team_id=$1 AND i.recipient_email=person.email AND i.accepted_at IS NULL AND i.cancelled_at IS NULL)
  AND NOT `+directoryOutSQL+`)`,
		team, ids, emails).Scan(&plan.seatsUsed, &plan.newMembers)
	return plan, err
}

func (s *Service) readGroupRoles(ctx context.Context, team string) (map[string]string, error) {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT group_id,role FROM paperboat.team_directory_group_roles WHERE team_id=$1`, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roles := map[string]string{}
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			return nil, err
		}
		roles[id] = role
	}
	return roles, rows.Err()
}

// applyDirectoryTx makes the team's directory-managed members equal to the directory. It adds people by itself only
// where the team proved the email's domain is its own; anyone else gets an invitation to accept. It returns the members
// who are gone from the directory, for removeDeparted.
func (s *Service) applyDirectoryTx(ctx context.Context, tx *db.Tx, team string, state OrganizationState) ([]departure, error) {
	if state.Directory == nil {
		return nil, teams.UnlinkDirectoryTx(ctx, tx, team)
	}
	var owner string
	var mappedOnly bool
	if err := tx.QueryRow(ctx, `SELECT owner_account,directory_mapped_only FROM teams WHERE team_id=$1`, team).Scan(&owner, &mappedOnly); err != nil {
		return nil, err
	}
	roles := map[string]string{}
	rows, err := tx.Query(ctx, `SELECT group_id,role FROM team_directory_group_roles WHERE team_id=$1`, team)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			rows.Close()
			return nil, err
		}
		roles[id] = role
	}
	rows.Close()
	want := desired(state, roles, mappedOnly)
	changed := false
	ids := make([]string, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		u := want[id]
		var account string
		var member, verified, out bool
		err := tx.QueryRow(ctx, `SELECT person.account,EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=$1 AND m.account_id=person.account AND m.active),
 EXISTS(SELECT 1 FROM team_sso_domains d WHERE d.team_id=$1 AND d.domain=split_part($3,'@',2)),`+directoryOutSQL+`
 FROM (SELECT $2::text AS id,coalesce((SELECT m.account_id FROM team_members m WHERE m.team_id=$1 AND m.active AND m.directory_user_id=$2),
 (SELECT u.id FROM users u WHERE u.primary_email=$3 AND u.status='active' AND u.email_verified ORDER BY u.created_at LIMIT 1),'') AS account) person`, team, u.ID, u.Email).Scan(&account, &member, &verified, &out)
		if err != nil {
			return nil, err
		}
		if !member && out {
			continue
		}
		if !member && (account == "" || !verified) {
			held, err := teams.HoldDirectoryInvitationTx(ctx, tx, team, u.Email, u.Groups[0], u.ID, s.invitationLifetime)
			if err != nil {
				return nil, err
			}
			changed = changed || held
			continue
		}
		did, err := teams.ProvisionMemberTx(ctx, tx, team, account, u.Groups[0], u.ID, "")
		if err != nil {
			return nil, err
		}
		if did { // an invitation held until now is settled by the membership
			if _, err := tx.Exec(ctx, `UPDATE team_invitations SET recipient_account=$3,accepted_at=now() WHERE team_id=$1 AND directory_user_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, team, u.ID, account); err != nil {
				return nil, err
			}
		}
		changed = changed || did
	}
	if err = teams.CancelDirectoryInvitationsTx(ctx, tx, team, ids); err != nil {
		return nil, err
	}
	gone, err := tx.Query(ctx, `SELECT account_id,directory_user_id FROM team_members WHERE team_id=$1 AND active AND directory_user_id IS NOT NULL AND NOT (directory_user_id = ANY($2)) ORDER BY account_id`, team, ids)
	if err != nil {
		return nil, err
	}
	var departed []departure
	ownerGone := false
	for gone.Next() {
		var d departure
		if err := gone.Scan(&d.account, &d.directoryUser); err != nil {
			gone.Close()
			return nil, err
		}
		if d.account == owner {
			ownerGone = true
			continue
		}
		departed = append(departed, d)
	}
	gone.Close()
	if err := gone.Err(); err != nil {
		return nil, err
	}
	if ownerGone { // kept and audited
		if err := teams.DeprovisionMemberTx(ctx, tx, team, owner); err != nil {
			return nil, err
		}
		changed = true
	}
	// Who is out of the directory starts afresh when it lists them again.
	if _, err := tx.Exec(ctx, `UPDATE team_members SET directory_user_id=NULL WHERE team_id=$1 AND NOT active AND directory_user_id IS NOT NULL AND NOT (directory_user_id = ANY($2))`, team, ids); err != nil {
		return nil, err
	}
	if changed {
		return departed, teams.AdvanceTx(ctx, tx, team)
	}
	return departed, nil
}

type joinRequest struct{ team, account, owner string }

// processJIT adds people who signed in through a team's SSO (JIT on, verified domain) as members.
func (s *Service) processJIT(ctx context.Context) error {
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT j.team_id,j.account_id,t.owner_account FROM paperboat.team_jit_requests j JOIN paperboat.teams t USING(team_id) ORDER BY j.created_at LIMIT 20`)
	if err != nil {
		return err
	}
	var requests []joinRequest
	for rows.Next() {
		var r joinRequest
		if err := rows.Scan(&r.team, &r.account, &r.owner); err == nil {
			requests = append(requests, r)
		}
	}
	rows.Close()
	var errs []error
	for _, r := range requests {
		errs = append(errs, s.join(ctx, r))
	}
	return errors.Join(errs...)
}

// join buys the seat and makes the person a member.
func (s *Service) join(ctx context.Context, r joinRequest) error {
	var used int
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM paperboat.team_members WHERE team_id=$1 AND active)+(SELECT count(*) FROM paperboat.team_invitations WHERE team_id=$1 AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at>now())`, r.team).Scan(&used); err != nil {
		return err
	}
	if s.seats != nil {
		if err := s.seats.EnsureSeats(ctx, r.owner, r.team, used+1, "jit-seat-"+r.team+"-"+r.account); err != nil {
			return fmt.Errorf("JIT seat for team %s: %w", r.team, err)
		}
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, r.team); err != nil {
			return err
		}
		if _, err := teams.ProvisionMemberTx(ctx, tx, r.team, r.account, "member", "", r.account); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, r.team, r.account); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM team_jit_requests WHERE team_id=$1 AND account_id=$2`, r.team, r.account); err != nil {
			return err
		}
		return teams.AdvanceTx(ctx, tx, r.team)
	})
}
