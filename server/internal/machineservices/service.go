// Package machineservices owns exact machine-port policy and short-lived runtime
// announcements. Announcements describe availability; they never confer access.
package machineservices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/limits"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machinealias"
	"github.com/pinksaucepasta/paperboat/server/internal/naming"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// MaxMachines is limits.Limits.MachinesPerService.
func MaxMachines() int { return limits.Teams().MachinesPerService }

// MaxCandidateMachines bounds the online machines with a service snapshot that one list examines before the
// per-port authority check selects at most MaxMachines of them.
func MaxCandidateMachines() int { return 4 * MaxMachines() }

// MaxBrowserPolicies is limits.Limits.ServiceBrowserPolicies.
func MaxBrowserPolicies() int { return limits.Teams().ServiceBrowserPolicies }

const SnapshotLifetime = 30 * time.Second

var ErrDenied = errors.New("machine service access denied")

// ErrTeamPrivateAccessOff is a denial with a reason the caller can act on: the machine is shared into
// the caller's team with a private_access grant, but the team does not allow private access yet.
var ErrTeamPrivateAccessOff = errors.New("team private access is off")
var ErrConflict = errors.New("machine service generation conflict")

// ErrTeamOwned refuses the automatic private access switch of a team's machine: only the team's policy decides it.
var ErrTeamOwned = errors.New("a team's machine has no automatic private access switch")

// ErrLimit refuses a machine announcing services when its owner already has MaxMachines() machines with
// live services while online (limits.Limits.MachinesPerService).
var ErrLimit = errors.New("machine service limit reached")

type Authority struct {
	SourceKind, SourceID, TeamID string
	Generation                   int64
}
type Service struct {
	LocalAccessBaseDomain string
	DB                    *sql.DB
	database              *db.DB
	Now                   func() time.Time
	// Lease is how long a stored snapshot stays valid without a new report (the server sets LeaseFor). An unchanged
	// report renews it only once less than half is left. Zero means SnapshotLifetime.
	Lease time.Duration
}

// LeaseFor is the snapshot lease for a server that marks a silent machine offline after offlineAfter. Listing and
// grants also require the machine online, so presence still ends a snapshot at once; the lease only has to outlive
// the host's longest gap between reports (wire.MaximumReportGap) with room for one missed report. It was the 90 s
// offline cutoff while hosts report every 2-6 minutes: a host serving a port was listed for 90 s after each change and
// then missing, and `pb access machine` waited 20 s for a port the target was serving (P-26).
func LeaseFor(offlineAfter time.Duration) time.Duration {
	return max(offlineAfter, 4*wire.MaximumReportGap)
}

func (s *Service) lease() time.Duration {
	if s.Lease > 0 {
		return s.Lease
	}
	return SnapshotLifetime
}

// serviceCleanupFailure keeps an operation failure and its transaction/row
// cleanup failure discoverable without exposing either error's text.
type serviceCleanupFailure struct {
	operation error
	cleanup   error
}

func (*serviceCleanupFailure) Error() string { return "machine service cleanup failed" }

func (e *serviceCleanupFailure) Unwrap() []error {
	causes := make([]error, 0, 2)
	if e.operation != nil {
		causes = append(causes, e.operation)
	}
	if e.cleanup != nil {
		causes = append(causes, e.cleanup)
	}
	return causes
}

func withServiceCleanupFailure(operation, cleanup error) error {
	if cleanup == nil {
		return operation
	}
	return &serviceCleanupFailure{operation: operation, cleanup: cleanup}
}

func withServiceRollbackFailure(operation, rollback error) error {
	if rollback == sql.ErrTxDone {
		return operation
	}
	return withServiceCleanupFailure(operation, rollback)
}

func captureServiceRollback(tx *sql.Tx, result *error) {
	if err := tx.Rollback(); err != nil {
		*result = withServiceRollbackFailure(*result, err)
	}
}

func New(database *db.DB, localAccessBaseDomain string) *Service {
	return &Service{DB: database.SQL(), database: database, Now: time.Now, LocalAccessBaseDomain: localAccessBaseDomain}
}
func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// ResolveTx selects explicit authority first. Multiple team paths are ambiguous;
// callers must not silently choose a tenant. No runtime or origin is consulted.
func ResolveTx(ctx context.Context, tx *sql.Tx, actor, machine string, port int) (authority Authority, resultErr error) {
	rows, e := tx.QueryContext(ctx, `SELECT source_kind,source_id,source_generation,coalesce(team_id,'') FROM paperboat.machine_service_authorities($1,$2,$3) ORDER BY CASE WHEN team_id IS NULL THEN 0 ELSE 1 END,CASE WHEN source_kind='automatic' THEN 1 ELSE 0 END,source_kind,source_id,team_id`, actor, machine, port)
	if e != nil {
		return Authority{}, e
	}
	defer func() {
		resultErr = withServiceCleanupFailure(resultErr, rows.Close())
	}()
	var out Authority
	seen := false
	for rows.Next() {
		var a Authority
		if e = rows.Scan(&a.SourceKind, &a.SourceID, &a.Generation, &a.TeamID); e != nil {
			return Authority{}, e
		}
		if !seen {
			out = a
			seen = true
		}
		if out.TeamID != "" && a.TeamID != out.TeamID {
			return Authority{}, ErrDenied
		}
	}
	if e = rows.Err(); e != nil {
		return Authority{}, e
	}
	if !seen {
		return Authority{}, ErrDenied
	}
	return out, nil
}

type machinePort struct {
	machine string
	port    int32
}

