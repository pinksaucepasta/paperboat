package lazyaccess

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func maxPoliciesPerEnvironment() int { return machineservices.MaxBrowserPolicies() }

var (
	ErrInvalid  = errors.New("invalid lazy access policy")
	ErrDenied   = errors.New("lazy access policy denied")
	ErrConflict = errors.New("lazy access policy generation conflict")
	ErrCapacity = errors.New("lazy access policy capacity exceeded")
)

type Target struct {
	Scheme  string `json:"scheme"`
	Address string `json:"address"`
}

type Policy struct {
	ID                     string     `json:"id"`
	Hostname               string     `json:"hostname"`
	AccountID              string     `json:"account_id"`
	MachineID              string     `json:"machine_id"`
	InstallationGeneration int64      `json:"installation_generation"`
	Generation             int64      `json:"generation"`
	Target                 Target     `json:"target"`
	AccessMode             string     `json:"access_mode"`
	OwnershipMode          string     `json:"ownership_mode"`
	ExpiresAt              time.Time  `json:"expires_at"`
	DeletedAt              *time.Time `json:"deleted_at,omitempty"`
}

type UpsertRequest struct {
	ID                 string    `json:"id,omitempty"`
	MachineID          string    `json:"machine_id"`
	ExpectedGeneration int64     `json:"expected_generation"`
	Target             Target    `json:"target"`
	AccessMode         string    `json:"access_mode"`
	OwnershipMode      string    `json:"ownership_mode"`
	ExpiresAt          time.Time `json:"expires_at"`
}

type Service struct {
	db             *db.DB
	endpointDomain string
	now            func() time.Time
}

func NewService(database *db.DB, endpointDomain string) (*Service, error) {
	domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(endpointDomain), "."))
	if database == nil || database.SQL() == nil || !validDNSName(domain) {
		return nil, ErrInvalid
	}
	return &Service{db: database, endpointDomain: domain, now: time.Now}, nil
}

// Upsert stores a lazy access policy. The transaction is READ COMMITTED under the environment advisory lock (also
// taken by browseraccess before it adds a policy), not SERIALIZABLE: its snapshot was taken before the lock wait, so
// every queued create failed with 40001 against the one before it and against the machine heartbeat that rewrites
// the FOR SHARE row. The cap count and the insert run after the lock, so they read the previous holder's commit
// (same fix as metering.RecordRuntimeObservation, 263462f6e). A deadlock is replayed.
func (s *Service) Upsert(ctx context.Context, accountID string, input UpsertRequest) (Policy, error) {
	var out Policy
	err := db.RetrySerializable(ctx, func() (e error) {
		out, e = s.upsertAttempt(ctx, accountID, input)
		return e
	})
	return out, err
}

