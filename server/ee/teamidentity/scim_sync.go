package teamidentity

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// The sync makes a team's members equal to what its provider said over SCIM. It reads the whole state each time, so that
// repeated, reordered and half-sent requests cannot leave the team wrong; whoever is deactivated or deleted leaves at once,
// in the request itself (departTx).

const (
	// scimBatch is how many people one transaction adds or changes.
	scimBatch = 100

	reasonDeactivated = "deactivated at the company"
	reasonDeleted     = "removed at the company"
	reasonNoGroup     = teams.ReasonNoGroup
)

// scimWantedSQL is who team $1 should have by its provider, and with which role: the highest of the mapped groups, or NULL.
const scimWantedSQL = `WITH wanted AS (SELECT u.id,u.email,r.role FROM team_scim_users u JOIN teams t ON t.team_id=u.team_id
 LEFT JOIN LATERAL (SELECT g.role FROM team_scim_members m JOIN team_directory_group_roles g ON g.team_id=m.team_id AND g.group_id=m.group_id
  WHERE m.team_id=u.team_id AND m.user_id=u.id ORDER BY array_position(ARRAY['admin','billing','auditor','member'],g.role) LIMIT 1) r ON true
 WHERE u.team_id=$1 AND u.active AND (r.role IS NOT NULL OR NOT t.directory_mapped_only))`

// scimDueSQL is what differs: people to add or invite, and members whose role or link is another one. The owner is never
// touched, and who was in the team before the provider listed them keeps their role until a mapped group gives one. Somebody who left the team or declined is not asked again until the provider lists them anew. account is the person's,
// where they are known here: by the link, as somebody the provider had taken out, by their company sign-in to this team, or as a
// member with that address. An address alone finds no account outside the team; it gets an invitation, which its person accepts
// by signing in. Somebody listed twice counts once, with the higher role.
var scimDueSQL = scimWantedSQL + `, due AS (SELECT DISTINCT ON (coalesce(nullif(a.account,''),w.email)) w.id,w.email,w.role,a.account,m.account_id IS NOT NULL AS member,
  EXISTS(SELECT 1 FROM team_invitations i WHERE i.team_id=$1 AND i.recipient_email=w.email AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND i.expires_at>now()) AS invited,
  d.direct
 FROM wanted w JOIN teams t ON t.team_id=$1 CROSS JOIN LATERAL (SELECT coalesce(
   (SELECT l.account_id FROM team_members l WHERE l.team_id=$1 AND l.active AND l.directory_user_id=w.id),
   (SELECT l.account_id FROM team_members l JOIN users c ON c.id=l.account_id AND c.status='active' WHERE l.team_id=$1 AND l.directory_returns=w.id LIMIT 1),
   (SELECT i.account_id FROM team_company_identities i JOIN users c ON c.id=i.account_id AND c.status='active' WHERE i.team_id=$1 AND lower(i.email)=w.email
     AND (EXISTS(SELECT 1 FROM team_oidc_providers p WHERE p.team_id=$1 AND p.live AND p.issuer=i.issuer) OR EXISTS(SELECT 1 FROM team_members l WHERE l.team_id=$1 AND l.account_id=i.account_id AND l.active))
    ORDER BY i.signed_in_at DESC LIMIT 1),
   (SELECT u.id FROM users u JOIN team_members l ON l.team_id=$1 AND l.account_id=u.id AND l.active WHERE u.primary_email=w.email AND u.status='active' AND ` + teams.AddressCountsSQL("$1") + ` ORDER BY u.created_at LIMIT 1),'') AS account) a
 CROSS JOIN LATERAL (SELECT a.account<>'' AND EXISTS(SELECT 1 FROM team_sso_domains o WHERE o.team_id=$1 AND o.domain=split_part(w.email,'@',2)) AS direct) d
 LEFT JOIN team_members m ON m.team_id=$1 AND m.account_id=a.account AND m.active
 WHERE w.email<>'' AND a.account<>t.owner_account AND CASE WHEN m.account_id IS NOT NULL
  THEN (m.directory_user_id IS DISTINCT FROM w.id OR CASE WHEN w.role IS NULL THEN m.role<>'member' AND NOT m.directory_role_kept ELSE m.role<>w.role OR m.directory_role_kept END)
   AND NOT (m.directory_user_id IS NOT NULL AND m.directory_user_id<>w.id AND EXISTS(SELECT 1 FROM wanted o WHERE o.id=m.directory_user_id))
  ELSE NOT EXISTS(SELECT 1 FROM team_members p WHERE p.team_id=$1 AND NOT p.active AND p.directory_user_id=w.id)
   AND NOT EXISTS(SELECT 1 FROM team_invitations i WHERE i.team_id=$1 AND i.directory_user_id=w.id AND i.recipient_account IS NOT NULL AND i.cancelled_at IS NOT NULL AND i.accepted_at IS NULL)
   AND (d.direct OR NOT EXISTS(SELECT 1 FROM team_invitations i WHERE i.team_id=$1 AND i.recipient_email=w.email AND i.accepted_at IS NULL AND i.cancelled_at IS NULL
    AND (i.directory_user_id IS NULL OR i.directory_user_id=w.id AND i.role=coalesce(w.role,'member') AND i.expires_at>now()+interval '2 days')))
  END ORDER BY coalesce(nullif(a.account,''),w.email),array_position(ARRAY['admin','billing','auditor','member'],w.role),w.id)`

