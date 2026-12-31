package teamidentity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// Google Workspace sends nobody anything over SCIM, so its people and groups are read here every googleEvery. What was read
// goes into the tables of SCIM and from there on everything is the same: the mapping, joining and leaving (scim_sync.go).
// Only a whole read counts: one that failed, or that names nobody, changes nothing.

const (
	SourceGoogle = "google"
	googleEvery  = 15 * time.Minute
	// googleReads is how many teams one tick reads at once, each for at most googleTime.
	googleReads, googleTime = 8, 3 * time.Minute
)

var (
	ErrGoogleOn     = errors.New("people come from Google; turn that off first")
	ErrSCIMOn       = errors.New("people come over SCIM; turn that off first")
	errGoogleHeld   = errors.New("the read would remove more than half")
	errGoogleOlder  = errors.New("the settings changed during the read")
	googleDomainSQL = `SELECT domain FROM paperboat.team_sso_domains WHERE team_id=$1 AND source='dns' ORDER BY 1`
)

// GoogleStatus is the reading of a Google Workspace.
type GoogleStatus struct {
	ClientEmail string     `json:"client_email"`
	ReadAt      *time.Time `json:"read_at"`
	// Held is how many people the last read would remove from the team, when it waits for an admin's yes.
	Held int `json:"held"`
}

// ConfigureGoogle says where Google is; without it teams cannot read a Google Workspace.
func (s *Service) ConfigureGoogle(g Google) { s.google = &g }

func (s *Service) googleDomains(ctx context.Context, team string) ([]string, error) {
	rows, err := s.db.Pool().Query(ctx, googleDomainSQL, team)
	if err != nil {
		return nil, err
	}
	domains, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err == nil && len(domains) == 0 {
		err = ErrDomainMissing
	}
	return domains, err
}

// SaveGoogle takes the key file of the team's service account once Google answered with it, and turns the reading on.
func (s *Service) SaveGoogle(ctx context.Context, account, team, file string) (Status, error) {
	if s.google == nil || s.company == nil {
		return Status{}, ErrNotConfigured
	}
	// Who may not change the team makes this server ask nobody.
	if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return s.mayGoogleTx(ctx, tx, account, team) }); err != nil {
		return Status{}, err
	}
	key, err := readGoogleKey(file)
	if err != nil {
		return Status{}, err
	}
	domains, err := s.googleDomains(ctx, team)
	if err != nil {
		return Status{}, err
	}
	asking, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err = s.google.session(asking, key).try(asking, domains[0]); err != nil {
		var refused *GoogleRefused
		if !errors.As(err, &refused) {
			slog.WarnContext(ctx, "Google did not answer for a new key", "team", team, "error", err)
			err = &GoogleRefused{"it did not answer. Try again in a minute."}
		}
		return Status{}, err
	}
	sealed, err := secrets.Encrypt(s.company.EncryptionKey, file)
	if err != nil {
		return Status{}, err
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := s.mayGoogleTx(ctx, tx, account, team); err != nil {
			return err
		}
		first, err := directoryOnTx(ctx, tx, account, team, "directory.google_on")
		if err != nil {
			return err
		}
		what := "changed: a new Google key was saved"
		if first { // a whole company is there, and the team chooses who comes
			if _, err = tx.Exec(ctx, `UPDATE teams SET directory_mapped_only=true WHERE team_id=$1`, team); err != nil {
				return err
			}
			what = "set up"
		} else if err = teams.AuditDirectoryChangeTx(ctx, tx, account, team, "directory.google_key_changed", nil); err != nil {
			return err
		}
		if err = s.noticeTx(ctx, tx, account, team, noticeDirectory, what); err != nil {
			return err
		}
		if err = s.groupsChangedTx(ctx, tx, team); err != nil { // those named at sign-in count no more
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO team_google_directory(team_id,client_email,key_cipher,saved_by,by_link) VALUES($1,$2,$3,$4,$5)
		 ON CONFLICT(team_id) DO UPDATE SET client_email=EXCLUDED.client_email,key_cipher=EXCLUDED.key_cipher,saved_by=EXCLUDED.saved_by,by_link=EXCLUDED.by_link,saved_at=clock_timestamp(),due_at=now(),read_error=NULL,held=0,confirmed=false`, team, key.Email, sealed, account, setupOf(ctx) != nil)
		return err
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

func (s *Service) mayGoogleTx(ctx context.Context, tx *db.Tx, account, team string) error {
	t, _, err := authorizeTx(ctx, tx, account, team, true)
	if err != nil {
		return err
	}
	if !t.paid {
		return ErrNeedsPlan
	}
	if err = onlyMissingTx(ctx, tx, team, directoryUsedSQL); err != nil {
		return err
	}
	var other bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_scim s WHERE s.team_id=$1 AND NOT EXISTS(SELECT 1 FROM team_google_directory g WHERE g.team_id=s.team_id))`, team).Scan(&other); err == nil && other {
		err = ErrSCIMOn
	}
	if err != nil {
		return err
	}
	return mayFillGroupsTx(ctx, tx, t, team, true)
}

