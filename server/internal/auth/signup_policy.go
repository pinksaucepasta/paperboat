package auth

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/ipblocks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/addrlimit"
)

// EmailAlreadyRegisteredError refuses a new provider identity whose canonical
// address (lowercased, +tag stripped) already belongs to an account, in any
// order: first sign-up wins (F13-07, user decision 2026-11-27). Existing is that
// account's exact address, the one to sign in with.
type EmailAlreadyRegisteredError struct{ Existing string }

func (e *EmailAlreadyRegisteredError) Error() string {
	return "An account with " + e.Existing + " already exists. Sign in with that address."
}

// Resolve verified provider identities before account creation. A known
// provider subject signs into its account; a new subject gets a new account
// unless its canonical address is taken (any spelling), which is refused. The canonical lock
// makes concurrent first-use aliases create at most one account.
func resolveProviderIdentity(ctx context.Context, tx *db.Tx, profile SignInProfile) (string, string, error) {
	canonical, err := emailpolicy.Normalize(ctx, tx, profile.Email)
	if err != nil {
		return "", "", err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,174))`, canonical); err != nil {
		return "", "", err
	}
	var id string
	err = tx.QueryRow(ctx, `SELECT u.id FROM paperboat.users u WHERE u.workos_subject=$1 OR EXISTS(
 SELECT 1 FROM paperboat.user_identities i WHERE i.user_id=u.id AND i.provider='workos' AND i.provider_subject=$1)
 ORDER BY u.id LIMIT 1`, profile.Subject).Scan(&id)
	if err == nil {
		// A known identity whose provider email now names another account's
		// address is refused, never given a duplicate or that address.
		// Only a change of address is checked, so legacy accounts that already
		// share a canonical address keep signing in through their own subject.
		var other bool
		var existing string
		if err = tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM paperboat.users WHERE id=$2 AND
 coalesce(canonical_email,paperboat.canonical_email_address(primary_email))=$1),
 coalesce((SELECT primary_email FROM paperboat.users WHERE id<>$2 AND
 (canonical_email=$1 OR paperboat.canonical_email_address(primary_email)=$1) ORDER BY (canonical_email=$1) DESC NULLS LAST,created_at,id LIMIT 1),'')`, canonical, id).Scan(&other, &existing); err != nil {
			return "", "", err
		}
		other = other && existing != ""
		if other && !profile.EmailVerified {
			return canonical, id, &SignInError{Reason: "email_not_verified"}
		}
		if other {
			return canonical, id, &EmailAlreadyRegisteredError{Existing: existing}
		}
		return canonical, id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	var existing string
	err = tx.QueryRow(ctx, `SELECT id,primary_email FROM paperboat.users WHERE canonical_email=$1 OR paperboat.canonical_email_address(primary_email)=$1
 ORDER BY (canonical_email=$1) DESC NULLS LAST,created_at,id LIMIT 1`, canonical).Scan(&id, &existing)
	if errors.Is(err, pgx.ErrNoRows) {
		return canonical, newID("user"), nil
	}
	if err != nil {
		return "", "", err
	}
	// F13-07: first sign-up wins. Any other spelling of the canonical address
	// (x after x+tag, x+1 after x+2, x+tag after x) is refused, naming the
	// existing account's exact address.
	// An unverified address must not learn whether an account exists.
	// canonical and id come back so the caller reports a ban first.
	if !profile.EmailVerified {
		return canonical, id, &SignInError{Reason: "email_not_verified"}
	}
	// A company made the account, and nobody signed in to it here yet: who proves the mailbox, letter for letter, is its
	// person (claimAccountTx). Another company's word is no proof.
	if profile.AuthenticationMethod == methodSSO {
		return canonical, id, &EmailAlreadyRegisteredError{Existing: existing}
	}
	tag, err := tx.Exec(ctx, `UPDATE paperboat.users SET workos_subject=$2 WHERE id=$1 AND workos_subject=id AND status='active' AND made_by_company IS NOT NULL AND primary_email=$3
 AND NOT EXISTS(SELECT 1 FROM paperboat.user_identities i WHERE i.user_id=$1 AND i.provider='workos')`, id, profile.Subject, strings.ToLower(strings.TrimSpace(profile.Email)))
	if err != nil {
		return "", "", err
	}
	if tag.RowsAffected() == 1 {
		return canonical, id, nil
	}
	// The existing account's id is returned with the refusal so the caller can
	// report a ban on it first; it is never used to sign in.
	return canonical, id, &EmailAlreadyRegisteredError{Existing: existing}
}