func (s *Service) upsertAttempt(ctx context.Context, accountID string, input UpsertRequest) (policy Policy, resultErr error) {
	now := s.now().UTC()
	if input.OwnershipMode == "" {
		input.OwnershipMode = "persistent_port"
	}
	if err := validateUpsert(accountID, input, now); err != nil {
		return Policy{}, err
	}
	tx, err := s.db.SQL().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		beginErr := policyFailure("begin lazy policy transaction failed", err)
		return Policy{}, upsertContextFailure(ctx, beginErr)
	}
	defer func() {
		if resultErr != nil {
			resultErr = upsertContextFailure(ctx, resultErr)
		}
		rollbackErr := tx.Rollback()
		if rollbackErr != nil && rollbackErr != sql.ErrTxDone {
			if resultErr == nil {
				resultErr = policyFailure("lazy policy transaction rollback failed", rollbackErr)
			} else {
				resultErr = policyFailure("lazy policy operation and transaction rollback failed", resultErr, rollbackErr)
			}
		}
	}()

	host, err := managedHost(ctx, tx, accountID, input.MachineID, ` FOR SHARE OF m`)
	if err != nil {
		return Policy{}, err
	}
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,168))`, host.environment); err != nil {
		return Policy{}, fmt.Errorf("lock lazy policy environment: %w", err)
	}

	var before Policy
	if input.ExpectedGeneration != 0 { // a missing one is refused by update
		err = tx.QueryRowContext(ctx, `SELECT target_scheme,target_address,access_mode FROM paperboat.lazy_access_policies WHERE id=$1 AND account_id=$2 AND machine_id=$3 FOR UPDATE`,
			input.ID, host.account, input.MachineID).Scan(&before.Target.Scheme, &before.Target.Address, &before.AccessMode)
		if err != nil && err != sql.ErrNoRows {
			return Policy{}, fmt.Errorf("read lazy policy before the change: %w", err)
		}
	}
	if input.ExpectedGeneration == 0 {
		policy, err = s.create(ctx, tx, accountID, host, input, now)
	} else {
		policy, err = s.update(ctx, tx, host, input, now)
	}
	if err != nil {
		return Policy{}, err
	}
	if err = recordPolicy(ctx, tx, accountID, "machine.browser_access_changed", input.MachineID, before, policy); err != nil {
		return Policy{}, err
	}
	if err = publishMachineServices(ctx, tx, input.MachineID); err != nil {
		return Policy{}, err
	}
	if err = tx.Commit(); err != nil {
		return Policy{}, mapWriteError(err)
	}
	return policy, nil
}

// recordPolicy writes which port of the machine a browser reaches and who may, before and after.
func recordPolicy(ctx context.Context, tx *sql.Tx, account, event, machine string, before, after Policy) error {
	at := func(p Policy) string {
		if p.Target.Address == "" {
			return ""
		}
		return p.Target.Scheme + "://" + p.Target.Address
	}
	return audit.WriteSQLTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: event, ResourceType: "user_machine", ResourceID: machine,
		Metadata: map[string]any{"port": cmp.Or(at(after), at(before))},
		Changes: audit.Changed(audit.Change{Field: "port", Before: at(before), After: at(after)},
			audit.Change{Field: "access", Before: string(before.AccessMode), After: string(after.AccessMode)})})
}

// publishMachineServices wakes the host: it reads its explicit ports from the response to its next observation, which its
// config topic sends at once and which otherwise comes with the 4-minute heartbeat (2-6 min after a policy change).
func publishMachineServices(ctx context.Context, tx *sql.Tx, machine string) error {
	if _, err := tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],topic) FROM unnest(ARRAY['config','machine_services']) topic`, machine); err != nil {
		return fmt.Errorf("wake the machine for a lazy policy change: %w", err)
	}
	return nil
}

// policyHost is the machine of a policy. Its policies are stored under account, the one its carrier runs under; on a machine
// that team owns they are the team's.
type policyHost struct {
	environment, account, team string
	installationGeneration     int64
}

// managedHost is the machine when actor may manage its policies: its owner on a personal one, and on a team's machine whoever
// may manage tunnels there.
func managedHost(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, actor, machine, lock string) (policyHost, error) {
	var host policyHost
	err := q.QueryRowContext(ctx, `SELECT m.environment_id,m.user_id,coalesce(m.owner_team_id,''),m.installation_generation FROM paperboat.user_machines m
WHERE m.id=$1 AND (m.owner_team_id IS NULL AND m.user_id=$2 OR EXISTS(SELECT 1 FROM paperboat.team_members t WHERE t.team_id=m.owner_team_id AND t.account_id=$2 AND t.active))
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('revoked','deleted')`+lock, machine, actor).Scan(&host.environment, &host.account, &host.team, &host.installationGeneration)
	if err == sql.ErrNoRows {
		return host, ErrDenied
	}
	if err != nil {
		return host, fmt.Errorf("resolve lazy policy machine: %w", err)
	}
	if err := holdToPin(ctx, q, actor, machine); err != nil {
		return host, err
	}
	if host.team == "" {
		return host, nil
	}
	if err := askTeam(ctx, q, actor, machine); err != nil {
		return host, err
	}
	var allowed bool
	if err := q.QueryRowContext(ctx, `SELECT paperboat.machine_capability_allowed($1,$2,'tunnel_manage')`, actor, machine).Scan(&allowed); err != nil {
		return host, fmt.Errorf("check who manages the machine's tunnels: %w", err)
	}
	if !allowed {
		return host, ErrDenied
	}
	return host, nil
}