// grantedPortsSQL is machine_service_authorities and ResolveTx's choice between its rows for many (machine, port)
// pairs of one actor at once: each rule is read once per team, not once per port. It only filters a list; every
// connection is still decided by ResolveTx. TestListMatchesResolveTxOnPostgres keeps the two equal.
const grantedPortsSQL = `WITH pair AS (
 SELECT DISTINCT machine,port FROM unnest($2::text[],$3::int[]) p(machine,port) WHERE port BETWEEN 1 AND 65535
), host AS MATERIALIZED (
 SELECT m.id,m.user_id,m.owner_team_id,m.installation_generation,m.personal_auto_enabled
 FROM paperboat.user_machines m JOIN paperboat.users owner ON owner.id=m.user_id AND (owner.status='active' OR m.owner_team_id IS NOT NULL)
 WHERE m.id=ANY($2) AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 AND m.state NOT IN ('pending','revoked','deleted') AND m.seat_state='occupied'
 AND EXISTS(SELECT 1 FROM paperboat.users u WHERE u.id=$1 AND u.status='active')
 AND NOT paperboat.machine_policy_denies($1, m.id, 'private_access')
), team AS MATERIALIZED (
 SELECT t.team_id,CASE WHEN t.owner_account=$1 THEN 'owner' ELSE member.role END AS role,
  paperboat.team_member_sso_ok(t.team_id,$1) AS sso_ok,p.id AS policy_id
 FROM paperboat.team_members member JOIN paperboat.teams t ON t.team_id=member.team_id AND t.deleted_at IS NULL
 LEFT JOIN paperboat.workspace_policies p ON p.team_id=t.team_id AND p.allow_private_access
 WHERE member.account_id=$1 AND member.active AND paperboat.team_paid_entitled(t.team_id)
), bound AS MATERIALIZED (
 SELECT h.id AS machine,team.team_id,team.policy_id FROM team
 JOIN paperboat.team_resource_bindings b ON b.team_id=team.team_id AND b.resource_kind='machine' AND b.active
 JOIN host h ON h.id=b.resource_id
 WHERE team.sso_ok AND ((h.owner_team_id IS NULL AND b.owner_account=h.user_id) OR h.owner_team_id=team.team_id)
), rule AS MATERIALIZED (
 SELECT r.policy_id,r.target_kind,r.target_id,r.deny,r.ports
 FROM team JOIN paperboat.workspace_policy_rules r ON r.policy_id=team.policy_id AND r.action='private_access'
 WHERE r.subject_kind='all' OR (r.subject_kind='account' AND r.subject_id=$1)
  OR (r.subject_kind='role' AND (r.subject_id='member' OR r.subject_id=team.role OR (r.subject_id='admin' AND team.role='owner')))
  OR (r.subject_kind='group' AND EXISTS(SELECT 1 FROM paperboat.workspace_policy_groups g
   WHERE g.policy_id=r.policy_id AND g.group_name=r.subject_id AND g.account_id=$1))
), matching AS (
 SELECT b.machine,b.team_id,r.deny,r.ports FROM bound b JOIN rule r ON r.policy_id=b.policy_id AND r.target_kind='all_machines'
 UNION ALL
 SELECT b.machine,b.team_id,r.deny,r.ports FROM bound b JOIN rule r ON r.policy_id=b.policy_id AND r.target_kind='machine' AND r.target_id=b.machine
 UNION ALL
 SELECT b.machine,b.team_id,r.deny,r.ports FROM bound b
 JOIN paperboat.workspace_policy_tags tg ON tg.policy_id=b.policy_id AND tg.machine_id=b.machine
 JOIN rule r ON r.policy_id=b.policy_id AND r.target_kind='tag' AND r.target_id=tg.tag
), reach AS MATERIALIZED (
 SELECT machine,team_id,coalesce(range_agg(ports) FILTER (WHERE NOT deny),'{}'::int4multirange)
  -coalesce(range_agg(ports) FILTER (WHERE deny),'{}'::int4multirange) AS ports FROM matching GROUP BY 1,2
), target AS MATERIALIZED (
 SELECT pair.machine,pair.port,a.address FROM pair, LATERAL (VALUES ('127.0.0.1:'||pair.port),('[::1]:'||pair.port)) a(address)
), explicit AS MATERIALIZED (
 SELECT h.id AS machine,x.port,'lazy_policy'::text AS kind,p.id,p.account_id,p.access_mode,NULL::text AS owner_team_id
 FROM host h JOIN paperboat.lazy_access_policies p ON p.machine_id=h.id
 JOIN target x ON x.machine=h.id AND x.address=p.target_address
 WHERE p.authorization_source='explicit' AND p.installation_generation=h.installation_generation AND p.deleted_at IS NULL AND p.expires_at>now()
 UNION ALL
 SELECT h.id,x.port,'tunnel',t.id,t.account_id,t.access_mode,t.owner_team_id
 FROM host h JOIN paperboat.tunnels t ON t.created_by_host_id=h.id JOIN paperboat.tunnel_routes r ON r.tunnel_id=t.id
 JOIN target x ON x.machine=h.id AND x.address=r.origin_address
 WHERE t.account_id=h.user_id AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now())
 AND r.protocol='private_tcp' AND r.desired_state='active' AND r.deleted_at IS NULL
), authority AS (
 SELECT e.machine,e.port,NULL::text AS team_id FROM explicit e JOIN host h ON h.id=e.machine
 WHERE h.owner_team_id IS NULL AND h.user_id=$1 AND e.account_id=h.user_id AND e.access_mode='private' AND e.owner_team_id IS NULL
  AND NOT EXISTS(SELECT 1 FROM paperboat.service_denies($1,NULL,e.machine,e.port) d WHERE d.kind='port')
 UNION ALL
 SELECT e.machine,e.port,b.team_id FROM explicit e JOIN host h ON h.id=e.machine
 JOIN paperboat.team_resource_bindings b ON b.resource_kind=e.kind AND b.resource_id=e.id AND b.owner_account=h.user_id AND b.active
 JOIN team ON team.team_id=b.team_id AND team.sso_ok
 JOIN paperboat.team_resource_grants g ON g.team_id=b.team_id AND g.account_id=$1 AND g.resource_kind=e.kind AND g.resource_id=e.id
  AND g.active AND g.permission IN ('use','manage') AND paperboat.grant_counts(g)
 WHERE (e.owner_team_id IS NULL OR e.owner_team_id=b.team_id)
  AND (e.owner_team_id=b.team_id OR (h.owner_team_id IS NULL AND e.access_mode='team') OR h.owner_team_id=b.team_id)
  AND NOT EXISTS(SELECT 1 FROM paperboat.service_denies($1,b.team_id,e.machine,e.port) d WHERE d.kind='port')
 UNION ALL
 SELECT pair.machine,pair.port,NULL FROM pair JOIN host h ON h.id=pair.machine
 WHERE (pair.port IN (80,443) OR pair.port>=1024) AND h.owner_team_id IS NULL AND h.user_id=$1 AND h.personal_auto_enabled
  AND NOT EXISTS(SELECT 1 FROM paperboat.service_denies($1,NULL,pair.machine,pair.port) d WHERE d.kind='port')
 UNION ALL
 SELECT pair.machine,pair.port,reach.team_id FROM pair JOIN reach ON reach.machine=pair.machine AND reach.ports@>pair.port
 -- no deny on a service naming the port; asked only where a policy has one
 WHERE NOT CASE WHEN (SELECT bool_or(deny AND target_kind IN ('service','machine_services','all_services')) FROM rule)
  THEN EXISTS(SELECT 1 FROM paperboat.service_denies($1,reach.team_id,pair.machine,pair.port) d WHERE d.kind='port') ELSE false END
 UNION ALL
 -- a service: rule on a name for the port
 SELECT pair.machine,pair.port,w.team_id FROM pair JOIN paperboat.machine_port_names n ON n.machine_id=pair.machine AND n.port=pair.port AND n.kind='port' AND n.scope='machine'
 JOIN host h ON h.id=pair.machine
 CROSS JOIN LATERAL (SELECT NULL::text AS team_id WHERE h.owner_team_id IS NULL AND h.user_id=$1 UNION ALL SELECT b.team_id FROM bound b WHERE b.machine=pair.machine) w
 WHERE paperboat.service_reach_allowed($1,w.team_id,n.id,pair.port)
)
SELECT machine,port FROM authority WHERE NOT paperboat.machine_policy_denies_port($1,machine,'private_access',port)
 GROUP BY 1,2 HAVING bool_or(team_id IS NULL) OR count(DISTINCT team_id)=1`

