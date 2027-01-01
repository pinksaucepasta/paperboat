package teamidentity

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// A setup link lets somebody at the company, who may have no account here, prove the domain, enter the provider's settings,
// test them and connect the directory (WorkOS does this with its Admin Portal). What they do counts as done by the member
// who made the link, with that member's rights of the moment, and only through the functions the routes of the link name.
// The link carries its token behind "#", so no server and no referrer sees it; it is exchanged for a cookie of that page.

const (
	setupLinkLifetime    = 7 * 24 * time.Hour
	setupSessionLifetime = 8 * time.Hour
	setupLinkCooldown    = time.Minute // also bounds the mails to an address the admin types
	setupSessionsMax     = 10
	setupLinkPrefix      = "setup_" // of the id, which the log keeps
)

var (
	ErrSetupLinkEnded = errors.New("this setup link has expired or was cancelled")
	ErrSetupLinkSoon  = errors.New("a setup link was made a moment ago")
	ErrSetupNotDone   = errors.New("nothing is set up yet")
	ErrSetupOwnerOnly = errors.New("a setup link does not change what the team already uses")
	ErrSetupOtherTeam = errors.New("another team's setup link was opened in this browser")
)

// SetupLink is the team's link as its admins see it.
type SetupLink struct {
	MadeBy    string     `json:"made_by"`
	ExpiresAt time.Time  `json:"expires_at"`
	OpenedAt  *time.Time `json:"opened_at"`
}

// NewSetupLink has the address at the one time it is shown.
type NewSetupLink struct {
	URL    string `json:"url"`
	Status Status `json:"status"`
}

// SetupVisit is what the page of the link says about itself.
type SetupVisit struct {
	Team      string    `json:"team"`
	TeamID    string    `json:"team_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Setup is a browser the link was opened in.
type Setup struct{ id, Team, Maker string }

type setupKey struct{}

func setupOf(ctx context.Context) *Setup {
	setup, _ := ctx.Value(setupKey{}).(*Setup)
	return setup
}

// Context makes what is done under it the link's.
func (s Setup) Context(ctx context.Context) context.Context {
	return context.WithValue(audit.WithSetupLink(ctx, s.id), setupKey{}, &s)
}

// setupLinkID is the link that acts, or nothing.
func setupLinkID(ctx context.Context) *string {
	if setup := setupOf(ctx); setup != nil {
		return &setup.id
	}
	return nil
}

// What a setup link connects, for onlyMissingTx.
const (
	signInUsedSQL    = `EXISTS(SELECT 1 FROM team_oidc_providers WHERE team_id=$1 AND live) OR EXISTS(SELECT 1 FROM team_identity_state WHERE team_id=$1 AND connections @> '[{"state":"active"}]')`
	directoryUsedSQL = `EXISTS(SELECT 1 FROM team_scim WHERE team_id=$1) OR EXISTS(SELECT 1 FROM team_directory_group_roles WHERE team_id=$1)`
)

// onlyMissingTx refuses a setup link what the team already uses: whoever has the link could put another provider, domain or
// directory in its place, and that decides who is in the team. The owner and the admins change it themselves.
func onlyMissingTx(ctx context.Context, tx *db.Tx, team, usedSQL string) error {
	if setupOf(ctx) == nil {
		return nil
	}
	return missingTx(ctx, tx, team, usedSQL)
}

func missingTx(ctx context.Context, tx *db.Tx, team, usedSQL string) error {
	var used bool
	// Rules of the access policy that name the company's groups wait for the groups of the company they meant.
	err := tx.QueryRow(ctx, `SELECT `+usedSQL+` OR EXISTS(SELECT 1 FROM workspace_policies WHERE team_id=$1 AND source LIKE '%group:#%')`, team).Scan(&used)
	if err == nil && used {
		err = ErrSetupOwnerOnly
	}
	return err
}

// authorizeSetupTx is authorizeTx for the link. It is asked in every transaction, so a link that ends in between changes
// nothing any more. The maker's company sign-in may have run out: it was asked when they made the link.
func authorizeSetupTx(ctx context.Context, tx *db.Tx, setup *Setup, account, team string) (teamRow, bool, error) {
	t, canManage, err := teamRowTx(ctx, tx, account, team)
	if errors.Is(err, ErrNotFound) {
		return t, false, ErrSetupLinkEnded
	}
	if err != nil {
		return t, false, err
	}
	var live bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_setup_links l JOIN users u ON u.id=l.created_by AND u.status='active' WHERE l.id=$1 AND l.team_id=$2 AND l.created_by=$3 AND l.expires_at>now())`, setup.id, team, account).Scan(&live); err != nil {
		return t, false, err
	}
	if !live || !canManage {
		return t, false, ErrSetupLinkEnded
	}
	if !t.paid {
		return t, false, ErrNeedsPlan
	}
	t.role = "admin" // what only the owner may do, nobody does with a link
	return t, true, nil
}

