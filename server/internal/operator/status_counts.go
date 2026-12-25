package operator

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/shared/edgeports"
)

// StatusCounts is work stuck on the server that nobody else would notice, for the operators' problems page
// (server/internal/problems names each key), and "ports:<region>": how many percent of a region's public port numbers are taken,
// once that is 65 or more (a problem from 70, over below 65). The numbers on self-hosted edges are their owners' matter.
func (s *Service) StatusCounts(ctx context.Context) (map[string]int64, error) {
	var operations, mail, billing, traffic, records int64
	err := s.store.Pool().QueryRow(ctx, `SELECT
 (SELECT count(*) FROM paperboat.control_operations WHERE state='dead_letter'),
 (SELECT count(*) FROM paperboat.transactional_mail_outbox WHERE state='failed'),
 (SELECT count(*) FROM paperboat.billing_workspace_operations WHERE state='uncertain'),
 (SELECT count(*) FROM paperboat.managed_node_authority m WHERE m.retired_at IS NULL AND
   (SELECT coalesce(sum(d.bytes_in+d.bytes_out),0) FROM paperboat.node_capacity_daily d WHERE d.node_id=m.node_id AND d.day>=$1::date) >= $2::float8),
 (SELECT count(*) FROM paperboat.dns_records WHERE kept_at IS NOT NULL)`,
		s.now().UTC().Format("2006-01")+"-01", float64(s.capacity.MonthlyTrafficBytes)*s.capacity.TrafficWarnFraction).Scan(&operations, &mail, &billing, &traffic, &records)
	if err != nil {
		return nil, fmt.Errorf("count stuck work: %w", err)
	}
	counts := map[string]int64{"stuck_operations": operations, "unsent_mail": mail, "uncertain_billing": billing, "nodes_near_traffic_limit": traffic, "dns_records_kept": records}
	rows, err := s.store.Pool().Query(ctx, `SELECT pool,count(*)*100/$1::bigint FROM paperboat.tunnel_public_ports
WHERE pool NOT LIKE '%:%' AND pool<>'-' AND (released_at IS NULL OR released_at>now()-paperboat.public_port_hold_v1())
GROUP BY pool HAVING count(*)*100>=65*$1::bigint`, edgeports.PublicTCPMax-edgeports.PublicTCPMin+1)
	if err != nil {
		return nil, fmt.Errorf("count public port numbers: %w", err)
	}
	var region string
	var percent int64
	if _, err = pgx.ForEachRow(rows, []any{&region, &percent}, func() error { counts["ports:"+region] = percent; return nil }); err != nil {
		return nil, fmt.Errorf("count public port numbers: %w", err)
	}
	return counts, nil
}