// grantedPortsTx makes ResolveTx's decision for many machine ports in one query.
func grantedPortsTx(ctx context.Context, tx *sql.Tx, actor string, machines []string, ports []int32) (granted map[machinePort]bool, resultErr error) {
	granted = map[machinePort]bool{}
	if len(machines) == 0 {
		return granted, nil
	}
	rows, e := tx.QueryContext(ctx, grantedPortsSQL, actor, machines, ports)
	if e != nil {
		return nil, e
	}
	defer func() {
		resultErr = withServiceCleanupFailure(resultErr, rows.Close())
	}()
	for rows.Next() {
		var p machinePort
		if e = rows.Scan(&p.machine, &p.port); e != nil {
			return nil, e
		}
		granted[p] = true
	}
	return granted, rows.Err()
}

// ErrPortBlockedByOwner and ErrPortBlockedByTeam are denials of one port by a deny rule, to an actor who may use private
// access on the machine otherwise: of the machine's owner in Personal, who can change it, or of the team, whose admins can.
var (
	ErrPortBlockedByOwner = errors.New("an access rule of the machine's owner blocks this port")
	ErrPortBlockedByTeam  = errors.New("an access rule of the team blocks this port")
)

// PortBlockedTx names the deny rule behind a refused port, or returns refusal. Only who reaches some port of the machine
// by a workspace's rules, or owns it, is told: to everybody else the machine and the port stay unknown.
func PortBlockedTx(ctx context.Context, tx *sql.Tx, actor, machine string, port int, refusal error) error {
	var by string
	e := tx.QueryRowContext(ctx, `WITH m AS (
 SELECT owner_team_id IS NULL AS personal, owner_team_id IS NULL AND user_id=$1 AND personal_auto_enabled AS own FROM paperboat.user_machines
 WHERE id=$2 AND revoked_at IS NULL AND deleted_at IS NULL AND state NOT IN ('pending','revoked','deleted') AND seat_state='occupied'
  AND NOT paperboat.machine_policy_denies($1,$2,'private_access')
), reach AS (
 SELECT b.team_id FROM m CROSS JOIN paperboat.team_resource_bindings b WHERE b.resource_kind='machine' AND b.resource_id=$2 AND b.active
  AND paperboat.team_machine_bound_for($1,b.team_id,$2)
  AND NOT isempty(paperboat.workspace_policy_ports($1,b.team_id,$2,'private_access')-paperboat.machine_policy_denied_ports($1,$2,'private_access'))
)
SELECT CASE
 WHEN personal AND (own OR EXISTS(SELECT 1 FROM reach)) AND paperboat.machine_policy_denies_port($1,$2,'private_access',$3::int)
  OR own AND EXISTS(SELECT 1 FROM paperboat.service_denies($1,NULL,$2,$3::int) d WHERE d.kind='port') THEN 'owner'
 WHEN EXISTS(SELECT 1 FROM reach CROSS JOIN LATERAL paperboat.service_denies($1,reach.team_id,$2,$3::int) d WHERE d.kind='port') THEN 'team'
 ELSE '' END FROM m`, actor, machine, port).Scan(&by)
	switch {
	case errors.Is(e, sql.ErrNoRows), e == nil && by == "":
		return refusal
	case e != nil:
		return e
	case by == "owner":
		return ErrPortBlockedByOwner
	}
	return ErrPortBlockedByTeam
}