func (s *Service) create(ctx context.Context, tx *sql.Tx, actor string, host policyHost, input UpsertRequest, now time.Time) (Policy, error) {
	id := input.ID
	if id == "" {
		token, err := randomToken(16)
		if err != nil {
			return Policy{}, err
		}
		id = "lap_" + token
	}
	if !validID(id) {
		return Policy{}, ErrInvalid
	}
	_, portText, _ := net.SplitHostPort(input.Target.Address)
	port, _ := strconv.Atoi(portText)
	hostname, err := machineservices.ReserveBrowserHostname(ctx, tx, input.MachineID, port, s.endpointDomain)
	if err != nil {
		return Policy{}, err
	}
	if _, err := tx.ExecContext(ctx, machineservices.EndExpiredBrowserPolicies, host.environment, hostname, maxPoliciesPerEnvironment(), now); err != nil {
		return Policy{}, fmt.Errorf("end expired lazy policies: %w", err)
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM paperboat.lazy_access_policies WHERE environment_id=$1 AND deleted_at IS NULL`, host.environment).Scan(&count); err != nil {
		return Policy{}, fmt.Errorf("count lazy policies: %w", err)
	}
	if count >= maxPoliciesPerEnvironment() {
		return Policy{}, ErrCapacity
	}
	policy := Policy{ID: id, Hostname: hostname, AccountID: host.account, MachineID: input.MachineID, InstallationGeneration: host.installationGeneration, Generation: 1, Target: input.Target, AccessMode: input.AccessMode, OwnershipMode: input.OwnershipMode, ExpiresAt: input.ExpiresAt.UTC()}
	_, err = tx.ExecContext(ctx, `INSERT INTO paperboat.lazy_access_policies
(id,hostname,account_id,environment_id,machine_id,installation_generation,generation,target_scheme,target_address,access_mode,ownership_mode,expires_at,created_at,updated_at)
VALUES($1,$2,$3,$4,$5,$6,1,$7,$8,$9,$10,$11,$12,$12)`, policy.ID, policy.Hostname, host.account, host.environment, policy.MachineID, host.installationGeneration, policy.Target.Scheme, policy.Target.Address, policy.AccessMode, policy.OwnershipMode, policy.ExpiresAt, now)
	if err != nil {
		return Policy{}, mapWriteError(err)
	}
	if host.team != "" { // the team's, and open to whoever made it, as a tunnel there is
		if _, err := tx.ExecContext(ctx, `WITH bound AS (INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'lazy_policy',$2,$3) RETURNING team_id,resource_kind,resource_id)
INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active)
SELECT b.team_id,$4,b.resource_kind,b.resource_id,p.permission,1,true FROM bound b CROSS JOIN (VALUES ('use'),('manage')) p(permission)`, host.team, policy.ID, host.account, actor); err != nil {
			return Policy{}, mapWriteError(err)
		}
	}
	return policy, nil
}

func (s *Service) update(ctx context.Context, tx *sql.Tx, host policyHost, input UpsertRequest, now time.Time) (Policy, error) {
	if !validID(input.ID) {
		return Policy{}, ErrInvalid
	}
	var existing Policy
	var deleted sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT id,hostname,account_id,machine_id,installation_generation,generation,target_scheme,target_address,access_mode,ownership_mode,expires_at,deleted_at
FROM paperboat.lazy_access_policies WHERE id=$1 AND account_id=$2 AND machine_id=$3 FOR UPDATE`, input.ID, host.account, input.MachineID).Scan(&existing.ID, &existing.Hostname, &existing.AccountID, &existing.MachineID, &existing.InstallationGeneration, &existing.Generation, &existing.Target.Scheme, &existing.Target.Address, &existing.AccessMode, &existing.OwnershipMode, &existing.ExpiresAt, &deleted)
	if err == sql.ErrNoRows {
		return Policy{}, ErrDenied
	}
	if err != nil {
		return Policy{}, fmt.Errorf("read lazy policy for update: %w", err)
	}
	_, oldPort, _ := net.SplitHostPort(existing.Target.Address)
	_, newPort, _ := net.SplitHostPort(input.Target.Address)
	if deleted.Valid || existing.MachineID != input.MachineID || oldPort != newPort || existing.Generation != input.ExpectedGeneration {
		return Policy{}, ErrConflict
	}
	existing.Target = input.Target
	existing.Generation++
	existing.InstallationGeneration = host.installationGeneration
	existing.AccessMode, existing.OwnershipMode, existing.ExpiresAt = input.AccessMode, input.OwnershipMode, input.ExpiresAt.UTC()
	result, err := tx.ExecContext(ctx, `UPDATE paperboat.lazy_access_policies SET authorization_source='explicit',generation=$1,installation_generation=$2,access_mode=$3,ownership_mode=$4,expires_at=$5,updated_at=$6,target_scheme=$11,target_address=$12 WHERE id=$7 AND account_id=$8 AND environment_id=$9 AND generation=$10 AND deleted_at IS NULL`, existing.Generation, existing.InstallationGeneration, existing.AccessMode, existing.OwnershipMode, existing.ExpiresAt, now, existing.ID, host.account, host.environment, input.ExpectedGeneration, input.Target.Scheme, input.Target.Address)
	if err != nil {
		return Policy{}, mapWriteError(err)
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return Policy{}, ErrConflict
	}
	return existing, nil
}

