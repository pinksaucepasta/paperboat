package controlplane

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

var (
	ErrConfigConflictResolutionInvalid = errors.New("config conflict resolution is invalid")
	ErrConfigConflictResolutionStale   = errors.New("config conflict resolution is stale")
	ErrConfigConflictResolutionMode    = errors.New("config conflict resolution is forbidden by assignment mode")
)

type ConfigConflictResolution struct {
	ID                     string `json:"id"`
	Path                   string `json:"path"`
	ConflictRevision       string `json:"conflict_revision"`
	ExpectedRemoteRevision string `json:"expected_remote_revision"`
	Scope                  string `json:"scope"`
	Action                 string `json:"action"`
	Confirmation           string `json:"-"`
}

type ConfigConflictService struct {
	store  *db.DB
	leases *ConfigLeaseService
	clock  func() time.Time
	audit  *audit.Writer
}

func NewConfigConflictService(store *db.DB, leases *ConfigLeaseService, writer *audit.Writer) *ConfigConflictService {
	return &ConfigConflictService{store: store, leases: leases, audit: writer, clock: func() time.Time { return time.Now().UTC() }}
}

func (s *ConfigConflictService) Request(ctx context.Context, userID, environmentID string, expectedAssignmentVersion int64, resolution ConfigConflictResolution) (ConfigConflictResolution, error) {
	if s == nil || s.store == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(environmentID) == "" ||
		expectedAssignmentVersion < 1 || !validConfigConflictResolution(resolution) {
		return ConfigConflictResolution{}, ErrConfigConflictResolutionInvalid
	}
	id, err := randomHex("resolution")
	if err != nil {
		return ConfigConflictResolution{}, err
	}
	var result dbsqlc.ControlConfigConflictResolution
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A team's machine, or a team's repository on one's own: asked first, so that a conflict is only ever a conflict.
		// Signing in helps only where the team is paid for and not suspended.
		var signInDue, signInHelps bool
		if err := tx.QueryRow(ctx, `SELECT count(*)>0,coalesce(bool_or(team_paid_entitled(x.team_id)),false) FROM (SELECT owner_team_id AS team_id FROM user_machines WHERE environment_id=$1 AND deleted_at IS NULL AND revoked_at IS NULL
  UNION ALL SELECT adopted_team_id FROM control_config_assignments WHERE environment_id=$1 AND revoked_at IS NULL) x
 JOIN team_members m ON m.team_id=x.team_id AND m.account_id=$2 AND m.active WHERE NOT team_member_sso_ok(x.team_id,$2)`, environmentID, userID).Scan(&signInDue, &signInHelps); err != nil {
			return err
		}
		if signInHelps {
			return workspace.ErrSSORequired
		}
		if signInDue {
			return ErrAssignmentForbidden
		}
		if scope, selected := workspace.FromContext(ctx); selected {
			if err := workspace.ValidateTx(ctx, tx, userID, scope); err != nil {
				return err
			}
			var adoptedTeam sql.NullString
			if err := tx.QueryRow(ctx, `SELECT adopted_team_id FROM control_config_assignments WHERE environment_id=$1`, environmentID).Scan(&adoptedTeam); errors.Is(err, sql.ErrNoRows) {
				return ErrAssignmentForbidden
			} else if err != nil {
				return err
			}
			if scope.TeamID == "" && adoptedTeam.Valid || scope.TeamID != "" && (!adoptedTeam.Valid || adoptedTeam.String != scope.TeamID) {
				return ErrAssignmentForbidden
			}
		}
		current, queryErr := tx.Queries().GetOwnedControlConfigConflictContext(ctx, dbsqlc.GetOwnedControlConfigConflictContextParams{
			EnvironmentID: environmentID, OwnerUserID: sql.NullString{String: userID, Valid: true},
		})
		if errors.Is(queryErr, sql.ErrNoRows) {
			return ErrConfigConflictResolutionStale
		}
		if queryErr != nil {
			return queryErr
		}
		if current.AssignmentVersion != expectedAssignmentVersion ||
			!current.RepositoryID.Valid || !current.RemoteRevision.Valid ||
			current.RemoteRevision.String != resolution.ExpectedRemoteRevision {
			return ErrConfigConflictResolutionStale
		}
		if resolution.Action == "keep_local" && current.AssignmentMode == "pull_only" {
			return ErrConfigConflictResolutionMode
		}
		if resolution.Action == "force_push" && current.AssignmentMode == "pull_only" {
			return ErrConfigConflictResolutionMode
		}
		var conflicts []ConfigStatusPath
		if json.Unmarshal(current.Conflicts, &conflicts) != nil {
			return ErrConfigConflictResolutionStale
		}
		if resolution.Scope == "config" {
			resolution.Path = "."
			resolution.ConflictRevision = forceRequestRevision(
				current.AssignmentID, current.RemoteRevision.String, resolution.Action,
			)
		} else {
			found := false
			for _, conflict := range conflicts {
				if conflict.Path == resolution.Path && conflict.Revision == resolution.ConflictRevision {
					found = true
					break
				}
			}
			if !found {
				return ErrConfigConflictResolutionStale
			}
		}
		result, queryErr = tx.Queries().CreateControlConfigConflictResolution(ctx, dbsqlc.CreateControlConfigConflictResolutionParams{
			ID: id, EnvironmentID: environmentID, RepositoryID: current.RepositoryID.String,
			AssignmentID: current.AssignmentID, ConflictRevision: resolution.ConflictRevision,
			Path: resolution.Path, Scope: resolution.Scope, Action: resolution.Action,
			ExpectedRemoteRevision: resolution.ExpectedRemoteRevision, RequestedByUserID: userID,
		})
		if errors.Is(queryErr, sql.ErrNoRows) {
			return ErrConfigConflictResolutionStale
		}
		if queryErr != nil {
			return queryErr
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{
			ActorType: audit.ActorUser, ActorUserID: userID, EventType: "config.conflict_answered",
			ResourceType: "config_environment", ResourceID: environmentID,
			IdempotencyKey: "config.conflict_resolution:" + result.ID,
			Metadata: map[string]any{
				"assignment_id": current.AssignmentID, "repository_id": current.RepositoryID.String,
				"conflict_revision": resolution.ConflictRevision, "scope": resolution.Scope, "action": resolution.Action,
			},
		})
	})
	if err != nil {
		return ConfigConflictResolution{}, err
	}
	return conflictResolutionFromRow(result), nil
}

