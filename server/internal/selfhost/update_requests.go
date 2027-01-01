package selfhost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/nodeauth"
	"github.com/pinksaucepasta/paperboat/shared/nodemetrics"
)

// ErrUpdateRunning means the node is already updating; one request at a time.
var ErrUpdateRunning = errors.New("this node is already updating; wait for it to finish")

// ErrUpdateNotRunning means a report for a request that is finished, replaced or another node's.
var ErrUpdateNotRunning = errors.New("this update is not running on this node")

// ErrUpdateUnavailable means no published self-host release to update to.
var ErrUpdateUnavailable = errors.New("no published self-host release")

// UpdateStatus is a node's latest update request as console and admin show it.
type UpdateStatus struct {
	ID               string    `json:"id"`
	TargetVersion    string    `json:"target_version"`
	State            string    `json:"state"`
	Detail           string    `json:"detail,omitempty"`
	SupportReference string    `json:"support_reference,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// UpdateSteps a node reports, in order; succeeded, rolled_back and failed end a request.
var updateSteps = map[string]bool{"downloading": false, "verifying": false, "swapping": false, "checking": false, "succeeded": true, "rolled_back": true, "failed": true}

const finishedUpdateStates = `('succeeded','rolled_back','failed')`

// RequestUpdate asks the node behind an installation to update to target at its next check-in. Only someone who
// may change the installation (its scope's owner or admin; an operator for global nodes) may ask.
func (s *Service) RequestUpdate(ctx context.Context, actor, installationID string, operator bool, target string) (out UpdateStatus, err error) {
	if actor == "" {
		return out, ErrUnauthorized
	}
	if installationID == "" || len(installationID) > 128 || !utf8.ValidString(installationID) || target == "" || len(target) > 64 {
		return out, ErrInvalid
	}
	var scope Scope
	var node string
	err = s.database.SQL().QueryRowContext(ctx, `SELECT scope_kind,scope_id,node_id FROM paperboat.selfhost_installations WHERE id=$1 AND state='active'`, installationID).Scan(&scope.Kind, &scope.ID, &node)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrInstallationNotFound
	}
	if err != nil {
		return out, err
	}
	if operator != (scope.Kind == "global") {
		return out, ErrInstallationNotFound
	}
	if _, err = s.authorizeScope(ctx, actor, scope, true, operator); err != nil {
		return out, err
	}
	return s.requestUpdate(ctx, actor, scope, installationID, node, target)
}

// requestUpdate asks for actor, who may change the node in scope.
func (s *Service) requestUpdate(ctx context.Context, actor string, scope Scope, installationID, node, target string) (out UpdateStatus, returnErr error) {
	now := s.now().UTC()
	tx, err := s.database.SQL().BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() { returnErr = withTransactionRollbackFailure("request_update", returnErr, tx.Rollback()) }()
	if scope.Kind != "global" {
		var server sql.NullString
		if err = tx.QueryRowContext(ctx, `SELECT server_id FROM paperboat.selfhost_installations WHERE id=$1`, installationID).Scan(&server); err != nil {
			return out, err
		}
		if server.Valid { // an installation can be without a server
			if err = lockServerSQL(ctx, tx, server.String, scope); err != nil {
				return out, err
			}
		}
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO paperboat.selfhost_update_requests(node_id,id,target_version,requested_by,state,created_at,updated_at)
VALUES($1,$2,$3,$4,'requested',$5,$5)
ON CONFLICT (node_id) DO UPDATE SET id=EXCLUDED.id,target_version=EXCLUDED.target_version,requested_by=EXCLUDED.requested_by,
 state='requested',detail='',support_reference='',created_at=EXCLUDED.created_at,updated_at=EXCLUDED.updated_at,way_back_hours=EXCLUDED.way_back_hours
WHERE selfhost_update_requests.state IN `+finishedUpdateStates+`
RETURNING id,target_version,state,updated_at`, node, "upd_"+uuid.NewString(), target, actor, now).Scan(&out.ID, &out.TargetVersion, &out.State, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UpdateStatus{}, ErrUpdateRunning
	}
	if err != nil {
		return out, err
	}
	if err = auditServer(ctx, tx, "server.update_requested", installationID, actor, scope, audit.Change{Field: "version", After: target}); err != nil {
		return out, err
	}
	return out, tx.Commit()
}