// ReadGoogleNow makes the next tick read. confirm lets that read remove as many people as wait
// for it now, and no more; a yes that was given counts until then.
func (s *Service) ReadGoogleNow(ctx context.Context, account, team string, confirm bool) (Status, error) {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, _, err := authorizeTx(ctx, tx, account, team, true); err != nil {
			return err
		}
		var held int
		err := tx.QueryRow(ctx, `UPDATE team_google_directory SET due_at=now(),confirmed=held>0 AND (confirmed OR $2) WHERE team_id=$1 RETURNING held`, team, confirm).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSCIMOff
		}
		if err == nil && confirm && held > 0 {
			err = teams.AuditDirectoryChangeTx(ctx, tx, account, team, "directory.removals_confirmed", map[string]any{"count": held})
		}
		return err
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

// ReadGoogle reads the teams that are due, some at once. A team's own trouble is told to its admins and is no failure here.
func (s *Service) ReadGoogle(ctx context.Context) error {
	if s.google == nil {
		return nil
	}
	rows, err := s.db.Pool().Query(ctx, `UPDATE paperboat.team_google_directory SET due_at=now()+make_interval(secs=>$1) WHERE team_id=ANY(ARRAY(
	 SELECT g.team_id FROM paperboat.team_google_directory g JOIN paperboat.teams t USING(team_id) WHERE g.due_at<=now() AND t.deleted_at IS NULL ORDER BY g.due_at LIMIT $2 FOR UPDATE OF g SKIP LOCKED))
	 RETURNING team_id,key_cipher,saved_at,clock_timestamp()`, googleEvery.Seconds(), googleReads)
	if err != nil {
		return err
	}
	type due struct {
		Team         string
		Key          []byte
		Saved, Began time.Time
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[due])
	if err != nil {
		return err
	}
	var all sync.WaitGroup
	errs := make([]error, len(list))
	for i, d := range list {
		all.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, googleTime)
			defer cancel()
			defer safego.Report()
			errs[i] = s.readGoogleTeam(ctx, d.Team, d.Key, d.Saved, d.Began)
		})
	}
	all.Wait()
	return errors.Join(errs...)
}

