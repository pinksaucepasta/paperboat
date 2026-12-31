// Package nativeprivateaccess issues the grants that let a signed-in CLI client reach one machine
// service privately over the native (peer-to-peer or relayed) path. Service.Issue resolves the exact
// account, resource, route and protocol through a Resolver, checks that policy allows the port and
// that the machine currently announces the service, and returns a signed Grant. It never creates
// access sessions or probes a target.
package nativeprivateaccess

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"reflect"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
)

// resolveMachineService authorizes one machine service. READ COMMITTED plus a row lock on the CLI session, not
// SERIALIZABLE: a reconnect storm of grants collided with the machine heartbeats on predicate locks (40001 and
// 53200 after the retries, 503 native_private_unavailable; same cause as metering.RecordRuntimeObservation,
// 263462f6e). Authority is re-checked at every use (machine_service_session_allowed compares the source
// generation and team fence), so a grant that read authority just before a revocation is refused at use.
// Deadlocks are still replayed.
func (r *SQLResolver) resolveMachineService(ctx context.Context, in Request, refused *refusal) (Target, error) {
	release, err := r.sessions.enter(ctx, in.UserID+"\x00"+in.CLIClientSessionID)
	if err != nil {
		return Target{}, err
	}
	defer release()
	var out Target
	inserted := false // kept over a replay: what follows the commit is then still done
	err = db.RetrySerializable(ctx, func() (e error) {
		*refused = refusal{}
		out, e = r.resolveMachineServiceAttempt(ctx, in, &inserted, refused)
		return e
	})
	return out, err
}

