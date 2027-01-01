package accountdeletion

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// Outbox job kinds, with audit.DeletedActorJob. The names are stored in account_deletion_jobs. The target is the provider subject, the paid subscription, the mail's
// fixed name, or the last audit chunk done.
const (
	jobProviderUser = "workos_user"
	jobCancelNow    = "stripe_subscription"
	// JobCancelAtPeriodEnd and JobCancelNow are queued by an operator's ban of an account or team.
	JobCancelAtPeriodEnd = "stripe_cancel_at_period_end"
	JobCancelNow         = jobCancelNow
	jobConfirmation      = "confirmation_mail"
	confirmationMailID   = "account-deleted"
)

// ErrLastAdmin says nobody could open the admin panel any more.
var ErrLastAdmin = errors.New("the last admin of the server cannot delete their account")

// teamsMachines are the machines the account added to a team: they, their identity and their ENV key go on for the team.
const teamsMachines = `SELECT id FROM live_user_machines WHERE user_id=$1 AND owner_team_id IS NOT NULL`

// waits: the account waits for approval. Whoever made it need not own the address, so invitations for the address stay.
const waits = `(SELECT status FROM users WHERE id=$1)='waiting'`

// eraseSteps are the personal rows the deletion removes, revokes or stops. Each is scoped to the
// account in $1. Order matters: a row is removed after the rows that reference it.
var eraseSteps = []struct{ name, query string }{
	{"browser sessions", `UPDATE sessions SET revoked_at=coalesce(revoked_at,now()), workos_refresh_token_ciphertext=NULL, updated_at=now(), version=version+1 WHERE user_id=$1 AND revoked_at IS NULL`},
	{"browser access sessions", `UPDATE browser_access_sessions SET revoked_at=coalesce(revoked_at,now()) WHERE (account_id=$1 OR owner_account_id=$1) AND revoked_at IS NULL`},
	{"CLI client sessions", `UPDATE cli_client_sessions SET state='revoked', revoked_at=coalesce(revoked_at,now()), revocation_reason='account_deleted' WHERE user_id=$1 AND state='active'`},
	{"CLI refresh tokens", `UPDATE cli_refresh_tokens SET state='revoked', revoked_at=coalesce(revoked_at,now()) WHERE state='active' AND cli_client_session_id IN (SELECT id FROM cli_client_sessions WHERE user_id=$1)`},
	{"CLI access tokens", `UPDATE cli_access_tokens SET revoked_at=coalesce(revoked_at,now()) WHERE revoked_at IS NULL AND cli_client_session_id IN (SELECT id FROM cli_client_sessions WHERE user_id=$1)`},
	{"API tokens", `UPDATE api_tokens SET revoked_at=now(), revoked_by='account_deleted' WHERE account_id=$1 AND revoked_at IS NULL`},
	{"recipes", `UPDATE recipes SET revoked_at=now(), revoked_by='account_deleted' WHERE account_id=$1 AND revoked_at IS NULL`},
	{"device grants", `DELETE FROM device_grants WHERE user_id=$1`},
	{"managed SSH keys", `UPDATE managed_ssh_client_keys SET revoked_at=coalesce(revoked_at,now()) WHERE user_id=$1 AND revoked_at IS NULL`},
	{"recording shares", `DELETE FROM recording_shares WHERE created_by=$1`},
	{"browser terminal tickets", `DELETE FROM browser_terminal_tickets WHERE user_id=$1`},

	{"peer enrollment requests", `DELETE FROM peer_endpoint_enrollment_requests WHERE user_id=$1 AND endpoint_id NOT IN (` + teamsMachines + `)`},
	{"peer certificate operations", `DELETE FROM peer_endpoint_certificate_operations WHERE user_id=$1 AND certificate_fingerprint NOT IN (SELECT fingerprint FROM peer_endpoint_certificates WHERE endpoint_id IN (` + teamsMachines + `))`},
	{"peer certificate revocations", `DELETE FROM peer_endpoint_certificate_revocations WHERE user_id=$1 AND certificate_fingerprint NOT IN (SELECT fingerprint FROM peer_endpoint_certificates WHERE endpoint_id IN (` + teamsMachines + `))`},
	{"peer registration operations", `DELETE FROM peer_network_registration_operations WHERE user_id=$1 AND endpoint_id NOT IN (` + teamsMachines + `)`},
	// Identities reference their certificate (ON DELETE RESTRICT), so they go first.
	{"peer network identities", `DELETE FROM peer_network_identities WHERE user_id=$1 AND endpoint_id NOT IN (` + teamsMachines + `)`},
	{"peer endpoint certificates", `DELETE FROM peer_endpoint_certificates WHERE user_id=$1 AND endpoint_id NOT IN (` + teamsMachines + `)`},
	{"account E2EE keys", `DELETE FROM account_e2ee_keys WHERE user_id=$1`},
	{"account E2EE roots", `DELETE FROM account_e2ee_roots WHERE user_id=$1`},

	// Every workspace: a personal layer exists in each team workspace the account joined (vault_layers.go).
	{"personal ENV scopes", `DELETE FROM environment_vault_scopes WHERE owner_kind='personal' AND owner_id=$1`},
	{"personal ENV hosts", `DELETE FROM environment_vault_hosts WHERE account_id=$1 AND machine_id NOT IN (` + teamsMachines + `)`},
	{"personal ENV rotations", `DELETE FROM environment_vault_personal_rotation_scopes WHERE account_id=$1`},
	{"personal ENV rotations", `DELETE FROM environment_vault_personal_rotations WHERE account_id=$1`},
	{"personal ENV epochs", `DELETE FROM environment_vault_personal_epochs WHERE account_id=$1`},
	{"ENV operations", `DELETE FROM environment_vault_operations WHERE account_id=$1`},
	{"ENV account configuration", `DELETE FROM environment_vault_account_configurations WHERE account_id=$1`},
	{"personal password vaults", `DELETE FROM environment_password_vaults WHERE account_id=$1`},

	// A node others use goes to one of them, and they leave the nodes of others.
	{"their nodes that others use", `SELECT paperboat.selfhost_hand_over_v1(server_id) FROM selfhost_servers WHERE scope_kind='account' AND scope_id=$1`},
	{"use of others' nodes", `SELECT paperboat.selfhost_leave_all_v1('account',$1)`},

	{"personal tunnel leases", `UPDATE tunnel_leases SET end_reason='stopped' WHERE end_reason IS NULL AND tunnel_id IN (SELECT id FROM tunnels WHERE account_id=$1 AND owner_team_id IS NULL)`},
	// What is on a machine they added to a team is the team's: browser ports, domains, logs and who may open a tunnel stay.
	{"lazy activations", `DELETE FROM lazy_activations WHERE policy_id IN (SELECT id FROM lazy_access_policies WHERE account_id=$1 AND machine_id NOT IN (SELECT id FROM live_user_machines WHERE user_id=$1 AND owner_team_id IS NOT NULL))`},
	{"lazy access policies", `DELETE FROM lazy_access_policies WHERE account_id=$1 AND machine_id NOT IN (SELECT id FROM live_user_machines WHERE user_id=$1 AND owner_team_id IS NOT NULL)`},
	{"lazy runtime owners", `DELETE FROM lazy_runtime_owners WHERE account_id=$1 AND machine_id NOT IN (SELECT id FROM live_user_machines WHERE user_id=$1 AND owner_team_id IS NOT NULL)`},
	{"personal endpoints", `DELETE FROM endpoints WHERE account_id=$1 AND owner_team_id IS NULL`},

	{"personal tunnel routes", `UPDATE tunnel_routes SET desired_state='deleted', deleted_at=now(), updated_at=now(), generation=generation+1 WHERE desired_state<>'deleted' AND tunnel_id IN (SELECT id FROM tunnels WHERE account_id=$1 AND owner_team_id IS NULL)`},
	{"personal tunnel domains", `UPDATE tunnel_domains SET deleted_at=now(), updated_at=now(), generation=generation+1 WHERE account_id=$1 AND deleted_at IS NULL AND NOT EXISTS(SELECT 1 FROM tunnels t JOIN live_user_machines m ON m.id=t.created_by_host_id AND m.owner_team_id=t.owner_team_id WHERE t.id=tunnel_domains.tunnel_id)`},
	{"personal tunnels", `UPDATE tunnels SET desired_state='deleted', paused_by_plan=false, deleted_at=now(), updated_at=now(), generation=generation+1 WHERE account_id=$1 AND owner_team_id IS NULL AND deleted_at IS NULL`},
	{"tunnel logs", `DELETE FROM tunnel_log_entries WHERE account_id=$1 AND NOT EXISTS(SELECT 1 FROM tunnels t JOIN live_user_machines m ON m.id=t.created_by_host_id AND m.owner_team_id=t.owner_team_id WHERE t.id=tunnel_log_entries.tunnel_id)`},

	{"config conflict resolutions", `DELETE FROM control_config_conflict_resolutions WHERE requested_by_user_id=$1`},
	{"personal config credentials", `DELETE FROM control_config_credentials WHERE machine_id IN (SELECT id FROM user_machines WHERE user_id=$1 AND owner_team_id IS NULL)`},
	{"personal config assignments", `DELETE FROM control_config_assignments WHERE machine_id IN (SELECT id FROM user_machines WHERE user_id=$1 AND owner_team_id IS NULL)`},
	{"config repositories", `DELETE FROM control_config_repositories r WHERE owner_user_id=$1 AND NOT EXISTS (SELECT 1 FROM control_config_assignments a JOIN live_user_machines m ON m.id=a.machine_id WHERE a.repository_id=r.id AND a.adopted_team_id=m.owner_team_id)`},
	{"config environments", `UPDATE control_environments SET owner_user_id=NULL, desired_state='revoked', revoked_at=coalesce(revoked_at,now()), updated_at=now() WHERE owner_user_id=$1 AND NOT EXISTS (SELECT 1 FROM live_user_machines m WHERE m.environment_id=control_environments.id AND m.owner_team_id IS NOT NULL)`},
	{"config compare admissions", `DELETE FROM config_compare_admissions WHERE account_id=$1`},

	{"mail not sent", `DELETE FROM transactional_mail_outbox WHERE state<>'sent' AND payload->'to' ? (SELECT primary_email FROM users WHERE id=$1) AND NOT (invitation_id IS NOT NULL AND ` + waits + `)`},
	{"team inbox receipts", `DELETE FROM team_inbox_receipt_outbox WHERE recipient_account=$1`},
	{"team inbox requests", `DELETE FROM team_inbox_requests WHERE sender_account=$1 OR recipient_account=$1`},
	{"team inbox policies", `DELETE FROM team_inbox_policies WHERE account_id=$1`},
	{"team inbox sender policies", `DELETE FROM team_inbox_sender_policies WHERE sender_account=$1 OR recipient_account=$1`},

	{"GitHub native links", `DELETE FROM github_native_links WHERE user_id=$1`},
	{"GitHub repository provisioning", `DELETE FROM github_repo_provisioning_attempts WHERE user_id=$1`},
	{"GitHub accounts", `DELETE FROM github_accounts WHERE user_id=$1`},

	// Usage history: its names and what late reports are matched to go here, in a few rows. Without them no page shows the
	// sums, and retention removes those in batches (deletedUsageTables). Charged totals stay with the billing record. In a
	// team's history the bytes stay the team's, without the member.
	{"usage names", `DELETE FROM bandwidth_paths WHERE workspace_id='personal:'||$1`},
	{"usage authorities", `DELETE FROM native_usage_authorities WHERE workspace_id='personal:'||$1`},
	{"usage member in teams", `UPDATE bandwidth_paths SET actor_account_id='' WHERE actor_account_id=$1 AND workspace_id IN (SELECT 'team:'||team_id FROM team_members WHERE account_id=$1)`},

	{"billing portal operations", `DELETE FROM billing_portal_operations WHERE user_id=$1`},
	{"billing checkout reservations", `DELETE FROM billing_checkout_reservations WHERE user_id=$1`},

	{"usage counters", `DELETE FROM product_usage_days WHERE account_id=$1`},

	{"favorites", `DELETE FROM user_favorites WHERE user_id=$1`},
	{"announcement receipts", `DELETE FROM announcement_receipts WHERE user_id=$1`},
	{"announcements for the account", `DELETE FROM announcements WHERE audience_kind='user' AND audience_value=$1`},
	{"notices of the admin panel", `DELETE FROM announcements WHERE audience_kind='admin' AND audience_value IN (SELECT id FROM operator_accounts WHERE user_id=$1)`},
	{"what was read in the admin panel", `DELETE FROM operator_bell_reads WHERE operator_id IN (SELECT id FROM operator_accounts WHERE user_id=$1)`},
	{"transfer destination defaults", `DELETE FROM user_transfer_destination_defaults WHERE user_id=$1`},
	{"personal bucket", `DELETE FROM personal_buckets WHERE account_id=$1`},
	{"access keys", `DELETE FROM access_keys WHERE created_by=$1`},
	{"browser viewer policies", `DELETE FROM browser_viewer_policies WHERE owner_account_id=$1 AND NOT EXISTS(SELECT 1 FROM tunnels t JOIN live_user_machines m ON m.id=t.created_by_host_id AND m.owner_team_id=t.owner_team_id WHERE t.id=browser_viewer_policies.resource_id)`},
	{"browser viewer policies changed for others", `UPDATE browser_viewer_policies SET updated_by_account=owner_account_id WHERE updated_by_account=$1`},
	{"identity links", `DELETE FROM user_identities WHERE user_id=$1`},

	// A server with its own accounts; empty elsewhere.
	{"unfinished sign-ins", `DELETE FROM pending_sign_ins WHERE user_id=$1`},
	{"company accounts", `DELETE FROM team_company_identities WHERE account_id=$1`},
	{"company log", `UPDATE team_company_log SET subject='' WHERE lower(subject)=(SELECT lower(primary_email) FROM users WHERE id=$1)`},
	{"provider trips", `DELETE FROM sign_in_provider_trips WHERE user_id=$1`},
	{"sign-in links", `DELETE FROM sign_in_links WHERE user_id=$1 OR paperboat.canonical_email_address(email)=(SELECT paperboat.canonical_email_address(primary_email) FROM users WHERE id=$1) AND NOT (kind='invitation' AND ` + waits + `)`},
	{"second factor", `DELETE FROM user_totp WHERE user_id=$1`},
	{"recovery codes", `DELETE FROM user_recovery_codes WHERE user_id=$1`},
	{"passkeys", `DELETE FROM sign_in_passkeys WHERE user_id=$1 OR operator_id=(SELECT id FROM operator_accounts WHERE user_id=$1)`},
	{"password", `DELETE FROM user_credentials WHERE user_id=$1`},
	{"session origins", `UPDATE sessions SET client='',address='' WHERE user_id=$1 AND (client<>'' OR address<>'')`},
	{"agent tokens", `DELETE FROM agent_tokens WHERE user_id=$1`},
	{"agent requests", `DELETE FROM agent_consents WHERE user_id=$1`},
	{"admin panel role", `UPDATE operator_accounts SET status='disabled',email='deleted:'||id,display_name='' WHERE user_id=$1`},
}

