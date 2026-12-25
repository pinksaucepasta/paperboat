package operatorinfra

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
)

var ErrRegionInUse = errors.New("region is still in use")

// ErrRegionName refuses a new region whose name in tunnel addresses is a tunnel's or another region's.
var ErrRegionName = errors.New("region name is taken")

// RegionTunnelsError is ErrRegionInUse for a region public TCP and UDP tunnels come in on: their addresses start with it.
type RegionTunnelsError struct {
	Total int
	Names []string // the first ones
}

func (e *RegionTunnelsError) Error() string { return ErrRegionInUse.Error() + " by tunnels" }
func (e *RegionTunnelsError) Unwrap() error { return ErrRegionInUse }

func (s *Service) DeleteRegion(ctx context.Context, actor, key, id, reason string) (Region, error) {
	var out Region
	if !validCommon(actor, key, id, reason) || !regionIdentifier.MatchString(id) {
		return out, ErrInvalid
	}
	in := RegionMutation{Action: "delete", ID: id, Reason: reason}
	err := s.mutate(ctx, actor, key, "region.deleted", id, in, &out, func(ctx context.Context, tx *db.Tx, event *audit.Event) error {
		// Enrollment locks this same row before reserving a managed installation.
		err := tx.QueryRow(ctx, `SELECT id,display_name,enabled,revision,updated_at
FROM operator_regions WHERE id=$1 FOR UPDATE`, id).Scan(&out.ID, &out.DisplayName, &out.Enabled, &out.Revision, &out.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		event.TargetName = out.DisplayName
		out.NodePrefix = selfhost.NodePrefix(out.ID, out.DisplayName)
		var tunnels RegionTunnelsError
		if err = tx.QueryRow(ctx, `SELECT count(*),coalesce((array_agg(t.name ORDER BY t.name))[1:20],'{}') FROM tunnels t
WHERE t.entry_region=$1 AND EXISTS (SELECT 1 FROM tunnel_public_ports c WHERE c.tunnel_id=t.id AND c.pool=$1 AND c.released_at IS NULL)`, id).Scan(&tunnels.Total, &tunnels.Names); err != nil {
			return err
		}
		if tunnels.Total > 0 {
			return &tunnels
		}
		var used bool
		// Installations carry their region on the node row, even while the claim is pending.
		err = tx.QueryRow(ctx, `SELECT
EXISTS (SELECT 1 FROM control_tunnel_nodes WHERE region=$1 AND state<>'retired') OR
EXISTS (SELECT 1 FROM workspace_edge_sets WHERE $1=ANY(regions)) OR
EXISTS (SELECT 1 FROM selfhost_regions WHERE slug=$1)`, id).Scan(&used)
		if err != nil {
			return err
		}
		if used {
			return ErrRegionInUse
		}
		_, err = tx.Exec(ctx, `DELETE FROM operator_regions WHERE id=$1`, id)
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23503" {
			return ErrRegionInUse
		}
		return err
	})
	if err != nil {
		return Region{}, err
	}
	return out, nil
}
