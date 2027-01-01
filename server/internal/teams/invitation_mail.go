package teams

import (
	"context"
	"errors"
	neturl "net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// ResendCooldown bounds provider work for a single invitation, including failed sends.
const ResendCooldown = time.Minute

type RetryAfterError struct{ After time.Duration }

func (e *RetryAfterError) Error() string {
	return "invitation email requested recently; retry after the cooldown"
}

// enqueueInvitation queues the invitation's mail. explicit is a resend the inviter asked for; a new
// invitation skips the mail when the same address got one for this team within the dedup window.
//
// On a server with its own accounts the invitation is a one-time link; url is that link when no mail carries it. The link
// a mail carries goes to mailed, which only the server's admin asks for.
func (s *Service) enqueueInvitation(ctx context.Context, tx *db.Tx, id string, explicit bool, mailed ...*string) (url string, err error) {
	mailOn, err := transactionalmail.OnTx(ctx, tx)
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `UPDATE team_invitations SET latest_mail_id=NULL,mail_requested_at=now() WHERE invitation_id=$1`, id); err != nil {
		return "", err
	}
	// Keep only the latest confirmed acceptance and any live lease; obsolete
	// requests must not grow an invitation's private mail history indefinitely.
	if _, err = tx.Exec(ctx, `DELETE FROM transactional_mail_outbox o WHERE invitation_id=$1 AND (lease_until IS NULL OR lease_until<now()) AND mail_id IS DISTINCT FROM (SELECT mail_id FROM transactional_mail_outbox WHERE invitation_id=$1 AND accepted_at IS NOT NULL ORDER BY accepted_at DESC,mail_id DESC LIMIT 1)`, id); err != nil {
		return "", err
	}
	if !mailOn && !s.links {
		return "", nil
	}
	var address, name string
	var directory bool // the company named them, no admin
	var expires time.Time
	err = tx.QueryRow(ctx, `SELECT coalesce(i.recipient_email,CASE WHEN u.email_verified AND u.status='active' THEN u.primary_email END,''),coalesce(t.display_name,t.team_id),i.expires_at,i.directory_user_id IS NOT NULL FROM team_invitations i JOIN teams t USING(team_id) LEFT JOIN users u ON u.id=i.recipient_account WHERE i.invitation_id=$1`, id).Scan(&address, &name, &expires, &directory)
	if err != nil {
		return "", err
	}
	if address == "" {
		return "", nil
	}
	if mailOn && !explicit && s.mail.InvitationMailDedupSeconds > 0 {
		var recent bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_invitations p LEFT JOIN users u ON u.id=p.recipient_account
 WHERE p.team_id=(SELECT team_id FROM team_invitations WHERE invitation_id=$1) AND p.invitation_id<>$1 AND p.latest_mail_id IS NOT NULL
 AND p.mail_requested_at>now()-$3*interval '1 second' AND lower(coalesce(p.recipient_email,u.primary_email,''))=lower($2))`, id, address, s.mail.InvitationMailDedupSeconds).Scan(&recent); err != nil {
			return "", err
		}
		if recent {
			return "", nil
		}
	}
	url = strings.TrimRight(s.mail.ConsoleOrigin, "/") + "/team"
	button := "Sign in to view your team invitation"
	if s.links {
		if _, err = tx.Exec(ctx, `DELETE FROM sign_in_links WHERE invitation_id=$1`, id); err != nil {
			return "", err
		}
		// Somebody whose account has this confirmed address finds the invitation in the console; it also lets in who still waits for
		// an admin (signin.letInvitedInTx). Anybody else gets a link, which
		// makes the account or, with its password, opens the one there is.
		var known bool
		var inviter string
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE status IN ('active','waiting') AND email_verified AND paperboat.canonical_email_address(primary_email)=paperboat.canonical_email_address($2)),
 (SELECT created_by FROM team_invitations WHERE invitation_id=$1)`, id, address).Scan(&known, &inviter); err != nil {
			return "", err
		}
		if !known {
			token, err := signinlinks.CreateTx(ctx, tx, signinlinks.Link{Kind: signinlinks.Invitation, Email: address, InvitationID: id, Mailed: mailOn, CreatedBy: inviter, ExpiresAt: expires})
			if err != nil {
				return "", err
			}
			url, button = signinlinks.URL(s.mail.ConsoleOrigin, token), "Accept the invitation"
		}
	}
	if !mailOn {
		return url, nil
	}
	// A team with its own company sign-in takes the person there: the page asks which account to use, and accepts the invitation.
	var company string
	err = tx.QueryRow(ctx, `SELECT i.team_id FROM team_invitations i JOIN team_oidc_providers p ON p.team_id=i.team_id AND p.live
 JOIN team_sso_domains d ON d.team_id=i.team_id AND d.source='dns' AND d.domain=lower(split_part($2,'@',2)) WHERE i.invitation_id=$1`, id, address).Scan(&company)
	if err == nil {
		url = strings.TrimRight(s.mail.ConsoleOrigin, "/") + "/login/team/" + neturl.PathEscape(company) + "?invitation=" + neturl.QueryEscape(id)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	mailID := "mail_" + uuid.NewString()
	message := invitationMessage(s.mail, address, name, button, url, expires, directory)
	if err = transactionalmail.EnqueueTx(ctx, tx, mailID, &id, message); err != nil {
		return "", err
	}
	for _, link := range mailed {
		*link = url
	}
	_, err = tx.Exec(ctx, `UPDATE team_invitations SET latest_mail_id=$2,mail_requested_at=now() WHERE invitation_id=$1`, id, mailID)
	return "", err
}