// eraseTx performs the whole deletion. It returns OwnedTeamsError before changing anything when the
// account owns a team with other members; any other error rolls the whole deletion back.
func (s *Service) eraseTx(ctx context.Context, tx *db.Tx, userID, status string, locked []string) error {
	subject, email, deletedTeams, err := planTx(ctx, tx, userID, status, locked)
	if err != nil {
		return err
	}
	if err := operatorauth.AccountEndsTx(ctx, tx, userID); err != nil {
		if errors.Is(err, operatorauth.ErrConflict) {
			return ErrLastAdmin
		}
		return err
	}
	if err := s.leaveTeamsTx(ctx, tx, userID, deletedTeams); err != nil {
		return err
	}
	if err := s.eraseMachinesTx(ctx, tx, userID); err != nil {
		return err
	}
	for _, step := range eraseSteps {
		if _, err := tx.Exec(ctx, step.query, userID); err != nil {
			return fmt.Errorf("account deletion: remove %s: %w", step.name, err)
		}
	}
	if err := anonymizeAuditTx(ctx, tx, userID); err != nil {
		return err
	}
	// Staff's log keeps that an account was deleted, and nothing of who: no address, no browser, only its random id.
	if err := audit.NewWriter(nil).WriteTx(audit.WithClient(ctx, audit.Client{}), tx, audit.Event{ActorType: "deleted_user",
		EventType: "account.deleted", ResourceType: "account", ResourceID: userID, IdempotencyKey: "account.deleted:" + userID}); err != nil {
		return fmt.Errorf("account deletion: record it: %w", err)
	}
	if status != "active" {
		email = ""
	}
	if err := queueProviderJobsTx(ctx, tx, userID, subject, email, deletedTeams); err != nil {
		return err
	}
	// The row stays: billing and audit reference it. It holds no name, email or sign-in identity.
	if _, err := tx.Exec(ctx, `UPDATE users SET status='deleted', role='user', primary_email='deleted:'||id, canonical_email=NULL,
		display_name='', email_verified=false, workos_subject='deleted:'||id, updated_at=now(), version=version+1 WHERE id=$1`, userID); err != nil {
		return fmt.Errorf("account deletion: mark user deleted: %w", err)
	}
	return nil
}

