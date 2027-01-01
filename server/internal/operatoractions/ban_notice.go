package operatoractions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/links"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// noticeBannedTx tells the person whose account (or the owner whose team) was banned what happened, why and how to
// appeal. It is queued in the ban's transaction under the ban's id, so a replay never mails twice.
func (s *Service) noticeBannedTx(ctx context.Context, tx *db.Tx, account, banID, subject, reason string) error {
	var address string
	err := tx.QueryRow(ctx, `SELECT primary_email FROM users WHERE id=$1 AND email_verified AND primary_email<>''`, account).Scan(&address)
	if operatorNoRowsOnly(err) {
		return nil
	}
	if err != nil {
		return err
	}
	to, err := links.Read(ctx, tx)
	if err != nil {
		return err
	}
	message := bannedMessage(s.mail, to.SupportEmail, address, subject, reason, banID, s.ownAccounts)
	_, err = transactionalmail.EnqueueOnceTx(ctx, tx, boundedMailID("account-banned:"+banID), message)
	return err
}

func (s *Service) noticeBannedTeamTx(ctx context.Context, tx *db.Tx, team, banID, subject, reason string) error {
	rows, err := tx.Query(ctx, `SELECT u.id,u.primary_email FROM paperboat.team_member_ids_with_permission($1,'settings.manage') recipient(account_id)
 JOIN paperboat.users u ON u.id=recipient.account_id WHERE u.email_verified AND u.primary_email<>'' ORDER BY u.id`, team)
	if err != nil {
		return err
	}
	type recipient struct{ account, address string }
	var list []recipient
	for rows.Next() {
		var r recipient
		if err := rows.Scan(&r.account, &r.address); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	to, err := links.Read(ctx, tx)
	if err != nil {
		return err
	}
	for _, r := range list {
		message := bannedTeamMessage(s.mail, to.SupportEmail, r.address, subject, reason, banID, s.ownAccounts)
		if _, err := transactionalmail.EnqueueOnceTx(ctx, tx, boundedMailID("team-banned:"+banID+":"+r.account), message); err != nil {
			return err
		}
	}
	return nil
}

func boundedMailID(id string) string {
	if len(id) <= 256 {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return "notice:" + hex.EncodeToString(sum[:])
}

func bannedMessage(policy config.TransactionalMail, support, address, subject, reason, banID string, ownAccounts bool) transactionalmail.Message {
	return composeBannedMessage(policy, support, address, subject, reason, banID, "You got this because the ban applies to your account.", ownAccounts)
}

func bannedTeamMessage(policy config.TransactionalMail, support, address, subject, reason, banID string, ownAccounts bool) transactionalmail.Message {
	return composeBannedMessage(policy, support, address, subject, reason, banID, "You got this because you are an owner or admin of the banned team.", ownAccounts)
}

func composeBannedMessage(policy config.TransactionalMail, support, address, subject, reason, banID, why string, ownAccounts bool) transactionalmail.Message {
	appeal := "reply to this email"
	if support != "" {
		appeal = "write to " + support
	}
	lead := fmt.Sprintf("Paperboat banned %s because it broke the Terms of Service or the Acceptable Use Policy.", subject)
	if ownAccounts {
		lead = fmt.Sprintf("Paperboat banned %s.", subject)
	}
	return transactionalmail.Compose(policy, address, "Paperboat: "+subject+" was banned", transactionalmail.Content{
		Heading: subject + " was banned",
		Paragraphs: []string{
			lead + " Sign-in sessions and tokens ended, machines can no longer connect, and public links stopped. Your data is kept.",
			fmt.Sprintf("Reason: %s. Reference for an appeal: %s.", strings.TrimSuffix(reason, "."), banID),
			fmt.Sprintf("If you think we got it wrong, %s and quote that reference. A person reviews every appeal, and we restore what we blocked if it was a mistake.", appeal),
		},
		Why: why,
	})
}