// CreateSetupLink makes the team's link, in place of the one before, and mails it when address is not empty.
func (s *Service) CreateSetupLink(ctx context.Context, account, team, address string) (NewSetupLink, error) {
	if s.company == nil {
		return NewSetupLink{}, ErrNotConfigured
	}
	if address = strings.TrimSpace(address); address != "" {
		if parsed, err := mail.ParseAddress(address); err != nil || parsed.Address != address || len(address) > 254 {
			return NewSetupLink{}, ErrInvalid
		}
	}
	token, id := credentials.Token(), setupLinkPrefix+uuid.NewString()
	out := NewSetupLink{URL: strings.TrimRight(s.company.ConsoleOrigin, "/") + "/setup#token=" + token}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		t, _, err := authorizeTx(ctx, tx, account, team, true)
		if err != nil {
			return err
		}
		if !t.paid {
			return ErrNeedsPlan
		}
		// No link that could set up nothing: neither the sign-in nor the directory.
		if err = missingTx(ctx, tx, team, `(`+signInUsedSQL+`) AND (`+directoryUsedSQL+`)`); err != nil {
			return err
		}
		var soon bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_setup_links WHERE team_id=$1 AND created_at>now()-make_interval(secs=>$2))`, team, setupLinkCooldown.Seconds()).Scan(&soon); err != nil {
			return err
		}
		if soon {
			return ErrSetupLinkSoon
		}
		if _, err = tx.Exec(ctx, `DELETE FROM team_setup_links WHERE team_id=$1`, team); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO team_setup_links(id,team_id,created_by,token_hash,expires_at) VALUES($1,$2,$3,$4,now()+make_interval(secs=>$5))`, id, team, account, credentials.Hash(token), setupLinkLifetime.Seconds()); err != nil {
			return err
		}
		if address != "" {
			if err = s.mailSetupLinkTx(ctx, tx, account, team, id, address, out.URL); err != nil {
				return err
			}
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.setup_link_created", nil)
	})
	if err != nil {
		return NewSetupLink{}, err
	}
	out.Status, err = s.changed(ctx, account, team)
	return out, err
}

func (s *Service) mailSetupLinkTx(ctx context.Context, tx *db.Tx, account, team, id, address, link string) error {
	var name, who string
	if err := tx.QueryRow(ctx, `SELECT coalesce(nullif(t.display_name,''),t.team_id),coalesce(nullif(u.display_name,''),u.primary_email) FROM teams t,users u WHERE t.team_id=$1 AND u.id=$2`, team, account).Scan(&name, &who); err != nil {
		return err
	}
	title := "Set up the company sign-in of " + name
	_, err := transactionalmail.EnqueueOnceTx(ctx, tx, id, transactionalmail.Compose(s.mail, address, "Paperboat: "+title, transactionalmail.Content{
		Heading:    title,
		Paragraphs: []string{who + " asks you to connect your company’s sign-in to " + name + " on Paperboat. You need no account. The page works for 7 days."},
		Button:     &transactionalmail.Button{Label: "Open the setup", URL: link},
		Why:        "You got this because an admin of " + name + " entered your address.",
	}))
	return err
}

// CancelSetupLink ends the team's link and every browser it is open in. The row stays, for the time between two links.
func (s *Service) CancelSetupLink(ctx context.Context, account, team string) (Status, error) {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, _, err := authorizeTx(ctx, tx, account, team, true); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, endSetupLinkSQL, team)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return teams.AuditDirectoryChangeTx(ctx, tx, account, team, "sso.setup_link_cancelled", nil)
	})
	if err != nil {
		return Status{}, err
	}
	return s.changed(ctx, account, team)
}

const endSetupLinkSQL = `UPDATE team_setup_links SET expires_at=now() WHERE team_id=$1 AND expires_at>now()`