var (
	// ErrAccountExists: the address belongs to an account already, in any spelling.
	ErrAccountExists = errors.New("this address already has an account")
	// ErrRegistrationsOff and ErrNotOnList: the sign-in rules let nobody, or not this person, make an account.
	ErrRegistrationsOff = errors.New("this server takes only invited people")
	ErrNotOnList        = errors.New("this address is not on the list of who may make an account")
	// ErrRegistrationsFull: maxWaiting people wait for an admin already, or this network made maxWaitingFrom of them today.
	ErrRegistrationsFull = errors.New("too many people wait for approval")
	// ErrWaiting: the account is theirs, and an admin has to let them in first.
	ErrWaiting = errors.New("the account waits for approval")
)

// StatusWaiting is the users.status of somebody who made an account by themselves until an admin lets them in. Whatever acts for
// an account asks for the status active, so it is no session, token, team or machine.
const (
	StatusWaiting = "waiting"
	maxWaiting    = 1000
	// maxWaitingFrom is how many of them one network makes in a day (UTC), so that a stranger cannot take every place; an office
	// that signs up together stays far below it.
	maxWaitingFrom = 200
)

// NewAccount is a person who gets an account on a server with its own accounts.
type NewAccount struct {
	Email, Name string
	// Proven: the address is theirs, by a mail or by a provider the admin trusts for it.
	Proven bool
	// Invited: by a link or by a team. The registration rules do not apply, and only the team that invited them takes them in.
	Invited bool
	// Admitted: the rules let them sign up when they asked; the confirmed address only finishes that. Switching registrations
	// off still stops it.
	Admitted bool
	Method   string // password, link, or the provider
}

// JoinedTeam is the team a new person joined by itself.
type JoinedTeam struct {
	ID   string `json:"team_id"`
	Name string `json:"name"`
}

// MayRegister applies the rules to somebody without an invitation.
func MayRegister(rules signinrules.Rules, email string, proven bool, address string) error {
	switch {
	case rules.Registrations == signinrules.RegistrationsOff:
		return ErrRegistrationsOff
	case !rules.MayRegister(email, proven, address):
		return ErrNotOnList
	}
	return nil
}

// CheckRoom refuses one more person who would have to wait for approval.
func CheckRoom(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, rules signinrules.Rules) error {
	if rules.AutomaticApproval {
		return nil
	}
	var waiting int
	if err := q.QueryRow(ctx, `SELECT count(*) FROM paperboat.users WHERE status='waiting'`).Scan(&waiting); err != nil {
		return err
	}
	if waiting >= maxWaiting {
		return ErrRegistrationsFull
	}
	return nil
}