// listedAnewSQL is whether the member linked to id $2, whom the provider no longer gives the team, is one whom it gives under
// another id, exactly as scimDueSQL finds them. That is asked only when an address fits: it looks at everybody.
var listedAnewSQL = scimDueSQL + ` SELECT CASE WHEN EXISTS(SELECT 1 FROM wanted w JOIN team_members m ON m.team_id=$1 AND m.active AND m.directory_user_id=$2 JOIN users u ON u.id=m.account_id
  WHERE w.email<>'' AND (w.email=u.primary_email OR EXISTS(SELECT 1 FROM team_company_identities i WHERE i.team_id=$1 AND i.account_id=m.account_id AND lower(i.email)=w.email)))
 THEN EXISTS(SELECT 1 FROM due d JOIN team_members m ON m.team_id=$1 AND m.account_id=d.account AND m.active AND m.directory_user_id=$2) ELSE false END`

// syncSCIM is the part of a worker tick that brings a bounded number of teams up to date; each also once a day, which renews
// its open invitations.
func (s *Service) syncSCIM(ctx context.Context) error {
	rows, err := s.db.Pool().Query(ctx, `SELECT s.team_id FROM paperboat.team_scim s JOIN paperboat.teams t USING(team_id)
	 WHERE t.deleted_at IS NULL AND NOT EXISTS(SELECT 1 FROM paperboat.team_google_directory g WHERE g.team_id=s.team_id AND (g.read_at IS NULL OR g.mapped_at>g.read_at))
	  AND (s.revision<>s.synced_revision OR s.synced_at<now()-interval '1 day') AND (s.retry_after IS NULL OR s.retry_after<=now())
	 ORDER BY s.synced_at NULLS FIRST LIMIT 5`)
	if err != nil {
		return err
	}
	due, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var errs []error
	for _, team := range due {
		if err := s.SyncSCIM(ctx, team); err != nil {
			errs = append(errs, fmt.Errorf("sync team %s: %w", team, err))
		}
	}
	return errors.Join(errs...)
}

// SyncSCIM brings one team up to date.
func (s *Service) SyncSCIM(ctx context.Context, team string) error {
	var revision int64
	err := s.db.Pool().QueryRow(ctx, `SELECT revision FROM paperboat.team_scim WHERE team_id=$1`, team).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Leaving comes first: it never waits for a seat or a plan.
	err = s.departSCIM(ctx, team)
	if err == nil {
		err = s.admitSCIM(ctx, team)
	}
	if err == nil { // who came in or was linked just now is in the groups that the policy names
		err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.LockFor(ctx, tx, team); err != nil {
				return err
			}
			return s.groupsChangedTx(ctx, tx, team)
		})
	}
	var problem *string
	if err != nil {
		text := "The last sync did not finish. It is tried again in a minute."
		if errors.Is(err, ErrNeedsPlan) {
			text = "Nobody is added until the team has a paid plan again."
		} else if errors.Is(err, errSeats) {
			text = "The seats for new people could not be bought. Check the card in Billing; it is tried again within an hour."
		}
		_, _ = s.db.Pool().Exec(context.WithoutCancel(ctx), `UPDATE paperboat.team_scim SET sync_error=$2,retry_after=now()+make_interval(secs=>$3) WHERE team_id=$1`, team, text, syncRetryBackoff.Seconds())
		s.failed(ctx, team, logDirectory, text)
		return err
	}
	var unusable int
	if err = s.db.Pool().QueryRow(ctx, `SELECT count(*) FROM paperboat.team_scim_users WHERE team_id=$1 AND active AND email=''`, team).Scan(&unusable); err != nil {
		return err
	}
	if unusable > 0 {
		text := fmt.Sprintf("%d people have no usable email address at your provider and were not added.", unusable)
		problem = &text
	}
	_, err = s.db.Pool().Exec(ctx, `UPDATE paperboat.team_scim SET synced_revision=$2,synced_at=now(),sync_error=$3,retry_after=NULL WHERE team_id=$1`, team, revision, problem)
	if err == nil {
		s.works(ctx, team, logDirectory)
	}
	return err
}

