// Package usermachines is the control plane's model of a user's machines: enrollment and pairing
// reset, inventory and availability, capabilities, runtime routes and recovery, terminal sessions with
// their sharing and browser policy, managed SSH inventory, config comparison, updates, quotas, and the
// access audit that records every machine access and refusal.
package usermachines

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// PLAN F19-07: every machine access (terminal, exec, managed SSH, files) and every refusal is in
// the audit log of the workspace that decided it. The database derives that workspace from the
// event's capability and workspace selector (machine_access_decision), so a member's access to a
// machine shared into a team is in the team's log. Refusals carry the reason `pb policy explain`
// uses and the policy version that decided.
const (
	accessStartedEvent = "machine.access_started"
	accessDeniedEvent  = "machine.access_denied"
	accessEndedEvent   = "machine.access_ended"
	accessResource     = "machine_access"
	// One refusal per account, machine, capability and reason per minute: retries do not flood the log.
	accessDeniedWindow = time.Minute
	accessAuditTimeout = 5 * time.Second
)

func accessMetadata(ctx context.Context, capability string) map[string]any {
	set, team := machineaccess.WorkspaceTeam(ctx)
	metadata := map[string]any{"capability": capability, "scope_set": set}
	if team.Valid {
		metadata["scope_team"] = team.String
	}
	return metadata
}

// recordAccessStartedTx records an access session in the transaction that persists it, in the
// workspace the session was authorized in (in.TeamID, or personal).
func (s *Service) recordAccessStartedTx(ctx context.Context, tx *db.Tx, in dbsqlc.CreateUserMachineAccessSessionParams) error {
	metadata := map[string]any{"capability": in.Capabilities[0], "scope_set": true}
	if in.TeamID.Valid {
		metadata["scope_team"] = in.TeamID.String
	}
	metadata["capabilities"] = in.Capabilities
	metadata["access_session_id"] = in.ID
	metadata["cli_client_session_id"] = in.CLIClientSessionID
	metadata["operation_id"] = in.OperationID
	metadata["workspace"] = "personal"
	if in.TeamID.Valid {
		metadata["workspace"] = in.TeamID.String
	}
	token, _ := auth.SDKSessionFromContext(ctx)
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: in.UserID, ActorTokenID: token, ActorType: audit.ActorUser, EventType: accessStartedEvent,
		ResourceType: accessResource, ResourceID: in.UserMachineID, IdempotencyKey: in.ID, Metadata: metadata})
}

// machineForCapability is machineaccess.ForCapability that records a refusal. A machine an API token's scope covers nothing
// on then answers as one that does not exist.
func (s *Service) machineForCapability(ctx context.Context, q *dbsqlc.Queries, in dbsqlc.GetUserMachineForCapabilityParams) (dbsqlc.UserMachine, error) {
	row, err := machineaccess.ForCapability(ctx, q, in)
	switch {
	case errors.Is(err, auth.ErrOutsideTokenScope):
		s.recordAccessDenied(ctx, q, in, "outside_token_scope")
		if token := auth.ScopedToken(ctx); token.Valid {
			if sees, e := q.APITokenSeesMachine(ctx, dbsqlc.APITokenSeesMachineParams{Token: token.String, MachineID: in.ID}); e != nil {
				return row, e
			} else if !sees {
				return row, sql.ErrNoRows
			}
		}
	case errors.Is(err, auth.ErrOutsideReach):
		s.recordAccessDenied(ctx, q, in, "outside_recipe_reach")
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, teams.ErrSSORequired):
		s.recordAccessDenied(ctx, q, in, "")
	}
	return row, err
}

// recordAccessDenied writes the refusal on its own connection, after the caller's transaction (if any) has ended:
// that ends with the refusal's error and would take the event with it. A failed write is reported, never
// returned in place of the refusal.
func (s *Service) recordAccessDenied(ctx context.Context, q *dbsqlc.Queries, in dbsqlc.GetUserMachineForCapabilityParams, refusal string) {
	if s.audit == nil {
		return
	}
	set, team := machineaccess.WorkspaceTeam(ctx)
	report := func(err error) {
		if err != nil {
			supportreport.CaptureFromContext(ctx, "paperboat-server", "http_machines", "service_error", "machine_access_denied_audit_failed", err)
		}
	}
	decision, err := q.MachineAccessDecision(ctx, dbsqlc.MachineAccessDecisionParams{Actor: in.UserID, Machine: in.ID, Capability: in.Capability, ScopeSet: set, ScopeTeam: team})
	if err != nil {
		report(err)
		return
	}
	reason := decision.Reason
	if refusal != "" {
		reason = refusal
	}
	if reason == "" {
		// Allowed now: the refusal raced a change that granted access.
		return
	}
	metadata := accessMetadata(ctx, in.Capability)
	metadata["reason"] = reason
	if decision.PolicyVersion > 0 {
		metadata["policy_version"] = decision.PolicyVersion
	}
	window := strconv.FormatInt(time.Now().Unix()/int64(accessDeniedWindow/time.Second), 10)
	key := in.UserID + ":" + in.Capability + ":" + reason + ":" + window
	db.AfterTx(ctx, func() {
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), accessAuditTimeout)
		defer cancel()
		err := s.audit.Write(write, audit.Event{ActorUserID: in.UserID, ActorType: audit.ActorUser, EventType: accessDeniedEvent,
			ResourceType: accessResource, ResourceID: in.ID, Result: audit.ResultDenied, Reason: reason,
			IdempotencyKey: key, Metadata: metadata})
		if s.policy.Flows != nil {
			cliSession, console := auth.RequestSource(ctx)
			refusal := flowlog.Refusal{Machine: in.ID, Actor: in.UserID, Capability: in.Capability, Reason: reason,
				Workspace: decision.Workspace, CLISession: cliSession, Console: console}
			s.policy.Flows.Later(ctx, "http_machines", func(ctx context.Context) error { return s.policy.Flows.RecordDenied(ctx, refusal) })
		}
		report(err)
	})
}