func (r *SQLResolver) resolveMachineServiceAttempt(ctx context.Context, in Request, inserted *bool, refused *refusal) (target Target, returnErr error) {
	protocol, port, e := wire.ParseRoute(in.RouteID)
	if e != nil || in.Protocol != protocol {
		return Target{}, ErrInvalid
	}
	tx, e := r.database.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if e != nil {
		return Target{}, e
	}
	defer func() {
		returnErr = preserveNativeSQLTransactionCleanup(returnErr, tx.Rollback())
	}()
	// Grants of one CLI session queue here, so the existing-session lookup and the insert below cannot both miss
	// and issue two sessions, and the SDK operation count is read after the previous grant's insert.
	var email, name, token string
	if e := tx.QueryRowContext(ctx, `SELECT u.primary_email,u.display_name,CASE WHEN c.api_token_id IS NULL AND c.recipe_id IS NULL THEN '' ELSE coalesce(nullif(t.name,''),nullif(r.name,''),'token') END
 FROM paperboat.cli_client_sessions c JOIN paperboat.users u ON u.id=c.user_id LEFT JOIN paperboat.api_tokens t ON t.id=c.api_token_id LEFT JOIN paperboat.recipes r ON r.id=c.recipe_id
 WHERE c.id=$1 AND c.user_id=$2 FOR NO KEY UPDATE OF c`, in.CLIClientSessionID, in.UserID).Scan(&email, &name, &token); e != nil {
		return Target{}, mapResolveError(e)
	}
	if token != "" { // it acts as its creator, who is not the one connecting
		email, name = "", ""
	}
	if e := auth.AuthorizeAPITokenSession(ctx, tx, in.UserID, in.CLIClientSessionID, in.ResourceID, "private_access", port); e != nil {
		if e == auth.ErrOutsideTokenScope {
			refused.reason = refusalReason(e)
			return Target{}, ErrDenied
		}
		return Target{}, e
	}
	if e := auth.AuthorizeRecipeSession(ctx, tx, in.UserID, in.CLIClientSessionID, in.ResourceID, "private_access", port); e != nil {
		if e == auth.ErrOutsideReach {
			refused.reason = refusalReason(e)
			return Target{}, ErrDenied
		}
		return Target{}, e
	}
	authority, e := machineservices.ResolveTx(ctx, tx, in.UserID, in.ResourceID, port)
	if e != nil {
		if pureNativeRejection(e, machineservices.ErrDenied) {
			if off, offErr := machineservices.TeamPrivateAccessOffTx(ctx, tx, in.UserID, in.ResourceID); offErr == nil && off {
				refused.reason = refusalReason(machineservices.ErrTeamPrivateAccessOff)
				return Target{}, machineservices.ErrTeamPrivateAccessOff
			}
			e = machineservices.SSODueTx(ctx, tx, in.UserID, in.ResourceID, "", "", port, "", ErrDenied)
			if e == ErrDenied {
				e = machineservices.PortBlockedTx(ctx, tx, in.UserID, in.ResourceID, port, ErrDenied)
			}
			refused.reason = refusalReason(e)
			return Target{}, e
		}
		return Target{}, e
	}
	if _, token := auth.SDKSessionFromContext(ctx); token {
		scope, _ := workspace.FromContext(ctx)
		if authority.TeamID != scope.TeamID {
			refused.reason = "outside_token_scope"
			return Target{}, ErrDenied
		}
	}
	now := r.now()
	out := Target{AccountID: in.AccountID, UserID: in.UserID, ResourceKind: "machine_service", ResourceID: in.ResourceID, MachineID: in.ResourceID, RouteID: in.RouteID, Protocol: protocol, TargetScheme: protocol, PolicyGeneration: authority.Generation, Email: email, Name: name, TokenName: token}
	// No FOR SHARE: a share lock on rows the machine heartbeat rewrites would make the grant wait on every heartbeat.
	var services []byte
	var snapshotExpiry time.Time
	e = tx.QueryRowContext(ctx, `SELECT m.environment_id,s.installation_generation,s.boot_id,s.generation,CASE WHEN $5='udp' THEN s.udp_services ELSE s.services END,s.expires_at FROM paperboat.user_machines m JOIN paperboat.machine_service_snapshots s ON s.machine_id=m.id AND s.installation_generation=m.installation_generation JOIN paperboat.control_environments env ON env.id=m.environment_id AND env.owner_user_id=m.user_id AND env.desired_state='active' AND env.revoked_at IS NULL WHERE m.id=$1 AND m.online AND m.state='online' AND s.expires_at>$2 AND EXISTS(SELECT 1 FROM paperboat.cli_client_sessions c WHERE c.id=$3 AND c.user_id=$4 AND c.state='active' AND c.revoked_at IS NULL) `, in.ResourceID, now, in.CLIClientSessionID, in.UserID, protocol).Scan(&out.EnvironmentID, &out.InstallationGeneration, &out.BootID, &out.AnnouncementGeneration, &services, &snapshotExpiry)
	if e != nil {
		return Target{}, mapResolveError(e)
	}
	var ports []wire.Port
	if e = json.Unmarshal(services, &ports); e != nil {
		return Target{}, e
	}
	for _, p := range ports {
		if p.Port == port && wire.ValidPort(p) {
			out.TargetAddress = p.Address()
			break
		}
	}
	if out.TargetAddress == "" {
		return Target{}, ErrServiceNotAnnounced
	}
	out.ResourceGeneration = out.InstallationGeneration
	out.RouteGeneration = out.PolicyGeneration
	out.TargetGeneration = out.AnnouncementGeneration
	// Reuse the exact capability-only session. Resolving current authority must not
	// extend its lifetime; issuance can create a replacement after expiration.
	tokenOperation := ""
	if _, token := auth.SDKSessionFromContext(ctx); token {
		tokenOperation = in.OperationID
	}
	e = tx.QueryRowContext(ctx, `SELECT id FROM paperboat.user_machine_access_sessions WHERE user_id=$1 AND user_machine_id=$2 AND cli_client_session_id=$3 AND machine_service_port=$4 AND machine_service_source_kind=$5 AND machine_service_source_id=$6 AND machine_service_source_generation=$7 AND team_id IS NOT DISTINCT FROM nullif($8,'') AND state='active' AND revoked_at IS NULL AND expires_at>$9 AND ($10='' OR operation_id=$10) AND machine_service_team_fence=paperboat.machine_service_team_fence(user_id,user_machine_id,machine_service_source_kind,machine_service_source_id,team_id) ORDER BY created_at DESC LIMIT 1`, in.UserID, in.ResourceID, in.CLIClientSessionID, port, authority.SourceKind, authority.SourceID, authority.Generation, authority.TeamID, now, tokenOperation).Scan(&out.AccessSessionID)
	if pureNativeRejection(e, sql.ErrNoRows) {
		if token, ok := auth.SDKSessionFromContext(ctx); ok {
			if err := planlimits.CheckSDKCount(ctx, func(ctx context.Context, q string, args ...any) planlimits.SDKRow {
				return tx.QueryRowContext(ctx, q, args...)
			}, in.UserID, token); err != nil {
				return Target{}, err
			}
		}
		*inserted = true
		out.AccessSessionID = "session_" + uuid.NewString()
		_, e = tx.ExecContext(ctx, `INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,team_id,capabilities,operation_id,machine_service_port,machine_service_source_kind,machine_service_source_id,machine_service_source_generation,machine_service_team_fence) VALUES('control_plane_signed',$1,$2,$3,$4,$5,'',$6,nullif($7,''),ARRAY['private_access'],$8,$9,$10,$11,$12,paperboat.machine_service_team_fence($3,$2,$10,$11,nullif($7,'')))`, out.AccessSessionID, in.ResourceID, in.UserID, out.EnvironmentID, in.CLIClientSessionID, admission.Deadline(now, r.AdmissionLifetime), authority.TeamID, in.OperationID, port, authority.SourceKind, authority.SourceID, authority.Generation)
	}
	if e != nil {
		return Target{}, e
	}
	if e = tx.Commit(); e != nil {
		return Target{}, e
	}
	if *inserted {
		if e = r.announceSession(ctx, out.MachineID, authority.TeamID, in.UserID); e != nil {
			return Target{}, e
		}
	}
	return out, nil
}

