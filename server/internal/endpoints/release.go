package endpoints

import (
	"context"
	"database/sql"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// EndLeasesTx ends temporary tunnels: their edges drop the route, and their domains and certificates are given up. It
// returns how many it ended: one that ended before or was made lasting is left alone.
func EndLeasesTx(ctx context.Context, tx *db.Tx, tunnels []string, reason string, now time.Time) (int64, error) {
	if len(tunnels) == 0 {
		return 0, nil
	}
	ended, err := tx.Queries().EndTunnelLeasesV1(ctx, dbsqlc.EndTunnelLeasesV1Params{Ids: tunnels, EndReason: reason, Now: sql.NullTime{Time: now, Valid: true}})
	if err != nil || len(ended) == 0 {
		return 0, err
	}
	return int64(len(ended)), db.ReleaseTunnelsTx(ctx, tx, ended, now)
}