func (s *ConfigConflictService) Pending(ctx context.Context, identityToken, credential string, proof, body []byte, method, path string) ([]ConfigConflictResolution, error) {
	holder, err := s.authenticate(ctx, identityToken, credential, proof, body, method, path)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.Queries().ListPendingControlConfigConflictResolutions(ctx, dbsqlc.ListPendingControlConfigConflictResolutionsParams{
		EnvironmentID: holder.EnvironmentID, RepositoryID: holder.RepositoryID, AssignmentID: holder.AssignmentID,
	})
	if err != nil {
		return nil, err
	}
	result := make([]ConfigConflictResolution, 0, len(rows))
	for _, row := range rows {
		result = append(result, conflictResolutionFromRow(row))
	}
	return result, nil
}

func (s *ConfigConflictService) Acknowledge(ctx context.Context, identityToken, credential string, proof, body []byte, method, path, resolutionID, landedRevision string) error {
	holder, err := s.authenticate(ctx, identityToken, credential, proof, body, method, path)
	if err != nil {
		if errors.Is(err, ErrConfigConflictResolutionInvalid) {
			return ErrConfigConflictResolutionInvalid
		}
		return err
	}
	if strings.TrimSpace(resolutionID) == "" || strings.TrimSpace(landedRevision) == "" {
		return ErrConfigConflictResolutionInvalid
	}
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		_, applyErr := tx.Queries().ApplyControlConfigConflictResolution(ctx, dbsqlc.ApplyControlConfigConflictResolutionParams{
			LandedRevision: sql.NullString{String: landedRevision, Valid: true},
			Now:            s.clock().UTC(), ID: resolutionID,
			EnvironmentID: holder.EnvironmentID, RepositoryID: holder.RepositoryID, AssignmentID: holder.AssignmentID,
		})
		if applyErr != nil {
			return applyErr
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{
			ActorType: audit.ActorSystem, EventType: "config.conflict_resolved",
			ResourceType: "config_environment", ResourceID: holder.EnvironmentID,
			IdempotencyKey: "config.conflict_resolved:" + resolutionID + ":" + landedRevision,
			Metadata: map[string]any{
				"assignment_id": holder.AssignmentID, "repository_id": holder.RepositoryID,
				"machine_id": holder.MachineID, "installation_generation": holder.InstallationGeneration,
				"resolution_id": resolutionID, "landed_revision": landedRevision,
			},
		})
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrConfigConflictResolutionStale
	}
	return err
}

