package operator

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/signinlinks"
	"github.com/pinksaucepasta/paperboat/server/internal/signinrules"
)

// Person is a customer as the lists name them: by name and email, with the id only to open their page.
type Person struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

// Account is one user in the list.
type Account struct {
	ID           string `json:"id"`
	PrimaryEmail string `json:"primary_email"`
	DisplayName  string `json:"display_name"`
	Status       string `json:"status"` // active, waiting (for an admin to approve them), suspended (banned) or deleted
	Version      int64  `json:"version"`
	// Plan is the plan they pay for or were given now, empty for Free. BillingState is what Stripe says about it.
	Plan         string `json:"plan"`
	BillingState string `json:"billing_state"`
	Machines     int64  `json:"machines"`
	// LastSeenAt is the last time they used the console, the app or pb signed in.
	LastSeenAt time.Time `json:"last_seen_at"`
	CreatedAt  time.Time `json:"created_at"`
	// BanReason (the operator's reference) and BannedAt are set while an operator's ban is running.
	BanReason string     `json:"ban_reason,omitempty"`
	BannedAt  *time.Time `json:"banned_at,omitempty"`
	// Operator: they can open the admin panel, so they cannot be banned.
	Operator bool `json:"operator"`
}

type AccountPage = paging.Page[Account]

// AccountTeam is a team the user is in, with their role.
type AccountTeam struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// AccountRecord is one user's own page.
type AccountRecord struct {
	Account
	Billing *Billing      `json:"billing,omitempty"`
	Teams   []AccountTeam `json:"teams"`
	// EmailVerified: the address is theirs, by a mail, a provider or the admin.
	EmailVerified bool `json:"email_verified"`
	// OpenAbuseReports counts unanswered reports about addresses they serve now.
	OpenAbuseReports int64 `json:"open_abuse_reports"`
}

// planNow is the product a workspace row w pays for or was given now; empty is Free.
const planNow = `coalesce(CASE WHEN billing_workspace_paid_until(w)>now() THEN w.product_code END,'')`

// liveMachine is a machine that finished its setup and was not removed.
const liveMachine = `m.state IN ('online','offline','disconnected')`

const accountColumns = `u.primary_email,u.display_name,u.status,u.version,` + planNow + `,coalesce(w.state,'free'),
 (SELECT count(*) FROM user_machines m WHERE m.user_id=u.id AND m.owner_team_id IS NULL AND ` + liveMachine + `),
 greatest(u.created_at,(SELECT max(CASE WHEN s.revoked_at IS NULL THEN s.updated_at ELSE s.created_at END) FROM sessions s WHERE s.user_id=u.id),
  (SELECT max(coalesce(c.last_used_at,c.created_at)) FROM cli_client_sessions c WHERE c.user_id=u.id AND c.user_machine_id IS NULL)),
 u.created_at,coalesce(b.reason,''),b.banned_at,
 EXISTS(SELECT 1 FROM operator_accounts o WHERE o.user_id=u.id AND o.status='active')`
const accountJoins = ` LEFT JOIN billing_workspaces w ON w.user_id=u.id
 LEFT JOIN bans b ON b.subject_kind='user' AND b.subject_id=u.id AND b.lifted_at IS NULL`

func (v *Account) fields() []any {
	return []any{&v.ID, &v.PrimaryEmail, &v.DisplayName, &v.Status, &v.Version, &v.Plan, &v.BillingState, &v.Machines, &v.LastSeenAt, &v.CreatedAt, &v.BanReason, &v.BannedAt, &v.Operator}
}

// stateFilter is the State filter of a customer list: without one, everybody but the deleted.
func stateFilter(rows *rowSet, state string, conditions map[string]string) error {
	condition, ok := conditions[state]
	if !ok {
		return ErrInvalid
	}
	rows.from += " AND " + condition
	return nil
}

// readAccounts filters: q (email, name or id contains), state (active, waiting, unpaid, banned, deleted, password_only), plan (free, pro).
func readAccounts(ctx context.Context, tx *db.Tx, target, after string, limit int) (p AccountPage, err error) {
	f, err := parseFilter(target, "q", "state", "plan")
	if err != nil || !oneOf(f["plan"], "free", "pro") {
		return p, ErrInvalid
	}
	rows := rowSet{from: ` users u WHERE u.role<>'system_worker'`}
	if err = stateFilter(&rows, f["state"], map[string]string{"": `u.status<>'deleted'`, "active": `u.status='active'`, "waiting": `u.status='waiting'`, "unpaid": `u.status<>'deleted' AND EXISTS(SELECT 1 FROM billing_workspaces w WHERE w.user_id=u.id AND ` + paymentFailed + `)`, "banned": `u.status='suspended'`, "deleted": `u.status='deleted'`, "password_only": signinrules.PasswordOnly}); err != nil {
		return p, err
	}
	if f["plan"] != "" {
		rows.and(`(?='pro')=EXISTS(SELECT 1 FROM billing_workspaces w WHERE w.user_id=u.id AND w.product_code IS NOT NULL AND billing_workspace_paid_until(w)>now())`, f["plan"])
	}
	rows.search(f["q"], "u.primary_email", "u.display_name", "u.id")
	p, err = newest(ctx, tx, rows, paging.List{Name: "admin-accounts"}, "u.created_at", "u.id", accountColumns+` FROM p JOIN users u ON u.id=p.id`+accountJoins, after, limit,
		(*Account).fields)
	return p, err
}

