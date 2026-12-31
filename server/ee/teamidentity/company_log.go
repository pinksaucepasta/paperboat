package teamidentity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/announcements"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/oidclogin"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/paging"
)

// What an admin needs when the company's provider and we disagree: the last 30 days (retention) of what it sent and how we
// answered, never a token or a whole request; and one notice when the connection stops working or many people leave at once.

const (
	logSignIn    = "sign_in"
	logDirectory = "directory"
	// maxCompanyLog is how many entries a team keeps of each source; every logTrim-th entry removes the ones above it.
	maxCompanyLog = 2000
	logTrim       = 50

	// A connection is broken when it failed again this long after its first failure, with no success between.
	brokenAfter = 10 * time.Minute
	// Leaving is one event until nobody left for leftSettled, or it goes on for leftLongest.
	leftSettled, leftLongest = 2 * time.Minute, 10 * time.Minute
)

// LogEntry is one thing the provider did.
type LogEntry struct {
	ID      int64     `json:"-"`
	At      time.Time `json:"at"`
	Source  string    `json:"source"`
	Action  string    `json:"action"`
	Subject string    `json:"subject"`
	OK      bool      `json:"ok"`
	Answer  string    `json:"answer"`
}

func clip(text string, most int) string {
	return announcements.Clip(strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), ""), most)
}

// logEntry keeps an entry. A lost one changes nothing for anybody, so a failure is only logged.
func (s *Service) logEntry(ctx context.Context, team, source, action, subject string, ok bool, answer string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var id int64
	err := s.db.Pool().QueryRow(ctx, `INSERT INTO paperboat.team_company_log(team_id,source,action,subject,ok,answer) VALUES($1,$2,$3,$4,$5,$6) RETURNING id`,
		team, source, action, clip(subject, 320), ok, clip(answer, 300)).Scan(&id)
	if err == nil && id%logTrim == 0 {
		_, err = s.db.Pool().Exec(ctx, `DELETE FROM paperboat.team_company_log WHERE team_id=$1 AND source=$2 AND id<=(SELECT id FROM paperboat.team_company_log WHERE team_id=$1 AND source=$2 ORDER BY id DESC OFFSET $3 LIMIT 1)`, team, source, maxCompanyLog)
	}
	if err != nil {
		slog.WarnContext(ctx, "an entry of a company connection was not kept", "team", team, "error", err)
	}
}

// Log pages through the team's entries, newest first.
func (s *Service) Log(ctx context.Context, account, team, cursor string, limit int) (paging.Page[LogEntry], error) {
	list := paging.List{Name: "company-log", Owner: team}
	var out paging.Page[LogEntry]
	key, err := list.Key(cursor)
	if err != nil {
		return out, ErrInvalid
	}
	before := int64(1<<63 - 1)
	if key != "" {
		if before, err = strconv.ParseInt(key, 10, 64); err != nil {
			return out, ErrInvalid
		}
	}
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, _, err := authorizeTx(ctx, tx, account, team, false); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id,at,source,action,subject,ok,answer FROM team_company_log WHERE team_id=$1 AND id<$2 ORDER BY id DESC LIMIT $3`, team, before, limit+1)
		if err == nil {
			out.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LogEntry])
		}
		return err
	})
	if err == nil && len(out.Items) > limit {
		out.Items = out.Items[:limit]
		out.NextCursor = list.Cursor(strconv.FormatInt(out.Items[limit-1].ID, 10))
	}
	return out, err
}

// ConfigureNotices gives what mails to the owner and the admins look like and link to.
func (s *Service) ConfigureNotices(mail config.TransactionalMail) { s.mail = mail }

// tellTx puts a notice into the bell of the team's owner and admins and mails them; key makes it one.
func (s *Service) tellTx(ctx context.Context, tx *db.Tx, team, key, title string, body func(team string) string) error {
	rows, err := tx.Query(ctx, `SELECT u.id,CASE WHEN u.email_verified THEN u.primary_email ELSE '' END,coalesce(nullif(t.display_name,''),t.team_id)
 FROM team_members m JOIN users u ON u.id=m.account_id JOIN teams t USING(team_id)
 WHERE m.team_id=$1 AND m.active AND (m.role='admin' OR m.account_id=t.owner_account) AND t.deleted_at IS NULL AND u.status='active' ORDER BY m.account_id<>t.owner_account,u.id LIMIT 64`, team)
	if err != nil {
		return err
	}
	type person struct{ ID, Email, Team string }
	people, err := pgx.CollectRows(rows, pgx.RowToStructByPos[person])
	if err != nil {
		return err
	}
	link := "/team?team=" + team + "&tab=security"
	for _, p := range people {
		id, text := key+":"+p.ID, body(p.Team)
		if err = announcements.SystemNoticeTx(ctx, tx, "user", p.ID, id, title, announcements.Clip(text, announcements.MaxBody), link, nil); err != nil {
			return err
		}
		if p.Email == "" {
			continue
		}
		if _, err = transactionalmail.EnqueueOnceTx(ctx, tx, id, transactionalmail.Compose(s.mail, p.Email, "Paperboat: "+title, transactionalmail.Content{
			Heading: title, Paragraphs: []string{text}, Button: &transactionalmail.Button{Label: "Open Security", URL: strings.TrimRight(s.mail.ConsoleOrigin, "/") + link},
			Why: "You got this because you administer this team."})); err != nil {
			return err
		}
	}
	return nil
}

// failed counts a failure of the connection itself, never of one person, and tells the admins once until it works again.
func (s *Service) failed(ctx context.Context, team, source, why string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var since time.Time
		var due bool
		if err := tx.QueryRow(ctx, `INSERT INTO team_company_failures AS f(team_id,source) VALUES($1,$2) ON CONFLICT(team_id,source) DO UPDATE SET times=f.times+1
		 RETURNING since,NOT told AND since<=now()-make_interval(secs=>$3)`, team, source, brokenAfter.Seconds()).Scan(&since, &due); err != nil || !due {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE team_company_failures SET told=true WHERE team_id=$1 AND source=$2`, team, source); err != nil {
			return err
		}
		title := map[string]string{logSignIn: "Company sign-in stopped working", logDirectory: "Directory sync stopped working"}[source]
		return s.tellTx(ctx, tx, team, fmt.Sprintf("company-%s:%s:%d", source, team, since.Unix()), title, func(name string) string {
			return fmt.Sprintf("%s, since %s. %s", name, transactionalmail.Time(since), why)
		})
	})
	if err != nil {
		slog.WarnContext(ctx, "a broken company connection was not counted", "team", team, "source", source, "error", err)
	}
}