// planTx locks what the deletion writes (the account's teams, then the account row) and decides it: the single-member
// teams the account owns are deleted with it; a team it owns with other members blocks it (OwnedTeamsError).
func planTx(ctx context.Context, tx *db.Tx, userID, status string, locked []string) (subject, email string, deletedTeams []string, err error) {
	if err := db.LockTeamsFor(ctx, tx, true, locked...); err != nil {
		return "", "", nil, fmt.Errorf("account deletion: lock teams: %w", err)
	}
	subject, email, err = lockUserTx(ctx, tx, userID, status)
	if err != nil {
		return "", "", nil, err
	}
	current, err := accountTeams(ctx, tx, userID)
	if err != nil {
		return "", "", nil, fmt.Errorf("account deletion: list teams: %w", err)
	}
	for _, team := range current {
		if !slices.Contains(locked, team) {
			return "", "", nil, errTeamsChanged
		}
	}
	owned, err := ownedTeamsTx(ctx, tx, userID)
	if err != nil {
		return "", "", nil, err
	}
	var blocking []TeamBlock
	for _, t := range owned {
		if t.Members > 1 {
			blocking = append(blocking, t)
		} else {
			deletedTeams = append(deletedTeams, t.Slug)
		}
	}
	if len(blocking) > 0 {
		return "", "", nil, &OwnedTeamsError{Teams: blocking}
	}
	return subject, email, deletedTeams, nil
}