func (s *ConfigConflictService) authenticate(ctx context.Context, identityToken, credential string, proof, body []byte, method, path string) (ConfigLeaseHolder, error) {
	if s == nil || s.store == nil || s.leases == nil {
		return ConfigLeaseHolder{}, ErrConfigConflictResolutionInvalid
	}
	holder, err := s.leases.Authenticate(ctx, identityToken, credential, proof, body, method, path)
	if err != nil {
		if errors.Is(err, ErrConfigLeaseInvalid) {
			return ConfigLeaseHolder{}, ErrConfigConflictResolutionInvalid
		}
		return ConfigLeaseHolder{}, err
	}
	assignment, err := s.store.Queries().GetControlConfigAssignment(ctx, holder.EnvironmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return ConfigLeaseHolder{}, ErrConfigConflictResolutionInvalid
	}
	if err != nil {
		return ConfigLeaseHolder{}, err
	}
	if assignment.ID != holder.AssignmentID {
		return ConfigLeaseHolder{}, ErrConfigConflictResolutionInvalid
	}
	holder.RepositoryID = statusRepositoryID(assignment)
	return holder, nil
}

func validConfigConflictResolution(value ConfigConflictResolution) bool {
	if len(value.ExpectedRemoteRevision) == 0 || len(value.ExpectedRemoteRevision) > 256 {
		return false
	}
	force := value.Action == "force_pull" || value.Action == "force_push"
	if value.Scope == "config" {
		return force && value.Path == "" && value.ConflictRevision == "" &&
			value.Confirmation == forceConfirmation(value.Action)
	}
	if value.Scope != "path" || !safeConfigStatusPath(value.Path) || !conflictRevisionPattern.MatchString(value.ConflictRevision) {
		return false
	}
	return value.Action == "keep_local" || value.Action == "keep_remote" ||
		force && value.Confirmation == forceConfirmation(value.Action)
}

func forceConfirmation(action string) string {
	if action == "force_pull" {
		return "FORCE PULL"
	}
	if action == "force_push" {
		return "FORCE PUSH"
	}
	return ""
}

func forceRequestRevision(assignmentID, remoteRevision, action string) string {
	hash := sha256.Sum256([]byte(assignmentID + "\x00" + remoteRevision + "\x00" + action))
	return hex.EncodeToString(hash[:])
}

func conflictResolutionFromRow(row dbsqlc.ControlConfigConflictResolution) ConfigConflictResolution {
	return ConfigConflictResolution{
		ID: row.ID, Path: row.Path, ConflictRevision: row.ConflictRevision,
		ExpectedRemoteRevision: row.ExpectedRemoteRevision, Scope: row.Scope, Action: row.Action,
	}
}