func (s *Service) readGoogleTeam(ctx context.Context, team string, sealed []byte, saved, began time.Time) error {
	var leaving int
	var read googleRead
	file, err := secrets.Decrypt(s.company.EncryptionKey, sealed)
	if err != nil {
		return fmt.Errorf("open the Google key of team %s: %w", team, err)
	}
	key, err := readGoogleKey(file)
	if err != nil {
		return fmt.Errorf("read the Google key of team %s: %w", team, err)
	}
	domains, err := s.googleDomains(ctx, team)
	if err == nil {
		var wanted []string
		var rows pgx.Rows
		if rows, err = s.db.Pool().Query(ctx, `SELECT group_id FROM paperboat.team_directory_group_roles WHERE team_id=$1 ORDER BY 1`, team); err == nil {
			wanted, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		var named []string
		if err == nil {
			named, err = teams.PolicyGroups(ctx, s.db, team)
		}
		if err != nil {
			return err
		}
		wanted = slices.Compact(slices.Sorted(slices.Values(append(wanted, named...))))
		read, err = s.google.session(ctx, key).read(ctx, domains, wanted)
	}
	if err == nil {
		leaving, err = s.applyGoogle(ctx, team, saved, began, read)
	}
	var refused *GoogleRefused
	problem := ""
	switch {
	case err == nil, errors.Is(err, errGoogleOlder): // the sync that follows says that it works
		return nil
	case errors.Is(err, errGoogleHeld):
		return s.holdGoogle(ctx, team, saved, leaving)
	case errors.As(err, &refused):
		problem = refused.Error()
	case errors.Is(err, ErrDomainMissing):
		problem = "The team has no verified domain. Verify one first."
	case errors.Is(err, errGoogleMax):
		problem = "Your Google Workspace has more than 10,000 people or 1,000 groups in the team’s domains."
	default:
		slog.WarnContext(ctx, "a Google Workspace was not read", "team", team, "error", err)
		problem = "Google did not answer. It is read again in 15 minutes."
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err = s.db.Pool().Exec(keep, `UPDATE paperboat.team_google_directory SET read_error=$2 WHERE team_id=$1 AND saved_at=$3`, team, clip(problem, 300), saved); err != nil {
		return err
	}
	s.logEntry(keep, team, logDirectory, "directory_read", "Google Workspace", false, problem)
	s.failed(keep, team, logDirectory, problem)
	return nil
}

// applyGoogle makes the team's tables what was read, unless that would take out more than half of the people (at least five)
// whom Google brought: then it says how many and changes nothing.
func (s *Service) applyGoogle(ctx context.Context, team string, saved, began time.Time, read googleRead) (leaving int, err error) {
	users, emails, active := []string{}, []string{}, []bool{}
	for id, u := range read.users {
		users, emails, active = append(users, id), append(emails, u.Email), append(active, !u.Suspended && !u.Archived)
	}
	named := []string{} // who is active, by address
	for i, email := range emails {
		if active[i] {
			named = append(named, email)
		}
	}
	groups, names := []string{}, []string{}
	for id, name := range read.groups {
		groups, names = append(groups, id), append(names, name)
	}
	inGroup, member := []string{}, []string{}
	for id, people := range read.members {
		for _, user := range people {
			inGroup, member = append(inGroup, id), append(member, user)
		}
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, team); err != nil {
			return err
		}
		var allowed int
		err := tx.QueryRow(ctx, `SELECT CASE WHEN confirmed THEN held ELSE 0 END FROM team_google_directory WHERE team_id=$1 AND saved_at=$2 AND (mapped_at IS NULL OR mapped_at<=$3) FOR UPDATE`, team, saved, began).Scan(&allowed)
		if errors.Is(err, pgx.ErrNoRows) {
			return errGoogleOlder
		}
		if err != nil {
			return err
		}
		// Nobody was asked about a domain that the team has no more, so its people are not turned off.
		rows, err := tx.Query(ctx, `SELECT id,email FROM team_scim_users WHERE team_id=$1 AND active AND split_part(email,'@',2)=ANY($4) AND id NOT IN (SELECT id FROM unnest($2::text[],$3::boolean[]) r(id,active) WHERE active)`, team, users, active, read.domains)
		if err != nil {
			return err
		}
		var offID, offEmail string
		var off, offEmails []string
		if _, err = pgx.ForEachRow(rows, []any{&offID, &offEmail}, func() error {
			off, offEmails = append(off, offID), append(offEmails, offEmail)
			return nil
		}); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT email FROM team_scim_users WHERE team_id=$1 AND NOT id=ANY($2) AND split_part(email,'@',2)=ANY($3)`, team, users, read.domains)
		if err != nil {
			return err
		}
		gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		// An address can move from one group to another between two reads, so names go before they come.
		for _, change := range []struct {
			query string
			args  []any
		}{
			{`DELETE FROM team_scim_users WHERE team_id=$1 AND NOT id=ANY($2)`, []any{team, users}},
			{`INSERT INTO team_scim_users AS u(team_id,id,user_name,email,active,attributes) SELECT $1,id,id,email,active,'{}' FROM unnest($2::text[],$3::text[],$4::boolean[]) r(id,email,active)
			 ON CONFLICT(team_id,id) DO UPDATE SET email=EXCLUDED.email,active=EXCLUDED.active,updated_at=now() WHERE (u.email,u.active) IS DISTINCT FROM (EXCLUDED.email,EXCLUDED.active)`, []any{team, users, emails, active}},
			{`DELETE FROM team_directory_group_roles WHERE team_id=$1 AND NOT group_id=ANY($2)`, []any{team, groups}},
			{`DELETE FROM team_scim_groups WHERE team_id=$1 AND NOT id=ANY($2)`, []any{team, groups}},
			{`UPDATE team_scim_groups g SET name=g.id FROM unnest($2::text[],$3::text[]) r(id,name) WHERE g.team_id=$1 AND g.id=r.id AND g.name<>r.name`, []any{team, groups, names}},
			{`INSERT INTO team_scim_groups AS g(team_id,id,name) SELECT $1,id,name FROM unnest($2::text[],$3::text[]) r(id,name)
			 ON CONFLICT(team_id,id) DO UPDATE SET name=EXCLUDED.name,updated_at=now() WHERE g.name<>EXCLUDED.name`, []any{team, groups, names}},
			{`DELETE FROM team_scim_members m WHERE team_id=$1 AND NOT EXISTS(SELECT 1 FROM unnest($2::text[],$3::text[]) r(g,u) WHERE r.g=m.group_id AND r.u=m.user_id)`, []any{team, inGroup, member}},
			{`INSERT INTO team_scim_members(team_id,group_id,user_id) SELECT DISTINCT $1,g,u FROM unnest($2::text[],$3::text[]) r(g,u) ON CONFLICT DO NOTHING`, []any{team, inGroup, member}},
		} {
			if _, err = tx.Exec(ctx, change.query, change.args...); err != nil {
				return err
			}
		}
		if err = removedTx(ctx, tx, team, gone, named); err != nil {
			return err
		}
		// Members in no mapped group are not linked; who is gone at Google leaves all the same, and counts below.
		if err = teams.LinkTurnedOffTx(ctx, tx, team, off, offEmails); err != nil {
			return err
		}
		var linked int
		if err = tx.QueryRow(ctx, scimWantedSQL+` SELECT count(*),count(*) FILTER (WHERE NOT EXISTS(SELECT 1 FROM wanted w WHERE w.id=m.directory_user_id))
		 FROM team_members m JOIN teams t USING(team_id) WHERE m.team_id=$1 AND m.active AND m.directory_user_id IS NOT NULL AND m.account_id<>t.owner_account`, team).Scan(&linked, &leaving); err != nil {
			return err
		}
		if leaving > allowed && leaving >= 5 && leaving*2 > linked {
			return errGoogleHeld
		}
		if _, err = tx.Exec(ctx, `UPDATE team_google_directory SET read_at=$2,read_error=NULL,held=0,confirmed=false WHERE team_id=$1`, team, began); err != nil {
			return err
		}
		if err = teams.EndInvitationsTx(ctx, tx, team, offEmails, reasonDeactivated); err != nil {
			return err
		}
		if err = changedSCIMTx(ctx, tx, team); err != nil {
			return err
		}
		return s.groupsChangedTx(ctx, tx, team)
	})
	return leaving, err
}

// holdGoogle keeps the removals of a read waiting, and tells the admins when they begin to wait, or are more than an admin
// said yes to.
func (s *Service) holdGoogle(ctx context.Context, team string, saved time.Time, leaving int) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var waits bool
		err := tx.QueryRow(ctx, `UPDATE team_google_directory g SET held=$2,confirmed=false,read_error=NULL
		 FROM (SELECT team_id,held>0 AND NOT confirmed AS waits FROM team_google_directory WHERE team_id=$1 AND saved_at=$3 FOR UPDATE) b WHERE g.team_id=b.team_id RETURNING b.waits`, team, leaving, saved).Scan(&waits)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || waits {
			return err
		}
		return s.tellTx(ctx, tx, team, fmt.Sprintf("company-held:%s:%d:%d", team, time.Now().Unix(), leaving), "Directory sync waits for your yes", func(name string) string {
			return fmt.Sprintf("Google’s answer would remove %d people from %s, more than half. Nobody is removed until an admin confirms it.", leaving, name)
		})
	})
}