// Invitation is somebody an admin invited to a server with its own accounts who has not accepted yet.
type Invitation struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	// TeamID and TeamName are empty for an invitation to the server only.
	TeamID    string    `json:"team_id,omitempty"`
	TeamName  string    `json:"team_name,omitempty"`
	SentAt    time.Time `json:"sent_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type InvitationPage = paging.Page[Invitation]

// readInvitations filters: q (email contains).
func readInvitations(ctx context.Context, tx *db.Tx, target, after string, limit int) (p InvitationPage, err error) {
	f, err := parseFilter(target, "q")
	if err != nil {
		return p, ErrInvalid
	}
	rows := rowSet{from: signinlinks.OpenInvitations + ` o WHERE true`}
	rows.search(f["q"], "o.email")
	return newest(ctx, tx, rows, paging.List{Name: "admin-invitations"}, "o.sent_at", "o.id",
		`o.email,o.team_id,o.team_name,o.sent_at,o.expires_at FROM p JOIN `+signinlinks.OpenInvitations+` o ON o.id=p.id`, after, limit,
		func(v *Invitation) []any {
			return []any{&v.ID, &v.Email, &v.TeamID, &v.TeamName, &v.SentAt, &v.ExpiresAt}
		})
}

func readAccount(ctx context.Context, tx *db.Tx, id string) (AccountRecord, error) {
	var v AccountRecord
	if err := tx.QueryRow(ctx, `SELECT u.id,`+accountColumns+`,u.email_verified FROM users u`+accountJoins+` WHERE u.id=$1`, id).Scan(append(v.fields(), &v.EmailVerified)...); err != nil {
		return v, scanErr(err)
	}
	var err error
	if v.Billing, err = readBilling(ctx, tx, "user_id", id); err != nil {
		return v, err
	}
	rows, err := tx.Query(ctx, `SELECT t.team_id,coalesce(t.display_name,''),CASE WHEN t.owner_account=$1 THEN 'owner' ELSE m.role END
 FROM team_members m JOIN teams t ON t.team_id=m.team_id AND t.deleted_at IS NULL WHERE m.account_id=$1 AND m.active ORDER BY 2,1`, id)
	if err != nil {
		return v, err
	}
	if v.Teams, err = pgx.CollectRows(rows, pgx.RowToStructByPos[AccountTeam]); err != nil {
		return v, err
	}
	v.OpenAbuseReports, err = openAbuseReports(ctx, tx, `e.account_id=$1 AND e.owner_team_id IS NULL`, id)
	return v, err
}

func openAbuseReports(ctx context.Context, tx *db.Tx, owner, id string) (n int64, err error) {
	err = tx.QueryRow(ctx, `SELECT count(*) FROM abuse_reports a WHERE a.status='open' AND a.hostname IN (
 SELECT r.hostname FROM endpoints e JOIN endpoint_routes r ON r.endpoint_id=e.id WHERE `+owner+`)`, id).Scan(&n)
	return n, err
}

// TeamSummary is one team in the list. Its name is the one it chose; a team without one is known by its owner.
type TeamSummary struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Owner        Person     `json:"owner"`
	Generation   int64      `json:"generation"`
	Suspended    bool       `json:"suspended"`
	DeletedAt    *time.Time `json:"deleted_at,omitempty"`
	Plan         string     `json:"plan"`
	BillingState string     `json:"billing_state"`
	Seats        int64      `json:"seats"`
	Members      int64      `json:"members"`
	Machines     int64      `json:"machines"`
	CreatedAt    time.Time  `json:"created_at"`
	BanReason    string     `json:"ban_reason,omitempty"`
	BannedAt     *time.Time `json:"banned_at,omitempty"`
}

type TeamPage = paging.Page[TeamSummary]

// TeamRecord is one team's own page.
type TeamRecord struct {
	TeamSummary
	Billing          *Billing `json:"billing,omitempty"`
	OpenAbuseReports int64    `json:"open_abuse_reports"`
}

const teamColumns = `coalesce(t.display_name,''),o.id,o.display_name,o.primary_email,t.generation,t.suspended,t.deleted_at,` + planNow + `,coalesce(w.state,'free'),coalesce(w.quantity,0),
 (SELECT count(*) FROM team_members x WHERE x.team_id=t.team_id AND x.active),(SELECT count(*) FROM user_machines m WHERE m.owner_team_id=t.team_id AND ` + liveMachine + `),
 t.created_at,coalesce(b.reason,''),b.banned_at`
const teamJoins = ` JOIN users o ON o.id=t.owner_account LEFT JOIN billing_workspaces w ON w.team_id=t.team_id
 LEFT JOIN bans b ON b.subject_kind='team' AND b.subject_id=t.team_id AND b.lifted_at IS NULL`

func (v *TeamSummary) fields() []any {
	return []any{&v.ID, &v.Name, &v.Owner.ID, &v.Owner.Name, &v.Owner.Email, &v.Generation, &v.Suspended, &v.DeletedAt, &v.Plan, &v.BillingState, &v.Seats, &v.Members, &v.Machines, &v.CreatedAt, &v.BanReason, &v.BannedAt}
}

// readTeams filters: q (name, id or the owner's email contains), state (active, banned, deleted).
func readTeams(ctx context.Context, tx *db.Tx, target, after string, limit int) (p TeamPage, err error) {
	f, err := parseFilter(target, "q", "state")
	if err != nil {
		return p, ErrInvalid
	}
	rows := rowSet{from: ` teams t LEFT JOIN users o ON o.id=t.owner_account WHERE true`}
	if err = stateFilter(&rows, f["state"], map[string]string{"": `t.deleted_at IS NULL`, "active": `t.deleted_at IS NULL AND NOT t.suspended`, "unpaid": `t.deleted_at IS NULL AND EXISTS(SELECT 1 FROM billing_workspaces w WHERE w.team_id=t.team_id AND ` + paymentFailed + `)`, "banned": `t.deleted_at IS NULL AND t.suspended`, "deleted": `t.deleted_at IS NOT NULL`}); err != nil {
		return p, err
	}
	rows.search(f["q"], "t.display_name", "t.team_id", "o.primary_email")
	p, err = newest(ctx, tx, rows, paging.List{Name: "admin-teams"}, "t.created_at", "t.team_id", teamColumns+` FROM p JOIN teams t ON t.team_id=p.id`+teamJoins, after, limit, (*TeamSummary).fields)
	return p, err
}

func readTeam(ctx context.Context, tx *db.Tx, id string) (TeamRecord, error) {
	var v TeamRecord
	if err := tx.QueryRow(ctx, `SELECT t.team_id,`+teamColumns+` FROM teams t`+teamJoins+` WHERE t.team_id=$1`, id).Scan(v.fields()...); err != nil {
		return v, scanErr(err)
	}
	var err error
	if v.Billing, err = readBilling(ctx, tx, "team_id", id); err != nil {
		return v, err
	}
	v.OpenAbuseReports, err = openAbuseReports(ctx, tx, `e.owner_team_id=$1`, id)
	return v, err
}

type TeamMember struct {
	Person
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
}

type TeamMemberPage = paging.Page[TeamMember]

func readTeamMembers(ctx context.Context, tx *db.Tx, team, after string, limit int) (p TeamMemberPage, err error) {
	rows := rowSet{from: ` team_members x WHERE x.active`}
	rows.and(`x.team_id=?`, team)
	p, err = newest(ctx, tx, rows, paging.List{Name: "admin-team-members", Owner: team}, "x.joined_at", "x.account_id",
		`u.display_name,u.primary_email,CASE WHEN t.owner_account=u.id THEN 'owner' ELSE x.role END,x.joined_at
 FROM p JOIN users u ON u.id=p.id JOIN teams t ON t.team_id=$1 JOIN team_members x ON x.team_id=t.team_id AND x.account_id=p.id`, after, limit,
		func(v *TeamMember) []any { return []any{&v.ID, &v.Name, &v.Email, &v.Role, &v.JoinedAt} })
	return p, err
}

// Billing is a customer's plan: what they pay or were given, until when, and where it is in Stripe.
type Billing struct {
	WorkspaceID       string     `json:"workspace_id"`
	ProductCode       string     `json:"product_code"`
	State             string     `json:"state"`
	Quantity          int32      `json:"quantity"`
	PeriodStart       *time.Time `json:"period_start,omitempty"`
	PeriodEnd         *time.Time `json:"period_end,omitempty"`
	CancelAtPeriodEnd bool       `json:"cancel_at_period_end"`
	// Addon is the team's paid add-on (saml), empty without one.
	Addon string `json:"addon,omitempty"`
	// Granted is a support comp: an active plan with no Stripe subscription behind it.
	Granted            bool   `json:"granted"`
	Revision           int64  `json:"revision"`
	ProviderCustomerID string `json:"provider_customer_id,omitempty"`
}

// grantedSQL is a support grant that is still running (reconcileSubscription protects it while it does). It must never be
// NULL: an active plan without grant_until scanned NULL into a bool and failed the whole page.
const grantedSQL = `(grant_until IS NOT NULL AND grant_until>now() AND state='active' AND provider_subscription_id IS NULL)`

// readBilling is the billing workspace of the customer that `owner` (user_id or team_id) names; nil before there is one.
func readBilling(ctx context.Context, tx *db.Tx, owner, id string) (*Billing, error) {
	var v Billing
	err := tx.QueryRow(ctx, `SELECT id,coalesce(product_code,''),state,quantity,period_start,period_end,cancel_at_period_end,coalesce(addon,''),`+grantedSQL+`,revision,coalesce(provider_customer_id,'')
 FROM billing_workspaces WHERE `+owner+`=$1`, id).Scan(&v.WorkspaceID, &v.ProductCode, &v.State, &v.Quantity, &v.PeriodStart, &v.PeriodEnd, &v.CancelAtPeriodEnd, &v.Addon, &v.Granted, &v.Revision, &v.ProviderCustomerID)
	if directNoRows(err) {
		return nil, nil
	}
	return &v, err
}

// Session is one place a user is signed in: a browser, the app, pb on a computer, or a machine's own login.
type Session struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // browser, app, cli or machine
	Name string `json:"name"`
	OS   string `json:"os,omitempty"`
	// UsedAt is when it was last used.
	UsedAt    time.Time `json:"used_at"`
	CreatedAt time.Time `json:"created_at"`
}

type SessionPage = paging.Page[Session]

// signedIn is every live sign-in of the user $1, the ones the console shows them (API tokens and recipes are listed with
// their token).
const signedIn = ` (SELECT s.id,'browser' AS kind,'' AS name,'' AS os,s.updated_at AS used_at,s.created_at FROM sessions s
  WHERE s.user_id=$1 AND s.revoked_at IS NULL AND s.expires_at>now()
 UNION ALL SELECT c.id,CASE WHEN c.user_machine_id IS NOT NULL THEN 'machine' WHEN c.device_type='app' THEN 'app' ELSE 'cli' END,
  coalesce(m.alias,c.client_label),c.os,coalesce(c.last_used_at,c.created_at),c.created_at
  FROM cli_client_sessions c LEFT JOIN user_machines m ON m.id=c.user_machine_id
  WHERE c.user_id=$1 AND c.state='active' AND c.api_token_id IS NULL AND c.recipe_id IS NULL
   AND EXISTS(SELECT 1 FROM cli_refresh_tokens t WHERE t.cli_client_session_id=c.id AND t.state='active' AND t.expires_at>now())) l`

func readAccountSessions(ctx context.Context, tx *db.Tx, account, after string, limit int) (p SessionPage, err error) {
	p, err = newest(ctx, tx, rowSet{from: signedIn + ` WHERE true`, args: []any{account}}, paging.List{Name: "admin-account-sessions", Owner: account}, "l.used_at", "l.id",
		`l.kind,l.name,l.os,l.used_at,l.created_at FROM p JOIN`+signedIn+` ON l.id=p.id`, after, limit,
		func(v *Session) []any { return []any{&v.ID, &v.Kind, &v.Name, &v.OS, &v.UsedAt, &v.CreatedAt} })
	return p, err
}

// BugReport is an uploaded diagnostic bundle, opened and downloaded by its support reference.
type BugReport struct {
	id        string
	Reference string    `json:"support_reference"`
	Owner     Person    `json:"owner"`
	App       bool      `json:"app"`      // sent by the app; otherwise by pb or its menu bar app
	Computer  string    `json:"computer"` // the sender's name
	SentAt    time.Time `json:"sent_at"`
	Bytes     int64     `json:"bytes"`
}

type BugReportPage = paging.Page[BugReport]

// readBugReports lists the bundles still kept, newest first: everyone's or one account's.
func readBugReports(ctx context.Context, tx *db.Tx, target, after string, limit int) (p BugReportPage, err error) {
	f, err := parseFilter(target, "account")
	if err != nil {
		return p, ErrInvalid
	}
	rows := rowSet{from: ` diagnostic_upload_intents d WHERE d.state='uploaded' AND d.retain_until>now()`}
	if f["account"] != "" {
		rows.and(`d.user_id=?`, f["account"])
	}
	p, err = newest(ctx, tx, rows, paging.List{Name: "admin-bug-reports"}, "d.uploaded_at", "d.id", `d.correlation_id,d.user_id,coalesce(u.display_name,''),coalesce(u.primary_email,''),
 coalesce(c.device_type='app',false),coalesce(m.alias,c.client_label,''),d.uploaded_at,d.expected_bytes
 FROM p JOIN diagnostic_upload_intents d ON d.id=p.id LEFT JOIN users u ON u.id=d.user_id LEFT JOIN cli_client_sessions c ON c.id=d.cli_client_session_id LEFT JOIN user_machines m ON m.id=c.user_machine_id`, after, limit,
		func(v *BugReport) []any {
			return []any{&v.id, &v.Reference, &v.Owner.ID, &v.Owner.Name, &v.Owner.Email, &v.App, &v.Computer, &v.SentAt, &v.Bytes}
		})
	return p, err
}

// SupportReference is an error a customer was shown, with the reference they can quote.
type SupportReference struct {
	id        string // of its newest occurrence
	Reference string `json:"support_reference"`
	Owner     Person `json:"owner"` // empty when nobody was signed in, or when several people got it
	// People is how many signed-in people got this error in a grouped row (more than one leaves Owner empty).
	People    int64     `json:"people,omitempty"`
	LastSeen  time.Time `json:"last_seen"`
	Reports   int64     `json:"reports"`
	Component string    `json:"component"`
	Operation string    `json:"operation"`
	Code      string    `json:"code"`
	Release   string    `json:"release"`
}

type SupportReferencePage = paging.Page[SupportReference]

// relatedErrors are the references of what belongs to the occurrences of reference ?: of the same request, operation or
// error (program, operation and code), or shown to the same person within ten minutes.
const relatedErrors = `o.support_reference<>? AND o.support_reference IN (WITH e AS (SELECT o2.owner_id,o2.request_id,o2.correlation_id,o2.created_at,g2.component,g2.operation,g2.code FROM support_report_occurrences o2 JOIN support_report_groups g2 ON g2.owner_id=o2.owner_id AND g2.fingerprint=o2.fingerprint WHERE o2.support_reference=? AND o2.expires_at>now())
 SELECT r.support_reference FROM e JOIN support_report_occurrences r ON r.request_id=e.request_id AND r.request_id<>'' AND r.expires_at>now()
 UNION SELECT r.support_reference FROM e JOIN support_report_occurrences r ON r.correlation_id=e.correlation_id AND r.correlation_id<>'' AND r.expires_at>now()
 UNION SELECT r.support_reference FROM e JOIN support_report_occurrences r ON r.owner_id=e.owner_id AND r.owner_id<>'' AND r.expires_at>now() AND r.created_at BETWEEN e.created_at-interval '10 minutes' AND e.created_at+interval '10 minutes'
 UNION SELECT r.support_reference FROM (SELECT DISTINCT component,operation,code FROM e) k JOIN support_report_groups gr ON gr.component=k.component AND gr.operation=k.operation AND gr.code=k.code AND gr.expires_at>now() JOIN support_report_occurrences r ON r.owner_id=gr.owner_id AND r.fingerprint=gr.fingerprint AND r.expires_at>now())`

// readSupportReferences lists the errors customers were shown (kept for seven days): everyone's or one account's
// grouped by program, operation and code, or ungrouped by q (a whole reference or request id) or those related to one
// reference; failures=1 leaves out what was refused as it should be. A row opens the newest occurrence, so the index on
// the time ends a page early.
func readSupportReferences(ctx context.Context, tx *db.Tx, target, after string, limit int) (p SupportReferencePage, err error) {
	f, err := parseFilter(target, "account", "q", "related", "failures")
	if err != nil || (f["failures"] != "" && f["failures"] != "1") {
		return p, ErrInvalid
	}
	if f["q"] == "" && f["related"] == "" {
		return readSupportErrorGroups(ctx, tx, f["account"], f["failures"] == "1", after, limit)
	}
	rows, same := rowSet{from: ` support_report_occurrences o WHERE o.expires_at>now()`}, `n.support_reference=o.support_reference AND n.expires_at>now()`
	if f["account"] != "" {
		rows.and(`o.owner_id=?`, f["account"])
		same += ` AND n.owner_id=o.owner_id`
	}
	if f["q"] != "" {
		rows.and(`o.support_reference=? OR o.support_reference IN (SELECT r.support_reference FROM support_report_occurrences r WHERE r.request_id=? AND r.request_id<>'' AND r.expires_at>now())`, f["q"])
	}
	if f["related"] != "" {
		rows.and(relatedErrors, f["related"])
	}
	if f["failures"] != "" {
		rows.and(`EXISTS(SELECT 1 FROM support_report_groups f WHERE f.owner_id=o.owner_id AND f.fingerprint=o.fingerprint AND f.outcome=?)`, "failed")
	}
	rows.from += ` AND NOT EXISTS(SELECT 1 FROM support_report_occurrences n WHERE ` + same + ` AND (n.created_at,n.id)>(o.created_at,o.id))`
	p, err = newest(ctx, tx, rows, paging.List{Name: "admin-support"}, "o.created_at", "o.id", `o.support_reference,o.created_at,o.owner_id,coalesce(u.display_name,''),coalesce(u.primary_email,''),
 (SELECT count(*) FROM support_report_occurrences n WHERE `+same+`),g.component,g.operation,g.code,o.release
 FROM p JOIN support_report_occurrences o ON o.id=p.id JOIN support_report_groups g ON g.owner_id=o.owner_id AND g.fingerprint=o.fingerprint LEFT JOIN users u ON u.id=o.owner_id`, after, limit,
		func(v *SupportReference) []any {
			return []any{&v.id, &v.Reference, &v.LastSeen, &v.Owner.ID, &v.Owner.Name, &v.Owner.Email, &v.Reports, &v.Component, &v.Operation, &v.Code, &v.Release}
		})
	return p, err
}

// readSupportErrorGroups lists live errors (for all accounts, or one when account is non-empty) grouped by program,
// operation and code, newest first. Each row opens its newest live occurrence; reports reuses
// support_report_groups.occurrences when the group started within seven days and otherwise counts live occurrences
// through their index.
func readSupportErrorGroups(ctx context.Context, tx *db.Tx, account string, failuresOnly bool, after string, limit int) (p SupportReferencePage, err error) {
	where := `g.expires_at>now() AND EXISTS(SELECT 1 FROM support_report_occurrences lo WHERE lo.owner_id=g.owner_id AND lo.fingerprint=g.fingerprint AND lo.expires_at>now())`
	var baseArgs []any
	if account != "" {
		baseArgs = append(baseArgs, account)
		where += ` AND g.owner_id=$` + strconv.Itoa(len(baseArgs))
	}
	if failuresOnly {
		where += ` AND g.outcome='failed'`
	}
	total, capped, err := countRows(ctx, tx, `support_report_groups g WHERE `+where+` GROUP BY g.component,g.operation,g.code`, baseArgs...)
	if err != nil {
		return p, err
	}
	list := paging.List{Name: "admin-support-groups"}
	position, err := list.Position(after, 4)
	if err != nil {
		return p, ErrInvalid
	}
	args := append([]any(nil), baseArgs...)
	having := ""
	if position != nil {
		micros, err := strconv.ParseInt(position[0], 10, 64)
		if err != nil || position[1] == "" || position[2] == "" || position[3] == "" {
			return p, ErrInvalid
		}
		n := len(args)
		args = append(args, time.UnixMicro(micros).UTC(), position[1], position[2], position[3])
		having = fmt.Sprintf(` HAVING (max(g.last_seen),g.component,g.operation,g.code)<($%d,$%d,$%d,$%d)`, n+1, n+2, n+3, n+4)
	}
	query := `WITH p AS MATERIALIZED (
 SELECT g.component,g.operation,g.code,max(g.last_seen) AS last_seen
 FROM support_report_groups g WHERE ` + where + `
 GROUP BY g.component,g.operation,g.code` + having + `
 ORDER BY max(g.last_seen) DESC,g.component DESC,g.operation DESC,g.code DESC
 LIMIT ` + strconv.Itoa(limit+1) + `)