// announceSession tells the machine about a new session after its commit, not by a trigger inside the transaction: every
// session of one machine bumps the same topic row (see usermachines.renewPeerNetwork). A machine always knows its own
// account's computers, but a team member with no standing right on it only while a session of theirs lasts: without the
// peer_network topic, the one its signed network renews on, it kept closing their connections once the first had expired.
// A team's session opened without its SSO sign-in by somebody who may is recorded (teams.SSOGuardTx).
func (r *SQLResolver) announceSession(ctx context.Context, machineID, teamID, account string) error {
	publish := `SELECT paperboat.publish_access_session_topic($1::text[])`
	if teamID != "" {
		if err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return teams.SSOGuardTx(ctx, tx, teamID, account) }); err != nil {
			return err
		}
		publish = `SELECT paperboat.publish_team_access_session_topics($1::text[])`
	}
	_, err := r.database.ExecContext(ctx, publish, "{"+machineID+"}")
	return err
}

type nativeSQLTransactionCleanupFailure struct {
	operation error
	rollback  error
}

func (*nativeSQLTransactionCleanupFailure) Error() string {
	return "native private access transaction cleanup failed"
}

func (failure *nativeSQLTransactionCleanupFailure) Unwrap() []error {
	return []error{failure.operation, failure.rollback}
}

func preserveNativeSQLTransactionCleanup(operation, rollback error) error {
	if rollback == nil || isExactSQLTransactionDone(rollback) {
		return operation
	}
	return &nativeSQLTransactionCleanupFailure{operation: operation, rollback: rollback}
}

func isExactSQLTransactionDone(err error) bool {
	if reflect.TypeOf(err) != reflect.TypeOf(sql.ErrTxDone) {
		return false
	}
	return err == sql.ErrTxDone
}

