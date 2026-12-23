package operator

import (
	"context"
	"fmt"
)

// StatusCounts is work stuck on the server that nobody else would notice, for the operators' problems page
// (status/lib/problems.ts names each key).
func (s *Service) StatusCounts(ctx context.Context) (map[string]int64, error) {
	var operations, mail, billing, traffic int64
	err := s.store.Pool().QueryRow(ctx, `SELECT
 (SELECT count(*) FROM paperboat.control_operations WHERE state='dead_letter'),
 (SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE state='failed'),
 (SELECT count(*) FROM paperboat.billing_workspace_operations WHERE state='uncertain'),
 (SELECT count(*) FROM paperboat.managed_node_authority m WHERE m.retired_at IS NULL AND
   (SELECT coalesce(sum(d.bytes_in+d.bytes_out),0) FROM paperboat.node_capacity_daily d WHERE d.node_id=m.node_id AND d.day>=$1::date) >= $2::float8)`,
		s.now().UTC().Format("2006-01")+"-01", float64(s.capacity.MonthlyTrafficBytes)*s.capacity.TrafficWarnFraction).Scan(&operations, &mail, &billing, &traffic)
	if err != nil {
		return nil, fmt.Errorf("count stuck work: %w", err)
	}
	return map[string]int64{"stuck_operations": operations, "unsent_mail": mail, "uncertain_billing": billing, "nodes_near_traffic_limit": traffic}, nil
}