SELECT p.last_seen,p.component,p.operation,p.code,newest.support_reference,newest.release,
 stats.reports,stats.people,CASE WHEN stats.people=1 THEN stats.owner_id ELSE '' END,coalesce(u.display_name,''),coalesce(u.primary_email,'')
FROM p
JOIN LATERAL (
 SELECT o.support_reference,o.release
 FROM support_report_groups g
 JOIN LATERAL (
  SELECT o.support_reference,o.release
  FROM support_report_occurrences o
  WHERE o.owner_id=g.owner_id AND o.fingerprint=g.fingerprint AND o.expires_at>now()
  ORDER BY o.created_at DESC,o.id DESC LIMIT 1
 ) o ON true
 WHERE g.component=p.component AND g.operation=p.operation AND g.code=p.code AND ` + where + `
 ORDER BY g.last_seen DESC LIMIT 1
) newest ON true
CROSS JOIN LATERAL (
 SELECT sum(CASE WHEN g.first_seen>now()-interval '7 days' THEN g.occurrences
  ELSE (SELECT count(*) FROM support_report_occurrences o WHERE o.owner_id=g.owner_id AND o.fingerprint=g.fingerprint AND o.expires_at>now())
 END)::bigint AS reports,
 count(DISTINCT g.owner_id) FILTER (WHERE g.owner_id<>'')::bigint AS people,
 coalesce(min(g.owner_id) FILTER (WHERE g.owner_id<>''),'') AS owner_id
 FROM support_report_groups g
 WHERE g.component=p.component AND g.operation=p.operation AND g.code=p.code AND ` + where + `
) stats
LEFT JOIN users u ON u.id=CASE WHEN stats.people=1 THEN stats.owner_id ELSE '' END
ORDER BY p.last_seen DESC,p.component DESC,p.operation DESC,p.code DESC`
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return p, err
	}
	defer func() { err = closeRowsError(rows, err) }()
	p = paging.New(make([]SupportReference, 0, limit))
	p.Total, p.TotalCapped = &total, capped
	var last []string
	for rows.Next() {
		var v SupportReference
		if err = rows.Scan(&v.LastSeen, &v.Component, &v.Operation, &v.Code, &v.Reference, &v.Release, &v.Reports, &v.People, &v.Owner.ID, &v.Owner.Name, &v.Owner.Email); err != nil {
			return p, err
		}
		if len(p.Items) == limit {
			p.NextCursor = list.Cursor(last...)
			return p, nil
		}
		p.Items = append(p.Items, v)
		last = []string{strconv.FormatInt(v.LastSeen.UnixMicro(), 10), v.Component, v.Operation, v.Code}
	}
	return p, nil
}

// Tunnel is one address a customer serves.
type Tunnel struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"`
	State    string `json:"state"` // active or paused
	ByPlan   bool   `json:"paused_by_plan,omitempty"`
	Access   string `json:"access"` // public, private or team
	Revision int64  `json:"generation"`
	// Blocked: an operator took the address down.
	Blocked     bool      `json:"blocked"`
	Owner       Person    `json:"owner"`
	TeamID      string    `json:"team_id,omitempty"`
	TeamName    string    `json:"team_name,omitempty"`
	MachineID   string    `json:"machine_id"`
	MachineName string    `json:"machine_name"`
	CreatedAt   time.Time `json:"created_at"`
}

