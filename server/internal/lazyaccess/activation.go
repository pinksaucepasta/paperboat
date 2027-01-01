// Package lazyaccess implements lazy (on-demand) publication policies and activation. A Policy names
// the target an automatic hostname may wake. Activate wakes that target for one waiter, with admission
// and waiter counts owned by PostgreSQL across server processes, and never retries a forwarded
// application request. A signed machine observation is required to restore a forwarding lease; a
// reservation alone cannot.
package lazyaccess

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"errors"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

const ActivationTimeout = 10 * time.Second

type ActivationError struct {
	Code  string
	Cause error
}

func (e *ActivationError) Error() string { return e.Code }
func (e *ActivationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func activationError(code string) error { return &ActivationError{Code: code} }
func activationErrorWithCause(code string, cause error) error {
	return &ActivationError{Code: code, Cause: cause}
}

// activationCauseIs recognizes one expected cause only when every leaf is that
// cause. It deliberately rejects joins that also contain an operational error.
func activationCauseIs(err, expected error) (matched bool) {
	return activationCauseOnly(err, expected)
}

func activationNoRows(err error) bool {
	return activationCauseOnly(err, pgx.ErrNoRows)
}

// activationCauseOnly accepts a bounded set of expected leaves while proving
// there is no additional operational cause in an error join.
func activationCauseOnly(err error, expected ...error) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	if err == nil || len(expected) == 0 {
		return false
	}
	nodes, found := 0, false
	var visit func(error, int) bool
	visit = func(current error, depth int) bool {
		if current == nil || depth >= 8 || nodes >= 32 {
			return false
		}
		nodes++
		for _, candidate := range expected {
			if current == candidate {
				found = true
				return true
			}
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return false
			}
			for _, child := range children {
				if !visit(child, depth+1) {
					return false
				}
			}
			return true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			return visit(wrapped.Unwrap(), depth+1)
		}
		return false
	}
	return visit(err, 0) && found
}

type RuntimeObservation struct {
	Schema                 string    `json:"schema"`
	BootID                 string    `json:"boot_id"`
	InstallationGeneration int64     `json:"installation_generation"`
	StartedAt              time.Time `json:"started_at"`
}

