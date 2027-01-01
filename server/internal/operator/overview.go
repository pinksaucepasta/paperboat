package operator

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// OverviewCustomers counts the users or teams there are. Unpaid is those whose last payment failed.
type OverviewCustomers struct {
	Total   int64 `json:"total"`
	NewWeek int64 `json:"new_week"`
	Unpaid  int64 `json:"unpaid"`
}

type OverviewMachines struct {
	Total   int64 `json:"total"`
	Online  int64 `json:"online"`
	NewWeek int64 `json:"new_week"`
}

// OverviewRelease is the current release and how many of the machines it is for run it or a newer one.
type OverviewRelease struct {
	Version  string `json:"version"`
	Machines int64  `json:"machines"`
	Updated  int64  `json:"updated"`
}

// OverviewTraffic is this UTC month's bytes by path: direct (machine to machine, from traffic_hourly) and relay/edge
// (from global node_capacity_daily counters).
type OverviewTraffic struct {
	DirectBytes int64 `json:"direct_bytes"`
	RelayBytes  int64 `json:"relay_bytes"`
	EdgeBytes   int64 `json:"edge_bytes"`
}

// Overview is the panel's first page: how many there are of everything. A part the role may not read is absent.
type Overview struct {
	ObservedAt   time.Time          `json:"observed_at"`
	Machines     OverviewMachines   `json:"machines"`
	Users        *OverviewCustomers `json:"users,omitempty"`
	Teams        *OverviewCustomers `json:"teams,omitempty"`
	TrafficMonth *OverviewTraffic   `json:"traffic_month,omitempty"`
	Release      *OverviewRelease   `json:"release,omitempty"`
}

// paymentFailed is a billing workspace w whose last payment did not go through.
const paymentFailed = `w.state IN ('past_due','unpaid')`

func (s *Service) readOverview(ctx context.Context, tx *db.Tx, role auth.Role) (Overview, error) {
	out := Overview{ObservedAt: time.Now().UTC()}
	if err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE `+s.machineOnline()+`),count(*) FILTER (WHERE m.created_at>now()-interval '7 days')
 FROM user_machines m WHERE m.deleted_at IS NULL AND m.revoked_at IS NULL AND `+liveMachine).Scan(&out.Machines.Total, &out.Machines.Online, &out.Machines.NewWeek); err != nil {
		return out, err
	}
	if allowed(role, "accounts") {
		var users, teams OverviewCustomers
		if err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE u.created_at>now()-interval '7 days'),count(*) FILTER (WHERE `+paymentFailed+`)
 FROM users u LEFT JOIN billing_workspaces w ON w.user_id=u.id WHERE u.role<>'system_worker' AND u.status NOT IN ('deleted','waiting')`).Scan(&users.Total, &users.NewWeek, &users.Unpaid); err != nil {
			return out, err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE t.created_at>now()-interval '7 days'),count(*) FILTER (WHERE `+paymentFailed+`)
 FROM teams t LEFT JOIN billing_workspaces w ON w.team_id=t.team_id WHERE t.deleted_at IS NULL`).Scan(&teams.Total, &teams.NewWeek, &teams.Unpaid); err != nil {
			return out, err
		}
		out.Users, out.Teams = &users, &teams
	}
	if !allowed(role, "capacity") {
		return out, nil
	}
	traffic := &OverviewTraffic{}
	if err := tx.QueryRow(ctx, `SELECT
  coalesce(sum(d.bytes_in+d.bytes_out) FILTER (WHERE i.capability='relay'),0)::bigint,
  coalesce(sum(d.bytes_in+d.bytes_out) FILTER (WHERE i.capability='tunnel'),0)::bigint
 FROM node_capacity_daily d
 JOIN selfhost_installations i ON i.node_id=d.node_id AND i.scope_kind='global'
 WHERE d.day>=date_trunc('month',$1::timestamptz AT TIME ZONE 'UTC')::date`, s.now()).Scan(&traffic.RelayBytes, &traffic.EdgeBytes); err != nil {
		return out, err
	}
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(upload_bytes+download_bytes),0)::bigint FROM traffic_hourly
 WHERE category='direct' AND hour>=date_trunc('month',$1::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, s.now()).Scan(&traffic.DirectBytes); err != nil {
		return out, err
	}
	out.TrafficMonth = traffic
	releases, err := readReleases(ctx, tx)
	if err != nil || len(releases) == 0 {
		return out, err
	}
	r := releases[0]
	if err := s.countMachines(ctx, tx, &r); err != nil {
		return out, err
	}
	out.Release = &OverviewRelease{Version: r.Version, Updated: r.Updated, Machines: r.Updated + r.Older + r.Other}
	return out, nil
}