// runtimeNode is RuntimeNode for the calls pbh makes: a credential that belongs to no node, or to one that is gone, is unauthorized.
func (s *Service) runtimeNode(ctx context.Context, credential string) (string, error) {
	node, err := s.RuntimeNode(ctx, credential)
	if errors.Is(err, nodeauth.ErrNotFound) {
		err = ErrUnauthorized
	}
	return node, err
}

// NodeCheck answers a node's check-in: the update it should run, and on a workspace's own server what to run (nil on Paperboat's).
type NodeCheck struct {
	Update *NodeUpdate `json:"update"`
	Run    *ServerRun  `json:"run,omitempty"`
	// UsageKey says that the key the node signs its usage reports with is to be renewed, or has been (UsageKeyCheck).
	UsageKey *UsageKeyAnswer `json:"usage_key,omitempty"`
}

// NodeUpdate is the update a node is to run, and for how long the server may take it back.
type NodeUpdate struct {
	UpdateStatus
	WayBackHours int `json:"way_back_hours"`
}

// UpdateCheck is a node's check-in. The usage a machine reports is kept only when
// Paperboat runs it; usage that is invalid or cannot be stored is logged and never holds back an update.
func (s *Service) UpdateCheck(ctx context.Context, credential string, usage *nodemetrics.HostUsage) (NodeCheck, error) {
	var out NodeCheck
	node, err := s.runtimeNode(ctx, credential)
	if err != nil {
		return out, err
	}
	if usage != nil {
		if err := s.recordHostUsage(ctx, node, *usage); err != nil {
			slog.Warn("managed_host_usage_not_recorded", "node", node, "error", err)
		}
	}
	if out.Run, err = s.serverRun(ctx, node); err != nil {
		return out, err
	}
	var update NodeUpdate
	err = s.database.SQL().QueryRowContext(ctx, `SELECT id,target_version,state,updated_at,way_back_hours FROM paperboat.selfhost_update_requests
WHERE node_id=$1 AND state NOT IN `+finishedUpdateStates, node).Scan(&update.ID, &update.TargetVersion, &update.State, &update.UpdatedAt, &update.WayBackHours)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err == nil {
		out.Update = &update
	}
	return out, err
}

func (s *Service) recordHostUsage(ctx context.Context, node string, usage nodemetrics.HostUsage) error {
	if err := usage.Validate(); err != nil {
		return err
	}
	body, err := json.Marshal(usage)
	if err != nil {
		return err
	}
	_, err = s.database.SQL().ExecContext(ctx, `INSERT INTO paperboat.managed_host_usage(node_id,usage,reported_at)
SELECT m.node_id,$2::jsonb,$3 FROM paperboat.managed_node_authority m WHERE m.node_id=$1 AND m.retired_at IS NULL
ON CONFLICT(node_id) DO UPDATE SET usage=EXCLUDED.usage,reported_at=EXCLUDED.reported_at`, node, string(body), s.now().UTC())
	return err
}

// UpdateReport records one step of the node's running update. A report for another node's request or for a
// finished one is refused (ErrUpdateNotRunning), so a late or replayed report cannot reopen it.
func (s *Service) UpdateReport(ctx context.Context, credential, requestID, state, detail, supportReference string) error {
	if _, known := updateSteps[state]; !known || requestID == "" || len(requestID) > 128 || len(detail) > 1024 || len(supportReference) > 128 ||
		!utf8.ValidString(detail) || strings.ContainsRune(detail, '\x00') || !utf8.ValidString(supportReference) {
		return ErrInvalid
	}
	node, err := s.runtimeNode(ctx, credential)
	if err != nil {
		return err
	}
	var target string
	err = s.database.SQL().QueryRowContext(ctx, `UPDATE paperboat.selfhost_update_requests SET state=$3,detail=$4,support_reference=$5,updated_at=$6
WHERE node_id=$1 AND id=$2 AND state NOT IN `+finishedUpdateStates+` RETURNING target_version`, node, requestID, state, detail, supportReference, s.now().UTC()).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUpdateNotRunning
	}
	if err != nil || !updateSteps[state] {
		return err
	}
	// The step is recorded; a bell notice that fails to write is logged, never a reason for the node to report again.
	if err := s.notifyUpdateFinished(ctx, node, requestID, state, target, detail, supportReference); err != nil {
		slog.Warn("selfhost_update_notice_failed", "node", node, "request", requestID, "error", err)
	}
	return nil
}