// departSCIM removes, one by one, whom the provider no longer gives the team. Each in a transaction of their own: a removal
// locks what the person's machines keep writing, so a whole department at once would lose to one of them on every try.
func (s *Service) departSCIM(ctx context.Context, team string) error {
	rows, err := s.db.Pool().Query(ctx, `SELECT m.directory_user_id FROM paperboat.team_members m JOIN paperboat.team_scim s USING(team_id) WHERE m.team_id=$1 AND m.active AND m.directory_user_id IS NOT NULL ORDER BY 1`, team)
	if err != nil {
		return err
	}
	linked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(linked) == 0 {
		return errors.Join(err, s.forgetSCIM(ctx, team))
	}
	var gone []string
	if err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		rows, err := tx.Query(ctx, scimWantedSQL+` SELECT id FROM unnest($2::text[]) id WHERE NOT EXISTS(SELECT 1 FROM wanted w WHERE w.id=id.id) ORDER BY id`, team, linked)
		if err == nil {
			gone, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		return err
	}); err != nil {
		return err
	}
	var errs []error
	for _, id := range gone {
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.LockFor(ctx, tx, team); err != nil {
				return err
			}
			// The state may be another one by now.
			var on, wanted bool
			reason := reasonNoGroup
			if err := tx.QueryRow(ctx, scimWantedSQL+` SELECT EXISTS(SELECT 1 FROM team_scim WHERE team_id=$1),EXISTS(SELECT 1 FROM wanted WHERE id=$2),
			 CASE WHEN NOT EXISTS(SELECT 1 FROM team_scim_users WHERE team_id=$1 AND id=$2) THEN $3 WHEN EXISTS(SELECT 1 FROM team_scim_users WHERE team_id=$1 AND id=$2 AND NOT active) THEN $4 ELSE $5 END`,
				team, id, reasonDeleted, reasonDeactivated, reasonNoGroup).Scan(&on, &wanted, &reason); err != nil || !on || wanted {
				return err
			}
			// Listed anew under another id, as after deleting and making them again: admitSCIM links them to that one.
			var listed bool
			if err := tx.QueryRow(ctx, listedAnewSQL, team, id).Scan(&listed); err != nil || listed {
				return err
			}
			return departTx(ctx, tx, team, id, "", reason)
		}); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", id, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(append(errs, s.forgetSCIM(ctx, team))...)
}

// forgetSCIM ends the invitations of people the provider no longer gives the team, or gives with another address now. Who had left by themselves and is gone
// there too starts afresh when the provider lists them again.
func (s *Service) forgetSCIM(ctx context.Context, team string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockFor(ctx, tx, team); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, scimWantedSQL+` UPDATE team_invitations i SET cancelled_at=now() FROM team_scim s WHERE s.team_id=$1 AND i.team_id=$1 AND i.directory_user_id IS NOT NULL
		 AND i.accepted_at IS NULL AND i.cancelled_at IS NULL AND NOT EXISTS(SELECT 1 FROM wanted w WHERE w.id=i.directory_user_id AND w.email=i.recipient_email)`, team); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, scimWantedSQL+` UPDATE team_members m SET directory_user_id=NULL FROM team_scim s WHERE s.team_id=$1 AND m.team_id=$1 AND NOT m.active AND m.directory_user_id IS NOT NULL
		 AND NOT EXISTS(SELECT 1 FROM wanted w WHERE w.id=m.directory_user_id)`, team)
		return err
	})
}