type TunnelPage = paging.Page[Tunnel]

// tunnelAddress is the first name a tunnel t answers at: its own, or the one it was given.
const tunnelAddress = `coalesce((SELECT d.hostname FROM tunnel_domains d WHERE d.tunnel_id=t.id AND d.deleted_at IS NULL ORDER BY d.hostname LIMIT 1),substring(t.stable_endpoint from 9))`

// readTunnels lists the live tunnels of one customer or machine (account, team, machine: exactly one).
func readTunnels(ctx context.Context, tx *db.Tx, target, after string, limit int) (p TunnelPage, err error) {
	f, err := parseFilter(target, "account", "team", "machine")
	if err != nil || len(f) != 1 {
		return p, ErrInvalid
	}
	rows := rowSet{from: ` tunnels t WHERE t.deleted_at IS NULL`}
	for key, condition := range map[string]string{"account": `t.account_id=? AND t.owner_team_id IS NULL`, "team": `t.owner_team_id=?`, "machine": `t.created_by_host_id=?`} {
		if id, ok := f[key]; ok {
			if !safeID(id) {
				return p, ErrInvalid
			}
			rows.and(condition, id)
		}
	}
	p, err = newest(ctx, tx, rows, paging.List{Name: "admin-tunnels"}, "t.created_at", "t.id", `t.name,a.address,t.desired_state,t.paused_by_plan,t.access_mode,t.generation,
 EXISTS(SELECT 1 FROM publication_blocks k WHERE k.hostname=a.address AND k.blocked),u.id,u.display_name,u.primary_email,coalesce(t.owner_team_id,''),coalesce(g.display_name,''),
 t.created_by_host_id,coalesce(m.alias,''),t.created_at
 FROM p JOIN tunnels t ON t.id=p.id CROSS JOIN LATERAL (SELECT `+tunnelAddress+` AS address) a JOIN users u ON u.id=t.account_id
 LEFT JOIN teams g ON g.team_id=t.owner_team_id LEFT JOIN user_machines m ON m.id=t.created_by_host_id`, after, limit,
		func(v *Tunnel) []any {
			return []any{&v.ID, &v.Name, &v.Address, &v.State, &v.ByPlan, &v.Access, &v.Revision, &v.Blocked, &v.Owner.ID, &v.Owner.Name, &v.Owner.Email, &v.TeamID, &v.TeamName, &v.MachineID, &v.MachineName, &v.CreatedAt}
		})
	return p, err
}