// works ends a failure. A sync of what Google said earlier does not end Google's refusal.
func (s *Service) works(ctx context.Context, team, source string) {
	if _, err := s.db.Pool().Exec(ctx, `DELETE FROM paperboat.team_company_failures WHERE team_id=$1 AND source=$2
	 AND NOT (source='directory' AND EXISTS(SELECT 1 FROM paperboat.team_google_directory g WHERE g.team_id=$1 AND g.read_error IS NOT NULL))`, team, source); err != nil {
		slog.WarnContext(ctx, "a company connection that works again was not kept", "team", team, "source", source, "error", err)
	}
}

// signInEnded records a sign-in that failed after it came back from the provider, and what it says about the connection.
func (s *Service) signInEnded(ctx context.Context, team, email string, err error) {
	switch {
	case err == nil:
		s.works(ctx, team, logSignIn)
		return
	case ctx.Err() != nil:
		return
	}
	answer := "Paperboat failed. Try again."
	for _, known := range []error{oidclogin.ErrUnreachable, oidclogin.ErrClientRefused, oidclogin.ErrRefused, oidclogin.ErrExpired, ErrNoAccess, ErrWorkOnly, ErrNoEmail, ErrNotCompanyAddress,
		ErrDomainLapsed, ErrPrivateFirst, ErrConnectedElse, ErrOtherCompanyUser, ErrUnconfirmed} {
		if errors.Is(err, known) {
			answer = err.Error()
			break
		}
	}
	s.logEntry(ctx, team, logSignIn, "sign_in", email, false, answer)
	s.signInBroken(ctx, team, err)
}

// signInBroken counts what no member can get past: the provider is away, refuses our client, or the domain's proof is gone.
func (s *Service) signInBroken(ctx context.Context, team string, err error) {
	switch {
	case errors.Is(err, oidclogin.ErrUnreachable):
		s.failed(ctx, team, logSignIn, "The provider does not answer at its address.")
	case errors.Is(err, oidclogin.ErrClientRefused):
		s.failed(ctx, team, logSignIn, "The provider refuses the client ID or the client secret. The secret may have expired.")
	case errors.Is(err, ErrDomainLapsed):
		s.failed(ctx, team, logSignIn, "The DNS record that proves the team’s domain is gone. Add it again.")
	}
}

// tellOfMany tells the admins once when many people, 50 or a fifth of the team, left within an hour because the provider took
// them out.
func (s *Service) tellOfMany(ctx context.Context) error {
	rows, err := s.db.Pool().Query(ctx, `SELECT team_id FROM paperboat.team_scim s WHERE NOT left_told AND left_count>=5 AND left_last>now()-interval '1 day'
	 AND (left_count>=50 OR left_count*4>=(SELECT count(*) FROM paperboat.team_members m WHERE m.team_id=s.team_id AND m.active)) AND (left_last<now()-make_interval(secs=>$1) OR left_since<now()-make_interval(secs=>$2)) ORDER BY 1 LIMIT 20`, leftSettled.Seconds(), leftLongest.Seconds())
	if err != nil {
		return err
	}
	due, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var errs []error
	for _, team := range due {
		errs = append(errs, s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			var left int
			var since time.Time
			err := tx.QueryRow(ctx, `UPDATE team_scim SET left_told=true WHERE team_id=$1 AND NOT left_told RETURNING left_count,left_since`, team).Scan(&left, &since)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			return s.tellTx(ctx, tx, team, fmt.Sprintf("company-left:%s:%d", team, since.Unix()), "Many people left your team", func(name string) string {
				return fmt.Sprintf("%d people left %s because your company’s provider removed or deactivated them. Assign them there again if this was a mistake.", left, name)
			})
		}))
	}
	return errors.Join(errs...)
}

// leftTx counts somebody whom the provider took out.
func leftTx(ctx context.Context, tx *db.Tx, team string) error {
	_, err := tx.Exec(ctx, `UPDATE team_scim SET left_last=now(),left_count=CASE WHEN left_since>now()-interval '1 hour' THEN left_count+1 ELSE 1 END,
	 left_told=left_told AND left_since>now()-interval '1 hour',left_since=CASE WHEN left_since>now()-interval '1 hour' THEN left_since ELSE now() END WHERE team_id=$1`, team)
	return err
}