func readSetupLinkTx(ctx context.Context, tx *db.Tx, team string) (*SetupLink, error) {
	var link SetupLink
	err := tx.QueryRow(ctx, `SELECT coalesce(nullif(u.display_name,''),u.primary_email),l.expires_at,l.opened_at FROM team_setup_links l JOIN users u ON u.id=l.created_by
 WHERE l.team_id=$1 AND l.expires_at>now()`, team).Scan(&link.MadeBy, &link.ExpiresAt, &link.OpenedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &link, err
}

// OpenSetupLink takes the token of a link and returns what the browser keeps instead of it.
func (s *Service) OpenSetupLink(ctx context.Context, token string) (session string, visit SetupVisit, err error) {
	session = credentials.Token()
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var setup Setup
		var opened bool
		err := tx.QueryRow(ctx, `SELECT id,team_id,created_by,opened_at IS NOT NULL FROM team_setup_links WHERE token_hash=$1 AND expires_at>now()`, credentials.Hash(token)).
			Scan(&setup.id, &setup.Team, &setup.Maker, &opened)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSetupLinkEnded
		}
		if err != nil {
			return err
		}
		ctx = setup.Context(ctx)
		if visit, err = visitTx(ctx, tx, &setup); err != nil {
			return err
		}
		if !opened {
			tag, err := tx.Exec(ctx, `UPDATE team_setup_links SET opened_at=now() WHERE id=$1 AND opened_at IS NULL`, setup.id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				if err = s.setupNoticeTx(ctx, tx, &setup, "sso.setup_link_opened", "The setup link of "+visit.Team+" was opened"); err != nil {
					return err
				}
			}
		}
		// The oldest browser gives way, so that nobody with the link fills the table.
		if _, err = tx.Exec(ctx, `DELETE FROM team_setup_sessions WHERE link_id=$1 AND (expires_at<=now() OR session_hash NOT IN (SELECT session_hash FROM team_setup_sessions WHERE link_id=$1 ORDER BY created_at DESC LIMIT $2))`, setup.id, setupSessionsMax-1); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO team_setup_sessions(session_hash,link_id,expires_at) VALUES($1,$2,now()+make_interval(secs=>$3))`, credentials.Hash(session), setup.id, setupSessionLifetime.Seconds())
		return err
	})
	return session, visit, err
}

// SetupOf is the link that session was opened with.
func (s *Service) SetupOf(ctx context.Context, session string) (Setup, error) {
	var out Setup
	if session == "" {
		return out, ErrSetupLinkEnded
	}
	err := s.db.Pool().QueryRow(ctx, `SELECT l.id,l.team_id,l.created_by FROM paperboat.team_setup_sessions b JOIN paperboat.team_setup_links l ON l.id=b.link_id
 WHERE b.session_hash=$1 AND b.expires_at>now() AND l.expires_at>now()`, credentials.Hash(session)).Scan(&out.id, &out.Team, &out.Maker)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrSetupLinkEnded
	}
	return out, err
}

func visitTx(ctx context.Context, tx *db.Tx, setup *Setup) (SetupVisit, error) {
	if _, _, err := authorizeSetupTx(ctx, tx, setup, setup.Maker, setup.Team); err != nil {
		return SetupVisit{}, err
	}
	out := SetupVisit{TeamID: setup.Team}
	err := tx.QueryRow(ctx, `SELECT coalesce(nullif(t.display_name,''),t.team_id),l.expires_at FROM team_setup_links l JOIN teams t ON t.team_id=l.team_id WHERE l.id=$1`, setup.id).Scan(&out.Team, &out.ExpiresAt)
	return out, err
}

// SetupVisit reads what the page shows about the link; ctx is Setup.Context.
func (s *Service) SetupVisit(ctx context.Context) (out SetupVisit, err error) {
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out, err = visitTx(ctx, tx, setupOf(ctx))
		return err
	})
	return out, err
}

// setupStatus is the status without the people of the team and what the link does not decide.
func setupStatus(out Status) Status {
	out.CanMapAdmins, out.SetupLink = false, nil
	out.SSO.Exempt, out.SSO.JIT, out.SSO.AllowPrivateAccounts = []string{}, false, false
	out.Directory.OthersMade, out.Directory.Groups, out.Directory.Users, out.Directory.MappedOnly = []string{}, []GroupRole{}, 0, false
	out.Directory.Tested = nil
	return out
}

// FinishSetup ends the link when the person says that they are done, and tells the owner and the admins.
func (s *Service) FinishSetup(ctx context.Context) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		setup := setupOf(ctx)
		visit, err := visitTx(ctx, tx, setup)
		if err != nil {
			return err
		}
		var done bool
		if err = tx.QueryRow(ctx, `SELECT `+signInUsedSQL+` OR EXISTS(SELECT 1 FROM team_scim WHERE team_id=$1)`, setup.Team).Scan(&done); err != nil {
			return err
		}
		if !done {
			return ErrSetupNotDone
		}
		if err = s.setupNoticeTx(ctx, tx, setup, "sso.setup_link_finished", "The setup of "+visit.Team+" is finished"); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, endSetupLinkSQL, setup.Team)
		return err
	})
}

// setupNoticeTx logs a step of the link itself and tells the owner and the admins.
func (s *Service) setupNoticeTx(ctx context.Context, tx *db.Tx, setup *Setup, event, title string) error {
	who, err := makerTx(ctx, tx, setup.Maker)
	if err != nil {
		return err
	}
	if err = s.tellTx(ctx, tx, setup.Team, setup.id+":"+event, title, func(string) string {
		if event == "sso.setup_link_finished" {
			return "The link made by " + who + " no longer works. Look at the company sign-in and the directory now."
		}
		return "It was made by " + who + ". If you did not expect this, cancel it now."
	}); err != nil {
		return err
	}
	return teams.AuditDirectoryChangeTx(ctx, tx, setup.Maker, setup.Team, event, nil)
}

func makerTx(ctx context.Context, tx *db.Tx, account string) (who string, err error) {
	err = tx.QueryRow(ctx, `SELECT coalesce(nullif(display_name,''),primary_email) FROM users WHERE id=$1`, account).Scan(&who)
	return who, err
}