// Machine is one customer machine.
type Machine struct {
	ID           string     `json:"id"`
	Alias        string     `json:"alias"`
	Owner        Person     `json:"owner"`
	TeamID       string     `json:"team_id,omitempty"`
	TeamName     string     `json:"team_name,omitempty"`
	Platform     string     `json:"platform"`
	Architecture string     `json:"architecture"`
	State        string     `json:"state"`
	Ready        bool       `json:"ready"` // online now
	LastSeenAt   *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	Version      string     `json:"version"`
	// TooOld: it runs a version below the oldest allowed one, so it must update before it can connect.
	TooOld bool `json:"too_old"`
	// Update is the last update that did not work, empty when the last one did.
	UpdateTarget string `json:"update_target,omitempty"`
	UpdateState  string `json:"update_state,omitempty"` // failed or rolled_back
	UpdateError  string `json:"update_error,omitempty"`
}

// MachineRecord is one machine's own page, with what only debugging needs.
type MachineRecord struct {
	Machine
	EnrolledAt        *time.Time `json:"enrolled_at,omitempty"`
	RemovedAt         *time.Time `json:"removed_at,omitempty"`
	HostServiceVer    string     `json:"host_service_version,omitempty"`
	ConnectorState    string     `json:"connector_state"`
	UpdateHealth      string     `json:"update_health"`
	Capabilities      []string   `json:"observed_capabilities"`
	InstallGeneration int64      `json:"installation_generation"`
}