// TeamPrivateAccessOffTx reports whether the actor holds a private_access grant on the machine through
// a team that has not turned private access on: the only thing between them and the ports.
func TeamPrivateAccessOffTx(ctx context.Context, tx *sql.Tx, actor, machine string) (bool, error) {
	var off bool
	e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b JOIN paperboat.workspace_policies p ON p.team_id=b.team_id AND NOT p.allow_private_access
 WHERE b.resource_kind='machine' AND b.resource_id=$2 AND b.active AND paperboat.team_machine_bound_for($1,b.team_id,$2)
 AND NOT isempty(paperboat.workspace_policy_rule_ports($1,b.team_id,$2,'private_access')))`, actor, machine).Scan(&off)
	return off, e
}

// ssoDueSQL: would a team whose SSO sign-in the actor $1 lacks let them reach machine $2 otherwise: on port $3, at its
// published service $4 on that port (at $5 when it is a subnet), or (port 0) as an exit node,
// of workspace $6 when that is named ("personal" or a team).
const ssoDueSQL = `SELECT EXISTS(SELECT 1 FROM paperboat.team_members member JOIN paperboat.teams t ON t.team_id=member.team_id AND t.deleted_at IS NULL
 JOIN paperboat.team_resource_bindings b ON b.team_id=t.team_id AND b.active LEFT JOIN paperboat.workspace_policies w ON w.team_id=t.team_id
 WHERE member.account_id=$1 AND member.active AND ($6::text='' OR t.team_id=$6) AND NOT paperboat.team_member_sso_ok(t.team_id,$1) AND paperboat.team_paid_entitled(t.team_id)
 AND NOT ($4::text='' AND (paperboat.machine_policy_denies_port($1,$2,'private_access',$3::int)
  OR EXISTS(SELECT 1 FROM paperboat.service_denies($1,t.team_id,$2,$3::int) d WHERE d.kind='port')))
 -- a way in through another team was refused for another reason (more than one team): the sign-in does not help
 AND NOT EXISTS(SELECT 1 FROM paperboat.machine_service_authorities($1,$2,$3::int) WHERE $4='')
 AND NOT EXISTS(SELECT 1 FROM paperboat.machine_exit_authorities($1,$2) x WHERE $3::int=0 AND ($6::text='' OR coalesce(x.team_id,'personal')=$6))
 AND NOT EXISTS(SELECT 1 FROM paperboat.machine_lan_service_authorities($1,$2,$4,$3::int,nullif($5::text,'')) WHERE $4<>'')
 AND (b.resource_kind='machine' AND b.resource_id=$2 AND CASE WHEN $3::int=0
   THEN EXISTS(SELECT 1 FROM paperboat.machine_exit_offers o WHERE o.machine_id=$2 AND o.team_id=t.team_id) AND NOT isempty(paperboat.workspace_policy_rule_ports($1,t.team_id,$2,'exit_node'))
   ELSE $4='' AND w.allow_private_access AND paperboat.workspace_policy_rule_ports($1,t.team_id,$2,'private_access') @> $3::int
    OR EXISTS(SELECT 1 FROM paperboat.machine_port_names n WHERE n.machine_id=$2 AND n.owner_team_id=t.team_id AND (n.id=$4 OR $4='' AND n.kind='port' AND n.port=$3::int)
     AND NOT paperboat.service_policy_ports($1,w.id,member.role,n.id,$2,true,nullif($5,'')) @> $3::int
     AND (n.kind<>'port' AND n.created_by=$1 OR w.allow_private_access AND paperboat.service_policy_ports($1,w.id,member.role,n.id,$2,false,nullif($5,'')) @> $3::int)) END
  OR $4='' AND EXISTS(SELECT 1 FROM (
    SELECT 'tunnel' AS kind,x.id,x.access_mode,x.owner_team_id FROM paperboat.tunnels x JOIN paperboat.tunnel_routes r ON r.tunnel_id=x.id
     WHERE x.created_by_host_id=$2 AND x.account_id=b.owner_account AND x.desired_state='active' AND x.deleted_at IS NULL AND (x.expires_at IS NULL OR x.expires_at>now())
     AND r.protocol='private_tcp' AND r.desired_state='active' AND r.deleted_at IS NULL AND r.origin_address IN ('127.0.0.1:'||$3::int,'[::1]:'||$3::int)
    UNION ALL SELECT 'lazy_policy',p.id,p.access_mode,NULL FROM paperboat.lazy_access_policies p JOIN paperboat.user_machines i ON i.id=p.machine_id AND i.installation_generation=p.installation_generation
     WHERE p.machine_id=$2 AND p.authorization_source='explicit' AND p.deleted_at IS NULL AND p.expires_at>now() AND p.target_address IN ('127.0.0.1:'||$3::int,'[::1]:'||$3::int)) e
   JOIN paperboat.user_machines m ON m.id=$2 AND m.user_id=b.owner_account
   JOIN paperboat.team_resource_grants g ON g.team_id=t.team_id AND g.account_id=$1 AND g.resource_kind=e.kind AND g.resource_id=e.id AND g.active AND g.permission IN ('use','manage') AND paperboat.grant_counts(g)
   WHERE e.kind=b.resource_kind AND e.id=b.resource_id
   AND (e.owner_team_id=t.team_id OR e.owner_team_id IS NULL AND (m.owner_team_id=t.team_id OR m.owner_team_id IS NULL AND e.access_mode='team')))))`

// ssoDue names refusal's cause: teams.ErrSSORequired when only the SSO sign-in is missing. It never lets anybody in.
func ssoDue(row interface{ Scan(...any) error }, refusal error) error {
	var due bool
	if e := row.Scan(&due); e != nil {
		return e
	}
	if due {
		return teams.ErrSSORequired
	}
	return refusal
}

// SSODueTx is why a grant for port of machine, for its published service (at lanAddress in a subnet), or for its exit node
// (port 0) in workspace is refused; "" is any workspace.
func SSODueTx(ctx context.Context, tx *sql.Tx, actor, machine, service, lanAddress string, port int, workspace string, refusal error) error {
	return ssoDue(tx.QueryRowContext(ctx, ssoDueSQL, actor, machine, port, service, lanAddress, workspace), refusal)
}

func (s *Service) GetPolicy(ctx context.Context, actor, machine string) (wire.Policy, error) {
	p := wire.Policy{Schema: "paperboat.machine-service-policy/v1", MachineID: machine}
	e := s.DB.QueryRowContext(ctx, `SELECT machine_service_policy_generation,personal_auto_enabled FROM paperboat.user_machines WHERE id=$1 AND paperboat.machine_management_allowed($2,id)`, machine, actor).Scan(&p.Generation, &p.PersonalAutoEnabled)
	if machineServiceRowMissing(e) {
		e = ErrDenied
	}
	return p, e
}

// UpdatePolicy changes a machine's service policy; its serializable transaction is replayed after a
// serialization failure.
func (s *Service) UpdatePolicy(ctx context.Context, actor, machine string, in wire.PolicyUpdate) (wire.Policy, error) {
	var out wire.Policy
	err := db.RetrySerializable(ctx, func() (e error) {
		out, e = s.updatePolicyAttempt(ctx, actor, machine, in)
		return e
	})
	return out, err
}

func (s *Service) updatePolicyAttempt(ctx context.Context, actor, machine string, in wire.PolicyUpdate) (policy wire.Policy, resultErr error) {
	if in.ExpectedGeneration < 1 {
		return wire.Policy{}, wire.ErrInvalid
	}
	tx, e := db.BeginSerializable(ctx, s.DB)
	if e != nil {
		return wire.Policy{}, e
	}
	defer captureServiceRollback(tx, &resultErr)
	var gen int64
	var auto, teamOwned bool
	e = tx.QueryRowContext(ctx, `SELECT machine_service_policy_generation,personal_auto_enabled,owner_team_id IS NOT NULL FROM paperboat.user_machines WHERE id=$1 AND paperboat.machine_management_allowed($2,id) FOR UPDATE`, machine, actor).Scan(&gen, &auto, &teamOwned)
	if machineServiceRowMissing(e) {
		return wire.Policy{}, ErrDenied
	}
	if e != nil {
		return wire.Policy{}, e
	}
	if teamOwned {
		return wire.Policy{}, ErrTeamOwned
	}
	if gen != in.ExpectedGeneration {
		return wire.Policy{}, ErrConflict
	}
	p := wire.Policy{Schema: "paperboat.machine-service-policy/v1", MachineID: machine, Generation: gen + 1, PersonalAutoEnabled: in.PersonalAutoEnabled}
	_, e = tx.ExecContext(ctx, `UPDATE paperboat.user_machines SET personal_auto_enabled=$2,machine_service_policy_generation=$3 WHERE id=$1`, machine, in.PersonalAutoEnabled, p.Generation)
	if e != nil {
		return wire.Policy{}, e
	}
	_, e = tx.ExecContext(ctx, `UPDATE paperboat.user_machine_access_sessions SET state='revoked',revoked_at=now(),updated_at=now(),revocation_reason='machine_service_policy_changed' WHERE user_machine_id=$1 AND state='active' AND machine_service_source_kind='automatic'`, machine)
	if e != nil {
		return wire.Policy{}, e
	}
	if auto != in.PersonalAutoEnabled {
		if e = recordMachine(ctx, tx, actor, "machine.private_access_changed", machine,
			audit.Change{Field: "automatic_private_access", Before: auto, After: in.PersonalAutoEnabled}); e != nil {
			return wire.Policy{}, e
		}
	}
	// The host learns the toggle from the response to its next observation: its config topic sends one at once.
	if _, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],topic) FROM unnest(ARRAY['config','machine_services']) topic`, machine); e != nil {
		return wire.Policy{}, e
	}
	return p, tx.Commit()
}