func (s *Service) Get(ctx context.Context, accountID, id string) (Policy, error) {
	if strings.TrimSpace(accountID) == "" || !validID(id) {
		return Policy{}, ErrInvalid
	}
	var p Policy
	var deleted sql.NullTime
	err := s.db.SQL().QueryRowContext(ctx, `SELECT p.id,p.hostname,p.account_id,p.machine_id,p.installation_generation,p.generation,p.target_scheme,p.target_address,p.access_mode,p.ownership_mode,p.expires_at,p.deleted_at
FROM paperboat.lazy_access_policies p JOIN paperboat.user_machines m ON m.id=p.machine_id AND m.environment_id=p.environment_id
WHERE p.id=$1 AND p.account_id=m.user_id AND p.deleted_at IS NULL AND m.installation_generation=p.installation_generation AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('revoked','deleted')`, id).Scan(&p.ID, &p.Hostname, &p.AccountID, &p.MachineID, &p.InstallationGeneration, &p.Generation, &p.Target.Scheme, &p.Target.Address, &p.AccessMode, &p.OwnershipMode, &p.ExpiresAt, &deleted)
	if err == sql.ErrNoRows {
		return Policy{}, ErrDenied
	}
	if err != nil {
		return Policy{}, fmt.Errorf("get lazy policy: %w", err)
	}
	if _, err = managedHost(ctx, s.db.SQL(), accountID, p.MachineID, ""); err != nil {
		return Policy{}, err
	}
	return p, nil
}

// holdToPin refuses a machine outside the team whose API token or recipe the request is made with.
func holdToPin(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, accountID, machineID string) error {
	pin, _ := workspace.Pinned(ctx)
	if pin.TeamID == "" {
		return nil
	}
	var here bool
	if err := q.QueryRowContext(ctx, `SELECT paperboat.workspace_sees_item($1,$2,'machine',$3)`, accountID, pin.TeamID, machineID).Scan(&here); err != nil {
		return fmt.Errorf("check the machine's workspace: %w", err)
	}
	if !here {
		return ErrDenied
	}
	return nil
}

// askTeam asks the account for the SSO sign-in of the team its machine is for (teams.ErrSSORequired).
func askTeam(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, accountID, machineID string) error {
	var due bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.user_machines m JOIN paperboat.team_members t ON t.team_id=m.owner_team_id AND t.account_id=$1 AND t.active WHERE m.id=$2 AND NOT paperboat.team_member_sso_ok(t.team_id,$1))`, accountID, machineID).Scan(&due)
	if err != nil {
		return fmt.Errorf("check the sign-in of the machine's team: %w", err)
	}
	if due {
		return teams.ErrSSORequired
	}
	return nil
}

// List returns the current policies the account manages, expired ones included (they stay re-approvable by ID), so a lost ID is recoverable.
// It leaves out those of a team whose SSO sign-in is due.
func (s *Service) List(ctx context.Context, accountID string) ([]Policy, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, ErrInvalid
	}
	pin, _ := workspace.Pinned(ctx)
	rows, err := s.db.SQL().QueryContext(ctx, `SELECT p.id,p.hostname,p.account_id,p.machine_id,p.installation_generation,p.generation,p.target_scheme,p.target_address,p.access_mode,p.ownership_mode,p.expires_at
FROM paperboat.lazy_access_policies p JOIN paperboat.user_machines m ON m.id=p.machine_id AND m.environment_id=p.environment_id
WHERE p.account_id=m.user_id AND p.deleted_at IS NULL AND (m.owner_team_id IS NULL AND m.user_id=$1
  OR m.owner_team_id IN (SELECT t.team_id FROM paperboat.team_members t WHERE t.account_id=$1 AND t.active) AND paperboat.team_member_sso_ok(m.owner_team_id,$1) AND paperboat.machine_capability_allowed($1,m.id,'tunnel_manage')) AND m.installation_generation=p.installation_generation AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('revoked','deleted')
 AND ($3='' OR paperboat.workspace_sees_item($1,$3,'machine',m.id))
