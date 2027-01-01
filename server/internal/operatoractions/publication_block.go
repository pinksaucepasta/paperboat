// Package operatoractions executes the operator's mutating actions: banning or unbanning accounts and
// teams, disabling or enabling tunnels, and blocking or unblocking a
// publication. Execute requires an idempotency key and a reason, writes the audit record in the same
// transaction as the change, and can notify the owner by mail when a takedown applies.
package operatoractions

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/links"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
)

// publicationAction takes one hostname down for violating the acceptable use policy, or restores it
// (edge abuse plan 3.6.3). The server then withholds the name's ingress decisions and lists it in
// every edge snapshot, so the edge answers the takedown page without contacting the origin. The row
// stays after an unblock (evidence and history); revision is 1 for a name never blocked, else the
// row's version. A block mails the owning account once per version.
func (s *Service) publicationAction(ctx context.Context, tx *db.Tx, actorID, target, reason string, block bool, input Input, out *Result) error {
	host := strings.ToLower(strings.TrimSuffix(target, "."))
	if !publicationHostPattern.MatchString(host) {
		return ErrInvalid
	}
	var blocked, legal bool
	var version int64
	err := tx.QueryRow(ctx, `SELECT blocked,legal,version FROM publication_blocks WHERE hostname=$1 FOR UPDATE`, host).Scan(&blocked, &legal, &version)
	switch {
	case operatorNoRowsOnly(err):
		if !block {
			return ErrNotFound
		}
		if input.Revision != 1 {
			return ErrConflict
		}
		version = 1
		if _, err = tx.Exec(ctx, `INSERT INTO publication_blocks(hostname,blocked,legal,reason,account_id) VALUES($1,true,$2,$3,$4)`, host, input.Legal, reason, ownerAccountTx(ctx, tx, host)); err != nil {
			return err
		}
	case err != nil:
		return err
	case input.Revision != version:
		return ErrConflict
	case blocked == block && (!block || legal == input.Legal):
		// Already in the wanted state: the result repeats it.
	default:
		version++
		if _, err = tx.Exec(ctx, `UPDATE publication_blocks SET blocked=$2,legal=$3,reason=coalesce(nullif($4,''),reason),version=$5,updated_at=now() WHERE hostname=$1`, host, block, block && input.Legal, reason, version); err != nil {
			return err
		}
	}
	state := "active"
	var targets []audit.Target
	if block {
		state = "blocked"
		reference := host
		if !s.ownAccounts && input.ReportID != "" {
			reference = input.ReportID
			// The open abuse report about this hostname that the block names is answered by it.
			marked, err := tx.Exec(ctx, `UPDATE abuse_reports SET status='actioned', triaged_by=$3, triaged_at=now(), triage_note='Hostname blocked.'
 WHERE id=$1 AND hostname=$2 AND status='open'`, input.ReportID, host, actorID)
			if err != nil {
				return err
			}
			if marked.RowsAffected() == 1 {
				targets = append(targets, audit.Target{Type: "abuse_report", ID: input.ReportID})
			}
		}
		if err = s.noticeBlockedTx(ctx, tx, host, reason, reference, version); err != nil {
			return err
		}
	}
	*out = Result{ResourceID: host, State: state, Version: version, name: host, targets: targets}
	return nil
}

// publicationHostPattern is a DNS name: the host reaches a mail Subject and the edge snapshot, so no other character gets in.
var publicationHostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// ownerAccountTx is the account serving hostname, or nil when no live tunnel route holds it.
func ownerAccountTx(ctx context.Context, tx *db.Tx, host string) any {
	var account string
	if err := tx.QueryRow(ctx, `SELECT e.account_id FROM endpoint_routes r JOIN endpoints e ON e.id=r.endpoint_id
WHERE r.hostname=$1 ORDER BY (e.desired_state='active') DESC, e.updated_at DESC LIMIT 1`, host).Scan(&account); err != nil {
		return nil
	}
	return account
}

// noticeBlockedTx mails the owning account that its address was taken down, once per block version.
func (s *Service) noticeBlockedTx(ctx context.Context, tx *db.Tx, host, reason, reference string, version int64) error {
	var creator, team string
	err := tx.QueryRow(ctx, `SELECT coalesce(b.account_id,''),coalesce(route.owner_team_id,'')
FROM paperboat.publication_blocks b
LEFT JOIN LATERAL (
 SELECT e.owner_team_id FROM paperboat.endpoint_routes r JOIN paperboat.endpoints e ON e.id=r.endpoint_id
 WHERE r.hostname=b.hostname ORDER BY (e.desired_state='active') DESC,e.updated_at DESC LIMIT 1
) route ON true WHERE b.hostname=$1`, host).Scan(&creator, &team)
	if operatorNoRowsOnly(err) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `WITH recipients(account_id) AS (
 SELECT $1::text WHERE $2=''
 UNION SELECT recipient.account_id FROM paperboat.team_member_ids_with_permission($2,'settings.manage') recipient(account_id)
 UNION SELECT m.account_id FROM paperboat.team_members m JOIN paperboat.teams t ON t.team_id=m.team_id AND t.deleted_at IS NULL
 JOIN paperboat.users active ON active.id=m.account_id AND active.status='active'
  WHERE $2<>'' AND m.team_id=$2 AND m.account_id=$1 AND m.active
)
SELECT u.id,u.primary_email FROM recipients r JOIN paperboat.users u ON u.id=r.account_id
WHERE u.status='active' AND u.email_verified AND u.primary_email<>'' ORDER BY u.id`, creator, team)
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
		message := blockedMessage(s.mail, to.SupportEmail, r.address, host, reason, reference, team != "", s.ownAccounts)
		key := boundedMailID(fmt.Sprintf("publication-blocked:%s:%d:%s", host, version, r.account))
		if _, err := transactionalmail.EnqueueOnceTx(ctx, tx, key, message); err != nil {
			return err
		}
	}
	return nil
}

func blockedMessage(policy config.TransactionalMail, support, address, host, reason, reference string, team, ownAccounts bool) transactionalmail.Message {
	contact := "reply to this email"
	if support != "" {
		contact = "write to " + support
	}
	why := "You got this because the disabled address belongs to your account."
	if team {
		why = "You got this because you created this address or you are an owner or admin of the team that owns it."
	}
	lead := "This address was disabled because it broke the acceptable use policy."
	if ownAccounts {
		lead = "This address was disabled."
	}
	return transactionalmail.Compose(policy, address, "Paperboat: "+host+" was disabled", transactionalmail.Content{
		Heading: host + " was disabled",
		Paragraphs: []string{
			lead + " Visitors now see a notice instead of your app.",
			"Reason: " + reason,
			fmt.Sprintf("Reference: %s. If you think this is a mistake, %s with that reference.", reference, contact),
		},
		Why: why,
	})
}