// Current is what the publishing machine is told about a live grant: until when the answer holds and, for a LAN service,
// what is published, which the machine checks the target against itself before it dials.
type Current struct {
	ExpiresAt time.Time         `json:"expires_at"`
	Service   *PublishedService `json:"service,omitempty"`
	// Denied are targets (IP, DNS name or CIDR) a deny rule closes to this grant: the machine refuses an address it
	// resolved that is one of them.
	Denied []string `json:"denied,omitempty"`
}

// PublishedService is a LAN service's kind ("host" or "subnet"), target (IP, DNS name or CIDR) and network ("" while
// unknown). ID is the host or subnet service, for an app the one it stands on.
type PublishedService struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Target  string `json:"target"`
	Network string `json:"network"`
}

// MachineServiceCurrent never creates access sessions or probes a target. The
// authenticated runtime presents the verified caller and exact signed binding (any native kind).
func (r *SQLResolver) MachineServiceCurrent(ctx context.Context, in Request, session string, expected Target) (Current, error) {
	if in.UserID == "" || in.AccountID != in.UserID || session == "" {
		return Current{}, ErrDenied
	}
	if in.ResourceKind == "machine_lan_service" || in.ResourceKind == "machine_exit" {
		return r.networkCurrent(ctx, in, session, expected)
	}
	if in.ResourceKind != "machine_service" {
		return Current{}, ErrDenied
	}
	protocol, port, e := wire.ParseRoute(in.RouteID)
	if e != nil {
		return Current{}, ErrDenied
	}
	// The announcement generation only has to be no older than the one the binding was issued under:
	// an unrelated service starting or stopping on the machine advances it, and must not end access
	// to a service that is still announced (the exact port is checked against the current set below).
	var current, online bool
	var expiry time.Time
	var services []byte
	e = r.database.QueryRowContext(ctx, `SELECT paperboat.machine_service_session_allowed(a.id),s.expires_at,CASE WHEN $11='udp' THEN s.udp_services ELSE s.services END,m.online FROM paperboat.user_machine_access_sessions a JOIN paperboat.user_machines m ON m.id=a.user_machine_id JOIN paperboat.machine_service_snapshots s ON s.machine_id=m.id WHERE a.id=$1 AND a.user_id=$2 AND a.cli_client_session_id=$3 AND a.user_machine_id=$4 AND a.machine_service_port=$5 AND a.machine_service_source_generation=$6 AND m.environment_id=$7 AND m.installation_generation=$8 AND s.installation_generation=$8 AND s.boot_id=$9 AND s.generation>=$10`, session, in.UserID, in.CLIClientSessionID, in.ResourceID, port, expected.PolicyGeneration, expected.EnvironmentID, expected.InstallationGeneration, expected.BootID, expected.AnnouncementGeneration, protocol).Scan(&current, &expiry, &services, &online)
	if pureNativeRejection(e, sql.ErrNoRows) {
		return Current{}, ErrDenied
	}
	if e != nil {
		return Current{}, e
	}
	if !current {
		return Current{}, ErrDenied
	}
	var ports []wire.Port
	if e = json.Unmarshal(services, &ports); e != nil {
		return Current{}, e
	}
	found := false
	for _, p := range ports {
		if p.Port == port && p.Address() == expected.TargetAddress {
			found = true
		}
	}
	if !found || expected.ResourceID != in.ResourceID || expected.RouteID != in.RouteID || expected.ResourceGeneration != expected.InstallationGeneration || expected.RouteGeneration != expected.PolicyGeneration || expected.TargetGeneration != expected.AnnouncementGeneration || expected.Protocol != protocol || expected.TargetScheme != protocol {
		return Current{}, ErrDenied
	}

	if !online || !expiry.After(r.now()) {
		return Current{}, ErrAuthorityUnavailable
	}
	return Current{ExpiresAt: expiry}, nil
}