ORDER BY p.created_at,p.id LIMIT $2`, accountID, maxPoliciesPerEnvironment(), pin.TeamID)
	if err != nil {
		return nil, fmt.Errorf("list lazy policies: %w", err)
	}
	defer rows.Close()
	out := []Policy{}
	for rows.Next() {
		var p Policy
		if err = rows.Scan(&p.ID, &p.Hostname, &p.AccountID, &p.MachineID, &p.InstallationGeneration, &p.Generation, &p.Target.Scheme, &p.Target.Address, &p.AccessMode, &p.OwnershipMode, &p.ExpiresAt); err != nil {
			return nil, fmt.Errorf("scan lazy policy: %w", err)
		}
		out = append(out, p)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("list lazy policies: %w", err)
	}
	return out, nil
}

func (s *Service) Delete(ctx context.Context, accountID, id string, expectedGeneration int64) error {
	if strings.TrimSpace(accountID) == "" || !validID(id) || expectedGeneration < 1 {
		return ErrInvalid
	}
	now := s.now().UTC()
	tx, err := s.db.SQL().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin lazy policy delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var machine string
	err = tx.QueryRowContext(ctx, `SELECT machine_id FROM paperboat.lazy_access_policies WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&machine)
	if err == nil {
		_, err = managedHost(ctx, tx, accountID, machine, ` FOR SHARE OF m`)
	}
	if err == sql.ErrNoRows || err == ErrDenied {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	var before Policy
	err = tx.QueryRowContext(ctx, `UPDATE paperboat.lazy_access_policies p SET deleted_at=$1,updated_at=$1,generation=generation+1
FROM paperboat.user_machines m WHERE p.id=$2 AND p.account_id=m.user_id AND p.generation=$3 AND p.deleted_at IS NULL AND m.id=p.machine_id AND m.environment_id=p.environment_id AND m.installation_generation=p.installation_generation AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.state NOT IN ('revoked','deleted')
RETURNING p.target_scheme,p.target_address,p.access_mode`, now, id, expectedGeneration).Scan(&before.Target.Scheme, &before.Target.Address, &before.AccessMode)
	if err == sql.ErrNoRows {
		return ErrConflict
	}
	if err != nil {
		return fmt.Errorf("delete lazy policy: %w", err)
	}
	if err = recordPolicy(ctx, tx, accountID, "machine.browser_access_removed", machine, before, Policy{}); err != nil {
		return err
	}
	if err = publishMachineServices(ctx, tx, machine); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit lazy policy delete: %w", err)
	}
	return nil
}

func validateUpsert(accountID string, in UpsertRequest, now time.Time) error {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(in.MachineID) == "" || in.ExpectedGeneration < 0 || !in.ExpiresAt.After(now) {
		return ErrInvalid
	}
	if in.OwnershipMode != "persistent_port" {
		return ErrInvalid
	}
	if in.AccessMode != "private" && in.AccessMode != "team" {
		return ErrInvalid
	}
	if in.Target.Scheme != "http" && in.Target.Scheme != "https" && in.Target.Scheme != "h2c" {
		return ErrInvalid
	}
	host, port, err := net.SplitHostPort(in.Target.Address)
	if err != nil || host == "" || port == "" {
		return ErrInvalid
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return ErrInvalid
	}
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return ErrInvalid
		}
	}
	return nil
}

func validID(v string) bool {
	if len(v) < 1 || len(v) > 128 {
		return false
	}
	for _, r := range v {
		if !(r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
func validDNSName(v string) bool {
	if len(v) < 1 || len(v) > 253 || strings.Contains(v, "..") {
		return false
	}
	for _, label := range strings.Split(v, ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r == '-' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
				return false
			}
		}
	}
	return true
}
func randomToken(bytes int) (string, error) {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate lazy policy identity: %w", err)
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}

type policyWriteError struct {
	message string
	cause   error
}

func (e *policyWriteError) Error() string {
	if e == nil {
		return ""
	}
	return e.message
}

func (e *policyWriteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func policyFailure(message string, causes ...error) error {
	return &policyWriteError{message: message, cause: errors.Join(causes...)}
}

func policyFailureMessage(err error) string {
	if mapped, ok := err.(*policyWriteError); ok && mapped != nil {
		return mapped.message
	}
	return "lazy policy operation failed"
}

func upsertContextFailure(ctx context.Context, err error) error {
	if err == nil || ctx.Err() == nil {
		return err
	}
	return policyFailure(policyFailureMessage(err), err, ctx.Err(), context.Cause(ctx))
}

func mapWriteError(err error) error {
	if err == nil {
		return nil
	}
	// A serialization failure or deadlock goes to RetrySerializable unchanged: mapping it to ErrConflict answered the
	// client 409 for what a replay settles (F21-157). Only a unique violation is a real conflict.
	if db.IsSerializationFailure(err) {
		return err
	}
	if pg, ok := err.(*pgconn.PgError); ok && pg != nil && pg.Code == "23505" {
		return policyFailure(ErrConflict.Error(), ErrConflict, err)
	}
	return policyFailure("persist lazy policy", err)
}
