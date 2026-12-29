package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// RevokeMachinesPeerCredentialsTx ends the machines' CLI sessions and peer authority (their own and those sessions'
// certificates), in a constant number of statements. Both bump the peer identities of the owners' other machines through
// triggers (end_cli_sessions, advance_peer_network_for_certificates), rows their configuration requests update all the
// time, so removals run this first at READ COMMITTED, where the bumps wait for those writers instead of aborting;
// CleanupMachineMachineTx then finds nothing left of it to write. The caller holds the machine row locks.
// The triggers of the two UPDATEs lock overlapping sets of identities, so the sessions, their access sessions (whose
// writers go on to lock identities), the certificates and then every identity they reach are locked first, each in key
// order, as the triggers of other writers lock them.
func RevokeMachinesPeerCredentialsTx(ctx context.Context, tx *Tx, machineIDs []string, now time.Time) error {
	const endpoints = `WITH endpoints AS MATERIALIZED (
 SELECT m.user_id,m.id FROM user_machines m WHERE m.id=ANY($1)
 UNION SELECT s.user_id,s.id FROM user_machines m JOIN cli_client_sessions s ON s.user_machine_id=m.id AND s.user_id=m.user_id WHERE m.id=ANY($1)) `
	rows, err := tx.Query(ctx, `SELECT s.id,s.user_id FROM cli_client_sessions s JOIN user_machines m ON s.user_machine_id=m.id AND s.user_id=m.user_id
WHERE m.id=ANY($1) AND s.state='active' ORDER BY s.id FOR NO KEY UPDATE OF s`, machineIDs)
	if err != nil {
		return err
	}
	var sessions, owners []string
	var session, owner string
	if _, err = pgx.ForEachRow(rows, []any{&session, &owner}, func() error {
		sessions = append(sessions, session)
		if !slices.Contains(owners, owner) {
			owners = append(owners, owner)
		}
		return nil
	}); err != nil {
		return err
	}
	// By arrays, not a join: with statistics out of date a join read every access session once per CLI session, 108 s for
	// 1,000 machines.
	if _, err = tx.Exec(ctx, `SELECT 1 FROM user_machine_access_sessions a WHERE a.user_id=ANY($1) AND a.cli_client_session_id=ANY($2)
AND a.state='active' AND a.revoked_at IS NULL ORDER BY a.id FOR NO KEY UPDATE`, owners, sessions); err != nil {
		return err
	}
	for _, query := range []string{
		endpoints + `SELECT 1 FROM peer_endpoint_certificates c JOIN endpoints e ON c.user_id=e.user_id AND c.endpoint_id=e.id
WHERE c.revoked_at IS NULL ORDER BY c.fingerprint FOR NO KEY UPDATE OF c`,
		endpoints + `, access AS MATERIALIZED (
 SELECT a.user_id,a.user_machine_id,a.cli_client_session_id FROM endpoints e JOIN user_machine_access_sessions a ON a.user_id=e.user_id AND a.cli_client_session_id=e.id
 UNION SELECT a.user_id,a.user_machine_id,a.cli_client_session_id FROM endpoints e JOIN user_machine_access_sessions a ON a.user_id=e.user_id AND a.user_machine_id=e.id)
SELECT 1 FROM peer_network_identities n JOIN (
 SELECT user_id,id FROM endpoints UNION SELECT user_id,user_machine_id FROM access UNION SELECT user_id,cli_client_session_id FROM access
 UNION SELECT m.user_id,m.id FROM access a JOIN user_machines m ON m.id=a.user_machine_id) t ON n.user_id=t.user_id AND n.endpoint_id=t.id
ORDER BY n.user_id,n.endpoint_id FOR NO KEY UPDATE OF n`,
	} {
		if _, err := tx.Exec(ctx, query, machineIDs); err != nil {
			return err
		}
	}
	for _, query := range []string{
		`UPDATE cli_client_sessions s SET state='revoked',revoked_at=coalesce(s.revoked_at,$2),revocation_reason=coalesce(s.revocation_reason,'machine_removed'),version=s.version+1
FROM user_machines m WHERE m.id=ANY($1) AND s.user_machine_id=m.id AND s.user_id=m.user_id AND s.state='active'`,
		endpoints + `, requests AS (UPDATE peer_endpoint_enrollment_requests r SET state='revoked'
 FROM endpoints e WHERE r.user_id=e.user_id AND r.endpoint_id=e.id AND r.state='pending')
UPDATE peer_endpoint_certificates c SET revoked_at=$2,revocation_reason='endpoint_removed'
FROM endpoints e WHERE c.user_id=e.user_id AND c.endpoint_id=e.id AND c.revoked_at IS NULL`,
	} {
		if _, err := tx.Exec(ctx, query, machineIDs, now); err != nil {
			return err
		}
	}
	return nil
}