// CreateAccountTx is the one place where a server with its own accounts makes an account, whichever way the person came: the
// registration rules, the bans, one account per address, whether they wait for approval, and joining the team for new people. It takes the team's lock, so
// call it before anything else that locks teams.
func CreateAccountTx(ctx context.Context, tx *db.Tx, in NewAccount) (userID string, joined *JoinedTeam, err error) {
	rules, err := signinrules.Read(ctx, tx)
	if err != nil {
		return "", nil, err
	}
	status := "active"
	address := audit.ClientFrom(ctx).IP
	if err = ipblocks.Check(ctx, tx, address); err != nil {
		return "", nil, mapIPBlocked(err)
	}
	if !in.Invited {
		if err = MayRegister(rules, in.Email, in.Proven, address); err != nil && !(in.Admitted && errors.Is(err, ErrNotOnList)) {
			return "", nil, err
		}
		if !rules.AutomaticApproval {
			status = StatusWaiting
			if err = CheckRoom(ctx, tx, rules); err != nil {
				return "", nil, err
			}
		} else if rules.JoinTeamID != "" && in.Proven {
			if err = teams.LockTeam(ctx, tx, rules.JoinTeamID); err != nil {
				return "", nil, err
			}
		}
	}
	canonical, err := emailpolicy.Normalize(ctx, tx, in.Email)
	if err != nil {
		return "", nil, err
	}
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,174))`, canonical); err != nil {
		return "", nil, err
	}
	userID = newID("user")
	if err = checkNotBanned(ctx, tx, userID, canonical, userID); err != nil {
		return "", nil, err
	}
	var taken bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE canonical_email=$1 OR paperboat.canonical_email_address(primary_email)=$1)`, canonical).Scan(&taken); err != nil {
		return "", nil, err
	}
	if taken {
		return "", nil, ErrAccountExists
	}
	if status == StatusWaiting {
		// Only accounts that are made count: a refusal rolls its own count back. The row is named by the end of its day, because
		// every other counter in this table deletes rows older than a minute.
		now := time.Now().UTC()
		made, err := tx.Queries().TakeAuthRateLimit(ctx, dbsqlc.TakeAuthRateLimitParams{BucketKey: "sign-up-waiting:from:" + addrlimit.Key(address),
			RateWindow: now.Truncate(24 * time.Hour).Add(24 * time.Hour), Cutoff: now.Add(-time.Minute)})
		if err != nil {
			return "", nil, err
		}
		if made > maxWaitingFrom {
			return "", nil, ErrRegistrationsFull
		}
	}
	// The account is its own sign-in subject: no provider stands behind it.
	if _, err = tx.Exec(ctx, `INSERT INTO users(id,workos_subject,primary_email,canonical_email,email_verified,display_name,status) VALUES($1,$1,$2,$3,$4,$5,$6)`,
		userID, strings.ToLower(strings.TrimSpace(in.Email)), canonical, in.Proven, in.Name, status); err != nil {
		return "", nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO user_credentials(user_id,joins_team) VALUES($1,$2)`, userID, !in.Invited); err != nil {
		return "", nil, err
	}
	if err = audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "user.registered", ResourceType: "user", ResourceID: userID,
		IdempotencyKey: "user.registered:" + userID, Metadata: map[string]any{"method": in.Method, "invited": in.Invited}}); err != nil {
		return "", nil, err
	}
	if in.Proven && !in.Invited && status == "active" {
		joined, err = joinChosenTeamTx(ctx, tx, rules, userID)
	}
	return userID, joined, err
}

// joinChosenTeamTx puts a new person with a confirmed address into the team for new people, once.
func joinChosenTeamTx(ctx context.Context, tx *db.Tx, rules signinrules.Rules, userID string) (*JoinedTeam, error) {
	tag, err := tx.Exec(ctx, `UPDATE user_credentials SET joins_team=false WHERE user_id=$1 AND joins_team`, userID)
	if err != nil || tag.RowsAffected() == 0 || rules.JoinTeamID == "" {
		return nil, err
	}
	name, ok, err := teams.JoinNewAccountTx(ctx, tx, userID, rules.JoinTeamID)
	if err != nil || !ok {
		return nil, err
	}
	return &JoinedTeam{ID: rules.JoinTeamID, Name: name}, nil
}

// ApproveTx lets in somebody who waits; false: they do not wait. invited: an invitation did it, so only the team that invited them
// takes them in. Like CreateAccountTx it takes the team's lock.
func ApproveTx(ctx context.Context, tx *db.Tx, userID string, invited bool) (bool, error) {
	rules, err := signinrules.Read(ctx, tx)
	if err != nil {
		return false, err
	}
	if rules.JoinTeamID != "" && !invited {
		if err = teams.LockTeam(ctx, tx, rules.JoinTeamID); err != nil {
			return false, err
		}
	}
	var proven bool
	err = tx.QueryRow(ctx, `UPDATE users SET status='active',updated_at=now(),version=version+1 WHERE id=$1 AND status='waiting' RETURNING email_verified`, userID).Scan(&proven)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if invited {
		_, err = tx.Exec(ctx, `UPDATE user_credentials SET joins_team=false WHERE user_id=$1`, userID)
	} else if proven {
		_, err = joinChosenTeamTx(ctx, tx, rules, userID)
	}
	return err == nil, err
}

// ConfirmAddressTx notes that the account's address is theirs, and lets a new person join the team for new people now, or with
// their approval.
func ConfirmAddressTx(ctx context.Context, tx *db.Tx, userID string) (*JoinedTeam, error) {
	rules, err := signinrules.Read(ctx, tx)
	if err != nil {
		return nil, err
	}
	if rules.JoinTeamID != "" {
		if err = teams.LockTeam(ctx, tx, rules.JoinTeamID); err != nil {
			return nil, err
		}
	}
	var active bool
	err = tx.QueryRow(ctx, `UPDATE users SET email_verified=true,updated_at=now(),version=version+1 WHERE id=$1 AND NOT email_verified RETURNING status='active'`, userID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil || !active {
		return nil, err
	}
	return joinChosenTeamTx(ctx, tx, rules, userID)
}