// departTx takes the person with the provider's id out of the team, with everything that ends when somebody leaves. With an
// address it also finds a member the sync has not linked yet. The owner stays, which is recorded.
func departTx(ctx context.Context, tx *db.Tx, team, id, email, reason string) error {
	if _, err := tx.Exec(ctx, `UPDATE team_invitations SET cancelled_at=now() WHERE team_id=$1 AND directory_user_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, team, id); err != nil {
		return err
	}
	var account string
	err := tx.QueryRow(ctx, `SELECT m.account_id FROM team_members m JOIN users u ON u.id=m.account_id WHERE m.team_id=$1 AND m.active AND (m.directory_user_id=$2 OR m.directory_user_id IS NULL AND $3<>''
	 AND (u.primary_email=$3 AND `+teams.AddressCountsSQL("$1")+` OR EXISTS(SELECT 1 FROM team_company_identities i WHERE i.team_id=$1 AND i.account_id=m.account_id AND lower(i.email)=$3)))
	 ORDER BY m.directory_user_id=$2 DESC NULLS LAST LIMIT 1`, team, id, email).Scan(&account)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = teams.DeprovisionMemberTx(ctx, tx, team, account, reason); err != nil {
		return err
	}
	// Who comes back at the provider comes back here.
	tag, err := tx.Exec(ctx, `UPDATE team_members SET directory_user_id=NULL,directory_returns=$3 WHERE team_id=$1 AND account_id=$2 AND NOT active`, team, account, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 { // not the owner, who stays
		if err = leftTx(ctx, tx, team); err != nil {
			return err
		}
	}
	return teams.AdvanceTx(ctx, tx, team)
}

var errSeats = errors.New("the seats for new people could not be bought")

type scimPerson struct {
	id, email, role, account string // role is empty where no mapped group gives one
	member, direct           bool
}

// admitSCIM adds, invites and changes people, after buying the seats that are missing. By itself the sync adds only accounts
// in a domain the team proved; anybody else gets an invitation to accept.
func (s *Service) admitSCIM(ctx context.Context, team string) error {
	var due, joining, used int
	var owner string
	var paid bool
	if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		return tx.QueryRow(ctx, scimDueSQL+` SELECT (SELECT count(*) FROM due),(SELECT count(*) FROM due WHERE NOT member AND NOT invited),
		 (SELECT count(*) FROM team_members WHERE team_id=$1 AND active)+(SELECT count(*) FROM team_invitations WHERE team_id=$1 AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at>now()),
		 owner_account,team_paid_entitled(team_id) FROM teams WHERE team_id=$1`, team).Scan(&due, &joining, &used, &owner, &paid)
	}); err != nil || due == 0 {
		return err
	}
	if joining > 0 {
		if !paid {
			return ErrNeedsPlan
		}
		if s.seats != nil { // bought as the owner, like every seat a directory needs
			if err := s.seats.EnsureSeats(ctx, owner, team, used+joining); err != nil {
				return errors.Join(errSeats, err)
			}
		}
	}
	for after, more := "", true; more; {
		var people []scimPerson
		if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.LockFor(ctx, tx, team); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, scimDueSQL+` SELECT id,email,coalesce(role,''),account,member,direct FROM due WHERE id>$2 ORDER BY id LIMIT $3`, team, after, scimBatch)
			if err != nil {
				return err
			}
			if people, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (p scimPerson, err error) {
				return p, row.Scan(&p.id, &p.email, &p.role, &p.account, &p.member, &p.direct)
			}); err != nil {
				return err
			}
			changed := false
			for _, p := range people {
				did, err := s.admitTx(ctx, tx, team, p)
				if err != nil {
					return err
				}
				changed = changed || did
			}
			if !changed {
				return nil
			}
			if joining > 0 && s.seats != nil {
				if err := teams.SeatsCoverTx(ctx, tx, team); err != nil {
					return err
				}
			}
			// With the membership, not after the last batch: a deny on a group holds from the first moment.
			if err := s.groupsChangedTx(ctx, tx, team); err != nil {
				return err
			}
			return teams.AdvanceTx(ctx, tx, team)
		}); err != nil {
			return err
		}
		if more = len(people) == scimBatch; more {
			after = people[len(people)-1].id
		}
	}
	return nil
}

func (s *Service) admitTx(ctx context.Context, tx *db.Tx, team string, p scimPerson) (bool, error) {
	if !p.member && !p.direct {
		return teams.HoldDirectoryInvitationTx(ctx, tx, team, p.email, cmp.Or(p.role, "member"), p.id, s.invitationLifetime, s.mail)
	}
	did, err := teams.ProvisionMemberTx(ctx, tx, team, p.account, p.role, p.id, "")
	if err != nil || !did {
		return did, err
	}
	// An invitation held until now is settled by the membership.
	_, err = tx.Exec(ctx, `UPDATE team_invitations SET recipient_account=$3,accepted_at=now() WHERE team_id=$1 AND directory_user_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, team, p.id, p.account)
	return true, err
}