// peerSteps are the erase steps that write the account's peer identity rows: revoking its CLI sessions bumps every
// machine they reached, and the identities themselves are deleted. The account's machines' configuration requests
// update those rows all the time, so erasePeerStateFirst runs these steps before the serializable erase.
var peerSteps = []string{"CLI client sessions", "peer network identities"}

// erasePeerStateFirst runs the deletion's writes of peer identity rows in a short READ COMMITTED transaction before the
// serializable erase: there they lost every retry to the machines' configuration requests (40001), here they wait for
// the writers' row locks. It ends the deleted teams' machines' CLI sessions and peer authority (their enrollers may be
// other accounts, whose identities those bump), then the account's peerSteps. Invariants:
//   - only a deletion that would go ahead does anything: planTx, the same function the erase calls, under the same
//     locks (account ENV session lock, team locks, account row lock) on committed state; otherwise nothing happens here
//     and the erase reports the error. The erase re-checks all of it and stays the authority;
//   - every active CLI session ends and every identity row goes: the UPDATE and DELETE re-check their rows; anything
//     created after this step is handled by the erase's own steps (the same queries);
//   - the identity bumps are increments on locked rows, with no read-then-write.
//
// If the erase then fails, the account's sessions and peer identities stay ended: the safe side for an account its
// owner asked to delete, and the retry completes the deletion.
func (s *Service) erasePeerStateFirst(ctx context.Context, userID, status string, locked []string) error {
	return s.db.InReadCommittedTxUnderSessionLock(ctx, userID, environment.VaultAccountLockSeed, func(ctx context.Context, tx *db.Tx) error {
		_, _, deletedTeams, err := planTx(ctx, tx, userID, status, locked)
		if err != nil {
			return nil
		}
		for _, team := range deletedTeams {
			if err := teams.RevokeTeamMachinesPeerCredentialsTx(ctx, tx, team, ""); err != nil {
				return fmt.Errorf("account deletion: revoke team machines' peer credentials: %w", err)
			}
		}
		for _, step := range eraseSteps {
			if !slices.Contains(peerSteps, step.name) {
				continue
			}
			if _, err := tx.Exec(ctx, step.query, userID); err != nil {
				return fmt.Errorf("account deletion: remove %s: %w", step.name, err)
			}
		}
		return nil
	})
}

