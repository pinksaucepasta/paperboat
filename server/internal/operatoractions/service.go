package operatoractions

import (
	"context"
	"github.com/jackc/pgx/v5"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"reflect"

	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

var (
	ErrForbidden = errors.New("operator action forbidden")
	ErrInvalid   = errors.New("invalid operator action")
	ErrNotFound  = errors.New("operator action target not found")
	ErrConflict  = errors.New("operator action conflict")
	// ErrStaff: whoever can open the admin panel, yourself included, is taken out of it before they can be banned.
	ErrStaff = errors.New("the account can open the admin panel")
)

type Input struct {
	Revision int64 `json:"revision"`
	// Legal marks a publication_block as a legal takedown: the edge answers 451 instead of 403.
	Legal bool `json:"legal,omitempty"`
	// Operator management: operator_create takes Email and Role, operator_sessions_revoke a SessionID (or "all");
	// account_sessions_revoke takes one too, and ends every sign-in without it.
	Email     string `json:"email,omitempty"`
	Role      string `json:"role,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// Plan grants: plan_grant takes ProductCode, Days and (team plans) Quantity seats.
	ProductCode string `json:"product_code,omitempty"`
	Days        int    `json:"days,omitempty"`
	Quantity    int    `json:"quantity,omitempty"`
	// Entitlements: entitlement_grant takes Entitlement (bandwidth or a limit kind), Amount (bytes or the limit) and an
	// optional EndsAt (RFC 3339); entitlement_revoke takes GrantID.
	Entitlement string `json:"entitlement,omitempty"`
	Amount      int64  `json:"amount,omitempty"`
	EndsAt      string `json:"ends_at,omitempty"`
	GrantID     string `json:"grant_id,omitempty"`
	// IP blocks: ip_block_add takes CIDR (an address or range) and an optional EndsAt.
	CIDR string `json:"cidr,omitempty"`
	// Subscriptions and BlockIPs only ride an account_ban: what happens to the account's paid subscriptions (keep, period_end
	// or immediate; empty keeps them) and the networks to block along with it.
	Subscriptions string `json:"subscriptions,omitempty"`
	// Note rides the actions whose reason is mailed to the customer (account_ban, team_ban, publication_block): what the
	// operator adds for the audit log alone.
	Note string `json:"note,omitempty"`
	// ReportID rides a publication_block: the abuse report it answers.
	ReportID string   `json:"report_id,omitempty"`
	BlockIPs []string `json:"block_ips,omitempty"`
}
type Result struct {
	ResourceID string `json:"resource_id"`
	State      string `json:"state"`
	Version    int64  `json:"version"`
	// SetupToken is the operator invitation's one-time token. It is returned once and never stored in the receipt,
	// so an exact replay returns the result without it: invite again (new key) to issue a fresh token.
	SetupToken string     `json:"setup_token,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	Revoked    int64      `json:"revoked,omitempty"`
	// GrantID is the entitlement the action created or ended.
	GrantID string `json:"grant_id,omitempty"`
	// Teams counts the teams an account ban suspended along with it, or the unban restored.
	Teams int64 `json:"teams,omitempty"`

	name    string         // what the target is called, for the audit event of what no table names
	targets []audit.Target // what else the action reached
}

// Action is a kind of action an edition adds. Only an admin runs one, and it always needs a reason.
type Action struct {
	Event, Resource string
	Fits            func(Input) bool
	Run             func(ctx context.Context, tx *db.Tx, actor, target, reason string, in Input, out *Result) error
	Metadata        func(Input, Result) map[string]any // what its audit event says besides state and version; may be nil
}
type Service struct {
	added       map[string]Action // filled while routes are registered, before serving
	store       *db.DB
	audit       *audit.Writer
	mail        config.TransactionalMail
	mailEnabled bool
	ownAccounts bool
	// changed ends the sign-ins of an account and tells its person; set on a server with its own accounts.
	changed func(ctx context.Context, tx *db.Tx, userID string) error
}

// UseOwnAccounts says whoever joins the admin panel is an account of this server already. changed ends an account's sign-ins after
// its second factor was reset.
func (s *Service) UseOwnAccounts(changed func(ctx context.Context, tx *db.Tx, userID string) error) {
	s.ownAccounts = true
	s.changed = changed
}

func NewService(store *db.DB) *Service { return &Service{store: store, audit: audit.NewWriter(store)} }

// ConfigureMail supplies the deployment's mail policy for owner notices (a takedown). Without it
// the audit event is still written and no mail is queued.
func (s *Service) ConfigureMail(policy config.TransactionalMail, enabled bool) {
	s.mail, s.mailEnabled = policy, enabled
}

// Add adds a kind of action to the core's.
func (s *Service) Add(kind string, action Action) {
	if s.added == nil {
		s.added = map[string]Action{}
	}
	s.added[kind] = action
}

func (s *Service) Execute(ctx context.Context, actorID, key, kind, target, reason string, input Input) (Result, error) {
	actorID, key, kind, target, reason = strings.TrimSpace(actorID), strings.TrimSpace(key), strings.TrimSpace(kind), strings.TrimSpace(target), strings.TrimSpace(reason)
	if s == nil || s.store == nil || actorID == "" || len(key) < 8 || len(key) > 256 || target == "" || len(target) > 256 || len(reason) > audit.MaxText || len(input.Note) > audit.MaxText {
		return Result{}, ErrInvalid
	}
	core := validKind(kind)
	var added Action
	if core {
		if reason == "" && events[kind].reason || !inputFits(kind, input) {
			return Result{}, ErrInvalid
		}
	} else {
		var known bool
		if added, known = s.added[kind]; !known || reason == "" || !added.Fits(input) {
			return Result{}, ErrInvalid
		}
	}
	request, _ := json.Marshal(struct {
		Kind, Target, Reason string
		Input                Input
	}{kind, target, reason, input})
	hash := sha256.Sum256(request)
	operationLock := sha256.Sum256([]byte(actorID + "\x00" + key))
	var result Result
	err := s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 714214))`, hex.EncodeToString(operationLock[:])); err != nil {
			return err
		}
		var role, status string
		if err := tx.QueryRow(ctx, `SELECT role,status FROM operator_accounts WHERE id=$1`, actorID).Scan(&role, &status); err != nil {
			if operatorNoRowsOnly(err) {
				return ErrForbidden
			}
			return err
		}
		if status != "active" || core && !allowed(role, kind) || !core && role != "admin" {
			return ErrForbidden
		}
		var oldHash, raw []byte
		err := tx.QueryRow(ctx, `SELECT request_hash,result FROM operator_actions WHERE actor_user_id=$1 AND idempotency_key=$2`, actorID, key).Scan(&oldHash, &raw)
		if err == nil {
			if !equalHash(oldHash, hash[:]) {
				return ErrConflict
			}
			return json.Unmarshal(raw, &result)
		}
		if !operatorNoRowsOnly(err) {
			return err
		}
		switch kind {
		case "account_ban", "account_unban":
			if err = lockSignInTx(ctx, tx, target); err != nil {
				return err
			}
			if err = accountAction(ctx, tx, target, kind == "account_ban", input.Revision, &result); err != nil {
				return err
			}
			if kind == "account_ban" {
				err = s.banAccount(ctx, tx, actorID, target, reason, input, &result)
			} else {
				err = s.unbanAccount(ctx, tx, actorID, target, &result)
			}
			if err != nil {
				return err
			}
		case "ip_block_add", "ip_block_remove":
			if err = ipBlockAction(ctx, tx, actorID, kind, target, reason, input, &result); err != nil {
				return err
			}
		case "account_sessions_revoke":
			if err = sessionsRevokeAction(ctx, tx, target, input.SessionID, input.Revision, &result); err != nil {
				return err
			}
		case "team_ban", "team_unban":
			generation, teamErr := teams.SetOperatorSuspensionTx(ctx, tx, actorID, target, kind == "team_ban", input.Revision)
			if teamErr != nil {
				return mapTeamError(teamErr)
			}
			state := "active"
			if kind == "team_ban" {
				state = "suspended"
			}
			result = Result{ResourceID: target, State: state, Version: generation}
			if kind == "team_ban" {
				err = s.banTeam(ctx, tx, actorID, target, reason, input)
			} else {
				err = s.unbanTeam(ctx, tx, actorID, target)
			}
			if err != nil {
				return err
			}
		case "operator_create", "operator_disable", "operator_enable", "operator_mfa_reset", "operator_sessions_revoke":
			if err = s.staffAction(ctx, tx, actorID, kind, target, input, &result); err != nil {
				return err
			}
		case "publication_block", "publication_unblock":
			if err = s.publicationAction(ctx, tx, actorID, target, reason, kind == "publication_block", input, &result); err != nil {
				return err
			}
		case "tunnel_disable", "tunnel_enable":
			state := tunnelv1.DesiredActive
			if kind == "tunnel_disable" {
				state = tunnelv1.DesiredPaused
			}
			record, transitionErr := tunnelv1.OperatorTransitionTx(ctx, tx, actorID, key, target, reason, input.Revision, state)
			if transitionErr != nil {
				return mapTunnelError(transitionErr)
			}
			result = Result{ResourceID: record.Tunnel.ID, State: record.Tunnel.DesiredState, Version: record.Tunnel.Generation}
		default:
			if err = added.Run(ctx, tx, actorID, target, reason, input, &result); err != nil {
				return err
			}
		}
		receipt := result
		receipt.SetupToken = ""
		raw, _ = json.Marshal(receipt)
		if _, err = tx.Exec(ctx, `INSERT INTO operator_actions(actor_user_id,idempotency_key,kind,target,request_hash,result) VALUES($1,$2,$3,$4,$5,$6)`, actorID, key, kind, target, hash[:], raw); err != nil {
			return err
		}
		event := audit.Event{ActorUserID: actorID, ActorType: audit.ActorAdmin, EventType: events[kind].name, ResourceType: resourceType(kind), ResourceID: auditResource(kind, target, result),
			TargetName: result.name, Targets: result.targets, IdempotencyKey: key, Note: input.Note, Metadata: auditMetadata(kind, input, result)}
		if kind == "account_sessions_revoke" && input.SessionID != "" {
			event.EventType = "user.session_ended"
			event.Targets = []audit.Target{{Type: "session", ID: input.SessionID}}
		}
		if !core {
			event.EventType, event.ResourceType, event.ResourceID = added.Event, added.Resource, target
			if added.Metadata != nil {
				maps.Copy(event.Metadata, added.Metadata(input, result))
			}
		}
		if events[kind].sent {
			event.Reason = reason
		} else {
			event.Note = reason
		}
		return s.audit.WriteTx(ctx, tx, event)
	})
	return result, err
}

// operatorExpectedErrorOnly keeps expected domain results separate from
// outages. A joined or incomplete error tree is never accepted as proof of a
// pure rejection.
func operatorExpectedErrorOnly(err error, expected ...error) bool {
	seen := make(map[error]struct{}, 8)
	visited := 0
	var walk func(error) bool
	walk = func(current error) bool {
		if current == nil {
			return false
		}
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return false
			}
		}
		if value.Comparable() {
			if _, exists := seen[current]; exists {
				return false
			}
			seen[current] = struct{}{}
		}
		visited++
		if visited > 8 {
			return false
		}
		for _, sentinel := range expected {
			if sameOperatorError(current, sentinel) {
				return true
			}
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return false
			}
			for _, child := range children {
				if !walk(child) {
					return false
				}
			}
			return true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			return walk(wrapped.Unwrap())
		}
		return false
	}
	return walk(err)
}

func sameOperatorError(current, sentinel error) bool {
	if current == nil || sentinel == nil {
		return current == nil && sentinel == nil
	}
	left, right := reflect.ValueOf(current), reflect.ValueOf(sentinel)
	return left.Type() == right.Type() && left.Comparable() && left.Interface() == right.Interface()
}

func operatorNoRowsOnly(err error) bool {
	return operatorExpectedErrorOnly(err, pgx.ErrNoRows)
}

// NoRowsOnly is shared with the actions an edition adds: err says there is no row, and nothing else.
var NoRowsOnly = operatorNoRowsOnly

func accountAction(ctx context.Context, tx *db.Tx, target string, ban bool, revision int64, out *Result) error {
	var status string
	var version int64
	if err := tx.QueryRow(ctx, `SELECT status,version FROM users WHERE id=$1 FOR UPDATE`, target).Scan(&status, &version); err != nil {
		if operatorNoRowsOnly(err) {
			return ErrNotFound
		}
		return err
	}
	if status != "active" && status != "suspended" {
		return ErrConflict
	}
	if revision != version {
		return ErrConflict
	}
	if ban {
		if staff, err := operatorauth.StaffTx(ctx, tx, target); err != nil {
			return err
		} else if staff {
			return ErrStaff
		}
	}
	wanted := "active"
	if ban {
		wanted = "suspended"
	}
	if status != wanted {
		if _, err := tx.Exec(ctx, `UPDATE users SET status=$2,version=version+1,updated_at=now() WHERE id=$1`, target, wanted); err != nil {
			return err
		}
		version++
	}
	if ban {
		if err := RevokeUserAuthority(ctx, tx, target, "account_suspended"); err != nil {
			return err
		}
	}
	*out = Result{ResourceID: target, State: wanted, Version: version}
	return nil
}

// RevokeUserAuthority ends the account's sessions and tokens: browser sessions and access grants, CLI sessions with
// their tokens, personal API tokens, recipes, pending device grants and machine access sessions. The state changes are
// the ones the revoke triggers publish to hosts (migrations 202/203), so open SSH sessions end within seconds. Peer
// network certificates are not revoked here: a new one needs a live CLI session, and an endpoint that is already
// connected keeps its identity until the certificate expires (account deletion revokes them).
// A ban, an operator's session revoke and the first confirmation of an address share it; only the ban also changes the
// account's status.
func RevokeUserAuthority(ctx context.Context, tx *db.Tx, target, reason string) error {
	for _, statement := range []struct {
		query      string
		withReason bool // the query's $2 is the revocation reason
	}{
		{`UPDATE sessions SET revoked_at=coalesce(revoked_at,now()),updated_at=now(),version=version+1 WHERE user_id=$1 AND revoked_at IS NULL`, false},
		{`UPDATE browser_access_sessions SET revoked_at=coalesce(revoked_at,now()) WHERE (account_id=$1 OR owner_account_id=$1) AND revoked_at IS NULL`, false},
		{`UPDATE cli_client_sessions SET state='revoked',revoked_at=coalesce(revoked_at,now()),revocation_reason=coalesce(revocation_reason,$2),version=version+1 WHERE user_id=$1 AND state='active'`, true},
		{`UPDATE cli_access_tokens t SET revoked_at=coalesce(t.revoked_at,now()) FROM cli_client_sessions s WHERE t.cli_client_session_id=s.id AND s.user_id=$1`, false},
		{`UPDATE cli_refresh_tokens t SET state='revoked',revoked_at=coalesce(t.revoked_at,now()) FROM cli_client_sessions s WHERE t.cli_client_session_id=s.id AND s.user_id=$1 AND t.state<>'revoked'`, false},
		{`UPDATE api_tokens SET revoked_at=now(),revoked_by=$2 WHERE account_id=$1 AND revoked_at IS NULL`, true},
		// A recipe mints new CLI sessions on its own, so an account that stays active must lose them too.
		{`UPDATE recipes SET revoked_at=now(),revoked_by=$2 WHERE account_id=$1 AND revoked_at IS NULL`, true},
		{`UPDATE device_grants SET state='denied',denied_at=coalesce(denied_at,now()),version=version+1 WHERE user_id=$1 AND state IN('pending','approved')`, false},
		{`UPDATE user_machine_access_sessions SET state='revoked',revoked_at=coalesce(revoked_at,now()),revocation_reason=$2,updated_at=now() WHERE user_id=$1 AND state='active'`, true},
		// A server with its own accounts.
		{`DELETE FROM pending_sign_ins WHERE user_id=$1`, false},
		{`DELETE FROM sign_in_links WHERE user_id=$1`, false},
		{`DELETE FROM sign_in_provider_trips WHERE user_id=$1`, false},
		{`DELETE FROM agent_tokens WHERE user_id=$1`, false},
		{`DELETE FROM agent_consents WHERE user_id=$1`, false},
	} {
		args := []any{target}
		if statement.withReason {
			args = append(args, reason)
		}
		if _, err := tx.Exec(ctx, statement.query, args...); err != nil {
			return err
		}
	}
	return operatorauth.EndSessionsTx(ctx, tx, target)
}

// sessionsRevokeAction ends all of the account's sessions and tokens and leaves the account usable: it can sign
// in again at once. The revision is the account's version, so a page that read an older state is refused. With a session it
// ends only that one: a browser, the app or pb (a machine's own login ends with the machine).
func sessionsRevokeAction(ctx context.Context, tx *db.Tx, target, session string, revision int64, out *Result) error {
	var status string
	var version int64
	if err := tx.QueryRow(ctx, `SELECT status,version FROM users WHERE id=$1 FOR UPDATE`, target).Scan(&status, &version); err != nil {
		if operatorNoRowsOnly(err) {
			return ErrNotFound
		}
		return err
	}
	if (status != "active" && status != "suspended") || revision != version {
		return ErrConflict
	}
	if session != "" {
		*out = Result{ResourceID: target, State: status, Version: version}
		return endSession(ctx, tx, target, session)
	}
	if err := RevokeUserAuthority(ctx, tx, target, "operator_revoked"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET version=version+1,updated_at=now() WHERE id=$1`, target); err != nil {
		return err
	}
	*out = Result{ResourceID: target, State: status, Version: version + 1}
	return nil
}