func validRuntimeBoot(boot string) bool {
	if len(boot) < 16 || len(boot) > 64 {
		return false
	}
	for _, ch := range boot {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

type Activator struct {
	DB     *db.DB
	Leases *tunnellease.Service
	// Tunnels reads the tunnel an activation started.
	Tunnels interface {
		GetTunnel(ctx context.Context, request tunnelapi.RequestContext, tunnelID string) (tunnelv1.TunnelView, error)
	}
	// OwnerLease is how long a runtime owner stays valid without a new observation (the server sets
	// machineservices.LeaseFor: it must outlive a host's longest gap between reports; every use also requires the machine
	// online). An unchanged observation renews it only once less than half is left. Zero means 30 s.
	OwnerLease time.Duration
}

func (s *Activator) ownerLease() time.Duration {
	if s.OwnerLease > 0 {
		return s.OwnerLease
	}
	return 30 * time.Second
}

// RecordLazyRuntimeObservation is called only for a signed machine observation.
// A reservation alone cannot register ownership or restore a forwarding lease.
func (s *Activator) RecordLazyRuntimeObservation(ctx context.Context, environment, machine string, r RuntimeObservation) error {
	now := time.Now().UTC()
	if r.Schema != "paperboat.lazy-runtime/v1" || !validRuntimeBoot(r.BootID) || r.InstallationGeneration < 1 || r.StartedAt.IsZero() || r.StartedAt.After(now.Add(serverclock.Threshold)) {
		return ErrInvalid
	}
	lease := s.ownerLease()
	result, err := s.DB.Pool().Exec(ctx, `INSERT INTO lazy_runtime_owners(machine_id,account_id,installation_generation,boot_id,started_at,expires_at)
 SELECT id,user_id,installation_generation,$4,$5,$6 FROM user_machines WHERE id=$1 AND environment_id=$2 AND installation_generation=$3 AND revoked_at IS NULL AND deleted_at IS NULL AND seat_state='occupied' AND state NOT IN ('pending','revoked','deleted')
 ON CONFLICT(machine_id) DO UPDATE SET account_id=EXCLUDED.account_id,installation_generation=EXCLUDED.installation_generation,boot_id=EXCLUDED.boot_id,started_at=EXCLUDED.started_at,expires_at=EXCLUDED.expires_at
 WHERE lazy_runtime_owners.installation_generation<EXCLUDED.installation_generation OR (lazy_runtime_owners.installation_generation=EXCLUDED.installation_generation AND ((lazy_runtime_owners.boot_id=EXCLUDED.boot_id AND lazy_runtime_owners.started_at=EXCLUDED.started_at AND (lazy_runtime_owners.account_id<>EXCLUDED.account_id OR lazy_runtime_owners.expires_at<$7)) OR (lazy_runtime_owners.boot_id<>EXCLUDED.boot_id AND lazy_runtime_owners.started_at<EXCLUDED.started_at)))`, machine, environment, r.InstallationGeneration, r.BootID, r.StartedAt, now.Add(lease), now.Add(lease/2))
	if err != nil {
		return err
	}
	if result.RowsAffected() == 1 {
		return nil
	}
	// The same runtime while more than half its lease is left writes nothing; anything else not written is a
	// stale installation or boot.
	var fresh bool
	if err := s.DB.Pool().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM lazy_runtime_owners o JOIN user_machines m ON m.id=o.machine_id AND m.user_id=o.account_id
 WHERE o.machine_id=$1 AND m.environment_id=$2 AND m.installation_generation=$3 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied' AND m.state NOT IN ('pending','revoked','deleted')
 AND o.installation_generation=$3 AND o.boot_id=$4 AND o.started_at=$5 AND o.expires_at>=$6)`, machine, environment, r.InstallationGeneration, r.BootID, r.StartedAt, now.Add(lease/2)).Scan(&fresh); err != nil {
		return err
	}
	if !fresh {
		return ErrConflict
	}
	return nil
}

type ActivationRequest struct {
	PolicyID          string
	OwnerAccountID    string
	PolicyGeneration  int64
	AuthorityDeadline time.Time
	// Check rereads current browser/machine credentials and exact resource grants.
	Check func(context.Context) error
}

type activationClaim struct {
	policy                                        Policy
	boot, id, leased, environment, ownerSessionID string
	previousLease                                 string
	team                                          string // owns the machine: what it starts is the team's
	leader                                        bool
	deadline                                      time.Time
	authorityDeadline                             time.Time
	reporterCtx                                   context.Context
}

func activationID() (string, error) {
	value, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "activation_" + value.String(), nil
}

func checkActivation(ctx context.Context, check func(context.Context) error) error {
	err := check(ctx)
	if ctx.Err() != nil {
		return activationErrorWithCause("activation_timeout", errors.Join(err, activationContextCause(ctx)))
	}
	return err
}

func activationContextCause(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	cause := context.Cause(ctx)
	if cause == nil {
		return ctx.Err()
	}
	switch ctx.Err() {
	case context.Canceled:
		if activationCauseIs(cause, context.Canceled) {
			return cause
		}
	case context.DeadlineExceeded:
		if activationCauseIs(cause, context.DeadlineExceeded) {
			return cause
		}
	}
	return errors.Join(ctx.Err(), cause)
}

// Activate accepts no HTTP body and never retries a forwarded application request.
// PostgreSQL owns admission and waiter counts, including across server processes.
func (s *Activator) Activate(ctx context.Context, in ActivationRequest) (string, error) {
	if in.Check == nil || in.PolicyID == "" || in.OwnerAccountID == "" || in.PolicyGeneration < 1 || !in.AuthorityDeadline.After(time.Now().UTC()) {
		return "", ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, ActivationTimeout)
	defer cancel()
	if err := checkActivation(ctx, in.Check); err != nil {
		return "", err
	}
	waiter, err := activationID()
	if err != nil {
		if ctx.Err() != nil {
			return "", activationErrorWithCause("activation_timeout", errors.Join(err, activationContextCause(ctx)))
		}
		return "", err
	}
	claim, err := s.claim(ctx, in, waiter)
	if err != nil {
		if ctx.Err() != nil {
			return "", activationErrorWithCause("activation_timeout", errors.Join(err, activationContextCause(ctx)))
		}
		return "", err
	}
	claim.reporterCtx = context.WithoutCancel(ctx)
	if claim.leased != "" {
		if err := checkActivation(ctx, in.Check); err != nil {
			return "", err
		}
		return claim.leased, nil
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := s.DB.Pool().Exec(cleanup, `DELETE FROM lazy_activation_waiters WHERE waiter_id=$1`, waiter); err != nil {
			supportreport.ObserveFromContext(context.WithoutCancel(ctx), "paperboat-server", "service_lifecycle", "cleanup", "service_failed", err)
		}
	}()
	if claim.leader {
		go func() { defer safego.Report(); s.run(claim) }()
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := checkActivation(ctx, in.Check); err != nil {
			return "", err
		}
		var state, leased, code, boot string
		var generation int64
		err = s.DB.Pool().QueryRow(ctx, `SELECT state,coalesce(tunnel_id,''),error_code,policy_generation,boot_id FROM lazy_activations WHERE policy_id=$1 AND activation_id=$2`, in.PolicyID, claim.id).Scan(&state, &leased, &code, &generation, &boot)
		if activationNoRows(err) {
			return "", activationErrorWithCause("generation_conflict", err)
		}
		if err != nil {
			if ctx.Err() != nil {
				return "", activationErrorWithCause("activation_timeout", errors.Join(err, activationContextCause(ctx)))
			}
			return "", err
		}
		if generation != in.PolicyGeneration || boot != claim.boot {
			return "", activationError("generation_conflict")
		}
		if state == "ready" {
			// Readiness and the exact policy/runtime binding must still hold when
			// this waiter observes the result, not only when the leader committed.
			ready, readyErr := s.ready(ctx, in.PolicyID, in.PolicyGeneration, leased)
			if readyErr != nil {
				if ctx.Err() != nil {
					return "", activationErrorWithCause("activation_timeout", errors.Join(readyErr, activationContextCause(ctx)))
				}
				return "", activationErrorWithCause("forwarding_failed", readyErr)
			}
			if !ready {
				if ctx.Err() != nil {
					return "", activationErrorWithCause("activation_timeout", activationContextCause(ctx))
				}
				return "", activationError("generation_conflict")
			}
			return leased, nil
		}
		if state == "failed" {
			return "", activationError(validActivationCode(code))
		}
		select {
		case <-ctx.Done():
			return "", activationErrorWithCause("activation_timeout", activationContextCause(ctx))
		case <-ticker.C:
		}
	}
}

func (s *Activator) claim(ctx context.Context, in ActivationRequest, waiter string) (activationClaim, error) {
	var c activationClaim
	err := s.DB.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		c = activationClaim{authorityDeadline: in.AuthorityDeadline}
		// The account lock serializes all admission reads and writes. Read committed
		// takes a fresh snapshot after a queued lock, avoiding a serializable retry
		// convoy for requests coalescing behind the same activation.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,27))`, in.OwnerAccountID); err != nil {
			return err
		}
		now := time.Now().UTC()
		p := &c.policy
		err := tx.QueryRow(ctx, `SELECT p.id,p.hostname,p.account_id,p.environment_id,p.machine_id,p.installation_generation,p.generation,p.target_scheme,p.target_address,p.access_mode,p.expires_at,coalesce(o.boot_id,''),COALESCE((SELECT old.id FROM leased_tunnels old WHERE old.account_id=p.account_id AND old.endpoint='https://'||p.hostname AND old.stopped_at IS NULL),''),coalesce(m.owner_team_id,'')
 FROM lazy_access_policies p JOIN user_machines m ON m.id=p.machine_id AND m.user_id=p.account_id AND m.installation_generation=p.installation_generation
 LEFT JOIN lazy_runtime_owners o ON o.machine_id=m.id AND o.account_id=p.account_id AND o.installation_generation=p.installation_generation AND o.expires_at>$4 AND m.online AND m.state='online'
 WHERE p.id=$1 AND p.account_id=$2 AND p.generation=$3 AND p.deleted_at IS NULL AND p.expires_at>$4 AND m.deleted_at IS NULL AND m.revoked_at IS NULL AND m.environment_id=p.environment_id AND m.seat_state='occupied' AND m.state NOT IN ('pending','revoked','deleted')`, in.PolicyID, in.OwnerAccountID, in.PolicyGeneration, now).Scan(&p.ID, &p.Hostname, &p.AccountID, &c.environment, &p.MachineID, &p.InstallationGeneration, &p.Generation, &p.Target.Scheme, &p.Target.Address, &p.AccessMode, &p.ExpiresAt, &c.boot, &c.previousLease, &c.team)
		if activationNoRows(err) {
			return activationErrorWithCause("generation_conflict", err)
		}
		if err != nil {
			return err
		}
		if c.boot == "" {
			return activationError("host_offline")
		}
		var state, oldBoot string
		var generation int64
		var deadline, cooldown time.Time
		err = tx.QueryRow(ctx, `SELECT activation_id,owner_session_id,state,coalesce(tunnel_id,''),policy_generation,boot_id,deadline,cooldown_until FROM lazy_activations WHERE policy_id=$1 FOR UPDATE`, p.ID).Scan(&c.id, &c.ownerSessionID, &state, &c.leased, &generation, &oldBoot, &deadline, &cooldown)
		if err != nil && !activationNoRows(err) {
			return err
		}
		same := err == nil && generation == p.Generation && oldBoot == c.boot
		if same && state == "ready" && c.leased != "" {
			var leased, route string
			var routeGeneration int64
			var expiry time.Time
			err := tx.QueryRow(ctx, browseraccess.LazyTunnelSQL, p.ID, p.Generation, c.leased, "", now).Scan(&leased, &route, &routeGeneration, &expiry)
			if err == nil {
				return nil
			}
			if !activationNoRows(err) {
				return err
			}
		}
		c.leased = ""
		if same && state == "failed" && cooldown.After(now) {
			return activationError("activation_cooldown")
		}
		join := same && state == "running" && deadline.After(now)
		if !join {
			if c.team != "" { // whose machines may be several people's
				if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,27))`, c.team); err != nil {
					return err
				}
			}
			var environmentRunning, accountRunning, environmentActive, accountActive int
			err = tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE p.environment_id=$2 AND a.state='running' AND a.deadline>$3),count(*) FILTER(WHERE a.state='running' AND a.deadline>$3),count(*) FILTER(WHERE p.environment_id=$2 AND ((a.state='running' AND a.deadline>$3) OR (l.end_reason IS NULL AND l.lease_deadline>$3))),count(*) FILTER(WHERE (a.state='running' AND a.deadline>$3) OR (l.end_reason IS NULL AND l.lease_deadline>$3))
 FROM lazy_activations a JOIN lazy_access_policies p ON p.id=a.policy_id JOIN user_machines m ON m.id=p.machine_id LEFT JOIN tunnel_leases l ON l.tunnel_id=a.tunnel_id
 WHERE CASE WHEN $5='' THEN p.account_id=$1 AND m.owner_team_id IS NULL ELSE m.owner_team_id=$5 END AND p.id<>$4`, p.AccountID, c.environment, now, p.ID, c.team).Scan(&environmentRunning, &accountRunning, &environmentActive, &accountActive)
			if err != nil {
				return err
			}
			if environmentRunning >= 4 || accountRunning >= 16 || environmentActive >= 32 || accountActive >= 128 {
				return ErrCapacity
			}
			// Expired claims cannot be adopted. Each attempt gets a fresh operation fence.
			if _, err := tx.Exec(ctx, `DELETE FROM lazy_activation_waiters WHERE activation_id=$1`, c.id); err != nil {
				return err
			}
			c.id, err = activationID()
			if err != nil {
				return err
			}
			c.ownerSessionID, err = activationSessionID()
			if err != nil {
				return err
			}
			c.leader = true
			c.deadline = now.Add(ActivationTimeout)
			if requestDeadline, ok := ctx.Deadline(); ok && requestDeadline.Before(c.deadline) {
				c.deadline = requestDeadline
			}
			_, err = tx.Exec(ctx, `INSERT INTO lazy_activations(policy_id,policy_generation,boot_id,activation_id,owner_session_id,deadline,state,cooldown_until) VALUES($1,$2,$3,$4,$5,$6,'running',$7)
 ON CONFLICT(policy_id) DO UPDATE SET policy_generation=EXCLUDED.policy_generation,boot_id=EXCLUDED.boot_id,activation_id=EXCLUDED.activation_id,owner_session_id=EXCLUDED.owner_session_id,deadline=EXCLUDED.deadline,state='running',error_code='',cooldown_until=EXCLUDED.cooldown_until`, p.ID, p.Generation, c.boot, c.id, c.ownerSessionID, c.deadline, now)
			if err != nil {
				return err
			}
		}
		if !c.leader {
			c.deadline = deadline
		}
		if _, err := tx.Exec(ctx, `DELETE FROM lazy_activation_waiters WHERE activation_id=$1 AND expires_at<=$2`, c.id, now); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM lazy_activation_waiters WHERE activation_id=$1`, c.id).Scan(&count); err != nil {
			return err
		}
		if count >= 32 {
			return ErrCapacity
		}
		_, err = tx.Exec(ctx, `INSERT INTO lazy_activation_waiters(waiter_id,activation_id,expires_at)VALUES($1,$2,$3)`, waiter, c.id, c.deadline)
		return err
	})
	return c, err
}

// currentActivationSQL is shared by polling and the atomic readiness transition.
// The latter must not publish a stale result between a check and a separate UPDATE.
const currentActivationSQL = `SELECT a.activation_id FROM lazy_activations a
JOIN lazy_access_policies p ON p.id=a.policy_id
JOIN lazy_runtime_owners o ON o.machine_id=p.machine_id AND o.account_id=p.account_id
JOIN user_machines m ON m.id=p.machine_id AND m.user_id=p.account_id
WHERE a.activation_id=$1 AND a.state='running' AND a.deadline>now()
 AND p.generation=a.policy_generation AND p.deleted_at IS NULL AND p.expires_at>now()
 AND o.boot_id=a.boot_id AND o.expires_at>now() AND o.installation_generation=p.installation_generation
 AND m.installation_generation=p.installation_generation AND m.environment_id=p.environment_id
 AND m.revoked_at IS NULL AND m.deleted_at IS NULL AND m.seat_state='occupied'
 AND m.online AND m.state='online'
 AND EXISTS(SELECT 1 FROM lazy_activation_waiters w WHERE w.activation_id=a.activation_id AND w.expires_at>now())`

func (s *Activator) current(ctx context.Context, c activationClaim) (bool, error) {
	var ok bool
	err := s.DB.Pool().QueryRow(ctx, `SELECT EXISTS(`+currentActivationSQL+`)`, c.id).Scan(&ok)
	return ok, err
}

func (s *Activator) ready(ctx context.Context, policy string, generation int64, leased string) (bool, error) {
	var id, route string
	var routeGeneration int64
	var expiry time.Time
	err := s.DB.Pool().QueryRow(ctx, browseraccess.LazyTunnelSQL, policy, generation, leased, "", time.Now().UTC()).Scan(&id, &route, &routeGeneration, &expiry)
	if activationNoRows(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *Activator) run(c activationClaim) {
	baseCtx, cancelCause := context.WithCancelCause(context.Background())
	ctx, cancelDeadline := context.WithDeadline(baseCtx, c.deadline)
	defer cancelDeadline()
	defer cancelCause(context.Canceled)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer safego.Report()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				current, err := s.current(ctx, c)
				if err != nil {
					cancelCause(err)
					return
				}
				if !current {
					cancelCause(activationError("generation_conflict"))
					return
				}
			}
		}
	}()
	p := c.policy
	request := tunnelapi.RequestContext{Actor: tunnelapi.Actor{AccountID: p.AccountID, ActorID: p.AccountID, Role: "user", Scopes: []string{"tunnels:write", "tunnels:read"}}, RequestID: c.id, CorrelationID: c.id}
	createCtx := ctx
	if c.team != "" { // the machine acts for its team, whoever added it
		request.Actor.ActorID, request.Actor.MachineID, request.Actor.HostID, request.Actor.HostTeamID = p.MachineID, p.MachineID, p.MachineID, c.team
		createCtx = workspace.WithContext(ctx, workspace.Scope{ID: c.team, TeamID: c.team})
	}
	// The account-locked claim captured the previous exact-host lease. Retire
	// that ID before creating its replacement; a delayed worker must never look
	// up the hostname again and accidentally select a newer worker's lease.
	leased := c.previousLease
	var err error
	if leased != "" {
		err = s.stop(ctx, request, leased, c.id+"_retire")
	}
	if err == nil {
		result, e := s.DB.Pool().Exec(ctx, `UPDATE lazy_activations SET tunnel_id=NULL WHERE activation_id=$1 AND activation_id IN (`+currentActivationSQL+`)`, c.id)
		err = e
		if err == nil && result.RowsAffected() != 1 {
			err = activationError("generation_conflict")
		}
	}
	if err != nil {
		s.fail(c, request, leased, activationRunCause(ctx, err))
		return
	}
	leased = ""
	end := time.Now().UTC().Add(8 * time.Hour)
	if p.ExpiresAt.Before(end) {
		end = p.ExpiresAt
	}
	if c.authorityDeadline.Before(end) {
		end = c.authorityDeadline
	}
	result, err := s.Leases.Create(createCtx, request, tunnellease.CreateRequest{OwnerMachineID: p.MachineID, OwnerSessionID: c.ownerSessionID, OwnerSessionKind: "lazy_runtime", Target: tunnellease.Target{Scheme: p.Target.Scheme, Address: p.Target.Address}, AccessMode: p.AccessMode, ExpiresAt: &end, IdempotencyKey: c.id, ReservedEndpoint: "https://" + p.Hostname, Lazy: &tunnellease.LazyBinding{PolicyID: p.ID, PolicyGeneration: p.Generation, InstallationGeneration: p.InstallationGeneration}})
	leased = result.Tunnel.ID
	if err == nil {
		updated, e := s.DB.Pool().Exec(ctx, `UPDATE lazy_activations SET tunnel_id=$2 WHERE activation_id=$1 AND state='running'`, c.id, leased)
		err = e
		if err == nil && updated.RowsAffected() != 1 {
			err = activationError("generation_conflict")
		}
	}
	if err == nil {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			got, e := s.Tunnels.GetTunnel(ctx, request, leased)
			if e != nil {
				err = e
				break
			}
			// A temporary tunnel's summary is its lease's state.
			if got.SummaryCode == "ready" {
				// The attachment and lease must be ready in the same SQL statement that
				// publishes the activation; viewer authority is still checked separately.
				updated, e := s.DB.Pool().Exec(ctx, `UPDATE lazy_activations SET state='ready'