type MachinePage = paging.Page[Machine]

// machineFrom: an online machine's last_seen_at is the end of time (it is written when the machine goes offline), so
// ordering by it puts the online ones first. The column has no index on purpose: every heartbeat would maintain it.
const machineFrom = ` user_machines m LEFT JOIN user_machine_update_observations o ON o.user_machine_id=m.id LEFT JOIN users u ON u.id=m.user_id LEFT JOIN teams t ON t.team_id=m.owner_team_id`

func (s *Service) machineOnline() string {
	return fmt.Sprintf(`(m.online AND m.state='online' AND m.last_seen_at>now()-interval '%d microseconds')`, s.hostStaleAfter.Microseconds())
}

func (s *Service) machineColumns() string {
	return `m.alias,u.id,u.display_name,u.primary_email,coalesce(m.owner_team_id,''),coalesce(t.display_name,''),m.platform,m.architecture,m.state,` + s.machineOnline() + `,CASE WHEN m.last_seen_at IS NOT NULL THEN least(m.last_seen_at,now()) END,m.created_at,` + fleetVersion + `,
 CASE WHEN o.state IN ('failed','rolled_back') THEN coalesce(o.target_version,'') ELSE '' END,CASE WHEN o.state IN ('failed','rolled_back') THEN o.state ELSE '' END,CASE WHEN o.state IN ('failed','rolled_back') THEN coalesce(o.error_code,'') ELSE '' END`
}

