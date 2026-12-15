package usermachines

import (
	"context"
	"database/sql"
)

// noRouteError explains a machine without a runtime route: ErrNoEdgeForAccount when no Paperboat-managed edge node could
// carry its route, otherwise ErrProvisioningUnavailable (its carrier is not attached yet). The runtime route is carried
// only by a managed edge in every workspace mode (runtimeattachment.IngressURL; attach keeps its active carrier on a
// node_managed_edge_eligible node that is not draining), so "could carry" is node_serves_runtime_carrier, the test
// runtime_carrier_current applies, narrowed to those: a customer-run edge never counts. It is an upper bound on
// what attach picks (attach also wants the serving set and fresh capacity), so it can only miss a no-edge case, never
// call a servable account edgeless.
func (s *Service) noRouteError(ctx context.Context, userID string, ownerTeamID sql.NullString) error {
	var served bool
	err := s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.control_tunnel_nodes n WHERE n.state<>'draining' AND paperboat.node_managed_edge_eligible(n.id,$1,$2) AND paperboat.node_serves_runtime_carrier(n.id,$1,$2))`, userID, ownerTeamID).Scan(&served)
	if err != nil {
		return err
	}
	if !served {
		return ErrNoEdgeForAccount
	}
	return ErrProvisioningUnavailable
}
