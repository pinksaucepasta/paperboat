package machineservices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// ErrElsewhere refuses what needs the machine in the service's network while it is in another.
var ErrElsewhere = errors.New("the machine is not in this service's network")

// ErrDenyAdmin refuses moving a service that a deny rule names to who is no admin of the rule's workspace.
var ErrDenyAdmin = errors.New("a deny rule names this service")

// RecordNetworks stores in which services' networks the machine is now, and the network of one that had none or that
// the machine knew again behind another router. What the last scan found was in the network before.
func (s *Service) RecordNetworks(ctx context.Context, machine string, networks []wire.ServiceNetwork) error {
	list, e := json.Marshal(networks)
	if e != nil {
		return e
	}
	return db.RetrySerializable(ctx, func() (resultErr error) {
		tx, e := db.BeginSerializable(ctx, s.DB)
		if e != nil {
			return e
		}
		defer captureServiceRollback(tx, &resultErr)
		var changed, moved bool
		e = tx.QueryRowContext(ctx, `WITH i AS (SELECT x->>'service_id' AS id,nullif(x->>'network','') AS network,(x->>'here')::boolean AS here FROM jsonb_array_elements($2::jsonb) x),
 was AS (SELECT n.id,n.elsewhere=i.here AS moved,CASE WHEN i.here THEN coalesce(i.network,n.network) ELSE n.network END AS network,NOT i.here AS elsewhere
  FROM i JOIN paperboat.machine_port_names n ON i.id IN (n.id,n.device_id,n.network_id) WHERE n.machine_id=$1 AND n.kind<>'port'),
 done AS (UPDATE paperboat.machine_port_names n SET network=was.network,elsewhere=was.elsewhere FROM was
  WHERE n.id=was.id AND (n.network,n.elsewhere) IS DISTINCT FROM (was.network,was.elsewhere) RETURNING was.moved)
 SELECT count(*)>0,coalesce(bool_or(moved),false) FROM done`, machine, list).Scan(&changed, &moved)
		if e != nil {
			return e
		}
		if moved {
			if _, e = tx.ExecContext(ctx, `UPDATE paperboat.machine_lan_discoveries SET items='[]'::jsonb WHERE machine_id=$1`, machine); e != nil {
				return e
			}
		}
		if changed {
			if e = publishSubnetHostsTx(ctx, tx, machine); e != nil {
				return e
			}
		}
		return tx.Commit()
	})
}

// forgetNetworkTx lets the machine learn the network of a service and the apps on it anew: a person published it, or gave it
// another address, where the machine is now.
func forgetNetworkTx(ctx context.Context, tx *sql.Tx, id string) error {
	_, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET network=NULL,elsewhere=false WHERE $1 IN (id,device_id,network_id)`, id)
	return e
}

// sameNetworkTx is a person saying that the network the machine is in now is this service's: everything the
// service's workspace publishes there learns it anew.
func sameNetworkTx(ctx context.Context, tx *sql.Tx, id string, c changedService) error {
	if c.kind != wire.KindHost && c.kind != wire.KindSubnet {
		return wire.ErrInvalid
	}
	_, e := tx.ExecContext(ctx, `UPDATE paperboat.machine_port_names SET network=NULL,elsewhere=false
 WHERE machine_id=$1 AND (network,coalesce(owner_team_id,owner_account_id))=(SELECT network,coalesce(owner_team_id,owner_account_id) FROM paperboat.machine_port_names WHERE id=$2)`, c.machine, id)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `SELECT paperboat.publish_machine_topic(ARRAY[$1::text],'lan_requests')`, c.machine)
	return e
}

// requireDenyAdminTx: a deny on a service, or on an app on it, follows its target, so moving the target away would open
// what the deny closes. Only an admin of the workspace whose rule it is may.
func requireDenyAdminTx(ctx context.Context, tx *sql.Tx, actor, id string) error {
	var refused bool
	e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.workspace_policy_rules r JOIN paperboat.workspace_policies w ON w.id=r.policy_id
 LEFT JOIN paperboat.teams t ON t.team_id=w.team_id LEFT JOIN paperboat.team_members member ON member.team_id=w.team_id AND member.account_id=$2 AND member.active
 WHERE r.deny AND r.action='private_access' AND r.target_kind='service' AND r.target_id IN (SELECT n.id FROM paperboat.machine_port_names n WHERE $1 IN (n.id,n.device_id))
  AND t.deleted_at IS NULL AND NOT CASE WHEN w.team_id IS NULL THEN w.owner_account=$2 ELSE member.account_id IS NOT NULL AND (t.owner_account=$2 OR member.role='admin') END)`, id, actor).Scan(&refused)
	if e == nil && refused {
		e = ErrDenyAdmin
	}
	return e
}