// errTeamsChanged means the account joined a team after its teams were read; the deletion is retried.
var errTeamsChanged = errors.New("account deletion: the account's teams changed; retry")

// accountTeams is every team the deletion may write: those the account is or was a member of, and those it owns.
func accountTeams(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, userID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT team_id FROM paperboat.team_members WHERE account_id=$1 UNION SELECT team_id FROM paperboat.teams WHERE owner_account=$1`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func lockUserTx(ctx context.Context, tx *db.Tx, userID, wanted string) (subject, email string, err error) {
	var status string
	err = tx.QueryRow(ctx, `SELECT workos_subject, primary_email, status FROM users WHERE id=$1 FOR UPDATE`, userID).Scan(&subject, &email, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrAccountNotActive
	}
	if err != nil {
		return "", "", fmt.Errorf("account deletion: lock account: %w", err)
	}
	if status != wanted {
		return "", "", ErrAccountNotActive
	}
	return subject, email, nil
}

// ownedTeamsTx is ownedTeams inside the deletion transaction.
func ownedTeamsTx(ctx context.Context, tx *db.Tx, userID string) ([]TeamBlock, error) {
	rows, err := tx.Query(ctx, `SELECT team_id, coalesce(display_name,'') FROM teams WHERE owner_account=$1 AND deleted_at IS NULL ORDER BY team_id`, userID)
	if err != nil {
		return nil, fmt.Errorf("account deletion: list owned teams: %w", err)
	}
	var out []TeamBlock
	for rows.Next() {
		var t TeamBlock
		if err := rows.Scan(&t.Slug, &t.Name); err != nil {
			rows.Close()
			return nil, fmt.Errorf("account deletion: read owned team: %w", err)
		}
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("account deletion: list owned teams: %w", err)
	}
	for i := range out {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM team_members WHERE team_id=$1 AND active`, out[i].Slug).Scan(&out[i].Members); err != nil {
			return nil, fmt.Errorf("account deletion: count team members: %w", err)
		}
		if out[i].Name == "" {
			out[i].Name = out[i].Slug
		}
	}
	return out, nil
}