func endSession(ctx context.Context, tx *db.Tx, account, session string) error {
	var ended int64
	for _, statement := range []string{
		`UPDATE sessions SET revoked_at=now(),workos_refresh_token_ciphertext=NULL,updated_at=now(),version=version+1 WHERE user_id=$1 AND id=$2 AND revoked_at IS NULL`,
		`UPDATE cli_client_sessions SET state='revoked',revoked_at=now(),revocation_reason='operator_revoked',version=version+1 WHERE user_id=$1 AND id=$2 AND state='active' AND user_machine_id IS NULL`,
	} {
		done, err := tx.Exec(ctx, statement, account, session)
		if err != nil {
			return err
		}
		ended += done.RowsAffected()
	}
	if ended == 0 {
		return ErrNotFound
	}
	for _, statement := range []string{
		`UPDATE cli_access_tokens SET revoked_at=coalesce(revoked_at,now()) WHERE cli_client_session_id=$1`,
		`UPDATE cli_refresh_tokens SET state='revoked',revoked_at=coalesce(revoked_at,now()) WHERE cli_client_session_id=$1 AND state<>'revoked'`,
	} {
		if _, err := tx.Exec(ctx, statement, session); err != nil {
			return err
		}
	}
	return nil
}

// events is what each kind of action is called in the audit log, whether the operator must say why, and whether the customer
// is told: then the reason is what the mail says, and Input.Note is the operator's own.
var events = map[string]struct {
	name         string
	reason, sent bool
}{
	"account_ban":              {"user.banned", true, true},
	"account_unban":            {"user.unbanned", false, false},
	"account_sessions_revoke":  {"user.signed_out_everywhere", true, false},
	"ip_block_add":             {"ip.blocked", true, false},
	"ip_block_remove":          {"ip.unblocked", false, false},
	"team_ban":                 {"team.banned", true, true},
	"team_unban":               {"team.unbanned", false, false},
	"tunnel_disable":           {"tunnel.paused", true, false},
	"tunnel_enable":            {"tunnel.resumed", false, false},
	"publication_block":        {"hostname.blocked", true, true},
	"publication_unblock":      {"hostname.unblocked", false, false},
	"operator_create":          {"operator.invited", false, false},
	"operator_disable":         {"operator.disabled", true, false},
	"operator_enable":          {"operator.enabled", false, false},
	"operator_mfa_reset":       {"operator.authenticator_reset", true, false},
	"operator_sessions_revoke": {"operator.signed_out", true, false},
}