func (s *Service) ResendInvitation(ctx context.Context, account, team, id string, r AcceptRequest) (InvitationSummary, error) {
	var receipt Invitation
	var url string
	err := s.inMembershipTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		url = ""
		if err := LockTeam(ctx, tx, team); err != nil {
			return err
		}
		done, digest, err := replay(ctx, tx, account, r.OperationID, "resend_invitation", []any{team, id, r}, &receipt)
		if err != nil {
			return err
		}
		t, err := ReadTx(ctx, tx, team)
		if err != nil {
			return err
		}
		m, ok := currentMember(t, account)
		if !ok || t.Deleted || !Allowed(m.Role, PermissionMembersManage) {
			return ErrForbidden
		}
		if err := SSOGuardTx(ctx, tx, team, account); err != nil {
			return err
		}
		if t.Suspended {
			return ErrSuspended
		}
		var usable, expired bool
		var role string
		var wait float64
		err = tx.QueryRow(ctx, `SELECT role,accepted_at IS NULL AND cancelled_at IS NULL,expires_at<=now(),greatest(0,extract(epoch FROM coalesce(mail_requested_at,'-infinity'::timestamptz)+$3*interval '1 second'-now())) FROM team_invitations WHERE invitation_id=$1 AND team_id=$2 FOR UPDATE`, id, team, int64(ResendCooldown/time.Second)).Scan(&role, &usable, &expired, &wait)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !mayGrantRole(m.Role, role) {
			return ErrForbidden
		}
		if !usable {
			return ErrExpired
		}
		if done {
			return nil
		}
		mailOn, err := transactionalmail.OnTx(ctx, tx)
		if err != nil {
			return err
		}
		if wait > 0 && (mailOn || !s.links) {
			return &RetryAfterError{After: time.Duration(wait * float64(time.Second))}
		}
		// Expired invitations consume no seat. Capacity is checked before revival.
		if expired {
			if err = reserveInvitationSeatTx(ctx, tx, team); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE team_invitations SET expires_at=now()+$2*interval '1 second' WHERE invitation_id=$1`, id, s.mail.InvitationLifetimeSeconds)
		if err != nil {
			return err
		}
		if url, err = s.enqueueInvitation(ctx, tx, id, true); err != nil {
			return err
		}
		if err = advance(ctx, tx, team); err != nil {
			return err
		}
		if err = AuditTx(ctx, tx, account, team, "invitation.resent", r.OperationID, nil); err != nil {
			return err
		}
		receipt = Invitation{InvitationID: id, TeamID: team}
		return save(ctx, tx, account, r.OperationID, digest, receipt)
	})
	if err != nil {
		return InvitationSummary{}, err
	}
	out, err := s.Invitation(ctx, account, id)
	out.URL = url
	return out, err
}

func invitationMessage(policy config.TransactionalMail, address, team, button, url string, expires time.Time, directory bool) transactionalmail.Message {
	heading, why := "You are invited to join "+team+" on Paperboat", "You got this because a team admin invited this address."
	if directory {
		heading, why = "Your company added you to "+team+" on Paperboat", "You got this because your company’s directory names this address."
	}
	return transactionalmail.Compose(policy, address, "Paperboat team invitation", transactionalmail.Content{
		Heading:    heading,
		Paragraphs: []string{"This invitation expires " + transactionalmail.Time(expires) + "."},
		Button:     &transactionalmail.Button{Label: button, URL: url},
		Why:        why,
	})
}

// reinviteTx answers an invite of someone whose invitation is still pending: it
// refreshes that invitation's expiry and re-sends its email, like GitHub and Slack.
// Its role stays (cancel and invite again to change it); like ResendInvitation, the
// inviter must be allowed to grant it. It already holds its seat. Mail follows ResendCooldown.
func (s *Service) reinviteTx(ctx context.Context, tx *db.Tx, account, inviterRole, id string, r InviteRequest, mailed ...*string) (Invitation, error) {
	out := Invitation{InvitationID: id, Resent: true}
	var send bool
	err := tx.QueryRow(ctx, `SELECT team_id,role,coalesce(recipient_account,''),coalesce(recipient_email,''),
 coalesce(mail_requested_at,'-infinity'::timestamptz)<=now()-$2*interval '1 second'
 FROM team_invitations WHERE invitation_id=$1 FOR UPDATE`, id, int64(ResendCooldown/time.Second)).Scan(&out.TeamID, &out.Role, &out.AccountID, &out.Email, &send)
	if err != nil {
		return out, err
	}
	if !mayGrantRole(inviterRole, out.Role) {
		return out, ErrForbidden
	}
	if err = tx.QueryRow(ctx, `UPDATE team_invitations SET expires_at=now()+$2*interval '1 second' WHERE invitation_id=$1 RETURNING expires_at`, id, s.mail.InvitationLifetimeSeconds).Scan(&out.ExpiresAt); err != nil {
		return out, err
	}
	mailOn, err := transactionalmail.OnTx(ctx, tx)
	if err != nil {
		return out, err
	}
	if send || !mailOn {
		if out.URL, err = s.enqueueInvitation(ctx, tx, id, true, mailed...); err != nil {
			return out, err
		}
	}
	if err = advance(ctx, tx, out.TeamID); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, `SELECT generation FROM teams WHERE team_id=$1`, out.TeamID).Scan(&out.Generation); err != nil {
		return out, err
	}
	return out, AuditTx(ctx, tx, account, out.TeamID, "invitation.resent", r.OperationID, map[string]any{"recipient_account": out.AccountID})
}