// leaveTeamsTx deletes the single-member teams the account owns and removes the account from every
// other team it is in, with the same revocations the team actions use.
func (s *Service) leaveTeamsTx(ctx context.Context, tx *db.Tx, userID string, deletedTeams []string) error {
	for _, team := range deletedTeams {
		if err := teams.DeleteTeamTx(ctx, tx, team); err != nil {
			return fmt.Errorf("account deletion: delete team: %w", err)
		}
	}
	rows, err := tx.Query(ctx, `SELECT m.team_id FROM team_members m JOIN teams t ON t.team_id=m.team_id
		WHERE m.account_id=$1 AND m.active AND t.deleted_at IS NULL AND t.owner_account<>$1 ORDER BY m.team_id`, userID)
	if err != nil {
		return fmt.Errorf("account deletion: list team memberships: %w", err)
	}
	var memberships []string
	for rows.Next() {
		var team string
		if err := rows.Scan(&team); err != nil {
			rows.Close()
			return fmt.Errorf("account deletion: read team membership: %w", err)
		}
		memberships = append(memberships, team)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("account deletion: list team memberships: %w", err)
	}
	for _, team := range memberships {
		if err := teams.RemoveMemberTx(ctx, tx, team, userID); err != nil {
			return fmt.Errorf("account deletion: leave team: %w", err)
		}
	}
	return nil
}

