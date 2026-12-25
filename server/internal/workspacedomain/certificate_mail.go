package workspacedomain

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// renewalWarning is how long before its end a certificate that cannot be renewed is worth a mail.
const renewalWarning = 14 * 24 * time.Hour

// tellRenewalFailed mails whoever holds the domain that its certificate cannot be renewed: once when the end is
// within renewalWarning, and once after it has passed. The key names that end, so a later certificate that fails is
// told again. A first certificate that never came is not mailed: the person is at the console then.
func (w *Worker) tellRenewalFailed(ctx context.Context, row dbsqlc.WorkspaceDomain, code string) error {
	now, ends := w.now(), row.CertificateExpiresAt.Time
	if !w.wc.Mail.Enabled() || !row.CertificateExpiresAt.Valid || ends.After(now.Add(renewalWarning)) {
		return nil
	}
	ended := !ends.After(now)
	episode := "ending"
	if ended {
		episode = "ended"
	}
	key := "domain-certificate-" + episode + ":" + row.ID + ":" + ends.UTC().Format(time.RFC3339)
	return w.tellHolders(ctx, row, key, func(address, link string) transactionalmail.Message {
		return renewalMessage(w.wc.Mail, address, row.Hostname, CertificateFailureMessage(code), link, ends, ended, row.OwnerTeamID.Valid)
	})
}

// tellVerificationLost mails that a verified domain's record is gone, so its tunnels are not served. The key names the
// last check that found the record, so a later loss is told again and a second look at this one is not.
func (w *Worker) tellVerificationLost(ctx context.Context, row dbsqlc.WorkspaceDomain, name, value string) error {
	if !w.wc.Mail.Enabled() {
		return nil
	}
	key := "domain-unverified:" + row.ID + ":" + row.DnsLastCheckedAt.Time.UTC().Format(time.RFC3339Nano)
	return w.tellHolders(ctx, row, key, func(address, link string) transactionalmail.Message {
		return lostMessage(w.wc.Mail, address, row.Hostname, name, value, link, row.OwnerTeamID.Valid)
	})
}

// tellHolders queues one mail, once per key, to the domain's personal owner or to the owners and admins of the team
// that holds it. link opens the domain page in that workspace.
func (w *Worker) tellHolders(ctx context.Context, row dbsqlc.WorkspaceDomain, key string, compose func(address, link string) transactionalmail.Message) error {
	query, id, workspace := `SELECT u.id,u.primary_email FROM users u
 WHERE u.id=$1 AND u.status='active' AND u.email_verified AND u.primary_email<>''`, row.AccountID.String, "personal"
	if row.OwnerTeamID.Valid {
		query, id, workspace = `SELECT u.id,u.primary_email FROM teams t JOIN team_members m ON m.team_id=t.team_id AND m.active
 JOIN users u ON u.id=m.account_id WHERE t.team_id=$1 AND t.deleted_at IS NULL
 AND team_role_allows(CASE WHEN t.owner_account=m.account_id THEN 'owner' ELSE m.role END,'members.manage')
 AND u.status='active' AND u.email_verified AND u.primary_email<>'' ORDER BY u.id LIMIT 64`, row.OwnerTeamID.String, row.OwnerTeamID.String
	}
	link := strings.TrimRight(w.wc.Mail.ConsoleOrigin, "/") + "/network/domains?workspace=" + url.QueryEscape(workspace) + "#domains"
	return w.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		rows, err := tx.Query(ctx, query, id)
		if err != nil {
			return err
		}
		type recipient struct{ id, address string }
		var recipients []recipient
		for rows.Next() {
			var r recipient
			if err := rows.Scan(&r.id, &r.address); err != nil {
				rows.Close()
				return err
			}
			recipients = append(recipients, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range recipients {
			if _, err := transactionalmail.EnqueueOnceTx(ctx, tx, key+":"+r.id, compose(r.address, link)); err != nil {
				return err
			}
		}
		return nil
	})
}

func renewalMessage(policy config.TransactionalMail, address, hostname, reason, link string, ends time.Time, ended, team bool) transactionalmail.Message {
	subject := "Paperboat: the certificate for " + hostname + " could not be renewed"
	heading := "Certificate renewal failed"
	until := fmt.Sprintf("It works until %s. After that, browsers refuse every address under %s.", transactionalmail.Time(ends), hostname)
	if ended {
		subject, heading = "Paperboat: the certificate for "+hostname+" has ended", "Certificate ended"
		until = fmt.Sprintf("It ended on %s. Browsers now refuse every address under %s.", transactionalmail.Time(ends), hostname)
	}
	return transactionalmail.Compose(policy, address, subject, transactionalmail.Content{
		Heading: heading,
		Paragraphs: []string{
			fmt.Sprintf("The certificate for %s and the names under it could not be renewed. %s", hostname, reason),
			until,
			"Check that the domain's DNS records are still in place and that no CAA record blocks Let's Encrypt. The renewal is tried again automatically.",
		},
		Button: &transactionalmail.Button{Label: "Open the domain", URL: link},
		Why:    whyHolder(team),
	})
}

func lostMessage(policy config.TransactionalMail, address, hostname, name, value, link string, team bool) transactionalmail.Message {
	return transactionalmail.Compose(policy, address, "Paperboat: "+hostname+" is no longer verified", transactionalmail.Content{
		Heading: "Domain no longer verified",
		Paragraphs: []string{
			fmt.Sprintf("The verification record for %s is missing or wrong. Tunnels under %s are not served until it is back.", hostname, hostname),
			"Add this record where the domain's DNS is managed. Paperboat checks again by itself and serves the tunnels again when the record is there.",
		},
		Details: []transactionalmail.Detail{{Label: "Type", Value: "CNAME"}, {Label: "Name", Value: name}, {Label: "Value", Value: value}},
		Button:  &transactionalmail.Button{Label: "Open the domain", URL: link},
		Why:     whyHolder(team),
	})
}

func whyHolder(team bool) string {
	if team {
		return "You got this because you are an owner or admin of the team that holds this domain."
	}
	return "You got this because this domain is yours."
}