func validKind(v string) bool { return events[v].name != "" }
func allowed(role, kind string) bool {
	if isStaffKind(kind) {
		return role == "admin"
	}
	if kind == "account_ban" || kind == "account_unban" || kind == "account_sessions_revoke" || isIPBlockKind(kind) || kind == "team_ban" || kind == "team_unban" {
		return role == "admin"
	}
	return role == "admin" || role == "operations"
}
func resourceType(kind string) string {
	if isStaffKind(kind) {
		return "operator_account"
	}
	if strings.HasPrefix(kind, "publication_") {
		return "hostname"
	}
	if strings.HasPrefix(kind, "account_") {
		return "account"
	}
	if isIPBlockKind(kind) {
		return "ip_block"
	}
	if strings.HasPrefix(kind, "team_") {
		return "team"
	}
	return "tunnel"
}

// auditMetadata is what the audit event says besides who, what and why.
func auditMetadata(kind string, in Input, result Result) map[string]any {
	metadata := map[string]any{"state": result.State, "version": result.Version}
	if kind == "ip_block_add" {
		metadata["ends_at"] = in.EndsAt
	}
	if kind == "account_ban" || kind == "team_ban" {
		metadata["subscriptions"] = subscriptionsMode(in)
	}
	return metadata
}
func mapTeamError(err error) error {
	switch {
	case operatorExpectedErrorOnly(err, teams.ErrForbidden):
		return ErrForbidden
	case operatorExpectedErrorOnly(err, teams.ErrNotFound):
		return ErrNotFound
	case operatorExpectedErrorOnly(err, teams.ErrConflict):
		return ErrConflict
	case operatorExpectedErrorOnly(err, teams.ErrInvalid):
		return ErrInvalid
	default:
		return err
	}
}
func mapTunnelError(err error) error {
	switch {
	case operatorExpectedErrorOnly(err, tunnelv1.ErrOperatorForbidden):
		return ErrForbidden
	case operatorExpectedErrorOnly(err, tunnelv1.ErrNotFound):
		return ErrNotFound
	case operatorExpectedErrorOnly(err, tunnelv1.ErrGenerationConflict, tunnelv1.ErrIdempotencyConflict, tunnelv1.ErrTerminalState):
		return ErrConflict
	case operatorExpectedErrorOnly(err, tunnelv1.ErrInvalidInput):
		return ErrInvalid
	default:
		return err
	}
}
func equalHash(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var x byte
	for i := range a {
		x |= a[i] ^ b[i]
	}
	return x == 0
}
