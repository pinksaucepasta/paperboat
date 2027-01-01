package teamidentity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Sync is one worker tick: apply what providers sent over SCIM, read new WorkOS events and reconcile the SAML state of the
// teams they name, and process JIT sign-ins. Events only say which team changed; the reconcile reads the organization's whole
// current state, so missed, repeated or reordered events cannot leave a team wrong. A daily full reconcile catches the rest.
func (s *Service) Sync(ctx context.Context) error {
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
	errs := []error{s.syncSCIM(ctx), s.tellOfMany(ctx), s.syncGroups(ctx), s.processJIT(ctx)}
	if s.workos == nil {
		return errors.Join(errs...)
	}
	errs = append(errs, s.readEvents(ctx))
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
	errs = append(errs, s.deleteOrganizations(ctx))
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
// stops and WorkOS stops billing for them.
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
		var orgs []string
		for _, e := range events {
			orgs = append(orgs, e.OrganizationID)
		}
		if len(events) > 0 {
			if _, err := s.db.SQL().ExecContext(ctx, `UPDATE paperboat.team_identity_state s SET dirty=true FROM paperboat.teams t
 WHERE t.team_id=s.team_id AND NOT s.dirty AND t.workos_organization_id = ANY($1::text[])`, orgs); err != nil {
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

// Reconcile reads one team's organization from WorkOS and keeps its domains and connections.
func (s *Service) Reconcile(ctx context.Context, team string) error {
	var org string
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT coalesce(workos_organization_id,'') FROM paperboat.teams WHERE team_id=$1 AND deleted_at IS NULL`, team).Scan(&org); err != nil || org == "" {
		return err
	}
	state, err := s.workos.Organization(ctx, org)
	if err != nil {
		_, _ = s.db.SQL().ExecContext(context.WithoutCancel(ctx), `UPDATE paperboat.team_identity_state SET sync_error=$2, retry_after=now()+make_interval(secs => $3) WHERE team_id=$1`, team, "Could not read SSO state from WorkOS; retrying.", syncRetryBackoff.Seconds())
		return err
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, team); err != nil {
			return err
		}
		if err := s.samlNoticeTx(ctx, tx, team, state.Connections); err != nil {
			return err
		}
		return writeState(ctx, tx, team, state)
	})
}

func writeState(ctx context.Context, tx *db.Tx, team string, state OrganizationState) error {
	domains, _ := json.Marshal(nonNil(state.Domains))
	connections, _ := json.Marshal(nonNil(state.Connections))
	// Whoever waits because of a SAML connection that is gone now, also when another one took its place, is no longer let in by it.
	if _, err := tx.Exec(ctx, `DELETE FROM team_jit_requests WHERE team_id=$1 AND NOT EXISTS(SELECT 1 FROM team_oidc_providers WHERE team_id=$1 AND live)
 AND EXISTS(SELECT 1 FROM team_identity_state s, jsonb_array_elements(s.connections) c WHERE s.team_id=$1 AND c->>'state'='active'
  AND NOT $2::jsonb @> jsonb_build_array(jsonb_build_object('id',c->>'id','state','active')))`, team, connections); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO team_identity_state(team_id,domains,connections,synced_at,sync_error,dirty)
 VALUES($1,$2,$3,now(),NULL,false) ON CONFLICT(team_id) DO UPDATE SET domains=EXCLUDED.domains,connections=EXCLUDED.connections,
 synced_at=now(),sync_error=NULL,retry_after=NULL,dirty=false`, team, domains, connections); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM team_sso_domains WHERE team_id=$1 AND source='workos'`, team); err != nil {
		return err
	}
	// Without a company sign-in, nobody who waits is let in by it.
	if _, err := tx.Exec(ctx, `DELETE FROM team_jit_requests WHERE team_id=$1 AND NOT $2::jsonb @> '[{"state":"active"}]'
 AND NOT EXISTS(SELECT 1 FROM team_oidc_providers WHERE team_id=$1 AND live)`, team, connections); err != nil {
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

type joinRequest struct{ team, account, owner string }

// signInCountsSQL is whether the sign-in of the request j still counts in its team t; $1 is the preset length.
const signInCountsSQL = `j.signed_in_at>now()-make_interval(secs=>coalesce(t.sso_session_seconds,$1))`

func (s *Service) ssoDefaultSeconds() int { return int(s.cfg.SSOSessionDefault.Seconds()) }

// requestedTx refuses a join whose sign-in has run out, or whose request ended meanwhile.
func (s *Service) requestedTx(ctx context.Context, tx *db.Tx, r joinRequest) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_jit_requests j JOIN teams t USING(team_id) WHERE j.team_id=$2 AND j.account_id=$3 AND `+signInCountsSQL+`)`, s.ssoDefaultSeconds(), r.team, r.account).Scan(&ok)
	if err == nil && !ok {
		err = ErrNoAccess
	}
	return err
}

// processJIT adds people who signed in through a team's SSO (JIT on, verified domain) as members. The teams take turns, and one
// whose seats cannot be bought waits, so that it keeps nobody out elsewhere.
func (s *Service) processJIT(ctx context.Context) error {
	if _, err := s.db.Pool().Exec(ctx, `DELETE FROM paperboat.team_jit_requests j USING paperboat.teams t WHERE t.team_id=j.team_id AND NOT `+signInCountsSQL, s.ssoDefaultSeconds()); err != nil {
		return err
	}
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT j.team_id,j.account_id,t.owner_account FROM paperboat.team_jit_requests j JOIN paperboat.teams t USING(team_id)
	 WHERE t.deleted_at IS NULL AND (j.retry_after IS NULL OR j.retry_after<=now()) ORDER BY row_number() OVER (PARTITION BY j.team_id ORDER BY j.created_at),j.created_at LIMIT 20`)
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
	waits := map[string]bool{}
	for _, r := range requests {
		if waits[r.team] {
			continue
		}
		err := s.join(ctx, r)
		if err == nil || errors.Is(err, ErrAccessOff) || errors.Is(err, ErrNoAccess) {
			continue
		}
		waits[r.team] = true
		_, waitErr := s.db.Pool().Exec(context.WithoutCancel(ctx), `UPDATE paperboat.team_jit_requests SET retry_after=now()+make_interval(secs=>$2) WHERE team_id=$1`, r.team, syncRetryBackoff.Seconds())
		errs = append(errs, err, waitErr)
	}
	return errors.Join(errs...)
}

// join buys the seat and makes the person a member. Whoever may not join (any more) is told so, and nothing is bought.
func (s *Service) join(ctx context.Context, r joinRequest) (err error) {
	for range 3 { // two people at once are after the same seat
		if err = s.joinOnce(ctx, r); !errors.Is(err, teams.ErrSeatRequired) {
			break
		}
	}
	if errors.Is(err, ErrAccessOff) || errors.Is(err, ErrNoAccess) {
		_, dropped := s.db.Pool().Exec(ctx, `DELETE FROM paperboat.team_jit_requests WHERE team_id=$1 AND account_id=$2`, r.team, r.account)
		err = errors.Join(err, dropped)
	}
	return err
}

func (s *Service) joinOnce(ctx context.Context, r joinRequest) error {
	var used int
	var member bool
	if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_members WHERE team_id=$1 AND account_id=$2 AND active)`, r.team, r.account).Scan(&member)
		if err != nil || member {
			return err
		}
		if err = s.requestedTx(ctx, tx, r); err != nil {
			return err
		}
		if _, err = joinsAsTx(ctx, tx, r.team, r.account); err != nil {
			return err
		}
		used, err = teams.SeatUsageTx(ctx, tx, r.team)
		return err
	}); err != nil {
		return err
	}
	if s.seats != nil && !member {
		if err := s.seats.EnsureSeats(ctx, r.owner, r.team, used+1); err != nil {
			return fmt.Errorf("JIT seat for team %s: %w", r.team, err)
		}
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, r.team); err != nil {
			return err
		}
		if !member {
			if err := s.requestedTx(ctx, tx, r); err != nil {
				return err
			}
			if err := admitByGroupTx(ctx, tx, r.team, r.account); err != nil {
				return err
			}
			if s.seats != nil {
				if err := teams.SeatsCoverTx(ctx, tx, r.team); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE team_members m SET sso_verified_at=greatest(m.sso_verified_at,j.signed_in_at),
 sso_session=CASE WHEN m.sso_verified_at>j.signed_in_at THEN m.sso_session ELSE j.sso_session END FROM team_jit_requests j
 WHERE j.team_id=m.team_id AND j.account_id=m.account_id AND m.team_id=$1 AND m.account_id=$2`, r.team, r.account); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM team_jit_requests WHERE team_id=$1 AND account_id=$2`, r.team, r.account); err != nil {
			return err
		}
		if err := s.groupsChangedTx(ctx, tx, r.team); err != nil {
			return err
		}
		return teams.AdvanceTx(ctx, tx, r.team)
	})
}