// RuntimePolicy projects the machine's discovery policy. Every observation and snapshot of a machine asks for it, so
// the usual answer, the stored policy, is only read; a changed one is projected again under the machine's row lock,
// which orders the writes: an older projection never becomes the newest generation.
func (s *Service) RuntimePolicy(ctx context.Context, environment, machine string) (policy wire.RuntimePolicy, resultErr error) {
	p, e := projectRuntimePolicy(ctx, s.DB, environment, machine, "")
	if e != nil {
		return p, e
	}
	encoded, e := json.Marshal(p.ExplicitPorts)
	if e != nil {
		return p, e
	}
	e = s.DB.QueryRowContext(ctx, `SELECT generation FROM paperboat.machine_service_discovery_policies
 WHERE machine_id=$1 AND automatic_discovery_enabled=$2 AND explicit_ports=$3`, machine, p.AutomaticDiscoveryEnabled, encoded).Scan(&p.Generation)
	if !errors.Is(e, sql.ErrNoRows) {
		return p, e
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return p, e
	}
	defer captureServiceRollback(tx, &resultErr)
	if p, e = projectRuntimePolicy(ctx, tx, environment, machine, " FOR UPDATE"); e != nil {
		return p, e
	}
	if encoded, e = json.Marshal(p.ExplicitPorts); e != nil {
		return p, e
	}
	// Another projection may have written it meanwhile: only a changed policy bumps the generation.
	e = tx.QueryRowContext(ctx, `INSERT INTO paperboat.machine_service_discovery_policies(machine_id,generation,automatic_discovery_enabled,explicit_ports) VALUES($1,1,$2,$3)
 ON CONFLICT(machine_id) DO UPDATE SET
 generation=machine_service_discovery_policies.generation+1,
 automatic_discovery_enabled=EXCLUDED.automatic_discovery_enabled,explicit_ports=EXCLUDED.explicit_ports
 WHERE machine_service_discovery_policies.automatic_discovery_enabled IS DISTINCT FROM EXCLUDED.automatic_discovery_enabled OR machine_service_discovery_policies.explicit_ports IS DISTINCT FROM EXCLUDED.explicit_ports
 RETURNING generation`, machine, p.AutomaticDiscoveryEnabled, encoded).Scan(&p.Generation)
	if errors.Is(e, sql.ErrNoRows) {
		e = tx.QueryRowContext(ctx, `SELECT generation FROM paperboat.machine_service_discovery_policies WHERE machine_id=$1`, machine).Scan(&p.Generation)
	}
	if e != nil {
		return p, e
	}
	return p, tx.Commit()
}

// projectRuntimePolicy computes the policy from the machine, its audience and its explicit routes. lock is the row lock
// the machine is read with.
func projectRuntimePolicy(ctx context.Context, q interface {
	rowQuerier
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, environment, machine, lock string) (p wire.RuntimePolicy, resultErr error) {
	p.ExplicitPorts = []wire.Port{}
	e := q.QueryRowContext(ctx, `SELECT NOT paperboat.machine_policy_denies('',m.id,'private_access') AND ((owner_team_id IS NULL AND personal_auto_enabled) OR EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b JOIN paperboat.team_members member ON member.team_id=b.team_id AND member.active WHERE b.resource_kind='machine' AND b.resource_id=m.id AND b.active AND paperboat.team_machine_capability_allowed(member.account_id,b.team_id,m.id,'private_access'))) FROM paperboat.user_machines m WHERE id=$1 AND environment_id=$2 AND deleted_at IS NULL AND revoked_at IS NULL`+lock, machine, environment).Scan(&p.AutomaticDiscoveryEnabled)
	if machineServiceRowMissing(e) {
		return p, ErrDenied
	}
	if e != nil {
		return p, e
	}
	rows, e := q.QueryContext(ctx, `SELECT target_address FROM paperboat.lazy_access_policies WHERE machine_id=$1 AND environment_id=$2 AND authorization_source='explicit' AND deleted_at IS NULL AND expires_at>now() UNION SELECT r.origin_address FROM paperboat.tunnels t JOIN paperboat.tunnel_routes r ON r.tunnel_id=t.id WHERE t.created_by_host_id=$1 AND t.desired_state='active' AND t.deleted_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>now()) AND r.protocol='private_tcp' AND r.desired_state='active' AND r.deleted_at IS NULL`, machine, environment)
	if e != nil {
		return p, e
	}
	rowsClosed := false
	defer func() {
		if !rowsClosed {
			resultErr = withServiceCleanupFailure(resultErr, rows.Close())
		}
	}()
	for rows.Next() {
		var a string
		if e = rows.Scan(&a); e != nil {
			return p, e
		}
		h, n, e := net.SplitHostPort(a)
		if e != nil {
			continue
		}
		port, e := strconv.Atoi(n)
		if e != nil {
			continue
		}
		v := wire.Port{Port: port, AddressFamily: "ipv4"}
		if h == "::1" {
			v.AddressFamily = "ipv6"
		} else if h != "127.0.0.1" {
			continue
		}
		if wire.ValidPort(v) && !slices.Contains(p.ExplicitPorts, v) {
			p.ExplicitPorts = append(p.ExplicitPorts, v)
		}
	}
	if e = rows.Err(); e != nil {
		return p, e
	}
	slices.SortFunc(p.ExplicitPorts, func(a, b wire.Port) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.AddressFamily, b.AddressFamily)
	})
	if len(p.ExplicitPorts) > wire.MaxServices {
		p.ExplicitPorts = p.ExplicitPorts[:wire.MaxServices]
	}
	if e = rows.Close(); e != nil {
		rowsClosed = true
		return p, e
	}
	rowsClosed = true
	return p, nil
}