WHERE activation_id=$1 AND activation_id IN (`+currentActivationSQL+`)
 AND EXISTS(SELECT 1 FROM leased_tunnels v
 WHERE v.id=lazy_activations.tunnel_id AND v.terminal_state='active' AND v.lease_deadline>now()
 AND (v.user_deadline IS NULL OR v.user_deadline>now()) AND v.summary_code='ready' AND paperboat.endpoint_route_ready(v.tunnel_route_id,now(),false))`, c.id)
				if e != nil {
					err = e
					break
				}
				if updated.RowsAffected() == 1 {
					return
				}
				current, currentErr := s.current(ctx, c)
				if currentErr != nil {
					err = activationErrorWithCause("forwarding_failed", currentErr)
					break
				}
				if !current {
					err = activationError("generation_conflict")
					break
				}
			}
			if got.SummaryCode == "origin_unavailable" {
				err = activationError("origin_unavailable")
				break
			}
			if got.SummaryCode == "stopped" || got.SummaryCode == "expired" || got.SummaryCode == "owner_disconnected" {
				err = activationError("owner_replaced")
				break
			}
			select {
			case <-ctx.Done():
				err = activationContextCause(ctx)
			case <-ticker.C:
			}
			if err != nil {
				break
			}
		}
	}
	s.fail(c, request, leased, activationRunCause(ctx, err))
}

func activationRunCause(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	cause := context.Cause(ctx)
	if cause == nil || !activationCauseOnly(err, context.Canceled, context.DeadlineExceeded) || !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return cause
}

// stop uses the existing lease engine and retries only a demonstrated heartbeat
// generation race. A failed stop keeps the temporary tunnel identity for the next request
// to recover; it must not be reported as successful resource cleanup.
func (s *Activator) stop(ctx context.Context, request tunnelapi.RequestContext, leased, key string) error {
	for attempt := 0; attempt < 2; attempt++ {
		got, err := s.Tunnels.GetTunnel(ctx, request, leased)
		if err != nil {
			return err
		}
		_, err = s.Leases.Stop(ctx, request, leased, tunnellease.MutationRequest{ExpectedGeneration: got.Generation, IdempotencyKey: key + "_" + strconv.FormatInt(got.Generation, 10)})
		if !activationCauseIs(err, tunnelstore.ErrGenerationConflict) {
			return err
		}
	}
	return tunnelstore.ErrGenerationConflict
}

func (s *Activator) fail(c activationClaim, request tunnelapi.RequestContext, leased string, cause error) {
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	// A failed Create may have persisted a lease.
	if leased == "" {
		err := s.DB.Pool().QueryRow(cleanup, `SELECT resource_id FROM operations WHERE account_id=$1 AND idempotency_key=$2`, c.policy.AccountID, c.id).Scan(&leased)
		if err != nil && !activationNoRows(err) {
			cause = activationErrorWithCause("forwarding_failed", errors.Join(cause, err))
		}
	}
	if leased != "" {
		if err := s.stop(cleanup, request, leased, c.id+"_stop"); err != nil {
			cause = activationErrorWithCause("forwarding_failed", errors.Join(cause, err))
		} else {
			leased = ""
		}
	}
	cancel()
	code := activationFailureCode(cause)
	finish, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// SQL/control loss may prevent this update; the retained running deadline is
	// still finite, and the next claim recovers any lease by its reserved hostname.
	_, persistErr := s.DB.Pool().Exec(finish, `UPDATE lazy_activations SET state='failed',tunnel_id=NULLIF($3,''),error_code=$2,cooldown_until=now()+interval '2 seconds' WHERE activation_id=$1 AND state='running'`, c.id, code, leased)
	if code == "forwarding_failed" || persistErr != nil {
		supportreport.CaptureFromContext(c.reporterCtx, "paperboat-server", "service_lifecycle", "service_error", "service_failed", errors.Join(cause, persistErr))
	}
}

func activationFailureCode(cause error) string {
	if stateError, ok := cause.(*ActivationError); ok && stateError != nil {
		switch stateError.Code {
		case "activation_timeout":
			if stateError.Cause == nil || activationCauseOnly(stateError.Cause, context.DeadlineExceeded, context.Canceled) && (errors.Is(stateError.Cause, context.DeadlineExceeded) || errors.Is(stateError.Cause, context.Canceled)) {
				return stateError.Code
			}
		case "generation_conflict":
			if stateError.Cause == nil || activationCauseOnly(stateError.Cause, pgx.ErrNoRows, tunnelstore.ErrGenerationConflict) {
				return stateError.Code
			}
		case "host_offline":
			if stateError.Cause == nil || activationCauseIs(stateError.Cause, tunnelstore.ErrOwnerNotFound) {
				return stateError.Code
			}
		case "activation_cooldown", "origin_unavailable":
			if stateError.Cause == nil {
				return stateError.Code
			}
		case "owner_replaced":
			if stateError.Cause == nil || activationCauseIs(stateError.Cause, tunnellease.ErrOwnerDenied) {
				return stateError.Code
			}
		case "forwarding_failed":
			return stateError.Code
		}
		return "forwarding_failed"
	}
	if activationCauseOnly(cause, context.DeadlineExceeded, context.Canceled) && (errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, context.Canceled)) {
		return "activation_timeout"
	}
	if activationCauseIs(cause, tunnelstore.ErrOwnerNotFound) {
		return "host_offline"
	}
	if activationCauseIs(cause, tunnellease.ErrOwnerDenied) {
		return "owner_replaced"
	}
	return "forwarding_failed"
}

func validActivationCode(code string) string {
	switch code {
	case "activation_timeout", "generation_conflict", "host_offline", "activation_cooldown", "origin_unavailable", "owner_replaced", "forwarding_failed":
		return code
	default:
		return "forwarding_failed"
	}
}

func activationSessionID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	return "session_" + id.String(), nil
}