func (v *Machine) fields() []any {
	return []any{&v.ID, &v.Alias, &v.Owner.ID, &v.Owner.Name, &v.Owner.Email, &v.TeamID, &v.TeamName, &v.Platform, &v.Architecture, &v.State, &v.Ready, &v.LastSeenAt, &v.CreatedAt, &v.Version, &v.UpdateTarget, &v.UpdateState, &v.UpdateError}
}

// oldestAllowed is the version below which pb must update, when that is enforced now.
func oldestAllowed(ctx context.Context, tx *db.Tx) ([4]int, bool, error) {
	var version string
	err := tx.QueryRow(ctx, `SELECT minimum_version FROM client_update_policy WHERE component='pb' AND (enforce_at IS NULL OR enforce_at<=now())`).Scan(&version)
	if directNoRows(err) {
		return [4]int{}, false, nil
	}
	key, ok := versionKey(version)
	return key, ok, err
}

func (v *Machine) checkVersion(floor [4]int, enforced bool) {
	key, ok := versionKey(v.Version)
	v.TooOld = enforced && ok && versionLess(key, floor)
}

func (s *Service) readMachine(ctx context.Context, tx *db.Tx, id string) (MachineRecord, error) {
	var v MachineRecord
	var revoked, deleted sql.NullTime
	err := tx.QueryRow(ctx, `SELECT m.id,`+s.machineColumns()+`,m.enrolled_at,m.revoked_at,m.deleted_at,coalesce(m.host_service_version,''),m.connector_state,m.update_health,coalesce(m.observed_capabilities,'{}'),m.installation_generation
 FROM`+machineFrom+` WHERE m.id=$1`, id).Scan(append(v.fields(), &v.EnrolledAt, &revoked, &deleted, &v.HostServiceVer, &v.ConnectorState, &v.UpdateHealth, &v.Capabilities, &v.InstallGeneration)...)
	if err != nil {
		return v, scanErr(err)
	}
	if deleted.Valid {
		v.RemovedAt = &deleted.Time
	}
	if revoked.Valid {
		v.RemovedAt = &revoked.Time
	}
	floor, enforced, err := oldestAllowed(ctx, tx)
	v.checkVersion(floor, enforced)
	return v, err
}