func (s *Service) RecordMachineServices(ctx context.Context, environment, machine string, in wire.Snapshot, observedAt time.Time) (policy wire.RuntimePolicy, resultErr error) {
	now := s.now()
	if observedAt.IsZero() || observedAt.After(now.Add(serverclock.Threshold)) || !observedAt.Add(SnapshotLifetime).After(now) {
		return policy, wire.ErrInvalid
	}
	lease := s.lease()
	expiry := observedAt.Add(lease)
	if expiry.After(now.Add(lease)) {
		expiry = now.Add(lease)
	}
	if e := wire.ValidateSnapshot(in, now); e != nil {
		return policy, e
	}
	policy, e := s.RuntimePolicy(ctx, environment, machine)
	if e != nil {
		return policy, e
	}
	for _, p := range in.Services {
		if !(wire.AutomaticPort(p.Port) && policy.AutomaticDiscoveryEnabled) && !slices.Contains(policy.ExplicitPorts, p) {
			return policy, ErrDenied
		}
	}
	for _, p := range in.UDPServices { // an explicit allow names a TCP address; its port covers UDP on either family
		if !(wire.AutomaticPort(p.Port) && policy.AutomaticDiscoveryEnabled) && !slices.ContainsFunc(policy.ExplicitPorts, func(allowed wire.Port) bool { return allowed.Port == p.Port }) {
			return policy, ErrDenied
		}
	}
	data, e := json.Marshal(in.Services)
	if e != nil {
		return policy, e
	}
	if in.Services == nil {
		data = []byte("[]")
	}
	udp, e := json.Marshal(append([]wire.Port{}, in.UDPServices...))
	if e != nil {
		return policy, e
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return policy, e
	}
	defer captureServiceRollback(tx, &resultErr)
	if len(in.Services)+len(in.UDPServices) > 0 {
		if e = machineServiceLimitTx(ctx, tx, machine); e != nil {
			if errors.Is(e, ErrLimit) {
				// A refused machine's earlier snapshot ends with the refusal. The limit counts online machines only and
				// a snapshot outlives its machine's presence (LeaseFor): one that went offline, was replaced and came
				// back would otherwise stay listed beside its replacement, past the limit, until its lease ran out.
				if _, x := tx.ExecContext(ctx, `UPDATE paperboat.machine_service_snapshots SET expires_at=$2 WHERE machine_id=$1 AND expires_at>$2`, machine, now); x != nil {
					return policy, x
				}
				if x := tx.Commit(); x != nil {
					return policy, x
				}
			}
			return policy, e
		}
	}
	result, e := tx.ExecContext(ctx, `INSERT INTO paperboat.machine_service_snapshots(machine_id,installation_generation,boot_id,started_at,generation,services,udp_services,expires_at,updated_at)
 SELECT id,$3,$4,$5,$6,$7,$11,$8,$9 FROM paperboat.user_machines WHERE id=$1 AND environment_id=$2 AND installation_generation=$3 AND revoked_at IS NULL AND deleted_at IS NULL
 ON CONFLICT(machine_id) DO UPDATE SET installation_generation=EXCLUDED.installation_generation,boot_id=EXCLUDED.boot_id,started_at=EXCLUDED.started_at,generation=EXCLUDED.generation,services=EXCLUDED.services,udp_services=EXCLUDED.udp_services,expires_at=EXCLUDED.expires_at,updated_at=EXCLUDED.updated_at
 WHERE EXCLUDED.installation_generation>machine_service_snapshots.installation_generation OR (EXCLUDED.installation_generation=machine_service_snapshots.installation_generation AND ((EXCLUDED.boot_id=machine_service_snapshots.boot_id AND EXCLUDED.started_at=machine_service_snapshots.started_at AND (EXCLUDED.generation>machine_service_snapshots.generation OR (EXCLUDED.generation=machine_service_snapshots.generation AND EXCLUDED.services=machine_service_snapshots.services AND EXCLUDED.udp_services=machine_service_snapshots.udp_services AND EXCLUDED.expires_at>=machine_service_snapshots.expires_at AND machine_service_snapshots.expires_at<$10))) OR (EXCLUDED.boot_id<>machine_service_snapshots.boot_id AND EXCLUDED.started_at>machine_service_snapshots.started_at)))`, machine, environment, in.InstallationGeneration, in.BootID, in.StartedAt, in.Generation, data, expiry, now, now.Add(lease/2), udp)
	if e != nil {
		return policy, fmt.Errorf("record machine services: %w", e)
	}
	n, e := result.RowsAffected()
	if e != nil {
		return policy, e
	}
	if n == 0 {
		// An unchanged report while more than half the stored lease is left writes nothing; anything else that
		// was not written is a stale generation or boot.
		var fresh bool
		if e = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.machine_service_snapshots s JOIN paperboat.user_machines m ON m.id=s.machine_id
 WHERE s.machine_id=$1 AND m.environment_id=$8 AND m.installation_generation=$2 AND m.revoked_at IS NULL AND m.deleted_at IS NULL
 AND s.installation_generation=$2 AND s.boot_id=$3 AND s.started_at=$4 AND s.generation=$5 AND s.services=$6 AND s.udp_services=$9 AND s.expires_at>=$7)`, machine, in.InstallationGeneration, in.BootID, in.StartedAt, in.Generation, data, now.Add(lease/2), environment, udp).Scan(&fresh); e != nil {
			return policy, e
		}
		if !fresh {
			return policy, ErrConflict
		}
		return policy, tx.Commit()
	}
	// A family replacement changes the exact browser target and therefore its
	// policy generation; explicit port policies retain their selected address.
	_, e = tx.ExecContext(ctx, `UPDATE paperboat.lazy_access_policies p SET target_address=CASE WHEN service->>'address_family'='ipv6' THEN '[::1]:' ELSE '127.0.0.1:' END||(service->>'port'),generation=p.generation+1,updated_at=$3
 FROM jsonb_array_elements($2::jsonb) service
 WHERE p.machine_id=$1 AND p.authorization_source='machine_service' AND p.deleted_at IS NULL
 AND p.target_address IN ('127.0.0.1:'||(service->>'port'),'[::1]:'||(service->>'port'))
 AND p.target_address<>CASE WHEN service->>'address_family'='ipv6' THEN '[::1]:' ELSE '127.0.0.1:' END||(service->>'port')`, machine, data, now)
	if e != nil {
		return policy, e
	}
	return policy, tx.Commit()
}

func (s *Service) List(ctx context.Context, actor string) (items []wire.Item, resultErr error) {
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if e != nil {
		return nil, e
	}
	defer captureServiceRollback(tx, &resultErr)
	// Candidates are the only machines machine_service_authorities can grant: the actor's own, machines bound to an
	// active team of the actor, and hosts of lazy policies or tunnels bound to such a team. Without them every
	// daemon's 8-second poll evaluated the authorities for every online machine in the database. grantedPortsTx
	// decides each port once and drops machines with none; an SQL prefilter on the same authorities doubled the work.
	rows, e := tx.QueryContext(ctx, `WITH teams AS (SELECT tm.team_id FROM paperboat.team_members tm WHERE tm.account_id=$1 AND tm.active),
bound AS (SELECT b.resource_kind,b.resource_id FROM paperboat.team_resource_bindings b JOIN teams USING(team_id) WHERE b.active AND b.resource_kind IN ('machine','lazy_policy','tunnel')),
candidates AS (SELECT m.id FROM paperboat.user_machines m WHERE m.user_id=$1
 UNION SELECT resource_id FROM bound WHERE resource_kind='machine'
 UNION SELECT p.machine_id FROM paperboat.lazy_access_policies p JOIN bound ON bound.resource_kind='lazy_policy' AND bound.resource_id=p.id
 UNION SELECT t.created_by_host_id FROM paperboat.tunnels t JOIN bound ON bound.resource_kind='tunnel' AND bound.resource_id=t.id)
SELECT m.id,m.alias,s.installation_generation,s.boot_id,m.machine_service_policy_generation,s.generation,s.expires_at,s.services,s.udp_services,
 (m.user_id=$1 AND m.owner_team_id IS NULL AND m.personal_auto_enabled AND m.seat_state='occupied' AND m.state NOT IN ('pending','revoked','deleted')
  AND EXISTS(SELECT 1 FROM paperboat.users u WHERE u.id=$1 AND u.status='active') AND NOT EXISTS(SELECT 1 FROM paperboat.workspace_policies w
  JOIN paperboat.workspace_policy_rules r ON r.policy_id=w.id AND r.action='private_access' AND r.deny WHERE w.owner_account=$1)) FROM paperboat.user_machines m JOIN paperboat.machine_service_snapshots s ON s.machine_id=m.id AND s.installation_generation=m.installation_generation WHERE m.id IN (SELECT id FROM candidates) AND s.expires_at>now() AND m.online AND m.state='online' AND m.deleted_at IS NULL AND m.revoked_at IS NULL ORDER BY m.id LIMIT $2`, actor, MaxCandidateMachines()+1)
	if e != nil {
		return nil, e
	}
	rowsClosed := false
	defer func() {
		if !rowsClosed {
			resultErr = withServiceCleanupFailure(resultErr, rows.Close())
		}
	}()
	var candidates []wire.Item
	// automaticPersonal[i]: candidate i is the actor's own personal machine with automatic discovery on and no
	// private_access deny in their policy, so machine_service_authorities' automatic branch allows 80, 443 and every
	// port from 1024 without being called; with a deny every port goes through grantedPortsTx.
	var automaticPersonal []bool
	for rows.Next() {
		var i wire.Item
		var data, udp []byte
		var automatic bool
		if e = rows.Scan(&i.MachineID, &i.Alias, &i.InstallationGeneration, &i.BootID, &i.PolicyGeneration, &i.AnnouncementGeneration, &i.ExpiresAt, &data, &udp, &automatic); e != nil {
			return nil, e
		}
		automaticPersonal = append(automaticPersonal, automatic)
		if e = errors.Join(json.Unmarshal(data, &i.Services), json.Unmarshal(udp, &i.UDPServices)); e != nil {
			return nil, e
		}
		candidates = append(candidates, i)
	}
	e = rows.Err()
	if e != nil {
		return nil, e
	}
	if e = rows.Close(); e != nil {
		rowsClosed = true
		return nil, e
	}
	rowsClosed = true
	if len(candidates) > MaxCandidateMachines() {
		return nil, ErrDenied
	}
	var machines []string
	var ports []int32
	for index, i := range candidates {
		for _, port := range announcedPorts(i) {
			if !automaticPersonal[index] || !wire.AutomaticPort(port) {
				machines, ports = append(machines, i.MachineID), append(ports, int32(port))
			}
		}
	}
	granted, e := grantedPortsTx(ctx, tx, actor, machines, ports)
	if e != nil {
		return nil, e
	}
	candidateIDs := make([]string, len(candidates))
	for index, i := range candidates {
		candidateIDs[index] = i.MachineID
	}
	lan, exits, e := viewerLAN(ctx, tx, actor, candidateIDs)
	if e != nil {
		return nil, e
	}
	blocked, e := blockedServices(ctx, tx, actor, candidateIDs)
	if e != nil {
		return nil, e
	}
	if token := auth.ScopedToken(ctx); token.Valid {
		if granted, lan, e = tokenCoversTx(ctx, tx, token.String, candidates, granted, automaticPersonal, lan); e != nil {
			return nil, e
		}
		// A scope covers no exit node (authorizeSDKService), and a deny names nothing to it.
		automaticPersonal, exits, blocked = make([]bool, len(candidates)), nil, nil
	}
	out := []wire.Item{}
	for index, i := range candidates {
		allowed, allowedUDP := []wire.PublishedPort{}, []wire.Port{}
		reaches := func(port int) bool { // a rule names a port, for both protocols
			return (automaticPersonal[index] && wire.AutomaticPort(port)) || granted[machinePort{i.MachineID, int32(port)}]
		}
		for _, p := range i.UDPServices {
			if reaches(p.Port) {
				allowedUDP = append(allowedUDP, p)
			}
		}
		for _, p := range i.Services {
			if reaches(p.Port) {
				hostname, err := NativeBrowserHostname(i.Alias, p.Port, s.LocalAccessBaseDomain)
				if err != nil {
					return nil, err
				}
				p.BrowserURL = "https://" + hostname
				allowed = append(allowed, p)
			}
		}
		i.LANServices, i.ExitWorkspaces, i.BlockedServices = lan[i.MachineID], exits[i.MachineID], blocked[i.MachineID]
		i.ExitNode = len(i.ExitWorkspaces) > 0
		if i.LANServices == nil {
			i.LANServices = []wire.LANService{}
		}
		// A machine the viewer may reach nothing on is not listed: a name never grants anything.
		if len(allowed)+len(allowedUDP) > 0 || len(i.LANServices) > 0 || i.ExitNode || len(i.BlockedServices) > 0 {
			i.Services, i.UDPServices = allowed, allowedUDP
			if len(allowed)+len(allowedUDP) == 0 { // only a service is reached: the machine's restarts and policy changes are not the viewer's
				i.BootID, i.PolicyGeneration, i.AnnouncementGeneration = "", 0, 0
			}
			out = append(out, i)
		}
	}
	// Duplicate aliases from separately shared machines cannot identify one
	// local browser target. Preserve service metadata; certificate planning
	// rejects the ambiguous alias instead of publishing a misleading URL.
	counts := map[string]int{}
	for _, item := range out {
		counts[item.Alias]++
	}
	for i := range out {
		if counts[out[i].Alias] > 1 {
			for p := range out[i].Services {
				out[i].Services[p].BrowserURL = ""
			}
		}
	}
	if e = attachPortNames(ctx, tx, actor, out); e != nil {
		return nil, e
	}
	return out, tx.Commit()
}

// machineServiceLimitTx refuses a machine that would become its owner's MaxMachines()+1-th machine with
// live services while online (an offline machine's snapshot outlives its presence, LeaseFor). The machine's own live snapshot never counts, so a machine already within the limit
// keeps refreshing. A per-owner transaction lock serializes concurrent first announcements.
func machineServiceLimitTx(ctx context.Context, tx *sql.Tx, machine string) error {
	var owner string
	if e := tx.QueryRowContext(ctx, `SELECT user_id FROM paperboat.user_machines WHERE id=$1`, machine).Scan(&owner); e != nil {
		if machineServiceRowMissing(e) {
			return nil // the insert below matches no machine and reports it
		}
		return e
	}
	if _, e := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,7311))`, owner); e != nil {
		return e
	}
	var others int
	if e := tx.QueryRowContext(ctx, `SELECT count(*) FROM paperboat.user_machines m JOIN paperboat.machine_service_snapshots s ON s.machine_id=m.id AND s.installation_generation=m.installation_generation
 WHERE m.user_id=$1 AND m.id<>$2 AND s.expires_at>now() AND (s.services<>'[]'::jsonb OR s.udp_services<>'[]'::jsonb) AND m.online AND m.state='online' AND m.deleted_at IS NULL AND m.revoked_at IS NULL`, owner, machine).Scan(&others); e != nil {
		return e
	}
	if others >= MaxMachines() {
		return ErrLimit
	}
	return nil
}

