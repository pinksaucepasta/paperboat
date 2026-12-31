package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// DomainQuarantine is how long a released tunnel domain stays held before anyone can claim it.
const DomainQuarantine = 7 * 24 * time.Hour

// ReleaseTunnelsTx takes every domain off deleted and expired tunnels (nobody else can claim one for DomainQuarantine) and withdraws
// every certificate of theirs; the certificate workers revoke those at the CA and on the edges.
func ReleaseTunnelsTx(ctx context.Context, tx *Tx, tunnels []string, now time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_domains SET
 certificate_state=CASE WHEN certificate_strategy='none' THEN 'not_applicable' ELSE 'revoked' END, certificate_reference=NULL, certificate_expires_at=NULL,
 conflict_state='quarantined', quarantine_until=$2, generation=generation+1, deleted_at=$3, updated_at=$3
 WHERE tunnel_id=ANY($1::text[]) AND deleted_at IS NULL`, tunnels, now.Add(DomainQuarantine), now); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE paperboat.tunnel_certificate_records SET state='revoked', revoked_at=$2, updated_at=$2, failure_code='ca_revocation_pending'
 WHERE tunnel_id=ANY($1::text[]) AND target_kind='durable_route' AND state<>'revoked'`, tunnels, now)
	return err
}

// endMachineTunnelsTx ends every tunnel of machines that are being removed, as deleting each does: their names and domains are
// free at once. The rows go with the machine later.
func endMachineTunnelsTx(ctx context.Context, tx *Tx, machines []string, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT id FROM paperboat.tunnels WHERE created_by_host_id=ANY($1::text[]) AND desired_state<>'deleted' ORDER BY id`, machines)
	if err != nil {
		return err
	}
	tunnels, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tunnels) == 0 {
		return err
	}
	// The lock of every tunnel route write, before the statements whose triggers take it.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1885686843)`); err != nil {
		return err
	}
	if _, err := tx.Queries().EndTunnelLeasesV1(ctx, dbsqlc.EndTunnelLeasesV1Params{Ids: tunnels, EndReason: "owner_lost", Now: sql.NullTime{Time: now, Valid: true}}); err != nil {
		return err
	}
	for _, statement := range []string{
		`UPDATE paperboat.endpoints SET desired_state='removed', updated_at=$2 WHERE tunnel_id=ANY($1::text[]) AND desired_state<>'removed'`,
		`UPDATE paperboat.tunnel_routes SET desired_state='deleted', deleted_at=$2, updated_at=$2, generation=generation+1 WHERE tunnel_id=ANY($1::text[]) AND desired_state<>'deleted'`,
		`UPDATE paperboat.tunnels SET desired_state='deleted', paused_by_plan=false, deleted_at=$2, updated_at=$2, generation=generation+1 WHERE id=ANY($1::text[]) AND desired_state<>'deleted'`,
	} {
		if _, err := tx.Exec(ctx, statement, tunnels, now); err != nil {
			return err
		}
	}
	return ReleaseTunnelsTx(ctx, tx, tunnels, now)
}