// CleanupMachineMachineTx fences machine credentials and state in the owning
// deletion transaction. Personal and team lifecycle paths share this cleanup.
func CleanupMachineMachineTx(ctx context.Context, tx *Tx, userID, userMachineID string, now time.Time) error {
	queries := tx.Queries()
	machineID := sql.NullString{String: userMachineID, Valid: true}
	revocationTime := sql.NullTime{Time: now, Valid: true}

	if err := endMachineTunnelsTx(ctx, tx, []string{userMachineID}, now); err != nil {
		return err
	}
	if _, err := queries.RevokeUserMachineE2EEKeys(ctx, dbsqlc.RevokeUserMachineE2EEKeysParams{
		RevocationTime: now, TargetUserID: userID, TargetMachineID: machineID,
	}); err != nil {
		return err
	}
	if _, err := queries.RevokeCLIClientSessionsForUserMachine(ctx, dbsqlc.RevokeCLIClientSessionsForUserMachineParams{
		RevocationTime: revocationTime, RevocationCause: sql.NullString{String: "machine_removed", Valid: true}, TargetMachineID: machineID, TargetUserID: userID,
	}); err != nil {
		return err
	}
	if _, err := queries.RevokeCLIClientAccessTokensForUserMachine(ctx, dbsqlc.RevokeCLIClientAccessTokensForUserMachineParams{
		RevocationTime: revocationTime, TargetMachineID: machineID, TargetUserID: userID,
	}); err != nil {
		return err
	}
	if _, err := queries.RevokeCLIClientRefreshTokensForUserMachine(ctx, dbsqlc.RevokeCLIClientRefreshTokensForUserMachineParams{
		RevocationTime: revocationTime, TargetMachineID: machineID, TargetUserID: userID,
	}); err != nil {
		return err
	}
	if _, err := queries.RevokeUserMachinePeerAuthority(ctx, dbsqlc.RevokeUserMachinePeerAuthorityParams{
		TargetMachineID: userMachineID, TargetUserID: userID, RevocationTime: revocationTime,
	}); err != nil {
		return err
	}
	if _, err := queries.ExpireUserMachinePairings(ctx, dbsqlc.ExpireUserMachinePairingsParams{ExpiredAt: now, TargetMachineID: machineID}); err != nil {
		return err
	}
	if _, err := queries.DeletePairingInstallations(ctx, dbsqlc.DeletePairingInstallationsParams{ExpiredAt: now, TargetMachineID: machineID}); err != nil {
		return err
	}
	if _, err := queries.ExpireUserMachineDiagnosticUploadIntents(ctx, dbsqlc.ExpireUserMachineDiagnosticUploadIntentsParams{TargetMachineID: machineID, TargetUserID: userID}); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineControlSessions(ctx, userMachineID); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineControlRenewals(ctx, userMachineID); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineTransferDestinationDefault(ctx, dbsqlc.DeleteUserMachineTransferDestinationDefaultParams{TargetUserID: userID, TargetMachineID: userMachineID}); err != nil {
		return err
	}
	if _, err := queries.ClearUserMachineTerminalTransferDestinationsForMachine(ctx, dbsqlc.ClearUserMachineTerminalTransferDestinationsForMachineParams{ExpiredAt: now, TargetMachineID: machineID}); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineTerminalSessionOperations(ctx, userMachineID); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineTerminalSessions(ctx, dbsqlc.DeleteUserMachineTerminalSessionsParams{ExpiredAt: now, TargetMachineID: userMachineID}); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineAvailabilityOperations(ctx, userMachineID); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineUpdateObservation(ctx, userMachineID); err != nil {
		return err
	}
	if _, err := queries.ExpireUserMachineMaintenanceApprovals(ctx, dbsqlc.ExpireUserMachineMaintenanceApprovalsParams{ExpiredAt: now, TargetMachineID: userMachineID}); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineSSHHostKeys(ctx, userMachineID); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineSSHHostKeySets(ctx, userMachineID); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineSSHHostKeyOwners(ctx, userMachineID); err != nil {
		return err
	}
	if _, err := queries.DeleteUserMachineSSHTarget(ctx, userMachineID); err != nil {
		return err
	}
	return nil
}

func RevokeMachineEnvironmentTx(ctx context.Context, tx *Tx, environmentID string, now time.Time) error {
	environment, err := tx.Queries().GetControlEnvironment(ctx, environmentID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && environment.DesiredState != "revoked" {
		if _, err := tx.Queries().UpdateControlEnvironmentDesiredState(ctx, dbsqlc.UpdateControlEnvironmentDesiredStateParams{DesiredState: "revoked", Now: now, ID: environmentID, ExpectedVersion: environment.DesiredVersion}); err != nil {
			return err
		}
	}
	if _, err := tx.Queries().RevokeControlHelpersForEnvironment(ctx, dbsqlc.RevokeControlHelpersForEnvironmentParams{RevokedAt: now, EnvironmentID: environmentID}); err != nil {
		return err
	}
	if _, err := tx.Queries().RevokeControlHelperEnrollmentsForEnvironment(ctx, dbsqlc.RevokeControlHelperEnrollmentsForEnvironmentParams{RevokedAt: sql.NullTime{Time: now, Valid: true}, EnvironmentID: environmentID}); err != nil {
		return err
	}
	if _, err := tx.Queries().RevokeControlConnectorForEnvironment(ctx, dbsqlc.RevokeControlConnectorForEnvironmentParams{RevokedAt: now, EnvironmentID: environmentID}); err != nil {
		return err
	}
	if _, err := tx.Queries().RevokeControlRoutesForEnvironment(ctx, dbsqlc.RevokeControlRoutesForEnvironmentParams{EnvironmentID: environmentID, Now: now}); err != nil {
		return err
	}
	if _, err = tx.Queries().RevokeControlConfigCredentialsForEnvironment(ctx, dbsqlc.RevokeControlConfigCredentialsForEnvironmentParams{EnvironmentID: environmentID, RevokedAt: sql.NullTime{Time: now, Valid: true}}); err != nil {
		return err
	}
	if _, err = tx.Queries().RevokeControlConfigRepositoryAccessForEnvironment(ctx, dbsqlc.RevokeControlConfigRepositoryAccessForEnvironmentParams{EnvironmentID: environmentID, Now: now}); err != nil {
		return err
	}
	if _, err = tx.Queries().RevokeControlConfigRepositoryLeasesForEnvironment(ctx, dbsqlc.RevokeControlConfigRepositoryLeasesForEnvironmentParams{EnvironmentID: sql.NullString{String: environmentID, Valid: true}, Now: sql.NullTime{Time: now, Valid: true}}); err != nil {
		return err
	}
	return nil
}