// database/sql returns sql.ErrNoRows directly from Row.Scan. Do not let a
// joined or independently wrapped storage error turn into an authorization
// denial.
func machineServiceRowMissing(err error) bool { return err == sql.ErrNoRows }

// EndExpiredBrowserPolicies ends the expired policies of environment $1 that are in the way of a new one ($4 is now): the
// one at hostname $2 and, at $3 policies, all of them. Until then an expired policy can be extended.
const EndExpiredBrowserPolicies = `UPDATE paperboat.lazy_access_policies SET deleted_at=$4,updated_at=$4,generation=generation+1
WHERE environment_id=$1 AND deleted_at IS NULL AND expires_at<=$4
 AND (hostname=$2 OR (SELECT count(*) FROM paperboat.lazy_access_policies WHERE environment_id=$1 AND deleted_at IS NULL)>=$3)`

// ReserveBrowserHostname binds a random public name to the exact machine/port.
// Authorization belongs to the caller and must precede this allocation.
func ReserveBrowserHostname(ctx context.Context, tx *sql.Tx, machine string, port int, domain string) (string, error) {
	domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if port < 1 || port > 65535 {
		return "", wire.ErrInvalid
	}
	for attempt := 0; attempt < 8; attempt++ {
		label, err := naming.PublicSlug(nil)
		if err != nil {
			return "", err
		}
		candidate := label + "." + domain
		if !validBrowserHostname(candidate) {
			return "", wire.ErrInvalid
		}
		var host string
		if err = tx.QueryRowContext(ctx, `SELECT paperboat.reserve_machine_hostname($1,$2,$3)`, machine, port, candidate).Scan(&host); err != nil {
			return "", err
		}
		if host != "" {
			return host, nil
		}
	}
	return "", ErrConflict
}

