package selfhost

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

var ErrPlacementMode = fmt.Errorf("%w: placement must match the workspace edge mode", ErrInvalid)
var ErrPlacementDomainRequired = fmt.Errorf("%w: verify a custom domain before placing a publication on a self-hosted server", ErrInvalid)

type Placement struct {
	InstallationID *string `json:"installation_id"`
	NodeID         *string `json:"node_id"`
}

func (s *Service) Placement(ctx context.Context, actor, tunnel string) (Placement, error) {
	if err := s.askTunnel(ctx, actor, tunnel, false); err != nil {
		return Placement{}, err
	}
	var installation, node string
	err := s.database.SQL().QueryRowContext(ctx, `SELECT p.installation_id,i.node_id FROM paperboat.selfhost_placements p JOIN paperboat.selfhost_installations i ON i.id=p.installation_id WHERE p.resource_kind='tunnel' AND p.resource_id=$1`, tunnel).Scan(&installation, &node)
	if err == sql.ErrNoRows {
		return Placement{}, nil
	}
	if err != nil {
		return Placement{}, err
	}
	return Placement{&installation, &node}, nil
}

// askTunnel lets actor at the placement of their own tunnel; for one that is a team's, as the team asks (askTeam).
func (s *Service) askTunnel(ctx context.Context, actor, tunnel string, write bool) error {
	var team sql.NullString
	err := s.database.SQL().QueryRowContext(ctx, `SELECT owner_team_id FROM paperboat.tunnels WHERE id=$1 AND account_id=$2`, tunnel, actor).Scan(&team)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	if err != nil || !team.Valid {
		return err
	}
	return s.askTeam(ctx, actor, team.String, write)
}

func (s *Service) SetPlacement(ctx context.Context, actor, tunnel string, installation *string) (Placement, error) {
	if err := s.askTunnel(ctx, actor, tunnel, true); err != nil {
		return Placement{}, err
	}
	var out Placement
	err := s.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) (placeErr error) {
		var before []string
		if err := tx.QueryRow(ctx, `SELECT coalesce(array_agg(installation_id),'{}') FROM paperboat.selfhost_placements WHERE resource_kind='tunnel' AND resource_id=$1`, tunnel).Scan(&before); err != nil {
			return err
		}
		if out, placeErr = setPlacementTx(ctx, tx, actor, tunnel, installation); placeErr != nil {
			return placeErr
		}
		after := []string{}
		if installation != nil {
			after = []string{*installation}
		}
		was, err := serverNames(ctx, tx, before)
		if err != nil {
			return err
		}
		is, err := serverNames(ctx, tx, after)
		if err != nil {
			return err
		}
		if changes := audit.Changed(audit.Change{Field: "server", Before: was, After: is}); len(changes) > 0 {
			return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: actor, ActorType: audit.ActorUser, EventType: "tunnel.server_changed", ResourceType: "tunnel", ResourceID: tunnel, Changes: changes})
		}
		return nil
	})
	return out, err
}

func setPlacementTx(ctx context.Context, tx *db.Tx, actor, tunnel string, installation *string) (Placement, error) {
	var owner, endpoint string
	err := tx.QueryRow(ctx, `SELECT account_id,stable_endpoint FROM paperboat.tunnels WHERE id=$1 FOR UPDATE`, tunnel).Scan(&owner, &endpoint)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && owner != actor {
		return Placement{}, ErrUnauthorized
	}
	if err != nil {
		return Placement{}, err
	}
	var mode string
	var team sql.NullString
	if err = tx.QueryRow(ctx, `SELECT paperboat.publication_workspace_team('tunnel',$1),paperboat.workspace_edge_mode($2,paperboat.publication_workspace_team('tunnel',$1))`, tunnel, owner).Scan(&team, &mode); err != nil {
		return Placement{}, err
	}
	if (installation == nil && mode != "managed-only") || (installation != nil && mode != "self-hosted-only") {
		return Placement{}, ErrPlacementMode
	}
	if installation != nil {
		var verified bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.tunnel_domains WHERE tunnel_id=$1 AND deleted_at IS NULL AND EXISTS(SELECT 1 FROM paperboat.workspace_domains wd WHERE wd.id=workspace_domain_id AND wd.ownership_state='verified') AND conflict_state='clear')`, tunnel).Scan(&verified); err != nil {
			return Placement{}, err
		}
		if !verified {
			return Placement{}, ErrPlacementDomainRequired
		}
	}
	out := Placement{}
	var targets []string
	selectedHost := ""
	if installation == nil {
		_, err = tx.Exec(ctx, `DELETE FROM paperboat.selfhost_placements WHERE resource_kind='tunnel' AND resource_id=$1`, tunnel)
	} else {
		var node, v4, v6 string
		err = tx.QueryRow(ctx, `SELECT i.node_id,n.endpoint_host,coalesce(host(n.public_ingress_ipv4),''),coalesce(host(n.public_ingress_ipv6),'') FROM paperboat.selfhost_installations i JOIN paperboat.control_tunnel_nodes n ON n.id=i.node_id WHERE i.id=$1 AND i.capability='tunnel' AND i.state='active' AND i.claim_complete AND i.scope_kind<>'global' AND paperboat.node_workspace_edge_eligible(i.node_id,$2,$3) FOR SHARE OF i,n`, *installation, owner, team).Scan(&node, &selectedHost, &v4, &v6)
		if errors.Is(err, pgx.ErrNoRows) {
			return out, ErrUnauthorized
		}
		if err != nil {
			return out, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO paperboat.selfhost_placements(resource_kind,resource_id,installation_id) VALUES('tunnel',$1,$2) ON CONFLICT(resource_kind,resource_id) DO UPDATE SET installation_id=excluded.installation_id`, tunnel, *installation)
		out = Placement{installation, &node}
		for _, value := range []string{v4, v6} {
			if value != "" {
				targets = append(targets, value)
			}
		}
		if len(targets) > 0 {
			selectedHost = targets[0]
		}
	}
	if err != nil {
		return out, err
	}
	// An edge's snapshot filters on node_route_eligible, so the move takes effect on its next pull.
	// The resource lock serializes domain creation and placement changes.
	if err = retargetDomains(ctx, tx, tunnel, endpoint, selectedHost, targets); err != nil {
		return out, err
	}
	return out, nil
}