// readMachines filters: q (name, id, or the owner's email or team contains), account and team (exact owner), state (online,
// offline, removed), platform, version, update=failed (the last update did not work). Last seen first.
func (s *Service) readMachines(ctx context.Context, tx *db.Tx, target, after string, limit int) (p MachinePage, err error) {
	f, err := parseFilter(target, "q", "account", "team", "state", "platform", "version", "update")
	if err != nil || !oneOf(f["platform"], "linux", "darwin", "windows") || !oneOf(f["update"], "failed") {
		return p, ErrInvalid
	}
	rows := rowSet{from: machineFrom + ` WHERE true`}
	live := `m.deleted_at IS NULL AND m.revoked_at IS NULL AND ` + liveMachine
	if err = stateFilter(&rows, f["state"], map[string]string{"": live, "online": live + ` AND ` + s.machineOnline(), "offline": live + ` AND NOT ` + s.machineOnline(), "removed": `(m.deleted_at IS NOT NULL OR m.revoked_at IS NOT NULL)`}); err != nil {
		return p, err
	}
	for key, condition := range map[string]string{"account": `m.user_id=? AND m.owner_team_id IS NULL`, "team": `m.owner_team_id=?`, "platform": `m.platform=?`, "version": fleetVersion + `=?`} {
		if f[key] != "" {
			rows.and(condition, f[key])
		}
	}
	if f["update"] != "" {
		rows.from += ` AND o.state IN ('failed','rolled_back')`
	}
	rows.search(f["q"], "m.alias", "m.id", "u.primary_email", "t.display_name")
	p, err = newest(ctx, tx, rows, paging.List{Name: "admin-machines"}, "coalesce(m.last_seen_at,m.created_at)", "m.id",
		s.machineColumns()+` FROM p JOIN user_machines m ON m.id=p.id LEFT JOIN user_machine_update_observations o ON o.user_machine_id=m.id LEFT JOIN users u ON u.id=m.user_id LEFT JOIN teams t ON t.team_id=m.owner_team_id`, after, limit, (*Machine).fields)
	if err != nil {
		return p, err
	}
	floor, enforced, err := oldestAllowed(ctx, tx)
	for i := range p.Items {
		p.Items[i].checkVersion(floor, enforced)
	}
	return p, err
}