// eraseMachinesTx deletes every personal machine with the same revocation as the delete action, set-based:
// the rows are locked in one query and removed a chunk at a time, not machine by machine.
func (s *Service) eraseMachinesTx(ctx context.Context, tx *db.Tx, userID string) error {
	rows, err := tx.Query(ctx, `SELECT id, environment_id, alias FROM user_machines WHERE user_id=$1 AND owner_team_id IS NULL AND deleted_at IS NULL AND machine_management_allowed($1,id) ORDER BY id FOR UPDATE`, userID)
	if err != nil {
		return fmt.Errorf("account deletion: lock machines: %w", err)
	}
	var machines []usermachines.MachineRef
	for rows.Next() {
		var m usermachines.MachineRef
		if err := rows.Scan(&m.ID, &m.EnvironmentID, &m.Alias); err != nil {
			rows.Close()
			return fmt.Errorf("account deletion: read machine: %w", err)
		}
		machines = append(machines, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("account deletion: lock machines: %w", err)
	}
	if err := s.machines.DeleteMachinesTx(ctx, tx, userID, machines); err != nil {
		return fmt.Errorf("account deletion: delete machines: %w", err)
	}
	return nil
}

// anonymizeAuditTx clears the actor of every audit event the account performed. The events stay,
// shown as a deleted user; the append-only trigger allows only this actor change.
func anonymizeAuditTx(ctx context.Context, tx *db.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT set_config('paperboat.audit_anonymize', 'on', true)`); err != nil {
		return fmt.Errorf("account deletion: enable audit anonymization: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE audit_events SET actor_type='deleted_user', actor_user_id=NULL, actor_email=NULL, actor_id=NULL,
		account_id=CASE WHEN account_id=$1 THEN NULL ELSE account_id END WHERE actor_user_id=$1`, userID); err != nil {
		return fmt.Errorf("account deletion: anonymize audit events: %w", err)
	}
	// The events in chunks take longer than a request may: a job rewrites them, and until then audit.Read clears them.
	if err := queueJobTx(ctx, tx, userID, audit.DeletedActorJob, "0", ""); err != nil {
		return err
	}
	// Network flow rows in other workspaces name the account as their source: they stay, without it.
	if _, err := tx.Exec(ctx, `UPDATE flow_events SET src_account_id=NULL, src_email=NULL, src_machine_id=NULL, src_machine_name=NULL WHERE src_account_id=$1`, userID); err != nil {
		return fmt.Errorf("account deletion: anonymize flow sources: %w", err)
	}
	return nil
}

// queueProviderJobsTx records the provider work that runs after commit: the provider's user, every
// subscription still active on the account or on a team it deleted, and the confirmation mail to email ("": to nobody).
func queueProviderJobsTx(ctx context.Context, tx *db.Tx, userID, subject, email string, deletedTeams []string) error {
	if subject != "" && subject != userID { // an account of this server itself has no provider behind it
		if err := queueJobTx(ctx, tx, userID, jobProviderUser, subject, ""); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT provider_subscription_id FROM billing_workspaces
		WHERE (user_id=$1 OR team_id=ANY($2::text[])) AND provider_subscription_id IS NOT NULL AND state NOT IN ('canceled','incomplete_expired')
		ORDER BY provider_subscription_id`, userID, deletedTeams)
	if err != nil {
		return fmt.Errorf("account deletion: list subscriptions: %w", err)
	}
	var subscriptions []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("account deletion: read subscription: %w", err)
		}
		subscriptions = append(subscriptions, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("account deletion: list subscriptions: %w", err)
	}
	for _, id := range subscriptions {
		if err := queueJobTx(ctx, tx, userID, jobCancelNow, id, ""); err != nil {
			return err
		}
	}
	if email == "" {
		return nil
	}
	return queueJobTx(ctx, tx, userID, jobConfirmation, confirmationMailID, email)
}

func queueJobTx(ctx context.Context, tx *db.Tx, userID, kind, target, recipient string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO account_deletion_jobs (id,user_id,kind,target,recipient) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (user_id,kind,target) DO NOTHING`,
		uuid.NewString(), userID, kind, target, recipient); err != nil {
		return fmt.Errorf("account deletion: queue %s: %w", kind, err)
	}
	return nil
}