func validBrowserHostname(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if c != '-' && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
				return false
			}
		}
	}
	return true
}

// NativeBrowserHostname is the authoritative readable native browser URL name.
// It is resolved through account-scoped local routing, never public edge state.
func NativeBrowserHostname(alias string, port int, baseDomain string) (string, error) {
	if !machinealias.Valid(alias) || port < 1 || port > 65535 || (!validBrowserHostname(baseDomain) || net.ParseIP(baseDomain) != nil) {
		return "", wire.ErrInvalid
	}
	hostname := strconv.Itoa(port) + "." + alias + "." + baseDomain
	if !validBrowserHostname(hostname) {
		return "", wire.ErrInvalid
	}
	return hostname, nil
}

// announcedPorts are a machine's port numbers, each once: access to a port covers its TCP and its UDP service.
func announcedPorts(i wire.Item) []int {
	var ports []int
	for _, p := range i.Services {
		ports = append(ports, p.Port)
	}
	for _, p := range i.UDPServices {
		if !slices.Contains(ports, p.Port) {
			ports = append(ports, p.Port)
		}
	}
	return ports
}

// tokenCoversTx narrows what the creator reaches to what a scoped API token's scope covers: ports, services and the hosts
// of a subnet.
func tokenCoversTx(ctx context.Context, tx *sql.Tx, token string, candidates []wire.Item, granted map[machinePort]bool, automatic []bool, lan map[string][]wire.LANService) (map[machinePort]bool, map[string][]wire.LANService, error) {
	covered, services := map[machinePort]bool{}, map[string][]wire.LANService{}
	for index, i := range candidates {
		for _, port := range announcedPorts(i) {
			key := machinePort{i.MachineID, int32(port)}
			if !granted[key] && !(automatic[index] && wire.AutomaticPort(port)) {
				continue
			}
			var yes bool
			if e := tx.QueryRowContext(ctx, `SELECT paperboat.api_token_scope_allows($1,$2,'private_access',$3)`, token, i.MachineID, port).Scan(&yes); e != nil {
				return nil, nil, e
			}
			covered[key] = yes
		}
		for _, l := range lan[i.MachineID] {
			var yes bool
			if e := tx.QueryRowContext(ctx, `SELECT paperboat.api_token_scope_allows_service($1,$2,NULL)`, token, l.ID).Scan(&yes); e != nil {
				return nil, nil, e
			}
			if yes && len(l.Hosts) > 0 {
				ips, covered := make([]string, len(l.Hosts)), []string{}
				for n, h := range l.Hosts {
					ips[n] = h.IP
				}
				var raw []byte
				if e := tx.QueryRowContext(ctx, `SELECT coalesce(json_agg(ip),'[]') FROM unnest($3::text[]) ip WHERE paperboat.api_token_scope_allows_service($1,$2,NULL,ip)`, token, l.ID, ips).Scan(&raw); e != nil {
					return nil, nil, e
				}
				if e := json.Unmarshal(raw, &covered); e != nil {
					return nil, nil, e
				}
				l.Hosts = slices.DeleteFunc(l.Hosts, func(h wire.SubnetHost) bool { return !slices.Contains(covered, h.IP) })
			}
			if yes {
				services[i.MachineID] = append(services[i.MachineID], l)
			}
		}
	}
	return covered, services, nil
}
