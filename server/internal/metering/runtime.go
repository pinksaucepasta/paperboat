// Package metering records machine presence and runtime observations: heartbeats from enrolled
// machines, and the wait on machine events that proves a machine is alive. The repository refreshes
// last-seen time only when it is older than a configured interval, and detects a second process
// claiming the same machine identity.
package metering

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
)

var ErrDuplicateMachineIdentity = errors.New("machine identity is active on another installation")

type RuntimeRepository struct {
	db                     *db.DB
	presenceRefresh        time.Duration
	identityConflictWindow time.Duration

	// Events tells the presence hold which machines this process no longer vouches for; nil: every wait asks.
	Events   *machineevents.Hub
	presence presence
}

// NewRuntimeRepository records machine heartbeats. presenceRefresh is how stale last_seen_at may become
// before an otherwise unchanged heartbeat writes it again (half the offline cutoff, so an idle machine
// costs one row write per presenceRefresh instead of one per heartbeat).
func NewRuntimeRepository(store *db.DB, presenceRefresh time.Duration, identityConflictWindow ...time.Duration) *RuntimeRepository {
	window := 2 * time.Minute
	if len(identityConflictWindow) > 0 && identityConflictWindow[0] > 0 {
		window = identityConflictWindow[0]
	}
	return &RuntimeRepository{db: store, presenceRefresh: presenceRefresh, identityConflictWindow: window}
}

type RuntimeObservation struct {
	EnvironmentID   string
	MachineID       string
	ObservedAt      time.Time
	ReporterVersion string
	ReporterSHA256  string
	// ProtocolVersion (X-Paperboat-Protocol) and CapabilityVersion (shared/capver) are the request's headers; 0 keeps
	// the stored value.
	ProtocolVersion       int
	CapabilityVersion     int
	WorkerGeneration      uint64
	OSBootID              string
	WorkerServiceScope    string
	ConnectorState        string
	ConnectorGeneration   uint64
	DiagnosticsObservedAt time.Time
	Capabilities          []string
}

// MarkRuntimeOffline records a machine's signed goodbye (`pb daemon stop`): offline now, its config topic moved like
// the stale sweep's, so anything holding its wait sees the change at once. Already offline is not an error.
func (r *RuntimeRepository) MarkRuntimeOffline(ctx context.Context, environmentID, machineID string) error {
	return r.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		ids, err := tx.Queries().MarkUserMachineOfflineByOwner(ctx, dbsqlc.MarkUserMachineOfflineByOwnerParams{ID: machineID, EnvironmentID: environmentID})
		if err != nil || len(ids) == 0 {
			return err
		}
		if err := machineevents.Publish(ctx, tx, ids, machineevents.TopicConfig); err != nil {
			return err
		}
		// Peers and open consoles re-list at once (their inventory wait wakes) instead of on their safety-net refresh.
		return machineevents.PublishAudience(ctx, tx, ids, machineevents.TopicInventory)
	})
}

func (r *RuntimeRepository) RecordRuntimeObservation(ctx context.Context, observation RuntimeObservation) error {
	if observation.ObservedAt.IsZero() {
		observation.ObservedAt = time.Now().UTC()
	}
	// Most reports repeat what the row holds: one read finds that out, and nothing is locked or committed for it.
	unchanged, err := r.db.Queries().RuntimeObservationUnchanged(ctx, dbsqlc.RuntimeObservationUnchangedParams{
		ID: observation.MachineID, EnvironmentID: observation.EnvironmentID, PresenceRefreshSeconds: r.presenceRefresh.Seconds(),
		ObservedCapabilities: observation.Capabilities, ReporterVersion: observation.ReporterVersion, ReporterSha256: observation.ReporterSHA256,
		ReporterProtocolVersion: reportedVersion(observation.ProtocolVersion), ReporterCapabilityVersion: reportedVersion(observation.CapabilityVersion),
		HasDiagnostics: observation.WorkerGeneration > 0, WorkerGeneration: int64(observation.WorkerGeneration),
		OsBootID: sql.NullString{String: observation.OSBootID, Valid: true}, WorkerServiceScope: observation.WorkerServiceScope,
		ConnectorState: observation.ConnectorState, ConnectorGeneration: int64(observation.ConnectorGeneration)})
	if err != nil || unchanged {
		return err
	}
	// Read committed plus the machine row lock taken first: every later statement reads and writes a row no one
	// else can change until commit, which is all this transaction needs. Under SERIALIZABLE each heartbeat (and the
	// triggers its writes fire) took predicate locks; ~300 daemons reconnecting after a deploy exhausted the shared
	// predicate lock table (SQLSTATE 53200, max_pred_locks_per_transaction) and failed every serializable caller.
	return r.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		instance, err := tx.Queries().GetUserMachineRuntimeInstanceForUpdate(ctx, dbsqlc.GetUserMachineRuntimeInstanceForUpdateParams{ID: observation.MachineID, EnvironmentID: observation.EnvironmentID})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if observation.WorkerGeneration > 0 && observation.OSBootID != "" {
			if err == nil && instance.Online && instance.LastSeenAt.Valid && instance.LastSeenAt.Time.After(time.Now().UTC().Add(-r.identityConflictWindow)) && instance.OsBootID.Valid && instance.OsBootID.String != observation.OSBootID && observation.WorkerGeneration <= uint64(instance.WorkerGeneration) {
				return ErrDuplicateMachineIdentity
			}
		}
		refresh := r.presenceRefresh.Seconds()
		present, err := tx.Queries().MarkUserMachineOnlineFromHelper(ctx, dbsqlc.MarkUserMachineOnlineFromHelperParams{ID: observation.MachineID, EnvironmentID: observation.EnvironmentID, ObservedCapabilities: observation.Capabilities, ReporterVersion: observation.ReporterVersion, ReporterSha256: observation.ReporterSHA256, ReporterProtocolVersion: reportedVersion(observation.ProtocolVersion), ReporterCapabilityVersion: reportedVersion(observation.CapabilityVersion), PresenceRefreshSeconds: refresh})
		if err != nil || !present.Eligible {
			return err
		}
		if present.CameOnline {
			if err = machineevents.PublishPresence(ctx, tx, []string{observation.MachineID}); err != nil {
				return err
			}
		}
		if _, err = tx.Queries().MarkPairingInstallationReady(ctx, sql.NullString{String: observation.MachineID, Valid: true}); err != nil {
			return err
		}
		if observation.WorkerGeneration > 0 {
			if observation.DiagnosticsObservedAt.IsZero() {
				observation.DiagnosticsObservedAt = observation.ObservedAt
			}
			if _, err = tx.Queries().RecordUserMachineRuntimeDiagnostics(ctx, dbsqlc.RecordUserMachineRuntimeDiagnosticsParams{ID: observation.MachineID, EnvironmentID: observation.EnvironmentID, WorkerGeneration: int64(observation.WorkerGeneration), OsBootID: sql.NullString{String: observation.OSBootID, Valid: true}, WorkerServiceScope: observation.WorkerServiceScope, ConnectorState: observation.ConnectorState, ConnectorGeneration: int64(observation.ConnectorGeneration), ObservedAt: sql.NullTime{Time: observation.DiagnosticsObservedAt, Valid: true}}); err != nil {
				return err
			}
		}
		return nil
	})
}

// reportedVersion is a self-reported version number as stored; 0 (not reported, or out of range) keeps the stored value.
func reportedVersion(v int) int32 {
	if v < 1 || v > math.MaxInt32 {
		return 0
	}
	return int32(v)
}
