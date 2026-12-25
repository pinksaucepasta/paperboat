package edgeset

import (
	"context"
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
)

// servingChangedSQL records the edge processes that serve now, for Paperboat's edges together and for each workspace that
// runs on its own, and returns the scopes where they are not the ones recorded before. Without any, Paperboat's row says so
// and a workspace has none, so the same process coming back is a change too.
var servingChangedSQL = `WITH serving AS (
 SELECT 'managed' AS scope_kind,'' AS scope_id,n.id,n.process_epoch FROM ` + ServingNodes + ` s JOIN control_tunnel_nodes n ON n.id=s.id
 UNION
 SELECT p.scope_kind,p.scope_id,n.id,n.process_epoch FROM selfhost_pool_policies p
 JOIN selfhost_installations i ON i.id=ANY(p.installation_ids) AND i.state='active' AND i.capability='tunnel' JOIN control_tunnel_nodes n ON n.id=i.node_id
 WHERE p.capability='tunnel' AND p.scope_kind IN ('account','team') AND n.state='ready' AND n.ready AND n.drain_deadline IS NULL
  AND n.last_heartbeat_at>now()-interval '15 seconds' AND n.registry_expires_at>now()
), gone AS (
 DELETE FROM serving_edges e WHERE scope_kind<>'managed' AND NOT EXISTS(SELECT 1 FROM serving s WHERE s.scope_kind=e.scope_kind AND s.scope_id=e.scope_id)
), scopes AS (
 SELECT 'managed' AS scope_kind,'' AS scope_id UNION SELECT scope_kind,scope_id FROM serving
)
INSERT INTO serving_edges(scope_kind,scope_id,processes)
SELECT scope_kind,scope_id,coalesce(string_agg(s.id||' '||s.process_epoch,',' ORDER BY s.id),'') FROM scopes LEFT JOIN serving s USING(scope_kind,scope_id) GROUP BY scope_kind,scope_id
ON CONFLICT(scope_kind,scope_id) DO UPDATE SET processes=EXCLUDED.processes,generation=serving_edges.generation+1 WHERE serving_edges.processes<>EXCLUDED.processes
RETURNING scope_kind,scope_id`

// announceServing tells machines that the edges they could hold a carrier to changed. Paperboat's edges concern every
// machine: their next wait answers it (machineevents.TopicEdges). A workspace's own edge wakes that workspace's machines.
func announceServing(ctx context.Context, database *db.DB) error {
	err := database.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		rows, err := tx.Query(ctx, servingChangedSQL)
		if err != nil {
			return err
		}
		var changed []Scope
		for rows.Next() {
			var s Scope
			if err = rows.Scan(&s.Kind, &s.ID); err != nil {
				break
			}
			changed = append(changed, s)
		}
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
		if err != nil {
			return err
		}
		for _, s := range changed {
			if s.Kind == "managed" {
				err = machineevents.NotifyEdges(ctx, tx)
			} else {
				err = EnqueueWake(ctx, tx, s)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("announce serving edges: %w", err)
	}
	return nil
}
