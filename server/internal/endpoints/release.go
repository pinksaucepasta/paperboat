package endpoints

import (
	"context"
	"database/sql"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// DomainQuarantine is how long a released tunnel domain stays held before anyone can claim it.
const DomainQuarantine = 7 * 24 * time.Hour

// EndLeasesTx ends temporary tunnels: their edges drop the route, and their domains and certificates are given up. It
// returns how many it ended: one that ended before or was made lasting is left alone.
func EndLeasesTx(ctx context.Context, tx *db.Tx, tunnels []string, reason string, now time.Time) (int64, error) {
	if len(tunnels) == 0 {
		return 0, nil
	}
	allocation := "released"
	if reason == "failed" {
		allocation = "failed"
	}
	ended, err := tx.Queries().EndTunnelLeasesV1(ctx, dbsqlc.EndTunnelLeasesV1Params{Ids: tunnels, EndReason: reason, AllocationState: allocation, Now: sql.NullTime{Time: now, Valid: true}})
	if err != nil || len(ended) == 0 {
		return 0, err
	}
	return int64(len(ended)), ReleaseTunnelsTx(ctx, tx, ended, now)
}

// ReleaseTunnelsTx takes every domain off deleted tunnels (nobody else can claim one for DomainQuarantine) and withdraws
// every certificate of theirs; the certificate workers revoke those at the CA and on the edges.
func ReleaseTunnelsTx(ctx context.Context, tx *db.Tx, tunnels []string, now time.Time) error {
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
